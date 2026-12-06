package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/tyler-builds/solo/internal/git"
)

// routeEnv is an env with the repositories web and api besides proj, and a folder outside git, notes.
// summarize, if set, is the small model.
func routeEnv(t *testing.T, summarize func(context.Context, SummarizeRequest) (string, error)) *env {
	t.Helper()
	e := newEnv(t)
	ctx := context.Background()
	for _, name := range []string{"web", "api"} {
		dir := filepath.Join(e.root, name)
		os.MkdirAll(dir, 0o755)
		for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"commit", "-q", "--allow-empty", "-m", "init"}} {
			if _, err := git.Run(ctx, dir, args...); err != nil {
				t.Fatal(err)
			}
		}
	}
	os.WriteFile(filepath.Join(e.root, "web", "README.md"), []byte("# Web\n\n[![ci](x)](y)\n\nThe customer-facing\nReact app.\n\nMore.\n"), 0o644)
	os.MkdirAll(filepath.Join(e.root, "notes"), 0o755)
	os.WriteFile(filepath.Join(e.root, "notes", "todo.txt"), []byte("x"), 0o644)
	if summarize != nil {
		e.summarize = summarize
		e.c.Close()
		e.c = e.open(t)
	}
	e.c.RescanRepos()
	return e
}

func (e *env) dir(name string) string { return filepath.Join(e.root, name) }

func TestRouteCardAsksTheModel(t *testing.T) {
	var mu sync.Mutex
	var reqs []SummarizeRequest
	answer := `Sure: {"folders": ["web", "api", "nope"]}`
	e := routeEnv(t, func(_ context.Context, req SummarizeRequest) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		reqs = append(reqs, req)
		return answer, nil
	})
	ctx := context.Background()
	got, _, err := e.c.routeCard(ctx, "The signup form should send the new field to the endpoint", []string{"/x/0f8fad5b-d9cb-469f-a165-70867728950e-spec.pdf"})
	if err != nil || !slices.Equal(got, []string{e.dir("web"), e.dir("api")}) {
		t.Fatalf("routed to %v, %v", got, err)
	}
	if len(reqs) != 1 || reqs[0].System != routeSystem || reqs[0].Model != "haiku" {
		t.Fatalf("requests %+v", reqs)
	}
	for _, want := range []string{"- web (" + e.dir("web") + "): The customer-facing React app.", "- api (", "- notes (", "- proj (", "Task:\nThe signup form", "Attached: spec.pdf"} {
		if !strings.Contains(reqs[0].Prompt, want) {
			t.Errorf("prompt lacks %q:\n%s", want, reqs[0].Prompt)
		}
	}

	// A folder outside git works alone, so it is left out of several.
	answer = `{"folders": ["notes", "web"]}`
	if got, _, _ := e.c.routeCard(ctx, "x", nil); !slices.Equal(got, []string{e.dir("web")}) {
		t.Fatalf("routed to %v", got)
	}
	// "@folder" says where without asking.
	n := len(reqs)
	if got, _, _ := e.c.routeCard(ctx, "Fix the login (@api, and @notes/).", nil); !slices.Equal(got, []string{e.dir("api")}) || len(reqs) != n {
		t.Fatalf("routed to %v after %d requests", got, len(reqs)-n)
	}
	if got, _, _ := e.c.routeCard(ctx, "only @notes", nil); !slices.Equal(got, []string{e.dir("notes")}) {
		t.Fatalf("routed to %v", got)
	}
	// An answer that names nothing known falls back on the folder named in the task.
	answer = "I'm not sure."
	if got, _, _ := e.c.routeCard(ctx, "Bump the deps in API", nil); !slices.Equal(got, []string{e.dir("api")}) {
		t.Fatalf("routed to %v", got)
	}
}

func TestRouteCardWithoutTheModel(t *testing.T) {
	e := routeEnv(t, func(context.Context, SummarizeRequest) (string, error) { return "", errors.New("down") })
	ctx := context.Background()
	if got, _, _ := e.c.routeCard(ctx, "make the web app's header sticky", nil); !slices.Equal(got, []string{e.dir("web")}) {
		t.Fatalf("routed to %v", got)
	}
	// Nothing named: the folder of the latest work.
	v, err := e.c.CreateWorker(ctx, WorkerSpec{Repo: "api", Prompt: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, e.c, v.ID, StatusIdle)
	if got, _, _ := e.c.routeCard(ctx, "make it faster", nil); !slices.Equal(got, []string{e.dir("api")}) {
		t.Fatalf("routed to %v", got)
	}
	// One folder known: that one.
	if err := e.c.UpdateSettings(func(s *Settings) { s.Folders = []string{e.dir("proj")} }); err != nil {
		t.Fatal(err)
	}
	e.c.RescanRepos()
	if got, _, _ := e.c.routeCard(ctx, "anything @web", nil); !slices.Equal(got, []string{e.dir("proj")}) {
		t.Fatalf("routed to %v", got)
	}
	if err := e.c.UpdateSettings(func(s *Settings) { s.Folders = nil }); err != nil {
		t.Fatal(err)
	}
	e.c.RescanRepos()
	if _, _, err := e.c.routeCard(ctx, "anything", nil); !errors.Is(err, errNoFolders) {
		t.Fatalf("no folders: %v", err)
	}
}

// A card added without a folder starts from Solo's guess, made at once; its builder can fix it.
func TestCardWithoutAFolder(t *testing.T) {
	e := routeEnv(t, func(_ context.Context, req SummarizeRequest) (string, error) {
		if req.System == routeSystem {
			return `{"folders": ["web"]}`, nil
		}
		return "Title", nil
	})
	if err := e.c.UpdateSettings(func(s *Settings) { exe, _ := os.Executable(); s.ClaudePath = exe }); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	v, err := e.c.CreateWorker(ctx, WorkerSpec{Prompt: "write hello.txt hi there", FromUser: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Parts) != 1 || v.Parts[0].Repo != e.dir("web") || v.Card == nil || !v.Card.Picked {
		t.Fatalf("thread %+v, card %+v", v.Parts, v.Card)
	}
	v = waitCard(t, e.c, v.ID, settled)
	if !v.HasWorktree || lastUserText(t, e, v.ID) != "write hello.txt hi there" {
		t.Fatalf("card %+v, told %q", v.Card, lastUserText(t, e, v.ID))
	}
	e.c.mu.Lock()
	note := e.c.pickedNote(e.c.threads[v.ID])
	e.c.mu.Unlock()
	for _, want := range []string{"Solo picked " + e.dir("web"), "only a guess", e.dir("api"), "add_repo", "remove_repo"} {
		if !strings.Contains(note, want) {
			t.Errorf("the builder isn't told %q:\n%s", want, note)
		}
	}
}

func TestMentionedFolders(t *testing.T) {
	home, _ := os.UserHomeDir()
	folders := []string{"/a/web", "/b/web", "/c/api", filepath.Join(home, "code", "my app")}
	for _, c := range []struct {
		text string
		want []string
	}{
		{"fix @api.", []string{"/c/api"}},
		{"fix @web", nil}, // two are called web
		{"fix @/b/web and @/c/api/", []string{"/b/web", "/c/api"}},
		{`in @"~/code/my app" please`, []string{filepath.Join(home, "code", "my app")}},
		{"mail me@api", nil},
		{"(@api)", []string{"/c/api"}},
	} {
		if got := MentionedFolders(c.text, folders); !slices.Equal(got, c.want) {
			t.Errorf("%q: %v, want %v", c.text, got, c.want)
		}
	}
	if n := FolderNames(folders); n["/c/api"] != "api" || n["/a/web"] != "/a/web" {
		t.Errorf("names %v", n)
	}
}

func TestFirstParagraph(t *testing.T) {
	for in, want := range map[string]string{
		"# T\n\n<p align=center>\n<img src=x>\n</p>\n\nDoes a thing.\nWell.\n\n## More": "Does a thing. Well.",
		"Title\n=====\n\nBody text.":        "Body text.",
		"no blank line at the end":          "no blank line at the end",
		"# Only a heading\n\n```\nx\n```\n": "",
	} {
		if got := firstParagraph(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
