package judge

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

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

type judgeBoundTransport func(*http.Request) (*http.Response, error)

func (f judgeBoundTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAJudgeRunKeepsItsThirtyFiveSecondBudgetAndFiveSecondDispatchPhase(t *testing.T) {
	t.Parallel()
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	fake, opts := onFake(t, dispatch, model, machine)
	entered := make(chan context.Context, 1)
	opts.Dispatch.HTTP = &http.Client{Timeout: 10 * time.Second, Transport: judgeBoundTransport(func(r *http.Request) (*http.Response, error) {
		entered <- r.Context()
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	start := fake.Now()
	New(t.Context(), opts).Consider(pending())
	ctx := testwait.Receive(t, "the judge run's held issue read", entered)
	fake.AwaitArmedAt(t, "the judge run's 35-second budget", start.Add(35*time.Second))
	fake.AwaitArmedAt(t, "the judge's five-second Dispatch phase", start.Add(5*time.Second))
	fake.Set(start.Add(5*time.Second - time.Nanosecond))
	if ctx.Err() != nil {
		t.Fatalf("Dispatch read ended before its phase: %v", ctx.Err())
	}
	fake.Set(start.Add(5 * time.Second))
	testwait.Until(t, "the judge to record the ended Dispatch phase", func() (int, bool) {
		applied, logged := machine.rows()
		return len(applied) + len(logged), len(applied)+len(logged) > 0
	})
	if failed := failedCheck(t, theOneRow(t, machine)); failed != checkDispatch || model.asked() != 0 {
		t.Fatalf("failed check=%s model calls=%d; want the phase to end Dispatch before any model call", failed, model.asked())
	}
}
