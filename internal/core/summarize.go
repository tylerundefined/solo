//go:build !js

package core

// The small model (Settings.SummaryModel): it names a card the user started without a title
// (nameTitle) and picks a card's folders from its task (routeCard). It never reads a thread's work.

import (
	"context"
	"strings"
	"time"

	"github.com/tyler-builds/solo/claudesdk"
)

// SummarizeRequest is one call to the small model (Config.Summarize).
type SummarizeRequest struct {
	ClaudePath string
	Model      string
	System     string
	Prompt     string
}

// SummarizeWithClaude is Config.Summarize with the user's Claude Code, through claudesdk: a one-shot
// call with no tools, MCP servers or settings.
func SummarizeWithClaude(ctx context.Context, req SummarizeRequest) (string, error) {
	return claudesdk.Complete(ctx, claudesdk.CompleteParams{
		CLIPath: req.ClaudePath, Model: req.Model, System: req.System, Prompt: req.Prompt, Entrypoint: "solo",
	})
}

// summarizeTimeout bounds a call to the small model.
var summarizeTimeout = 60 * time.Second

const titleSystem = `You name tasks on a developer's kanban board. Reply with only the card's title: 2 to 6 words, sentence case, no quotes, no period.`

// nameTitle has the summary model name a thread the user started without a title, replacing the
// title made from the prompt's first line (fallback) unless it changed since.
func (c *Core) nameTitle(id, fallback string) {
	c.mu.Lock()
	t := c.threads[id]
	if t == nil || c.cfg.Summarize == nil || c.settings.NoSummaries {
		c.mu.Unlock()
		return
	}
	prompt, s := t.row.Prompt, c.settings
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), summarizeTimeout)
	defer cancel()
	text, err := c.cfg.Summarize(ctx, SummarizeRequest{ClaudePath: c.claudePath(s), Model: s.SummaryModel,
		System: titleSystem, Prompt: "Task:\n" + clipText(strings.TrimSpace(prompt), 2000)})
	title := strings.Trim(firstLine(text, 70), "\"'`. ")
	if err != nil || title == "" {
		if err != nil {
			c.log.Warn("naming a thread", "thread", id, "err", err)
		}
		return
	}
	c.mu.Lock()
	t = c.threads[id]
	if t == nil || t.row.Title != fallback {
		c.mu.Unlock()
		return
	}
	t.row.Title = title
	_ = c.saveLocked(t)
	v := c.viewLocked(t)
	c.mu.Unlock()
	c.notify(Change{Kind: ChangeThread, ThreadID: id, PrevStatus: v.Status, Status: v.Status})
}
