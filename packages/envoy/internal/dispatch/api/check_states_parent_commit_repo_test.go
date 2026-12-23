package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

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
