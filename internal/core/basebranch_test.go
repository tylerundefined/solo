package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tyler-builds/solo/internal/git"
)

// A base branch named for a card across repositories starts those that have it from it, and the rest
// from their own default branch, rather than failing the card.
func TestMultiRepoBaseFallsBackPerRepo(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	run := func(dir string, args ...string) string {
		t.Helper()
		out, err := git.Run(ctx, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	for name, def := range map[string]string{"web": "main", "app": "master"} {
		r := filepath.Join(e.root, name)
		os.MkdirAll(r, 0o755)
		run(r, "init", "-q", "-b", def)
		run(r, "commit", "-q", "--allow-empty", "-m", "init")
		origin := filepath.Join(e.root, name+".git")
		run(e.root, "clone", "-q", "--bare", r, origin)
		run(r, "remote", "add", "origin", origin)
	}
	e.c.RescanRepos()

	v, err := e.c.CreateWorker(ctx, WorkerSpec{Repos: []string{"web", "app"}, Title: "Copy note", Prompt: "just answer", Base: "main"})
	if err != nil {
		t.Fatal(err)
	}
	v = waitStatus(t, e.c, v.ID, StatusIdle)
	if len(v.Parts) != 2 || v.Parts[0].BaseBranch != "main" || v.Parts[1].BaseBranch != "master" {
		t.Fatalf("parts %+v", v.Parts)
	}
	if noticesWith(t, e, v.ID, "app has no branch main, so it starts from its default branch, master") != 1 {
		t.Fatal("no notice of app's fallback")
	}
}

// A pull request from a branch that started from a branch origin doesn't have goes into origin's
// default branch, which the thread then follows.
func TestPRBaseNotOnOrigin(t *testing.T) {
	gh := fakeGH(t)
	e := newEnv(t)
	ctx := context.Background()
	run := func(dir string, args ...string) string {
		t.Helper()
		out, err := git.Run(ctx, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	origin := filepath.Join(e.root, "origin.git")
	run(e.root, "clone", "-q", "--bare", e.repo, origin)
	run(e.repo, "remote", "add", "origin", origin)
	run(e.repo, "config", "solo.forge", "github")
	run(e.repo, "branch", "local-only")

	v, err := e.c.CreateWorker(ctx, WorkerSpec{Repo: "proj", Title: "Add hello", Prompt: "write hello.txt hi", Base: "local-only"})
	if err != nil {
		t.Fatal(err)
	}
	v = waitStatus(t, e.c, v.ID, StatusIdle)
	for deadline := time.Now().Add(5 * time.Second); (v.Changed < 0 || v.Forge == "") && time.Now().Before(deadline); v, _ = e.c.Thread(v.ID) {
		time.Sleep(20 * time.Millisecond)
	}
	if v.BaseBranch != "local-only" || !v.CanOpenPR {
		t.Fatalf("before the PR %+v", v)
	}
	setView(t, gh, "OPEN", "BLOCKED", "test=PENDING")
	if _, err := e.c.OpenPR(ctx, v.ID, false); err != nil {
		t.Fatal(err)
	}
	create, _ := os.ReadFile(filepath.Join(gh, "create"))
	if !strings.Contains(string(create), "--base main --head "+v.Branch) {
		t.Fatalf("gh pr create %s", create)
	}
	if v, _ = e.c.Thread(v.ID); v.BaseBranch != "main" {
		t.Fatalf("base after the PR: %q", v.BaseBranch)
	}
	if noticesWith(t, e, v.ID, "has no branch local-only, so the PR goes into its default branch, main") != 1 {
		t.Fatal("no notice of the new base")
	}
}
