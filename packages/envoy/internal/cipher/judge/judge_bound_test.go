// Every read of Dispatch a run makes before the ask (the issue read's four GETs) is under the one
// bound of its Dispatch phase (dispatchPhase), and the ask read has a dispatchBound of its own. The
// policy and project checks read the held answer's facts, which cipherd read under its own bound,
// so they read nothing of Dispatch here. The run's verdict is posted on a context of its own, so
// neither a slow Dispatch nor the run's own deadline can leave a run that asked the model without
// its verdict.
package judge

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/logtest"
)

// boundTransport records, for each HTTP request the judge's Dispatch client sends, the deadline
// its context carried, zero for none.
type boundTransport struct {
	inner     http.RoundTripper
	mu        sync.Mutex
	deadlines []time.Time
}

func (b *boundTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	deadline, _ := r.Context().Deadline()
	b.mu.Lock()
	b.deadlines = append(b.deadlines, deadline)
	b.mu.Unlock()
	return b.inner.RoundTrip(r)
}

func (b *boundTransport) calls() []time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]time.Time(nil), b.deadlines...)
}

// TestEveryDispatchReadOfARunIsUnderTheOneBound is the judge's half of the class test whose
// machine half is requests' TestNoDispatchReadOnTheJudgesPathSkipsItsBound: every one of the
// issue read's GETs runs under dispatchPhase, the one bound the run's arithmetic gives its
// Dispatch phase, and none on the run's own 35-second context. A run that made no GET is a failure
// too: a list without them cannot say whether they are bounded. It runs on the wall clock, as a
// Runner with no Options.Clock makes its phase, so it also holds that phase's length: each GET's
// deadline falls dispatchBound after a moment inside the run, and a judge that cut the phase short
// fails here. The policy and project checks, which read Dispatch in-process, read the held answer's
// facts now: cipherd reads them under the same bound at the answer (requests.Machine.JudgeHeld).
func TestEveryDispatchReadOfARunIsUnderTheOneBound(t *testing.T) {
	dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
	opts := testOptions(t, dispatch, model, broker)
	transport := &boundTransport{inner: opts.Dispatch.HTTP.Transport}
	client := *opts.Dispatch.HTTP
	client.Transport = transport
	opts.Dispatch.HTTP = &client
	request := broker.request(pending())
	before := time.Now()
	New(t.Context(), opts).consider(t.Context(), request)
	after := time.Now()

	if granted, _ := broker.rows(); len(granted) != 1 {
		t.Fatalf("the run posted %d grants; want 1, so every read was made", len(granted))
	}
	gets := transport.calls()
	if len(gets) != 4 {
		t.Errorf("the issue check sent %d requests; want its 4 GETs: the issue, its spec, its plan and its asks", len(gets))
	}
	for i, deadline := range gets {
		if deadline.IsZero() || deadline.Before(before.Add(dispatchBound)) || deadline.After(after.Add(dispatchBound)) {
			t.Errorf("the issue check's GET %d carried the deadline %s, %s after the run began (the run took %s); want dispatchBound, %s, after a moment inside the run", i+1, deadline, deadline.Sub(before), after.Sub(before), dispatchBound)
		}
	}
}

// TestTheJudgedRowIsWrittenOnAContextOfItsOwn: a verdict whose post outlasts the run's time still
// lands. Here the run has 500 ms left and the post takes 800 ms, so a post on the run's context
// would be cut at 500 ms and nothing would land; the verdict is posted on a context of its own,
// which the run's deadline does not cancel, with rowReserve to land in.
func TestTheJudgedRowIsWrittenOnAContextOfItsOwn(t *testing.T) {
	t.Parallel()
	dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
	broker.postTakes = 800 * time.Millisecond
	runner := New(t.Context(), testOptions(t, dispatch, model, broker))
	request := broker.request(pending())
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	runner.write(ctx, request, grantRow())

	if granted, _ := broker.rows(); len(granted) != 1 {
		t.Fatalf("the run posted %d grants; want the grant, landed on a context of its own", len(granted))
	}
}

// TestADispatchFailureAtTheApprovalIsNoRefusal: cipherd's approval of the judge's grant reads
// Dispatch before its transaction (whether the request is still the judge's, what kind of member
// the session's person is), and a read that fails there hands the request to its person, which
// cipherd answers 200, handed to the person, with a row saying why (requests' CommitVerdict). The
// judge logs that answer at INFO as the verdict cipherd wrote, and never as an ERROR or a refusal.
// (In-process, the judge classed the approval's own error; that error is cipherd's now, and the
// judge reads only its answer.)
func TestADispatchFailureAtTheApprovalIsNoRefusal(t *testing.T) {
	var records logtest.Recorder
	logtest.SetDefault(t, &records)
	dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
	broker.answer = requests.JudgedHandedOver
	runner := New(t.Context(), testOptions(t, dispatch, model, broker))
	request := broker.request(pending())
	runner.write(t.Context(), request, grantRow())
	var found bool
	for _, r := range records.Records() {
		if r.Level >= slog.LevelError || strings.Contains(r.Message, "refused") {
			t.Errorf("the run wrote the line %q at %v; want no ERROR and no refusal: the approval was handed over", r.Message, r.Level)
		}
		var handedOver bool
		r.Attrs(func(a slog.Attr) bool {
			handedOver = handedOver || (a.Key == "handed_over" && a.Value.Bool())
			return true
		})
		if r.Level == slog.LevelInfo && strings.Contains(r.Message, "wrote a verdict") && handedOver {
			found = true
		}
	}
	if !found {
		t.Errorf("the run wrote no INFO verdict line saying the request was handed over; want one")
	}
}
