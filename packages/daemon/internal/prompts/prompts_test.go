package prompts

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
)

// composition names a prompt and calls the composer the daemon uses to launch its role.
type composition struct {
	name    string
	compose func(*Composer) ([]string, error)
}

// everyComposition covers both architects, each phase worker, each sub-owner, and both
// controller launches so their byte ceilings measure the actual assembled text.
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

// The inventory covers every role Compose takes, with an architect at a root and at a child, and
// the sub-owner of every role subOwnerRoles names. A role added to compositions or to
// subOwnerRoles with no row here fails by its name.
func TestTheInventoryCoversEveryComposedRole(t *testing.T) {
	names := map[string]bool{}
	for _, c := range everyComposition() {
		names[c.name] = true
	}
	for _, role := range ComposedRoles() {
		rows := []string{string(role)}
		if role == claim.RoleArchitect {
			rows = []string{"architect of a root", "architect of a child"}
		}
		for _, row := range rows {
			if !names[row] {
				t.Errorf("Compose takes the role %q, and the inventory has no row %q", role, row)
			}
		}
	}
	for _, role := range subOwnerRoles {
		found := false
		for name := range names {
			if strings.HasPrefix(name, "sub-owner of ") && strings.Contains(name, " "+string(role)+"'s task") {
				found = true
			}
		}
		if !found {
			t.Errorf("subOwnerRoles names %q, and the inventory has no sub-owner row for it", role)
		}
		if !slices.Contains(ComposedRoles(), role) {
			t.Errorf("subOwnerRoles names %q, which Compose does not take", role)
		}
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
		t.Run(role, func(t *testing.T) {
			if parts, err := composer.ComposeSubOwner(claim.Role(role)); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", role)) {
				t.Errorf("ComposeSubOwner(%q) = %q, %v; want an error that names the role", role, parts.RolePromptPaths, err)
			}
		})
	}
}

// A newer binary rewrites a stale part. Restarting the same binary leaves it alone.
func TestNewRewritesAPartTheRunningDaemonDidNotWrite(t *testing.T) {
	stateDir := t.TempDir()
	if _, err := New(stateDir, config.RoleProfileRebuilt); err != nil {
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
	if _, err := New(stateDir, config.RoleProfileRebuilt); err != nil {
		t.Fatalf("second New: %v", err)
	}
	if got, err := os.ReadFile(snapshot("merger.md")); err != nil || string(got) != rolePart(t, "merger.md") {
		t.Errorf("merger.md after the second New = %q, %v; want the running daemon's part", got, err)
	}
	if info, err := os.Stat(snapshot("tester.md")); err != nil || !info.ModTime().Equal(written) {
		t.Errorf("tester.md, already holding the running daemon's content, was written again: %v", err)
	}
}

// A configured step prompt replaces the job text and keeps the profile's phase protocol.
func TestRolePromptFileCompositionKeepsEachStepsProtocol(t *testing.T) {
	stateDir := t.TempDir()
	legacy, err := New(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	rebuilt, err := New(stateDir, config.RoleProfileRebuilt)
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer} {
		t.Run(string(role), func(t *testing.T) {
			file := string(role) + ".md"
			promptCopy := filepath.Join(stateDir, "role-prompts", file)
			want := []string{
				filepath.Join(stateDir, "prompts", "legacy", "roles", "mechanics", "headless.md"),
				promptCopy,
				filepath.Join(stateDir, "prompts", "legacy", "go", file),
				filepath.Join(stateDir, "prompts", "legacy", "go", "worker-common.md"),
			}
			if got := legacy.ComposeStepWithPrompt(role, promptCopy).RolePromptPaths; !slices.Equal(got, want) {
				t.Errorf("legacy role prompt parts = %q, want %q", got, want)
			}
			got := rebuilt.ComposeStepWithPrompt(role, promptCopy).RolePromptPaths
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
				!strings.HasSuffix(rolePart(t, file), text) {
				t.Errorf("rebuilt %s keeps %q, want its workflow and Legion mechanics", role, section)
			}
			if got, want := strings.Contains(text, "## Principles\n"), role != claim.RolePlanner; got != want {
				t.Errorf("rebuilt %s protocol has principles = %t, want %t", role, got, want)
			}
		})
	}
}
