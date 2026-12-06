package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tyler-builds/solo/internal/forge"
	"github.com/tyler-builds/solo/internal/git"
)

// cardPR gives a card's builder an open pull request, read clean, then conflicting when conflicts is
// set: the PRConflicts event, as a poll of the forge raises it.
func cardPR(e *env, v ThreadView, conflicts bool) {
	pr := forge.PR{Kind: forge.GitHub, URL: "https://github.com/acme/proj/pull/7", Number: 7, State: forge.StateOpen,
		Checks: forge.ChecksPassing, Mergeable: !conflicts, Conflicts: conflicts}
	if conflicts {
		pr.Blocked = "has conflicts"
	}
	e.c.applyPR(v.ID, v.Parts[0].Repo, pr, "")
}

// builderMessages counts the messages a card's builder was sent.
func builderMessages(t *testing.T, e *env, id string) int {
	t.Helper()
	return len(cardUserData(t, e, id))
}

// A card waiting on the user whose pull request comes to conflict goes back to work by itself: its
// builder is told to merge the base in. Once is all: a pull request that still conflicts after it
// sends nothing more.
func TestCardResolvesConflicts(t *testing.T) {
	e := cardEnv(t)
	v := newCardFor(t, e, "write hello.txt hi there")
	cardPR(e, v, false)
	sent := builderMessages(t, e, v.ID)
	cardPR(e, v, true)
	v = waitCard(t, e.c, v.ID, func(v ThreadView) bool { return settled(v) && builderMessages(t, e, v.ID) > sent })
	got := lastUserText(t, e, v.ID)
	if !strings.Contains(got, "PR #7 conflicts with main and can't merge") || !strings.Contains(got, "merge origin/main into the branch") ||
		!strings.Contains(got, "Don't push or merge the pull request") {
		t.Fatalf("the builder was told %q", got)
	}
	if n := noticesWith(t, e, v.ID, "Solo asked the builder to resolve the conflicts."); n != 1 {
		t.Fatalf("%d notices", n)
	}
	if v.Card.Conflicts != CardConflictsResolving || v.Card.Moved.Why != "Pull request conflicts" {
		t.Fatalf("card after the try %+v", v.Card)
	}
	// It still conflicts after the builder's try: nothing more is sent.
	sent = builderMessages(t, e, v.ID)
	e.c.cardPRTrouble(v.ID)
	time.Sleep(100 * time.Millisecond)
	if builderMessages(t, e, v.ID) != sent {
		t.Fatal("asked again")
	}
	// Once it reads clean, the next conflict is asked about again.
	cardPR(e, v, false)
	if v, _ = e.c.Thread(v.ID); v.Card.Conflicts != "" || v.Card.Column != CardColWaiting {
		t.Fatalf("clean again %+v", v.Card)
	}
}

// Failed checks go to the builder too.
func TestCardFixesFailedChecks(t *testing.T) {
	e := cardEnv(t)
	v := newCardFor(t, e, "write hello.txt hi there")
	cardPR(e, v, false)
	sent := builderMessages(t, e, v.ID)
	e.c.applyPR(v.ID, v.Parts[0].Repo, forge.PR{Kind: forge.GitHub, URL: "https://github.com/acme/proj/pull/7", Number: 7, State: forge.StateOpen,
		Checks: forge.ChecksFailing, Failed: []forge.Check{{Name: "test"}}, Mergeable: true}, "")
	waitCard(t, e.c, v.ID, func(v ThreadView) bool { return settled(v) && builderMessages(t, e, v.ID) > sent })
	if got := lastUserText(t, e, v.ID); !strings.Contains(got, "Checks failed on your pull request PR #7: test") {
		t.Fatalf("the builder was told %q", got)
	}
}

// With Settings at "Just notify me", a card only shows its conflicts, in Your turn.
func TestCardConflictsNotify(t *testing.T) {
	e := cardEnv(t)
	e.c.UpdateSettings(func(s *Settings) { s.OnChecksFail = ChecksNotify })
	v := newCardFor(t, e, "write hello.txt hi there")
	cardPR(e, v, false)
	sent := builderMessages(t, e, v.ID)
	cardPR(e, v, true)
	time.Sleep(100 * time.Millisecond)
	if v, _ = e.c.Thread(v.ID); v.Card.Column != CardColYou || v.Card.Conflicts != "" || !v.PR.Conflicts || builderMessages(t, e, v.ID) != sent {
		t.Fatalf("card %+v", v.Card)
	}
}

// A card at work when its pull request comes to conflict is asked when its turn ends.
func TestCardConflictsWait(t *testing.T) {
	e := cardEnv(t)
	v := newCardFor(t, e, "write hello.txt hi there")
	cardPR(e, v, false)
	e.c.mu.Lock()
	b := e.c.threads[v.ID]
	b.inTurn = true
	e.c.mu.Unlock()
	sent := builderMessages(t, e, v.ID)
	cardPR(e, v, true)
	time.Sleep(100 * time.Millisecond)
	if builderMessages(t, e, v.ID) != sent {
		t.Fatal("asked while it worked")
	}
	e.c.mu.Lock()
	b.inTurn = false
	e.c.mu.Unlock()
	e.c.cardTurnEnded(v.ID)
	waitCard(t, e.c, v.ID, func(v ThreadView) bool { return settled(v) && builderMessages(t, e, v.ID) > sent })
}

func noticesWith(t *testing.T, e *env, id, text string) int {
	t.Helper()
	items, _ := e.c.Items(context.Background(), id, 0)
	n := 0
	for _, it := range items {
		var d NoticeData
		if it.Kind == ItemNotice && it.Decode(&d) == nil && strings.Contains(d.Text, text) {
			n++
		}
	}
	return n
}

// A branch that merged its moved base in counts its changes from where it took the base, so only its
// own files show; one that didn't keeps where it started.
func TestBaseCommitFollowsMergedBase(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	run := func(dir string, args ...string) string {
		t.Helper()
		out, err := git.Run(ctx, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	origin := filepath.Join(e.root, "origin.git")
	run(e.root, "clone", "-q", "--bare", e.repo, origin)
	run(e.repo, "remote", "add", "origin", origin)
	run(e.repo, "fetch", "-q", "origin")

	worker := func(title, file string) ThreadView {
		t.Helper()
		v, err := e.c.CreateWorker(ctx, WorkerSpec{Repo: "proj", Title: title, Prompt: "write " + file + " hi"})
		if err != nil {
			t.Fatal(err)
		}
		v = waitStatus(t, e.c, v.ID, StatusIdle)
		run(v.WorktreePath, "add", "-A")
		run(v.WorktreePath, "commit", "-q", "-m", title)
		return v
	}
	merged, kept := worker("Merges", "mine.txt"), worker("Keeps", "own.txt")
	started := merged.Parts[0].BaseCommit

	// Others' work lands on main.
	os.WriteFile(filepath.Join(e.repo, "theirs.txt"), []byte("theirs\n"), 0o644)
	run(e.repo, "add", "-A")
	run(e.repo, "commit", "-q", "-m", "theirs")
	run(e.repo, "push", "-q", "origin", "main")
	run(merged.WorktreePath, "fetch", "-q", "origin")
	run(merged.WorktreePath, "merge", "-q", "--no-edit", "origin/main")

	e.c.recount(merged.ID)
	e.c.recount(kept.ID)
	v, _ := e.c.Thread(merged.ID)
	want := run(merged.WorktreePath, "merge-base", "HEAD", "origin/main")
	if v.Parts[0].BaseCommit != want || want == started {
		t.Fatalf("base commit %s, want %s (started at %s)", v.Parts[0].BaseCommit, want, started)
	}
	fc, err := git.Changes(ctx, v.WorktreePath, v.Parts[0].BaseCommit)
	if err != nil {
		t.Fatal(err)
	}
	if len(fc) != 1 || fc[0].Path != "mine.txt" || v.Changed != 1 {
		t.Fatalf("changes %+v, counted %d", fc, v.Changed)
	}
	if k, _ := e.c.Thread(kept.ID); k.Parts[0].BaseCommit != kept.Parts[0].BaseCommit {
		t.Fatalf("a branch that didn't merge the base moved from %s to %s", kept.Parts[0].BaseCommit, k.Parts[0].BaseCommit)
	}
	// Saved: a restart reads the moved base.
	e.c.mu.Lock()
	row := e.c.threads[merged.ID].row
	e.c.mu.Unlock()
	if row.BaseCommit != want {
		t.Fatalf("row base commit %s", row.BaseCommit)
	}
}
