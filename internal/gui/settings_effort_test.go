package gui

import (
	"testing"

	"github.com/tyler-builds/solo/internal/agent"
)

// The effort pickers mark the level Claude Code uses by default instead of offering Default on its
// own; choosing it chooses none. A model whose default isn't known keeps a Default option.
func TestEffortChoicesMarkTheDefault(t *testing.T) {
	models := []agent.ModelInfo{{Value: "opus", EffortLevels: []string{"low", "medium", "high"}}, {Value: "mystery"}}
	got := effortChoices(models, "opus", "")
	if len(got) != 3 || got[1].Label != "Medium (Default)" || got[1].Value != "" || got[0].Label != "Low" || got[2].Value != "high" {
		t.Fatalf("opus: %+v", got)
	}
	if got := effortChoices(models, "opus", "medium"); got[1].Value != "medium" || got[1].Label != "Medium (Default)" {
		t.Fatalf("medium chosen by name: %+v", got)
	}
	if got := effortChoices(models, "sonnet[1m]", ""); got[0].Label != "Low" || got[2].Label != "High (Default)" {
		t.Fatalf("sonnet[1m]: %+v", got)
	}
	if got := effortChoices(models, "mystery", ""); got[0].Label != "Default" || got[0].Value != "" {
		t.Fatalf("an unknown model: %+v", got)
	}
}
