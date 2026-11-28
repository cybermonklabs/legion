package prompts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// Every composition this daemon makes composes one of the two parts it writes for every role of a
// kind, and not the other: an owner composes architect-common.md, and the agent of a step composes
// worker-common.md. The table is the inventory of the compositions: each role Compose takes
// (ComposedRoles), an owner as the architect of a tree's root and of a child, and the sub-owner of
// each role a sub-owner can have (ComposeSubOwner), which composes the owners' part whatever its
// role's kind. A role Compose takes that kinds does not classify fails the test by its name, and so
// does a role ComposeSubOwner composes that kinds gives no sub-owner. The test plants a marker of
// its own in each common part of the snapshot a launch reads (New's state directory), then reads
// which marker each composed prompt holds. It reads no word of Legion's own texts, and no
// composition holds either marker before the planting. It shows which common part each
// composition holds, and nothing of what the part says.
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
	// kinds classifies each role Compose takes: owner is whether it is an owner, the architect of
	// a tree's root or of a child, else the agent of a step; subOwner is whether a task's
	// sub-owner can have the role in this release.
	kinds := map[claim.Role]struct{ owner, subOwner bool }{
		claim.RoleArchitect:   {owner: true, subOwner: true},
		claim.RolePlanner:     {subOwner: true},
		claim.RoleImplementer: {subOwner: true},
		claim.RoleTester:      {subOwner: true},
		claim.RoleReviewer:    {subOwner: true},
		claim.RoleMerger:      {},
	}
	// row is one composition of the inventory: its name, whether it is an owner's prompt, and the
	// call that composes it.
	type row struct {
		name    string
		owner   bool
		compose func() (Parts, error)
	}
	var rows []row
	for _, role := range ComposedRoles() {
		kind, classified := kinds[role]
		if !classified {
			t.Errorf("Compose takes the role %q, which kinds does not classify: say whether it is an owner and whether a sub-owner can have it", role)
			continue
		}
		roots := []bool{false}
		if kind.owner {
			roots = []bool{true, false}
		}
		for _, isRoot := range roots {
			name := string(role)
			switch {
			case kind.owner && isRoot:
				name += " of a root"
			case kind.owner:
				name += " of a child"
			}
			rows = append(rows, row{name, kind.owner, func() (Parts, error) { return composer.Compose(role, isRoot) }})
		}
		if !kind.subOwner {
			if _, err := composer.ComposeSubOwner(string(role)); err == nil {
				t.Errorf("ComposeSubOwner composes the role %q, to which kinds gives no sub-owner: classify its sub-owner", role)
			}
			continue
		}
		rows = append(rows, row{"sub-owner of " + string(role), true, func() (Parts, error) { return composer.ComposeSubOwner(string(role)) }})
	}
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
