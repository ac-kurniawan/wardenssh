package tviewui

import (
	"os"
	"testing"
)

// TestMain keeps the test binary away from the developer's real clipboard.
// Several tests drive a full click-drag-release through the terminal view's
// mouse handler, which ends in finishSelection -> copySelection. Left unstubbed
// that copies fixture text onto the OS clipboard and, on Wayland, leaves a
// wl-copy daemon holding the selection after the run.
// Tests that assert on copied text still override copySelection themselves and
// restore this stub on cleanup.
func TestMain(m *testing.M) {
	copySelection = func(string) error { return nil }
	os.Exit(m.Run())
}
