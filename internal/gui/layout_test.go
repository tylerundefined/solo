package gui

import (
	"testing"
)

// The To do list above Solo's chat starts folded in a compact window, and open in a wide one. Once the
// user opens or folds it, their choice stands.
func TestTodosFoldedOnPhone(t *testing.T) {
	_, u := newPhoneUI(t, demoBackend())
	if !u.Has("todo-fold") || u.Has("todo-t1") {
		t.Fatalf("a compact window's To do list isn't folded at first: heading %v, a todo %v", u.Has("todo-fold"), u.Has("todo-t1"))
	}
	u.Click("todo-fold")
	u.Settle()
	if !u.Has("todo-t1") {
		t.Fatal("the folded To do list didn't open")
	}

	_, wide := newUI(t, demoBackend())
	wide.Settle()
	if !wide.Has("todo-t1") {
		t.Fatal("a wide window's To do list isn't open at first")
	}
	wide.Click("todo-fold")
	wide.Settle()
	if wide.Has("todo-t1") {
		t.Error("the To do list didn't fold")
	}
}

// The usage limits sit at the foot of Solo's chat, side by side, on a phone as in a wide window.
func TestUsageMiniOnPhone(t *testing.T) {
	f := demoBackend()
	f.rate = demoLimits()
	_, u := newPhoneUI(t, f)
	u.Settle()
	if !u.Has("board-usage") {
		t.Fatal("no usage in a compact window")
	}
	if fh, sd := u.Get("usage-five_hour").Bounds(), u.Get("usage-seven_day_opus").Bounds(); fh.Y != sd.Y {
		t.Errorf("the limits don't share a line: 5h at %v, 7d Opus at %v", fh.Y, sd.Y)
	}
	f = demoBackend()
	f.rate = demoLimits()
	_, wide := newUI(t, f)
	wide.Settle()
	if !wide.Has("board-usage") || !wide.Has("usage-five_hour") {
		t.Error("no usage in a wide window")
	}
}

// A page that drives another machine names it in Settings only: the UI has no control of its own for
// switching machines, in a wide window or on a phone.
func TestNoMachineSwitch(t *testing.T) {
	_, wide := newUIWith(t, demoBackend(), func(a *App) { a.Machine = "studio" })
	wide.Settle()
	if wide.Has("machine") || wide.HasName("studio") {
		t.Error("a wide window has a machine switch")
	}
	_, u := newPhoneUIWith(t, demoBackend(), func(a *App) { a.Machine = "studio" })
	u.Settle()
	if u.Has("machine") || u.HasName("Machine: studio") {
		t.Error("a phone has a machine switch")
	}
}
