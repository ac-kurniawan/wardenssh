package tviewui

import (
	"regexp"
	"strings"
	"testing"

	"github.com/mattn/go-runewidth"

	"github.com/ac-kurniawan/wardenssh/internal/hosts"
)

// rowLines returns the rendered screen rows that contain any of subs.
func rowLines(t *testing.T, pane *HostListPane, width int, subs ...string) []string {
	t.Helper()
	var out []string
	for _, row := range dumpRows(t, pane.Primitive(), width, 20) {
		for _, sub := range subs {
			if strings.Contains(row, sub) {
				out = append(out, row)
				break
			}
		}
	}
	return out
}

var colorTag = regexp.MustCompile(`\[[^\[\]]*\]`)

// visibleWidth is the printed width of a tview-formatted string.
func visibleWidth(s string) int {
	return runewidth.StringWidth(colorTag.ReplaceAllString(s, ""))
}

// TestHostRowColumnsFollowPaneWidth: the alias column must grow with the pane.
// At a 70-col outer width the list's inner width is 68, leaving 28 cols for
// the alias — not the 4 cols a fixed 44-col row leaves.
func TestHostRowColumnsFollowPaneWidth(t *testing.T) {
	hl := hosts.NewList([]hosts.Entry{
		{Alias: "gitlab-production", HostName: "gitlab.com", Source: "file"},
	})
	pane := NewHostListPane(hl)
	pane.Refresh()

	rows := rowLines(t, pane, 70, "gitlab-production")
	if len(rows) != 1 {
		t.Fatalf("alias not rendered whole at pane width 70:\n%s",
			strings.Join(dumpRows(t, pane.Primitive(), 70, 20), "\n"))
	}
	if !strings.Contains(rows[0], "local") {
		t.Errorf("source column dropped at pane width 70: %q", rows[0])
	}
}

// TestHostRowFitsNarrowPane: the columns must give width back rather than
// overflow the list, including rows that carry a pw/BG badge — badges used to
// push the alias column past its width and clip the source chip.
func TestHostRowFitsNarrowPane(t *testing.T) {
	for _, e := range []hosts.Entry{
		{Alias: "prod-db-01", HostName: "10.0.0.5", User: "ubuntu", Source: "vw:personal"},
		{Alias: "prod-db-01", HostName: "10.0.0.5", User: "ubuntu", Source: "vw:personal", AuthKind: "password"},
	} {
		for _, bg := range []bool{false, true} {
			for _, width := range []int{24, 26, 30, 35, 40, 44, 50, 60, 80, 120} {
				row := formatHostRowWithBG(e, width, true, bg)
				if got := visibleWidth(row); got != width {
					t.Errorf("width %d, pw=%v, bg=%v: row is %d cols: %q",
						width, e.AuthKind == "password", bg, got, row)
				}
			}
		}
	}
}

// TestHostHeaderAlignsWithRowColumns: the header row sits outside the list's
// border, so its labels must be offset to land on the row columns.
func TestHostHeaderAlignsWithRowColumns(t *testing.T) {
	hl := hosts.NewList([]hosts.Entry{
		{Alias: "gitlab-production", HostName: "gitlab.com", User: "root", Source: "file"},
	})
	pane := NewHostListPane(hl)
	pane.Refresh()

	rows := dumpRows(t, pane.Primitive(), 70, 20)
	var header string
	for _, r := range rows {
		if strings.Contains(r, "alias") {
			header = r
		}
	}
	row := rowLines(t, pane, 70, "gitlab-production")
	if header == "" || len(row) != 1 {
		t.Fatalf("missing header or row:\n%s", strings.Join(rows, "\n"))
	}
	col := func(s, sub string) int {
		i := strings.Index(s, sub)
		if i < 0 {
			return -1
		}
		return len([]rune(s[:i]))
	}
	if h, r := col(header, "alias"), col(row[0], "gitlab-production"); h != r {
		t.Errorf("alias header at col %d, alias row at col %d:\n%q\n%q", h, r, header, row[0])
	}
	if h, r := col(header, "user"), col(row[0], "root"); h != r {
		t.Errorf("user header at col %d, user row at col %d:\n%q\n%q", h, r, header, row[0])
	}
}
