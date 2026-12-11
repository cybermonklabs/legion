// key_refusal_runner_test.go runs the key refusal table's rows through the judge runner's finish:
// judge.Runner.Consider on a request whose every key is granted, which asks no model and finishes
// the request with the machine's FinalizeKeyRequest. It is an external test package, since the
// judge package imports requests; the rows are key_refusal_paths_test.go's.
package requests_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/judge"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/testwait"
)

// observedRequests is the machine a runner reads and writes through, handing over each read of
// the request and each final grant the runner makes, so a test knows when a run has finished:
// Consider returns at once, and a run that leaves the request pending writes nothing a test could
// wait for. Every call is the machine's own.
type observedRequests struct {
	*requests.Machine
	reads  chan observedRead
	finals chan observedFinal
}

// observedRead is one ReadKeyRequest answer the runner got.
type observedRead struct {
	state requests.KeyRequestState
	err   error
}

// observedFinal is one FinalizeKeyRequest answer the runner got.
type observedFinal struct {
	decision requests.KeyDecision
	err      error
}

func (o observedRequests) ReadKeyRequest(ctx context.Context, recordID string) (requests.KeyRequestState, error) {
	s, err := o.Machine.ReadKeyRequest(ctx, recordID)
	o.reads <- observedRead{s, err}
	return s, err
}

func (o observedRequests) FinalizeKeyRequest(ctx context.Context, recordID string) (requests.KeyDecision, error) {
	d, err := o.Machine.FinalizeKeyRequest(ctx, recordID)
	o.finals <- observedFinal{d, err}
	return d, err
}

// TestAKeyRefusalThatEndsWinsAtTheJudgeRunnersFinish: each row of the key refusal table at the
// judge runner's finish (judge.Runner.Consider), as TestAKeyRefusalThatEndsWinsAtTheFinalGrantReleaseAndReuse
// runs it at the sweep: a cause that ends denies the request with its exact detail and undoing it
// grants nothing, and a cause that pauses leaves it pending until the run after it is undone.
// Each run is one Consider of the request the machine handed its judge, waited for through the
// runner's own reads: a run that finds the request pending and held by the judge reads it again
// and finishes it; a run that finds it settled stops there.
func TestAKeyRefusalThatEndsWinsAtTheJudgeRunnersFinish(t *testing.T) {
	t.Parallel()
	requests.RunKeyRefusalRowsAtTheRunnersFinish(t, func(t *testing.T, m *requests.Machine, work requests.PendingRequest) (requests.KeyDecision, bool, error) {
		t.Helper()
		observed := observedRequests{Machine: m, reads: make(chan observedRead, 2), finals: make(chan observedFinal, 1)}
		judge.New(t.Context(), judge.Options{Policy: m.Policy, Requests: observed}).Consider(work)
		first := testwait.Receive(t, "the run's read of the request", observed.reads)
		if first.err != nil {
			t.Fatalf("the run's read of record %s: %v", work.RecordID, first.err)
		}
		if first.state.State != "pending" {
			return requests.KeyDecision{}, false, nil
		}
		if first.state.Expired || !first.state.JudgeHeld {
			t.Fatalf("record %s is pending but not held by the judge, so no run finishes it: %+v", work.RecordID, first.state)
		}
		again := testwait.Receive(t, "the finish's read of the request", observed.reads)
		if again.err != nil || again.state.State != "pending" || again.state.Expired {
			t.Fatalf("the finish's read of record %s = %+v, %v; want it still pending", work.RecordID, again.state, again.err)
		}
		final := testwait.Receive(t, "the run's final grant", observed.finals)
		return final.decision, true, final.err
	})
}
