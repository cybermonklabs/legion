package api

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A plugin deployed before the daemon that holds no task for a failed claim still offers its
// architect retry_or_escalate. The route stays registered only to refuse that call: 410
// ROUTE_REMOVED, with a reason that says no task waits for that decision any more and what the
// architect does instead, so the older plugin's tool shows its agent the way on. The refusal reads
// no body, so a retry, an escalation, a call with no body and a body that does not decode each get
// the same answer, and it changes nothing: no change to the issue's record, no outbox row and no
// fact applied.
//
// The fault it catches is the route still served by the architect's decision (api's phaseRetry
// applying intake.RetryOrEscalate), under which the architect's retry answers 200 and applies a
// fact.
func TestTheRetryOrEscalateRouteIsRemoved(t *testing.T) {
	h, _, _ := statusHarness(t)
	architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
	grant := architect.grant(t)
	count := func(table string) int {
		t.Helper()
		var rows int
		if err := h.store.Pool().QueryRow(context.Background(), "select count(*) from "+table).Scan(&rows); err != nil {
			t.Fatalf("count the rows of %s: %v", table, err)
		}
		return rows
	}
	const reason = "This route is removed. Legion holds no task for a failed claim any more, so no task waits for retry_or_escalate. " +
		"The task of a worker whose claim failed stays at its step, and its architect is told in a worker-died notice. " +
		"To start that worker again, ask the controller with escalate: the controller's retry, or its fresh_session for a new session, " +
		"starts it, as `legion claims retry` does for an operator."
	root, outbox, facts := recordedChild(t, h, statusRoot), count("outbox"), count("processed_events")

	for _, tc := range []struct {
		name string
		body any
	}{
		{name: "an architect's retry of its root", body: map[string]any{"grantId": grant, "issue": statusRoot, "decision": "retry", "reason": "try again"}},
		{name: "an architect's escalation of its root", body: map[string]any{"grantId": grant, "issue": statusRoot, "decision": "escalate"}},
		{name: "no body"},
		{name: "a body that does not decode", body: `{"grantId":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refusedSaying(t, h.request(http.MethodPost, "/legion/v1/phase/retry", tc.body, nil), http.StatusGone, "ROUTE_REMOVED", reason)
		})
	}
	if after := recordedChild(t, h, statusRoot); !reflect.DeepEqual(after, root) {
		t.Fatalf("the root after the refusals = %#v, want it as before, %#v", after, root)
	}
	if after := count("outbox"); after != outbox {
		t.Fatalf("outbox rows after the refusals = %d, want the %d before them", after, outbox)
	}
	if after := count("processed_events"); after != facts {
		t.Fatalf("applied facts after the refusals = %d, want the %d before them", after, facts)
	}
}
