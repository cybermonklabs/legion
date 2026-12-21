package supervise

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/wait"
)

// A task the daemon holds for its pod (Deps.DeliveryWaits) is held under the machine's one hold
// source, and its retirement ends that same hold (Deps.DeliveryHoldEnds), though a take-back took
// the task back while it was held (takeBackPending): the hold lasts the task's life, so the
// daemon's record of what waits keeps no hold the machine no longer has. The take-back keeps the
// task's id (Delivery), so the hold's source never followed the id.
//
// The fault it guards: the machine named its hold by the task's id, so a take-back that gave the
// task a new id while it was held left a hold under the old id that no retirement ended, and it
// dated the claim's later held messages from the old task's moment.
func TestAHeldTaskEndsTheHoldItTookThoughATakeBackTookItBack(t *testing.T) {
	t.Parallel()
	restored := fixture(StateReady)
	look := CheckLook{Look: 1, OpenedAt: time.Now()}
	const lookID = "LOOKID00000000000000000001"
	restored.Pending.Phase = ""
	restored.Pending.CheckLook, restored.Pending.LookID = look, lookID
	h := newHarnessOf(t, restored)
	if err := h.store.PutDelivery(h.ctx, testToken, *restored.Pending); err != nil {
		t.Fatalf("seed the restored delivery: %v", err)
	}
	fence := &lookFence{}
	fence.open(look, lookID)
	h.deps.LookHolds = fence.holds
	var held, ended []string
	h.deps.DeliveryWaits = func(_ Claim, _ bool, source string) error {
		held = append(held, source)
		return wait.Errorf("the pod lacks the recorded review commits")
	}
	h.deps.DeliveryHoldEnds = func(_ Claim, source string) { ended = append(ended, source) }
	h.start(restored)
	h.conns.Register(testToken, h.conn)
	h.must(RequestReady{Claim: testToken, Generation: restored.Generation, Session: session})
	h.wantPrompts(0)
	if len(held) == 0 {
		t.Fatal("the ready claim's task was never asked whether it waits for its pod")
	}

	before := h.m.Claim().Pending.ID
	h.m.mu.Lock()
	err := h.m.takeBackPending(h.ctx, taskRead)
	h.m.mu.Unlock()
	if after := h.m.Claim().Pending.ID; err != nil || after != before {
		t.Fatalf("the take-back = %v and left the task as %s, want it under its own id %s", err, after, before)
	}
	fence.end()
	retired, err := h.m.RetireLookTask(h.ctx, look, false)
	if err != nil || !retired {
		t.Fatalf("the retirement of the held task = %t, %v; want it retired", retired, err)
	}
	if len(ended) != 1 || !slices.Contains(held, ended[0]) {
		t.Fatalf("the retirement ended the holds %q, want one, of a source the task was held under (%q)", ended, held)
	}
}
