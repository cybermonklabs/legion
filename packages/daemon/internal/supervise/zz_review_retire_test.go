package supervise

import (
	"context"
	"errors"
	"testing"
)

type refusingEndEnroller struct {
	githubStepEnroller
}

func (e *refusingEndEnroller) SetGitHubRoleStep(ctx context.Context, enrollment, step, previous, role string, active bool) error {
	if !active {
		return errors.New("403 NOT_ENROLLING_CREDENTIAL: no live claim enrollment for this launcher")
	}
	return e.githubStepEnroller.SetGitHubRoleStep(ctx, enrollment, step, previous, role, active)
}

// Review probe: a broker refusal of the END update leaves the delivery unretired.
func TestReviewProbeBrokerEndRefusalBlocksRetirement(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	broker := &refusingEndEnroller{githubStepEnroller{Enroller: h.withSecrets(), calls: make(chan observedGitHubStep, 8), prompts: h.prompts}}
	h.deps.Secrets = broker
	h.start(h.store.load(h.token))
	h.launch()
	h.helloWithIdentity()
	h.register()
	h.ready()
	h.must(RequestDeliver{Claim: testToken, Task: "check the change"})
	first := h.wantPrompts(1)[0].DeliveryID
	<-broker.calls
	h.must(StreamTurnStart{Claim: testToken})
	err := h.handle(StreamTurnEnd{Claim: testToken})
	h.m.mu.Lock()
	pending := h.m.claim.Pending
	h.m.mu.Unlock()
	t.Logf("turn end err=%v; pending after turn end = %v (first=%s)", err, pending != nil, first)
	if pending != nil && pending.ID == first {
		t.Fatalf("PROBE: the claim still holds delivery %s after its turn ended, because the broker refused the role-step end (err=%v)", first, err)
	}
}
