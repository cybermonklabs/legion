//go:build envoy_observation_test

package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// asideInfo and asideAnswer are the request and the answer each answer of these tests counts.
const asideInfo = "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"

var asideAnswer = []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response"}`)

// settledOutcomes installs the observation hook, for the test's span, and returns a read of the
// api-operation-settled events of bank so far, each as its caller, its epoch and its answer's
// epoch.
func settledOutcomes(t *testing.T, bank *JetStreamAPIBank) func() []string {
	var mu sync.Mutex
	var settled []string
	SetAPIObservation(func(event APIObservation) {
		if event.Bank != bank || event.Boundary != "api-operation-settled" {
			return
		}
		answered := "none"
		if event.AnsweredEpoch != nil {
			answered = fmt.Sprint(*event.AnsweredEpoch)
		}
		mu.Lock()
		settled = append(settled, fmt.Sprintf("%s: epoch %d, answered epoch %s", event.Caller, event.Epoch, answered))
		mu.Unlock()
	})
	t.Cleanup(func() { SetAPIObservation(nil) })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(settled)
	}
}

// requireSettled fails t unless the outcomes settled are want, in order.
func requireSettled(t *testing.T, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("the outcomes settled as\n\t%s\nwant\n\t%s", strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
}

// An outcome that a call running aside counts after its operation gave up on the call and counted
// its own outcome links no answer, and leaves the answer kept under the operation's goroutine to
// that goroutine's next operation. The test's goroutine runs an operation through boundedBeside,
// whose call counts the operation's answer, ends its ctx and is held, so boundedBeside gives up on
// it. The operation counts its outcome, a cut is copied, the goroutine's next operation counts its
// answer, and a second cut is copied. The call, released, then counts a late answer and its own
// outcome, as KeptRoleForLaneSubjectsBy's call does, and the next operation counts its outcome
// last: its outcome reports its own answer, counted after the first cut.
func TestAnOutcomeCountedAsideAfterItsOperationSettledLinksNoAnswer(t *testing.T) {
	// Not parallel: it installs the observation hook, which every bank of the process reports to
	// (SetAPIObservation).
	bank := NewJetStreamAPIBank(metrics.NewProcessIdentity())
	settled := settledOutcomes(t, bank)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	held, counted := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	_, answered, err := boundedBeside(ctx, discardLog, func() connWatch { return connWatch{} }, func() (int, error) {
		bank.SDKAnswer(asideInfo, asideAnswer, nil)
		cancel()
		<-held
		bank.SDKAnswer(asideInfo, asideAnswer, nil)
		value, err := countedOperation(bank, CallerStreamSubjects, 7, nil)
		close(counted)
		return value, err
	})
	if answered || !errors.Is(err, context.Canceled) {
		t.Fatalf("boundedBeside answered %t, %v; want it to give up on the held call with ctx's error", answered, err)
	}
	bank.OperationReturnedError(CallerKeptLane, OperationAPI)
	bank.cut()
	bank.SDKAnswer(asideInfo, asideAnswer, nil)
	bank.cut()
	release()
	testwait.Receive(t, "the call aside to count its outcome", counted)
	bank.OperationSucceeded(CallerStoredRead, OperationAPI)

	// The operation's answer, counted aside before it gave up, is its own; the late outcome links
	// none; the next operation's outcome links its answer, counted after the first cut.
	requireSettled(t, settled(), []string{
		"kept_lane: epoch 0, answered epoch 0",
		"stream_subjects: epoch 2, answered epoch none",
		"stored_read: epoch 2, answered epoch 1",
	})
}

// What a call running aside counts after its waiter returned is no operation's, though the
// waiter's goroutine counted no outcome for that call: the call counts its own, as
// KeptRoleForLaneSubjectsBy's does. The test's goroutine waits for a call through Bounded, and the
// call ends Bounded's ctx and is held, so Bounded gives up on it and returns. A cut is copied, the
// goroutine's next operation counts its answer, and a second cut is copied. The call, released,
// then counts a late answer and its outcome, and the next operation counts its outcome last: the
// late answer is kept nowhere, so the late outcome links none and the next operation's outcome
// links its own answer, counted after the first cut.
func TestWhatACallCountsAfterItsWaiterReturnedIsLinkedToNothing(t *testing.T) {
	// Not parallel: it installs the observation hook, which every bank of the process reports to
	// (SetAPIObservation).
	bank := NewJetStreamAPIBank(metrics.NewProcessIdentity())
	settled := settledOutcomes(t, bank)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	held, counted := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	_, answered, err := Bounded(ctx, nil, func() (int, error) {
		cancel()
		<-held
		bank.SDKAnswer(asideInfo, asideAnswer, nil)
		value, err := countedOperation(bank, CallerStreamSubjects, 7, nil)
		close(counted)
		return value, err
	})
	if answered || !errors.Is(err, context.Canceled) {
		t.Fatalf("Bounded answered %t, %v; want it to give up on the held call with ctx's error", answered, err)
	}
	bank.cut()
	bank.SDKAnswer(asideInfo, asideAnswer, nil)
	bank.cut()
	release()
	testwait.Receive(t, "the call aside to count its outcome", counted)
	bank.OperationSucceeded(CallerStoredRead, OperationAPI)

	requireSettled(t, settled(), []string{
		"stream_subjects: epoch 2, answered epoch none",
		"stored_read: epoch 2, answered epoch 1",
	})
}

// A call that runs a call of its own aside stays its operation's once that inner call returns, and
// what the inner call counted while it was waited for stays linked. The test's goroutine waits for
// a call through Bounded; the call waits through Bounded for an inner call, which counts an answer
// and returns. The call then sees a cut copied, counts its outcome, as KeptRoleForLaneSubjectsBy's
// call does, and counts an answer, and the test's goroutine counts the operation's outcome once
// Bounded returns: the call's outcome links the inner call's answer, from before the cut, and the
// operation's outcome links the call's answer, from after it.
func TestACallStaysItsOperationsAfterACallItRanAsideReturns(t *testing.T) {
	// Not parallel: it installs the observation hook, which every bank of the process reports to
	// (SetAPIObservation).
	bank := NewJetStreamAPIBank(metrics.NewProcessIdentity())
	settled := settledOutcomes(t, bank)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	_, answered, err := Bounded(ctx, nil, func() (int, error) {
		_, innerAnswered, err := Bounded(ctx, nil, func() (int, error) {
			bank.SDKAnswer(asideInfo, asideAnswer, nil)
			return 7, nil
		})
		if !innerAnswered || err != nil {
			return 0, fmt.Errorf("the inner Bounded answered %t, %v; want its call's answer", innerAnswered, err)
		}
		bank.cut()
		value, err := countedOperation(bank, CallerStreamSubjects, 7, nil)
		bank.SDKAnswer(asideInfo, asideAnswer, nil)
		return value, err
	})
	if !answered || err != nil {
		t.Fatalf("Bounded answered %t, %v; want its call's answer", answered, err)
	}
	bank.OperationSucceeded(CallerStoredRead, OperationAPI)

	requireSettled(t, settled(), []string{
		"stream_subjects: epoch 1, answered epoch 0",
		"stored_read: epoch 1, answered epoch 1",
	})
}

func TestACutPromisesEveryEarlierCountReportWithoutWaitingForItsPublication(t *testing.T) {
	// Not parallel: SetAPIObservation replaces the hook used by every bank in the process.
	bank := NewJetStreamAPIBank(metrics.NewProcessIdentity())
	attemptEntered, releaseAttempt := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseAttempt) })
	t.Cleanup(release)
	reports := make(chan APIObservation, 8)
	SetAPIObservation(func(event APIObservation) {
		if event.Bank != bank {
			return
		}
		switch event.Boundary {
		case "api-attempt-recorded":
			close(attemptEntered)
			<-releaseAttempt
			// A held report may reenter the bank after its cut has overtaken publication.
			bank.cut()
			reports <- event
		case "api-cut-copied", "api-answer-accounted", "api-raw-refusal-accounted", "api-operation-settled":
			reports <- event
		}
	})
	t.Cleanup(func() { SetAPIObservation(nil) })
	done := make(chan struct{})
	go func() {
		defer close(done)
		bank.SDKAttempt(asideInfo)
	}()
	testwait.Receive(t, "the counted attempt's publication to be held", attemptEntered)
	bank.cut()
	cut := testwait.Receive(t, "the cut to overtake the held report", reports)
	if cut.Boundary != "api-cut-copied" || cut.Epoch != 1 || cut.ReportCount != 1 {
		t.Fatalf("the overtaking cut reports %+v, want epoch 1 promising report 1", cut)
	}
	release()
	reentrant := testwait.Receive(t, "the report callback's reentrant cut", reports)
	attempt := testwait.Receive(t, "the delayed attempt's report", reports)
	testwait.Receive(t, "the attempt callback to return", done)
	if reentrant.Boundary != "api-cut-copied" || reentrant.ReportCount != 1 ||
		attempt.Boundary != "api-attempt-recorded" || attempt.Epoch != 0 || attempt.ReportCount != 1 {
		t.Fatalf("reentrant cut %+v and delayed attempt %+v do not preserve the cut's promised report", reentrant, attempt)
	}
	bank.SDKAnswer(asideInfo, asideAnswer, nil)
	bank.OperationSucceeded(CallerStreamSubjects, OperationAPI)
	answer := testwait.Receive(t, "the answer report", reports)
	outcome := testwait.Receive(t, "the outcome report", reports)
	bank.cut()
	last := testwait.Receive(t, "the final cut's report watermark", reports)
	if answer.ReportCount != 2 || outcome.ReportCount != 3 || last.ReportCount != 3 || last.Epoch != 3 {
		t.Fatalf("answer %+v, outcome %+v, final cut %+v: want serials 2, 3 and watermark 3", answer, outcome, last)
	}
}
