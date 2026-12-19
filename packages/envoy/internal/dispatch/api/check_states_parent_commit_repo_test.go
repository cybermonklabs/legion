package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The check states settler places a pass the release before recorded at a parent's head, which
// names the parent as its commit's repository, at the fork's head, as the results read does: the
// issue holds the parent's pull request read through the repository it resolves to.
//
// Mutant: the settler takes the stored commit repository as it is (the pass stands at another
// commit).
func TestTheSettlerPlacesAPassNamedByAParentAtTheForksHead(t *testing.T) {
	t.Parallel()
	const own, parent, head = "acme/widgets", "acme-upstream/widgets", "38a8ce3c5f0000000000000000000000000000a1"
	placement := checkStatesPlacement{
		ownRepo: own,
		bases:   []checkStateBasis{{repo: own, head: head}},
		heads:   []delivery.AttributedHead{{Repo: own, PullRepo: parent, Number: 22415, HeadSHA: head, Open: true}},
	}
	named := parent
	check := displaymodel.CheckBlock{BlockID: "k1", Results: []displaymodel.CheckResult{{ID: "r1", CommitSHA: head, CommitRepo: &named}}}
	stands := placement.place([]displaymodel.CheckBlock{check}, nil)["k1"].Results[0].CommitStands
	if stands == nil || stands.Answer != model.CommitAtBasis {
		t.Fatalf("the settler placed the pass named by %s at %+v, want at the basis", parent, stands)
	}
}

// A result's commit repository that names a fork's parent is the issue's own repository where the
// issue holds a pull request of that parent read through the repository the issue resolves to, and
// links no pull request of it: such a name is the release before's for the fork's commit. Where the
// parent's pull request is read through another repository, or the issue links a pull request of
// the parent, the name is that repository's.
//
// Mutants: no test of the repository the pull request is read through; no test of the links.
func TestAParentReadThroughTheIssuesOwnRepositoryNamesItsOwnCommits(t *testing.T) {
	t.Parallel()
	const own, parent = "acme/widgets", "acme-upstream/widgets"
	held := delivery.AttributedHead{Repo: own, PullRepo: parent, Number: 1}
	for _, tc := range []struct {
		name  string
		heads []delivery.AttributedHead
		repo  string
		want  bool
	}{
		{"a parent's pull request read through the issue's repository", []delivery.AttributedHead{held}, "ACME-upstream/Widgets", true},
		{"no pull request of the repository", []delivery.AttributedHead{{Repo: own, Number: 2}}, parent, false},
		{"a parent's pull request read through another repository", []delivery.AttributedHead{{Repo: "other/widgets", PullRepo: parent, Number: 3}}, parent, false},
		{"a linked pull request of the parent beside it", []delivery.AttributedHead{held, {Repo: parent, LinkedRepo: parent, Number: 4}}, parent, false},
	} {
		if got := parentReadThroughOwn(tc.heads, "ACME/widgets", tc.repo); got != tc.want {
			t.Errorf("%s: parentReadThroughOwn = %v, want %v", tc.name, got, tc.want)
		}
	}
}
