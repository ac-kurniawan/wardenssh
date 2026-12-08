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
	_, _ = e.Write([]byte("\x1b[1;4mwritten"))

	// Written text keeps the pen's attributes.
	if _, _, attr := e.Snapshot().Cells[0][0].Style.Decompose(); attr&(tcell.AttrUnderline|tcell.AttrBold) == 0 {
		t.Fatal("written cell lost the pen's underline and bold")
	}

	_, _ = e.Write([]byte("\x1b[2J"))

	_, _, attr := e.Snapshot().Cells[1][0].Style.Decompose()
	if attr&tcell.AttrUnderline != 0 {
		t.Fatal("blank cell after ED carries underline from the pen")
	}
	if attr&tcell.AttrBold != 0 {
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
//
// The input scrolls two of its five lines off a 2-row screen, so both the live
// screen and the scrolled view contain blank cells. On unfixed code the blanks
// below the last written line inherit the pen's underline (10 of them here).
func TestEmulatorScrolledBlankRowsDropTextAttributes(t *testing.T) {
	e := NewEmulator(6, 2)
	_, _ = e.Write([]byte("\x1b[4mA\r\nB\r\nC\r\nD\r\nE"))

	for _, offset := range []int{0, 2} {
		ss := e.SnapshotAt(offset)
		blank := 0
		for row := range ss.Cells {
			for col, cell := range ss.Cells[row] {
				_, _, attr := cell.Style.Decompose()
				if cell.Ch == ' ' {
					blank++
					if attr&tcell.AttrUnderline != 0 {
						t.Fatalf("offset %d: blank cell (%d,%d) carries underline", offset, row, col)
					}
					continue
				}
				if attr&tcell.AttrUnderline == 0 {
					t.Fatalf("offset %d: written cell (%d,%d) lost its underline", offset, row, col)
				}
			}
		}
		if blank == 0 {
			t.Fatalf("offset %d: no blank cells on screen, test would be vacuous", offset)
		}
	}
}
