package tviewui_test

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"

	"github.com/ac-kurniawan/wardenssh/internal/hosts"
	"github.com/ac-kurniawan/wardenssh/internal/tviewui"
)

func sampleHostList() *hosts.List {
	return hosts.NewList([]hosts.Entry{
		{Alias: "prod-db-01", HostName: "10.0.0.5", Source: "file"},
		{Alias: "web-02", HostName: "web.internal", Source: "file"},
		{Alias: "ci-box", HostName: "10.1.0.10", Source: "vw:personal"},
	})
}

func TestHostListPaneShowsEntries(t *testing.T) {
	pane := tviewui.NewHostListPane(sampleHostList())
	pane.Refresh()
	entry, ok := pane.SelectedEntry()
	if !ok {
		t.Fatal("expected a selected entry")
	}
	if entry.Alias != "prod-db-01" {
		t.Errorf("first entry = %q, want prod-db-01", entry.Alias)
	}
}

func TestHostListPaneFilterNarrows(t *testing.T) {
	pane := tviewui.NewHostListPane(sampleHostList())
	pane.SetFilter("prod")
	pane.Refresh()
	entry, ok := pane.SelectedEntry()
	if !ok {
		t.Fatal("expected a selected entry after filter")
	}
	if entry.Alias != "prod-db-01" {
		t.Errorf("filtered entry = %q, want prod-db-01", entry.Alias)
	}
}

func TestHostListPaneJKMovesSelection(t *testing.T) {
	pane := tviewui.NewHostListPane(sampleHostList())
	pane.Refresh()
	e, _ := pane.SelectedEntry()
	if e.Alias != "prod-db-01" {
		t.Fatalf("initial = %q", e.Alias)
	}
	pane.HandleListKey(tcell.NewEventKey(tcell.KeyRune, 'j', tcell.ModNone))
	e, _ = pane.SelectedEntry()
	if e.Alias != "web-02" {
		t.Errorf("after j = %q, want web-02", e.Alias)
	}
	pane.HandleListKey(tcell.NewEventKey(tcell.KeyRune, 'k', tcell.ModNone))
	e, _ = pane.SelectedEntry()
	if e.Alias != "prod-db-01" {
		t.Errorf("after k = %q, want prod-db-01", e.Alias)
	}
}

// TestHostListPaneTitleShowsFriendlyScope: the list title shows a friendly
// scope label — "all" for all sources, "~/.ssh/config" for the file source.
func TestHostListPaneTitleShowsFriendlyScope(t *testing.T) {
	pane := tviewui.NewHostListPane(sampleHostList())
	pane.Refresh()
	if !strings.Contains(pane.Title(), "all") {
		t.Errorf("title = %q, want it to contain 'all'", pane.Title())
	}

	pane.SetScope("file")
	pane.Refresh()
	if !strings.Contains(pane.Title(), "~/.ssh/config") {
		t.Errorf("title = %q, want it to contain '~/.ssh/config'", pane.Title())
	}
}

func TestHostListPaneConnectCallback(t *testing.T) {
	pane := tviewui.NewHostListPane(sampleHostList())
	pane.Refresh()
	var got hosts.Entry
	pane.SetOnConnect(func(e hosts.Entry) {
		got = e
	})
	pane.TriggerConnect()
	if got.Alias != "prod-db-01" {
		t.Errorf("connect callback got = %q, want prod-db-01", got.Alias)
	}
}

func TestHostListPaneLiveDot(t *testing.T) {
	hl := sampleHostList()
	hl.MarkLive("prod-db-01", "file")
	pane := tviewui.NewHostListPane(hl)
	pane.Refresh()
	text := pane.SelectedRenderText()
	if !strings.Contains(text, "●") {
		t.Errorf("expected green dot in rendered text, got: %s", text)
	}
}

// TestHostListPanePasswordBadge: a password-credential host renders a "pw"
// marker in its source badge.
func TestHostListPanePasswordBadge(t *testing.T) {
	hl := hosts.NewList([]hosts.Entry{
		{Alias: "prod-db", HostName: "10.0.0.9", Source: "vw:personal", AuthKind: "password"},
		{Alias: "ci-box", HostName: "10.1.0.10", Source: "vw:personal"},
	})
	pane := tviewui.NewHostListPane(hl)
	pane.Refresh()
	text := pane.SelectedRenderText()
	if !strings.Contains(text, "pw") {
		t.Errorf("password host badge missing 'pw' in %q", text)
	}
}

func TestHostListPaneSetSyncStatus(t *testing.T) {
	pane := tviewui.NewHostListPane(sampleHostList())
	pane.SetSyncStatus("Synced 20:54")
	pane.Refresh()
	title := pane.Title()
	if !strings.Contains(title, "Synced 20:54") {
		t.Errorf("title should contain sync status, got: %s", title)
	}
}

func TestHostRowNeverClipsAddress(t *testing.T) {
	// IPv4 (15 cols) and a 16-col Tailscale domain must survive intact; the
	// NAME takes the truncation hit (defect #3 regression).
	for _, addr := range []string{"104.250.1.2", "gitlab.corp.net"} {
		row := tviewui.FormatHostRowForTest(hosts.Entry{
			Alias: "gitlab-infrastructure-prod", HostName: addr,
			Source: "file",
		}, 34, false)
		if !strings.Contains(row, addr) {
			t.Errorf("address %q clipped in %q", addr, row)
		}
	}
}

func TestHostRowTailEllipsisOnName(t *testing.T) {
	row := tviewui.FormatHostRowForTest(hosts.Entry{Alias: "gitlab-infrastructure-prod", HostName: "10.0.0.1", Source: "file"}, 34, false)
	if !strings.Contains(row, "10.0.0.1") {
		t.Errorf("ip missing: %q", row)
	}
	if !strings.Contains(row, "…") {
		t.Errorf("expected ellipsis in %q", row)
	}
}

func TestHostRowSelectedPointer(t *testing.T) {
	row := tviewui.FormatHostRowForTest(hosts.Entry{Alias: "a", HostName: "1.2.3.4", Source: "file"}, 34, true)
	if !strings.HasPrefix(row, tviewui.GlyphPointer) {
		t.Errorf("selected row must start with pointer, got %q", row)
	}
	row2 := tviewui.FormatHostRowForTest(hosts.Entry{Alias: "a", HostName: "1.2.3.4", Source: "file"}, 34, false)
	if strings.HasPrefix(row2, tviewui.GlyphPointer) {
		t.Errorf("unselected row must not start with pointer, got %q", row2)
	}
}

func TestHostRowStatusGlyphs(t *testing.T) {
	live := tviewui.FormatHostRowForTest(hosts.Entry{Alias: "a", HostName: "1.2.3.4", Source: "file", Live: true}, 34, false)
	if !strings.Contains(live, tviewui.GlyphConnected) {
		t.Errorf("live row missing ●: %q", live)
	}
	idle := tviewui.FormatHostRowForTest(hosts.Entry{Alias: "a", HostName: "1.2.3.4", Source: "file"}, 34, false)
	if !strings.Contains(idle, tviewui.GlyphIdle) {
		t.Errorf("idle row missing ○: %q", idle)
	}
}

func TestHostRowNoBackgroundTags(t *testing.T) {
	row := tviewui.FormatHostRowForTest(hosts.Entry{Alias: "a", HostName: "1.2.3.4", Source: "file", Live: true}, 34, true)
	if strings.Contains(row, ":black") {
		t.Errorf("row must not contain background style tags (selection artifact): %q", row)
	}
}

func TestFilterCardBoundedAndCounted(t *testing.T) {
	pane := tviewui.NewHostListPane(sampleHostList())
	pane.SetFilter("prod")
	pane.Refresh()
	if pane.MatchCount() != 1 {
		t.Errorf("MatchCount = %d, want 1", pane.MatchCount())
	}
	if pane.ScopeCount() != 3 {
		t.Errorf("ScopeCount = %d, want 3", pane.ScopeCount())
	}
	if !strings.Contains(pane.FilterTitle(), "Filter") {
		t.Errorf("filter title missing label: %q", pane.FilterTitle())
	}
}

func TestFilterCardScopeBadge(t *testing.T) {
	pane := tviewui.NewHostListPane(sampleHostList())
	pane.SetScope("file")
	pane.Refresh()
	if !strings.Contains(pane.ScopeLabel(), "~/.ssh/config") {
		t.Errorf("ScopeLabel = %q, want friendly file label", pane.ScopeLabel())
	}
}

// TestFilterBarRenderedInLayout: the filter card must be visible in the pane's
// layout (defect #1 regression). Drawing the pane to a simulation screen, the
// filter's border title must appear. This catches the FlexRow-vs-FlexColumn
// bug where the fixed-height scope badge crushed the filter to zero height.
func TestFilterBarRenderedInLayout(t *testing.T) {
	pane := tviewui.NewHostListPane(sampleHostList())
	pane.Refresh()

	ss := tcell.NewSimulationScreen("UTF-8")
	if e := ss.Init(); e != nil {
		t.Fatalf("init simulation screen: %v", e)
	}
	defer ss.Fini()
	ss.SetSize(40, 12)
	pane.Primitive().SetRect(0, 0, 40, 12)
	pane.Primitive().Draw(ss)
	ss.Show()

	cells, w, h := ss.GetContents()
	if w == 0 || h == 0 {
		t.Fatal("simulation screen empty after draw")
	}
	text := renderSimText(cells, w, h)
	if !strings.Contains(text, "Filter") {
		t.Errorf("filter bar not rendered:\n%s", text)
	}
}

func renderSimText(cells []tcell.SimCell, w, h int) string {
	var sb strings.Builder
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			cell := cells[y*w+x]
			for _, r := range cell.Runes {
				sb.WriteRune(r)
			}
		}
		sb.WriteString("\n")
	}
	return sb.String()
}

func TestHostListPaneRefreshCallbackTriggered(t *testing.T) {
	pane := tviewui.NewHostListPane(sampleHostList())
	refreshed := false
	pane.SetOnRefresh(func() {
		refreshed = true
	})
	pane.TriggerRefresh()
	if !refreshed {
		t.Fatal("expected OnRefresh callback after TriggerRefresh")
	}
}

func TestFilterInputCaptureNavigatesAndConnects(t *testing.T) {
	pane := tviewui.NewHostListPane(sampleHostList())
	pane.Refresh()

	// Initially entry index 0 (prod-db-01) is selected.
	entry, _ := pane.SelectedEntry()
	if entry.Alias != "prod-db-01" {
		t.Fatalf("expected initial selected entry prod-db-01, got %s", entry.Alias)
	}

	// Move down via filter input capture.
	pane.HandleFilterKey(tcell.NewEventKey(tcell.KeyDown, 0, tcell.ModNone))
	entry, _ = pane.SelectedEntry()
	if entry.Alias != "web-02" {
		t.Errorf("expected selected entry after KeyDown web-02, got %s", entry.Alias)
	}

	// Connect on Enter via filter input capture.
	var connected hosts.Entry
	pane.SetOnConnect(func(e hosts.Entry) {
		connected = e
	})
	pane.HandleFilterKey(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone))
	if connected.Alias != "web-02" {
		t.Errorf("expected connect callback for web-02 on Enter, got %s", connected.Alias)
	}
}

func TestHostListPaneCreateCallback(t *testing.T) {
	pane := tviewui.NewHostListPane(sampleHostList())
	created := false
	pane.SetOnCreate(func() {
		created = true
	})
	pane.TriggerCreate()
	if !created {
		t.Fatal("expected OnCreate callback after TriggerCreate")
	}
}

func TestFilterInputCaptureCtrlNTriggersCreate(t *testing.T) {
	pane := tviewui.NewHostListPane(sampleHostList())
	created := false
	pane.SetOnCreate(func() {
		created = true
	})
	pane.HandleFilterKey(tcell.NewEventKey(tcell.KeyCtrlN, 0, tcell.ModNone))
	if !created {
		t.Fatal("expected OnCreate callback when Ctrl+N pressed in filter")
	}
}

func TestHostListPaneEditCallback(t *testing.T) {
	pane := tviewui.NewHostListPane(sampleHostList())
	pane.Refresh()
	var edited hosts.Entry
	pane.SetOnEdit(func(e hosts.Entry) {
		edited = e
	})
	pane.TriggerEdit()
	if edited.Alias != "prod-db-01" {
		t.Errorf("expected OnEdit callback for prod-db-01, got %q", edited.Alias)
	}
}

func TestFilterInputCaptureCtrlETriggersEdit(t *testing.T) {
	pane := tviewui.NewHostListPane(sampleHostList())
	pane.Refresh()
	var edited hosts.Entry
	pane.SetOnEdit(func(e hosts.Entry) {
		edited = e
	})
	pane.HandleFilterKey(tcell.NewEventKey(tcell.KeyCtrlE, 0, tcell.ModNone))
	if edited.Alias != "prod-db-01" {
		t.Errorf("expected OnEdit callback for prod-db-01 when Ctrl+E pressed in filter, got %q", edited.Alias)
	}
}

// TestHostRowShowsSourceColumnAtDefaultWidth: the origin column is the whole
// point — a file entry renders the "local" chip and a vault entry renders its
// vault name, at the pane's default row width (44), with no SetRowWidth call.
func TestHostRowShowsSourceColumnAtDefaultWidth(t *testing.T) {
	row := tviewui.FormatHostRowWithBGForTest(hosts.Entry{
		Alias: "prod-db-01", HostName: "10.0.0.5", Source: "file",
	}, 44, false, false)
	if !strings.Contains(row, "local") {
		t.Errorf("file row missing 'local' source chip: %q", row)
	}

	vaultRow := tviewui.FormatHostRowWithBGForTest(hosts.Entry{
		Alias: "ci-box", HostName: "10.1.0.10", Source: "vw:personal",
	}, 44, false, false)
	if !strings.Contains(vaultRow, "personal") {
		t.Errorf("vault row missing vault name chip: %q", vaultRow)
	}
}

// TestHostListPaneHeaderShowsSourceAtDefaultWidth: the header carries the
// "source" label even though the pane never widens beyond 44.
func TestHostListPaneHeaderShowsSourceAtDefaultWidth(t *testing.T) {
	pane := tviewui.NewHostListPane(sampleHostList())
	pane.Refresh()
	if !strings.Contains(pane.HeaderText(), "source") {
		t.Errorf("header missing 'source' label: %q", pane.HeaderText())
	}
}

// TestHostListPaneSelectedRowShowsSourceAtDefaultWidth: end-to-end through the
// pane — no SetRowWidth, default 44 — the selected row still carries the chip.
func TestHostListPaneSelectedRowShowsSourceAtDefaultWidth(t *testing.T) {
	pane := tviewui.NewHostListPane(sampleHostList())
	pane.Refresh()
	if !strings.Contains(pane.SelectedRenderText(), "local") {
		t.Errorf("selected file row missing 'local' chip: %q", pane.SelectedRenderText())
	}
}

// TestHostRowShowsSourceAtNarrowWidth: shrinking the pane must truncate the
// alias, never drop the origin column.
func TestHostRowShowsSourceAtNarrowWidth(t *testing.T) {
	row := tviewui.FormatHostRowWithBGForTest(hosts.Entry{
		Alias: "prod-db-01", HostName: "10.0.0.5", Source: "vw:personal",
	}, 40, false, false)
	if !strings.Contains(row, "personal") {
		t.Errorf("narrow row dropped source chip: %q", row)
	}
}

// TestHostRowTruncatesLongVaultName: a vault name wider than the 8-col chip is
// ellipsized in place rather than overflowing into the host column.
func TestHostRowTruncatesLongVaultName(t *testing.T) {
	row := tviewui.FormatHostRowWithBGForTest(hosts.Entry{
		Alias: "ci-box", HostName: "10.1.0.10", Source: "vw:production-vault",
	}, 44, false, false)
	if !strings.Contains(row, "…") {
		t.Errorf("long vault name not truncated: %q", row)
	}
	if strings.Contains(row, "production-vault") {
		t.Errorf("vault name overflowed the 8-col chip: %q", row)
	}
}
