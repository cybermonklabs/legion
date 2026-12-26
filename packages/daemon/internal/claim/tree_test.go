package claim

import "testing"

var treePlacements = []struct {
	name  string
	issue string
	tree  string
	root  bool
}{
	{name: "the tree's own issue", issue: "LEGION-208", tree: "LEGION-208", root: true},
	{name: "a child issue", issue: "LEGION-231", tree: "LEGION-208", root: false},
	{name: "a child whose key extends the tree's", issue: "LEGION-2081", tree: "LEGION-208", root: false},
	{name: "a key the tree's is a suffix of", issue: "ALEGION-208", tree: "LEGION-208", root: false},
	{name: "a child whose key the tree's extends", issue: "LEGION-20", tree: "LEGION-208", root: false},
	{name: "the tree's number in another project", issue: "WIDGETS-208", tree: "LEGION-208", root: false},
}

func TestTheTreeRootIsTheIssueTheTreeIsNamedFor(t *testing.T) {
	for _, place := range treePlacements {
		if got := IsTreeRoot(place.issue, place.tree); got != place.root {
			t.Errorf("%s: IsTreeRoot(%q, %q) = %t, want %t", place.name, place.issue, place.tree, got, place.root)
		}
	}
}

func TestOnlyTheArchitectOfTheRootIssueIsTheTreeArchitect(t *testing.T) {
	for _, place := range treePlacements {
		for _, role := range Roles {
			want := role == RoleArchitect && place.root
			if got := IsTreeArchitect(role, place.issue, place.tree); got != want {
				t.Errorf("%s as %s: IsTreeArchitect = %t, want %t", place.name, role, got, want)
			}
		}
	}
}
