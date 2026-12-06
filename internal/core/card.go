//go:build !js

package core

// Board cards. Every worker is a card: one task, one builder session (the worker) that the user and
// Solo both talk to, on the threads' model unless the task names one. Its column on the board is kept
// on the card (CardState.Column) and changes only when the thread does (syncCardLocked, on each change
// notify announces), with why. Its steps are what it did, oldest first: the builder's finished todos
// (TodoWrite, or Claude Code's task tools), the first line of a turn's report when it kept none, and
// Solo's own for a review, a stop, a pull request and a merge. Nothing summarizes them.
//
// A review runs only when the user (or Solo, asked) presses Review (ReviewCard): a fresh, read-only
// session on the reviewer model sees the task, the diff and the builder's last report, never its
// transcript, and ends with its findings (the card's review tool). They are saved in the builder's
// transcript (ItemReview) and sent to it, and the builder replies to each. Stop (StopCard) stops
// whichever is running.
//
// A card in a folder that isn't in git, or has no commits yet, works in the folder itself (Part.InPlace),
// with no branch to diff. Solo snapshots the folder before the builder starts (snapshotInPlace) and again
// at each review, in a repository of its own (git.Snapshots), and the reviewer compares the two.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tyler-builds/solo/internal/agent"
	"github.com/tyler-builds/solo/internal/forge"
	"github.com/tyler-builds/solo/internal/store"
)

// card is the thread's board card, or nil. Call with c.mu held.
func (t *thread) card() *CardState {
	if t.row.Card == "" {
		return nil
	}
	var cs CardState
	if json.Unmarshal([]byte(t.row.Card), &cs) != nil {
		return nil
	}
	return &cs
}

// setCardLocked saves the thread's card. Call with c.mu held.
func (c *Core) setCardLocked(t *thread, cs CardState) {
	raw, _ := json.Marshal(cs)
	t.row.Card = string(raw)
	t.row.UpdatedAt = now()
	if err := c.saveLocked(t); err != nil {
		c.log.Warn("card: save", "thread", t.row.ID, "err", err)
	}
}

// newCard is a new card's state: in Working, with the task. dir is the folder its sessions run in, ""
// for one in place.
func newCard(ask string, files []string, picked bool, dir string) CardState {
	ts := now()
	return CardState{Column: CardColWorking, Moved: CardMove{Why: "Started", At: ts}, Ask: ask, AskFiles: files,
		AskAt: ts, Picked: picked, Dir: dir}
}

// isCardBuilder reports whether the thread is a card's builder: a worker with a card.
func (t *thread) isCardBuilder() bool { return t.row.Kind == store.KindWorker && t.row.Card != "" }

// cardColumnLocked is the column a card's thread is in now, and why it is there. Call with c.mu held.
func cardColumnLocked(t *thread, cs *CardState) (col, why string) {
	st := t.row.Status
	switch {
	case st == StatusMerged:
		return CardColDone, "Merged"
	case st == StatusDiscarded:
		return CardColDone, "Discarded"
	case st == StatusArchived || !t.row.DoneAt.IsZero():
		return CardColDone, "Marked done"
	case cs.Reviewer != "":
		return CardColWorking, "Reviewing"
	case st == StatusWaiting:
		return CardColYou, "Asked a question"
	case Active(st) || st == StatusQueued || t.inTurn || t.resolving:
		return CardColWorking, "Working"
	case st == StatusFailed:
		return CardColYou, "Failed"
	case st == StatusInterrupted:
		return CardColYou, "Stopped"
	}
	open, trouble := false, ""
	for _, p := range t.parts {
		if !p.prOpen() {
			continue
		}
		open = true
		switch {
		case p.PR.Conflicts:
			trouble = "Pull request conflicts"
		case p.PR.Checks == forge.ChecksFailing && trouble == "":
			trouble = "Checks failed"
		}
	}
	v := t.view()
	switch {
	case trouble != "":
		return CardColYou, trouble
	case open && !v.CanOpenPR && !v.CanMergeLocal:
		return CardColWaiting, "Pull request open"
	}
	return CardColYou, "Finished"
}

// syncCardLocked moves a card to the column its thread's state puts it in, with a step for what Solo
// saw happen, and returns the new column ("" when it didn't move). Call with c.mu held.
func (c *Core) syncCardLocked(t *thread) string {
	if !t.isCardBuilder() {
		return ""
	}
	cs := t.card()
	if cs == nil {
		return ""
	}
	col, why := cardColumnLocked(t, cs)
	if cs.Conflicts != "" && col != CardColWorking && why != "Pull request conflicts" && why != "Checks failed" {
		cs.Conflicts = "" // the trouble the builder was asked to fix is gone
		if col == cs.Column && why == cs.Moved.Why {
			c.setCardLocked(t, *cs)
		}
	}
	if col == cs.Column && why == cs.Moved.Why {
		return ""
	}
	moved := col != cs.Column
	cs.Column, cs.Moved = col, CardMove{Why: why, At: now()}
	if col != CardColWorking {
		cs.Now = ""
	}
	switch why {
	case "Merged", "Discarded", "Marked done", "Checks failed":
		cs.addStep(why, CardBySolo)
	case "Pull request conflicts":
		cs.addStep("Pull request conflicts with its base", CardBySolo)
	case "Pull request open":
		for _, p := range t.parts {
			if p.prOpen() {
				cs.addStep(fmt.Sprintf("Opened %s #%d", p.PR.Kind.Noun(), p.PR.Number), CardBySolo)
			}
		}
	case "Failed":
		cs.addStep("Failed: "+firstLine(t.row.Error, 100), CardBySolo)
	}
	c.setCardLocked(t, *cs)
	if !moved {
		return ""
	}
	return col
}

// addStep adds a step, unless it is the step before it again.
func (cs *CardState) addStep(text, by string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	if n := len(cs.Steps); n > 0 && cs.Steps[n-1].Text == text {
		return
	}
	cs.Steps = append(cs.Steps, CardStep{Text: text, By: by, At: now()})
}

// cardStepsMax is how many steps a card keeps: the oldest go first.
const cardStepsMax = 200

// cardTodosLocked takes a builder's todo list as it wrote it (TodoWrite, or TaskCreate and TaskUpdate):
// todos it finished that aren't steps yet join them, in order, and the one in progress is the card's
// Now. Call with c.mu held; true when the card changed.
func (c *Core) cardTodosLocked(t *thread, name string, input json.RawMessage) bool {
	if !t.isCardBuilder() {
		return false
	}
	cs := t.card()
	if cs == nil {
		return false
	}
	var done []string
	nowText, nowSet := "", false
	switch name {
	case "TodoWrite":
		var in struct {
			Todos []struct {
				Content    string `json:"content"`
				Status     string `json:"status"`
				ActiveForm string `json:"activeForm"`
			} `json:"todos"`
		}
		if json.Unmarshal(input, &in) != nil {
			return false
		}
		nowSet = true
		for _, td := range in.Todos {
			switch td.Status {
			case "completed":
				done = append(done, td.Content)
			case "in_progress":
				if nowText == "" {
					nowText = cmpOr(td.ActiveForm, td.Content)
				}
			}
		}
	case "TaskCreate":
		var in struct {
			Subject    string `json:"subject"`
			ActiveForm string `json:"activeForm"`
		}
		if json.Unmarshal(input, &in) != nil {
			return false
		}
		t.tasksMade = append(t.tasksMade, taskMade{subject: in.Subject, active: in.ActiveForm})
		return false
	case "TaskUpdate":
		var in struct {
			TaskID     string `json:"taskId"`
			Status     string `json:"status"`
			Subject    string `json:"subject"`
			ActiveForm string `json:"activeForm"`
		}
		if json.Unmarshal(input, &in) != nil {
			return false
		}
		n, err := strconv.Atoi(strings.TrimPrefix(in.TaskID, "#"))
		var tm taskMade
		if err == nil && n >= 1 && n <= len(t.tasksMade) {
			tm = t.tasksMade[n-1]
		}
		subject, active := cmpOr(in.Subject, tm.subject), cmpOr(in.ActiveForm, tm.active)
		switch in.Status {
		case "completed":
			done = append(done, subject)
			if cs.Now == cmpOr(active, subject) {
				nowSet = true
			}
		case "in_progress":
			nowText, nowSet = cmpOr(active, subject), true
		default:
			return false
		}
	default:
		return false
	}
	changed := false
	for _, d := range done {
		d = firstLine(d, 100)
		if d == "" || slices.ContainsFunc(cs.Steps, func(s CardStep) bool { return s.Text == d && s.By == CardByBuilder }) {
			continue
		}
		cs.addStep(d, CardByBuilder)
		changed = true
	}
	if len(cs.Steps) > cardStepsMax {
		cs.Steps = slices.Clone(cs.Steps[len(cs.Steps)-cardStepsMax:])
	}
	if nowSet && cs.Now != firstLine(nowText, 100) {
		cs.Now, changed = firstLine(nowText, 100), true
	}
	if changed {
		c.setCardLocked(t, *cs)
	}
	return changed
}

// taskMade is a task a builder made with TaskCreate, in order: TaskUpdate names it by its number.
type taskMade struct{ subject, active string }

// cardTurnStartLocked readies a builder's card for a turn: what it adds from now on is this turn's.
// Call with c.mu held.
func cardTurnStartLocked(t *thread) {
	if cs := t.card(); cs != nil && t.isCardBuilder() {
		t.stepsAtTurn = len(cs.Steps)
	}
}

// cardTurnEndLocked readies a builder's card at the end of its turn, before the card moves: its report
// adds the card's screenshots, and a step when its todos added none. Call with c.mu held, once the
// thread has settled.
func (c *Core) cardTurnEndLocked(t *thread) {
	cs := t.card()
	if cs == nil || !t.isCardBuilder() || Active(t.row.Status) {
		return // a question, or background work: not done yet
	}
	report := t.row.Summary
	if shots := c.reportShots(report); len(shots) > 0 {
		cs.Shots = shots
	}
	if t.row.Status == StatusIdle && len(cs.Steps) <= t.stepsAtTurn && report != "" {
		cs.addStep(firstLine(report, 100), CardByBuilder)
	}
	t.stepsAtTurn = len(cs.Steps)
	cs.Now = ""
	c.setCardLocked(t, *cs)
}

// cardTurnEnded acts on the end of a card's turn once everyone has heard of it: a reviewer's findings
// go to the builder (reviewDone); a builder is asked about trouble its pull request came to while it
// worked.
func (c *Core) cardTurnEnded(id string) {
	c.mu.Lock()
	t := c.threads[id]
	if t == nil || c.closed {
		c.mu.Unlock()
		return
	}
	lead := t.row.Kind == store.KindLead
	c.mu.Unlock()
	if lead {
		c.reviewDone(id)
		return
	}
	c.cardPRTrouble(id)
}

// updateCard changes a card (by its builder) and announces it.
func (c *Core) updateCard(builderID string, f func(*CardState)) {
	c.mu.Lock()
	b := c.threads[builderID]
	if b == nil {
		c.mu.Unlock()
		return
	}
	cs := b.card()
	if cs == nil {
		c.mu.Unlock()
		return
	}
	f(cs)
	c.setCardLocked(b, *cs)
	v := c.viewLocked(b)
	c.mu.Unlock()
	c.notify(Change{Kind: ChangeThread, ThreadID: builderID, PrevStatus: v.Status, Status: v.Status})
}

// cardNoteLocked is what a card's builder is told before a message, when there is something to tell:
// what moved it over from the old model (CardState.Carry), and what add_repo and remove_repo changed
// outside its turns (CardState.Folders). Both are cleared. Call with c.mu held.
func (c *Core) cardNoteLocked(t *thread) string {
	cs := t.card()
	if cs == nil || !t.isCardBuilder() || (cs.Carry == "" && cs.Folders == "") {
		return ""
	}
	note := cs.Carry
	if cs.Folders != "" {
		note = joinHidden(note, foldersNote+cs.Folders)
	}
	cs.Carry, cs.Folders = "", ""
	c.setCardLocked(t, *cs)
	return note
}

// foldersNote heads what changed in a card's folders outside the builder's turns.
const foldersNote = "The repositories you work in changed since your last message:\n"

// cardReplyLocked keeps what the user or Solo said to a card, for a reviewer. Call with c.mu held.
func (c *Core) cardReplyLocked(t *thread, text string) {
	cs := t.card()
	if cs == nil || !t.isCardBuilder() || strings.TrimSpace(text) == "" || !t.row.HasTranscript {
		return // the first message is the task itself (CardState.Ask)
	}
	cs.Replies = append(cs.Replies, clipText(strings.TrimSpace(text), 2000))
	if len(cs.Replies) > 10 {
		cs.Replies = cs.Replies[len(cs.Replies)-10:]
	}
	c.setCardLocked(t, *cs)
}

// pickedNote tells the builder of a card whose folders Solo picked from the task's words which they
// are, and what to do when they are wrong. Call with c.mu held.
func (c *Core) pickedNote(b *thread) string {
	var mine, others []string
	for _, p := range b.parts {
		mine = append(mine, p.Repo)
	}
	for _, f := range append(slices.Clone(c.repos), c.plain...) {
		if !slices.Contains(mine, f) {
			others = append(others, f)
		}
	}
	note := fmt.Sprintf("The user didn't say where; Solo picked %s from their words, and it is only a guess.", strings.Join(mine, " and "))
	if len(others) > 0 {
		note += fmt.Sprintf(" The other folders Solo knows: %s. Find where the change actually belongs before you change anything: the symptom may be in one repository and the cause in another, so follow it through the code. If the task needs one of those instead, or as well, add it with add_repo, and take off one it doesn't need with remove_repo. A folder outside git can't join a card: if the task is about one, ask the user.", strings.Join(others, ", "))
	}
	return note
}

// cardRules tell a card's builder how the board shows its work and what its card tools do.
func cardRules(inPlace bool) string {
	rules := `
- You are a card on the user's board in Solo. The user, and Solo (the assistant they chat with), talk
  to you directly; nobody else reads your work first.
- Keep a todo list (TodoWrite) for every task, even a small one, and keep it current: the board shows
  your finished todos as the card's steps, oldest first, and the one in progress as what you are doing
  now. Write each todo in a few words ("Add the settings route", "Write the expired-token test").
- The user may ask for a code review: a separate reviewer reads your diff and its findings come to you
  as a message. Reply to each finding: fix it, or say briefly why not. Then end with your summary.`
	if !inPlace {
		rules += `
- add_repo adds a repository Solo knows to your card when the task turns out to need it (Solo makes a
  worktree of it on your branch and tells you its path); remove_repo takes off one the task doesn't
  need. Both take effect at once.`
	}
	return rules
}

// builderTools are a card builder's app tools: the secret tools, and add_repo and remove_repo unless it
// works in a folder in place.
func builderTools(inPlace bool) []agent.ToolSpec {
	if inPlace {
		return SecretToolSpecs
	}
	return append(slices.Clone(SecretToolSpecs), folderTools()...)
}

// migrateCardLocked moves a thread over to the one-agent card: a worker that wasn't a card becomes one,
// keeping its session; a card from before (with a briefer and a reviewer) gets a fresh builder session
// on today's builder model, told the task and the old builder's last report before the user's next
// message (CardState.Carry). A review that ran when Solo closed is gone. Call with c.mu held, on load.
func (c *Core) migrateCardLocked(t *thread) {
	if t.row.Kind != store.KindWorker {
		return
	}
	cs := t.card()
	switch {
	case cs == nil:
		cs = &CardState{Ask: t.row.Prompt, AskAt: t.row.CreatedAt}
	case cs.Lead != "":
		old := *cs
		cs = &CardState{Ask: old.Ask, AskFiles: old.AskFiles, AskAt: old.AskAt, Picked: old.Picked, Shots: old.Shots,
			Dir: old.Dir, Kept: old.Kept, Folders: old.Folders}
		if !Finished(t.row.Status) && t.row.DoneAt.IsZero() {
			last := cmpOr(strings.TrimSpace(old.Review), strings.TrimSpace(t.row.Summary))
			carry := "Solo moved this card to a new session. Its task:\n\n" + old.Ask
			if last != "" {
				carry += "\n\nThe last report on it:\n\n" + clipText(last, 6000)
			}
			cs.Carry = carry + "\n\nThe work so far is in your worktree; read it as you need."
			delete(c.bySession, t.row.SessionID)
			t.row.SessionID, t.row.HasTranscript = agent.NewUUID(), false
			t.row.Model, t.row.Effort = c.settings.WorkerModel, ""
			c.bySession[t.row.SessionID] = t
			c.resume = slices.DeleteFunc(c.resume, func(r resumeInfo) bool { return r.id == t.row.ID })
		}
	case cs.Reviewer != "":
		cs.Reviewer, cs.ReviewModel = "", ""
	default:
		if cs.Column != "" {
			return
		}
	}
	cs.Column, cs.Moved.Why = "", ""
	c.setCardLocked(t, *cs)
	c.syncCardLocked(t)
}

// ReviewCard reviews a card's work: a fresh, read-only session on model (empty: the reviewer model in
// Settings) reads the task, the diff and the builder's last report, and its findings go to the
// builder (reviewDone). The card is in Working until the builder has replied.
func (c *Core) ReviewCard(ctx context.Context, builderID, model string) error {
	effort := ""
	if model != "" {
		var err error
		if model, _, err = CheckModel(model, ""); err != nil {
			return err
		}
	}
	c.mu.Lock()
	b := c.threads[builderID]
	if b == nil || !b.isCardBuilder() {
		c.mu.Unlock()
		return fmt.Errorf("no card %s", builderID)
	}
	cs := b.card()
	switch {
	case cs.Reviewer != "":
		c.mu.Unlock()
		return fmt.Errorf("%q is being reviewed already", b.row.Title)
	case Finished(b.row.Status) || !b.row.DoneAt.IsZero():
		c.mu.Unlock()
		return fmt.Errorf("%q is done, so there is nothing to review", b.row.Title)
	case b.inTurn || Active(b.row.Status) || b.row.Status == StatusQueued:
		c.mu.Unlock()
		return fmt.Errorf("%q is working; review it once it has finished", b.row.Title)
	case !b.inPlace() && (len(b.parts) == 0 || b.parts[0].Worktree == ""):
		c.mu.Unlock()
		return fmt.Errorf("%q has no work to review yet", b.row.Title)
	}
	if model == "" {
		model, effort = c.settings.CardModel(CardReviewer)
	}
	ts := now()
	r := &thread{row: store.Thread{
		ID:        agent.NewUUID(),
		Kind:      store.KindLead,
		SessionID: agent.NewUUID(),
		Title:     b.row.Title,
		RepoPath:  b.row.RepoPath,
		Model:     model,
		Effort:    effort,
		Status:    StatusIdle,
		CreatedAt: ts,
		UpdatedAt: ts,
	}}
	rc, _ := json.Marshal(CardState{Builder: builderID, Role: CardReviewer})
	r.row.Card = string(rc)
	if err := c.saveLocked(r); err != nil {
		c.mu.Unlock()
		return err
	}
	c.threads[r.row.ID] = r
	c.bySession[r.row.SessionID] = r
	label := ModelWord(cmpOr(model, c.settings.OrchestratorModel))
	cs.Reviewer, cs.ReviewModel, cs.Now = r.row.ID, label, "Reviewing with "+label
	c.setCardLocked(b, *cs)
	prompt, files := c.reviewPromptLocked(b, cs)
	v := c.viewLocked(b)
	c.mu.Unlock()
	c.notify(Change{Kind: ChangeThread, ThreadID: builderID, PrevStatus: v.Status, Status: v.Status})
	if folder, start := c.inPlaceSnap(builderID); folder != "" {
		prompt += "\n" + c.reviewSnapshot(builderID, folder, start)
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	if err := c.send(sctx, r.row.ID, prompt, files, true, FromSolo, ""); err != nil {
		c.endReview(builderID, r.row.ID, ReviewData{Model: label, Error: "Solo couldn't start the review: " + err.Error()}, false)
		return err
	}
	return nil
}

// inPlaceSnap is the folder an in-place card works in and its first snapshot, or "".
func (c *Core) inPlaceSnap(builderID string) (folder, start string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if b := c.threads[builderID]; b != nil && b.inPlace() {
		return b.parts[0].Repo, b.parts[0].Snapshot
	}
	return "", ""
}

// reviewSaw is what every review is given, as its ItemReview shows.
var reviewSaw = []string{"The task", "The diff", "The builder's last report"}

// reviewPromptLocked is what a reviewer is told: the task and what the user said to the card since, the
// builder's last report and the commands it ran after its last edit, and how to see the diff. Call with
// c.mu held.
func (c *Core) reviewPromptLocked(b *thread, cs *CardState) (string, []string) {
	var w strings.Builder
	fmt.Fprintf(&w, "Review this card's work. The task:\n\n%s\n\n", strings.TrimSpace(cs.Ask))
	if len(cs.Replies) > 0 {
		w.WriteString("What the user (or Solo) said to the builder since, oldest first:\n\n")
		for _, r := range cs.Replies {
			fmt.Fprintf(&w, "- %s\n", strings.ReplaceAll(r, "\n", "\n  "))
		}
		w.WriteString("\n")
	}
	fmt.Fprintf(&w, "The builder's last report:\n\n%s\n\n", clipText(cmpOr(strings.TrimSpace(b.row.Summary), "(none)"), 6000))
	if items, err := c.db.Items(context.Background(), b.row.ID, 400); err == nil {
		if runs := builderRuns(items); runs != "" {
			fmt.Fprintf(&w, "The commands the builder ran after its last edit, from its transcript, with the end of their output:\n\n%s\n\nThese ran on the code as it is: don't run them again.\n\n", runs)
		} else {
			w.WriteString("The builder ran no commands after its last edit.\n\n")
		}
	}
	var ps []Part
	for _, p := range b.parts {
		if p.Worktree != "" && p.BaseCommit != "" {
			ps = append(ps, p.Part)
		}
	}
	switch {
	case b.inPlace():
	case len(ps) > 1:
		w.WriteString("It works in several repositories, a git worktree of each on its branch. Review the work in each one:\n")
		for _, p := range ps {
			fmt.Fprintf(&w, "- %s: worktree %s, its branch started from commit %s. git -C '%s' status, git -C '%s' log %s..HEAD, git -C '%s' diff %s.\n",
				filepath.Base(p.Repo), p.Worktree, p.BaseCommit, p.Worktree, p.Worktree, p.BaseCommit, p.Worktree, p.BaseCommit)
		}
	case len(ps) == 1:
		p := ps[0]
		fmt.Fprintf(&w, "Its worktree is %s; its branch started from commit %s. Review the work: git -C '%s' status, git -C '%s' log %s..HEAD, git -C '%s' diff %s.\n",
			p.Worktree, p.BaseCommit, p.Worktree, p.Worktree, p.BaseCommit, p.Worktree, p.BaseCommit)
	}
	return w.String(), cs.AskFiles
}

// reviewerParams are a reviewer's session parameters: in its card's folder, with tools that only read,
// and the review tool it ends with.
func (c *Core) reviewerParams(row store.Thread) agent.OpenParams {
	c.mu.Lock()
	var cs CardState
	_ = json.Unmarshal([]byte(row.Card), &cs)
	dir, inPlace := "", false
	var extra []string
	if b := c.threads[cs.Builder]; b != nil {
		dir, inPlace, extra = c.sessionDir(b.row), b.inPlace(), c.outsideDirs(b.row)
	}
	s := c.settings
	c.mu.Unlock()
	instructions := s.CardPrompt(CardReviewer)
	if inPlace {
		instructions += inPlaceReviewNote
	}
	return agent.OpenParams{
		SessionID:    row.SessionID,
		Resume:       row.HasTranscript,
		Cwd:          dir,
		Model:        row.Model,
		Effort:       row.Effort,
		Title:        "Review: " + row.Title,
		SystemAppend: instructions,
		// It runs tests with Bash, but has no tools that edit; its prompt asks it to leave the worktree
		// as it found it.
		PermissionMode:        agent.PermissionBypass,
		ToolPolicy:            agent.ToolPolicyAllow,
		Tools:                 []string{"Read", "Grep", "Glob", "Bash", "WebFetch", "WebSearch"},
		MCPServerName:         "card",
		MCPTools:              []agent.ToolSpec{reviewToolSpec()},
		ClaudePath:            c.claudePath(s),
		AdditionalDirectories: extra,
	}
}

// inPlaceReviewNote follows a reviewer's prompt on a card that works in the folder itself.
const inPlaceReviewNote = `

This card works directly in the user's folder, not in a git worktree: there is no branch, the builder doesn't commit, and nothing is merged. Solo snapshotted the folder before the builder started and again now, and gives you the git commands that compare the two. Don't run other git commands in the folder: it may not be in git, or have no commits.`

// toolReview is the tool a reviewer ends with (mcp__card__review).
const toolReview = "review"

func reviewToolSpec() agent.ToolSpec {
	schema, _ := json.Marshal(map[string]any{"type": "object", "required": []string{"findings", "summary"},
		"properties": map[string]any{
			"summary": map[string]any{"type": "string", "description": "Your word on the work in a sentence or two."},
			"findings": map[string]any{"type": "array", "description": "What must or should change, most important first. Empty when nothing should.",
				"items": map[string]any{"type": "object", "required": []string{"severity", "text"},
					"properties": map[string]any{
						"severity": map[string]any{"type": "string", "enum": []string{ReviewMust, ReviewShould, ReviewNit},
							"description": "must: a bug or a missed requirement. should: worth fixing. nit: minor."},
						"file": map[string]any{"type": "string", "description": "The file, relative to its repository."},
						"line": map[string]any{"type": "integer"},
						"text": map[string]any{"type": "string", "description": "What is wrong and what to do, in a sentence or two the builder can act on."},
					}}},
		}})
	return agent.ToolSpec{Name: toolReview,
		Description: "Your review, as the builder reads it: call it once, last, then end your turn.",
		InputSchema: schema}
}

// reviewTool takes a reviewer's review call: kept until its turn ends.
func (c *Core) reviewTool(t *thread, name string, args json.RawMessage) (string, bool) {
	if name != toolReview {
		return "No such tool.", true
	}
	var in struct {
		Summary  string          `json:"summary"`
		Findings []ReviewFinding `json:"findings"`
	}
	if json.Unmarshal(args, &in) != nil {
		return "The arguments aren't valid JSON.", true
	}
	for i, f := range in.Findings {
		switch f.Severity {
		case ReviewMust, ReviewShould, ReviewNit:
		default:
			return fmt.Sprintf("Finding %d: severity is must, should or nit.", i+1), true
		}
		if strings.TrimSpace(f.Text) == "" {
			return fmt.Sprintf("Finding %d has no text.", i+1), true
		}
	}
	c.mu.Lock()
	t.review = &ReviewData{Summary: strings.TrimSpace(in.Summary), Findings: in.Findings}
	c.mu.Unlock()
	return "Saved: the builder gets it when you end your turn. End your turn now.", false
}

// reviewDone acts on the end of a reviewer's turn: its findings are saved in the builder's transcript
// and sent to the builder.
func (c *Core) reviewDone(reviewerID string) {
	c.mu.Lock()
	r := c.threads[reviewerID]
	if r == nil || Active(r.row.Status) {
		c.mu.Unlock()
		return
	}
	var rc CardState
	_ = json.Unmarshal([]byte(r.row.Card), &rc)
	b := c.threads[rc.Builder]
	if b == nil {
		c.mu.Unlock()
		return
	}
	cs := b.card()
	if cs == nil || cs.Reviewer != reviewerID {
		c.mu.Unlock()
		return // stopped, or a review from before
	}
	out := ReviewData{Model: cs.ReviewModel, Saw: reviewSaw}
	switch {
	case r.row.Status == StatusFailed:
		out.Error = "The review failed: " + firstLine(r.row.Error, 200)
	case r.row.Status == StatusInterrupted:
		out.Error = "The review was stopped."
	case r.review != nil:
		out.Summary, out.Findings = r.review.Summary, r.review.Findings
	default:
		out.Summary = strings.TrimSpace(r.row.Summary) // it wrote its review without the tool
	}
	r.review = nil
	c.mu.Unlock()
	c.endReview(rc.Builder, reviewerID, out, out.Error == "")
}

// endReview saves a review in the builder's transcript, closes the reviewer and, with send, hands the
// findings to the builder.
func (c *Core) endReview(builderID, reviewerID string, out ReviewData, send bool) {
	c.mu.Lock()
	b := c.threads[builderID]
	if b == nil {
		c.mu.Unlock()
		return
	}
	c.addItemLocked(b, ItemReview, reviewerID, out)
	cs := b.card()
	if cs != nil {
		switch {
		case out.Error != "":
			cs.addStep(out.Error, CardBySolo)
		case len(out.Findings) == 0:
			cs.addStep(out.Model+" review: nothing to fix", CardBySolo)
			send = false
		default:
			cs.addStep(fmt.Sprintf("%s review: %s", out.Model, plural(len(out.Findings), "finding")), CardBySolo)
		}
		if !send {
			cs.Reviewer, cs.Now = "", ""
		}
		c.setCardLocked(b, *cs)
	}
	v := c.viewLocked(b)
	c.mu.Unlock()
	go c.closeSession(context.Background(), reviewerID)
	c.notify(Change{Kind: ChangeItems, ThreadID: builderID}, Change{Kind: ChangeThread, ThreadID: builderID, PrevStatus: v.Status, Status: v.Status})
	if !send {
		return
	}
	// The card stays in Working (its Reviewer kept) until the builder's turn has started, so it doesn't
	// pass through Your turn on the way.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	err := c.send(ctx, builderID, reviewMessage(out), nil, true, FromSolo, "")
	if err != nil {
		c.addNotice(builderID, "error", "Solo couldn't give the builder the review: "+err.Error())
	}
	c.updateCard(builderID, func(cs *CardState) {
		if cs.Reviewer == reviewerID {
			cs.Reviewer, cs.Now = "", ""
		}
	})
}

// reviewMessage is the builder's message with a review's findings.
func reviewMessage(out ReviewData) string {
	var w strings.Builder
	fmt.Fprintf(&w, "A code review of your work (%s, in a fresh session that saw the task, your diff and your last report):\n\n", out.Model)
	for i, f := range out.Findings {
		where := f.File
		if where != "" && f.Line > 0 {
			where += ":" + strconv.Itoa(f.Line)
		}
		if where != "" {
			where += " — "
		}
		fmt.Fprintf(&w, "%d. [%s] %s%s\n", i+1, severityWord(f.Severity), where, strings.TrimSpace(f.Text))
	}
	if out.Summary != "" {
		fmt.Fprintf(&w, "\nIts overall word: %s\n", out.Summary)
	}
	w.WriteString("\nReply to each finding: fix it, or say briefly why not. Then end with your summary as usual.")
	return w.String()
}

func severityWord(s string) string {
	switch s {
	case ReviewMust:
		return "must fix"
	case ReviewShould:
		return "should fix"
	}
	return "nit"
}

// StopCard stops whatever works on a card: a review, and the builder's turn and background work.
func (c *Core) StopCard(ctx context.Context, builderID string) error {
	c.mu.Lock()
	b := c.threads[builderID]
	if b == nil || !b.isCardBuilder() {
		c.mu.Unlock()
		return fmt.Errorf("no card %s", builderID)
	}
	cs := b.card()
	reviewer := cs.Reviewer
	label := cs.ReviewModel
	running := b.inTurn || len(b.bg) > 0 || b.row.Status == StatusWaiting
	c.mu.Unlock()
	if reviewer == "" && !running {
		return fmt.Errorf("%q isn't working", b.row.Title)
	}
	if reviewer != "" {
		c.endReview(builderID, reviewer, ReviewData{Model: label, Saw: reviewSaw, Error: "Review stopped by you"}, false)
	}
	if running {
		if err := c.Interrupt(ctx, builderID); err != nil {
			return err
		}
		c.updateCard(builderID, func(cs *CardState) { cs.addStep("Stopped by you", CardBySolo); cs.Now = "" })
	}
	return nil
}

// ModelWord names a model for the board: an alias capitalized ("Opus"), or a model ID as it is.
func ModelWord(model string) string {
	if slices.Contains(ModelAliases, model) {
		return strings.ToUpper(model[:1]) + model[1:]
	}
	return cmpOr(model, "Solo's model")
}

// plural is "1 file", "3 files".
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// ensureDir makes sure a card's folder exists before its session opens in it: Done removes it, empty,
// with the card's worktrees.
func ensureDir(dir string) {
	if dir != "" {
		_ = os.MkdirAll(dir, 0o755)
	}
}

// snapPrefix is where a thread's snapshots are named, in its folder's snapshot repository.
func snapPrefix(threadID string) string { return "refs/solo/" + threadID + "/" }

// snapshotInPlace snapshots the folder an in-place card works in, before its builder starts, and keeps
// it as the part's Snapshot: the card's changes are since then.
func (c *Core) snapshotInPlace(id, folder string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	commit, err := c.snaps.Take(ctx, folder, snapPrefix(id)+"start")
	if err != nil {
		return err
	}
	c.mu.Lock()
	t := c.threads[id]
	if t == nil || !t.inPlace() {
		c.mu.Unlock()
		return nil
	}
	t.parts[0].Snapshot = commit
	err = c.saveLocked(t)
	v := c.viewLocked(t)
	c.mu.Unlock()
	c.notify(Change{Kind: ChangeThread, ThreadID: id, PrevStatus: v.Status, Status: v.Status})
	return err
}

// reviewSnapshot says how the reviewer sees what an in-place card changed: the commands comparing the
// snapshot from before the builder started with one taken now.
func (c *Core) reviewSnapshot(builderID, folder, start string) string {
	if start == "" {
		return fmt.Sprintf("It works directly in %s, with no branch, and there is no snapshot of the folder from before it started: review the files its report names.\n", folder)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	now, err := c.snaps.Take(ctx, folder, snapPrefix(builderID)+"review")
	if err != nil {
		return fmt.Sprintf("It works directly in %s, with no branch, and Solo couldn't snapshot the folder now (%v): review the files its report names.\n", folder, err)
	}
	gd := c.snaps.GitDir(folder)
	return fmt.Sprintf("It works directly in %s, with no branch or commits. Solo snapshotted the folder before the work started and again now, in a git repository of its own. Review the work: git --git-dir='%s' diff --stat %s %s, then git --git-dir='%s' diff %s %s, and the files themselves. The snapshots leave out what the folder's .gitignore ignores; edits the user or their tools made in the folder meanwhile show up too.\n",
		folder, gd, start, now, gd, start, now)
}

// reportShots are the screenshots a builder's report shows, as embedImages saved them.
func (c *Core) reportShots(report string) []CardShot {
	alt := map[string]string{}
	for _, im := range MarkdownImages(report) {
		p := filepath.Clean(filepath.FromSlash(im.Dest))
		if _, ok := alt[p]; !ok {
			alt[p] = im.Alt
		}
	}
	var out []CardShot
	for _, p := range c.ImagesIn(report) {
		out = append(out, CardShot{Path: p, Alt: alt[p]})
	}
	return out
}

const (
	builderRunsMax    = 8   // the most of the builder's runs the reviewer is shown
	builderRunCmdMax  = 400 // how much of a run's command it sees
	builderRunTailMax = 600 // how much of the end of a run's output it sees
)

// builderRuns lists the shell commands the builder ran since it was last messaged and after its last
// file edit, with the end of their output, from its transcript: the reviewer reads what the builder's
// tests, builds and linters actually said, so it needn't run them again. "" when there are none.
func builderRuns(items []*store.Item) string {
	start := 0
	for i := len(items) - 1; i >= 0; i-- {
		if items[i].Kind == ItemUser {
			start = i + 1
			break
		}
	}
	items = items[start:]
	tasks := map[string]TaskData{} // background runs, by the tool call that started them
	for _, it := range items {
		var d TaskData
		if it.Kind == ItemTask && json.Unmarshal(it.Data, &d) == nil && d.ToolUseID != "" {
			tasks[d.ToolUseID] = d
		}
	}
	var runs []string
	for _, it := range items {
		if it.Kind != ItemTool {
			continue
		}
		var d ToolData
		if json.Unmarshal(it.Data, &d) != nil {
			continue
		}
		switch d.Name {
		case "Edit", "MultiEdit", "Write", "NotebookEdit":
			runs = nil // what ran before this edit says nothing about the code now
			continue
		case "Bash", "PowerShell":
		default:
			continue
		}
		var in struct {
			Command string `json:"command"`
		}
		_ = json.Unmarshal(d.Input, &in)
		cmd := strings.TrimSpace(in.Command)
		if cmd == "" {
			continue
		}
		var out string
		switch task, bg := tasks[d.ID]; {
		case bg && task.Status != "completed":
			out = "(it ran in the background, and " + cmpOr(task.Status, "running") + ")"
		case bg:
			out = "(it ran in the background and completed; its output isn't in the transcript)"
		case !d.Done:
			out = "(it didn't finish)"
		default:
			out = strings.TrimSpace(d.Result)
			if len(out) > builderRunTailMax {
				out = "…" + out[len(out)-builderRunTailMax:]
			}
			if d.IsError {
				out = "(failed) " + out
			}
		}
		runs = append(runs, fmt.Sprintf("$ %s\n%s", clipText(cmd, builderRunCmdMax), out))
	}
	if len(runs) == 0 {
		return ""
	}
	if len(runs) > builderRunsMax {
		runs = runs[len(runs)-builderRunsMax:]
	}
	return strings.Join(runs, "\n\n")
}

// endCardWork marks a card's work over (landed, done or discarded) and stops a review running on it,
// before its builder's session closes, so nothing it does moves the card. A thread that isn't a card
// has none.
func (c *Core) endCardWork(ctx context.Context, builderID string) {
	c.mu.Lock()
	var reviewer, label string
	if b := c.threads[builderID]; b != nil && b.isCardBuilder() {
		b.cardOver = true
		if cs := b.card(); cs != nil {
			reviewer, label = cs.Reviewer, cs.ReviewModel
		}
	}
	c.mu.Unlock()
	if reviewer != "" {
		c.endReview(builderID, reviewer, ReviewData{Model: label, Saw: reviewSaw, Error: "Review stopped: the card's work is over"}, false)
	}
}

// RenameCard changes a card's title. Its folders stay where they are.
func (c *Core) RenameCard(builderID, title string) error {
	title = strings.TrimSpace(firstLine(title, 80))
	if title == "" {
		return fmt.Errorf("a card needs a title")
	}
	c.mu.Lock()
	b := c.threads[builderID]
	if b == nil || b.row.Kind != store.KindWorker {
		c.mu.Unlock()
		return fmt.Errorf("no card %s", builderID)
	}
	c.pinLayoutLocked(b) // its folders stay where its title put them
	b.row.Title = title
	err := c.saveLocked(b)
	v := c.viewLocked(b)
	c.mu.Unlock()
	c.notify(Change{Kind: ChangeThread, ThreadID: builderID, PrevStatus: v.Status, Status: v.Status})
	return err
}
