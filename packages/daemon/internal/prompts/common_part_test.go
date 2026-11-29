package prompts

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// Every composition this daemon makes composes one of the two parts it writes for every role of a
// kind, and not the other: an owner composes architect-common.md, and the agent of a step composes
// worker-common.md. The table is the inventory of the compositions: each role Compose takes
// (ComposedRoles), an owner as the architect of a tree's root and of a child, the sub-owner of
// each of Legion's roles a sub-owner can have (subOwnerRoles, ComposeSubOwner), and a role the
// deployment defines, checker, for a step (ComposeStep) and for a sub-owner (ComposeSubOwner of
// its prompt file). A sub-owner composes the owners' part whatever its role's kind. A role a plan
// defines has no composition in this release (Compose takes none), so the table holds none. A
// role Compose takes that owners does not classify fails the test by its name, and so do a role
// ComposeSubOwner composes that subOwnerRoles does not name and a role subOwnerRoles names that
// Compose does not take. The test plants a marker of its own in each common part of the snapshot
// a launch reads (New's state directory), then reads which marker each composed prompt holds. It
// reads no word of Legion's own texts, and no composition holds either marker before the planting.
// It shows which common part each composition holds, and nothing of what the part says. The
// control is a ComposeSubOwner that refuses a role of the deployment, as it did before it took
// one: the test fails naming the sub-owner of checker.
func TestEveryRoleComposesItsKindsCommonPart(t *testing.T) {
	const (
		ownersMarker  = "planted-owners-common-part-5a1c"
		workersMarker = "planted-workers-common-part-5a1c"
	)
	stateDir := t.TempDir()
	composer, err := New(stateDir)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// owners classifies each role Compose takes: whether it is an owner, the architect of a tree's
	// root or of a child, else the agent of a step.
	owners := map[claim.Role]bool{
		claim.RoleArchitect:   true,
		claim.RolePlanner:     false,
		claim.RoleImplementer: false,
		claim.RoleTester:      false,
		claim.RoleReviewer:    false,
		claim.RoleMerger:      false,
	}
	// row is one composition of the inventory: its name, whether it is an owner's prompt, and the
	// call that composes it.
	type row struct {
		name    string
		owner   bool
		compose func() (Parts, error)
	}
	var rows []row
	composedRoles := ComposedRoles()
	for _, role := range composedRoles {
		owner, classified := owners[role]
		if !classified {
			t.Errorf("Compose takes the role %q, which owners does not classify: say whether it is an owner", role)
			continue
		}
		roots := []bool{false}
		if owner {
			roots = []bool{true, false}
		}
		for _, isRoot := range roots {
			name := string(role)
			switch {
			case owner && isRoot:
				name += " of a root"
			case owner:
				name += " of a child"
			}
			rows = append(rows, row{name, owner, func() (Parts, error) { return composer.Compose(role, isRoot) }})
		}
		if !slices.Contains(subOwnerRoles, role) {
			if _, err := composer.ComposeSubOwner(role, ""); err == nil {
				t.Errorf("ComposeSubOwner composes the role %q, which subOwnerRoles does not name", role)
			}
		}
	}
	for _, role := range subOwnerRoles {
		if !slices.Contains(composedRoles, role) {
			t.Errorf("subOwnerRoles names the role %q, which Compose does not take", role)
			continue
		}
		rows = append(rows, row{"sub-owner of " + string(role), true, func() (Parts, error) { return composer.ComposeSubOwner(role, "") }})
	}
	// checker is a role the deployment defines, by its prompt file (`roles.checker.prompt_file`),
	// which holds neither marker.
	checker := filepath.Join(t.TempDir(), "checker.md")
	if err := os.WriteFile(checker, []byte("You check the change.\n"), 0o600); err != nil {
		t.Fatalf("write the prompt file of checker: %v", err)
	}
	rows = append(rows,
		row{"checker, a role of the deployment", false, func() (Parts, error) { return composer.ComposeStep(checker), nil }},
		row{"sub-owner of checker, a role of the deployment", true, func() (Parts, error) { return composer.ComposeSubOwner("checker", checker) }})
	text := func(t *testing.T, c row) string {
		t.Helper()
		parts, err := c.compose()
		if err != nil {
			t.Fatalf("compose the %s prompt: %v", c.name, err)
		}
		return readJoined(t, parts.RolePromptPaths...)
	}
	for _, c := range rows {
		composed := text(t, c)
		for _, marker := range []string{ownersMarker, workersMarker} {
			if strings.Contains(composed, marker) {
				t.Fatalf("the composed %s prompt holds %q before it is planted", c.name, marker)
			}
		}
	}
	for part, marker := range map[string]string{"architect-common.md": ownersMarker, "worker-common.md": workersMarker} {
		path := filepath.Join(stateDir, "prompts", "go", part)
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read the snapshot's go/%s: %v", part, err)
		}
		if err := os.WriteFile(path, append(body, []byte("\n"+marker+"\n")...), 0o600); err != nil {
			t.Fatalf("plant the marker in the snapshot's go/%s: %v", part, err)
		}
	}
	for _, c := range rows {
		t.Run(c.name, func(t *testing.T) {
			composed := text(t, c)
			want, wantPart, other, otherPart := workersMarker, "go/worker-common.md", ownersMarker, "go/architect-common.md"
			if c.owner {
				want, wantPart, other, otherPart = ownersMarker, "go/architect-common.md", workersMarker, "go/worker-common.md"
			}
			if !strings.Contains(composed, want) {
				t.Errorf("the composed %s prompt holds no marker planted in %s", c.name, wantPart)
			}
			if strings.Contains(composed, other) {
				t.Errorf("the composed %s prompt holds the marker planted in %s, the other kind's part", c.name, otherPart)
			}
		})
	}
}
