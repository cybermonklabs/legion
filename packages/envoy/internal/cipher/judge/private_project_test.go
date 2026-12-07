// packages/envoy/internal/cipher/judge/private_project_test.go
// The judge's project check: a secret of a private project, or of a project Dispatch does not
// hold, is left to a person, and an untagged request is judged as it was before the check existed.
// The check reads the held answer's project facts, which cipherd reads at the answer
// (requests.Machine.JudgeProject, with the request's signed reason).
package judge

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// TestTheJudgeLeavesAPrivateProjectsSecretToItsPerson: a request for a secret whose held facts say
// it belongs to a private project, or to a project Dispatch does not hold, stops at the project
// check and is handed to its person: no refusal, since a person may decide it. The model is never
// asked and Dispatch is never read. A project whose state cipherd could not read hands the request
// over too: the judge fails closed.
func TestTheJudgeLeavesAPrivateProjectsSecretToItsPerson(t *testing.T) {
	for _, c := range []struct {
		name, wantDetail string
		broker           func(*fakeBroker)
	}{
		{"a private project's secret", "belongs to a private project", func(f *fakeBroker) { f.private = true }},
		{"a project whose state could not be read", "could not be read", func(f *fakeBroker) { f.projectErr = errors.New("dispatch answered 503") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
			opts := testOptions(t, dispatch, model, broker)
			c.broker(broker)
			New(t.Context(), opts).consider(t.Context(), broker.request(pending()))

			v := theOneRow(t, broker)
			if got := failedCheck(t, v); got != checkProject {
				t.Fatalf("the verdict names %q as the check that failed; want %q: the judge decided a private project's secret", got, checkProject)
			}
			if detail := failedDetail(t, v); !strings.Contains(detail, testSecret) || !strings.Contains(detail, c.wantDetail) {
				t.Errorf("the project check reads %q; want it to name %s and say %q", detail, testSecret, c.wantDetail)
			}
			if asked(v) || model.asked() != 0 {
				t.Errorf("the verdict holds calls %v, and the model got %d requests; want a hand-over the model was never asked for", v.Calls, model.asked())
			}
			if refused := broker.refused(); len(refused) != 0 {
				t.Errorf("the judge refused the request (%+v); want it handed to its person, who may decide it", refused)
			}
			if len(dispatch.got()) != 0 {
				t.Errorf("Dispatch got %v; want no read: the project check stops the run before the issue", dispatch.got())
			}
		})
	}
}

// TestTheJudgeOfAnUntaggedRequestAsksDispatchNothingNew: a request for a secret of no private
// project passes the project check and goes on exactly as before it existed — the six checks in
// their order, then the issue check (R10) and the target check (R12), then the admitted check, the
// issue read's four GETs (the issue, its spec, its plan and its asks) and no other Dispatch route,
// and the model's grant posted.
func TestTheJudgeOfAnUntaggedRequestAsksDispatchNothingNew(t *testing.T) {
	dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
	New(t.Context(), testOptions(t, dispatch, model, broker)).consider(t.Context(), broker.request(pending()))

	granted, handedOver := broker.rows()
	if len(granted) != 1 || len(handedOver) != 0 {
		t.Fatalf("the run posted %d grants and %d hand-overs; want the grant", len(granted), len(handedOver))
	}
	var names []string
	for _, c := range granted[0].Checks {
		names = append(names, c.Check)
		if !c.Passed {
			t.Errorf("check %s failed: %s", c.Check, c.Detail)
		}
	}
	want := []string{checkJudgeTag, checkLifetime, checkPolicy, checkAdmin, checkWithheld, checkProject, checkIssue, checkTarget, checkAdmitted}
	if !slices.Equal(names, want) {
		t.Errorf("the run made the checks %v; want %v: the six, then the issue and target checks after the Dispatch reads, and the admitted check last", names, want)
	}
	if got, want := sortedCalls(dispatch.got()), issueReads("Bearer projected-token"); !slices.Equal(got, want) {
		t.Errorf("Dispatch got %+v; want only the issue read's four GETs, %+v", got, want)
	}
}
