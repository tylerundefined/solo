package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tyler-builds/solo/internal/agent"
	"github.com/tyler-builds/solo/internal/agent/agenttest"
	"github.com/tyler-builds/solo/internal/core"
	"github.com/tyler-builds/solo/internal/git"
)

func TestMain(m *testing.M) {
	if agenttest.Main() {
		return
	}
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "Test", "GIT_AUTHOR_EMAIL": "test@example.com",
		"GIT_COMMITTER_NAME": "Test", "GIT_COMMITTER_EMAIL": "test@example.com",
	} {
		os.Setenv(k, v)
	}
	UpdateDelay = 50 * time.Millisecond
	RetryDelay = 100 * time.Millisecond
	os.Exit(m.Run())
}

func setup(t *testing.T) (*core.Core, *Orchestrator) {
	t.Helper()
	root := t.TempDir()
	repo := filepath.Join(root, "web")
	os.MkdirAll(repo, 0o755)
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"commit", "-q", "--allow-empty", "-m", "init"}} {
		if _, err := git.Run(context.Background(), repo, args...); err != nil {
			t.Fatal(err)
		}
	}
	dataDir := t.TempDir()
	c, err := core.New(core.Config{DataDir: dataDir, ClaudePath: agenttest.ClaudePath(),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	c.UpdateSettings(func(s *core.Settings) { s.Folders = []string{root} })
	o, err := New(c, dataDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c, o
}

func call(t *testing.T, o *Orchestrator, name string, args any) string {
	t.Helper()
	raw, _ := json.Marshal(args)
	out, isErr := o.handleTool(context.Background(), core.OrchestratorID, name, raw)
	if isErr {
		t.Fatalf("%s: %s", name, out)
	}
	return out
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			if dbg != nil {
				dbg()
			}
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

var dbg func()

func onlyWorker(c *core.Core) core.ThreadView {
	for _, v := range c.Threads() {
		if v.IsWorker {
			return v
		}
	}
	return core.ThreadView{}
}

func syntheticMessages(c *core.Core) []string {
	items, _ := c.Items(context.Background(), core.OrchestratorID, 0)
	var out []string
	for _, it := range items {
		var d core.UserData
		if it.Kind == core.ItemUser && it.Decode(&d) == nil && d.Synthetic {
			out = append(out, d.Text)
		}
	}
	return out
}

func TestToolsDriveAWorker(t *testing.T) {
	c, o := setup(t)
	if out := call(t, o, "list_repos", map[string]any{}); !strings.Contains(out, "web") || !strings.Contains(out, "branch main") {
		t.Fatalf("list_repos: %s", out)
	}
	out := call(t, o, "spawn_thread", map[string]any{"repo": "web", "title": "Add readme", "prompt": "write README.md hello"})
	if !strings.Contains(out, `"Add readme"`) {
		t.Fatalf("spawn: %s", out)
	}
	eventually(t, "worker idle", func() bool { v := onlyWorker(c); return v.Status == core.StatusIdle && !v.InTurn })
	w := onlyWorker(c)

	if out := call(t, o, "list_threads", map[string]any{}); !strings.Contains(out, w.ID[:8]) || !strings.Contains(out, "idle") {
		t.Fatalf("list_threads: %s", out)
	}
	got := call(t, o, "get_thread", map[string]any{"id": w.ID[:8]})
	for _, want := range []string{"Status: idle", "README.md (+1 -0)", "wrote README.md", "[Tool Write]"} {
		if !strings.Contains(got, want) {
			t.Fatalf("get_thread lacks %q:\n%s", want, got)
		}
	}
	if d := call(t, o, "get_diff", map[string]any{"id": w.ID}); !strings.Contains(d, "+hello") {
		t.Fatalf("diff: %s", d)
	}
	for _, want := range []string{"Board: Your turn (Finished)", "Steps, oldest first:\n- wrote README.md"} {
		if !strings.Contains(got, want) {
			t.Fatalf("get_thread lacks %q:\n%s", want, got)
		}
	}
	// Solo steers the card with the tools its buttons use.
	if out := call(t, o, "review_card", map[string]any{"id": w.ID[:8]}); !strings.Contains(out, "Reviewing") {
		t.Fatalf("review_card: %s", out)
	}
	eventually(t, "review done", func() bool { v := onlyWorker(c); return v.Card.Reviewer == "" && v.Card.Column == core.CardColYou })
	if out := call(t, o, "rename_card", map[string]any{"id": w.ID[:8], "title": "Readme"}); !strings.Contains(out, "Renamed") || onlyWorker(c).Title != "Readme" {
		t.Fatalf("rename_card: %s", out)
	}
	if out, isErr := o.handleTool(context.Background(), core.OrchestratorID, "close_card", []byte(`{"id":"`+w.ID[:8]+`","how":"maybe"}`)); !isErr {
		t.Fatalf("close_card with a bad how: %s", out)
	}
	if out := call(t, o, "close_card", map[string]any{"id": w.ID[:8], "how": "done"}); !strings.Contains(out, "Done") {
		t.Fatalf("close_card: %s", out)
	}
	if v, _ := c.Thread(w.ID); v.Card.Column != core.CardColDone {
		t.Fatalf("closed card %+v", v.Card)
	}

	// Errors go back to the model, not up the stack.
	if out, isErr := o.handleTool(context.Background(), core.OrchestratorID, "get_thread", []byte(`{"id":"nope"}`)); !isErr {
		t.Fatalf("unknown thread: %s", out)
	}
	if _, isErr := o.handleTool(context.Background(), w.ID, "list_repos", nil); !isErr {
		t.Fatal("a worker used orchestrator tools")
	}
}

func TestAnswerQuestionForWorker(t *testing.T) {
	c, o := setup(t)
	o.SetUpdates(false)
	call(t, o, "spawn_thread", map[string]any{"repo": "web", "title": "Q", "prompt": "ask"})
	eventually(t, "question", func() bool { return onlyWorker(c).PendingAsk })
	w := onlyWorker(c)
	if got := call(t, o, "get_thread", map[string]any{"id": w.ID}); !strings.Contains(got, `Tabs or spaces? Options: "Tabs" (t); "Spaces" (s)`) {
		t.Fatalf("get_thread:\n%s", got)
	}
	call(t, o, "answer_question", map[string]any{"id": w.ID, "answers": map[string]string{"Tabs or spaces?": "Tabs"}})
	eventually(t, "worker idle", func() bool { v := onlyWorker(c); return v.Status == core.StatusIdle && !v.InTurn })
	if s := onlyWorker(c).Summary; s != "Tabs" {
		t.Fatalf("summary %q", s)
	}
	// Solo answered it, so it gets no note saying so.
	var notes []string
	if c.State(notesKey, &notes); len(notes) != 0 {
		t.Fatalf("notes after answer_question: %q", notes)
	}
}

func TestLostSessionRecovers(t *testing.T) {
	c, o := setup(t)
	o.SetUpdates(false)
	call(t, o, "spawn_thread", map[string]any{"repo": "web", "title": "L", "prompt": "lose"})
	dbg = func() {
		v := onlyWorker(c)
		t.Logf("status=%s inTurn=%v err=%q summary=%q", v.Status, v.InTurn, v.Error, v.Summary)
		items, _ := c.Items(context.Background(), v.ID, 0)
		for _, it := range items {
			t.Logf("%s %s", it.Kind, it.Data)
		}
	}
	defer func() { dbg = nil }()
	eventually(t, "recovered", func() bool {
		v := onlyWorker(c)
		return v.Status == core.StatusIdle && !v.InTurn && strings.Contains(v.Summary, "Your original task:\nlose")
	})
}

// A folder that isn't in git shows in list_repos and takes a thread that works directly in it, as
// t3code does: its edits land in the folder, and marking it done leaves the folder alone. init_repo
// puts the folder in git.
func TestFolderOutsideGit(t *testing.T) {
	c, o := setup(t)
	vfl := filepath.Join(c.Settings().Folders[0], "vfl")
	os.MkdirAll(vfl, 0o755)
	if err := os.WriteFile(filepath.Join(vfl, "index.html"), []byte("<p>hi</p>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c.RescanRepos()
	if out := call(t, o, "list_repos", nil); !strings.Contains(out, "Not in git") || !strings.Contains(out, "- vfl ("+vfl+")") {
		t.Fatalf("list_repos:\n%s", out)
	}
	raw, _ := json.Marshal(map[string]any{"repos": []string{"vfl", "web"}, "title": "Both", "prompt": "write a.txt x"})
	if out, isErr := o.handleTool(context.Background(), core.OrchestratorID, "spawn_thread", raw); !isErr || !strings.Contains(out, "init_repo") {
		t.Fatalf("spawn_thread across vfl and web: %v %s", isErr, out)
	}
	if out := call(t, o, "spawn_thread", map[string]any{"repo": "vfl", "title": "Subs", "prompt": "write a.txt x"}); !strings.Contains(out, "works directly in the folder") {
		t.Fatalf("spawn_thread: %s", out)
	}
	eventually(t, "the thread to finish", func() bool { return onlyWorker(c).Status == core.StatusIdle })
	v := onlyWorker(c)
	if !v.InPlace || v.Dir != vfl || v.HasWorktree || v.Branch != "" || !v.CanDone || v.CanMerge || v.CanOpenPR {
		t.Fatalf("in-place thread view: %+v", v)
	}
	if b, err := os.ReadFile(filepath.Join(vfl, "a.txt")); err != nil || !strings.Contains(string(b), "x") {
		t.Fatalf("the thread's edit isn't in the folder: %q %v", b, err)
	}
	if err := c.Done(context.Background(), v.ID); err != nil {
		t.Fatal(err)
	}
	if err := c.Restore(context.Background(), v.ID); err != nil {
		t.Fatal(err)
	}
	if err := c.Discard(context.Background(), v.ID); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"index.html", "a.txt"} {
		if _, err := os.Stat(filepath.Join(vfl, f)); err != nil {
			t.Fatalf("%s went away: %v", f, err)
		}
	}
	if out := call(t, o, "init_repo", map[string]any{"folder": "vfl"}); !strings.Contains(out, "is a git repository now") {
		t.Fatalf("init_repo: %s", out)
	}
	if out := call(t, o, "list_repos", nil); strings.Contains(out, "Not in git") || !strings.Contains(out, "vfl ("+vfl+")") {
		t.Fatalf("list_repos after init:\n%s", out)
	}
}

func TestTodoTools(t *testing.T) {
	c, o := setup(t)
	out := call(t, o, "add_todo", map[string]any{"text": "Add a readme"})
	todos := c.Todos(false)
	if len(todos) != 1 || !strings.Contains(out, todos[0].ID) {
		t.Fatalf("add_todo: %s %+v", out, todos)
	}
	id := todos[0].ID
	out = call(t, o, "spawn_thread", map[string]any{"repo": "web", "title": "Add readme", "prompt": "write README.md hello", "todo": id})
	if !strings.Contains(out, "linked to todo") {
		t.Fatalf("spawn with todo: %s", out)
	}
	w := onlyWorker(c)
	if got := call(t, o, "list_todos", map[string]any{}); !strings.Contains(got, `"Add a readme"`) || !strings.Contains(got, w.ID[:8]) {
		t.Fatalf("list_todos: %s", got)
	}
	call(t, o, "update_todo", map[string]any{"id": id, "text": "Add a README", "done": true})
	if len(c.Todos(false)) != 0 {
		t.Fatalf("still open: %+v", c.Todos(false))
	}
	if got := call(t, o, "list_todos", map[string]any{}); !strings.Contains(got, "(none)") || !strings.Contains(got, `"Add a README", threads`) || !strings.Contains(got, "by you") {
		t.Fatalf("list_todos after done: %s", got)
	}
	call(t, o, "remove_todo", map[string]any{"id": id})
	if len(c.Todos(true)) != 0 {
		t.Fatal("remove_todo left it")
	}
}

func TestMemoryTools(t *testing.T) {
	c, o := setup(t)
	out := call(t, o, "remember", map[string]any{"text": "The user prefers squash merges.", "keywords": "merge method pull request"})
	if !strings.Contains(out, "#1") {
		t.Fatalf("remember: %s", out)
	}
	if p := systemPrompt(c); !strings.Contains(p, "#1") || !strings.Contains(p, "squash merges") {
		t.Fatalf("memory missing from the system prompt:\n%s", p)
	}
	if out := call(t, o, "remember", map[string]any{"text": "The user prefers squash merges for pull requests.", "keywords": "merge"}); !strings.Contains(out, "Similar") || !strings.Contains(out, "#1") {
		t.Fatalf("near duplicate not flagged: %s", out)
	}
	if _, isErr := o.handleTool(context.Background(), core.OrchestratorID, "remember", []byte(`{"text":"`+strings.Repeat("x", core.MaxMemoryLen+1)+`","keywords":""}`)); !isErr {
		t.Fatal("saved an overlong memory")
	}

	// recall finds memories by their keywords and stems, and the earlier conversation.
	if err := o.Send(context.Background(), "Our deploy window is Fridays after 4pm."); err != nil {
		t.Fatal(err)
	}
	eventually(t, "reply", func() bool {
		v, _ := c.Thread(core.OrchestratorID)
		return !v.InTurn && strings.HasPrefix(v.Summary, "echo:")
	})
	got := call(t, o, "recall", map[string]any{"queries": []string{"merging strategy", "how should PRs land"}})
	if !strings.Contains(got, "#1") || !strings.Contains(got, "#2") {
		t.Fatalf("recall memories: %s", got)
	}
	if got := call(t, o, "recall", map[string]any{"queries": []string{"deploy schedule friday"}}); !strings.Contains(got, "Earlier conversation") || !strings.Contains(got, "User:") || strings.Contains(got, "Threads:") {
		t.Fatalf("recall conversation: %s", got)
	}
	// The third search in one turn is refused.
	if out, isErr := o.handleTool(context.Background(), core.OrchestratorID, "recall", []byte(`{"queries":["deploy"]}`)); !isErr {
		t.Fatalf("third recall allowed: %s", out)
	}
	call(t, o, "forget", map[string]any{"memory_id": 1})
	if p := systemPrompt(c); strings.Contains(p, "#1 ") {
		t.Fatal("forgotten memory still in the prompt")
	}
}

func TestFreshSessionCarriesARecap(t *testing.T) {
	c, o := setup(t)
	o.mu.Lock()
	o.rotateAt = 500 // the fake reports 1000 tokens of context a turn
	o.mu.Unlock()
	call(t, o, "add_todo", map[string]any{"text": "Decide on Redis"})
	before, _ := c.Thread(core.OrchestratorID)
	if err := o.Send(context.Background(), "hello there"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "fresh session", func() bool {
		v, _ := c.Thread(core.OrchestratorID)
		var carry string
		return v.SessionID != before.SessionID && !v.InTurn && c.State(carryKey, &carry) && carry != ""
	})
	var carry string
	c.State(carryKey, &carry)
	for _, want := range []string{"fresh Claude session", "Decide on Redis", "User: hello there"} {
		if !strings.Contains(carry, want) {
			t.Fatalf("recap lacks %q:\n%s", want, carry)
		}
	}
	// A restart keeps the recap for the next message.
	o2, err := New(c, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if o2.carry != carry {
		t.Fatal("recap lost on restart")
	}
	o.mu.Lock()
	o.rotateAt = 1 << 30
	o.mu.Unlock()
	if err := o.Send(context.Background(), "next one"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "reply", func() bool {
		items, _ := c.Items(context.Background(), core.OrchestratorID, 0)
		for _, it := range items {
			var d core.TextData
			if it.Kind == core.ItemAssistant && it.Decode(&d) == nil && strings.Contains(d.Text, "next one") {
				return strings.Contains(d.Text, "fresh Claude session")
			}
		}
		return false
	})
	// The transcript shows the user's words only, with no notice of the fresh session, and the recap
	// is spent.
	items, _ := c.Items(context.Background(), core.OrchestratorID, 0)
	var last core.UserData
	notices := 0
	for _, it := range items {
		switch it.Kind {
		case core.ItemUser:
			it.Decode(&last)
		case core.ItemNotice:
			notices++
		}
	}
	if last.Text != "next one" || last.Synthetic || notices != 0 {
		t.Fatalf("last message %+v, %d notices", last, notices)
	}
	if c.State(carryKey, &carry); carry != "" {
		t.Fatalf("recap not cleared: %q", carry)
	}
}

// Solo's own session runs any Bash command: the allow policy approves every request, with no
// read-only allowlist. Code changes still go to workers by process, so Edit and Write aren't offered.
func TestOrchestratorRunsAnyBash(t *testing.T) {
	_, o := setup(t)
	p := o.openParams()
	if p.ToolPolicy != agent.ToolPolicyAllow {
		t.Fatalf("tool policy = %q, want %q", p.ToolPolicy, agent.ToolPolicyAllow)
	}
	if len(p.BashAllow) != 0 {
		t.Fatalf("bash allowlist = %q, want none", p.BashAllow)
	}
	if !slices.Contains(p.Tools, "Bash") {
		t.Fatalf("tools %q lack Bash", p.Tools)
	}
}

// Solo's own session is offered the Artifact tools, so it can read the claude.ai artifacts the user
// links to. Claude Code turns them on for Solo's entrypoint; a built-in list without them would drop them.
func TestOrchestratorHasArtifactTools(t *testing.T) {
	_, o := setup(t)
	p := o.openParams()
	for _, name := range []string{"Artifact", "ArtifactComments", "ArtifactData"} {
		if !slices.Contains(p.Tools, name) {
			t.Errorf("tools %q lack %s", p.Tools, name)
		}
	}
}

// reopen_thread brings a done thread back on its kept branch when its work hadn't landed, and on a new
// branch from the base when it had none; list_threads and get_thread find done threads first.
func TestReopenThread(t *testing.T) {
	c, o := setup(t)
	o.SetUpdates(false)
	ctx := context.Background()
	repo := filepath.Join(c.Settings().Folders[0], "web")
	thread := func(id string) core.ThreadView { v, _ := c.Thread(id); return v }
	settled := func(title, prompt string) core.ThreadView {
		t.Helper()
		out := call(t, o, "spawn_thread", map[string]any{"repo": "web", "title": title, "prompt": prompt})
		var id string
		for _, v := range c.Threads() {
			if v.IsWorker && v.Title == title {
				id = v.ID
			}
		}
		if id == "" {
			t.Fatalf("spawn: %s", out)
		}
		eventually(t, title+" settled", func() bool {
			v := thread(id)
			return v.Status == core.StatusIdle && !v.InTurn && v.Changed >= 0
		})
		return thread(id)
	}

	kept := settled("Unlanded", "write a.txt x")
	if !kept.Unlanded {
		t.Fatalf("not unlanded: %+v", kept)
	}
	if out, isErr := o.handleTool(ctx, core.OrchestratorID, "reopen_thread", []byte(`{"id":"`+kept.ID[:8]+`"}`)); !isErr || !strings.Contains(out, "isn't done") {
		t.Fatalf("reopened a thread in the list: %v %s", isErr, out)
	}
	if err := c.Done(ctx, kept.ID); err != nil {
		t.Fatal(err)
	}
	if out := call(t, o, "list_threads", map[string]any{}); strings.Contains(out, kept.ID[:8]) {
		t.Fatalf("done thread listed as open:\n%s", out)
	}
	if out := call(t, o, "list_threads", map[string]any{"include_closed": true}); !strings.Contains(out, kept.ID[:8]) || !strings.Contains(out, "marked it done") {
		t.Fatalf("done thread not listed with include_closed:\n%s", out)
	}
	if out := call(t, o, "get_thread", map[string]any{"id": kept.ID[:8]}); !strings.Contains(out, "reopen_thread brings it back: Its branch "+kept.Branch+" was kept") {
		t.Fatalf("get_thread on a done thread:\n%s", out)
	}
	out := call(t, o, "reopen_thread", map[string]any{"id": kept.ID[:8]})
	if !strings.Contains(out, "back in the user's list") || !strings.Contains(out, "kept branch "+kept.Branch) {
		t.Fatalf("reopen kept: %s", out)
	}
	v := thread(kept.ID)
	if v.Status != core.StatusIdle || !v.DoneAt.IsZero() || !v.HasWorktree {
		t.Fatalf("reopened %+v", v)
	}
	if b, err := os.ReadFile(filepath.Join(v.WorktreePath, "a.txt")); err != nil || !strings.Contains(string(b), "x") {
		t.Fatalf("reopened without its work: %q %v", b, err)
	}

	none := settled("Nothing", "just answer")
	if none.Unlanded {
		t.Fatalf("unlanded: %+v", none)
	}
	if err := c.Done(ctx, none.ID); err != nil {
		t.Fatal(err)
	}
	if localBranch(ctx, repo, none.Branch) {
		t.Fatal("done kept a branch with no work")
	}
	out = call(t, o, "reopen_thread", map[string]any{"id": none.ID})
	if !strings.Contains(out, "was gone (it had no work left to land") || !strings.Contains(out, "new branch "+none.Branch+" from main") {
		t.Fatalf("reopen without a branch: %s", out)
	}
	if v := thread(none.ID); v.Status != core.StatusIdle || !v.DoneAt.IsZero() || !localBranch(ctx, repo, none.Branch) {
		t.Fatalf("reopened %+v", v)
	}

}

// list_threads caps closed threads (newest first) but never open ones, and says how many it left out.
func TestListThreadsCapsClosedThreads(t *testing.T) {
	c, o := setup(t)
	o.SetUpdates(false)
	ctx := context.Background()
	var ids []string
	for _, title := range []string{"Old", "New", "Open"} {
		call(t, o, "spawn_thread", map[string]any{"repo": "web", "title": title, "prompt": "just answer"})
		eventually(t, title+" idle", func() bool {
			for _, v := range c.Threads() {
				if v.IsWorker && v.Title == title && v.Status == core.StatusIdle && !v.InTurn && v.Changed >= 0 {
					ids = append(ids, v.ID)
					return true
				}
			}
			return false
		})
	}
	for _, id := range ids[:2] {
		if err := c.Done(ctx, id); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond) // "New" closes after "Old"
	}
	out := call(t, o, "list_threads", map[string]any{"include_closed": true, "limit": 1})
	if !strings.Contains(out, ids[2][:8]) || !strings.Contains(out, ids[1][:8]) || strings.Contains(out, ids[0][:8]) {
		t.Fatalf("limit 1:\n%s", out)
	}
	if !strings.HasSuffix(out, "1 older closed thread(s) not shown; pass a larger limit (up to 100) or days to see them.\n") {
		t.Fatalf("no omitted line:\n%s", out)
	}
	if out := call(t, o, "list_threads", map[string]any{"include_closed": true}); !strings.Contains(out, ids[0][:8]) || strings.Contains(out, "not shown") {
		t.Fatalf("default:\n%s", out)
	}
}

func TestRecentClosed(t *testing.T) {
	now := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
	var closed []core.ThreadView
	for i := range 150 { // one an hour, newest first: i hours ago
		v := core.ThreadView{}
		v.ID = fmt.Sprintf("t%03d", i)
		v.DoneAt = now.Add(-time.Duration(i) * time.Hour)
		closed = append(closed, v)
	}
	old := core.ThreadView{}
	old.ID, old.Status, old.UpdatedAt = "old", core.StatusMerged, now.AddDate(0, 0, -(closedDays+1)) // merged, never marked done
	closed = append(closed, old)
	slices.Reverse(closed) // the order they come in doesn't matter

	ids := func(vs []core.ThreadView) []string {
		var out []string
		for _, v := range vs {
			out = append(out, v.ID)
		}
		return out
	}
	got, omitted := recentClosed(closed, 0, 0, now)
	if len(got) != closedLimit || omitted != len(closed)-closedLimit || got[0].ID != "t000" || got[closedLimit-1].ID != fmt.Sprintf("t%03d", closedLimit-1) {
		t.Fatalf("defaults: %v, %d omitted", ids(got), omitted)
	}
	if got, omitted = recentClosed(closed, 1000, 0, now); len(got) != maxClosedLimit || omitted != len(closed)-maxClosedLimit {
		t.Fatalf("limit above the max: %d shown, %d omitted", len(got), omitted)
	}
	if got, omitted = recentClosed(closed, 5, 0, now); len(got) != 5 || got[4].ID != "t004" {
		t.Fatalf("limit 5: %v", ids(got))
	}
	// One day back holds the 25 closed in the last 24 hours (0 through 24 hours ago).
	if got, omitted = recentClosed(closed, maxClosedLimit, 1, now); len(got) != 25 || omitted != len(closed)-25 {
		t.Fatalf("1 day: %d shown, %d omitted", len(got), omitted)
	}
	// The default 30 days leaves out the merged thread last updated 31 days ago, however high the limit.
	short := append(slices.Clone(closed[:1]), closed[len(closed)-3:]...) // old, t002, t001, t000
	if got, omitted = recentClosed(short, maxClosedLimit, 0, now); len(got) != 3 || omitted != 1 {
		t.Fatalf("30 days: %v, %d omitted", ids(got), omitted)
	}
	if got, _ = recentClosed(short, maxClosedLimit, closedDays+2, now); len(got) != 4 || got[3].ID != "old" {
		t.Fatalf("32 days: %v", ids(got))
	}
}

// Solo passes the user's files on to a thread with files: the thread is told each one's name and path,
// on its prompt and on a message, and its transcript keeps them.
func TestToolsPassFiles(t *testing.T) {
	c, o := setup(t)
	src := filepath.Join(t.TempDir(), "crash report.txt")
	if err := os.WriteFile(src, []byte("panic: nil map"), 0o644); err != nil {
		t.Fatal(err)
	}
	att, err := c.ImportFile(src) // as the user's attachment arrives
	if err != nil {
		t.Fatal(err)
	}
	call(t, o, "spawn_thread", map[string]any{"repo": "web", "title": "Crash", "prompt": "find the crash", "files": []string{att}})
	eventually(t, "worker idle", func() bool { v := onlyWorker(c); return v.Status == core.StatusIdle && !v.InTurn })
	w := onlyWorker(c)
	if !strings.Contains(w.Summary, "- crash report.txt (14 B): "+att) {
		t.Fatalf("the thread was told %q", w.Summary)
	}
	call(t, o, "message_thread", map[string]any{"id": w.ID, "text": "and this one", "files": []string{src}})
	eventually(t, "worker idle again", func() bool {
		v := onlyWorker(c)
		return v.Status == core.StatusIdle && !v.InTurn && strings.Contains(v.Summary, "and this one")
	})
	items, _ := c.Items(context.Background(), w.ID, 0)
	var files []core.FileRef
	for _, it := range items {
		if it.Kind == core.ItemUser {
			var d core.UserData
			it.Decode(&d)
			files = append(files, d.Files...)
		}
	}
	// The file from elsewhere on the machine was copied; the attachment was used as it is.
	if len(files) != 2 || files[0].Path != att || files[1].Path == src || files[1].Name != "crash report.txt" {
		t.Fatalf("the thread's messages have files %+v", files)
	}
	if out, isErr := o.handleTool(context.Background(), core.OrchestratorID, "message_thread",
		[]byte(`{"id":"`+w.ID+`","text":"x","files":["/no/such/file.txt"]}`)); !isErr {
		t.Fatalf("a missing file: %s", out)
	}
}
