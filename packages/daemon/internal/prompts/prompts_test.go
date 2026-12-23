package prompts

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// composition names a prompt and calls the composer the daemon uses to launch its role.
type composition struct {
	name    string
	compose func(*Composer) ([]string, error)
}

// everyComposition covers both architects, each phase worker, and both controller launches.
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
