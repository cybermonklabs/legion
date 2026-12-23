package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestAParentlessChildsCloseAndStatusChangeReachTheTreeRoot(t *testing.T) {
	t.Parallel()
	root, orphan := "LEGION-1", "LEGION-5"
	tree := map[string]Issue{
		root:   {Key: root, Tree: root},
		orphan: {Key: orphan, Tree: root},
	}
	runs := func(token claim.Token) bool {
		return token == architectToken(t, root) || token == architectToken(t, orphan)
	}
	for _, kind := range []NoticeKind{"child-closed", "child-status"} {
		t.Run(string(kind), func(t *testing.T) {
			if got := OwningIssue("legion", tree, tree[orphan], NoticeStartsAtParent(kind, claim.RoleArchitect), runs); got != root {
				t.Fatalf("a %s notice of the parentless child %s goes to the architect of %s, want the tree root %s's", kind, orphan, got, root)
			}
		})
	}
}

func TestEveryPhaseFinishedStartsAtItsIssue(t *testing.T) {
	t.Parallel()
	for _, role := range append([]claim.Role{""}, claim.Roles...) {
		if NoticeStartsAtParent("phase-finished", role) {
			t.Errorf("a phase-finished of role %q starts at the issue's parent, want the issue", role)
		}
	}
	root, child := "LEGION-1", "LEGION-2"
	tree := map[string]Issue{
		root:  {Key: root, Tree: root},
		child: {Key: child, Tree: root, Parent: &root},
	}
	runs := func(token claim.Token) bool {
		return token == architectToken(t, root) || token == architectToken(t, child)
	}
	if got := OwningIssue("legion", tree, tree[root], NoticeStartsAtParent("phase-finished", ""), runs); got != root {
		t.Errorf("the phase-finished of the gate's opening of the root %s goes to the architect of %s, want the root's own", root, got)
	}
}

func TestMergeNoticesStartAtDifferentIssues(t *testing.T) {
	t.Parallel()
	root, child := "LEGION-1", "LEGION-2"
	tree := map[string]Issue{
		root:  {Key: root, Tree: root},
		child: {Key: child, Tree: root, Parent: &root},
	}
	rootArchitect, childArchitect := architectToken(t, root), architectToken(t, child)
	runs := func(token claim.Token) bool {
		return token == rootArchitect || token == childArchitect
	}
	for _, tc := range []struct {
		issue, want string
		kind        NoticeKind
		fromParent  bool
	}{
		{child, child, "pr-merged", false},
		{child, root, PRMergedIntoBaseNotice, true},
		{root, root, PRMergedIntoBaseNotice, true},
	} {
		fromParent := NoticeStartsAtParent(tc.kind, claim.RoleArchitect)
		if fromParent != tc.fromParent {
			t.Errorf("%s on %s: starts at parent = %t, want %t", tc.kind, tc.issue, fromParent, tc.fromParent)
		}
		if got := OwningIssue("legion", tree, tree[tc.issue], fromParent, runs); got != tc.want {
			t.Errorf("%s on %s: architect owns %s, want %s", tc.kind, tc.issue, got, tc.want)
		}
	}
}
