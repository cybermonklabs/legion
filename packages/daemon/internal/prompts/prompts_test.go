package prompts

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// composition names a prompt and calls the composer the daemon uses to launch its role.
type composition struct {
	name    string
	compose func(*Composer) ([]string, error)
}

// everyComposition covers both architects, each phase worker, each sub-owner, and both
// controller launches.
func everyComposition() []composition {
	compose := func(role claim.Role, isRoot bool) func(*Composer) ([]string, error) {
		return func(c *Composer) ([]string, error) {
			parts, err := c.Compose(role, isRoot)
			return parts.RolePromptPaths, err
		}
	}
	subOwner := func(role claim.Role) func(*Composer) ([]string, error) {
		return func(c *Composer) ([]string, error) {
			parts, err := c.ComposeSubOwner(role)
			return parts.RolePromptPaths, err
		}
	}
	controller := func(headless bool) func(*Composer) ([]string, error) {
		return func(c *Composer) ([]string, error) { return c.ControllerPromptPaths(headless) }
	}
	return []composition{
		{"architect of a root", compose(claim.RoleArchitect, true)},
		{"architect of a child", compose(claim.RoleArchitect, false)},
		{"planner", compose(claim.RolePlanner, false)},
		{"implementer", compose(claim.RoleImplementer, false)},
		{"tester", compose(claim.RoleTester, false)},
		{"reviewer", compose(claim.RoleReviewer, false)},
		{"merger", compose(claim.RoleMerger, false)},
		{"sub-owner of an architect's task", subOwner(claim.RoleArchitect)},
		{"sub-owner of a planner's task", subOwner(claim.RolePlanner)},
		{"sub-owner of an implementer's task", subOwner(claim.RoleImplementer)},
		{"sub-owner of a tester's task", subOwner(claim.RoleTester)},
		{"sub-owner of a reviewer's task", subOwner(claim.RoleReviewer)},
		{"controller in the operator's terminal", controller(false)},
		{"controller launched by the daemon", controller(true)},
	}
}

// Any role but those of subOwnerRoles has no sub-owner's prompt, and the error names it: a role
// nobody defines, acceptance, the merger and the controller.
func TestASubOwnerOfAnotherRoleIsRefused(t *testing.T) {
	composer, err := New(t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, role := range []string{"no-such-role", "acceptance", "merger", "controller"} {
		t.Run("refuses "+role, func(t *testing.T) {
			if parts, err := composer.ComposeSubOwner(claim.Role(role)); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", role)) {
				t.Errorf("ComposeSubOwner(%q) = %q, %v; want an error that names the role", role, parts.RolePromptPaths, err)
			}
		})
	}
}

// A state directory outlives the daemon binary that wrote its prompt snapshot, so a boot of a newer
// daemon finds the older daemon's words there. A part whose content is not the running binary's is
// rewritten: a prompt that contradicts the daemon's own behaviour (who
// posts the merge) is the defect, and nothing treats these files as the operator's to edit (the
// operator's texts are `instructions` and `plan_guidance`). A part already holding the running
// binary's content is left as it is, so an ordinary restart writes nothing.
func TestNewRewritesAPartTheRunningDaemonDidNotWrite(t *testing.T) {
	stateDir := t.TempDir()
	if _, err := New(stateDir); err != nil {
		t.Fatalf("first New: %v", err)
	}
	snapshot := func(name string) string { return filepath.Join(stateDir, "prompts", "roles", name) }
	if err := os.WriteFile(snapshot("merger.md"), []byte("an older daemon's merger.md\n"), 0o600); err != nil {
		t.Fatalf("write the older part: %v", err)
	}
	written := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(snapshot("tester.md"), written, written); err != nil {
		t.Fatalf("date the current part: %v", err)
	}
	if _, err := New(stateDir); err != nil {
		t.Fatalf("second New: %v", err)
	}
	if got, err := os.ReadFile(snapshot("merger.md")); err != nil || string(got) != string(forReview([]byte(rolePart(t, "merger.md")), ReviewApprove)) {
		t.Errorf("merger.md after the second New = %q, %v; want the running daemon's part", got, err)
	}
	if info, err := os.Stat(snapshot("tester.md")); err != nil || !info.ModTime().Equal(written) {
		t.Errorf("tester.md, already holding the running daemon's content, was written again: %v", err)
	}
}

func TestTesterPromptCarriesPassesOnlyAcrossMergesOfMain(t *testing.T) {
	composer, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parts, err := composer.Compose(claim.RoleTester, false)
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	for _, path := range parts.RolePromptPaths {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text.Write(body)
	}
	for _, want := range []string{
		"After any new commit that is not a forward merge of main, run every applicable check and its negative control again.",
		"A forward merge of main keeps each pass, even when it resolves conflicts.",
	} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("the rendered tester prompt omits %q", want)
		}
	}
	if strings.Contains(text.String(), "At each later head, write a per-check `run` or `carry` list") {
		t.Error("the rendered tester prompt still lets the tester carry unaffected checks across ordinary commits")
	}
}

// A configured step prompt replaces the job text and keeps the phase protocol.
func TestRolePromptFileCompositionKeepsEachStepsProtocol(t *testing.T) {
	stateDir := t.TempDir()
	composer, err := New(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer} {
		t.Run(string(role), func(t *testing.T) {
			file := string(role) + ".md"
			promptCopy := filepath.Join(stateDir, "role-prompts", file)
			got := composer.ComposeStepWithPrompt(role, promptCopy).RolePromptPaths
			if len(got) != 4 || got[0] != filepath.Join(stateDir, "prompts", "roles", podPart) || got[1] != promptCopy ||
				got[3] != filepath.Join(stateDir, "prompts", "roles", commonPart) {
				t.Fatalf("rebuilt role prompt parts = %q, want the pod part, the prompt, the role's protocol and the common part", got)
			}
			section, err := os.ReadFile(got[2])
			if err != nil {
				t.Fatal(err)
			}
			text := string(section)
			if !strings.Contains(text, "## Workflow\n") || !strings.Contains(text, "## Working with Legion\n") ||
				!strings.HasSuffix(string(forReview([]byte(rolePart(t, file)), ReviewApprove)), text) {
				t.Errorf("rebuilt %s keeps %q, want its workflow and Legion mechanics", role, section)
			}
			if got, want := strings.Contains(text, "## Principles\n"), role != claim.RolePlanner; got != want {
				t.Errorf("rebuilt %s protocol has principles = %t, want %t", role, got, want)
			}
		})
	}
}
