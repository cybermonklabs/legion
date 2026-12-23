// The run's request.judged row is written on a context of its own, so neither a slow Dispatch nor
// the run's own deadline can leave a run that asked the model without its row.
package judge

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheJudgedRowIsWrittenOnAContextOfItsOwn: an approval that fails because the run's time ran
// out still leaves its row. Here the run has 500 ms left on a fake clock and the approval's reads
// take an hour, so only the run's deadline ends the approval, at 500 ms; the row is then written
// on a context of its own, which the run's deadline does not cancel, with JudgeRowReserve to write
// in. A row written on the run's context would find that context ended, and nothing would be
// written.
func TestTheJudgedRowIsWrittenOnAContextOfItsOwn(t *testing.T) {
	t.Parallel()
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	machine.applyTakes = time.Hour
	fake, opts := onFake(t, dispatch, model, machine)
	runner := New(t.Context(), opts)
	runEnd := fake.Now().Add(500 * time.Millisecond)
	ctx, cancel := fake.WithDeadline(t.Context(), runEnd)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		runner.write(ctx, pending(), verdictRow{asked: true, verdict: Verdict{Word: Grant, Reason: "yes"}})
	}()
	fake.AwaitArmedAt(t, "the approval's hour of reads", fake.Now().Add(machine.applyTakes))
	fake.Set(runEnd)
	testwait.Receive(t, "the run to write its row once its deadline ended the approval", done)

	applied, logged := machine.rows()
	if len(applied) != 0 || len(logged) != 1 {
		t.Fatalf("the run applied %d approvals and logged %d rows; want the failed approval's row logged on its own", len(applied), len(logged))
	}
	if logged[0]["applied"] != false {
		t.Errorf("the row reads applied %v; want false: the approval wrote nothing", logged[0]["applied"])
	}
}
