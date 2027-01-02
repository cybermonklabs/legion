package api

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestTheRoutesOfTheOldStartAnswerNoRouteAndRecordNothing(t *testing.T) {
	t.Parallel()
	const root, child, document = "LEGION-208", "LEGION-209", "d2f1c6b4-8e07-4a53-9c1d-6b8f2e5a7093"
	h, facts, statuses := newArchitectHarness(t, nil, nil)
	seedTree(t, h, root, child)
	statuses.documents = map[string]string{document: root}
	statuses.approved = map[string]int{document: 7}
	architect := newLiveClaim(t, h, root, claim.RoleArchitect)
	grant := controllerGrant(t, h).GrantID

	count := func(table string) int {
		t.Helper()
		var rows int
		if err := h.store.Pool().QueryRow(context.Background(), "select count(*) from "+table).Scan(&rows); err != nil {
			t.Fatalf("count the rows of %s: %v", table, err)
		}
		return rows
	}
	tables := []string{"processed_events", "outbox", "design_gates"}
	before := make(map[string]int, len(tables))
	for _, table := range tables {
		before[table] = count(table)
	}
	stored := h.stored(architect.token)
	readsBefore := len(statuses.reads)

	sent := map[string]any{"grantId": grant, "issue": child, "artifactId": document, "version": 7, "task": "build", "reason": "a reason",
		"summary": "done", "claimToken": string(architect.token), "sessionId": architect.session, "secret": "a secret", "generation": 1}
	for _, path := range []string{
		"/legion/v1/agents/resume", "/legion/v1/agents/suspend", "/legion/v1/children/park", "/legion/v1/children/rerun",
		"/legion/v1/claims/activity", "/legion/v1/claims/exit", "/legion/v1/claims/owed", "/legion/v1/claims/ready", "/legion/v1/claims/ready-for-update",
		"/legion/v1/claims/release-records", "/legion/v1/claims/task", "/legion/v1/claims/turn-outcome", "/legion/v1/claims/wait", "/legion/v1/claims/wait-news",
		"/legion/v1/controller/notice", "/legion/v1/defects/report", "/legion/v1/defects/withdraw", "/legion/v1/escalations", "/legion/v1/gates/register",
		"/legion/v1/handoff/complete", "/legion/v1/issues/pod-release-confirmation", "/legion/v1/issues/status",
		"/legion/v1/operator/claims/" + string(architect.token) + "/deliver", "/legion/v1/operator/claims/" + string(architect.token) + "/forget-session",
		"/legion/v1/operator/claims/" + string(architect.token) + "/resume", "/legion/v1/operator/claims/" + string(architect.token) + "/suspend",
		"/legion/v1/phase/backward", "/legion/v1/phase/retry", "/legion/v1/plans/register", "/legion/v1/repositories/visibility",
		"/legion/v1/reviews/assign", "/legion/v1/reviews/submit", "/legion/v1/roots/close", "/legion/v1/signoff", "/legion/v1/stall/stopped",
		"/legion/v1/tasks/stop", "/legion/v1/tasks/take", "/legion/v1/waves/release",
	} {
		for name, body := range map[string]any{"a whole body": sent, "no body": nil, "a body that does not decode": "{"} {
			t.Run(path+"/"+name, func(t *testing.T) {
				wantRefusal(t, h.operator(http.MethodPost, path, body), http.StatusNotFound, "no route")
			})
		}
	}

	for _, table := range tables {
		if after := count(table); after != before[table] {
			t.Errorf("%s rows after the refusals = %d, want the %d before them", table, after, before[table])
		}
	}
	if after := h.stored(architect.token); !reflect.DeepEqual(after, stored) {
		t.Errorf("the refusals changed the claim:\nbefore %+v\nafter  %+v", stored, after)
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Errorf("the refusals applied facts %#v, want none", got)
	}
	if len(statuses.writes) != 0 {
		t.Errorf("the refusals wrote %+v to Dispatch, want nothing", statuses.writes)
	}
	if reads := statuses.reads[readsBefore:]; len(reads) != 0 {
		t.Errorf("the refusals read %v of Dispatch, want nothing", reads)
	}
}
