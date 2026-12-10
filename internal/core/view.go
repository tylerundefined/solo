// The types in this file, with the transcript's in items.go, are what a client of Solo sees: threads,
// their parts, todos, settings and the changes that are announced. They and what they need build on
// every platform, a web page included, where the rest of the package (the files marked !js), which
// runs git, Claude and the database, does not. Keep code that touches the machine out of this file.

package core

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/tyler-builds/solo/internal/agent"
	"github.com/tyler-builds/solo/internal/forge"
	"github.com/tyler-builds/solo/internal/store"
)

// OrchestratorID is the ID of the one orchestrator thread.
const OrchestratorID = "orchestrator"

// ItemProposal is a merge proposal the orchestrator made, shown as a card with a Merge button. Its
// data is ProposalData; Ref is the worker's thread ID. A thread has at most one: proposing it again,
// or its checks passing after they failed, removes the card and posts it anew at the end of the
// conversation, so the card the user can act on is always the latest one.
const ItemProposal = "proposal"

// ProposalData is a merge proposal.
type ProposalData struct {
	ThreadID string `json:"threadId"`
	Title    string `json:"title"`
	Summary  string `json:"summary"`
	// ChecksFailed is set while the thread's pull request checks have failed since the card was
	// posted; when they pass again, the card is posted anew.
	ChecksFailed bool `json:"checksFailed,omitempty"`
}

// Thread statuses.
const (
	StatusQueued   = "queued"   // created; about to start
	StatusStarting = "starting" // creating its worktree and session
	StatusRunning  = "running"  // a turn is in progress
	StatusWaiting  = "waiting"  // asked the user a question
	// StatusBackground: its turn ended, but work it started in the background (a command, a subagent)
	// still runs, and Claude carries on when it finishes. Not ready until then.
	StatusBackground  = "background"
	StatusIdle        = "idle"        // its last turn finished; ready for review or more instructions
	StatusFailed      = "failed"      // its last turn, or its start, failed
	StatusInterrupted = "interrupted" // stopped by the user, or by Solo closing
	StatusMerged      = "merged"      // its branch was merged and its worktree removed
	StatusDiscarded   = "discarded"   // its worktree and branch were deleted
	// StatusArchived: marked done before it merged. Its worktree was removed, and its branch too unless it
	// held work that hadn't landed (ThreadView.Unlanded), which Restore brings back.
	StatusArchived = "archived"
)

// Active reports whether a thread with the status is starting or working, its background work included.
func Active(status string) bool {
	return status == StatusStarting || status == StatusRunning || status == StatusWaiting || status == StatusBackground
}

// Finished reports whether a thread with the status is closed for good.
func Finished(status string) bool {
	return status == StatusMerged || status == StatusDiscarded || status == StatusArchived
}

// ThreadView is a snapshot of a thread.
type ThreadView struct {
	store.Thread
	InTurn      bool
	TurnStarted time.Time // when the running turn began
	Step        *ToolData // the tool call in progress, if any
	// Thought is the running turn's newest thinking, streaming or finished. Claude sends a summary of
	// its thinking only when that thinking is done, often all at once just before the finished block
	// replaces the live one, so Live rarely holds any for long; Thought keeps the newest until the next.
	Thought     string
	ActualModel string
	Retry       string
	PendingAsk  bool
	// Queued are the user's messages to Solo that wait for its turn to end, oldest first: a message sent
	// to Solo while it works doesn't interrupt it, and Solo reads each as a turn of its own.
	Queued []QueuedMessage
	// Resolving: the worker is resolving merge conflicts, and its branch merges when it finishes.
	Resolving bool
	Live      []LiveBlock
	// Background is the work still running in the background, oldest first. With status Background the
	// turn has ended and the thread waits on it; it can also run on under a turn.
	Background   []BackgroundTask
	IsWorker     bool
	HasWorktree  bool
	CanMerge     bool
	CanDiscard   bool
	CanInterrupt bool
	// CanDone: the user may mark it done, which takes it out of the rail into History: any worker that
	// isn't working and isn't done yet, landed or not.
	CanDone bool
	// Unlanded: marking it done now leaves changes that haven't landed (or aren't counted yet). Done
	// keeps its branch then, so nothing is lost; the user confirms first. Discard is what deletes work.
	Unlanded bool
	// Changed is how many files a worker's branch changes from where it started; -1 until counted.
	Changed int
	// NoChanges is a worker whose last turn finished with nothing to merge.
	NoChanges bool
	// Forge is where the repository's pull requests go (None: it merges locally), and PR the thread's
	// pull request once opened.
	Forge forge.Kind
	PR    *forge.PR
	// CanOpenPR: it has changes to land in a repository with a forge, and no open pull request.
	CanOpenPR bool
	// CanMergeLocal: it has changes and no open pull request, so it can merge in the local checkout.
	CanMergeLocal bool
	// CanMarkReady: its pull request is an open draft.
	CanMarkReady bool
	// Dir is the folder it works in: its worktree, or for several repositories the folder that holds
	// theirs. "" without a worktree.
	Dir string
	// InPlace: it works directly in a folder that isn't in git (Part.InPlace), so there is nothing to
	// merge; the user marks it done when it has done its work.
	InPlace bool
	// HasSnapshot: it works in place, and a snapshot of the folder from before it started
	// (Part.Snapshot) shows what it changed, as Changes and Diff do for a worktree.
	HasSnapshot bool
	// Parts are the repositories it works in, each with its branch and pull request. The fields above
	// sum them up: Changed adds them, the Can flags hold when any part can, and Forge and PR are the
	// first part's, set only when there is one part.
	Parts []PartView
	// Card is the board card the thread is: every worker is one, with where it stands; a reviewer
	// (KindLead) has one naming its card's builder. nil for Solo (card.go).
	Card *CardState
}

// CardState is a board card: one task, one builder session (the worker) the user and Solo talk to, its
// column on the board, and the steps it took. A review (ReviewCard) is a one-shot session of its own
// whose findings go back to the builder. It is kept on the builder; a reviewer keeps only Builder and
// Role.
type CardState struct {
	// Column is where the card is on the board: CardColWorking, CardColYou, CardColWaiting or
	// CardColDone. It changes only when the thread does (syncCardLocked), and Moved says when and why.
	Column string   `json:"column,omitempty"`
	Moved  CardMove `json:"moved"`
	// Steps are what the card did, oldest first: the builder's finished todos, the first line of a turn's
	// report when it kept none, and Solo's own (a review, a stop, a pull request, a merge). Only added to.
	Steps []CardStep `json:"steps,omitempty"`
	// Now is the builder's todo in progress while it works ("" otherwise): the card's newest line.
	Now string `json:"now,omitempty"`

	Reviewer    string `json:"reviewer,omitempty"`    // on the builder: the review running now
	ReviewModel string `json:"reviewModel,omitempty"` // on the builder: the model it runs on
	Builder     string `json:"builder,omitempty"`     // on a reviewer: its card's builder
	Role        string `json:"role,omitempty"`        // on a reviewer: CardReviewer

	// Ask is what the user asked (the card's task), and Replies what they or Solo said to it since,
	// newest last, for a reviewer.
	Ask      string    `json:"ask,omitempty"`
	AskFiles []string  `json:"askFiles,omitempty"`
	AskAt    time.Time `json:"askAt"`
	Replies  []string  `json:"replies,omitempty"`
	// Picked: Solo picked the card's folders from the task's words.
	Picked bool `json:"picked,omitempty"`
	// Shots are the screenshots in the builder's latest report that had any, shown with it.
	Shots []CardShot `json:"shots,omitempty"`
	// Carry, on a card moved over from the old model (with a briefer and a reviewer): what its fresh
	// builder session is told before the user's next message, the task and the old builder's last
	// report. Cleared once sent.
	Carry string `json:"carry,omitempty"`
	// Dir: the folder the card's sessions run in, fixed when the card is made (or, on an older card,
	// when its worktrees were first made: pinLayoutLocked). Claude keys a session by its folder, so it
	// never moves, though add_repo and remove_repo change the card's folders. Its worktrees are inside
	// it. "" on a card in place, and on one made before it was kept.
	Dir string `json:"dir,omitempty"`
	// Folders: what add_repo and remove_repo changed, for the builder's next message (it calls them
	// itself, so this is only for changes made outside its turn).
	Folders string `json:"folders,omitempty"`
	// Kept: the repositories remove_repo took off the card whose branch it kept, as it had commits;
	// add_repo puts such a one back on that branch.
	Kept []string `json:"kept,omitempty"`
	// Conflicts: CardConflictsResolving while the builder's turn resolves its pull request's conflicts.
	Conflicts string `json:"conflicts,omitempty"`

	// Lead is a card from before (its briefer's thread), moved over on load (migrateCardLocked).
	Lead string `json:"lead,omitempty"`
	// Review is the old lead's last review, read once when the card is moved over.
	Review string `json:"review,omitempty"`
}

// CardMove is the last time a card changed column: why, in a few words, and when.
type CardMove struct {
	Why string    `json:"why,omitempty"`
	At  time.Time `json:"at"`
}

// CardStep is one thing a card did. By is CardByBuilder or CardBySolo.
type CardStep struct {
	Text string    `json:"text"`
	By   string    `json:"by,omitempty"`
	At   time.Time `json:"at"`
}

// Who added a step (CardStep.By).
const (
	CardByBuilder = "builder"
	CardBySolo    = "solo"
)

// Board columns (CardState.Column): whose move it is.
const (
	CardColWorking = "working" // an agent's: the builder or a reviewer runs
	CardColYou     = "you"     // the user's: finished, asking, failed, stopped, or its pull request needs them
	CardColWaiting = "waiting" // someone else's: an open pull request, until it merges
	CardColDone    = "done"    // merged, marked done or discarded
)

// Where a card stands with its pull request's merge conflicts (CardState.Conflicts).
const CardConflictsResolving = "resolving"

// CardShot is a screenshot a card's builder reported: the attachment and its caption.
type CardShot struct {
	Path string `json:"path"`
	Alt  string `json:"alt,omitempty"`
}

// CardReviewer is a review's role (CardState.Role).
const CardReviewer = "reviewer"

// Working reports whether the card is in Working.
func (c *CardState) Working() bool { return c != nil && c.Column == CardColWorking }

// WorkerSpec describes a new worker thread.
type WorkerSpec struct {
	// Repo is the path or name of a known repository. A card (FromUser) without Repo or Repos goes where
	// Solo reads its prompt to be about, in one repository or several.
	Repo   string
	Repos  []string // more repositories, for a task that spans them (Repo, if set, comes first)
	Title  string
	Prompt string
	Model  string   // empty: Settings.WorkerModel
	Effort string   // empty: Settings.WorkerEffort
	Base   string   // branch to start from; empty: each repository's default branch (git.LatestBase)
	Images []string // image files to send with the prompt
	Files  []string // other files to send with it (ImportFile): the thread is told their paths
	// Scratch: the user started it only to try or test something, not to land it (SetScratch).
	Scratch bool
	// FromUser: the user wrote the prompt (a card on the board), not the orchestrator. Without a Title,
	// the summary model names the thread from it (when briefs are on).
	FromUser bool
}

// QueuedMessage is a message to Solo waiting to be read (ThreadView.Queued). It joins the transcript as
// a user item when Solo is handed it.
type QueuedMessage struct {
	Text   string    `json:"text"`
	Images []string  `json:"images,omitempty"`
	Files  []FileRef `json:"files,omitempty"`
	At     time.Time `json:"at"`
}

// MultiRepo reports whether the thread works in more than one repository.
func (v ThreadView) MultiRepo() bool { return len(v.Parts) > 1 }

// Part is one repository a worker works in: its worktree, branch and pull request. Most threads have
// one; a task that spans repositories (a client, its API and its database, say) has one per repository.
type Part struct {
	Repo       string    `json:"repo"`
	Worktree   string    `json:"worktree,omitempty"`
	Branch     string    `json:"branch,omitempty"`
	BaseBranch string    `json:"baseBranch,omitempty"`
	BaseCommit string    `json:"baseCommit,omitempty"`
	PR         *forge.PR `json:"pr,omitempty"`
	// PastPRs are the addresses of the closed or merged pull requests a restore let go of. The branch
	// it recreates has the same name, so without them Solo would find the old pull request again and
	// close the thread it just reopened.
	PastPRs []string `json:"pastPRs,omitempty"`
	// Landed is the branch's commit when its pull request merged: what the forge merged. Changes since
	// are new work, still to land; "" until Solo saw it merge.
	Landed string `json:"landed,omitempty"`
	// InPlace: Repo isn't in git (or has no commits), so the worker works directly in it, as t3code
	// does: no worktree, branch or merge, and nothing of it is ever removed.
	InPlace bool `json:"inPlace,omitempty"`
	// Snapshot, of a part in place: the snapshot of the folder (git.Snapshots) taken before a card's
	// builder started, which its diff is against. "" when there is none.
	Snapshot string `json:"snapshot,omitempty"`
	// Home is where its worktree is made, kept when Done removes the worktree (Worktree is then ""),
	// so Restore makes it again at the same path. Set on a card's parts (pinLayoutLocked), whose
	// count can change; "" elsewhere, where partWorktreePath finds it.
	Home string `json:"home,omitempty"`
}

// PartView is a snapshot of a Part, with what can be done with it.
type PartView struct {
	Part
	Name    string // the repository's folder name
	Changed int    // -1 until counted
	Forge   forge.Kind
	// CanOpenPR, CanMerge, CanMergeLocal and CanMarkReady are as on ThreadView, for this repository.
	CanOpenPR, CanMerge, CanMergeLocal, CanMarkReady bool
}

// BackgroundTask is work a thread's agent runs in the background: a command run with
// run_in_background, or a background subagent.
type BackgroundTask struct {
	ID          string
	Type        string // local_bash, local_agent, …
	Description string
	Started     time.Time // when Solo first saw it running
}

// Kind names what the task is, for people: "command", "subagent" or "task".
func (b BackgroundTask) Kind() string { return taskKind(b.Type) }

// taskKind names what a background task of the type is, for people.
func taskKind(taskType string) string {
	switch {
	case strings.Contains(taskType, "bash"), strings.Contains(taskType, "shell"):
		return "command"
	case strings.Contains(taskType, "agent"):
		return "subagent"
	}
	return "task"
}

// ResolvingError is a merge that conflicted and went back to its worker to resolve; the branch merges
// on its own once the worker finishes.
type ResolvingError struct{ Title string }

func (e *ResolvingError) Error() string {
	return fmt.Sprintf("%q conflicts with newer work; its thread is resolving that and merges when done", e.Title)
}

// ErrBusy is returned by a landing action (merging, opening a pull request, marking ready, discarding,
// marking done, restoring) on a thread that has one under way: from another window or device, or from
// Solo. The one under way decides what the thread becomes; the second would act on a stale view of it.
var ErrBusy = errors.New("another action on this thread is still running; try again when it finishes")

// PendingQuestion is a question a thread is waiting on.
type PendingQuestion struct {
	ToolUseID string
	Questions []agent.Question
}

// Secret is the secret the question asks for (request_secret), or nil for an ordinary question.
func (q PendingQuestion) Secret() *agent.SecretRequest { return SecretOf(q.Questions) }

// MinSecretLength is the fewest characters a secret's value may have. Solo takes every value out of
// what agents read and what it stores, wherever the value appears, so a shorter one ("1234", "admin")
// would take ordinary words and numbers out of the conversation with it.
const MinSecretLength = 8

// ErrSecretTooShort refuses a value shorter than MinSecretLength.
var ErrSecretTooShort = fmt.Errorf("a secret needs at least %d characters: Solo takes its value out of everything agents read "+
	"and the conversation stores, and a shorter one would take ordinary text with it", MinSecretLength)

// SecretInfo describes a secret Solo keeps for its agents, without its value, which is in the OS
// keyring only.
type SecretInfo struct {
	Name      string
	CreatedAt time.Time
	UpdatedAt time.Time
	// LastUsed is when a command last ran with it (run_with_secrets), and LastUsedBy the title of the
	// thread that ran it ("Solo" for the orchestrator).
	LastUsed   time.Time `json:",omitzero"`
	LastUsedBy string    `json:",omitempty"`
	// RequestedBy is the title of the thread that asked for it, when one did.
	RequestedBy string `json:",omitempty"`
}

// ChangeKind says what changed.
type ChangeKind int

const (
	ChangeThread   ChangeKind = iota // a thread was added, or its status or details changed
	ChangeItems                      // a thread's transcript gained or updated an item
	ChangeStream                     // a thread's streaming text changed (frequent)
	ChangeSettings                   // settings changed
	ChangeRepos                      // the repository list changed
	ChangeTodos                      // the to-do list changed
	ChangeAnswer                     // a thread's question was answered or skipped (Change.Answer)
	ChangeSecrets                    // the secrets kept for agents changed (added, replaced, deleted, used)
)

// Change is one notification to subscribers.
type Change struct {
	Kind     ChangeKind
	ThreadID string
	// For ChangeThread: the status before and after, equal when something else changed.
	PrevStatus, Status string
	// PREvent is set when something happened to one of the thread's pull requests: PROpened, PRFound,
	// PRChecksFailed, PRChecksPassed, PRConflicts, PRMerged or PRClosed. Repo is its repository.
	PREvent string
	Repo    string
	// For ChangeAnswer: the question and what became of it.
	Answer *Answered
	// ScratchSet: for ChangeThread, the thread's scratch mode was turned on or off
	// (Core.SetScratch), by ScratchBy: FromUser or FromOrchestrator.
	ScratchSet bool
	ScratchBy  string
	// CardTo: for ChangeThread, the card moved to this column (CardColYou, …) with this change.
	CardTo string
}

// Answered is a question a thread asked and what became of it.
type Answered struct {
	Questions []agent.Question
	Answers   map[string]string // keyed by question text
	Skipped   bool              // dismissed rather than answered
	From      string            // who answered: FromUser or FromOrchestrator
}

// Pull request events (Change.PREvent).
const (
	PROpened       = "opened"
	PRFound        = "found" // opened outside Solo (by the thread itself, say), and now followed
	PRChecksFailed = "checks_failed"
	PRChecksPassed = "checks_passed"
	PRConflicts    = "conflicts" // it conflicts with its base branch and can't merge until resolved
	PRMerged       = "merged"
	PRClosed       = "closed"
)

// ConflictsBase names the branch a part's pull request conflicts with, and the ref to merge to resolve
// them: "main" and "origin/main". Without a base branch, or when the pull request is its base branch's
// own (it merges into a branch Solo doesn't follow), both fall back to the pull request's base branch.
func ConflictsBase(baseBranch string, pr *forge.PR) (with, merge string) {
	if baseBranch == "" || (pr != nil && pr.Head == baseBranch) {
		return "its base branch", "the pull request's base branch from origin"
	}
	return baseBranch, "origin/" + baseBranch
}

// ResolveSteps is how a pull request's conflicts are resolved, merging merge (ConflictsBase) into the
// branch: one wording for Solo's line about a thread and a card builder's brief, so the two don't drift.
func ResolveSteps(merge string) string {
	return "fetch, merge " + merge + " into the branch, resolve each conflict so both sides' changes still do what they meant to, " +
		"run the relevant checks, and commit"
}

// Todo is one entry of the user's to-do list, which Solo keeps as they talk: an outcome the user
// wants, not a thread. Most have no thread, and Solo ticks them off when it sees they're done. Solo
// links threads only when their work finishes the todo; it is then done once that work lands: a pull
// request opened or merged, a local merge, or the user marking the thread done.
type Todo struct {
	ID        string    `json:"id"`
	Text      string    `json:"text"`
	Threads   []string  `json:"threads,omitempty"` // threads whose work landing finishes it; most todos have none
	CreatedAt time.Time `json:"created_at"`
	// DoneAt is when it was completed, and DoneBy who completed it: TodoByUser, TodoBySolo or
	// TodoByThread (its threads landed).
	DoneAt time.Time `json:"done_at,omitzero"`
	DoneBy string    `json:"done_by,omitempty"`
}

// Who completed a todo (Todo.DoneBy).
const (
	TodoByUser   = "user"
	TodoBySolo   = "solo"
	TodoByThread = "thread"
)

// Done reports whether the todo is completed.
func (t Todo) Done() bool { return !t.DoneAt.IsZero() }

// TodoChange changes a todo; nil fields stay as they are.
type TodoChange struct {
	Text    *string
	Threads *[]string // replaces the linked threads
	Done    *bool
	By      string // who completes it, when Done is true; default TodoBySolo
}

// Settings are the user's preferences.
type Settings struct {
	// Folders are searched for git repositories, which the orchestrator then knows about.
	Folders           []string `json:"folders"`
	ScanDepth         int      `json:"scanDepth"`
	OrchestratorModel string   `json:"orchestratorModel"`
	WorkerModel       string   `json:"workerModel"`
	ClaudePath        string   `json:"claudePath,omitempty"`
	// ShowCosts shows what threads have cost in the UI.
	ShowCosts bool `json:"showCosts,omitempty"`
	// EditorCommand and TerminalCommand open a thread's folder ({path} marks where it goes); empty
	// finds one.
	EditorCommand   string `json:"editorCommand,omitempty"`
	TerminalCommand string `json:"terminalCommand,omitempty"`
	// NoNotifications turns off desktop notifications.
	NoNotifications bool `json:"noNotifications,omitempty"`
	// NoResumeAfterRestart leaves threads that were working when Solo closed stopped, instead of
	// carrying them on when it starts again (ResumeInterrupted).
	NoResumeAfterRestart bool `json:"noResumeAfterRestart,omitempty"`

	// SoloSessionTokens is the context size at which Solo moves to a fresh Claude session, with a recap
	// and its memory: 0 for the default, -1 for never (Claude compacts the session itself instead).
	SoloSessionTokens int `json:"soloSessionTokens,omitempty"`

	// Effort for each model; "" leaves it to Claude.
	OrchestratorEffort string `json:"orchestratorEffort,omitempty"`
	WorkerEffort       string `json:"workerEffort,omitempty"`
	// Board shows the worker threads as a board of cards (To do, Working, Your turn, Landing, Done) in
	// place of the rail and Solo's conversation.
	Board bool `json:"board,omitempty"`
	// BoardClearedAt is when the user last cleared the board's Done column: what finished by then no
	// longer shows there, though it stays in History.
	BoardClearedAt time.Time `json:"boardClearedAt,omitzero"`
	// BoardClearedCards are the cards cleared from the Done column one at a time, by thread ID, with
	// when each had finished (RFC 3339): one that finishes again later shows again.
	BoardClearedCards map[string]string `json:"boardClearedCards,omitempty"`
	// BoardCollapsed are the board cards the user collapsed to one line, by thread ID. A card stays
	// collapsed as it moves between columns.
	BoardCollapsed []string `json:"boardCollapsed,omitempty"`
	// CardReviewModel and CardReviewEffort are what a card's review (ReviewCard) runs on; an empty model is
	// Solo's (with Solo's effort when the effort is empty too). CardReviewPrompt replaces the reviewer's
	// prompt (DefaultCardReviewerPrompt); empty keeps the default.
	CardReviewModel  string `json:"cardReviewModel,omitempty"`
	CardReviewEffort string `json:"cardReviewEffort,omitempty"`
	CardReviewPrompt string `json:"cardReviewPrompt,omitempty"`
	// SummaryModel names cards and picks their folders (summarize.go, route.go); NoSummaries turns it off.
	SummaryModel string `json:"summaryModel,omitempty"`
	NoSummaries  bool   `json:"noSummaries,omitempty"`
	// NamingModel and NamingEffort name branches (see BranchRules).
	NamingModel  string `json:"namingModel,omitempty"`
	NamingEffort string `json:"namingEffort,omitempty"`

	// BranchRules tell the naming model how to name a thread's branch; RepoBranchRules override them for
	// a repository (by path). With no rules, branches are named solo/<title>-<id>.
	BranchRules     string            `json:"branchRules,omitempty"`
	RepoBranchRules map[string]string `json:"repoBranchRules,omitempty"`

	// CommitRules tell every thread how to write its commit messages; they go in its instructions, as
	// threads make their own commits. Empty leaves them to the default (Conventional Commits).
	CommitRules string `json:"commitRules,omitempty"`

	// PRModel and PREffort write pull request titles and descriptions, following PRTitleRules and
	// PRDescriptionRules. With SkipPRDescription, pull requests get a title only.
	PRModel            string `json:"prModel,omitempty"`
	PREffort           string `json:"prEffort,omitempty"`
	PRTitleRules       string `json:"prTitleRules,omitempty"`
	PRDescriptionRules string `json:"prDescriptionRules,omitempty"`
	SkipPRDescription  bool   `json:"skipPRDescription,omitempty"`
	// PRSkills name Claude Code skills (see Skill) that write the pull request text, with the rules
	// above: a Claude Code agent loads them in the branch's worktree and can run their scripts. None by
	// default.
	PRSkills []string `json:"prSkills,omitempty"`
	// PRSkillMinutes is how long the agent writing the pull request text with PRSkills may take, in
	// minutes (PRSkillMinutesMin to PRSkillMinutesMax); 0 for the default. See PRSkillTimeout.
	PRSkillMinutes int `json:"prSkillMinutes,omitempty"`
	// PRRules are the rules for titles and descriptions together, from before they were split. They
	// are only read: normalize moves them to both PRTitleRules and PRDescriptionRules.
	PRRules string `json:"prRules,omitempty"`

	// AutoMerge turns on the forge's auto-merge when Solo opens a pull request, so it merges once its
	// required checks pass.
	AutoMerge bool `json:"autoMerge,omitempty"`
	// MergeMethod is how pull requests merge: squash, merge or rebase.
	MergeMethod string `json:"mergeMethod,omitempty"`
	// OnChecksFail is what happens when a pull request's checks fail, or it conflicts with its base
	// branch: ChecksFix or ChecksNotify.
	OnChecksFail string `json:"onChecksFail,omitempty"`

	// Setup is where the first-run setup stands: "" before it ever showed, the step to resume at
	// while it is under way, or SetupDone once it was finished or skipped (gui/onboarding.go).
	Setup string `json:"setup,omitempty"`
	// Hints are the one-time hints the UI has shown, by name, so each shows once.
	Hints []string `json:"hints,omitempty"`
}

// What happens when a pull request's checks fail.
const (
	ChecksFix    = "fix"    // Solo hears about it and usually has the thread fix it
	ChecksNotify = "notify" // the thread shows the failure and waits for the user
)

// CardModel is the model and effort a card's review runs on (role CardReviewer).
func (s Settings) CardModel(role string) (model, effort string) {
	model, effort = s.CardReviewModel, s.CardReviewEffort
	if model == "" {
		return s.OrchestratorModel, cmpOr(effort, s.OrchestratorEffort)
	}
	return model, effort
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// DefaultSettings are used until the user changes them.
func DefaultSettings() Settings {
	s := Settings{ScanDepth: 3, OrchestratorModel: "opus", WorkerModel: "sonnet"}
	s.normalize()
	return s
}

// normalize fills settings added after the user's were saved.
func (s *Settings) normalize() {
	if s.NamingModel == "" {
		s.NamingModel = "haiku"
	}
	if s.PRModel == "" {
		s.PRModel = "haiku"
	}
	if s.SummaryModel == "" {
		s.SummaryModel = "haiku"
	}
	if s.MergeMethod == "" {
		s.MergeMethod = "squash"
	}
	if s.OnChecksFail == "" {
		s.OnChecksFail = ChecksFix
	}
	// One set of rules covered both title and description; it can't be split reliably, so it goes to
	// both, which is what it meant. A device still on the old setting writes it here too.
	if r := strings.TrimSpace(s.PRRules); r != "" {
		s.PRTitleRules, s.PRDescriptionRules = r, r
	}
	s.PRRules = ""
	s.PRSkills = cleanSkillNames(s.PRSkills)
	if s.PRSkillMinutes < PRSkillMinutesMin || s.PRSkillMinutes > PRSkillMinutesMax || s.PRSkillMinutes == PRSkillMinutesDefault {
		s.PRSkillMinutes = 0
	}
}

// The time the PR text agent may take, in minutes (Settings.PRSkillMinutes).
const (
	PRSkillMinutesDefault = 5
	PRSkillMinutesMin     = 1
	PRSkillMinutesMax     = 30
)

// PRStepTimeout is how long each step of opening a pull request may take besides its text: committing
// and pushing, and the forge's calls that open it.
const PRStepTimeout = 2 * time.Minute

// PRSkillTimeout is how long the agent writing the pull request text with skills may take: the
// default when PRSkillMinutes is unset or out of range.
func (s Settings) PRSkillTimeout() time.Duration {
	m := s.PRSkillMinutes
	if m < PRSkillMinutesMin || m > PRSkillMinutesMax {
		m = PRSkillMinutesDefault
	}
	return time.Duration(m) * time.Minute
}

// OpenPRTimeout is the longest opening pull requests in repos repositories takes on the machine:
// each repository's commit and push, text and forge calls, then linking them to each other.
func (s Settings) OpenPRTimeout(repos int) time.Duration {
	return time.Duration(max(repos, 1))*(2*PRStepTimeout+s.PRSkillTimeout()) + PRStepTimeout
}

// cleanSkillNames trims names of skills and drops empty and repeated ones.
func cleanSkillNames(names []string) []string {
	var out []string
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// BranchRulesFor returns the branch naming rules for a repository.
func (s Settings) BranchRulesFor(repo string) string {
	if r := strings.TrimSpace(s.RepoBranchRules[repo]); r != "" {
		return r
	}
	return strings.TrimSpace(s.BranchRules)
}

// SetupDone is Settings.Setup once the first-run setup was finished or skipped.
const SetupDone = "done"

// ClaudeStatus is what Settings shows about Claude Code.
type ClaudeStatus struct {
	Path    string // the executable Solo runs; "" when none was found
	Source  string // how it was found: "setting", "PATH", "default location" or "bundled"
	Version string
	Account string // such as "you@example.com · Max"; "" when unknown
	Err     string // why Claude Code can't be used; "" when it can
	// SignedOut: Claude Code runs, but no account or API key is signed in (Err says so too).
	SignedOut bool `json:",omitempty"`
	Models    []agent.ModelInfo
}

// FolderSuggestion is a folder that commonly holds projects, such as ~/code, found to hold git
// repositories: offered in the first-run setup for the user to add.
type FolderSuggestion struct {
	Path  string   // the folder, such as /home/you/code
	Repos []string // the repositories found in it
}

// ForgeStatus says whether the command-line tool of a forge the repositories push to is ready to open
// pull requests: installed and signed in.
type ForgeStatus struct {
	Kind  forge.Kind
	CLI   string   // "gh" or "glab"
	Repos []string // the repositories that push there
	Path  string   // where the CLI is; "" when it isn't installed
	// SignedIn: it is signed in, as Account (such as "octocat on github.com") when it said who.
	SignedIn bool
	Account  string
	Err      string // why it can't be checked, when it can't
	// Install is a command that installs the CLI on this system, or ""; InstallURL is its install page.
	// Login is the command that signs it in.
	Install, InstallURL, Login string
}

// Ready reports whether pull requests can be opened there.
func (f ForgeStatus) Ready() bool { return f.Path != "" && f.SignedIn }

// SearchHit is a message that matched a search.
type SearchHit struct {
	ThreadID string
	ItemID   int64
	Kind     string // ItemUser or ItemAssistant
	Snippet  string // the text around the match, on one line
	At       time.Time
}

// UsedFraction is how much of a limit an event says is used, from 0 to 1, and whether it says. Claude
// Code reports a fraction, which can pass 1 when usage runs past the cap; that shows as all used.
func UsedFraction(e agent.Event) (float64, bool) {
	if e.Utilization == nil {
		return 0, false
	}
	return min(max(*e.Utilization, 0), 1), true
}

// UsageReport is the usage history the Usage page draws.
type UsageReport struct {
	// Readings are the readings of each usage limit over the last week, oldest first. Claude Code sends
	// one when a turn's request is answered and the reading has changed, so there are none while Solo
	// is idle.
	Readings []UsageReading
	// Since is when the weekly limit's window began, or a week ago when no reading has said.
	Since time.Time
	// Threads are what each thread's turns cost since then, at API prices, most first. A card's leads
	// count toward its thread.
	Threads []UsageThread
}

// UsageReading is one reading of a usage limit.
type UsageReading struct {
	At       time.Time
	Kind     string  // five_hour, seven_day, …
	Used     float64 // the fraction of the limit used, 0 to 1
	ResetsAt time.Time
}

// UsageThread is what a thread's turns cost over a span.
type UsageThread struct {
	ThreadID string
	Title    string
	Kind     string // UsageKindSolo, UsageThread or UsageKindCard; "" for a thread since deleted
	CostUSD  float64
	Turns    int
}

// The kinds of thread that use Claude (UsageThread.Kind).
const (
	UsageKindSolo   = "solo"
	UsageKindThread = "thread"
	UsageKindCard   = "card"
)
