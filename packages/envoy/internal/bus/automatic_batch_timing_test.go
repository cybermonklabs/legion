package bus

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAnAutomaticBatchAtItsCapTakes logs how long automatic batches at the cap take, one effect for
// each of the batch's sessions. It runs only where ENVOY_AUTOMATIC_BATCH_TIMING is set.
func TestAnAutomaticBatchAtItsCapTakes(t *testing.T) {
	if os.Getenv("ENVOY_AUTOMATIC_BATCH_TIMING") == "" {
		t.Skip("set ENVOY_AUTOMATIC_BATCH_TIMING to time automatic batches at the cap")
	}
	ctx := testwait.Context(t)
	rig := startAutomaticBatchRig(t)
	const rounds = 5
	var total time.Duration
	for round := range rounds {
		items := make([]AutomaticDeliveryBatchItem, maxAutomaticDeliveryBatch)
		for i := range items {
			items[i] = automaticCopy(fmt.Sprintf("ses_timing_%03d", i), fmt.Sprintf("timing-%d-%03d", round, i))
		}
		began := time.Now()
		sends := rig.client.PublishAutomaticBatchUntil(ctx, items, nil)
		outcome := testwait.Receive(t, "the batch at the cap", sends.Outcome)
		took := time.Since(began)
		for i, answer := range sends.Answers {
			if err := testwait.Receive(t, "an answer of the batch at the cap", answer); err != nil {
				t.Fatalf("round %d, effect %d answered %v", round, i, err)
			}
		}
		if outcome.Err != nil || outcome.Stored != len(items) {
			t.Fatalf("round %d: %+v; want all %d effects stored", round, outcome, len(items))
		}
		total += took
		t.Logf("automatic batch timing: round %d stored %d effects for %d sessions in %v", round, outcome.Stored, len(items), took)
	}
	t.Logf("automatic batch timing: mean of %d rounds %v", rounds, total/rounds)
}
