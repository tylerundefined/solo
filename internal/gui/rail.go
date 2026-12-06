package gui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/tyler-builds/jamb/ui"

	"github.com/tyler-builds/solo/internal/chartspec"
	"github.com/tyler-builds/solo/internal/core"
	"github.com/tyler-builds/solo/internal/forge"
)

// railGroups orders the rail: what needs the user first, then work in progress, then results.
var railGroups = []struct {
	title    string
	statuses []string
}{
	{"Needs answer", []string{core.StatusWaiting}},
	{"Failed", []string{core.StatusFailed, statusChecksFailed, statusConflicts}},
	{"Ready", []string{core.StatusIdle}},
	{"Waiting for checks", []string{statusChecksRunning}},
	{"In review", []string{statusInReview}},
	{"Finished", []string{statusFinished}},
	{"No changes", []string{statusNoChanges}},
	{"Merged", []string{core.StatusMerged}},
	{"Stopped", []string{core.StatusInterrupted}},
	// Pinned to the foot of the rail, one line each: work in progress needs nothing from the user, but
	// stays in sight.
	{"Working", []string{core.StatusRunning, core.StatusStarting, core.StatusQueued, core.StatusBackground}},
}

// matchesQuery reports whether a thread's title or one of its repositories contains every word of the
// rail's filter, ignoring case.
func matchesQuery(th core.ThreadView, query string) bool {
	hay := strings.ToLower(th.Title + " " + repoLabel(th))
	for _, w := range strings.Fields(strings.ToLower(query)) {
		if !strings.Contains(hay, w) {
			return false
		}
	}
	return true
}

// inRail reports whether a thread shows in the rail: a worker the user hasn't marked done.
func inRail(th core.ThreadView) bool { return th.IsWorker && th.DoneAt.IsZero() }

// needsUser reports whether a thread waits on the user: a question, a failure, merge conflicts on its
// pull request, or work to review. A scratch thread (store.Thread.Scratch) has no work to review: only
// a question or a failure.
func needsUser(th core.ThreadView) bool {
	if th.Card != nil && th.Card.Column != "" {
		return th.Card.Column == core.CardColYou // the card's column says whose move it is
	}
	if th.Scratch {
		return th.Status == core.StatusWaiting || th.Status == core.StatusFailed
	}
	if shownStatus(th) == statusConflicts {
		return true // its pull request can't merge until the conflicts are resolved
	}
	if len(cardPRs(th)) > 0 && !th.CanMergeLocal { // every repository's changes are in an open pull request
		return mergeWaits(th)
	}
	return th.Status == core.StatusWaiting || th.Status == core.StatusFailed ||
		(th.Status == core.StatusIdle && (th.CanMerge || th.CanOpenPR))
}

// mergeWaits reports whether one of a thread's open pull requests waits for the user's Merge: its
// checks passed, and auto-merge is off.
func mergeWaits(th core.ThreadView) bool {
	if len(th.Parts) > 1 {
		return slices.ContainsFunc(th.Parts, func(p core.PartView) bool {
			return p.CanMerge && p.PR != nil && p.PR.State == forge.StateOpen && !p.PR.AutoMerge
		})
	}
	return th.CanMerge && th.PR != nil && th.PR.State == forge.StateOpen && !th.PR.AutoMerge
}

// asksToLand reports whether marking a thread done asks first because its changes haven't landed:
// not for a scratch thread, which the user never meant to land (its branch is kept all the same).
func asksToLand(th core.ThreadView) bool { return th.Unlanded && !th.Scratch }

// rowTime is a rail row's time: how long its turn has run, how long its background work has run while
// it waits on it, or else how long ago it changed.
func (a *App) rowTime(ctx *ui.Context, th core.ThreadView) (string, ui.Color) {
	t := ctx.Theme()
	now := a.now()
	switch {
	case th.InTurn && !th.TurnStarted.IsZero():
		return elapsed(th.TurnStarted, now), t.TextMuted
	case th.Status == core.StatusBackground && !bgSince(th).IsZero():
		return elapsed(bgSince(th), now), t.TextMuted
	}
	return shortAgo(th.UpdatedAt, now), t.TextSubtle
}

func branchLabel(th core.ThreadView) string {
	if th.Branch == "" {
		return ""
	}
	return strings.TrimPrefix(th.Branch, "solo/")
}

// activityLine says what a thread is doing or did, in a line.
func (a *App) activityLine(th core.ThreadView) string {
	if s := shownStatus(th); s == statusChecksRunning || s == statusInReview || s == statusChecksFailed || s == statusConflicts {
		if open := openPRs(th); len(open) > 1 {
			return prsLine(open)
		} else if len(open) == 1 {
			return prLine(open[0])
		}
	}
	switch th.Status {
	case core.StatusQueued:
		return "Starting"
	case core.StatusStarting:
		return "Creating its worktree"
	case core.StatusWaiting:
		if qs := a.pending.Get()[th.ID]; len(qs) > 0 && len(qs[0].Questions) > 0 {
			if s := qs[0].Secret(); s != nil {
				return "Asks for a secret: " + s.Name
			}
			return "Asks: " + qs[0].Questions[0].Question
		}
		return "Needs your answer"
	case core.StatusFailed:
		return firstLine(th.Error)
	case core.StatusRunning:
		if th.Retry != "" {
			return th.Retry
		}
		if th.Step != nil {
			return a.stepLabel(*th.Step)
		}
		for i := len(th.Live) - 1; i >= 0; i-- {
			if !th.Live[i].Thinking {
				if l := lastLine(th.Live[i].Text); l != "" {
					return l
				}
			}
		}
		return "Thinking"
	case core.StatusBackground:
		if len(th.Background) == 0 {
			return "Reading its background work's results"
		}
		return "Waiting on " + bgLine(th)
	case core.StatusInterrupted:
		return "Stopped"
	case core.StatusMerged:
		if pr := th.PR; pr != nil && pr.State == forge.StateMerged && pr.Head == th.BaseBranch {
			// Its base branch was that pull request's: its work went in with it, not into that branch alone.
			return fmt.Sprintf("Merged with %s #%d", pr.Kind.Noun(), pr.Number)
		}
		if th.BaseBranch != "" {
			return "Merged into " + th.BaseBranch
		}
		return "Merged"
	}
	if th.Summary != "" {
		return firstLine(stripMarkdown(th.Summary))
	}
	return firstLine(th.Prompt)
}

// prLine says where a pull request stands: "PR #7 · waiting for checks".
func prLine(pr *forge.PR) string {
	parts := []string{fmt.Sprintf("%s #%d", pr.Kind.Noun(), pr.Number)}
	switch {
	case pr.Draft:
		parts = append(parts, "draft")
	case pr.Conflicts:
		parts = append(parts, "merge conflicts")
	case pr.Checks == forge.ChecksFailing:
		parts = append(parts, "checks failed")
	case pr.Mergeable:
		parts = append(parts, "ready to merge")
	case pr.Blocked != "":
		parts = append(parts, pr.Blocked)
	}
	if pr.AutoMerge {
		parts = append(parts, "auto-merge on")
	}
	return strings.Join(parts, " · ")
}

// prsLine sums up several pull requests: "3 PRs · 1 failing", "3 PRs · 1 conflicting".
func prsLine(prs []*forge.PR) string {
	conflicting, failing, ready, drafts := 0, 0, 0, 0
	for _, pr := range prs {
		switch {
		case pr.Draft:
			drafts++
		case pr.Conflicts:
			conflicting++
		case pr.Checks == forge.ChecksFailing:
			failing++
		case pr.Mergeable:
			ready++
		}
	}
	parts := []string{fmt.Sprintf("%d %ss", len(prs), prs[0].Kind.Noun())}
	switch {
	case conflicting > 0:
		parts = append(parts, fmt.Sprintf("%d conflicting", conflicting))
	case failing > 0:
		parts = append(parts, fmt.Sprintf("%d failing", failing))
	case ready == len(prs):
		parts = append(parts, "ready to merge")
	case ready > 0:
		parts = append(parts, fmt.Sprintf("%d ready", ready))
	case drafts == len(prs):
		parts = append(parts, "drafts")
	default:
		parts = append(parts, "waiting for checks")
	}
	return strings.Join(parts, " · ")
}

// stepLabel says what a tool call in progress is doing: "Running pnpm test".
func (a *App) stepLabel(d core.ToolData) string {
	_, verb, detail := a.describeTool(d)
	if d.Name == "Bash" && verb != "Ran" {
		return verb // what the command is for says more than the command
	}
	if p, ok := presentTense[verb]; ok {
		verb = p
	}
	if detail == "" {
		return verb
	}
	return verb + " " + detail
}

var presentTense = map[string]string{
	"Read": "Reading", "Edited": "Editing", "Wrote": "Writing", "Ran": "Running", "Searched": "Searching",
	"Found files": "Finding files", "Fetched": "Fetching", "Searched the web": "Searching the web",
	"Updated the plan": "Planning", "Started thread": "Starting thread", "Messaged": "Messaging",
	"Checked": "Checking", "Read transcript": "Reading", "Reviewed changes": "Reviewing changes of",
	"Listed threads": "Listing threads", "Listed repositories": "Listing repositories",
	"Stopped": "Stopping", "Asked you": "Asking you", "Answered": "Answering", "Proposed merge": "Proposing a merge of",
	"Loaded tools": "Loading tools", "Subagent": "Running subagent",
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(core.DropImages(lines[i])); l != "" {
			return stripMarkdown(l)
		}
	}
	return ""
}

// stripMarkdown removes the emphasis and code marks of a one-line summary, and its images and charts.
func stripMarkdown(s string) string {
	r := strings.NewReplacer("**", "", "`", "", "__", "", "# ", "")
	return strings.TrimLeft(r.Replace(core.DropImages(chartspec.Without(s))), "-* ")
}

// shortAgo is a compact time from t until now (App.now): "now", "4m", "3h", "2d".
func shortAgo(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}
