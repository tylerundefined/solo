package gui

import (
	"strings"
	"testing"

	"github.com/tyler-builds/solo/internal/core"
	"github.com/tyler-builds/solo/internal/forge"
)

const conflictsID = "m1m2m3m4-conflicts"

// conflictsPR is an open GitHub pull request that conflicts with its base branch, as forge.View reads
// it; failing adds failed checks.
func conflictsPR(n int, failing bool) *forge.PR {
	pr := &forge.PR{Kind: forge.GitHub, Number: n, URL: "https://github.com/acme/api/pull/1", State: forge.StateOpen,
		Checks: forge.ChecksPassing, Blocked: "has conflicts", Conflicts: true}
	if failing {
		pr.Checks, pr.Failed = forge.ChecksFailing, []forge.Check{{Name: "test (api)"}}
	}
	return pr
}

// conflictsDemo is the board with a card whose pull request conflicts with its base branch.
func conflictsDemo(a *App, f *fakeBackend) {
	f.threads = append(f.threads, checksThread(conflictsID, "Rename the audit columns", conflictsPR(99, false)))
	boardDemo(a, f)
}

// A thread whose open pull request conflicts says so wherever its status shows, sits in Your turn,
// and counts as needing the user; conflicts win over failed checks, which resolving them runs again.
func TestConflictsStatus(t *testing.T) {
	for _, failing := range []bool{false, true} {
		th := checksThread(conflictsID, "Rename the audit columns", conflictsPR(99, failing))
		if got := shownStatus(th); got != statusConflicts {
			t.Errorf("failing %t: shown status %q", failing, got)
		}
		if got := statusLabel(th); got != "Merge conflicts" {
			t.Errorf("failing %t: label %q", failing, got)
		}
		if got := boardColumn(th); got != colYou {
			t.Errorf("failing %t: column %q", failing, got)
		}
		if !needsUser(th) {
			t.Errorf("failing %t: doesn't need the user", failing)
		}
		if got := prLine(th.PR); got != "PR #99 · merge conflicts" {
			t.Errorf("failing %t: line %q", failing, got)
		}
	}
	// While its turn resolves them it is at work, and once the forge reads it clean it is in review.
	th := checksThread(conflictsID, "Rename the audit columns", conflictsPR(99, false))
	th.Status = core.StatusRunning
	if s, col := shownStatus(th), boardColumn(th); s != core.StatusRunning || col != colWorking || needsUser(th) {
		t.Errorf("resolving: shown %q, column %q, needs user %t", s, col, needsUser(th))
	}
	th = checksThread(conflictsID, "Rename the audit columns", checksPR(99, forge.CheckCounts{Total: 2, Pending: 2}))
	if s, col := shownStatus(th), boardColumn(th); s != statusChecksRunning || col != colWaiting {
		t.Errorf("resolved: shown %q, column %q", s, col)
	}
	// A scratch thread isn't meant to land: its conflicts don't need the user.
	th = checksThread(conflictsID, "Rename the audit columns", conflictsPR(99, false))
	th.Scratch = true
	if needsUser(th) {
		t.Error("a scratch thread's conflicts need the user")
	}
	prs := []*forge.PR{conflictsPR(1, false), checksPR(2, forge.CheckCounts{Total: 1, Failed: 1}), checksPR(3, forge.CheckCounts{Total: 1, Passed: 1})}
	if got := prsLine(prs); got != "3 PRs · 1 conflicting" {
		t.Errorf("several: %q", got)
	}
}

// On the board, a conflicting card shows in Your turn, with its pull request.
func TestConflictsOnBoard(t *testing.T) {
	f := demoBackend()
	f.threads = append(f.threads, checksThread(conflictsID, "Rename the audit columns", conflictsPR(99, false)))
	a, u := newUI(t, f)
	boardDemo(a, f)
	u.Settle()
	card, col := u.Get("card-"+conflictsID).Bounds(), u.Get("board-col-"+colYou).Bounds()
	if card.X < col.X || card.X >= col.X+col.W {
		t.Errorf("card at x %v, Your turn spans %v to %v", card.X, col.X, col.X+col.W)
	}
	if text := u.Get("card-" + conflictsID).Text(); !strings.Contains(text, "PR #99") {
		t.Errorf("card says %q", text)
	}
}
