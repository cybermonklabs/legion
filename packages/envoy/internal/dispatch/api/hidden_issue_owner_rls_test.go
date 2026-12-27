package api

import (
	"maps"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnIssueMadePrivateLeavesOpenAskCountsAndReviewLists(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	visible := rig.issue(t, brokerTestProject, "Visible issue", nil)
	open := rig.issue(t, privateTestProject, "Private open issue", map[string]any{"spec": "# Private\n"})
	closed := rig.issue(t, privateTestProject, "Private closed issue", nil)
	seedExec(t, rig.database, "close the second private issue", `update issues set status = 'done', closed_at = now() where key = $1`, closed)
	seedExec(t, rig.database, "open one ask of a session on each issue", `insert into asks (issue_key, author, question, state)
		select key, '{"kind":"session","id":"planner"}', 'A question', 'open' from unnest($1::text[]) key`, []string{visible, open, closed})
	seedExec(t, rig.database, "assign the private issue to its owner", `update issues set assignee = $2 where key = $1`, open, brokerTestPerson)
	seedExec(t, rig.database, "default the private project to the outsider", `update projects set default_assignee = $2 where key = $1`, privateTestProject, unlistedPerson)
	seedExec(t, rig.database, "record a parent owner's review", `insert into artifact_reviews (artifact_id, version, state, kind, actor, event_seq)
		select id, 1, 'approved', 'parent_owner', '{"kind":"session","id":"planner"}', 1 from artifacts where issue_key = $1 and is_primary`, open)

	requireReads := func(stage, person string, asks, reviews int) {
		t.Helper()
		counts, err := rig.served.agentOpenAskCounts(withRequestViewer(rig.served.requestContext(t.Context()), model.BrowserActor(person)), []string{"planner"})
		if want := map[string]int{"planner": asks}; err != nil || !maps.Equal(counts, want) {
			t.Errorf("%s: %s reads open asks %v (%v), want %v", stage, person, counts, err, want)
		}
		listed := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/me/reviews", nil, person)
		requireTaken(t, stage+": list reviews", listed, http.StatusOK)
		if got := decodeBody[myReviewsRead](t, listed); got.Total != reviews {
			t.Errorf("%s: %s lists %d reviews, want %d: %s", stage, person, got.Total, reviews, listed.Body)
		}
	}
	requireReads("while public", unlistedPerson, 2, 0)
	requireReads("while public", brokerTestPerson, 2, 1)
	rig.makePrivate(t)
	requireReads("once private", unlistedPerson, 1, 0)
	requireReads("once private", brokerTestPerson, 2, 1)
}
