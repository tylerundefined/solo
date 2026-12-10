package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func must(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := Run(context.Background(), dir, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newRepo makes a repository on main with one commit.
func newRepo(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	must(t, dir, "init", "-q", "-b", "main")
	must(t, dir, "config", "user.email", "test@example.com")
	must(t, dir, "config", "user.name", "Test")
	must(t, dir, "config", "commit.gpgsign", "false")
	write(t, filepath.Join(dir, "a.txt"), "one\ntwo\n")
	must(t, dir, "add", "-A")
	must(t, dir, "commit", "-q", "-m", "init")
	return dir
}

func TestScan(t *testing.T) {
	root := t.TempDir()
	newRepo(t, filepath.Join(root, "alpha"))
	newRepo(t, filepath.Join(root, "group", "beta"))
	newRepo(t, filepath.Join(root, "group", "beta", "nested")) // inside a repo: not listed
	newRepo(t, filepath.Join(root, "node_modules", "dep"))
	newRepo(t, filepath.Join(root, ".hidden", "x"))
	newRepo(t, filepath.Join(root, "a", "b", "c", "d", "deep"))
	got := Scan([]string{root, root}, 3, "")
	want := []string{filepath.Join(root, "alpha"), filepath.Join(root, "group", "beta")}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("scan:\n got %v\nwant %v", got, want)
	}
}

// A linked worktree of a repository the scan also finds is left out: the two share their branches. One
// of a repository outside the searched folders stays. The searched folder is reached through a link,
// as /home is on Fedora Atomic, while git writes the worktrees' real paths.
func TestScanLinkedWorktrees(t *testing.T) {
	ctx := context.Background()
	real := t.TempDir()
	root := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, root); err != nil {
		t.Fatal(err)
	}
	alpha := newRepo(t, filepath.Join(real, "alpha"))
	if _, err := AddWorktree(ctx, alpha, filepath.Join(real, "board", "alpha"), "feat/board", ""); err != nil {
		t.Fatal(err)
	}
	outside := newRepo(t, filepath.Join(t.TempDir(), "outside"))
	if _, err := AddWorktree(ctx, outside, filepath.Join(real, "outside-wt"), "feat/x", ""); err != nil {
		t.Fatal(err)
	}
	got := Scan([]string{root}, 3, "")
	want := []string{filepath.Join(root, "alpha"), filepath.Join(root, "outside-wt")}
	if !slices.Equal(got, want) {
		t.Fatalf("scan:\n got %v\nwant %v", got, want)
	}
}

func TestWorktreeChangesMerge(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t, filepath.Join(t.TempDir(), "repo"))
	wtPath := filepath.Join(t.TempDir(), "wt", "fix")
	wt, err := AddWorktree(ctx, repo, wtPath, "solo/fix", "")
	if err != nil {
		t.Fatal(err)
	}
	if wt.BaseBranch != "main" || wt.BaseCommit == "" {
		t.Fatalf("worktree %+v", wt)
	}

	write(t, filepath.Join(wtPath, "a.txt"), "one\n2\nthree\n")
	write(t, filepath.Join(wtPath, "new.txt"), "hello\nworld\n")
	changes, err := Changes(ctx, wtPath, wt.BaseCommit)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 2 || changes[0].Path != "a.txt" || changes[0].Added != 2 || changes[0].Removed != 1 ||
		changes[1].Path != "new.txt" || changes[1].Status != "?" || changes[1].Added != 2 {
		t.Fatalf("changes %+v", changes)
	}
	diff, err := Diff(ctx, wtPath, wt.BaseCommit)
	if err != nil || !strings.Contains(diff, "+three") || !strings.Contains(diff, "+hello") {
		t.Fatalf("diff %q %v", diff, err)
	}

	must(t, wtPath, "config", "user.email", "test@example.com")
	must(t, wtPath, "config", "user.name", "Test")
	if made, err := CommitAll(ctx, wtPath, "fix: things"); err != nil || !made {
		t.Fatalf("commit %v %v", made, err)
	}
	// Committed changes still count against the base.
	if changes, _ := Changes(ctx, wtPath, wt.BaseCommit); len(changes) != 2 {
		t.Fatalf("after commit %+v", changes)
	}

	if _, err := Merge(ctx, repo, wt.Branch, "main", "merge: fix"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(repo, "new.txt")); string(b) != "hello\nworld\n" {
		t.Fatalf("merged file %q", b)
	}
	if err := RemoveWorktree(ctx, repo, wtPath, wt.Branch, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wtPath); !os.IsNotExist(err) {
		t.Fatal("worktree still exists")
	}
	if out := must(t, repo, "branch", "--list", "solo/fix"); out != "" {
		t.Fatalf("branch not deleted: %q", out)
	}
}

func TestMergeConflictIsAborted(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t, filepath.Join(t.TempDir(), "repo"))
	wtPath := filepath.Join(t.TempDir(), "wt")
	wt, err := AddWorktree(ctx, repo, wtPath, "solo/x", "main")
	if err != nil {
		t.Fatal(err)
	}
	must(t, wtPath, "config", "user.email", "test@example.com")
	must(t, wtPath, "config", "user.name", "Test")
	write(t, filepath.Join(wtPath, "a.txt"), "branch\n")
	CommitAll(ctx, wtPath, "branch change")
	write(t, filepath.Join(repo, "a.txt"), "main\n")
	must(t, repo, "commit", "-qam", "main change")

	_, err = Merge(ctx, repo, wt.Branch, "main", "merge")
	var me *MergeError
	if !errors.As(err, &me) || len(me.Conflicts) != 1 || me.Conflicts[0] != "a.txt" {
		t.Fatalf("want conflict on a.txt, got %v", err)
	}
	if st := must(t, repo, "status", "--porcelain"); st != "" {
		t.Fatalf("repo left mid-merge: %q", st)
	}
}

// branchWith makes a branch off main whose commit writes the files.
func branchWith(t *testing.T, repo, name string, files map[string]string) {
	t.Helper()
	wt := filepath.Join(t.TempDir(), "wt")
	must(t, repo, "worktree", "add", "-q", "-b", name, wt, "main")
	for f, body := range files {
		write(t, filepath.Join(wt, f), body)
	}
	must(t, wt, "add", "-A")
	must(t, wt, "commit", "-q", "-m", "branch change")
	must(t, repo, "worktree", "remove", "--force", wt)
}

// The user's uncommitted edits stay put, whether or not they touch the files the merge changes.
func TestMergeKeepsUncommittedChanges(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t, filepath.Join(t.TempDir(), "repo"))
	write(t, filepath.Join(repo, "a.txt"), "one\ntwo\nthree\nfour\nfive\nsix\n")
	must(t, repo, "commit", "-qam", "longer")
	branchWith(t, repo, "solo/other-file", map[string]string{"b.txt": "b\n"})
	branchWith(t, repo, "solo/same-file", map[string]string{"a.txt": "one\ntwo\nthree\nfour\nfive\nSIX\n"})

	write(t, filepath.Join(repo, "a.txt"), "ONE\ntwo\nthree\nfour\nfive\nsix\n") // the user's edit
	write(t, filepath.Join(repo, "notes.txt"), "untracked\n")
	if _, err := Merge(ctx, repo, "solo/other-file", "main", "m1"); err != nil {
		t.Fatal(err)
	}
	if _, err := Merge(ctx, repo, "solo/same-file", "main", "m2"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(repo, "a.txt")); string(b) != "ONE\ntwo\nthree\nfour\nfive\nSIX\n" {
		t.Fatalf("a.txt %q: want the user's edit on top of the merge", b)
	}
	if st := must(t, repo, "status", "--porcelain"); st != "M a.txt\n?? notes.txt" && st != " M a.txt\n?? notes.txt" {
		t.Fatalf("status %q", st)
	}
	if out := must(t, repo, "show", "HEAD:b.txt"); out != "b" {
		t.Fatalf("b.txt not merged: %q", out)
	}
	if out := must(t, repo, "stash", "list"); out != "" {
		t.Fatalf("stash left behind: %q", out)
	}
}

// Uncommitted edits that clash with the merge stop it, and nothing changes.
func TestMergeStopsOnClashingEdits(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t, filepath.Join(t.TempDir(), "repo"))
	branchWith(t, repo, "solo/y", map[string]string{"a.txt": "one\nbranch\n"})
	head := must(t, repo, "rev-parse", "HEAD")
	write(t, filepath.Join(repo, "a.txt"), "one\nmine\n")
	_, err := Merge(ctx, repo, "solo/y", "main", "m")
	var me *MergeError
	if !errors.As(err, &me) || !me.Local || len(me.Conflicts) != 1 || me.Conflicts[0] != "a.txt" {
		t.Fatalf("want a local clash on a.txt, got %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(repo, "a.txt")); string(b) != "one\nmine\n" {
		t.Fatalf("the user's edit changed: %q", b)
	}
	if h := must(t, repo, "rev-parse", "HEAD"); h != head {
		t.Fatal("main moved")
	}
}

// With another branch checked out, main moves and the checkout is left alone.
func TestMergeIntoBranchNotCheckedOut(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t, filepath.Join(t.TempDir(), "repo"))
	branchWith(t, repo, "solo/y", map[string]string{"b.txt": "b\n"})
	must(t, repo, "checkout", "-q", "-b", "other")
	write(t, filepath.Join(repo, "a.txt"), "dirty\n")
	commit, err := Merge(ctx, repo, "solo/y", "main", "m")
	if err != nil {
		t.Fatal(err)
	}
	if h := must(t, repo, "rev-parse", "main"); h != commit {
		t.Fatalf("main at %s, want %s", h, commit)
	}
	if cur := must(t, repo, "symbolic-ref", "--short", "HEAD"); cur != "other" {
		t.Fatalf("checkout moved to %s", cur)
	}
	if _, err := os.Stat(filepath.Join(repo, "b.txt")); !os.IsNotExist(err) {
		t.Fatal("the checkout changed")
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"Fix OAuth login!":        "fix-oauth-login",
		"  ":                      "thread",
		"Ünïcode & stuff":         "n-code-stuff",
		strings.Repeat("ab ", 30): "ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-a",
	} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

// ScanAll also finds the folders that aren't repositories and hold none: the searched folder itself
// when it has no repositories, and the ones directly inside it.
func TestScanAllPlain(t *testing.T) {
	root := t.TempDir()
	newRepo(t, filepath.Join(root, "alpha"))
	write(t, filepath.Join(root, "vfl", "index.html"), "<p>hi</p>\n")
	write(t, filepath.Join(root, "group", "notes", "a.txt"), "a\n") // too deep to offer
	newRepo(t, filepath.Join(root, "group", "beta"))
	if err := os.MkdirAll(filepath.Join(root, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, ".hidden", "x.txt"), "x\n")
	lone := filepath.Join(t.TempDir(), "lone")
	write(t, filepath.Join(lone, "main.go"), "package main\n")

	repos, plain := ScanAll([]string{root, lone}, 3, "")
	if want := []string{filepath.Join(root, "alpha"), filepath.Join(root, "group", "beta")}; !slices.Equal(repos, want) {
		t.Fatalf("repos %v, want %v", repos, want)
	}
	want := []string{lone, filepath.Join(root, "vfl")}
	slices.Sort(want)
	if !slices.Equal(plain, want) {
		t.Fatalf("plain %v, want %v", plain, want)
	}
}

// Init makes a plain folder a repository with a first commit that leaves out what .gitignore says, so
// a worktree can start from main.
func TestInit(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "vfl")
	write(t, filepath.Join(dir, "index.html"), "<p>hi</p>\n")
	write(t, filepath.Join(dir, "node_modules", "dep", "x.js"), "x\n")
	write(t, filepath.Join(dir, ".env"), "SECRET=1\n")
	if err := Init(ctx, dir); err != nil {
		t.Fatal(err)
	}
	files, err := Run(ctx, dir, "ls-files")
	if err != nil {
		t.Fatal(err)
	}
	if files != ".gitignore\nindex.html" {
		t.Fatalf("committed %q", files)
	}
	if err := Init(ctx, dir); err == nil {
		t.Fatal("a second Init worked")
	}
	base, err := LatestBase(ctx, dir, "")
	if err != nil || base.Branch != "main" {
		t.Fatalf("base %+v, %v", base, err)
	}
	if _, err := AddWorktree(ctx, dir, filepath.Join(t.TempDir(), "wt"), "solo/x", base.Ref); err != nil {
		t.Fatal(err)
	}
}

// Init with too many files leaves the folder as it was.
func TestInitTooMany(t *testing.T) {
	defer func(n int) { maxInitFiles = n }(maxInitFiles)
	maxInitFiles = 2
	dir := filepath.Join(t.TempDir(), "big")
	for _, f := range []string{"a", "b", "c"} {
		write(t, filepath.Join(dir, f), f+"\n")
	}
	err := Init(context.Background(), dir)
	if err == nil || !strings.Contains(err.Error(), "4 files") {
		t.Fatalf("err %v", err)
	}
	for _, f := range []string{".git", ".gitignore"} {
		if _, err := os.Stat(filepath.Join(dir, f)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s left behind: %v", f, err)
		}
	}
}

// Work squash-merged into main, after other work landed there, is in main by content though not by
// ancestry; work only partly in main, or changed again since, isn't.
func TestInBaseAfterSquashMerge(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t, filepath.Join(t.TempDir(), "r"))
	wt := filepath.Join(t.TempDir(), "wt")
	if _, err := AddWorktree(ctx, repo, wt, "feat", "main"); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(wt, "b.txt"), "b\n")
	must(t, wt, "add", "-A")
	must(t, wt, "commit", "-qm", "b")
	write(t, filepath.Join(wt, "a.txt"), "one\ntwo\nthree\n")
	must(t, wt, "commit", "-qam", "three")
	if InBase(ctx, wt, "main") {
		t.Fatal("in main before it landed")
	}
	write(t, filepath.Join(repo, "c.txt"), "c\n")
	must(t, repo, "add", "-A")
	must(t, repo, "commit", "-qm", "other work")
	must(t, repo, "merge", "-q", "--squash", "feat")
	must(t, repo, "commit", "-qm", "feat (#1)")
	if !InBase(ctx, wt, "main") {
		t.Fatal("squash-merged work not seen in main")
	}
	write(t, filepath.Join(wt, "d.txt"), "d\n")
	if InBase(ctx, wt, "main") {
		t.Fatal("uncommitted work counted as in main")
	}
	must(t, wt, "add", "-A")
	must(t, wt, "commit", "-qm", "d")
	if InBase(ctx, wt, "main") {
		t.Fatal("a commit made after the squash counted as in main")
	}
}

// TestDefaultBranchFromRemote: a repository whose origin uses develop, with a local main and no
// origin/HEAD recorded (a remote added by hand), starts from origin's develop, not the local main.
func TestDefaultBranchFromRemote(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	up := newRepo(t, filepath.Join(root, "up"))
	must(t, up, "branch", "-m", "main", "develop")
	origin := filepath.Join(root, "origin.git")
	must(t, root, "clone", "-q", "--bare", up, origin)
	repo := newRepo(t, filepath.Join(root, "repo")) // on main, which origin doesn't have
	must(t, repo, "remote", "add", "origin", origin)
	must(t, repo, "fetch", "-q", "origin")

	if got := RemoteDefaultBranch(ctx, repo); got != "develop" {
		t.Fatalf("RemoteDefaultBranch = %q", got)
	}
	if has, ok := RemoteHasBranch(ctx, repo, "main"); has || !ok {
		t.Fatalf("RemoteHasBranch(main) = %v, %v", has, ok)
	}
	if has, ok := RemoteHasBranch(ctx, repo, "develop"); !has || !ok {
		t.Fatalf("RemoteHasBranch(develop) = %v, %v", has, ok)
	}
	b, err := LatestBase(ctx, repo, "")
	if err != nil || b.Branch != "develop" || b.Ref != "origin/develop" {
		t.Fatalf("LatestBase = %+v, %v", b, err)
	}
	if got := DefaultBranch(ctx, repo); got != "develop" {
		t.Fatalf("DefaultBranch after LatestBase = %q", got)
	}

	// A named branch the repository doesn't have says so in a way callers can tell apart.
	_, err = LatestBase(ctx, repo, "release")
	var nb *NoBranchError
	if !errors.As(err, &nb) || nb.Branch != "release" {
		t.Fatalf("LatestBase(release) = %v", err)
	}

	// Without origin/HEAD and offline, origin's master still beats a local main.
	solo := newRepo(t, filepath.Join(root, "solo"))
	must(t, solo, "update-ref", "refs/remotes/origin/master", "HEAD")
	if got := DefaultBranch(ctx, solo); got != "master" {
		t.Fatalf("DefaultBranch = %q, want master", got)
	}
}
