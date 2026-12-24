package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// At a former head of a parent's pull request whose head is the fork's, the settler's placement
// takes a pass naming the parent as at that head, as it does at the current head, for an issue of a
// third repository, also under a check whose ci_repo is the parent. Control: a pass naming another
// repository stands at no basis.
func TestAPassNamingTheParentStandsAtAFormerHeadOfItsPullRequest(t *testing.T) {
	t.Parallel()
	const fork, parent, former = "acme/widgets", "acme-upstream/widgets", "1111111111111111111111111111111111111111"
	placement := checkStatesPlacement{ownRepo: "acme/third"}
	subject := &checkStateSubject{repo: parent, headRepo: fork, head: former, pullRequests: []checkStatePullRequest{{number: 70, isFormer: true}}}
	for _, ciRepo := range []string{"", parent} {
		result := func(repo string) displaymodel.CheckResult {
			return displaymodel.CheckResult{CommitSHA: former, CommitRepo: &repo}
		}
		placed := placement.place([]displaymodel.CheckBlock{{BlockID: "k1", CIRepo: ciRepo, Results: []displaymodel.CheckResult{
			result(parent), result("other/widgets"),
		}}}, subject)
		results := placed["k1"].Results
		if got := results[0].CommitStands.Answer; got != model.CommitAtBasis {
			t.Errorf("ci_repo %q: a pass naming %s at the former head stands %q, want %q", ciRepo, parent, got, model.CommitAtBasis)
		}
		if got := results[1].CommitStands.Answer; got == model.CommitAtBasis {
			t.Errorf("ci_repo %q: control: a pass naming other/widgets stands %q, want no basis", ciRepo, got)
		}
	}
}

// The check states settler, through its own compute and not a placement built by hand, publishes
// yes at the parent's pull request's head for a pass whose commit repository names the parent, where
// the issue holds the parent's pull request of the release before (read_via the issue's own
// repository, head_repo null): the name the release before gives the fork's commit during a roll.
// Control: a pass with no commit repository at the same head, published yes in the same settle.
//
// Mutant: compute gives the placement no head repository (the pass named by the parent is
// published no).
func TestTheSettlerPublishesThePassTheReleaseBeforeNamedByTheParent(t *testing.T) {
	t.Parallel()
	const own, parent = "acme/widgets", "acme-upstream/widgets"
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	rig.exec(t, `update projects set default_repo = $1 where key = $2`, own, ciJobProject)
	writeHead(t, rig.database, parent, 70, eachHeadH1, "open", rig.issue)
	rig.exec(t, `update pull_request_heads set read_via = $1 where repo = $2 and number = 70`, own, parent)
	storedResult(t, rig, "k1", "tester", "pass", eachHeadH1, "")
	storedResult(t, rig, "k2", "tester", "pass", eachHeadH1, parent)
	settleOwed(t, rig)
	wantPublished(t, "control: this release's pass, with no commit repository", rig, "k1", parent, eachHeadH1, routeYes)
	wantPublished(t, "the release before's pass, its commit repository the parent", rig, "k2", parent, eachHeadH1, routeYes)
}
