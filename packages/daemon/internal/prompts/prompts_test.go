package prompts

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type composition struct {
	name    string
	compose func(*Composer) ([]string, error)
}

func everyComposition() []composition {
	compose := func(role claim.Role, isRoot bool) func(*Composer) ([]string, error) {
		return func(c *Composer) ([]string, error) {
			parts, err := c.Compose(role, isRoot)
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
		{"controller in the operator's terminal", controller(false)},
		{"controller launched by the daemon", controller(true)},
	}
}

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
	if got, err := os.ReadFile(snapshot("merger.md")); err != nil || string(got) != string(keepLines([]byte(rolePart(t, "merger.md")), Options{Review: ReviewApprove}.lines())) {
		t.Errorf("merger.md after the second New = %q, %v; want the running daemon's part", got, err)
	}
	if info, err := os.Stat(snapshot("tester.md")); err != nil || !info.ModTime().Equal(written) {
		t.Errorf("tester.md, already holding the running daemon's content, was written again: %v", err)
	}
}

func TestEachRoleHoldsThePromptFilesOfItsOwnPromptsAlone(t *testing.T) {
	t.Parallel()
	files := RolePromptFiles()
	for role, want := range map[claim.Role][]string{
		claim.RoleArchitect:  {architectPart, "architect-root.md", "architect-child.md", architectOperationsPart, podPart, commonPart},
		claim.RoleTester:     {"tester.md", podPart, commonPart},
		claim.RoleController: {controllerPart, commonPart, controllerLaunchPart(false), controllerLaunchPart(true)},
	} {
		var got []string
		for _, file := range files[role] {
			got = append(got, strings.TrimPrefix(file, partsDir+"/"))
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("the prompt files of the %s = %v, want %v", role, got, want)
		}
	}
	if len(files) != len(ComposedRoles())+1 {
		t.Errorf("RolePromptFiles names %d roles, want each composed role and the controller", len(files))
	}
}
