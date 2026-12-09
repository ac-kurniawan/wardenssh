package tviewui

import (
	"strings"
	"testing"
	"unicode/utf8"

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
// overflow the list, and the row must stay inside the pane.
func TestHostRowFitsNarrowPane(t *testing.T) {
	pane := NewHostListPane(hosts.NewList([]hosts.Entry{
		{Alias: "prod-db-01", HostName: "10.0.0.5", User: "ubuntu", Source: "vw:personal"},
	}))
	pane.Refresh()

	for _, width := range []int{30, 35, 40, 44, 50, 60, 80} {
		rows := rowLines(t, pane, width, "10.0.0.5")
		if len(rows) != 1 {
			t.Fatalf("width %d: host column not rendered:\n%s", width,
				strings.Join(dumpRows(t, pane.Primitive(), width, 20), "\n"))
		}
		if got := utf8.RuneCountInString(rows[0]); got != width {
			t.Errorf("width %d: row is %d cols, overflows the pane: %q", width, got, rows[0])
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
