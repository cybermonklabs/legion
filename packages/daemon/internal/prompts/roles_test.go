package prompts

//ci:reads packages/pi-legion/agents/*.md TestEveryTaskAgentARolePromptDispatchesIsShipped stats agents/<name>.md for each task agent

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/promptrefs"
)

// The role prompt parts Compose joins. A core and the interactive fragment are also composed for an
// interactive session; the headless fragment is composed for a phase worker alone.
var (
	phaseRoles    = []string{"planner", "implementer", "tester", "reviewer", "merger"}
	cores         = []string{"planner", "implementer", "tester", "reviewer", "oracle"}
	reusableParts = append(append([]string{"core/common.md"}, coreFiles()...), "mechanics/interactive.md", "mechanics/headless.md")
)

func coreFiles() []string {
	files := make([]string, 0, len(cores))
	for _, role := range cores {
		files = append(files, "core/"+role+".md")
	}
	return files
}

// rolePart is one embedded role prompt part, by its path under roles/.
func rolePart(t *testing.T, name string) string {
	t.Helper()
	body, err := roleParts.ReadFile("roles/" + name)
	if err != nil {
		t.Fatalf("read role prompt part %s: %v", name, err)
	}
	return string(body)
}

// Every role a claim can be on has its own part, and none is blank: a blank part boots a worker with
// no instructions at all. The merger composes no core.
func TestEveryRoleHasItsPartAndTheMergerHasNoCore(t *testing.T) {
	for _, role := range claim.Roles {
		if strings.TrimSpace(rolePart(t, string(role)+".md")) == "" {
			t.Errorf("roles/%s.md is blank", role)
		}
	}
	if _, err := fs.Stat(roleParts, "roles/core/merger.md"); err == nil {
		t.Error("roles/core/merger.md exists; the merger composes no core")
	}
}

// The runtimes join the parts byte for byte, so each starts with a heading and ends with one
// newline.
func TestEveryPartStartsWithAHeadingAndEndsWithOneNewline(t *testing.T) {
	parts := slices.Clone(reusableParts)
	for _, role := range phaseRoles {
		parts = append(parts, role+".md")
	}
	for _, file := range parts {
		text := rolePart(t, file)
		if !strings.HasPrefix(text, "#") {
			t.Errorf("%s does not start with a heading", file)
		}
		if !strings.HasSuffix(text, "\n") || strings.HasSuffix(text, "\n\n") {
			t.Errorf("%s does not end with exactly one newline", file)
		}
	}
}

// Every task agent a role prompt dispatches, as the program reads the role prompts for the boot
// gate (RoleReferences), is shipped in the plugin's agents/, where Oh My Pi finds it in a pane and
// in a pod. RoleReferences reading no task agent at all would leave the loop nothing to check, so
// that fails too.
func TestEveryTaskAgentARolePromptDispatchesIsShipped(t *testing.T) {
	agents := RoleReferences()[promptrefs.TaskAgents]
	if len(agents) == 0 {
		t.Fatal("RoleReferences reads no task agent in the role prompts, so no agent is checked")
	}
	for agent, files := range agents {
		if _, err := os.Stat(filepath.Join("..", "..", "..", "pi-legion", "agents", agent+".md")); err != nil {
			t.Errorf("task agent %s, dispatched by %q, is not shipped in the plugin's agents/: %v", agent, files, err)
		}
	}
}

// The implementer, the tester and the reviewer that work from a planner's plan build from, test
// against and review against the plan at the newest version the plan review approved, and not at
// the version the planner's handoff names or at a newer revision no review approved. A one-time
// run on a real model measured which wording a worker follows (#3108, the plan-pointer drive of
// dispatch://INFRA-2038, whose stale `Handoff:` pointer this rule answers); this holds that
// wording in the prompt each of the three roles is launched with. The prompt is composed as a
// launch composes it (New, then Compose, then the parts read in order from the snapshot), so the
// rule is read where the role reads it: the role's own part says to read that version first where
// a planner step comes before the role's or the task has no `Task:` line, and the daemon's part
// every worker shares says the version a `Handoff:` line names is a receipt and not the plan, how
// to find the approved one, to build from it rather than from a newer one, and to read it again
// before each task. The match runs over a body whose whitespace is collapsed to one space, since
// a part hard-wraps.
func TestTheWorkersThatBuildFromThePlanAreToldToReadItsNewestApprovedVersion(t *testing.T) {
	composer, err := New(t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	rule := []string{
		"Read the plan first: where a planner step comes before yours, or your task has no `Task:` line, it is the issue's `plan.md` at the newest version the plan review approved",
		"So the plan version your task names, in a `Handoff:` or a `reported:` line, is a receipt for the record the daemon accepted, not the plan",
		"The plan you build from is `plan.md` at the newest version the plan review approved",
		"makes the newer version a revision that the plan review has not approved. Build from the approved version and not from that one",
		"Read `plan.md` again before each task of the plan you begin and before you write your handoff",
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer} {
		parts, err := composer.Compose(role, false)
		if err != nil {
			t.Fatalf("Compose(%s): %v", role, err)
		}
		var prompt strings.Builder
		for _, path := range parts.RolePromptPaths {
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read the %s prompt part %s: %v", role, path, err)
			}
			prompt.Write(body)
			prompt.WriteByte('\n')
		}
		text := strings.Join(strings.Fields(prompt.String()), " ")
		for _, sentence := range rule {
			if !strings.Contains(text, sentence) {
				t.Errorf("the %s prompt does not carry %q", role, sentence)
			}
		}
	}
}
