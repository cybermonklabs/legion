package prompts

//ci:reads packages/pi-legion/agents/*.md TestEveryTaskAgentARolePromptDispatchesIsShipped stats agents/<name>.md for each task agent
//ci:reads packages/pi-legion/profiles/** TestEveryTaskAgentARolePromptDispatchesIsShipped resolves both selected agent catalogs

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/promptrefs"
)

// rolePart is one embedded role prompt part, by its file name under roles/.
func rolePart(t *testing.T, name string) string {
	t.Helper()
	body, err := roleParts.ReadFile(partsDir + "/" + name)
	if err != nil {
		t.Fatalf("read role prompt part %s: %v", name, err)
	}
	return string(body)
}

// Every task agent a legacy role prompt dispatches must ship in the base agents/ catalog.
// Rebuilt prompts may also use the rebuilt overrides, since their launches load both roots.
// Reading no task agent at all fails too, so the loop always checks a real reference.
func TestEveryTaskAgentARolePromptDispatchesIsShipped(t *testing.T) {
	agents := RoleReferences()[promptrefs.TaskAgents]
	if len(agents) == 0 {
		t.Fatal("RoleReferences reads no task agent in the role prompts, so no agent is checked")
	}
	for agent, files := range agents {
		catalogs := []string{"agents", "profiles/rebuilt/agents"}
		if slices.ContainsFunc(files, func(file string) bool { return strings.HasPrefix(file, "legacy/") }) {
			catalogs = catalogs[:1]
		}
		found := false
		for _, catalog := range catalogs {
			if _, err := os.Stat(filepath.Join("..", "..", "..", "pi-legion", catalog, agent+".md")); err == nil {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("task agent %s, dispatched by %q, is not shipped in its launch's catalogs %q", agent, files, catalogs)
		}
	}
}
