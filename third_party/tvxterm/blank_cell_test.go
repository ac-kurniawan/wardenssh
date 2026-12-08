package tvxterm

import (
	"testing"

	"github.com/gdamore/tcell/v2"
)

// A blank cell is erased background, not written text: it must not inherit the
// pen's text attributes. A remote app that erases the screen with SGR 4 active
// (or sets underline before a prompt redraw) otherwise leaves every blank cell
// underlined, which tview renders as a full-width rule across the pane.
func TestEmulatorBlankCellsDropTextAttributes(t *testing.T) {
	e := NewEmulator(10, 3)
	_, _ = e.Write([]byte("\x1b[1;4mwritten\x1b[2J"))

	ss := e.Snapshot()
	if _, _, attr := ss.Cells[1][0].Style.Decompose(); attr&tcell.AttrUnderline != 0 {
		t.Fatal("blank cell after ED carries underline from the pen")
	}
	if _, _, attr := ss.Cells[1][0].Style.Decompose(); attr&tcell.AttrBold != 0 {
		t.Fatal("blank cell after ED carries bold from the pen")
	}
}

// Colors still carry through: a colored background erase is how apps paint
// panels, so a blank cell keeps the pen's colors while dropping the attributes.
func TestEmulatorBlankCellsKeepPenColors(t *testing.T) {
	e := NewEmulator(10, 2)
	_, _ = e.Write([]byte("\x1b[44;4m\x1b[K"))

	ss := e.Snapshot()
	fg, bg, attr := ss.Cells[0][0].Style.Decompose()
	if bg != tcell.PaletteColor(4) {
		t.Fatalf("blank cell background = %v, want palette blue", bg)
	}
	if fg != tcell.ColorDefault {
		t.Fatalf("blank cell foreground = %v, want default", fg)
	}
	if attr&tcell.AttrUnderline != 0 {
		t.Fatal("blank cell keeps underline")
	}
}

// Scrollback rows produced by line feed and scrolling are blank cells too, so
// they must not carry the pen's attributes into the history the user scrolls.
// Written text keeps its underline; only the erased cells must come out clean.
func TestEmulatorScrolledBlankRowsDropTextAttributes(t *testing.T) {
	e := NewEmulator(4, 2)
	_, _ = e.Write([]byte("\x1b[4m1111\n2222\n3333"))

	// SnapshotAt(2) shows two rows that have scrolled: one carrying written
	// text, one blanked by the scroll.
	ss := e.SnapshotAt(2)
	for row := range ss.Cells {
		for col, cell := range ss.Cells[row] {
			if cell.Ch != ' ' {
				continue
			}
			if _, _, attr := cell.Style.Decompose(); attr&tcell.AttrUnderline != 0 {
				t.Fatalf("blank cell (%d,%d) in scrolled screen carries underline", row, col)
			}
		}
	}
}
