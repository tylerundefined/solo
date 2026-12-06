//go:build !js

package core

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"slices"

	"github.com/tyler-builds/solo/internal/forge"
	"github.com/tyler-builds/solo/internal/git"
	"github.com/tyler-builds/solo/internal/store"
)

// part is a Part with what Solo learns at run time.
type part struct {
	Part
	changed int        // files its branch changes from where it started; -1 until counted
	forge   forge.Kind // where its pull requests go; found with the change count
	// fresh: its branch has changes since its pull request merged (Part.Landed), found with the change
	// count: new work, still to land.
	fresh bool
}

func (p *part) prOpen() bool { return p.PR != nil && p.PR.State == forge.StateOpen }

// landed reports whether a part's work is all in its merged pull request: changed still counts it
// against where the branch started, but none of it is left to land, unless it changed since (fresh).
func (p *part) landed() bool { return p.PR != nil && p.PR.State == forge.StateMerged && !p.fresh }

// loadParts reads a thread's parts from its row: the parts column, or, for rows written before
// threads could span repositories, its single repository's columns.
func loadParts(row store.Thread) []*part {
	var ps []Part
	if row.Parts != "" {
		_ = json.Unmarshal([]byte(row.Parts), &ps)
	}
	if len(ps) == 0 && row.RepoPath != "" {
		p := Part{Repo: row.RepoPath, Worktree: row.WorktreePath, Branch: row.Branch, BaseBranch: row.BaseBranch, BaseCommit: row.BaseCommit}
		if row.PR != "" {
			var pr forge.PR
			if json.Unmarshal([]byte(row.PR), &pr) == nil {
				p.PR = &pr
			}
		}
		ps = []Part{p}
	}
	out := make([]*part, len(ps))
	for i := range ps {
		out[i] = &part{Part: ps[i], changed: -1}
	}
	return out
}

// syncRow writes the parts into the row: all of them as JSON, and the first into the single-repository
// columns, which most of the app reads.
func (t *thread) syncRow() {
	if len(t.parts) == 0 {
		return
	}
	ps := make([]Part, len(t.parts))
	for i, p := range t.parts {
		ps[i] = p.Part
	}
	data, _ := json.Marshal(ps)
	t.row.Parts = string(data)
	p0 := t.parts[0]
	t.row.RepoPath, t.row.WorktreePath, t.row.Branch, t.row.BaseBranch, t.row.BaseCommit =
		p0.Repo, p0.Worktree, p0.Branch, p0.BaseBranch, p0.BaseCommit
	t.row.PR = ""
	if p0.PR != nil {
		data, _ := json.Marshal(p0.PR)
		t.row.PR = string(data)
	}
}

// advanceBase moves each of a worker's BaseCommits up to where its branch last took its base branch in
// (a thread merging the base to resolve its pull request's conflicts, say), as what the branch changes
// is diffed against it: the file counts, the Changes view, the PR text and the reviewer's diff. Left
// where it was, they would show everything that landed on the base since as the thread's own work. It
// never moves backwards or sideways, and leaves alone parts in place (no branch) and a pull request
// that is its base branch's own, whose base the thread doesn't follow.
func (c *Core) advanceBase(ctx context.Context, id string) {
	type spot struct{ repo, worktree, baseBranch, from string }
	c.mu.Lock()
	t := c.threads[id]
	if t == nil || t.row.Kind != store.KindWorker {
		c.mu.Unlock()
		return
	}
	var todo []spot
	for _, p := range t.parts {
		if p.InPlace || p.Worktree == "" || p.BaseBranch == "" || p.BaseCommit == "" || (p.PR != nil && p.PR.Head == p.BaseBranch) {
			continue
		}
		todo = append(todo, spot{p.Repo, p.Worktree, p.BaseBranch, p.BaseCommit})
	}
	c.mu.Unlock()
	moved := map[string]string{}
	for _, s := range todo {
		ref := "refs/remotes/origin/" + s.baseBranch
		if _, err := git.Run(ctx, s.worktree, "rev-parse", "--verify", "-q", ref); err != nil {
			ref = "refs/heads/" + s.baseBranch
		}
		mb, err := git.Run(ctx, s.worktree, "merge-base", "HEAD", ref)
		if err != nil || mb == "" || mb == s.from {
			continue
		}
		if head, err := git.Run(ctx, s.worktree, "rev-parse", "HEAD"); err != nil || head == mb {
			continue // the branch is in its base (it landed there, or pushed to it): nothing was taken in
		}
		if _, err := git.Run(ctx, s.worktree, "merge-base", "--is-ancestor", s.from, mb); err != nil {
			continue // the base was rewritten, or the branch started past it: not a merge of the base
		}
		moved[s.repo] = mb
	}
	if len(moved) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if t = c.threads[id]; t == nil {
		return
	}
	for _, s := range todo {
		if p := t.part(s.repo); p != nil && moved[s.repo] != "" && p.BaseCommit == s.from {
			p.BaseCommit = moved[s.repo]
		}
	}
	if err := c.saveLocked(t); err != nil {
		c.log.Warn("core: saving a moved base commit", "thread", id, "err", err)
	}
}

// saveLocked saves a thread. Call with c.mu held.
func (c *Core) saveLocked(t *thread) error {
	t.syncRow()
	if c.closed {
		// Closing stops the sessions; what that does to a thread (a question cancelled, a turn cut off)
		// isn't its real state, which load works out from what was saved before.
		return nil
	}
	return c.db.SaveThread(&t.row)
}

// part finds a thread's part by repository path or folder name.
func (t *thread) part(repo string) *part {
	for _, p := range t.parts {
		if p.Repo == repo || filepath.Base(p.Repo) == repo {
			return p
		}
	}
	return nil
}

// threadDir holds a multi-repository thread's worktrees, one folder per repository; its session runs
// there. It is named from the thread's title when its worktrees are made. The title can change after
// that (nameTitle renames a new thread), so once a worktree is in one the folder is the one that holds
// it. Only a folder under threads counts: a card that started with one repository keeps that worktree
// in the folder every thread of the repository shares (worktreePath), and the ones added to it
// (add_repo) go in its threadDir. A card's parts count by where they were made (Part.Home), so Restore
// finds the same folder after Done removed the worktrees.
func (c *Core) threadDir(row store.Thread) string {
	root := filepath.Join(c.worktreesDir(), "threads")
	for _, p := range loadParts(row) {
		if d, ok := threadsFolder(root, cmp.Or(p.Worktree, p.Home)); ok && !p.InPlace {
			return d
		}
	}
	return filepath.Join(root, git.Slug(row.Title)+"-"+row.ID[:6])
}

// threadsFolder is the thread's folder under root (threads) that holds the worktree at path, if any.
func threadsFolder(root, path string) (string, bool) {
	if path == "" {
		return "", false
	}
	d := filepath.Dir(path)
	return d, filepath.Dir(d) == root
}

// partDirs are the folder names of a thread's repositories inside its threadDir: their names, made
// unique when two share one.
func partDirs(repos []string) []string {
	seen := map[string]int{}
	for _, r := range repos {
		seen[filepath.Base(r)]++
	}
	out := make([]string, len(repos))
	for i, r := range repos {
		name := filepath.Base(r)
		if seen[name] > 1 {
			h := sha256.Sum256([]byte(r))
			name += "-" + hex.EncodeToString(h[:2])
		}
		out[i] = name
	}
	return out
}

// partWorktreePath is where part i of a thread lives. A single-repository thread keeps the layout it
// always had; it depends only on the thread, so Restore finds the same path (and with it the Claude
// session, which is keyed by directory). A card's parts keep the path they were made at (Part.Home),
// since its folders can change (add_repo).
func (c *Core) partWorktreePath(row store.Thread, repos []string, i int) string {
	if ps := loadParts(row); i < len(ps) && ps[i].Repo == repos[i] && ps[i].Home != "" {
		return ps[i].Home
	}
	if d := cardDir(row); d != "" {
		return filepath.Join(d, partDirs(repos)[i]) // a card's worktrees are in the folder its sessions run in
	}
	if len(repos) == 1 {
		return c.worktreePath(repos[0], git.Slug(row.Title)+"-"+row.ID[:6])
	}
	return filepath.Join(c.threadDir(row), partDirs(repos)[i])
}

func (t *thread) repos() []string {
	out := make([]string, len(t.parts))
	for i, p := range t.parts {
		out[i] = p.Repo
	}
	return out
}

// addedPartPath is where a repository added to a card (addCardPart) gets its worktree: in the card's
// threadDir, under its folder name, made unique as partDirs does. The card's other worktrees stay
// where they are.
func (c *Core) addedPartPath(row store.Thread, repos []string, repo string) string {
	all := append(slices.Clone(repos), repo)
	return filepath.Join(c.threadDir(row), partDirs(all)[len(all)-1])
}

// cardDir is the folder a card's builder and leads run their sessions in (CardState.Dir), or "" when
// the row isn't a card's builder, or its card hasn't fixed one.
func cardDir(row store.Thread) string {
	if row.Card == "" || row.Kind != store.KindWorker {
		return ""
	}
	var cs CardState
	if json.Unmarshal([]byte(row.Card), &cs) != nil {
		return ""
	}
	return cs.Dir
}

// pinLayoutLocked fixes where a card's folders are before they can change: the folder its sessions
// run in (CardState.Dir) and where each part's worktree is (Part.Home). A card made before these were
// kept gets them from its layout now, the first time its folders change. Call with c.mu held; save
// after.
func (c *Core) pinLayoutLocked(t *thread) {
	cs := t.card()
	if cs == nil || !t.isCardBuilder() || t.inPlace() {
		return // not a card's builder, or one that works in the folder itself
	}
	t.syncRow()
	repos := t.repos()
	for i, p := range t.parts {
		if p.Home == "" && !p.InPlace {
			p.Home = cmp.Or(p.Worktree, c.partWorktreePath(t.row, repos, i))
		}
	}
	if cs.Dir == "" {
		cs.Dir = c.sessionDir(t.row)
		raw, _ := json.Marshal(cs)
		t.row.Card = string(raw)
	}
	t.syncRow()
}

// outsideDirs are a thread's worktrees outside the folder its session runs in: those of repositories
// added to a card that started with one (add_repo). Its sessions are given them as additional
// directories.
func (c *Core) outsideDirs(row store.Thread) []string {
	dir := c.sessionDir(row)
	var out []string
	for _, p := range loadParts(row) {
		if p.Worktree != "" && (dir == "" || !within(p.Worktree, dir)) {
			out = append(out, p.Worktree)
		}
	}
	return out
}

// sessionDir is where a worker's session runs: its worktree, or for several repositories the folder
// that holds their worktrees. A card's stays where it first ran (CardState.Dir), whatever folders it
// gains or loses.
func (c *Core) sessionDir(row store.Thread) string {
	if d := cardDir(row); d != "" {
		return d
	}
	ps := loadParts(row)
	if len(ps) > 1 {
		return c.threadDir(row)
	}
	if len(ps) == 1 && ps[0].InPlace {
		return ps[0].Repo
	}
	return row.WorktreePath
}

// inPlace reports whether a thread works directly in a folder that isn't in git.
func (t *thread) inPlace() bool { return len(t.parts) == 1 && t.parts[0].InPlace }
