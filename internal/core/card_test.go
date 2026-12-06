package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tyler-builds/solo/internal/forge"
	"github.com/tyler-builds/solo/internal/git"
	"github.com/tyler-builds/solo/internal/store"
)

// waitCard waits until the card (by its builder) satisfies ok.
func waitCard(t *testing.T, c *Core, id string, ok func(ThreadView) bool) ThreadView {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		v, _ := c.Thread(id)
		if v.Card != nil && ok(v) {
			return v
		}
		if time.Now().After(deadline) {
			t.Fatalf("card %+v, status %s", v.Card, v.Status)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// settled: the card waits on the user, its builder's turn over.
func settled(v ThreadView) bool { return v.Card.Column == CardColYou && !v.InTurn }

func cardEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	exe, _ := os.Executable()
	if err := e.c.UpdateSettings(func(s *Settings) { s.ClaudePath = exe }); err != nil {
		t.Fatal(err)
	}
	return e
}

// newCard makes a card on proj with the task and waits for its builder's first turn to end.
func newCardFor(t *testing.T, e *env, task string) ThreadView {
	t.Helper()
	v, err := e.c.CreateWorker(context.Background(), WorkerSpec{Repo: "proj", Title: "Hello", Prompt: task, FromUser: true})
	if err != nil {
		t.Fatal(err)
	}
	return waitCard(t, e.c, v.ID, settled)
}

func cardUserData(t *testing.T, e *env, id string) []UserData {
	t.Helper()
	items, _ := e.c.Items(context.Background(), id, 0)
	var out []UserData
	for _, it := range items {
		var d UserData
		if it.Kind == ItemUser && it.Decode(&d) == nil {
			out = append(out, d)
		}
	}
	return out
}

func lastUserText(t *testing.T, e *env, id string) string {
	t.Helper()
	us := cardUserData(t, e, id)
	if len(us) == 0 {
		return ""
	}
	return us[len(us)-1].Text
}

func stepTexts(cs *CardState) []string {
	var out []string
	for _, s := range cs.Steps {
		out = append(out, s.Text)
	}
	return out
}

// A card is one builder: the user's task is its first message, its session runs in its worktree (the
// repository was named), and when its turn ends it waits on the user with what it did as a step. There
// are no other sessions.
func TestCardIsOneBuilder(t *testing.T) {
	e := cardEnv(t)
	ctx := context.Background()
	v, err := e.c.CreateWorker(ctx, WorkerSpec{Repo: "proj", Title: "Hello", Prompt: "write hello.txt hi there", FromUser: true})
	if err != nil {
		t.Fatal(err)
	}
	if v.Card == nil || v.Card.Column != CardColWorking || v.Card.Ask != "write hello.txt hi there" || v.Card.Picked {
		t.Fatalf("new card %+v", v.Card)
	}
	v = waitCard(t, e.c, v.ID, settled)
	if v.Card.Moved.Why != "Finished" || strings.Join(stepTexts(v.Card), ";") != "wrote hello.txt" || v.Card.Now != "" {
		t.Fatalf("card %+v", v.Card)
	}
	if first := cardUserData(t, e, v.ID)[0]; first.Text != "write hello.txt hi there" || first.From != FromUser {
		t.Fatalf("builder's first message %+v", first)
	}
	if e.c.openParams(v.Thread).Cwd != v.WorktreePath || v.Card.Dir != v.WorktreePath {
		t.Fatalf("worktree %s, session in %s, card folder %s", v.WorktreePath, e.c.openParams(v.Thread).Cwd, v.Card.Dir)
	}
	if _, err := os.Stat(filepath.Join(v.WorktreePath, "hello.txt")); err != nil {
		t.Fatal("the builder didn't write the file:", err)
	}
	for _, th := range e.c.Threads() {
		if th.Kind == store.KindLead {
			t.Fatalf("a card made another session: %+v", th.Thread)
		}
	}
	// Its tools are the secret ones and the folder tools.
	names := map[string]bool{}
	for _, tool := range e.c.openParams(v.Thread).MCPTools {
		names[tool.Name] = true
	}
	if !names[toolAddRepo] || !names[toolRemoveRepo] || !names["request_secret"] {
		t.Fatalf("builder tools %v", names)
	}
	// The user's reply goes to the builder, which works again.
	if err := e.c.Send(ctx, v.ID, "write more.txt again"); err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, func(v ThreadView) bool { return settled(v) && len(v.Card.Steps) == 2 })
	if got := stepTexts(v.Card); got[1] != "wrote more.txt" || len(v.Card.Replies) != 1 {
		t.Fatalf("steps %v, replies %v", got, v.Card.Replies)
	}
}

// The builder's todo list is the card's steps: finished todos join them in order, once, and the one in
// progress is what it does now until its turn ends. A turn that kept todos adds no step from its report.
func TestCardStepsFromTodos(t *testing.T) {
	e := cardEnv(t)
	v := newCardFor(t, e, "todos Plan it|Write it|>Test it")
	if got := strings.Join(stepTexts(v.Card), ";"); got != "Plan it;Write it" || v.Card.Now != "" {
		t.Fatalf("steps %q, now %q", got, v.Card.Now)
	}
	e.c.mu.Lock()
	b := e.c.threads[v.ID]
	changed := e.c.cardTodosLocked(b, "TodoWrite", json.RawMessage(`{"todos":[{"content":"Plan it","status":"completed"},{"content":"Write it","status":"completed"},{"content":"Test it","status":"in_progress","activeForm":"Testing it"}]}`))
	cs := b.card()
	e.c.mu.Unlock()
	if !changed || len(cs.Steps) != 2 || cs.Now != "Testing it" {
		t.Fatalf("again: changed %v, card %+v", changed, cs)
	}
	// Claude Code's task tools work too: tasks are numbered as they are made.
	e.c.mu.Lock()
	e.c.cardTodosLocked(b, "TaskCreate", json.RawMessage(`{"subject":"Ship it","activeForm":"Shipping it"}`))
	e.c.cardTodosLocked(b, "TaskUpdate", json.RawMessage(`{"taskId":"1","status":"in_progress"}`))
	now := b.card().Now
	e.c.cardTodosLocked(b, "TaskUpdate", json.RawMessage(`{"taskId":"1","status":"completed"}`))
	cs = b.card()
	e.c.mu.Unlock()
	if now != "Shipping it" || cs.Steps[len(cs.Steps)-1].Text != "Ship it" {
		t.Fatalf("task tools: now %q, steps %v", now, stepTexts(cs))
	}
}

// Review runs only when asked: a fresh read-only session on the reviewer model reads the task, the
// diff and the builder's report, and its findings are saved in the builder's transcript and sent to
// the builder, which replies. The card is in Working until then.
func TestCardReview(t *testing.T) {
	e := cardEnv(t)
	ctx := context.Background()
	e.c.UpdateSettings(func(s *Settings) { s.CardReviewModel, s.CardReviewEffort = "fable", "high" })
	v := newCardFor(t, e, "write hello.txt hi there")
	sent := len(cardUserData(t, e, v.ID))
	if err := e.c.ReviewCard(ctx, v.ID, ""); err != nil {
		t.Fatal(err)
	}
	var reviewerID string
	for _, th := range e.c.Threads() {
		if th.Kind == store.KindLead {
			reviewerID = th.ID
			if th.Model != "fable" || th.Effort != "high" || th.Card.Builder != v.ID || th.Card.Role != CardReviewer {
				t.Fatalf("reviewer %+v", th.Thread)
			}
		}
	}
	if reviewerID == "" {
		t.Fatal("no reviewer")
	}
	if err := e.c.ReviewCard(ctx, v.ID, ""); err == nil {
		t.Fatal("a second review while one runs")
	}
	told := cardUserData(t, e, reviewerID)
	if len(told) != 1 || !strings.HasPrefix(told[0].Text, "Review this card's work. The task:\n\nwrite hello.txt hi there") ||
		!strings.Contains(told[0].Text, "The builder's last report:\n\nwrote hello.txt") || !strings.Contains(told[0].Text, "git -C '"+v.WorktreePath+"' diff ") {
		t.Fatalf("the reviewer was told %+v", told)
	}
	v = waitCard(t, e.c, v.ID, func(v ThreadView) bool { return settled(v) && len(cardUserData(t, e, v.ID)) > sent })
	items, _ := e.c.Items(ctx, v.ID, 0)
	var rd ReviewData
	for _, it := range items {
		if it.Kind == ItemReview {
			it.Decode(&rd)
		}
	}
	if rd.Model != "Fable" || len(rd.Findings) != 1 || rd.Findings[0].Severity != ReviewMust || rd.Findings[0].File != "hello.txt" || len(rd.Saw) != 3 {
		t.Fatalf("review %+v", rd)
	}
	msg := lastUserText(t, e, v.ID)
	if !strings.HasPrefix(msg, "A code review of your work (Fable") || !strings.Contains(msg, "1. [must fix] hello.txt:1 — Check: write hello.txt hi there") {
		t.Fatalf("the builder was told %q", msg)
	}
	if v.Card.Reviewer != "" || !strings.Contains(strings.Join(stepTexts(v.Card), ";"), "Fable review: 1 finding") {
		t.Fatalf("card %+v", v.Card)
	}
	// A one-off review on another model, with nothing to fix, sends the builder nothing.
	if err := e.c.Send(ctx, v.ID, "write ok.txt nofindings"); err != nil {
		t.Fatal(err)
	}
	waitCard(t, e.c, v.ID, func(v ThreadView) bool { return settled(v) && strings.Contains(v.Summary, "ok.txt") })
	sent = len(cardUserData(t, e, v.ID))
	if err := e.c.ReviewCard(ctx, v.ID, "Haiku"); err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, func(v ThreadView) bool { return settled(v) && v.Card.Reviewer == "" })
	if got := stepTexts(v.Card); got[len(got)-1] != "Haiku review: nothing to fix" || len(cardUserData(t, e, v.ID)) != sent {
		t.Fatalf("steps %v, %d messages, had %d", got, len(cardUserData(t, e, v.ID)), sent)
	}
	if err := e.c.ReviewCard(ctx, v.ID, "gpt-5"); err == nil {
		t.Fatal("a review on a model that isn't Claude")
	}
}

// Stop stops the builder: the card waits on the user, saying it was stopped.
func TestCardStop(t *testing.T) {
	e := cardEnv(t)
	ctx := context.Background()
	v, err := e.c.CreateWorker(ctx, WorkerSpec{Repo: "proj", Title: "Slow", Prompt: "slow", FromUser: true})
	if err != nil {
		t.Fatal(err)
	}
	waitCard(t, e.c, v.ID, func(v ThreadView) bool { return v.InTurn })
	if err := e.c.ReviewCard(ctx, v.ID, ""); err == nil {
		t.Fatal("a review of a card at work")
	}
	if err := e.c.StopCard(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, settled)
	if v.Card.Moved.Why != "Stopped" || !strings.Contains(strings.Join(stepTexts(v.Card), ";"), "Stopped by you") {
		t.Fatalf("card %+v", v.Card)
	}
	if err := e.c.StopCard(ctx, v.ID); err == nil {
		t.Fatal("stopped a card that isn't working")
	}
}

// A card's column follows its thread: whose move it is.
func TestCardColumn(t *testing.T) {
	pr := func(mut func(*forge.PR)) *forge.PR {
		p := &forge.PR{Kind: forge.GitHub, Number: 7, State: forge.StateOpen, Checks: forge.ChecksPending}
		if mut != nil {
			mut(p)
		}
		return p
	}
	for _, c := range []struct {
		name     string
		status   string
		done     bool
		reviewer string
		pr       *forge.PR
		col, why string
	}{
		{"running", StatusRunning, false, "", nil, CardColWorking, "Working"},
		{"starting", StatusStarting, false, "", nil, CardColWorking, "Working"},
		{"queued", StatusQueued, false, "", nil, CardColWorking, "Working"},
		{"question", StatusWaiting, false, "", nil, CardColYou, "Asked a question"},
		{"finished", StatusIdle, false, "", nil, CardColYou, "Finished"},
		{"reviewing", StatusIdle, false, "r", nil, CardColWorking, "Reviewing"},
		{"failed", StatusFailed, false, "", nil, CardColYou, "Failed"},
		{"stopped", StatusInterrupted, false, "", nil, CardColYou, "Stopped"},
		{"pr open", StatusIdle, false, "", pr(nil), CardColWaiting, "Pull request open"},
		{"checks passed", StatusIdle, false, "", pr(func(p *forge.PR) { p.Checks = forge.ChecksPassing }), CardColWaiting, "Pull request open"},
		{"checks failed", StatusIdle, false, "", pr(func(p *forge.PR) { p.Checks = forge.ChecksFailing }), CardColYou, "Checks failed"},
		{"conflicts", StatusIdle, false, "", pr(func(p *forge.PR) { p.Conflicts = true }), CardColYou, "Pull request conflicts"},
		{"pr while working", StatusRunning, false, "", pr(nil), CardColWorking, "Working"},
		{"merged", StatusMerged, false, "", nil, CardColDone, "Merged"},
		{"discarded", StatusDiscarded, false, "", nil, CardColDone, "Discarded"},
		{"marked done", StatusIdle, true, "", nil, CardColDone, "Marked done"},
	} {
		th := &thread{row: store.Thread{Kind: store.KindWorker, Status: c.status}}
		if c.done {
			th.row.DoneAt = time.Now()
		}
		th.parts = []*part{{Part: Part{Repo: "/r", Worktree: "/w", PR: c.pr}}}
		col, why := cardColumnLocked(th, &CardState{Reviewer: c.reviewer})
		if col != c.col || why != c.why {
			t.Errorf("%s: %s (%s), want %s (%s)", c.name, col, why, c.col, c.why)
		}
	}
}

// A card moving column is announced with the change, and its steps say what Solo saw happen.
func TestCardMovesAnnounced(t *testing.T) {
	e := cardEnv(t)
	moves := make(chan string, 20)
	e.c.Subscribe(func(ch Change) {
		if ch.CardTo != "" {
			moves <- ch.CardTo
		}
	})
	v := newCardFor(t, e, "write hello.txt hi there")
	select {
	case to := <-moves:
		if to != CardColYou {
			t.Fatalf("moved to %s", to)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the move wasn't announced")
	}
	e.c.applyPR(v.ID, v.Parts[0].Repo, forge.PR{Kind: forge.GitHub, URL: "https://github.com/acme/proj/pull/7", Number: 7,
		State: forge.StateOpen, Checks: forge.ChecksPending}, "")
	v, _ = e.c.Thread(v.ID)
	if v.Card.Column != CardColWaiting || stepTexts(v.Card)[len(v.Card.Steps)-1] != "Opened PR #7" {
		t.Fatalf("with a pull request: %+v", v.Card)
	}
	if err := e.c.Done(context.Background(), v.ID); err != nil {
		t.Fatal(err)
	}
	if v, _ = e.c.Thread(v.ID); v.Card.Column != CardColDone {
		t.Fatalf("done: %+v", v.Card)
	}
}

// A card from before (a briefer and a reviewer) is moved over on load: its leads are dropped and its
// builder gets a fresh session on today's model, told the task and the last review before the user's
// next message. A worker that wasn't a card becomes one, keeping its session.
func TestCardMigrates(t *testing.T) {
	e := cardEnv(t)
	ctx := context.Background()
	v := newCardFor(t, e, "write hello.txt hi there")
	w, _ := e.c.CreateWorker(ctx, WorkerSpec{Repo: "proj", Title: "Plain", Prompt: "write plain.txt hi"})
	w = waitStatus(t, e.c, w.ID, StatusIdle)
	e.c.mu.Lock()
	b := e.c.threads[v.ID]
	b.row.Card = `{"lead":"old-lead","reviewer":"old-reviewer","phase":"review","review":"✓ Wrote hello.txt.","ask":"write hello.txt hi there","dir":"` + filepath.ToSlash(v.Card.Dir) + `"}`
	b.row.Model = "opus"
	oldSession := b.row.SessionID
	_ = e.c.saveLocked(b)
	p := e.c.threads[w.ID]
	p.row.Card = ""
	plainSession := p.row.SessionID
	_ = e.c.saveLocked(p)
	e.c.mu.Unlock()
	e.c.UpdateSettings(func(s *Settings) { s.WorkerModel = "sonnet" })
	e.c.Close()
	e.c = e.open(t)

	v, _ = e.c.Thread(v.ID)
	if v.Card.Lead != "" || v.Card.Column != CardColYou || v.SessionID == oldSession || v.HasTranscript || v.Model != "sonnet" ||
		!strings.Contains(v.Card.Carry, "write hello.txt hi there") || !strings.Contains(v.Card.Carry, "✓ Wrote hello.txt.") {
		t.Fatalf("moved card %+v, session %s, model %s", v.Card, v.SessionID, v.Model)
	}
	if w, _ = e.c.Thread(w.ID); w.Card == nil || w.Card.Column != CardColYou || w.SessionID != plainSession || w.Card.Ask != "write plain.txt hi" {
		t.Fatalf("plain worker %+v", w.Card)
	}
	// The carry goes before the next message, once; the transcript shows only the message.
	if err := e.c.Send(ctx, v.ID, "write more.txt again"); err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, func(v ThreadView) bool { return settled(v) && strings.Contains(v.Summary, "more.txt") })
	if v.Card.Carry != "" || lastUserText(t, e, v.ID) != "write more.txt again" {
		t.Fatalf("after the message: carry %q, message %q", v.Card.Carry, lastUserText(t, e, v.ID))
	}
}

// extraRepo makes another repository next to proj, with a commit on main, and has Solo find it.
func extraRepo(t *testing.T, e *env, name string) string {
	t.Helper()
	r := filepath.Join(e.root, name)
	os.MkdirAll(r, 0o755)
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"commit", "-q", "--allow-empty", "-m", "init"}} {
		if _, err := git.Run(context.Background(), r, args...); err != nil {
			t.Fatal(err)
		}
	}
	e.c.RescanRepos()
	return r
}

// The builder of a card whose repository Solo only guessed adds the one the task turns out to need, in
// a worktree inside the card's folder on the card's branch, and can then take off the wrong guess: the
// session stays where it is.
func TestCardAddAndRemoveRepo(t *testing.T) {
	e := cardEnv(t)
	ctx := context.Background()
	extraRepo(t, e, "lib")
	v, err := e.c.CreateWorker(ctx, WorkerSpec{Title: "Hello", Prompt: "write hello.txt hi there", FromUser: true})
	if err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, settled)
	dir := v.Card.Dir
	if !v.Card.Picked || dir == "" || v.WorktreePath != filepath.Join(dir, filepath.Base(v.Parts[0].Repo)) || e.c.sessionDir(v.Thread) != dir {
		t.Fatalf("guessed card %+v, worktree %s", v.Card, v.WorktreePath)
	}
	guess, other := filepath.Base(v.Parts[0].Repo), "lib"
	if guess == "lib" {
		other = "proj"
	}
	e.c.mu.Lock()
	b := e.c.threads[v.ID]
	e.c.mu.Unlock()
	text, isErr := e.c.folderTool(b, toolAddRepo, json.RawMessage(`{"repo":"`+other+`"}`))
	if isErr {
		t.Fatal(text)
	}
	v, _ = e.c.Thread(v.ID)
	if len(v.Parts) != 2 || v.Parts[1].Worktree != filepath.Join(dir, other) || v.Parts[1].Branch != v.Parts[0].Branch ||
		!strings.Contains(text, v.Parts[1].Worktree) || e.c.sessionDir(v.Thread) != dir {
		t.Fatalf("after adding: parts %+v, told %q", v.Parts, text)
	}
	if got := stepTexts(v.Card); got[len(got)-1] != "Added "+other {
		t.Fatalf("steps %v", got)
	}
	// Outside its turn, the builder hears of it with its next message.
	if !strings.Contains(v.Card.Folders, "Added "+v.Parts[1].Repo) {
		t.Fatalf("folders note %q", v.Card.Folders)
	}
	// The wrong guess goes: the card works in the other alone, its session where it was.
	if text, isErr = e.c.folderTool(b, toolRemoveRepo, json.RawMessage(`{"repo":"`+guess+`"}`)); isErr {
		t.Fatal(text)
	}
	v, _ = e.c.Thread(v.ID)
	if len(v.Parts) != 1 || filepath.Base(v.Parts[0].Repo) != other || e.c.sessionDir(v.Thread) != dir {
		t.Fatalf("after removing the guess: parts %+v, session in %s", v.Parts, e.c.sessionDir(v.Thread))
	}
	if text, isErr = e.c.folderTool(b, toolRemoveRepo, json.RawMessage(`{"repo":"`+other+`"}`)); !isErr || !strings.Contains(text, "only") {
		t.Fatalf("removing the last repository: %q", text)
	}
	// The note goes before the builder's next message (hidden: the transcript shows only the message).
	if err := e.c.Send(ctx, v.ID, "carry on"); err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, func(v ThreadView) bool { return settled(v) && strings.Contains(v.Summary, "carry on") })
	if !strings.HasPrefix(v.Summary, "echo: "+foldersNote+"- Added ") || !strings.Contains(v.Summary, "Don't work in it.") ||
		lastUserText(t, e, v.ID) != "carry on" {
		t.Fatalf("the builder heard %q", v.Summary)
	}
	if v, _ = e.c.Thread(v.ID); v.Card.Folders != "" {
		t.Fatalf("the note outlived the message: %q", v.Card.Folders)
	}
}

// A card on a repository with no commits yet, as git init leaves one, has no branch to start a
// worktree from, so it works directly in the folder, like one outside git. Its review compares
// snapshots of the folder, which Changes and Diff show too.
func TestCardOnRepoWithNoCommits(t *testing.T) {
	e := cardEnv(t)
	ctx := context.Background()
	fresh := filepath.Join(e.root, "fresh")
	os.MkdirAll(fresh, 0o755)
	if _, err := git.Run(ctx, fresh, "init", "-q", "-b", "master"); err != nil {
		t.Fatal(err)
	}
	e.c.RescanRepos()
	v, err := e.c.CreateWorker(ctx, WorkerSpec{Repo: "fresh", Title: "Hello", Prompt: "write hello.txt hi there", FromUser: true})
	if err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, settled)
	if !v.InPlace || v.HasWorktree || v.Branch != "" || v.Error != "" || !v.HasSnapshot || v.Card.Dir != "" {
		t.Fatalf("thread %+v", v)
	}
	if b, err := os.ReadFile(filepath.Join(fresh, "hello.txt")); err != nil || string(b) != "hi there\n" {
		t.Fatalf("hello.txt %q %v", b, err)
	}
	names := map[string]bool{}
	for _, tool := range e.c.openParams(v.Thread).MCPTools {
		names[tool.Name] = true
	}
	if names[toolAddRepo] {
		t.Fatal("a card in place can add repositories")
	}
	if err := e.c.ReviewCard(ctx, v.ID, ""); err != nil {
		t.Fatal(err)
	}
	var reviewerID string
	for _, th := range e.c.Threads() {
		if th.Kind == store.KindLead {
			reviewerID = th.ID
		}
	}
	told := cardUserData(t, e, reviewerID)
	gitDir := e.c.snaps.GitDir(fresh)
	if len(told) == 0 || !strings.Contains(told[0].Text, "git --git-dir='"+gitDir+"' diff "+v.Parts[0].Snapshot+" ") {
		t.Fatalf("the reviewer wasn't told how to see the changes: %+v", told)
	}
	waitCard(t, e.c, v.ID, func(v ThreadView) bool { return settled(v) && v.Card.Reviewer == "" })
	fc, err := e.c.Changes(ctx, v.ID)
	if err != nil || len(fc) != 1 || fc[0].Path != "hello.txt" || fc[0].Status != "A" {
		t.Fatalf("changes %+v %v", fc, err)
	}
	if err := e.c.Done(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(fresh, "hello.txt")); err != nil {
		t.Fatal("Done touched the folder:", err)
	}
}

// The screenshots in the builder's report are kept on the card, to show with it.
func TestCardKeepsBuilderShots(t *testing.T) {
	e := cardEnv(t)
	shot := filepath.Join(e.root, "after shot.png")
	writePNG(t, shot, 40, 20)
	v := newCardFor(t, e, "Done. ![the form after](<"+filepath.ToSlash(shot)+">)")
	if len(v.Card.Shots) != 1 || v.Card.Shots[0].Alt != "the form after" ||
		filepath.Dir(v.Card.Shots[0].Path) != filepath.Join(e.dataDir, "attachments") {
		t.Fatalf("shots %+v", v.Card.Shots)
	}
}

// The user's message to a card that is done reopens it: discarded, it gets a new worktree, and its
// builder works again.
func TestCardReopensOnMessage(t *testing.T) {
	e := cardEnv(t)
	ctx := context.Background()
	v := newCardFor(t, e, "write hello.txt hi there")
	if err := e.c.Discard(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	if v, _ = e.c.Thread(v.ID); v.Status != StatusDiscarded || v.Card.Column != CardColDone {
		t.Fatalf("discarded card %s, %+v", v.Status, v.Card)
	}
	if err := e.c.Send(ctx, v.ID, "write more.txt again"); err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, func(v ThreadView) bool { return settled(v) && strings.Contains(v.Summary, "more.txt") })
	if Finished(v.Status) || !v.DoneAt.IsZero() || !v.HasWorktree {
		t.Fatalf("reopened card %s, done at %v, worktree %v", v.Status, v.DoneAt, v.HasWorktree)
	}
	if _, err := os.Stat(filepath.Join(v.WorktreePath, "more.txt")); err != nil {
		t.Fatal("the reply didn't reach the builder:", err)
	}
}

// A card whose own pull request merged is reopened by a message, and stays open: Solo doesn't link the
// merged pull request again and close the card.
func TestCardReopenedAfterItsPRMerged(t *testing.T) {
	gh := fakeGHOwn(t)
	e := cardEnv(t)
	withOrigin(t, e)
	ctx := context.Background()
	v := newCardFor(t, e, "write hello.txt hi there")
	mergedByOwnPR(t, e, gh, v.ID, 17)
	if err := e.c.Send(ctx, v.ID, "write more.txt again"); err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, func(v ThreadView) bool { return settled(v) && strings.Contains(v.Summary, "more.txt") })
	e.c.countChanges(v.ID)
	v, _ = e.c.Thread(v.ID)
	if Finished(v.Status) || !v.DoneAt.IsZero() || !v.HasWorktree || v.PR != nil {
		t.Fatalf("reopened card %s, done at %v, worktree %v, PR %+v", v.Status, v.DoneAt, v.HasWorktree, v.PR)
	}
}

// A thread marked done is reopened by the user's message too.
func TestDoneThreadReopensOnMessage(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	v, err := e.c.CreateWorker(ctx, WorkerSpec{Repo: "proj", Title: "Hello", Prompt: "write hello.txt hi"})
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, e.c, v.ID, StatusIdle)
	if err := e.c.Done(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.c.Send(ctx, v.ID, "write more.txt again"); err != nil {
		t.Fatal(err)
	}
	v = waitStatus(t, e.c, v.ID, StatusIdle)
	if !v.DoneAt.IsZero() || v.Summary != "wrote more.txt" {
		t.Fatalf("thread %s, done at %v, summary %q", v.Status, v.DoneAt, v.Summary)
	}
}

func TestCheckModel(t *testing.T) {
	for _, c := range []struct{ model, effort, wantModel, wantEffort string }{
		{"", "", "", ""},
		{"Fable", "High", "fable", "high"},
		{" opus ", "", "opus", ""},
		{"sonnet[1m]", "max", "sonnet[1m]", "max"},
		{"claude-fable-5-2", "xhigh", "claude-fable-5-2", "xhigh"},
		{"us.anthropic.claude-opus-5-5-v1:0", "", "us.anthropic.claude-opus-5-5-v1:0", ""},
		{"", "low", "", "low"},
	} {
		m, e, err := CheckModel(c.model, c.effort)
		if err != nil || m != c.wantModel || e != c.wantEffort {
			t.Errorf("CheckModel(%q, %q) = %q, %q, %v", c.model, c.effort, m, e, err)
		}
	}
	for _, c := range [][2]string{{"gpt-5", ""}, {"claude", ""}, {"claude-", ""}, {"Claude-", ""}, {"claude-5-5", ""}, {"us.anthropic.claude", ""}, {"fable high", ""}, {"Fable High", ""}, {"", "extreme"}, {"opus", "default"}} {
		if _, _, err := CheckModel(c[0], c[1]); err == nil {
			t.Errorf("CheckModel(%q, %q) took it", c[0], c[1])
		}
	}
}

func TestCardModel(t *testing.T) {
	s := Settings{OrchestratorModel: "opus", OrchestratorEffort: "high"}
	if m, e := s.CardModel(CardReviewer); m != "opus" || e != "high" {
		t.Fatalf("default reviewer %s/%s", m, e)
	}
	s.CardReviewModel = "fable"
	if m, e := s.CardModel(CardReviewer); m != "fable" || e != "" {
		t.Fatalf("reviewer %s/%s", m, e)
	}
	if got := s.CardPrompt(CardReviewer); got != DefaultCardReviewerPrompt {
		t.Fatal("the default reviewer prompt")
	}
	s.CardReviewPrompt = "Review tersely."
	if got := s.CardPrompt(CardReviewer); got != "Review tersely." {
		t.Fatalf("the user's reviewer prompt: %q", got)
	}
}

// A multi-repository card's worktrees are in its folder, where its session runs, and Restore puts them
// back there.
func TestMultiRepoThreadLayout(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	extraRepo(t, e, "lib")
	v, err := e.c.CreateWorker(ctx, WorkerSpec{Repos: []string{"proj", "lib"}, Title: "Both", Prompt: "write proj/a.txt hi"})
	if err != nil {
		t.Fatal(err)
	}
	v = waitStatus(t, e.c, v.ID, StatusIdle)
	dir := v.Card.Dir
	check := func(when string) {
		t.Helper()
		if e.c.sessionDir(v.Thread) != dir || v.Dir != dir || e.c.threadDir(v.Thread) != dir || len(e.c.openParams(v.Thread).AdditionalDirectories) != 0 {
			t.Fatalf("%s: session in %s, view dir %s, want %s", when, e.c.sessionDir(v.Thread), v.Dir, dir)
		}
		for i, name := range []string{"proj", "lib"} {
			if v.Parts[i].Worktree != filepath.Join(dir, name) {
				t.Fatalf("%s: part %+v", when, v.Parts[i].Part)
			}
		}
	}
	check("made")
	if err := e.c.Done(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.c.Restore(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	v, _ = e.c.Thread(v.ID)
	check("restored")
}

// The reviewer is shown the commands the builder ran after its last edit since it was last messaged,
// with how they ended, and nothing that ran before that edit.
func TestBuilderRuns(t *testing.T) {
	bash := func(id, cmd, result string, isErr, done bool) *store.Item {
		in, _ := json.Marshal(map[string]any{"command": cmd})
		return item(ItemTool, ToolData{ID: id, Name: "Bash", Input: in, Result: result, IsError: isErr, Done: done})
	}
	edit := item(ItemTool, ToolData{Name: "Edit", Input: json.RawMessage(`{"file_path":"/w/a.go"}`), Done: true})
	items := []*store.Item{
		item(ItemUser, UserData{Text: "an earlier brief"}),
		bash("1", "go test ./old", "ok old", false, true),
		item(ItemUser, UserData{Text: "the latest brief"}),
		bash("2", "go test ./before-edit", "ok before", false, true),
		edit,
		bash("3", "go build ./...", "", false, true),
		bash("4", "go test ./internal/x", "FAIL x", true, true),
		bash("5", "go test ./internal/y", "Command running in background", false, true),
		item(ItemTask, TaskData{ToolUseID: "5", Status: "completed", Background: true}),
	}
	got := builderRuns(items)
	for _, want := range []string{"$ go build ./...", "$ go test ./internal/x\n(failed) FAIL x", "$ go test ./internal/y\n(it ran in the background and completed"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	for _, not := range []string{"./old", "before-edit"} {
		if strings.Contains(got, not) {
			t.Errorf("%q is listed:\n%s", not, got)
		}
	}
	if got := builderRuns(items[:5]); got != "" {
		t.Errorf("runs before the last edit are listed: %q", got)
	}
}

func item(kind string, data any) *store.Item {
	b, _ := json.Marshal(data)
	return &store.Item{Kind: kind, Data: b}
}
