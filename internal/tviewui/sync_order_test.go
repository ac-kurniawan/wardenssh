package tviewui_test

import (
	"testing"

	"github.com/ac-kurniawan/wardenssh/internal/hosts"
	"github.com/ac-kurniawan/wardenssh/internal/tviewui"
	"github.com/ac-kurniawan/wardenssh/internal/vault"
)

// TestTriggerSyncKeepsSourceOrder: vault rows must come back in Sources()
// order after every sync. Batching replacements through a map shuffles vault
// blocks between syncs, which reorders the host list under the pointer.
func TestTriggerSyncKeepsSourceOrder(t *testing.T) {
	hl := hosts.NewList([]hosts.Entry{{Alias: "web-02", HostName: "web.internal", Source: "file"}})
	fc := vault.NewFakeClient(
		vault.NewFakeSource("vwa", []vault.Item{{Name: "a1", HostName: "h1"}}),
		vault.NewFakeSource("vwb", []vault.Item{{Name: "b1", HostName: "h2"}}),
	)
	app := tviewui.New(hl, tviewui.Deps{VaultCli: fc}, nil)
	want := "file/web-02 vwa/a1 vwb/b1 "
	for i := range 20 {
		<-app.TriggerSync()
		if got := entryOrder(hl); got != want {
			t.Fatalf("sync %d: entry order = %q, want %q", i, got, want)
		}
	}
}

func entryOrder(hl *hosts.List) string {
	var out string
	for _, e := range hl.All() {
		out += e.Source + "/" + e.Alias + " "
	}
	return out
}
