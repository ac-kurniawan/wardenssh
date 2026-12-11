package tviewui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/ac-kurniawan/wardenssh/internal/config"
	"github.com/ac-kurniawan/wardenssh/internal/connect"
	"github.com/ac-kurniawan/wardenssh/internal/hosts"
	"github.com/ac-kurniawan/wardenssh/internal/sshagent"
	"github.com/ac-kurniawan/wardenssh/internal/sshconfig"
	"github.com/ac-kurniawan/wardenssh/internal/vault"
	"github.com/ac-kurniawan/wardenssh/internal/vaultadapter"
	"github.com/ac-kurniawan/wardenssh/internal/vaultclient"
)

// Deps holds injected dependencies for the TUI app.
type Deps struct {
	Agent        *sshagent.Keyring
	VaultCli     vault.Client
	AgentPipe    string
	CustomFields config.CustomFields
	NoKeyring    bool // true = skip OS keyring, always prompt for master password

	// Config + ConfigPath enable runtime vault persistence (Ctrl+A add-vault):
	// a successfully added vault is appended to the config file. Either may be
	// empty (tests) — then the add works but is not persisted.
	Config     *config.Config
	ConfigPath string
}

// App is the main WardenSSH launcher TUI application.
type App struct {
	app      *tview.Application
	hostList *hosts.List
	deps     Deps
	vaults   []config.Vault

	hostPane      *HostListPane
	termPane      *TerminalPane
	setupModal    *SetupModal
	quitModal     *QuitModal
	discModal     *DisconnectModal
	createModal   *CreateModal
	editModal     *CreateModal
	deleteModal   *DeleteModal
	copyModal     *CopyModal
	scopeModal    *ScopeModal
	helpModal     *HelpModal
	addVaultModal *AddVaultModal
	footer        *Footer
	topBar        *TopBar
	tabBar        *SessionTabBar
	sessionHeader *SessionHeader

	root    *tview.Flex
	left    *tview.Flex
	right   *tview.Flex
	overlay *tview.Pages

	mu            sync.Mutex
	inSetup       bool
	inQuit        bool
	inDisconnect  bool
	inCreate      bool
	inEdit        bool
	inDelete      bool
	inCopy        bool
	inInfo        bool
	inAddVault    bool
	inScope       bool
	inHelp        bool
	sshConfigPath string
	termFocused   bool // focus is on the terminal pane (vs. the host list)
	pasteEnabled  bool // bracketed paste is enabled on the tview app
	syncStarted   bool
	syncTicker    *time.Ticker
	stopSync      chan struct{}
	syncLoopDone  chan struct{}
	syncMu        sync.Mutex // single-flight for TriggerSync
	syncing       bool
	eventLoop     atomic.Bool // true while Run's event loop is alive
}

// New creates the TUI app. If vaults is non-empty, it starts in setup mode.
func New(hostList *hosts.List, deps Deps, vaults []config.Vault) *App {
	ApplyRoundedBorders()
	SetBlockCursor()

	a := &App{
		app:      tview.NewApplication(),
		hostList: hostList,
		deps:     deps,
		vaults:   vaults,
	}
	// Mouse is required for the terminal pane's scrollback scrolling (wheel)
	// and for standard mouse navigation (click to focus, wheel to scroll).
	a.app.EnableMouse(true)

	// Bracketed paste must be enabled so pasted text (e.g. formatted JSON) is
	// delivered as ONE block to the focused terminal view instead of as
	// per-character key events. Without it, each pasted newline re-triggers
	// autoindent in vim/bash readline and the indentation compounds. See
	// TerminalPane's PasteHandler wiring.
	a.app.EnablePaste(true)
	a.pasteEnabled = true

	// Build panes.
	a.hostPane = NewHostListPane(hostList)
	a.termPane = NewTerminalPane(a.app)
	a.hostPane.Refresh()

	// Wire host pane callbacks.
	a.hostPane.SetOnConnect(a.handleConnect)
	a.hostPane.SetOnScopeChange(func() {})
	a.hostPane.SetOnRefresh(func() { _ = a.TriggerSync() })
	a.hostPane.SetOnCreate(a.showCreateModal)
	a.hostPane.SetOnEdit(a.showEditModal)

	// Top bar: vault sync + RAM-only + session counts (mirrors index-tui.html header).
	vaultNames := make([]string, 0, len(vaults))
	for _, v := range vaults {
		if v.Name != "" {
			vaultNames = append(vaultNames, v.Name)
		}
	}
	a.topBar = NewTopBar(vaultNames)

	// Session tab bar above terminal (mirrors index-tui.html tab row).
	a.tabBar = NewSessionTabBar()
	a.tabBar.SetOnSelect(func(key string) {
		a.termPane.Activate(key)
		a.syncSessionChrome()
		a.showTerminalPane()
	})
	a.tabBar.SetOnClose(func(key string) {
		a.termPane.CloseSession(key)
		for _, e := range a.hostList.All() {
			if SessionKey(e.Alias, e.Source) == key {
				a.hostList.MarkDead(e.Alias, e.Source)
				break
			}
		}
		a.syncSessionChrome()
		if a.termPane.SessionCount() == 0 {
			a.showHostListPane()
		} else {
			a.termPane.SyncToMostRecent()
			a.showTerminalPane()
		}
		a.hostPane.Refresh()
	})

	a.sessionHeader = NewSessionHeader()
	a.sessionHeader.SetApp(a.app)

	// Layout: left = host list, right = terminal (hidden initially).
	a.left = tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(a.hostPane.Primitive(), 0, 1, true)

	a.right = tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(a.tabBar.Primitive(), 1, 0, false).
		AddItem(a.sessionHeader.Primitive(), 1, 0, false).
		AddItem(a.termPane.Primitive(), 0, 1, false)

	// Content: column flex. Left takes full width when no session; right
	// appears when a session starts.
	content := tview.NewFlex().SetDirection(tview.FlexColumn).
		AddItem(a.left, 0, 1, true)

	a.root = tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(a.topBar.Primitive(), 1, 0, false).
		AddItem(content, 0, 1, true)

	// Footer hotkey hints (two-row bar at the bottom).
	a.footer = NewFooter()
	a.root.AddItem(a.footer.Primitive(), 2, 0, false)

	// Pages for modal overlays (setup, quit).
	a.overlay = tview.NewPages().
		AddPage("main", a.root, true, true)
	a.app.SetRoot(a.overlay, true)

	// Global key handling.
	a.app.SetInputCapture(a.handleGlobalKeys)

	// Setup mode?
	if len(vaults) > 0 {
		a.inSetup = true
		a.setupModal = NewSetupModal(vaults, deps.CustomFields, hostList, deps.NoKeyring)
		a.setupModal.SetApplication(a.app)
		a.setupModal.SetOnComplete(func(vc vault.Client) {
			a.app.QueueUpdateDraw(func() {
				a.inSetup = false
				a.deps.VaultCli = vc
				a.overlay.RemovePage("setup")
				a.hostPane.Refresh()
				a.app.SetFocus(a.hostPane.Primitive())
			})
			a.StartBackgroundSync(5 * time.Minute)
		})
		a.setupModal.SetOnSkip(func() {
			a.inSetup = false
			a.overlay.RemovePage("setup")
			a.app.SetFocus(a.hostPane.Primitive())
		})
		a.overlay.AddPage("setup", a.setupModal.Primitive(), true, true)
		a.app.SetFocus(a.setupModal.Primitive())
	}

	return a
}

// Run starts the tview application.
func (a *App) Run() error {
	a.eventLoop.Store(true)
	defer a.eventLoop.Store(false)
	return a.app.Run()
}

// SetScreenForTest injects a simulation screen into the tview application
// (tests only; mirrors tview.Application.SetScreen before Run).
func (a *App) SetScreenForTest(screen tcell.Screen) {
	_ = a.app.SetScreen(screen)
}

// StopForTest stops the running tview application (tests only).
func (a *App) StopForTest() {
	a.eventLoop.Store(false)
	a.app.Stop()
}

// ShowTerminalPaneForTest puts the terminal pane into the layout and focuses
// it (tests only; mirrors showTerminalPane).
func (a *App) ShowTerminalPaneForTest() { a.showTerminalPane() }

// HostPane returns the host list pane.
func (a *App) HostPane() *HostListPane { return a.hostPane }

// TerminalPane returns the terminal pane.
func (a *App) TerminalPane() *TerminalPane { return a.termPane }

// FooterText returns the current footer hotkey hint (used in tests).
func (a *App) FooterText() string {
	if a.footer == nil {
		return ""
	}
	return a.footer.Text()
}

// FocusTerminal moves keyboard focus to the terminal pane (right side). The
// session, if any, keeps running.
func (a *App) FocusTerminal() {
	a.termFocused = true
	a.footer.SetMode("terminal")
	a.hostPane.SetFocused(false)
	a.termPane.SetFocused(true)
	a.syncSessionChrome()
	a.app.SetFocus(a.termPane.Primitive())
}

// FocusHostList moves keyboard focus back to the host list (left side). The
// right pane stays visible and the session, if any, keeps running
// (Q18/iii yield-and-switch: "move left → kembali ke list (sesi tetap jalan)").
func (a *App) FocusHostList() {
	a.termFocused = false
	a.footer.SetMode("host")
	a.hostPane.SetFocused(true)
	a.termPane.SetFocused(false)
	a.syncSessionChrome()
	a.app.SetFocus(a.hostPane.Primitive())
}

// FocusedPane reports which pane currently owns keyboard focus: "terminal" or
// "host".
func (a *App) FocusedPane() string {
	if a.termFocused {
		return "terminal"
	}
	return "host"
}

// PasteEnabled reports whether the app enabled bracketed paste (so multi-line
// pastes are delivered as a single block to the terminal instead of per-char
// key events). Exported for tests.
func (a *App) PasteEnabled() bool {
	return a.pasteEnabled
}

// InSetup reports whether the setup modal is active.
func (a *App) InSetup() bool { return a.inSetup }

// InQuitModal reports whether the quit modal is active.
func (a *App) InQuitModal() bool { return a.inQuit }

// InEdit reports whether the edit modal is active.
func (a *App) InEdit() bool { return a.inEdit }

// SkipSetup skips all vault setup (for tests / Esc key).
func (a *App) SkipSetup() {
	if a.setupModal != nil {
		a.setupModal.SkipCurrent()
	}
	a.inSetup = false
	a.overlay.RemovePage("setup")
}

// TriggerSync performs vault sync in a background goroutine and updates the
// host pane sync status header and host entries upon completion. Returns a channel
// that closes when the sync finishes.
//
// Nothing here may queue a tview update on the caller's goroutine: Ctrl+R (and
// the background ticker) reach this function from the event loop or from code
// that waits for it, and QueueUpdateDraw blocks until the event loop drains the
// update — queued from the loop itself, that deadlocks the whole TUI.
// sourceEntries pairs a vault source with the host rows replacing its current
// ones. Ordering matters: rows are appended in this order.
type sourceEntries struct {
	source  string
	entries []hosts.Entry
}

// TriggerSync performs vault sync in a background goroutine and updates the
// host pane sync status header and host entries upon completion. Returns a channel
// that closes when the sync finishes.
//
// Nothing here may queue a tview update on the caller's goroutine: Ctrl+R (and
// the background ticker) reach this function from the event loop or from code
// that waits for it, and QueueUpdateDraw blocks until the event loop drains the
// update — queued from the loop itself, that deadlocks the whole TUI.
func (a *App) TriggerSync() <-chan struct{} {
	done := make(chan struct{})
	a.syncMu.Lock()
	if a.syncing {
		a.syncMu.Unlock()
		close(done)
		return done
	}
	a.syncing = true
	a.syncMu.Unlock()

	go func() {
		defer close(done)
		defer func() {
			a.syncMu.Lock()
			a.syncing = false
			a.syncMu.Unlock()
		}()
		const syncingStatus = "Syncing…"
		a.queueUpdateDraw(func() {
			a.hostPane.SetSyncStatus(syncingStatus)
			a.hostPane.Refresh()
			if a.topBar != nil {
				a.topBar.SetSyncStatus(syncingStatus)
			}
		})
		if a.deps.VaultCli == nil {
			return
		}

		var err error
		if vAdapterClient, ok := a.deps.VaultCli.(*vaultadapter.Client); ok {
			var vc *vaultclient.Client
			if len(a.vaults) > 0 {
				vc = vaultclientNew(a.vaults[0].Server)
			}
			err = vAdapterClient.SyncAll(vc)
		} else {
			err = a.deps.VaultCli.Sync()
		}
		// Decrypt off the event loop: appVaultEntries walks every cipher and
		// decrypts it, and SyncAll just invalidated the decrypted-item cache,
		// so this is a full-vault decrypt. Running it in the queued callback
		// would freeze the TUI for as long as the decrypt takes. Keep the
		// Sources() order — a map would shuffle vault rows between syncs.
		var replaces []sourceEntries
		if err == nil {
			if vEntries, errEntries := appVaultEntries(a.deps.VaultCli); errEntries == nil {
				for _, src := range a.deps.VaultCli.Sources() {
					replaces = append(replaces, sourceEntries{source: src.Name()})
				}
				index := make(map[string]int, len(replaces))
				for i, r := range replaces {
					index[r.source] = i
				}
				for _, e := range vEntries {
					if i, ok := index[e.Source]; ok {
						replaces[i].entries = append(replaces[i].entries, e)
					}
				}
			}
		}

		var status string
		if err != nil {
			status = "[red]Sync failed (offline)[-]"
		} else {
			status = fmt.Sprintf("Synced %s", time.Now().Format("15:04"))
		}

		// Only the hosts.List mutation is queued: the panes read it on the
		// event loop, so replacing it from this goroutine races the next draw.
		a.queueUpdateDraw(func() {
			for _, r := range replaces {
				a.hostList.ReplaceVaultEntries(r.source, r.entries)
			}
			a.hostPane.SetSyncStatus(status)
			a.hostPane.Refresh()
			if a.topBar != nil {
				a.topBar.SetSyncStatus(status)
			}
		})
	}()
	return done
}

// queueUpdateDraw runs fn on the tview event loop when the application is
// running. tview primitives are not safe to touch from the sync goroutine
// while Run is drawing them. QueueUpdateDraw both applies fn and redraws, and
// it returns only after fn has run. When the event loop is not running (unit
// tests that never call Run) the update is applied directly: QueueUpdateDraw
// would block forever waiting for an event loop that does not exist.
func (a *App) queueUpdateDraw(fn func()) {
	if fn == nil || a.app == nil {
		return
	}
	if !a.eventLoop.Load() {
		fn()
		return
	}
	a.app.QueueUpdateDraw(fn)
}

// StartBackgroundSync starts a background ticker with the given interval that triggers vault sync.
func (a *App) StartBackgroundSync(interval time.Duration) {
	if interval <= 0 {
		return
	}
	a.mu.Lock()
	if a.syncStarted {
		a.mu.Unlock()
		return
	}
	a.syncStarted = true
	ticker := time.NewTicker(interval)
	a.syncTicker = ticker
	a.stopSync = make(chan struct{})
	done := make(chan struct{})
	a.syncLoopDone = done
	a.mu.Unlock()

	go func() {
		defer close(done)
		for {
			select {
			case <-ticker.C:
				<-a.TriggerSync()
			case <-a.stopSync:
				ticker.Stop()
				return
			}
		}
	}()
}

// StopBackgroundSync stops the background sync ticker if running and waits
// until the ticker goroutine (and any sync it already started) has returned.
func (a *App) StopBackgroundSync() {
	a.mu.Lock()
	if !a.syncStarted {
		a.mu.Unlock()
		return
	}
	done := a.syncLoopDone
	if a.stopSync != nil {
		close(a.stopSync)
	}
	a.syncStarted = false
	a.mu.Unlock()
	if done != nil {
		<-done
	}
}

// RequestQuit always opens the quit-confirmation modal (Q31/C). It never
// quits directly: the user must confirm via the modal (Kill all / Detach /
// Cancel). Returns false — the caller should not quit immediately.
func (a *App) RequestQuit() bool {
	a.showQuitModal()
	return false
}

// CancelQuit dismisses the quit modal without quitting (modal 'c' / Esc).
// Exported for tests and programmatic dismissal.
func (a *App) CancelQuit() {
	if !a.inQuit {
		return
	}
	a.inQuit = false
	a.overlay.RemovePage("quit")
	a.app.SetFocus(a.hostPane.Primitive())
}

// KillAllQuit closes every terminal pane session, clears live flags, and quits
// (modal 'k'). The pane is the only session owner. Exported for tests.
func (a *App) KillAllQuit() {
	a.inQuit = false
	a.overlay.RemovePage("quit")
	a.termPane.Close()
	a.clearAllLive()
	a.app.Stop()
}

// DetachQuit quits leaving sessions agentless (modal 'd'). Exported for tests.
func (a *App) DetachQuit() {
	a.inQuit = false
	a.overlay.RemovePage("quit")
	a.app.Stop()
}

// HandleGlobalKey routes a key event through the app-level input capture.
// Exported as a test seam (mirrors HostListPane.HandleFilterKey).
func (a *App) HandleGlobalKey(event *tcell.EventKey) *tcell.EventKey {
	return a.handleGlobalKeys(event)
}

// HandleConnectForTest routes a host selection through the app's connect
// handler (tests only; mirrors HostListPane.TriggerConnect).
func (a *App) HandleConnectForTest(entry hosts.Entry) {
	a.handleConnect(entry)
}

// InDisconnect reports whether the disconnect confirmation modal is open.
func (a *App) InDisconnect() bool { return a.inDisconnect }

// InCreateModal reports whether the connection creation modal is active.
func (a *App) InCreateModal() bool { return a.inCreate }

// CreateModal returns the current CreateModal instance.
func (a *App) CreateModal() *CreateModal { return a.createModal }

// ShowCreateModal opens the connection creation modal.
func (a *App) ShowCreateModal() { a.showCreateModal() }

// CloseCreateModal closes the connection creation modal and returns focus to the host list.
func (a *App) CloseCreateModal() {
	a.inCreate = false
	a.overlay.RemovePage("create")
	a.hostPane.Refresh()
	a.app.SetFocus(a.hostPane.Primitive())
}

// InDeleteModal reports whether the delete confirmation modal is active.
func (a *App) InDeleteModal() bool { return a.inDelete }

// DeleteModal returns the current DeleteModal instance.
func (a *App) DeleteModal() *DeleteModal { return a.deleteModal }

// ShowDeleteModal opens the delete confirmation modal for a given host entry.
func (a *App) ShowDeleteModal(entry hosts.Entry) { a.showDeleteModal(entry) }

// CloseDeleteModal closes the delete confirmation modal.
func (a *App) CloseDeleteModal() {
	if a.inDelete {
		a.inDelete = false
		a.overlay.RemovePage("delete")
		a.hostPane.Refresh()
		a.app.SetFocus(a.hostPane.Primitive())
	}
}

func (a *App) showDeleteModal(entry hosts.Entry) {
	if a.inDelete {
		return
	}
	a.inDelete = true
	a.deleteModal = NewDeleteModal(entry.Alias, entry.Source, entry.Live)
	a.deleteModal.SetOnDelete(func() {
		// Deleting a live host also tears down its session (PTY + agent
		// session), mirroring the disconnect modal's cleanup so the user is
		// never left with an orphaned session pointing at a removed entry.
		if entry.Live {
			key := SessionKey(entry.Alias, entry.Source)
			a.termPane.CloseSession(key)
			if entry.Source != "file" && a.deps.Agent != nil {
				_ = a.deps.Agent.ReleaseSession(key)
			}
			a.hostList.MarkDead(entry.Alias, entry.Source)
		}
		_ = a.HandleDeleteConnection(entry)
		a.CloseDeleteModal()
	})
	a.deleteModal.SetOnCancel(a.CloseDeleteModal)
	a.overlay.AddPage("delete", a.deleteModal.Primitive(), true, true)
	a.app.SetFocus(a.deleteModal.Primitive())
}

// ShowEditModal opens the edit modal for a given host entry (exported for tests).
func (a *App) ShowEditModal(entry hosts.Entry) { a.showEditModal(entry) }

// EditModal returns the current edit CreateModal instance (used in tests).
func (a *App) EditModal() *CreateModal { return a.editModal }

// CloseEditModal closes the edit modal.
func (a *App) CloseEditModal() {
	if a.inEdit {
		a.inEdit = false
		a.overlay.RemovePage("edit")
		a.hostPane.Refresh()
		a.app.SetFocus(a.hostPane.Primitive())
	}
}

// InScopeModal reports whether the scope switcher overlay is open.
func (a *App) InScopeModal() bool { return a.inScope }

// showScopeModal opens the scope switcher (Ctrl+B). Selecting a scope applies
// it to the host list and dismisses the modal, returning focus to whichever
// pane was active before.
func (a *App) showScopeModal() {
	if a.inScope {
		return
	}
	counts := make(map[string]int)
	for _, s := range a.hostList.Scopes() {
		counts[s] = a.hostList.CountInScope(s)
	}
	a.inScope = true
	a.scopeModal = NewScopeModal(a.hostList.Scopes(), counts, a.hostList.Scope())
	a.scopeModal.SetOnSelect(func(s string) {
		a.hostList.SetScope(s)
		a.inScope = false
		a.overlay.RemovePage("scope")
		a.hostPane.Refresh()
		a.refocusAfterOverlay()
	})
	a.scopeModal.SetOnCancel(a.CancelScopeModal)
	a.overlay.AddPage("scope", a.scopeModal.Primitive(), true, true)
	a.app.SetFocus(a.scopeModal.Primitive())
}

// CancelScopeModal dismisses the scope switcher without changing the scope.
func (a *App) CancelScopeModal() {
	if !a.inScope {
		return
	}
	a.inScope = false
	a.overlay.RemovePage("scope")
	a.refocusAfterOverlay()
}

// refocusAfterOverlay returns keyboard focus to the pane that was active when
// an overlay (scope/help) was opened — the terminal if a session owns focus,
// otherwise the host list.
func (a *App) refocusAfterOverlay() {
	if a.termFocused && a.termPane.IsRunning() {
		a.app.SetFocus(a.termPane.Primitive())
		return
	}
	a.app.SetFocus(a.hostPane.Primitive())
}

// InHelp reports whether the help sheet is open.
func (a *App) InHelp() bool { return a.inHelp }

// showHelpModal opens the context-aware help sheet ('?').
func (a *App) showHelpModal() {
	if a.inHelp {
		return
	}
	mode := "host"
	if a.termFocused {
		mode = "terminal"
	}
	a.inHelp = true
	a.helpModal = NewHelpModal(mode)
	a.helpModal.SetOnClose(a.CancelHelpModal)
	a.overlay.AddPage("help", a.helpModal.Primitive(), true, true)
	a.app.SetFocus(a.helpModal.Primitive())
}

// CancelHelpModal closes the help sheet.
func (a *App) CancelHelpModal() {
	if !a.inHelp {
		return
	}
	a.inHelp = false
	a.overlay.RemovePage("help")
	a.refocusAfterOverlay()
}

// configAddVault is the config-persistence seam (tests override it).
var configAddVault = config.AddVault

// SetConfigAddVaultForTest overrides the config-persistence call (tests only).
func SetConfigAddVaultForTest(f func(*config.Config, config.Vault, config.SavePathFn, string) error) {
	configAddVault = f
}

// ResetConfigAddVaultForTest restores the real config.AddVault.
func ResetConfigAddVaultForTest() { configAddVault = config.AddVault }

// showAddVaultModal opens the runtime add-vault form (Ctrl+A). The form runs
// login+sync itself; only a verified vault reaches applyAddedVault.
func (a *App) showAddVaultModal() {
	if a.inAddVault || a.inSetup {
		return
	}
	a.inAddVault = true
	a.addVaultModal = NewAddVaultModal(a.vaults, a.deps.CustomFields, a.hostList)
	a.addVaultModal.SetApplication(a.app)
	a.addVaultModal.SetOnAdded(func(src *vaultadapter.Source, v config.Vault) {
		// onAdded fires on the login goroutine; tview primitives may only be
		// touched on the event loop. Headless (tests) run inline.
		if a.eventLoop.Load() {
			a.app.QueueUpdateDraw(func() { a.applyAddedVault(src, v) })
		} else {
			a.applyAddedVault(src, v)
		}
	})
	a.addVaultModal.SetOnCancel(a.CancelAddVaultModal)
	a.overlay.AddPage("addvault", a.addVaultModal.Primitive(), true, true)
	a.app.SetFocus(a.addVaultModal.Primitive())
}

// CancelAddVaultModal dismisses the add-vault form without changes.
func (a *App) CancelAddVaultModal() {
	if !a.inAddVault {
		return
	}
	a.inAddVault = false
	a.overlay.RemovePage("addvault")
	a.refocusAfterOverlay()
}

// applyAddedVault merges a verified vault into the running app: appends the
// source to the live client (append-only — no re-unlock of existing vaults),
// persists the config entry, and refreshes the vault pills + host pane.
func (a *App) applyAddedVault(src *vaultadapter.Source, v config.Vault) {
	if a.deps.VaultCli == nil {
		a.deps.VaultCli = vaultadapterNewClient()
	}
	if err := a.deps.VaultCli.AddSource(src); err != nil {
		if a.addVaultModal != nil {
			a.addVaultModal.ShowError(err.Error())
		}
		return
	}
	a.vaults = append(a.vaults, v)

	var persistErr error
	if a.deps.Config != nil && a.deps.ConfigPath != "" {
		persistErr = configAddVault(a.deps.Config, v, config.SaveFile, a.deps.ConfigPath)
	}
	if persistErr != nil {
		// The vault is live in-session but will not survive a restart; keep
		// the form open with the error so the user can cancel and continue
		// with the session-only vault.
		if a.addVaultModal != nil {
			a.addVaultModal.ShowError("added for this session, but saving the config failed: " + persistErr.Error() + " — press Cancel to continue")
		}
		return
	}

	names := make([]string, 0, len(a.vaults))
	for _, vv := range a.vaults {
		if vv.Name != "" {
			names = append(names, vv.Name)
		}
	}
	a.topBar.SetVaultNames(names)
	a.inAddVault = false
	a.overlay.RemovePage("addvault")
	a.hostPane.Refresh()
	a.refocusAfterOverlay()
}

// InAddVaultModal reports whether the add-vault form is open (tests).
func (a *App) InAddVaultModal() bool { return a.inAddVault }

// ShowAddVaultModalForTest opens the add-vault form (tests only; mirrors Ctrl+A).
func (a *App) ShowAddVaultModalForTest() { a.showAddVaultModal() }

// Vaults returns the configured vaults (updated when a vault is added at
// runtime; tests).
func (a *App) Vaults() []config.Vault { return a.vaults }

// AddVaultModal returns the active add-vault modal instance (tests only).
func (a *App) AddVaultModal() *AddVaultModal { return a.addVaultModal }

// ApplyAddedVaultForTest drives the post-login merge directly (tests only).
func (a *App) ApplyAddedVaultForTest(src *vaultadapter.Source, v config.Vault) {
	a.applyAddedVault(src, v)
}

// ShowScopeModalForTest opens the scope switcher (tests only; mirrors Ctrl+B).
func (a *App) ShowScopeModalForTest() { a.showScopeModal() }

// ScopeModal returns the active scope modal instance (tests only).
func (a *App) ScopeModal() *ScopeModal { return a.scopeModal }

// ConfirmScopeModalSelect selects the highlighted scope (tests only).
func (a *App) ConfirmScopeModalSelect() {
	if a.scopeModal != nil {
		a.scopeModal.TriggerSelect()
	}
}

func (a *App) showEditModal(entry hosts.Entry) {
	if a.inEdit || a.inCreate || a.inDelete {
		return
	}

	// Refusal check 1: live session connected
	if entry.Live || a.termPane.HasSession(SessionKey(entry.Alias, entry.Source)) {
		a.showInfoModal(fmt.Sprintf("Connection '%s' is in use.\n\nDisconnect first to edit.", entry.Alias))
		return
	}

	// Refusal check 2: wildcard pattern
	if entry.Wildcard || strings.ContainsAny(entry.Alias, "*?") {
		a.showInfoModal(fmt.Sprintf("'%s' is a wildcard pattern, not a connection.", entry.Alias))
		return
	}

	targets := a.availableTargets()
	a.editModal = NewEditModal(entry, targets)
	a.editModal.SetOnSubmit(func(params CreateParams) error {
		if err := a.HandleUpdateConnection(entry, params); err != nil {
			return err
		}
		a.CloseEditModal()
		return nil
	})
	a.editModal.SetOnCancel(a.CloseEditModal)
	a.inEdit = true
	a.overlay.AddPage("edit", a.editModal.Primitive(), true, true)
	a.app.SetFocus(a.editModal.Primitive())
}

func (a *App) showInfoModal(msg string) {
	closeInfo := func() {
		a.inInfo = false
		a.overlay.RemovePage("info")
		a.app.SetFocus(a.hostPane.Primitive())
	}
	info := tview.NewModal().
		SetText(msg).
		AddButtons([]string{"OK"}).
		SetDoneFunc(func(buttonIndex int, buttonLabel string) {
			closeInfo()
		})
	info.SetInputCapture(func(event *tcell.EventKey) *tcell.EventKey {
		if event.Key() == tcell.KeyEscape || event.Key() == tcell.KeyEnter || event.Rune() == ' ' {
			closeInfo()
			return nil
		}
		return event
	})
	a.inInfo = true
	a.overlay.AddPage("info", info, true, true)
	a.app.SetFocus(info)
}

// SetSSHConfigPathForTest overrides the ssh config path used when writing host entries (tests only).
func (a *App) SetSSHConfigPathForTest(path string) {
	a.sshConfigPath = path
}

func (a *App) showCreateModal() {
	if a.inCreate {
		return
	}
	targets := a.availableTargets()
	a.createModal = NewCreateModal(targets)
	a.createModal.SetOnSubmit(func(params CreateParams) error {
		if err := a.HandleCreateConnection(params); err != nil {
			return err
		}
		a.CloseCreateModal()
		return nil
	})
	a.createModal.SetOnCancel(a.CloseCreateModal)
	a.inCreate = true
	a.overlay.AddPage("create", a.createModal.Primitive(), true, true)
	a.app.SetFocus(a.createModal.Primitive())
}

func (a *App) availableTargets() []string {
	targets := []string{"~/.ssh/config"}
	seen := make(map[string]bool)
	seen["~/.ssh/config"] = true

	if a.deps.VaultCli != nil {
		for _, src := range a.deps.VaultCli.Sources() {
			name := src.Name()
			if name != "" && !seen[name] {
				seen[name] = true
				targets = append(targets, name)
			}
		}
	}
	for _, v := range a.vaults {
		name := v.Name
		if name != "" && !seen[name] {
			seen[name] = true
			targets = append(targets, name)
		}
	}
	return targets
}

// HandleCreateConnection creates a new SSH connection either in ~/.ssh/config or in a Vault.
func (a *App) HandleCreateConnection(params CreateParams) error {
	params.Target = strings.TrimSpace(params.Target)
	if params.Target == "" || params.Target == "~/.ssh/config" || params.Target == "file" {
		return a.handleCreateFileConnection(params)
	}
	return a.handleCreateVaultConnection(params)
}

func (a *App) handleCreateFileConnection(params CreateParams) error {
	identityPath := ""
	authKind := params.AuthKind
	if authKind == "" {
		authKind = "key"
	}

	configPath, sshDir, err := a.localSSHConfig()
	if err != nil {
		return err
	}

	if authKind == "key" {
		algo := params.KeyAlgo
		if algo == "" {
			algo = "ed25519"
		}
		identityPath = filepath.Join(sshDir, fmt.Sprintf("id_%s_%s", algo, params.Alias))
		if err := sshconfig.GenerateKeyToFile(algo, identityPath); err != nil {
			return fmt.Errorf("generate key: %w", err)
		}
	}

	cfg := sshconfig.HostConfig{
		Alias:        params.Alias,
		HostName:     params.HostName,
		User:         params.User,
		Port:         params.Port,
		ProxyJump:    params.ProxyJump,
		IdentityFile: identityPath,
	}

	if err := sshconfig.AppendHostEntry(configPath, cfg); err != nil {
		return fmt.Errorf("append config entry: %w", err)
	}

	newEntry := hosts.Entry{
		Alias:        params.Alias,
		HostName:     params.HostName,
		User:         params.User,
		Port:         params.Port,
		ProxyJump:    params.ProxyJump,
		Source:       "file",
		IdentityFile: identityPath,
		AuthKind:     authKind,
	}
	a.hostList.Merge([]hosts.Entry{newEntry})
	a.hostPane.Refresh()
	return nil
}

func (a *App) handleCreateVaultConnection(params CreateParams) error {
	targetSource, sess, cf, serverURL, err := a.resolveVaultTarget(params.Target)
	if err != nil {
		return err
	}

	vc := vaultclientNew(serverURL)

	encName, customFields, err := buildVaultCipherFields(sess, cf, params.Alias,
		params.HostName, params.User, params.Port, params.ProxyJump)
	if err != nil {
		return err
	}

	authKind := params.AuthKind
	if authKind == "" {
		authKind = "key"
	}

	var cipherItem vaultclient.Cipher
	if authKind == "password" {
		encUser, err := sess.EncryptField(params.User)
		if err != nil {
			return fmt.Errorf("encrypt username: %w", err)
		}
		encPass, err := sess.EncryptField(params.Password)
		if err != nil {
			return fmt.Errorf("encrypt password: %w", err)
		}
		cipherItem = vaultclient.Cipher{
			Name: encName,
			Type: 1,
			Login: &vaultclient.Login{
				Username: encUser,
				Password: encPass,
			},
			Fields: customFields,
		}
	} else {
		algo := params.KeyAlgo
		if algo == "" {
			algo = "ed25519"
		}
		privPEM, pubAuth, fingerprint, err := sshconfig.GenerateKeyPair(algo)
		if err != nil {
			return fmt.Errorf("generate keypair: %w", err)
		}
		sshKey, err := encryptSshKey(sess, privPEM, pubAuth, fingerprint)
		if err != nil {
			return err
		}
		cipherItem = vaultclient.Cipher{
			Name:   encName,
			Type:   5,
			SshKey: sshKey,
			Fields: customFields,
		}
	}

	created, err := vc.CreateCipher(sess, cipherItem)
	if err != nil {
		return fmt.Errorf("create cipher: %w", err)
	}

	if targetSource != nil && created != nil {
		targetSource.AddCipher(*created)
	}

	sourceLabel := params.Target
	if targetSource != nil {
		sourceLabel = targetSource.Name()
	}

	newEntry := hosts.Entry{
		Alias:     params.Alias,
		HostName:  params.HostName,
		User:      params.User,
		Port:      params.Port,
		ProxyJump: params.ProxyJump,
		Source:    sourceLabel,
		AuthKind:  authKind,
	}
	a.hostList.Merge([]hosts.Entry{newEntry})
	a.hostPane.Refresh()
	return nil
}

// HandleUpdateConnection updates an existing SSH connection in ~/.ssh/config or Vault.
func (a *App) HandleUpdateConnection(oldEntry hosts.Entry, params CreateParams) error {
	if oldEntry.Source == "file" || oldEntry.Source == "~/.ssh/config" {
		return a.handleUpdateFileConnection(oldEntry, params)
	}
	return a.handleUpdateVaultConnection(oldEntry, params)
}

func (a *App) handleUpdateFileConnection(oldEntry hosts.Entry, params CreateParams) error {
	authKind := params.AuthKind
	if authKind == "" {
		authKind = "key"
	}

	identityPath := oldEntry.IdentityFile

	configPath, sshDir, err := a.localSSHConfig()
	if err != nil {
		return err
	}

	if oldEntry.AuthKind == "password" && authKind == "key" {
		// Switched from password to key auth -> generate new keypair
		algo := params.KeyAlgo
		if algo == "" {
			algo = "ed25519"
		}
		identityPath = filepath.Join(sshDir, fmt.Sprintf("id_%s_%s", algo, params.Alias))
		if err := sshconfig.GenerateKeyToFile(algo, identityPath); err != nil {
			return fmt.Errorf("generate key: %w", err)
		}
	} else if oldEntry.AuthKind != "password" && authKind == "password" {
		// Switched from key to password -> drop IdentityFile directive (keep files on disk)
		identityPath = ""
	}

	cfg := sshconfig.HostConfig{
		Alias:        params.Alias,
		HostName:     params.HostName,
		User:         params.User,
		Port:         params.Port,
		ProxyJump:    params.ProxyJump,
		IdentityFile: identityPath,
	}

	if err := sshconfig.UpdateHostEntry(configPath, oldEntry.Alias, cfg); err != nil {
		return fmt.Errorf("update ssh config entry: %w", err)
	}

	updatedEntry := hosts.Entry{
		Alias:        params.Alias,
		HostName:     params.HostName,
		User:         params.User,
		Port:         params.Port,
		ProxyJump:    params.ProxyJump,
		Source:       "file",
		IdentityFile: identityPath,
		AuthKind:     authKind,
	}
	a.hostList.Replace(oldEntry.Alias, oldEntry.Source, updatedEntry)
	a.hostPane.Refresh()
	return nil
}

func (a *App) handleUpdateVaultConnection(oldEntry hosts.Entry, params CreateParams) error {
	if a.deps.VaultCli == nil {
		return fmt.Errorf("vault client is unavailable")
	}

	vAdapterClient, ok := a.deps.VaultCli.(*vaultadapter.Client)
	if !ok {
		return fmt.Errorf("invalid vault client type")
	}

	targetSource := vAdapterClient.SourceByName(oldEntry.Source)
	if targetSource == nil {
		return fmt.Errorf("vault source %q not found", oldEntry.Source)
	}

	items, err := targetSource.Items()
	if err != nil {
		return fmt.Errorf("get vault items: %w", err)
	}

	var targetItem *vault.Item
	for i := range items {
		if items[i].Name == oldEntry.Alias {
			targetItem = &items[i]
			break
		}
	}
	if targetItem == nil {
		return fmt.Errorf("connection %q not found in vault %s", oldEntry.Alias, oldEntry.Source)
	}

	// Duplicate alias validation if renamed
	if params.Alias != oldEntry.Alias {
		for _, it := range items {
			if strings.EqualFold(it.Name, params.Alias) {
				return fmt.Errorf("connection %q already exists in %s", params.Alias, oldEntry.Source)
			}
		}
	}

	cachedCipher, ok := targetSource.CipherByID(targetItem.ID)
	if !ok {
		return fmt.Errorf("cached cipher for %q not found", targetItem.ID)
	}

	sess := targetSource.Session()
	if sess == nil {
		return fmt.Errorf("session for vault %s is unavailable", oldEntry.Source)
	}

	cf := targetSource.Fields()
	if cf.Host == "" {
		cf = a.deps.CustomFields
	}
	if cf.Host == "" {
		cf.Host = "host"
	}
	if cf.User == "" {
		cf.User = "user"
	}
	if cf.Port == "" {
		cf.Port = "port"
	}
	if cf.ProxyJump == "" {
		cf.ProxyJump = "proxyjump"
	}
	if cf.Type == "" {
		cf.Type = "type"
	}

	var serverURL string
	for _, v := range a.vaults {
		if v.Name == oldEntry.Source || "vw:"+v.Name == oldEntry.Source {
			serverURL = v.Server
			break
		}
	}
	if serverURL == "" && len(a.vaults) > 0 {
		serverURL = a.vaults[0].Server
	}

	vc := vaultclientNew(serverURL)

	// 1. Re-encrypt Name under the cipher's own key (per-item key when present,
	// account key for legacy items).
	encName, err := targetSource.EncryptField(cachedCipher.Key, params.Alias)
	if err != nil {
		return fmt.Errorf("encrypt name: %w", err)
	}
	cachedCipher.Name = encName

	// 2. Update custom fields, preserving unknown/unmanaged custom fields
	updatedFields, err := updateCipherCustomFields(targetSource, cachedCipher.Key, cachedCipher.Fields, cf, params)
	if err != nil {
		return fmt.Errorf("update custom fields: %w", err)
	}
	cachedCipher.Fields = updatedFields

	// 3. Update password/username if Login cipher
	if cachedCipher.Login != nil {
		if params.User != "" {
			encUser, err := targetSource.EncryptField(cachedCipher.Key, params.User)
			if err != nil {
				return fmt.Errorf("encrypt username: %w", err)
			}
			cachedCipher.Login.Username = encUser
		}
		if params.Password != "" {
			encPass, err := targetSource.EncryptField(cachedCipher.Key, params.Password)
			if err != nil {
				return fmt.Errorf("encrypt password: %w", err)
			}
			cachedCipher.Login.Password = encPass
		}
	}

	updated, err := vc.UpdateCipher(sess, targetItem.ID, cachedCipher)
	if err != nil {
		return fmt.Errorf("update vault cipher: %w", err)
	}

	if updated != nil {
		targetSource.UpdateCipher(*updated)
	} else {
		targetSource.UpdateCipher(cachedCipher)
	}

	updatedEntry := hosts.Entry{
		Alias:     params.Alias,
		HostName:  params.HostName,
		User:      params.User,
		Port:      params.Port,
		ProxyJump: params.ProxyJump,
		Source:    oldEntry.Source,
		AuthKind:  oldEntry.AuthKind,
	}
	a.hostList.Replace(oldEntry.Alias, oldEntry.Source, updatedEntry)
	a.hostPane.Refresh()
	return nil
}

func updateCipherCustomFields(src *vaultadapter.Source, wrappedKey string, existing []vaultclient.CustomField, cf config.CustomFields, params CreateParams) ([]vaultclient.CustomField, error) {
	desired := map[string]string{
		cf.Host:      params.HostName,
		cf.User:      params.User,
		cf.Port:      params.Port,
		cf.ProxyJump: params.ProxyJump,
		cf.Type:      "SSH",
	}

	handled := make(map[string]bool)
	var result []vaultclient.CustomField

	for _, f := range existing {
		nameBytes, err := src.DecryptField(wrappedKey, f.Name)
		if err != nil {
			result = append(result, f)
			continue
		}
		nameStr := string(nameBytes)
		if newVal, isManaged := desired[nameStr]; isManaged {
			handled[nameStr] = true
			if newVal != "" {
				encVal, err := src.EncryptField(wrappedKey, newVal)
				if err != nil {
					return nil, err
				}
				f.Value = encVal
				result = append(result, f)
			}
		} else {
			result = append(result, f)
		}
	}

	for k, val := range desired {
		if !handled[k] && val != "" {
			encField, err := encryptCustomFieldWithSource(src, wrappedKey, k, val)
			if err != nil {
				return nil, err
			}
			result = append(result, encField)
		}
	}

	return result, nil
}

// HandleDeleteConnection deletes an SSH connection entry from ~/.ssh/config or Vault.
func (a *App) HandleDeleteConnection(entry hosts.Entry) error {
	if entry.Source == "file" || entry.Source == "~/.ssh/config" {
		configPath := a.sshConfigPath
		if configPath == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return fmt.Errorf("resolve home dir: %w", err)
			}
			configPath = filepath.Join(home, ".ssh", "config")
		}
		if err := sshconfig.DeleteHostEntry(configPath, entry.Alias); err != nil {
			return fmt.Errorf("delete ssh config entry: %w", err)
		}
	} else {
		if a.deps.VaultCli != nil {
			if vAdapterClient, ok := a.deps.VaultCli.(*vaultadapter.Client); ok {
				targetSource := vAdapterClient.SourceByName(entry.Source)
				if targetSource != nil {
					items, err := targetSource.Items()
					if err == nil {
						for _, item := range items {
							if item.Name == entry.Alias {
								sess := targetSource.Session()
								var serverURL string
								for _, v := range a.vaults {
									if v.Name == entry.Source || "vw:"+v.Name == entry.Source {
										serverURL = v.Server
										break
									}
								}
								if serverURL == "" && len(a.vaults) > 0 {
									serverURL = a.vaults[0].Server
								}
								if sess != nil {
									vc := vaultclientNew(serverURL)
									if err := vc.DeleteCipher(sess, item.ID); err != nil {
										return fmt.Errorf("delete vault cipher: %w", err)
									}
									// Permanent delete is done server-side; purge the
									// local cache too so the item never resurfaces.
									targetSource.RemoveCipher(item.ID)
								}
								break
							}
						}
					}
				}
			}
		}
	}

	a.hostList.Remove(entry.Alias, entry.Source)
	a.hostPane.Refresh()
	return nil
}

func encryptCustomField(sess *vaultclient.Session, name, val string) (vaultclient.CustomField, error) {
	encName, err := sess.EncryptField(name)
	if err != nil {
		return vaultclient.CustomField{}, err
	}
	encVal, err := sess.EncryptField(val)
	if err != nil {
		return vaultclient.CustomField{}, err
	}
	return vaultclient.CustomField{
		Name:  encName,
		Value: encVal,
		Type:  0,
	}, nil
}

func encryptCustomFieldWithSource(src *vaultadapter.Source, wrappedKey, name, val string) (vaultclient.CustomField, error) {
	encName, err := src.EncryptField(wrappedKey, name)
	if err != nil {
		return vaultclient.CustomField{}, err
	}
	encVal, err := src.EncryptField(wrappedKey, val)
	if err != nil {
		return vaultclient.CustomField{}, err
	}
	return vaultclient.CustomField{
		Name:  encName,
		Value: encVal,
		Type:  0,
	}, nil
}

// resolveVaultTarget looks up an unlocked vault source by name (accepting both
// "vw:<name>" and "<name>") and returns its session, custom-field mapping and
// server URL. An empty session means the vault is unavailable.
func (a *App) resolveVaultTarget(name string) (*vaultadapter.Source, *vaultclient.Session, config.CustomFields, string, error) {
	var targetSource *vaultadapter.Source
	var sess *vaultclient.Session
	var cf config.CustomFields
	var serverURL string

	// Resolve per source rather than per client: a client added at runtime may
	// wrap a real source without being a *vaultadapter.Client itself (the
	// first-run flow starts with a fake client).
	if a.deps.VaultCli != nil {
		for _, src := range a.deps.VaultCli.Sources() {
			real, ok := src.(*vaultadapter.Source)
			if !ok {
				continue
			}
			if real.Name() == name || strings.TrimPrefix(real.Name(), "vw:") == strings.TrimPrefix(name, "vw:") {
				targetSource = real
				sess = real.Session()
				cf = real.Fields()
				break
			}
		}
	}

	// Fallback custom fields from deps if not retrieved from source
	if cf.Host == "" {
		cf = a.deps.CustomFields
	}
	if cf.Host == "" {
		cf.Host = "host"
	}
	if cf.User == "" {
		cf.User = "user"
	}
	if cf.Port == "" {
		cf.Port = "port"
	}
	if cf.ProxyJump == "" {
		cf.ProxyJump = "proxyjump"
	}
	if cf.Type == "" {
		cf.Type = "type"
	}

	// Find server URL from configured vaults
	for _, v := range a.vaults {
		if v.Name == name || "vw:"+v.Name == name {
			serverURL = v.Server
			break
		}
	}
	if serverURL == "" && len(a.vaults) > 0 {
		serverURL = a.vaults[0].Server
	}

	if sess == nil {
		return nil, nil, cf, serverURL, fmt.Errorf("vault %q is not unlocked or unavailable", name)
	}
	return targetSource, sess, cf, serverURL, nil
}

// buildVaultCipherFields encrypts an item name plus the connection custom
// fields (host/type/user/port/proxyjump) every SSH cipher carries.
func buildVaultCipherFields(sess *vaultclient.Session, cf config.CustomFields, alias, hostName, user, port, proxyJump string) (string, []vaultclient.CustomField, error) {
	encName, err := sess.EncryptField(alias)
	if err != nil {
		return "", nil, fmt.Errorf("encrypt name: %w", err)
	}

	var customFields []vaultclient.CustomField
	fHost, err := encryptCustomField(sess, cf.Host, hostName)
	if err != nil {
		return "", nil, fmt.Errorf("encrypt host field: %w", err)
	}
	customFields = append(customFields, fHost)

	fType, err := encryptCustomField(sess, cf.Type, "SSH")
	if err != nil {
		return "", nil, fmt.Errorf("encrypt type field: %w", err)
	}
	customFields = append(customFields, fType)

	if user != "" {
		fUser, err := encryptCustomField(sess, cf.User, user)
		if err != nil {
			return "", nil, fmt.Errorf("encrypt user field: %w", err)
		}
		customFields = append(customFields, fUser)
	}
	if port != "" {
		fPort, err := encryptCustomField(sess, cf.Port, port)
		if err != nil {
			return "", nil, fmt.Errorf("encrypt port field: %w", err)
		}
		customFields = append(customFields, fPort)
	}
	if proxyJump != "" {
		fPJ, err := encryptCustomField(sess, cf.ProxyJump, proxyJump)
		if err != nil {
			return "", nil, fmt.Errorf("encrypt proxyjump field: %w", err)
		}
		customFields = append(customFields, fPJ)
	}
	return encName, customFields, nil
}

// encryptSshKey encrypts the SSH-Key payload. The fingerprint is always
// included: VaultWarden nulls the entire sshKey object without it.
func encryptSshKey(sess *vaultclient.Session, privPEM, pubAuth, fingerprint string) (*vaultclient.SshKey, error) {
	encPriv, err := sess.EncryptField(privPEM)
	if err != nil {
		return nil, fmt.Errorf("encrypt private key: %w", err)
	}
	encPub, err := sess.EncryptField(pubAuth)
	if err != nil {
		return nil, fmt.Errorf("encrypt public key: %w", err)
	}
	encFp, err := sess.EncryptField(fingerprint)
	if err != nil {
		return nil, fmt.Errorf("encrypt key fingerprint: %w", err)
	}
	return &vaultclient.SshKey{
		PrivateKey:     encPriv,
		PublicKey:      encPub,
		KeyFingerprint: encFp,
	}, nil
}

// localSSHConfig returns the ssh config path in use and the directory identity
// files live in (the a.sshConfigPath override, else ~/.ssh).
func (a *App) localSSHConfig() (configPath, sshDir string, err error) {
	if a.sshConfigPath != "" {
		return a.sshConfigPath, filepath.Dir(a.sshConfigPath), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", fmt.Errorf("resolve home dir: %w", err)
	}
	sshDir = filepath.Join(home, ".ssh")
	return filepath.Join(sshDir, "config"), sshDir, nil
}

// ConfirmDisconnect confirms the disconnect modal (tests / modal 'y').
func (a *App) ConfirmDisconnect() {
	if !a.inDisconnect || a.discModal == nil {
		return
	}
	a.discModal.TriggerDisconnect()
}

// CancelDisconnect dismisses the disconnect modal (tests / modal 'n'/Esc).
func (a *App) CancelDisconnect() {
	if !a.inDisconnect || a.discModal == nil {
		return
	}
	a.discModal.TriggerCancel()
}

// HostList returns the underlying host list (used by tests).
func (a *App) HostList() *hosts.List { return a.hostList }

func (a *App) hasLiveSessions() bool {
	for _, e := range a.hostList.All() {
		if e.Live {
			return true
		}
	}
	return false
}

func (a *App) showQuitModal() {
	if a.inQuit {
		return
	}
	a.inQuit = true
	a.quitModal = NewQuitModal()
	a.quitModal.SetOnKillAll(a.KillAllQuit)
	a.quitModal.SetOnDetach(a.DetachQuit)
	a.quitModal.SetOnCancel(a.CancelQuit)
	a.overlay.AddPage("quit", a.quitModal.Primitive(), true, true)
	a.app.SetFocus(a.quitModal.Primitive())
}

// showDisconnectModal opens the disconnect-confirmation modal for a host whose
// session is the currently displayed one. Confirm closes only that session;
// Cancel leaves it running.
func (a *App) showDisconnectModal(entry hosts.Entry) {
	if a.inDisconnect {
		return
	}
	a.inDisconnect = true
	a.discModal = NewDisconnectModal(entry.Alias)
	a.discModal.SetOnDisconnect(func() {
		key := SessionKey(entry.Alias, entry.Source)
		a.termPane.CloseSession(key)
		if entry.Source != "file" && a.deps.Agent != nil {
			_ = a.deps.Agent.ReleaseSession(key)
		}
		a.hostList.MarkDead(entry.Alias, entry.Source)
		a.hostPane.Refresh()
		a.inDisconnect = false
		a.overlay.RemovePage("disconnect")
		if a.termPane.SessionCount() == 0 {
			a.showHostListPane()
			return
		}
		a.termPane.SyncToMostRecent()
		a.showTerminalPane()
	})
	a.discModal.SetOnCancel(func() {
		a.inDisconnect = false
		a.overlay.RemovePage("disconnect")
		a.FocusHostList()
	})
	a.overlay.AddPage("disconnect", a.discModal.Primitive(), true, true)
	a.app.SetFocus(a.discModal.Primitive())
}

func (a *App) clearAllLive() {
	for _, e := range a.hostList.All() {
		if e.Live {
			a.hostList.MarkDead(e.Alias, e.Source)
		}
	}
}

// handleConnect is called when Enter is pressed on a host entry.
//   - The host already has the ACTIVE session -> disconnect confirmation modal.
//   - The host has a BACKGROUND session -> yield-and-switch to it (no spawn).
//   - Otherwise -> spawn a new session; previous sessions keep running.
func (a *App) handleConnect(entry hosts.Entry) {
	key := SessionKey(entry.Alias, entry.Source)

	// Same host as the displayed session: offer to disconnect.
	if alias, source, ok := a.termPane.ActiveEntry(); ok && alias == entry.Alias && source == entry.Source {
		a.showDisconnectModal(entry)
		return
	}

	// A background session exists for this host: switch to it.
	if a.termPane.HasSession(key) {
		a.termPane.Activate(key)
		a.showTerminalPane()
		return
	}

	// New session (previous sessions keep running in the background).
	sessionID := key

	agentPipe := a.deps.AgentPipe
	if agentPipe == "" {
		agentPipe = connect.AgentPipePath()
	}

	argv, env, err := connect.CommandFor(entry, sessionID, agentPipe, a.deps.VaultCli, a.deps.Agent)
	if err != nil {
		fmt.Fprintf(os.Stderr, "wardenssh: prepare connect: %v\n", err)
		return
	}

	// Mark the host as live.
	a.hostList.MarkLive(entry.Alias, entry.Source)
	a.hostPane.Refresh()

	// Start the terminal pane (new session; old ones stay alive).
	err = a.termPane.StartSSH(entry, argv, env, func(exitErr error) {
		// Release session key from agent if loaded.
		if entry.Source != "file" && a.deps.Agent != nil {
			_ = a.deps.Agent.ReleaseSession(sessionID)
		}
		// Called from the backend read-loop goroutine — marshal UI updates.
		a.app.QueueUpdateDraw(func() {
			a.hostList.MarkDead(entry.Alias, entry.Source)
			if a.termPane.SessionCount() == 0 {
				a.showHostListPane()
				return
			}
			a.termPane.SyncToMostRecent()
			a.showTerminalPane()
		})
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "wardenssh: start ssh: %v\n", err)
		a.hostList.MarkDead(entry.Alias, entry.Source)
		a.syncSessionChrome()
		return
	}

	// Switch to terminal pane.
	a.showTerminalPane()
}

func (a *App) contentFlex() *tview.Flex {
	// root = [topBar, content, footer]; content is index 1
	if a.root.GetItemCount() >= 2 {
		if c, ok := a.root.GetItem(1).(*tview.Flex); ok {
			return c
		}
	}
	// Fallback for tests that bypass New layout (should not happen)
	if a.root.GetItemCount() >= 1 {
		if c, ok := a.root.GetItem(0).(*tview.Flex); ok {
			return c
		}
	}
	return nil
}

func (a *App) showTerminalPane() {
	content := a.contentFlex()
	if content == nil {
		a.FocusTerminal()
		return
	}
	if content.GetItemCount() < 2 {
		content.AddItem(a.right, 0, 2, true)
	}
	a.syncSessionChrome()
	a.FocusTerminal()
}

func (a *App) showHostListPane() {
	content := a.contentFlex()
	if content == nil {
		a.FocusHostList()
		return
	}
	for content.GetItemCount() > 1 {
		content.RemoveItem(a.right)
	}
	a.syncSessionChrome()
	a.FocusHostList()
}

// syncSessionChrome refreshes the top bar, tab bar, session header, and host BG badges from the
// current session state. Call after any session add/remove/activate.
func (a *App) syncSessionChrome() {
	total := a.termPane.SessionCount()
	activeKey := ""
	var activeAlias, activeSource string
	if alias, source, ok := a.termPane.ActiveEntry(); ok {
		activeKey = SessionKey(alias, source)
		activeAlias = alias
		activeSource = source
	}
	// BG badge on host list
	a.hostPane.SetActiveKey(activeKey)
	a.hostPane.Refresh()

	// Top bar session counters
	activeN := 0
	if activeKey != "" {
		activeN = 1
	}
	if a.topBar != nil {
		a.topBar.SetSessionCounts(activeN, total)
	}

	// Tab bar
	if a.tabBar != nil {
		if total == 0 {
			a.tabBar.Update(nil, "", nil, nil)
		} else {
			keys := a.termPane.OrderedKeys()
			aliases := map[string]string{}
			hosts := map[string]string{}
			for _, k := range keys {
				if alias, source, ok := a.termPane.EntryForKey(k); ok {
					aliases[k] = alias
					// Hostname from hostList if available
					if e, found := a.findEntry(alias, source); found {
						hosts[k] = e.HostName
					}
				}
			}
			a.tabBar.Update(keys, activeKey, aliases, hosts)
		}
	}

	// Session header (below tab bar)
	if a.sessionHeader != nil {
		if total == 0 || activeAlias == "" {
			a.sessionHeader.Clear()
		} else {
			var host, port string
			if e, found := a.findEntry(activeAlias, activeSource); found {
				host = e.HostName
				port = e.Port
			}
			if port == "" {
				port = "22"
			}
			a.sessionHeader.SetSessionWithPort(activeAlias, host, port, activeSource, a.termPane.ActiveUptime(), a.termFocused)
		}
	}
}

// TopBar returns the header bar (tests).
func (a *App) TopBar() *TopBar { return a.topBar }

// TabBar returns the session tab bar (tests).
func (a *App) TabBar() *SessionTabBar { return a.tabBar }

// SessionHeader returns the session header bar (tests).
func (a *App) SessionHeader() *SessionHeader { return a.sessionHeader }

// isCtrlBackslash checks whether a key event represents Ctrl+\ across platforms.
// On Unix/VT terminals this is tcell.KeyCtrlBackslash (or Key(28)). On Windows
// Console (console_win.go) control characters with backslash are synthesized
// as KeyRune with ch='\' or '|' (0x1c + 0x60 = 0x7c = '|') and ModCtrl.
func isCtrlBackslash(event *tcell.EventKey) bool {
	if event.Key() == tcell.KeyCtrlBackslash || event.Key() == tcell.Key(28) {
		return true
	}
	if event.Modifiers()&tcell.ModCtrl != 0 {
		r := event.Rune()
		if r == '\\' || r == '|' || r == 0x1c || r == 28 {
			return true
		}
	}
	return false
}

// isCtrlShiftQ checks whether a key event represents Ctrl+Shift+Q across platforms.
// Used for immediate force-kill of hung/frozen terminal sessions.
func isCtrlShiftQ(event *tcell.EventKey) bool {
	if event.Key() == tcell.KeyCtrlQ && (event.Modifiers()&tcell.ModShift != 0 || event.Rune() == 'Q') {
		return true
	}
	if event.Modifiers()&tcell.ModCtrl != 0 && event.Modifiers()&tcell.ModShift != 0 {
		r := event.Rune()
		if r == 'Q' || r == 'q' || r == 17 || r == 0x11 {
			return true
		}
	}
	return false
}

// isCtrlShiftC checks whether a key event represents Ctrl+Shift+C, the
// advertised copy chord. Two encodings reach us: tcell's normalized KeyCtrlC
// with ModShift, and the KeyRune + Ctrl|Shift pair that kitty CSI-u and xterm
// modifyOtherKeys produce. Both must be caught here — an uncaught KeyRune would
// be forwarded to the remote as a literal "c".
func isCtrlShiftC(event *tcell.EventKey) bool {
	if event.Key() == tcell.KeyCtrlC && event.Modifiers()&tcell.ModShift != 0 {
		return true
	}
	if event.Modifiers()&tcell.ModCtrl != 0 && event.Modifiers()&tcell.ModShift != 0 {
		switch event.Rune() {
		case 'c', 'C', 0x03:
			return true
		}
	}
	return false
}

// HardCloseActiveSession immediately kills the active session (closing its PTY
// backend, releasing agent credentials, unmarking the host live, and switching
// focus back to the host list or remaining session) without requiring confirmation
// or remote shell responsiveness. Designed for hung/frozen sessions.
func (a *App) HardCloseActiveSession() {
	alias, source, ok := a.termPane.ActiveEntry()
	if !ok {
		return
	}
	key := SessionKey(alias, source)
	a.termPane.CloseSession(key)
	if source != "file" && a.deps.Agent != nil {
		_ = a.deps.Agent.ReleaseSession(key)
	}
	a.hostList.MarkDead(alias, source)
	if a.inDisconnect {
		a.inDisconnect = false
		a.overlay.RemovePage("disconnect")
	}
	if a.termPane.SessionCount() == 0 {
		a.showHostListPane()
		return
	}
	a.termPane.SyncToMostRecent()
	a.showTerminalPane()
}

// handleGlobalKeys intercepts keys at the app level. Input capture runs BEFORE
// the focused widget sees the event, so this handler decides what the app owns
// vs. what gets forwarded to the embedded terminal.
//
//   - Ctrl+Shift+Q: immediately force-kills the active session (works even if hung).
//   - Terminal pane focused (session running): Ctrl+\ / Ctrl+B release focus back
//     to the host sidebar (the session keeps running). Ctrl+S opens the scope
//     switcher. Ctrl+C copies an active selection, otherwise it is cloned so
//     tview's built-in "Ctrl+C stops the app" (application.go) does not fire
//     and the remote shell receives SIGINT. Ctrl+D offers to disconnect the
//     session. Every other key is forwarded to the terminal.
//   - Host list focused: Escape (with empty filter) / 'q' / Ctrl+C / Ctrl+Q
//     open the quit confirmation modal (Q31/C). Escape with a non-empty filter
//     clears the filter instead. Tab / Ctrl+B / Ctrl+\ move focus to the terminal
//     when a session is running; Ctrl+S (and Ctrl+B when idle) opens the scope
//     switcher; '/' focuses the filter; '?' opens help; Ctrl+D deletes the
//     selected host (confirming also kills its live session, if any); Ctrl+T
//     copies the selected host between the local config and a vault (direction
//     follows the entry's source).
//   - Setup / quit / disconnect / create / edit / delete / copy / scope modal:
//     passed through so those modals handle their own keys.
func (a *App) handleGlobalKeys(event *tcell.EventKey) *tcell.EventKey {
	if a.inSetup || a.inQuit || a.inDisconnect || a.inCreate || a.inEdit || a.inDelete || a.inCopy || a.inInfo || a.inScope || a.inHelp || a.inAddVault {
		return event
	}

	// Hard-kill hung session on Ctrl+Shift+Q regardless of pane focus.
	if isCtrlShiftQ(event) && a.termPane.IsRunning() {
		a.HardCloseActiveSession()
		return nil
	}

	// Terminal pane focused.
	if a.termFocused && a.termPane.IsRunning() {
		if isCtrlBackslash(event) || event.Key() == tcell.KeyCtrlB {
			a.FocusHostList()
			return nil
		}
		if event.Key() == tcell.KeyCtrlS {
			a.showScopeModal()
			return nil
		}
		// Ctrl+PgUp / Ctrl+PgDn: cycle between session tabs.
		if event.Key() == tcell.KeyPgDn && event.Modifiers()&tcell.ModCtrl != 0 {
			a.termPane.CycleSession(1)
			a.syncSessionChrome()
			return nil
		}
		if event.Key() == tcell.KeyPgUp && event.Modifiers()&tcell.ModCtrl != 0 {
			a.termPane.CycleSession(-1)
			a.syncSessionChrome()
			return nil
		}
		// Ctrl+Shift+C is the advertised copy chord: copy the selection when
		// there is one and stay silent otherwise. It is always consumed so the
		// chord neither reaches the remote as a literal "c" nor fires SIGINT.
		if isCtrlShiftC(event) {
			a.termPane.CopyActiveSelection()
			return nil
		}
		switch event.Key() {
		case tcell.KeyCtrlC:
			// Ctrl+C with an active selection copies it (like a terminal
			// emulator). Otherwise clone so tview's built-in Ctrl+C quit is
			// bypassed and the terminal receives SIGINT for the remote shell.
			if a.termPane.CopyActiveSelection() {
				return nil
			}
			return tcell.NewEventKey(tcell.KeyCtrlC, 0, tcell.ModNone)
		case tcell.KeyCtrlD:
			// Disconnect the active session (revamp keymap).
			if alias, source, ok := a.termPane.ActiveEntry(); ok {
				if e, found := a.findEntry(alias, source); found {
					a.showDisconnectModal(e)
					return nil
				}
			}
			return event
		default:
			// Forward to the terminal.
			return event
		}
	}

	// Host list (home) focused.
	if event.Key() == tcell.KeyEscape {
		// ESC with a non-empty filter clears the filter, not quit.
		if a.hostPane.FilterText() != "" {
			a.hostPane.SetFilter("")
			return nil
		}
		a.RequestQuit()
		return nil
	}
	if event.Rune() == 'q' {
		a.RequestQuit()
		return nil
	}
	if event.Key() == tcell.KeyCtrlC {
		a.RequestQuit()
		return nil
	}
	if event.Key() == tcell.KeyCtrlQ {
		a.RequestQuit()
		return nil
	}

	if isCtrlBackslash(event) {
		if a.termPane.IsRunning() {
			a.FocusTerminal()
		}
		return nil
	}

	switch event.Key() {
	case tcell.KeyTab:
		// Focus the terminal when a session is running (revamp keymap).
		if a.termPane.IsRunning() {
			a.FocusTerminal()
		}
		return nil
	case tcell.KeyCtrlB:
		// With a running session, Ctrl+B toggles to the terminal; when idle,
		// opens the scope switcher.
		if a.termPane.IsRunning() {
			a.FocusTerminal()
		} else {
			a.showScopeModal()
		}
		return nil
	case tcell.KeyCtrlA:
		// Ctrl+A opens the add-vault form (runtime vault add, host pane only).
		a.showAddVaultModal()
		return nil
	case tcell.KeyCtrlS:
		// Ctrl+S ALWAYS opens the scope switcher modal.
		a.showScopeModal()
		return nil
	case tcell.KeyCtrlD:
		// Delete the selected host entry (revamp keymap). Opens the
		// confirmation modal for both live and non-live hosts; confirming a
		// live host also kills its session (see showDeleteModal).
		if e, ok := a.hostPane.SelectedEntry(); ok {
			a.showDeleteModal(e)
		}
		return nil
	case tcell.KeyCtrlT:
		// Copy the selected entry across the vault/local boundary (direction
		// follows the entry's source; the modal states what it touches).
		a.HandleCopyKeyOpen()
		return nil
	}
	if event.Rune() == '/' {
		a.hostPane.FocusFilter(a.app)
		return nil
	}
	if event.Rune() == '?' {
		a.showHelpModal()
		return nil
	}
	return event
}

// findEntry looks up a host entry by alias+source (used by Ctrl+D disconnect
// in terminal mode).
func (a *App) findEntry(alias, source string) (hosts.Entry, bool) {
	for _, e := range a.hostList.All() {
		if e.Alias == alias && e.Source == source {
			return e, true
		}
	}
	return hosts.Entry{}, false
}
