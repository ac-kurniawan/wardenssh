package tviewui

import (
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"github.com/ac-kurniawan/wardenssh/internal/hosts"
	"github.com/ac-kurniawan/wardenssh/internal/vault"
)

// gatedVaultClient blocks inside Sync until release is closed, so the
// intermediate "Syncing…" state is observable for as long as the test needs.
type gatedVaultClient struct {
	entered chan struct{}
	release chan struct{}
}

func (g *gatedVaultClient) Sources() []vault.Source      { return nil }
func (g *gatedVaultClient) AddSource(vault.Source) error { return nil }
func (g *gatedVaultClient) Sync() error {
	select {
	case g.entered <- struct{}{}:
	default:
	}
	<-g.release
	return nil
}

// TestCtrlRSyncKeepsEventLoopAlive: Ctrl+R is handled inside the tview event
// loop (host-list input capture). TriggerSync must therefore never block that
// loop waiting for a queued update, or the TUI freezes and every later key is
// ignored. The intermediate "Syncing…" paint must also survive, since moving it
// off the caller goroutine is what breaks the deadlock.
func TestCtrlRSyncKeepsEventLoopAlive(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatalf("init simulation screen: %v", err)
	}
	screen.SetSize(120, 30)

	hl := hosts.NewList([]hosts.Entry{{Alias: "web-02", HostName: "web.internal", Source: "file"}})
	vc := &gatedVaultClient{entered: make(chan struct{}, 1), release: make(chan struct{})}
	app := New(hl, Deps{VaultCli: vc}, nil)
	app.SetScreenForTest(screen)

	runDone := make(chan error, 1)
	go func() { runDone <- app.Run() }()
	t.Cleanup(func() {
		app.StopForTest()
		select {
		case <-runDone:
		case <-time.After(3 * time.Second):
			t.Error("app did not stop cleanly")
		}
		screen.Fini()
	})
	time.Sleep(100 * time.Millisecond)

	screen.InjectKey(tcell.KeyCtrlR, 0, tcell.ModNone)

	// Each barrier round-trip is a safe read from the event loop, and proves
	// the loop is still serving updates while the sync is in flight.
	waitFor(t, `"Syncing…" to be painted while Sync is blocked`, func() bool {
		var title string
		app.app.QueueUpdateDraw(func() { title = app.hostPane.Title() })
		return strings.Contains(title, "Syncing")
	})
	select {
	case <-vc.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("Sync was never entered")
	}

	close(vc.release)
	waitFor(t, "sync status to land on the title", func() bool {
		var title string
		app.app.QueueUpdateDraw(func() { title = app.hostPane.Title() })
		return strings.Contains(title, "Synced")
	})

	// The loop still serves keys after the sync.
	screen.InjectKey(tcell.KeyCtrlS, 0, tcell.ModNone)
	waitFor(t, "Ctrl+S to open the scope modal", func() bool {
		var inScope bool
		app.app.QueueUpdateDraw(func() { inScope = app.inScope })
		return inScope
	})
}
