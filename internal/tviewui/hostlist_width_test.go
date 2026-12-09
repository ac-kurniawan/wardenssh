package tviewui

import (
	"strings"
	"testing"

	"github.com/ac-kurniawan/wardenssh/internal/hosts"
)

// TestHostRowColumnsFollowPaneWidth: the alias column must grow with the pane.
// At a 70-col outer width the list's inner width is 68, leaving 28 cols for
// the alias — not the 4 cols a fixed 44-col row leaves.
func TestHostRowColumnsFollowPaneWidth(t *testing.T) {
	hl := hosts.NewList([]hosts.Entry{
		{Alias: "gitlab-production", HostName: "gitlab.com", Source: "file"},
	})
	pane := NewHostListPane(hl)
	pane.Refresh()

	rows := dumpRows(t, pane.Primitive(), 70, 20)
	joined := strings.Join(rows, "\n")
	if !strings.Contains(joined, "gitlab-production") {
		t.Fatalf("alias truncated at pane width 70:\n%s", joined)
	}
	if !strings.Contains(joined, "local") {
		t.Fatalf("source column dropped at pane width 70:\n%s", joined)
	}

	// Narrowing the pane must shrink the alias column, never overflow.
	rows = dumpRows(t, pane.Primitive(), 40, 20)
	if !strings.Contains(strings.Join(rows, "\n"), "local") {
		t.Fatalf("source column dropped at pane width 40:\n%s", strings.Join(rows, "\n"))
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
	var header, row string
	for _, r := range rows {
		switch {
		case strings.Contains(r, "alias"):
			header = r
		case strings.Contains(r, "gitlab-production"):
			row = r
		}
	}
	if header == "" || row == "" {
		t.Fatalf("missing header or row:\n%s", strings.Join(rows, "\n"))
	}
	col := func(s, sub string) int { return len([]rune(s[:strings.Index(s, sub)])) }
	if h, r := col(header, "alias"), col(row, "gitlab-production"); h != r {
		t.Errorf("alias header at col %d, alias row at col %d:\n%q\n%q", h, r, header, row)
	}
	if h, r := col(header, "user"), col(row, "root"); h != r {
		t.Errorf("user header at col %d, user row at col %d:\n%q\n%q", h, r, header, row)
	}
}
