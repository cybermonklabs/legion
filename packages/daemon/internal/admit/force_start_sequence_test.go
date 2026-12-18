package admit

import (
	"encoding/json"
	"testing"
)

func TestForceStartPreparationFencesUnappliedLifecycleBeforeTheRequest(t *testing.T) {
	t.Parallel()
	for _, lifecycle := range []bool{false, true} {
		t.Run(map[bool]string{false: "comment", true: "parent"}[lifecycle], func(t *testing.T) {
			pool, a, d := forceRig(t, false)
			local := issue(t, pool, forceTarget)
			local.LastDispatchSeq = 1
			putIssue(t, pool, local)
			event := `{"seq":2,"type":"comment.created","payload":{"body":"unrelated"}}`
			if lifecycle {
				event = `{"seq":2,"type":"issue.updated","payload":{"changed":["parent"],"labels":["legion"]}}`
			}
			d.events = []json.RawMessage{json.RawMessage(event)}
			got := applyForce(t, pool, a, "pre-request", prepareForce(t, pool, a, d))
			if lifecycle {
				if got.Refusal == nil || got.Refusal.Code != "FORCE_START_INTAKE_BEHIND" {
					t.Fatalf("unapplied lifecycle refusal = %+v", got.Refusal)
				}
				assertForceUntouched(t, pool, local)
			} else if got.Refusal != nil {
				t.Fatalf("a comment caused raw-sequence refusal: %+v", got.Refusal)
			}
		})
	}
}

func TestForceStartPreparationRefusesLabelRemovalThenRestoration(t *testing.T) {
	t.Parallel()
	pool, a, d := forceRig(t, false)
	before := issue(t, pool, forceTarget)
	d.events = []json.RawMessage{
		json.RawMessage(`{"seq":4,"type":"issue.updated","payload":{"changed":["labels"],"labels":[]}}`),
		json.RawMessage(`{"seq":5,"type":"issue.updated","payload":{"changed":["labels"],"labels":["legion"]}}`),
	}
	got := applyForce(t, pool, a, "restored", prepareForce(t, pool, a, d))
	if got.Refusal == nil || got.Refusal.Code != "FORCE_START_SUPERSEDED" {
		t.Fatalf("label restoration revived an old request: %+v", got.Refusal)
	}
	assertForceUntouched(t, pool, before)
}
