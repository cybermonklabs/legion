package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// At a former head of a parent's pull request read via the fork, the settler's placement takes a
// pass naming the parent as at that head, as it does at the current head, for an issue of a third
// repository, also under a check whose ci_repo is the parent. Control: a pass naming another
// repository stands at no basis.
func TestAPassNamingTheParentStandsAtAFormerHeadOfItsPullRequest(t *testing.T) {
	t.Parallel()
	const fork, parent, former = "acme/widgets", "acme-upstream/widgets", "1111111111111111111111111111111111111111"
	placement := checkStatesPlacement{ownRepo: "acme/third"}
	subject := &checkStateSubject{repo: fork, head: former, pullRequests: []checkStatePullRequest{{number: 70, isFormer: true, rowRepo: parent}}}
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
// yes at the fork's head for a pass whose commit repository names the fork's parent, where the
// issue holds the parent's pull request read through the issue's own repository: the name the
// release before gives the fork's commit during a roll. Control: a pass with no commit repository
// at the same head, published yes in the same settle.
//
// Mutant: compute gives the placement no heads (the pass named by the parent is published no).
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
	wantPublished(t, "control: this release's pass, with no commit repository", rig, "k1", own, eachHeadH1, routeYes)
	wantPublished(t, "the release before's pass, its commit repository the parent", rig, "k2", own, eachHeadH1, routeYes)
}

// A result's commit repository that names a fork's parent is the issue's own repository where the
// issue holds a pull request of that parent read through the repository the issue resolves to, and
// links no pull request of it whose commit is the parent's own: such a name is the release before's
// for the fork's commit. A link to a parent's pull request read through the issue's repository is
// such a pull request too: its commit is the fork's. Where the parent's pull request is read
// through another repository, or the issue links a pull request of the parent keyed with no
// read_via, the name is that repository's.
//
// Mutants: no test of the repository the pull request is read through; no test of the links; a link
// of either shape counts as the parent's commit.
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
		{"a linked parent pull request read through the issue's repository", []delivery.AttributedHead{
			{Repo: own, PullRepo: parent, LinkedRepo: parent, Number: 5}}, parent, true},
		{"the same linked beside the held one", []delivery.AttributedHead{
			held, {Repo: own, PullRepo: parent, LinkedRepo: parent, Number: 1}}, parent, true},
		{"a linked read-through pull request and a linked parent pull request keyed with no read_via", []delivery.AttributedHead{
			{Repo: own, PullRepo: parent, LinkedRepo: parent, Number: 6}, {Repo: parent, LinkedRepo: parent, Number: 7}}, parent, false},
	} {
		if got := parentReadThroughOwn(tc.heads, "ACME/widgets", tc.repo); got != tc.want {
			t.Errorf("%s: parentReadThroughOwn = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A parent's pull request an issue links, read through the issue's own repository (read_via), is
// read as the attributed copy of the same row is: its basis names the parent with the fork as its
// head's repository, a result recorded at its head names no other repository, and the fork is no
// other repository to look the commit up in. Control: a linked pull request of the parent keyed
// with no read_via, whose commit is the parent's own.
func TestALinkedParentPullRequestReadThroughTheIssuesRepositoryIsTheForksCommit(t *testing.T) {
	t.Parallel()
	const own, parent = "acme/widgets", "acme-upstream/widgets"
	issueRepo := own
	linked := delivery.AttributedHead{Repo: own, PullRepo: parent, LinkedRepo: parent, Number: 5, HeadSHA: "5555555555555555555555555555555555555555", Open: true}
	attributed := linked
	attributed.LinkedRepo = ""
	if got, want := headBasis(linked, &issueRepo), headBasis(attributed, &issueRepo); got.Repo != want.Repo || got.HeadRepo != want.HeadRepo {
		t.Errorf("the linked head's basis names %q with head repository %q, want the attributed copy's %q and %q", got.Repo, got.HeadRepo, want.Repo, want.HeadRepo)
	}
	if got := headRepositoryOther(linked, own); got != nil {
		t.Errorf("a result at the linked head names repository %q, want none: its commit is the issue's own repository's", *got)
	}
	if got := otherHeadRepositories([]delivery.AttributedHead{linked}, own); len(got) != 0 {
		t.Errorf("the other head repositories are %v, want none", got)
	}
	control := delivery.AttributedHead{Repo: parent, LinkedRepo: parent, Number: 7, HeadSHA: "7777777777777777777777777777777777777777", Open: true}
	if got := headBasis(control, &issueRepo); got.Repo != parent || got.HeadRepo != "" {
		t.Errorf("control: the basis names %q with head repository %q, want %q and none", got.Repo, got.HeadRepo, parent)
	}
	if got := headRepositoryOther(control, own); got == nil || *got != parent {
		t.Errorf("control: a result at the head names %v, want %s", got, parent)
	}
}
