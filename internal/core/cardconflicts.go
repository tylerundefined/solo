//go:build !js

package core

// Trouble on a card's pull request: merge conflicts with its base, or failed checks. Solo's chat hears
// nothing about cards, so the card handles them itself (unless Settings.OnChecksFail is ChecksNotify,
// where the card waits in Your turn for the user): its builder is asked to merge the base in and resolve
// the conflicts, or to fix the checks, and Solo pushes its commits when its turn ends. A card at work
// is asked when its turn ends. It is asked once per trouble: a builder that couldn't fix it leaves the
// card in Your turn.

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/tyler-builds/solo/internal/forge"
)

// cardPRTrouble acts on conflicts or failed checks on a card's pull request (from pr.go, or at the end
// of its builder's turn): it hands them to the builder now, unless the card is at work, the user handles
// them, or the builder just tried.
func (c *Core) cardPRTrouble(id string) {
	if c.Settings().OnChecksFail == ChecksNotify {
		return
	}
	c.mu.Lock()
	b := c.threads[id]
	if b == nil || !b.isCardBuilder() || b.cardOver || Finished(b.row.Status) || !b.row.DoneAt.IsZero() {
		c.mu.Unlock()
		return
	}
	cs := b.card()
	if cs == nil || cs.Reviewer != "" || b.inTurn || Active(b.row.Status) || b.row.Status == StatusQueued || b.resolving {
		c.mu.Unlock()
		return // at work: asked when its turn ends
	}
	if b.row.Status == StatusInterrupted || b.row.Status == StatusFailed {
		c.mu.Unlock()
		return // the user stopped it, or it failed: the card waits on them
	}
	text, kind := prTroubleBrief(b)
	if text == "" || cs.Conflicts == kind {
		c.mu.Unlock()
		return // nothing wrong, or it just tried
	}
	cs.Conflicts = kind
	c.setCardLocked(b, *cs)
	c.mu.Unlock()
	what := "resolve the conflicts"
	if kind == cardTroubleChecks {
		what = "fix the failed checks"
	}
	c.addNotice(id, "info", "Solo asked the builder to "+what+".")
	c.updateCard(id, func(cs *CardState) { cs.addStep("Asked to "+what, CardBySolo) })
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := c.SendSynthetic(ctx, id, text); err != nil {
			c.addNotice(id, "error", "Solo couldn't ask the builder to "+what+": "+err.Error())
		}
	}()
}

// What a card's builder was last asked to fix on its pull request (CardState.Conflicts).
const cardTroubleChecks = "checks"

// prTroubleBrief is a builder's instructions for its pull requests' trouble, and which it is
// (CardConflictsResolving or cardTroubleChecks): conflicts first, as merging the base in runs the checks
// again. "" when there is none. Call with c.mu held.
func prTroubleBrief(b *thread) (string, string) {
	multi := len(b.parts) > 1
	noun := func(p *part) string {
		n := fmt.Sprintf("%s #%d", p.PR.Kind.Noun(), p.PR.Number)
		if multi {
			n = fmt.Sprintf("%s's %s (your worktree %s)", filepath.Base(p.Repo), n, p.Worktree)
		}
		return n
	}
	var w strings.Builder
	if ps := conflictingParts(b); len(ps) > 0 {
		for _, p := range ps {
			with, merge := ConflictsBase(p.BaseBranch, p.PR)
			fmt.Fprintf(&w, "Your pull request %s conflicts with %s and can't merge. Resolve it: %s.\n", noun(p), with, ResolveSteps(merge))
		}
		w.WriteString("Don't push or merge the pull request: Solo pushes your commits when your turn ends. " +
			"Then report briefly what conflicted and how you resolved each one.")
		return w.String(), CardConflictsResolving
	}
	for _, p := range b.parts {
		if p.prOpen() && p.PR.Checks == forge.ChecksFailing {
			read := "gh pr checks"
			if p.PR.Kind == forge.GitLab {
				read = "glab ci view"
			}
			fmt.Fprintf(&w, "Checks failed on your pull request %s: %s. Read the failures (%s) and fix them, then commit.\n", noun(p), checkNames(p.PR.Failed), read)
		}
	}
	if w.Len() == 0 {
		return "", ""
	}
	w.WriteString("Don't push or merge the pull request: Solo pushes your commits when your turn ends. Then report briefly what failed and what you changed.")
	return w.String(), cardTroubleChecks
}

// conflictingParts are a thread's parts whose open pull request conflicts with its base. Call with
// c.mu held.
func conflictingParts(t *thread) []*part {
	var out []*part
	for _, p := range t.parts {
		if p.prOpen() && p.PR.Conflicts {
			out = append(out, p)
		}
	}
	return out
}
