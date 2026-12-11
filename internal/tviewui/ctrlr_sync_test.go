package tviewui

import (
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"github.com/ac-kurniawan/wardenssh/internal/hosts"
	"github.com/ac-kurniawan/wardenssh/internal/vault"
)

// TestCtrlRSyncKeepsEventLoopAlive: Ctrl+R is handled inside the tview event
// loop (host-list input capture). TriggerSync must therefore never block that
// loop waiting for a queued update, or the TUI freezes and every later key is
// ignored.
func TestCtrlRSyncKeepsEventLoopAlive(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatalf("init simulation screen: %v", err)
	}
	screen.SetSize(120, 30)

	hl := hosts.NewList([]hosts.Entry{{Alias: "web-02", HostName: "web.internal", Source: "file"}})
	app := New(hl, Deps{VaultCli: vault.NewFakeClient()}, nil)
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
	// the loop is still serving updates while the sync runs.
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
