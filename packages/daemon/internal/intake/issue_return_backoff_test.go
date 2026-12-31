package intake

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// A reconcile that fails until a launch's pod is ready, as it did for some minutes on staging.
const returnedFailures = 8

var errPodNotReady = errors.New("the task's launch waits for its pod")

var returnedDelays = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second,
	16 * time.Second, 30 * time.Second, 30 * time.Second, 30 * time.Second}

func returnSpec(t *testing.T, logs *lockedBuffer) ConsumerSpec {
	t.Helper()
	spec := consumerSpec(logs)
	spec.Project, spec.NakDelay = "TT", time.Second
	spec.HandoffIssue = func(_ context.Context, _ IssueHint, complete func(error)) bool {
		complete(errPodNotReady)
		return true
	}
	spec, err := normalizedSpec(spec)
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

// deliverUntilReconciled delivers first again until the reconcile succeeds on the delivery after
// returnedFailures, and gives the delays each returned delivery asked for.
func deliverUntilReconciled(t *testing.T, spec *ConsumerSpec, first *fakeDelivery, deliver func(*fakeDelivery)) []time.Duration {
	t.Helper()
	var returned []time.Duration
	for n := uint64(1); n <= returnedFailures+1; n++ {
		if n == returnedFailures+1 {
			spec.HandoffIssue = func(_ context.Context, _ IssueHint, complete func(error)) bool {
				complete(nil)
				return true
			}
		}
		delivery := first.deliveredAgain(n)
		deliver(delivery)
		acks, terms, naks := delivery.asked()
		switch {
		case n <= returnedFailures && (acks != 0 || terms != 0 || len(naks) != 1):
			t.Fatalf("delivery %d of an event whose reconcile failed: %d acks, %d terms, returns %v; want one return", n, acks, terms, naks)
		case n <= returnedFailures:
			returned = append(returned, naks[0])
		case acks != 1 || terms != 0 || len(naks) != 0:
			t.Fatalf("delivery %d of an event whose reconcile succeeded: %d acks, %d terms, returns %v; want it acknowledged", n, acks, terms, naks)
		}
	}
	return returned
}

// warnings gives the WARN lines that hold line.
func warnings(logs *lockedBuffer, line string) []string {
	var warned []string
	for logged := range strings.Lines(logs.String()) {
		if strings.Contains(logged, "level=WARN") && strings.Contains(logged, line) {
			warned = append(warned, logged)
		}
	}
	return warned
}

func warnedOnceAtFirstFailure(t *testing.T, logs *lockedBuffer, line string) {
	t.Helper()
	if warned := warnings(logs, line); len(warned) != 1 || !strings.Contains(warned[0], " delivered=1 ") {
		t.Fatalf("the issue's %d failed reconciles within a minute warned %d times, want once, at the first delivery:\n%s", returnedFailures, len(warned), logs)
	}
}

func TestADispatchEventWhoseIssueKeepsFailingComesBackLaterEachTimeAndSettlesOnceItReconciles(t *testing.T) {
	t.Parallel()
	logs := &lockedBuffer{}
	spec := returnSpec(t, logs)
	example := dependencyWakeExample(t)
	var envelope envoyEnvelope
	if err := json.Unmarshal(example, &envelope); err != nil {
		t.Fatal(err)
	}
	run := consumerRun{spec: spec, pool: testpg.ForProject(migratedPool(t)), names: &issueNames{}, remade: &remadeFailures{}, warned: &issueWarnings{}}
	first := newDelivery(t, dispatchConsumerName(spec.Project), envelope.Topic, example, 1, spec.Clock.Now())
	returned := deliverUntilReconciled(t, &spec, first, func(delivery *fakeDelivery) {
		consumers := Consumers{spec: spec}
		run.spec = spec
		if !consumers.handoffIssue(t.Context(), delivery, &delivery.metadata, run, &consumerProgress{}) {
			t.Fatal("the issue receiver passed over the event")
		}
	})
	if !slices.Equal(returned, returnedDelays) {
		t.Fatalf("the event came back after %v, want %v", returned, returnedDelays)
	}
	warnedOnceAtFirstFailure(t, logs, "could not settle the notification")
}

func TestARetainedEventWhoseIssueKeepsFailingComesBackLaterEachTimeAndSettlesOnceItReconciles(t *testing.T) {
	t.Parallel()
	logs := &lockedBuffer{}
	spec := returnSpec(t, logs)
	run := consumerRun{spec: spec, names: &issueNames{}, remade: &remadeFailures{}, warned: &issueWarnings{}}
	wake := ListenerWake{Kind: ListenerWakeRole, Role: "legion-tt-tt-1-implementer", Kept: true, At: spec.Clock.Now()}
	first := newDelivery(t, "legion-tt-wakes", legionWakeSubject, nil, 1, spec.Clock.Now())
	returned := deliverUntilReconciled(t, &spec, first, func(delivery *fakeDelivery) {
		run.spec = spec
		run.acknowledgeTaskSource(t.Context(), delivery, &delivery.metadata, decodedMessage{Fact: wake}, run.position(&delivery.metadata, false))
	})
	if !slices.Equal(returned, returnedDelays) {
		t.Fatalf("the event came back after %v, want %v", returned, returnedDelays)
	}
	warnedOnceAtFirstFailure(t, logs, "could not reconcile the issue affected by a retained event")
}
