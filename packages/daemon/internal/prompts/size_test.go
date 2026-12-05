package prompts

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// ceilings are the most bytes each composed role text may hold, as runtime.ComposePrompt joins its
// parts before the addressing and the deployment's instructions: the size at the rebuild plus 500
// bytes. Each prompt an agent starts with costs every turn of every session of its role, so a text
// grows only by a change that raises its number here, in the same change, where its review sees
// the growth. claudeCodePartCeiling holds the part a Claude Code role is told after its own.
var ceilings = map[string]int{
	"architect of a root":                   40572,
	"architect of a child":                  39950,
	"planner":                               22441,
	"implementer":                           28766,
	"tester":                                26366,
	"reviewer":                              34070,
	"merger":                                23253,
	"sub-owner of an architect's task":      38573,
	"sub-owner of a planner's task":         47061,
	"sub-owner of an implementer's task":    53394,
	"sub-owner of a tester's task":          50984,
	"sub-owner of a reviewer's task":        58692,
	"controller in the operator's terminal": 20764,
	"controller launched by the daemon":     20905,
}

const claudeCodePartCeiling = 2821

// Each composed role text holds at most its ceiling. The test reads sizes only.
func TestEachComposedRoleTextHoldsItsCeiling(t *testing.T) {
	composer, err := New(t.TempDir(), "rebuilt")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, c := range everyComposition() {
		t.Run(c.name, func(t *testing.T) {
			ceiling, ok := ceilings[c.name]
			if !ok {
				t.Fatalf("no ceiling for the composed text of the %s: add one, its size plus 500 bytes", c.name)
			}
			paths, err := c.compose(composer)
			if err != nil {
				t.Fatalf("compose: %v", err)
			}
			text, err := runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: paths})
			if err != nil {
				t.Fatalf("join the parts: %v", err)
			}
			size := len(text)
			t.Logf("%d bytes, ceiling %d", size, ceiling)
			if size > ceiling {
				t.Errorf("the composed text of the %s is %d bytes, over its ceiling of %d: shorten it, or raise the ceiling in this change", c.name, size, ceiling)
			}
		})
	}
	for name := range ceilings {
		found := false
		for _, c := range everyComposition() {
			found = found || c.name == name
		}
		if !found {
			t.Errorf("a ceiling names %q, which no composition is", name)
		}
	}
	part := runtime.Backends[runtime.BackendClaude].PromptPart
	size := len(rolePart(t, part))
	t.Logf("the Claude Code part %s: %d bytes, ceiling %d", part, size, claudeCodePartCeiling)
	if size > claudeCodePartCeiling {
		t.Errorf("the Claude Code part %s is %d bytes, over its ceiling of %d: shorten it, or raise the ceiling in this change", part, size, claudeCodePartCeiling)
	}
}
