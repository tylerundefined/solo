package gui

import (
	"testing"

	"github.com/tyler-builds/jamb/ui"
	"github.com/tyler-builds/jamb/ui/uitest"
)

// newPhoneUI is the UI on a phone: a narrow window, used with fingers.
func newPhoneUI(t *testing.T, f *fakeBackend) (*App, *uitest.UI) {
	t.Helper()
	return newPhoneUIWith(t, f, nil)
}

// newPhoneUIWith is newPhoneUI with the app set up before its window opens.
func newPhoneUIWith(t *testing.T, f *fakeBackend, setup func(*App)) (*App, *uitest.UI) {
	t.Helper()
	_, dark := Themes()
	a := New(f)
	a.Touch = true
	if setup != nil {
		setup(a)
	}
	u := uitest.New(t, a.Root, uitest.Size(390, 844), uitest.Theme(dark),
		uitest.Settings(ui.SystemSettings{Dark: true, CaptionButtons: ":", ReducedMotion: true, CaretWidth: 1}))
	t.Cleanup(u.Close)
	started(a, u)
	u.Settle()
	return a, u
}

// A compact window shows one thing: Solo's chat, the board (the bar's switch picks), or the open card,
// which fills the window.
func TestCompactWindowShowsOneThing(t *testing.T) {
	const thread = "c3d4e5f6-forms"
	a, u := newPhoneUI(t, demoBackend())
	if !u.Has("orch-draft-area") || u.Has("board-col-working") {
		t.Fatalf("a compact window opens on Solo's chat alone: composer %v, board %v",
			u.Has("orch-draft-area"), u.Has("board-col-working"))
	}
	a.compactBoard.Set(true)
	u.Settle()
	if u.Has("orch-draft-area") || !u.Has("board-col-working") || !u.Has("card-"+thread) {
		t.Fatalf("the switch shows the board: composer %v, board %v", u.Has("orch-draft-area"), u.Has("board-col-working"))
	}
	u.Click("card-" + thread)
	u.Settle()
	if !u.Has("thread-panel-"+thread) || u.Has("board-col-working") || u.Has("orch-draft-area") {
		t.Fatalf("a card fills the window: panel %v, board %v, Solo's composer %v",
			u.Has("thread-panel-"+thread), u.Has("board-col-working"), u.Has("orch-draft-area"))
	}
	// Closing the card shows the board again at once.
	u.Click("thread-close")
	u.Frame()
	if a.openID.Peek() != "" || u.Has("thread-panel-"+thread) || !u.Has("board-col-working") {
		t.Fatalf("Close left the card %q: panel %v, board %v", a.openID.Peek(), u.Has("thread-panel-"+thread), u.Has("board-col-working"))
	}
}

// With fingers, Enter in a message makes a new line, since a phone's keyboard has no Shift+Enter, and
// the UI is drawn larger.
func TestTouchEnterMakesANewLine(t *testing.T) {
	f := demoBackend()
	a, u := newPhoneUI(t, f)
	if z := u.Runtime().Zoom(); z != touchZoom {
		t.Errorf("the UI is drawn at %v, want %v with fingers", z, touchZoom)
	}
	u.Get("orch-draft-area").Type("line one")
	u.Press("enter")
	u.Settle()
	f.mu.Lock()
	sent := len(f.sent)
	f.mu.Unlock()
	if sent != 0 || a.orchDraft.Peek() != "line one\n" {
		t.Errorf("Enter sent %d messages and left the draft %q, want a new line", sent, a.orchDraft.Peek())
	}
}

// A window with room shows Solo's chat and the board side by side, and a card opens over the board,
// without the compact window's switch.
func TestWideWindowShowsThePanesTogether(t *testing.T) {
	const thread = "c3d4e5f6-forms"
	a, u := newUI(t, demoBackend())
	a.openThread(thread, "conversation")
	u.Settle()
	if !u.Has("orch-draft-area") || !u.Has("board-col-working") || !u.Has("thread-panel-"+thread) {
		t.Fatalf("a wide window shows them together: composer %v, board %v, card %v",
			u.Has("orch-draft-area"), u.Has("board-col-working"), u.Has("thread-panel-"+thread))
	}
	if u.Has("view-toggle") || u.Has("thread-close") {
		t.Error("a wide window shows the compact window's switch or its Close")
	}
}
