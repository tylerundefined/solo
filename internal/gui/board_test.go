package gui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tyler-builds/jamb/access"
	"github.com/tyler-builds/jamb/ui/uitest"

	"github.com/tyler-builds/solo/internal/core"
	"github.com/tyler-builds/solo/internal/forge"
	"github.com/tyler-builds/solo/internal/store"
)

// boardDemo gives the demo threads their cards: each in its column, with the steps it took.
func boardDemo(a *App, f *fakeBackend) {
	at := time.Now().Add(-time.Minute)
	steps := func(texts ...string) []core.CardStep {
		var out []core.CardStep
		for i, s := range texts {
			out = append(out, core.CardStep{Text: s, By: core.CardByBuilder, At: at.Add(time.Duration(i) * time.Second)})
		}
		return out
	}
	cards := map[string]core.CardState{
		"a1f3c9d2-oauth": {Column: core.CardColWorking, Moved: core.CardMove{Why: "Working", At: at},
			Steps: steps("Found the dropped retry in refresh.ts", "Added one retry on 401", "Wrote a test for an expired token"),
			Now:   "Running the auth test suite", Ask: "OAuth tokens aren't refreshed when they expire mid-request. Fix it."},
		"b7e21a90-limit": {Column: core.CardColYou, Moved: core.CardMove{Why: "Asked a question", At: at},
			Steps: steps("Read the upload handler", "Drafted a limiter interface")},
		"c3d4e5f6-forms": {Column: core.CardColYou, Moved: core.CardMove{Why: "Finished", At: at},
			Steps: steps("Read the settings page", "Moved 4 forms to the Form components", "Deleted LegacyField", "Ran the web tests: 214 pass", "Report ready")},
		"d9a8b7c6-flaky": {Column: core.CardColYou, Moved: core.CardMove{Why: "Failed", At: at},
			Steps: steps("Reproduced the flake 3 times in 20", "Froze the clock in the worker test", "Failed: 2 of 148 tests")},
		"e1e2e3e4-readme":   {Column: core.CardColWorking, Moved: core.CardMove{Why: "Working", At: at}},
		"b1b2b3b4-paginate": {Column: core.CardColWaiting, Moved: core.CardMove{Why: "Pull request open", At: at}, Steps: steps("Added cursor pagination", "Opened PR #142")},
		"c1c2c3c4-csv":      {Column: core.CardColYou, Moved: core.CardMove{Why: "Checks failed", At: at}, Steps: steps("Added CSV export", "Opened PR #88", "Checks failed")},
	}
	for i := range f.threads {
		th := &f.threads[i]
		if cs, ok := cards[th.ID]; ok {
			th.Card = &cs
		}
	}
	a.cfg.Set(f.Settings())
	a.setThreads(f.Threads())
}

// setThread changes one of f's threads.
func setThread(f *fakeBackend, id string, change func(th *core.ThreadView)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.threads {
		if f.threads[i].ID == id {
			change(&f.threads[i])
		}
	}
}

func (f *fakeBackend) reviewedList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reviewed)
}

func (f *fakeBackend) stoppedList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.stopped)
}

func worker(id, status string) core.ThreadView {
	return core.ThreadView{Thread: store.Thread{ID: id, Kind: store.KindWorker, Status: status}, IsWorker: true}
}

// The board shows a card where its card says; a thread without one (a sample's) goes by its status.
func TestBoardColumn(t *testing.T) {
	carded := worker("a", core.StatusIdle)
	carded.Card = &core.CardState{Column: core.CardColWaiting}
	if got := boardColumn(carded); got != colWaiting {
		t.Errorf("card in Waiting: %s", got)
	}
	pr := worker("p", core.StatusIdle)
	pr.PR = &forge.PR{State: forge.StateOpen}
	pr.Parts = []core.PartView{{Part: core.Part{PR: pr.PR}}}
	for _, c := range []struct {
		th   core.ThreadView
		want string
	}{
		{worker("r", core.StatusRunning), colWorking},
		{worker("q", core.StatusQueued), colWorking},
		{worker("w", core.StatusWaiting), colYou},
		{worker("f", core.StatusFailed), colYou},
		{worker("i", core.StatusIdle), colYou},
		{pr, colWaiting},
		{worker("m", core.StatusMerged), colDone},
	} {
		if got := boardColumn(c.th); got != c.want {
			t.Errorf("%s (%s): %s, want %s", c.th.ID, c.th.Status, got, c.want)
		}
	}
}

// The window is one screen: the todos and Solo's chat on the left, and three columns on the right
// (Working, Your turn, Landing), with no To do column and no rail.
func TestBoardBesideSoloChat(t *testing.T) {
	f := demoBackend()
	a := New(f)
	boardDemo(a, f)
	u := uitest.New(t, a.Root, uitest.Size(1440, 900))
	defer u.Close()
	u.Settle()
	for _, key := range []string{"orch-draft-area", "board-col-working", "board-col-you", "board-col-landing",
		"card-a1f3c9d2-oauth", "card-c3d4e5f6-forms", "card-b1b2b3b4-paginate"} {
		if !u.Has(key) {
			t.Errorf("no %s", key)
		}
	}
	for _, key := range []string{"board-col-todo", "board-col-waiting", "rail-filter", "view-toggle", "board-new-task"} {
		if u.Has(key) {
			t.Errorf("%s shows", key)
		}
	}
}

// A card shows its newest steps, oldest first, with how many earlier ones it leaves out; a working
// card's newest is what it does now.
func TestCardShowsSteps(t *testing.T) {
	f := demoBackend()
	a := New(f)
	boardDemo(a, f)
	th, _ := a.thread("c3d4e5f6-forms")
	steps, earlier := a.cardSteps(th)
	var texts []string
	for _, s := range steps {
		texts = append(texts, s.text)
	}
	if earlier != 1 || strings.Join(texts, "|") != "Moved 4 forms to the Form components|Deleted LegacyField|Ran the web tests: 214 pass|Report ready" ||
		!steps[len(steps)-1].newest || steps[0].newest {
		t.Fatalf("steps %q, %d earlier", texts, earlier)
	}
	th, _ = a.thread("a1f3c9d2-oauth")
	steps, _ = a.cardSteps(th)
	if last := steps[len(steps)-1]; last.text != "Running the auth test suite" || !last.newest {
		t.Fatalf("working card's newest step %+v", last)
	}
	u := uitest.New(t, a.Root, uitest.Size(1440, 900))
	defer u.Close()
	u.Settle()
	text := u.Get("card-c3d4e5f6-forms").Text()
	for _, want := range []string{"+1 earlier", "Report ready", "Deleted LegacyField"} {
		if !strings.Contains(text, want) {
			t.Errorf("the card doesn't say %q: %q", want, text)
		}
	}
	if strings.Contains(text, "Read the settings page") {
		t.Errorf("the card shows a step it leaves out: %q", text)
	}
}

// A card opens over the columns right of its own, and stays there; a card in Landing, the last, opens
// over the ones left of it. Review is there for a finished card, and Stop for one at work.
func TestCardOpensBesideItsColumn(t *testing.T) {
	f := demoBackend()
	a := New(f)
	boardDemo(a, f)
	u := uitest.New(t, a.Root, uitest.Size(1440, 900))
	defer u.Close()
	u.Settle()

	u.Click("card-c3d4e5f6-forms")
	u.Settle()
	if a.openID.Peek() != "c3d4e5f6-forms" || a.openCol.Peek() != colYou || !u.Has("card-panel") || !u.Has("thread-panel-c3d4e5f6-forms") {
		t.Fatalf("open %q beside %q, panel %v", a.openID.Peek(), a.openCol.Peek(), u.Has("card-panel"))
	}
	panel, you := u.Get("card-panel").Bounds(), u.Get("board-col-you").Bounds()
	if panel.X < you.Right() || u.Has("board-col-landing") || !u.Has("board-col-working") {
		t.Fatalf("the card is at %v beside Your turn at %v; Landing shown %v", panel, you, u.Has("board-col-landing"))
	}
	if panel.W < cardPanelLeast || panel.Right() > 1440 {
		t.Fatalf("the card is %v wide", panel.W)
	}
	if !u.Has("card-review") || u.Has("card-stop") {
		t.Fatalf("a finished card: review %v, stop %v", u.Has("card-review"), u.Has("card-stop"))
	}
	u.Click("card-review")
	u.Settle()
	for i := 0; i < 100 && len(f.reviewedList()) == 0; i++ {
		u.Advance(20 * time.Millisecond)
		time.Sleep(10 * time.Millisecond)
	}
	if got := f.reviewedList(); len(got) != 1 || got[0] != "c3d4e5f6-forms " {
		t.Fatalf("reviews asked %q", got)
	}
	// It stays where it opened while the card moves.
	setThread(f, "c3d4e5f6-forms", func(th *core.ThreadView) { th.Card.Column = colWorking })
	a.setThreads(f.Threads())
	u.Settle()
	if a.openCol.Peek() != colYou {
		t.Fatalf("the open card moved to %s", a.openCol.Peek())
	}
	u.Press("Escape")
	u.Settle()
	if a.openID.Peek() != "" || u.Has("card-panel") {
		t.Fatal("Escape didn't close the card")
	}

	a.openCard("a1f3c9d2-oauth")
	u.Settle()
	if !u.Has("card-stop") || u.Has("card-review") {
		t.Fatalf("a working card: stop %v, review %v", u.Has("card-stop"), u.Has("card-review"))
	}
	u.Click("card-stop")
	for i := 0; i < 100 && len(f.stoppedList()) == 0; i++ {
		u.Advance(20 * time.Millisecond)
		time.Sleep(10 * time.Millisecond)
	}
	if got := f.stoppedList(); !slices.Equal(got, []string{"a1f3c9d2-oauth"}) {
		t.Fatalf("stopped %q", got)
	}
	a.closeThread()

	setThread(f, "f0f0f0f0-gobump", func(th *core.ThreadView) {
		th.Card = &core.CardState{Column: colDone, Moved: core.CardMove{Why: "Merged", At: time.Now()}}
	})
	a.setThreads(f.Threads())
	a.openCard("f0f0f0f0-gobump")
	u.Settle()
	if a.openCol.Peek() != colDone || !u.Has("card-panel") {
		t.Fatalf("a done card opens beside %q", a.openCol.Peek())
	}
	panel, landing := u.Get("card-panel").Bounds(), u.Get("board-col-landing").Bounds()
	if panel.Right() > landing.X || u.Has("board-col-working") {
		t.Fatalf("the done card is at %v, Landing at %v", panel, landing)
	}
}

// The Review button's menu reviews once on another model.
func TestReviewWithAnotherModel(t *testing.T) {
	f := demoBackend()
	a := New(f)
	boardDemo(a, f)
	u := uitest.New(t, a.Root, uitest.Size(1440, 900))
	defer u.Close()
	a.openCard("c3d4e5f6-forms")
	u.Settle()
	u.Get("card-review").ByRole(access.RoleButton, "More options").Click()
	u.Settle()
	u.ByName("Review with Haiku").Click()
	for i := 0; i < 100 && len(f.reviewedList()) == 0; i++ {
		u.Advance(20 * time.Millisecond)
		time.Sleep(10 * time.Millisecond)
	}
	if got := f.reviewedList(); len(got) != 1 || got[0] != "c3d4e5f6-forms haiku" {
		t.Fatalf("reviews asked %q", got)
	}
}

// A review in a card's conversation shows its findings, and the message that gave them to the builder
// doesn't show again.
func TestReviewInConversation(t *testing.T) {
	f := demoBackend()
	a := New(f)
	boardDemo(a, f)
	f.add("c3d4e5f6-forms", core.ItemReview, core.ReviewData{Model: "Opus", Saw: []string{"The task", "The diff"},
		Findings: []core.ReviewFinding{{Severity: core.ReviewMust, File: "settings/Profile.tsx", Line: 41, Text: "onChange drops the validation errors."}}})
	f.add("c3d4e5f6-forms", core.ItemUser, core.UserData{Text: "A code review of your work (Opus): …", Synthetic: true, From: core.FromSolo})
	u := uitest.New(t, a.Root, uitest.Size(1440, 900))
	defer u.Close()
	a.openCard("c3d4e5f6-forms")
	u.Settle()
	text := u.Get("thread-panel-c3d4e5f6-forms").Text()
	for _, want := range []string{"Code review", "Must fix", "settings/Profile.tsx:41", "onChange drops the validation errors."} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in the card:\n%s", want, text)
		}
	}
	if strings.Contains(text, "A code review of your work") {
		t.Error("the builder's copy of the review shows")
	}
}

// Landing's finished cards sit under the ones on their way in, and clear all at once, or a card at a
// time; cleared cards stay in History.
func TestBoardClearDone(t *testing.T) {
	f := demoBackend()
	a := New(f)
	now := time.Now()
	setThread(f, "f0f0f0f0-gobump", func(th *core.ThreadView) {
		th.Status, th.DoneAt = core.StatusMerged, now.Add(-time.Hour)
		th.Card = &core.CardState{Column: colDone}
	})
	boardDemo(a, f)
	u := uitest.New(t, a.Root, uitest.Size(1440, 900))
	defer u.Close()
	u.Settle()
	if !u.Has("card-f0f0f0f0-gobump") || !u.Has("board-done-clear") {
		t.Fatal("no done card, or no Clear")
	}
	done, waiting, landing := u.Get("card-f0f0f0f0-gobump").Bounds(), u.Get("card-b1b2b3b4-paginate").Bounds(), u.Get("board-col-landing").Bounds()
	if done.X < landing.X || done.Right() > landing.Right() || done.Y < waiting.Bottom() {
		t.Fatalf("the done card %v isn't under the waiting one %v in Landing %v", done, waiting, landing)
	}
	u.Click("board-done-clear")
	u.Settle()
	for i := 0; i < 50 && u.Has("card-f0f0f0f0-gobump"); i++ {
		u.Advance(20 * time.Millisecond)
		time.Sleep(10 * time.Millisecond)
		u.Settle()
	}
	if u.Has("card-f0f0f0f0-gobump") {
		t.Fatal("Clear left the card")
	}
}

func TestClearedFromBoard(t *testing.T) {
	at := time.Now()
	th := worker("a", core.StatusMerged)
	th.DoneAt = at
	if clearedFromBoard(core.Settings{}, th) {
		t.Error("cleared with nothing cleared")
	}
	if !clearedFromBoard(core.Settings{BoardClearedAt: at.Add(time.Second)}, th) {
		t.Error("not cleared by a later Clear")
	}
	if !clearedFromBoard(core.Settings{BoardClearedCards: map[string]string{"a": at.Format(time.RFC3339Nano)}}, th) {
		t.Error("not cleared on its own")
	}
	th.DoneAt = at.Add(time.Minute)
	if clearedFromBoard(core.Settings{BoardClearedCards: map[string]string{"a": at.Format(time.RFC3339Nano)}}, th) {
		t.Error("finished again after being cleared, and still cleared")
	}
}

// The todos are above Solo's chat: Start adds one as a card, which shows at the top of Working while
// Solo places it.
func TestTodosStartCards(t *testing.T) {
	f := demoBackend()
	f.todos = []core.Todo{{ID: "t1", Text: "Look into the slow dashboard query"}}
	a := New(f)
	boardDemo(a, f)
	u := uitest.New(t, a.Root, uitest.Size(1440, 900))
	defer u.Close()
	u.Settle()
	if !u.Has("board-todos") || !u.Has("todo-t1") {
		t.Fatal("no todos above the chat")
	}
	wait := make(chan struct{})
	f.mu.Lock()
	f.createWait = wait
	f.mu.Unlock()
	a.startTask("Look into the slow dashboard query", nil, "t1")
	u.Settle()
	if !u.Has("card-adding-1") {
		t.Fatal("no card while Solo places the task")
	}
	adding, working := u.Get("card-adding-1").Bounds(), u.Get("board-col-working").Bounds()
	if adding.X < working.X || adding.Right() > working.Right() {
		t.Fatalf("the adding card is at %v, outside Working %v", adding, working)
	}
	close(wait)
	var created []core.WorkerSpec
	for i := 0; i < 100 && len(created) == 0; i++ {
		u.Advance(20 * time.Millisecond)
		time.Sleep(10 * time.Millisecond)
		f.mu.Lock()
		created = slices.Clone(f.created)
		f.mu.Unlock()
	}
	if len(created) != 1 || created[0].Prompt != "Look into the slow dashboard query" || !created[0].FromUser {
		t.Fatalf("created %+v", created)
	}
}

// A collapsed card is one line: its status, title, newest step and time.
func TestBoardCollapseCard(t *testing.T) {
	f := demoBackend()
	a := New(f)
	boardDemo(a, f)
	f.settings.BoardCollapsed = []string{"c3d4e5f6-forms"}
	a.cfg.Set(f.Settings())
	u := uitest.New(t, a.Root, uitest.Size(1440, 900))
	defer u.Close()
	u.Settle()
	text := u.Get("card-c3d4e5f6-forms").Text()
	if !strings.Contains(text, "Report ready") || strings.Contains(text, "Deleted LegacyField") {
		t.Fatalf("collapsed card %q", text)
	}
}
