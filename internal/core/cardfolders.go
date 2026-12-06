//go:build !js

package core

// A card's folders after it started. Its builder adds a repository the task turns out to need (add_repo)
// or takes off one it doesn't (remove_repo), and works in the added ones on the card's branch.
//
// Claude keys a session by its folder, so the card's sessions never move: the folder they run in
// (CardState.Dir) is fixed when the card is made, and its worktrees are inside it, so any of them can
// go. A card from before keeps the layout it had (pinLayoutLocked): one that started with one
// repository keeps it where it was, and the repositories added to it go in its threadDir, outside the
// session's folder (outsideDirs).

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/tyler-builds/solo/internal/agent"
	"github.com/tyler-builds/solo/internal/git"
)

// The card tools that change a card's folders, as the builder sees them (mcp__solo__<name>).
const (
	toolAddRepo    = "add_repo"
	toolRemoveRepo = "remove_repo"
)

// folderTools are the card tools that change a card's folders.
func folderTools() []agent.ToolSpec {
	repo := func(desc string) json.RawMessage {
		b, _ := json.Marshal(map[string]any{"type": "object", "required": []string{"repo"},
			"properties": map[string]any{"repo": map[string]any{"type": "string", "description": desc}}})
		return b
	}
	return []agent.ToolSpec{
		{Name: toolAddRepo,
			Description: "Add a repository Solo knows to this card when the task needs one it doesn't have. Solo makes a git worktree of it at once, on the card's branch, from the latest commit of its default branch, and tells you its path. It takes effect at once.",
			InputSchema: repo("The repository's folder name or path, as Solo knows it.")},
		{Name: toolRemoveRepo,
			Description: "Take a repository off this card when the task doesn't need it, Solo's wrong guess say. Solo commits any uncommitted edits in it and removes its worktree; its branch goes too, unless it has commits, which keeps it. A repository with an open pull request and the card's only one stay: add the right one first. It takes effect at once.",
			InputSchema: repo("The repository's folder name or path, one of the card's.")},
	}
}

// folderTool serves a builder's add_repo or remove_repo.
func (c *Core) folderTool(t *thread, name string, args json.RawMessage) (string, bool) {
	var in struct {
		Repo string `json:"repo"`
	}
	if json.Unmarshal(args, &in) != nil {
		return "The arguments aren't valid JSON.", true
	}
	if in.Repo = strings.TrimSpace(in.Repo); in.Repo == "" {
		return "repo is empty: name a repository by its folder name or path.", true
	}
	c.mu.Lock()
	id := ""
	if t.isCardBuilder() && t.card() != nil {
		id = t.row.ID
	}
	c.mu.Unlock()
	if id == "" {
		return "This card is gone.", true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var text string
	var err error
	if name == toolAddRepo {
		text, err = c.addCardPart(ctx, id, in.Repo)
		if err != nil {
			return "Not added: " + err.Error(), true
		}
	} else {
		text, err = c.removeCardPart(ctx, id, in.Repo)
		if err != nil {
			return "Not removed: " + err.Error(), true
		}
	}
	return text, false
}

// cardFolderCheckLocked says why a card's folders can't change now, or nil. Call with c.mu held.
func cardFolderCheckLocked(b *thread) error {
	if b == nil || b.card() == nil {
		return fmt.Errorf("this card is gone")
	}
	if b.cardOver || Finished(b.row.Status) || !b.row.DoneAt.IsZero() {
		return fmt.Errorf("this card's work is over (landed, marked done or discarded), so its folders stay as they are")
	}
	if b.inPlace() {
		return fmt.Errorf("this card works directly in %s, not in a git worktree, so it can't take other folders; a task across folders needs a card of its own, which the user adds", b.parts[0].Repo)
	}
	return nil
}

// knownRepos lists the repositories Solo knows, for a builder that named one it doesn't.
func (c *Core) knownRepos() string {
	repos := c.RepoPaths()
	if len(repos) == 0 {
		return "none"
	}
	return strings.Join(repos, ", ")
}

// addCardPart adds a repository to a card (by its builder): a worktree of it on the card's branch, from
// the latest commit of its default branch. It returns what the builder is told.
func (c *Core) addCardPart(ctx context.Context, builderID, name string) (string, error) {
	repo, err := c.ResolveRepo(name)
	if err != nil {
		if dir, ok := c.ResolvePlain(name); ok {
			return "", fmt.Errorf("%w. Ask the user if the task can't do without it", aloneErr(dir))
		}
		return "", fmt.Errorf("%w. The repositories Solo knows: %s", err, c.knownRepos())
	}
	if !git.HasCommits(ctx, repo) {
		return "", fmt.Errorf("%w. Ask the user if the task can't do without it", aloneErr(repo))
	}

	c.mu.Lock()
	b := c.threads[builderID]
	if err := cardFolderCheckLocked(b); err != nil {
		c.mu.Unlock()
		return "", err
	}
	for _, p := range b.parts {
		if p.Repo == repo {
			c.mu.Unlock()
			if p.Worktree == "" {
				return "", fmt.Errorf("%s is already on the card", repo)
			}
			return "", fmt.Errorf("%s is already on the card, at %s", repo, p.Worktree)
		}
	}
	if b.parts[0].Worktree == "" {
		// Its worktrees aren't made yet: startWorker makes this one with the others. Once it has begun
		// to, it has the list it makes them from.
		if b.row.Status != StatusQueued {
			c.mu.Unlock()
			return "", fmt.Errorf("the card is still starting; try again in a moment")
		}
		b.parts = append(b.parts, &part{Part: Part{Repo: repo, Branch: b.parts[0].Branch}, changed: -1})
		err := c.saveLocked(b)
		v := c.viewLocked(b)
		c.mu.Unlock()
		if err != nil {
			return "", err
		}
		c.notify(Change{Kind: ChangeThread, ThreadID: builderID, PrevStatus: v.Status, Status: v.Status})
		return fmt.Sprintf("Added %s to the card; its worktree is made when the card starts.", repo), nil
	}
	c.pinLayoutLocked(b) // before the count of its parts changes what the layout would be
	if err := c.saveLocked(b); err != nil {
		c.mu.Unlock()
		return "", err
	}
	branch := b.parts[0].Branch
	path := c.addedPartPath(b.row, b.repos(), repo)
	kept := slices.Contains(b.card().Kept, repo)
	c.mu.Unlock()

	base, err := git.LatestBase(ctx, repo, "")
	if err != nil {
		return "", fmt.Errorf("%s: %w", filepath.Base(repo), err)
	}
	if base.FetchErr != nil {
		c.addNotice(builderID, "warning", fmt.Sprintf("Couldn't fetch %s of %s from origin, so it starts from the last copy fetched.", base.Branch, filepath.Base(repo)))
	}
	var wt git.Worktree
	if _, err := git.Run(ctx, repo, "rev-parse", "--verify", "-q", "refs/heads/"+branch); err == nil {
		if !kept {
			return "", fmt.Errorf("%s already has a branch named %s that isn't this card's, so the card's work can't go there; ask the user what to do", repo, branch)
		}
		// remove_repo kept the branch for its commits: the card picks it up again.
		if wt, err = git.RestoreWorktree(ctx, repo, path, branch, base.Ref); err != nil {
			return "", fmt.Errorf("making %s's worktree: %w", filepath.Base(repo), err)
		}
		if wt.BaseCommit, err = git.Run(ctx, repo, "merge-base", base.Ref, branch); err != nil {
			wt.BaseCommit = ""
		}
	} else if wt, err = git.AddWorktree(ctx, repo, path, branch, base.Ref); err != nil {
		return "", fmt.Errorf("making %s's worktree: %w", filepath.Base(repo), err)
	}

	c.mu.Lock()
	b = c.threads[builderID]
	err = cardFolderCheckLocked(b)
	if err == nil && slices.ContainsFunc(b.parts, func(p *part) bool { return p.Repo == repo }) {
		err = fmt.Errorf("%s is already on the card", repo)
	}
	if err != nil { // it changed meanwhile: what was made goes again
		c.mu.Unlock()
		_ = git.RemoveWorktree(ctx, repo, wt.Path, branch, !kept)
		return "", err
	}
	b.parts = append(b.parts, &part{Part: Part{Repo: repo, Worktree: wt.Path, Branch: branch, BaseBranch: base.Branch,
		BaseCommit: wt.BaseCommit, Home: wt.Path}, changed: -1})
	cs := b.card()
	cs.Kept = slices.DeleteFunc(cs.Kept, func(r string) bool { return r == repo })
	from := fmt.Sprintf("created from %s (commit %s)", base.Ref, shortCommit(wt.BaseCommit))
	if kept {
		from = fmt.Sprintf("the card's branch kept from before, with its commits (it started from %s)", shortCommit(wt.BaseCommit))
	}
	if !b.inTurn { // the builder called it, or will hear of it with its next message
		cs.Folders += fmt.Sprintf("- Added %s: its worktree is %s, on branch %s, %s.\n", repo, wt.Path, branch, from)
	}
	cs.addStep("Added "+filepath.Base(repo), CardBySolo)
	c.setCardLocked(b, *cs)
	v := c.viewLocked(b)
	c.mu.Unlock()
	c.addNotice(builderID, "info", fmt.Sprintf("Working on branch %s from %s in %s too.", branch, base.Ref, filepath.Base(repo)))
	c.notify(Change{Kind: ChangeThread, ThreadID: builderID, PrevStatus: v.Status, Status: v.Status})
	go c.countChanges(builderID)
	return fmt.Sprintf("Added %s to the card. Its worktree is %s, on branch %s, %s.", repo, wt.Path, branch, from), nil
}

// removeCardPart takes a repository off a card (by its builder): its worktree goes, and its branch
// unless it has commits. It returns what the builder is told.
func (c *Core) removeCardPart(ctx context.Context, builderID, name string) (string, error) {
	c.mu.Lock()
	b := c.threads[builderID]
	if err := cardFolderCheckLocked(b); err != nil {
		c.mu.Unlock()
		return "", err
	}
	p := b.part(name)
	if p == nil {
		repos := strings.Join(b.repos(), ", ")
		c.mu.Unlock()
		return "", fmt.Errorf("%s isn't on the card; its repositories are %s", name, repos)
	}
	if len(b.parts) == 1 {
		c.mu.Unlock()
		return "", fmt.Errorf("%s is the card's only repository, so it stays; add the one the task needs with add_repo first", p.Repo)
	}
	c.pinLayoutLocked(b) // before the count of its parts changes what the layout would be
	dir := c.sessionDir(b.row)
	if p.Worktree != "" && (p.Worktree == dir || p.Home == dir) {
		c.mu.Unlock()
		return "", fmt.Errorf("%s's worktree is the folder the card's sessions run in, so it stays; leave it alone instead", p.Repo)
	}
	if p.prOpen() {
		c.mu.Unlock()
		return "", fmt.Errorf("%s has an open pull request (%s), so it stays until that is merged or closed", p.Repo, p.PR.URL)
	}
	// Off the card at once, so nothing else (a count of its changes, a merge) reaches for it.
	gone := p.Part
	b.parts = slices.DeleteFunc(b.parts, func(x *part) bool { return x == p })
	title := b.row.Title
	err := c.saveLocked(b)
	c.mu.Unlock()
	if err != nil {
		return "", err
	}

	// Edits it didn't commit are committed, so taking its worktree away loses nothing; the branch stays
	// when it has commits of its own.
	keep := false
	if gone.Worktree != "" {
		if _, err := os.Stat(gone.Worktree); err == nil {
			if _, err := git.CommitAll(ctx, gone.Worktree, uncommittedPrefix+title); err != nil {
				c.log.Warn("card: keeping a removed repository's work", "repo", gone.Repo, "err", err)
				keep = true
			}
		}
	}
	if _, err := git.Run(ctx, gone.Repo, "rev-parse", "--verify", "-q", "refs/heads/"+gone.Branch); err == nil && !keep {
		n, err := git.Run(ctx, gone.Repo, "rev-list", "--count", gone.BaseCommit+".."+gone.Branch)
		keep = gone.BaseCommit == "" || err != nil || n != "0"
	}
	rmErr := git.RemoveWorktree(ctx, gone.Repo, gone.Worktree, gone.Branch, !keep)
	if rmErr != nil {
		c.log.Warn("card: removing a repository's worktree", "repo", gone.Repo, "err", rmErr)
	} else if d, ok := threadsFolder(filepath.Join(c.worktreesDir(), "threads"), gone.Worktree); ok && d != dir {
		// The card's folder of added worktrees goes when the last of them does (os.Remove keeps it while
		// it holds any), so threadDir falls back to the title, and nothing is left behind if it changed.
		_ = os.Remove(d)
	}

	what := fmt.Sprintf("its worktree %s is gone", gone.Worktree)
	if gone.Worktree == "" {
		what = "it had no worktree yet"
	} else if rmErr != nil {
		what = fmt.Sprintf("Solo couldn't remove its worktree %s (%v), so leave it alone", gone.Worktree, rmErr)
	}
	if keep {
		what += fmt.Sprintf("; its branch %s has commits, so it is kept, and add_repo puts it back on the card", gone.Branch)
	}
	c.mu.Lock()
	b = c.threads[builderID]
	var v ThreadView
	if b != nil {
		if cs := b.card(); cs != nil {
			if keep && !slices.Contains(cs.Kept, gone.Repo) {
				cs.Kept = append(cs.Kept, gone.Repo)
			}
			if !b.inTurn {
				cs.Folders += fmt.Sprintf("- Removed %s: %s. Don't work in it.\n", gone.Repo, what)
			}
			cs.addStep("Removed "+filepath.Base(gone.Repo), CardBySolo)
			c.setCardLocked(b, *cs)
		}
		v = c.viewLocked(b)
	}
	c.mu.Unlock()
	notice := fmt.Sprintf("Took %s off the card: %s.", filepath.Base(gone.Repo), what)
	c.addNotice(builderID, "info", notice)
	c.notify(Change{Kind: ChangeThread, ThreadID: builderID, PrevStatus: v.Status, Status: v.Status})
	go c.countChanges(builderID)
	return fmt.Sprintf("Removed %s from the card: %s.", gone.Repo, what), nil
}

// shortCommit is a commit's first 12 characters, as git shows one.
func shortCommit(c string) string { return c[:min(len(c), 12)] }
