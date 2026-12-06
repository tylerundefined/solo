package orchestrator

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tyler-builds/solo/internal/core"
)

// Solo starts a scratch card and turns the mode on and off with set_scratch.
func TestScratchTools(t *testing.T) {
	c, o := setup(t)
	ctx := context.Background()
	tool := func(name string, args any) (string, bool) {
		raw, _ := json.Marshal(args)
		return o.handleTool(ctx, core.OrchestratorID, name, raw)
	}
	out := call(t, o, "spawn_thread", map[string]any{"repo": "web", "title": "Bench", "prompt": "write bench.txt fast", "scratch": true})
	if !strings.Contains(out, "scratch") {
		t.Fatalf("spawn: %s", out)
	}
	eventually(t, "worker counted", func() bool {
		v := onlyWorker(c)
		return v.Status == core.StatusIdle && !v.InTurn && v.Changed == 1
	})
	w := onlyWorker(c)
	if !w.Scratch {
		t.Fatal("spawn_thread didn't make it a scratch thread")
	}
	if out := call(t, o, "list_threads", map[string]any{}); !strings.Contains(out, "a scratch thread") {
		t.Fatalf("list_threads: %s", out)
	}
	if out := call(t, o, "get_thread", map[string]any{"id": w.ID}); !strings.Contains(out, "Landing: none, it's a scratch thread") {
		t.Fatalf("get_thread: %s", out)
	}
	if out := call(t, o, "set_scratch", map[string]any{"id": w.ID[:8], "on": false}); !strings.Contains(out, "normal thread") {
		t.Fatalf("set_scratch off: %s", out)
	}
	if v, _ := c.Thread(w.ID); v.Scratch {
		t.Fatal("still a scratch thread")
	}
	if out := call(t, o, "set_scratch", map[string]any{"id": w.ID, "on": true}); !strings.Contains(out, "is a scratch thread now") {
		t.Fatalf("set_scratch on: %s", out)
	}
	if v, _ := c.Thread(w.ID); !v.Scratch {
		t.Fatal("not a scratch thread")
	}
	if out, isErr := tool("set_scratch", map[string]any{"id": w.ID}); !isErr {
		t.Fatalf("set_scratch without on: %s", out)
	}
}
