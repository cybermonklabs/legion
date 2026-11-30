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
)

// composition is one prompt the daemon composes: its name, the call that composes it, and the
// parts it joins, in order.
type composition struct {
	name    string
	compose func(*Composer) ([]string, error)
	parts   []string
}

// everyComposition is the inventory of the prompts the daemon composes, each with its parts in
// order: both architects, each phase worker, the sub-owner of each role subOwnerRoles names, and
// the controller as either launch starts it. Each prompt opens with its role's own part, so it
// opens with the role's job; every role but the controller ends with pod.md and common.md, and no
// part is joined twice.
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
	inIssue := func(parts ...string) []string { return append(parts, "pod.md", "common.md") }
	return []composition{
		{"architect of a root", compose(claim.RoleArchitect, true), inIssue("architect.md", "architect-root.md")},
		{"architect of a child", compose(claim.RoleArchitect, false), inIssue("architect.md", "architect-child.md")},
		{"planner", compose(claim.RolePlanner, false), inIssue("planner.md")},
		{"implementer", compose(claim.RoleImplementer, false), inIssue("implementer.md")},
		{"tester", compose(claim.RoleTester, false), inIssue("tester.md")},
		{"reviewer", compose(claim.RoleReviewer, false), inIssue("reviewer.md")},
		{"merger", compose(claim.RoleMerger, false), inIssue("merger.md")},
		{"sub-owner of an architect's task", subOwner(claim.RoleArchitect), inIssue("architect.md", "sub-owner.md")},
		{"sub-owner of a planner's task", subOwner(claim.RolePlanner), inIssue("planner.md", "architect.md", "sub-owner.md")},
		{"sub-owner of an implementer's task", subOwner(claim.RoleImplementer), inIssue("implementer.md", "architect.md", "sub-owner.md")},
		{"sub-owner of a tester's task", subOwner(claim.RoleTester), inIssue("tester.md", "architect.md", "sub-owner.md")},
		{"sub-owner of a reviewer's task", subOwner(claim.RoleReviewer), inIssue("reviewer.md", "architect.md", "sub-owner.md")},
		{"controller in the operator's terminal", controller(false), []string{"controller.md", "common.md", "controller-interactive.md"}},
		{"controller launched by the daemon", controller(true), []string{"controller.md", "common.md", "controller-headless.md"}},
	}
}

// Each composition joins its parts in the order the inventory gives, as paths into the snapshot
// New wrote, and the snapshot holds each embedded part byte for byte, since a launch reads the
// parts from it by path. The prompt's order is the contract every launch concatenates
// (runtime.ComposePrompt). This reads paths and compares the snapshot with the embedded bytes,
// never the words of a part.
func TestEachCompositionJoinsItsPartsInOrder(t *testing.T) {
	stateDir := t.TempDir()
	composer, err := New(stateDir)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, c := range everyComposition() {
		t.Run(c.name, func(t *testing.T) {
			got, err := c.compose(composer)
			if err != nil {
				t.Fatalf("compose: %v", err)
			}
			want := make([]string, len(c.parts))
			for i, part := range c.parts {
				want[i] = filepath.Join(stateDir, "prompts", "roles", part)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("paths = %q, want %q", got, want)
			}
			for _, part := range c.parts {
				snapshot, err := os.ReadFile(filepath.Join(stateDir, "prompts", "roles", part))
				if err != nil {
					t.Fatalf("read the snapshot's %s: %v", part, err)
				}
				if string(snapshot) != rolePart(t, part) {
					t.Errorf("the snapshot's %s is not the embedded part", part)
				}
			}
		})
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
	if got, err := os.ReadFile(snapshot("merger.md")); err != nil || string(got) != rolePart(t, "merger.md") {
		t.Errorf("merger.md after the second New = %q, %v; want the running daemon's part", got, err)
	}
	if info, err := os.Stat(snapshot("tester.md")); err != nil || !info.ModTime().Equal(written) {
		t.Errorf("tester.md, already holding the running daemon's content, was written again: %v", err)
	}
}
