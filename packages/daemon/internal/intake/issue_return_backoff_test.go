package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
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
	run := consumerRun{spec: spec, pool: testpg.ForProject(migratedPool(t)), names: &issueNames{}, remade: &remadeFailures{}, warned: &issueWarnings{}, progress: &consumerProgress{}}
	first := newDelivery(t, dispatchConsumerName(spec.Project), envelope.Topic, example, 1, spec.Clock.Now())
	returned := deliverUntilReconciled(t, &spec, first, func(delivery *fakeDelivery) {
		consumers := Consumers{spec: spec}
		run.spec = spec
		if !consumers.handoffIssue(t.Context(), delivery, &delivery.metadata, run) {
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

func TestARefusedIssueKeepsTheWarningOfItsNextReconcileError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, refused, failed string
		deliver               func(t *testing.T, run consumerRun, delivery *fakeDelivery)
		first                 func(t *testing.T, spec ConsumerSpec) *fakeDelivery
	}{
		{
			name:    "a Dispatch notification",
			refused: "the reconcile queue took no more work for the issue, so the notification is returned for retry",
			failed:  "could not settle the notification",
			first: func(t *testing.T, spec ConsumerSpec) *fakeDelivery {
				example := dependencyWakeExample(t)
				var envelope envoyEnvelope
				if err := json.Unmarshal(example, &envelope); err != nil {
					t.Fatal(err)
				}
				return newDelivery(t, dispatchConsumerName(spec.Project), envelope.Topic, example, 1, spec.Clock.Now())
			},
			deliver: func(t *testing.T, run consumerRun, delivery *fakeDelivery) {
				consumers := Consumers{spec: run.spec}
				if !consumers.handoffIssue(t.Context(), delivery, &delivery.metadata, run) {
					t.Fatal("the issue receiver passed over the event")
				}
			},
		},
		{
			name:    "a retained event",
			refused: "the reconcile queue took no more work for the issue, so the retained event is returned for retry",
			failed:  "could not reconcile the issue affected by a retained event",
			first: func(t *testing.T, spec ConsumerSpec) *fakeDelivery {
				return newDelivery(t, "legion-tt-wakes", legionWakeSubject, nil, 1, spec.Clock.Now())
			},
			deliver: func(t *testing.T, run consumerRun, delivery *fakeDelivery) {
				wake := ListenerWake{Kind: ListenerWakeRole, Role: "legion-tt-tt-1-implementer", Kept: true, At: run.spec.Clock.Now()}
				run.acknowledgeTaskSource(t.Context(), delivery, &delivery.metadata, decodedMessage{Fact: wake}, run.position(&delivery.metadata, false))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logs := &lockedBuffer{}
			run := consumerRun{spec: returnSpec(t, logs), names: &issueNames{}, remade: &remadeFailures{}, warned: &issueWarnings{}}
			first := tc.first(t, run.spec)
			for n := uint64(1); n <= 4; n++ {
				run.spec.HandoffIssue = func(_ context.Context, _ IssueHint, complete func(error)) bool {
					if n <= 2 {
						return false
					}
					complete(errPodNotReady)
					return true
				}
				delivery := first.deliveredAgain(n)
				tc.deliver(t, run, delivery)
				if acks, terms, naks := delivery.asked(); acks != 0 || terms != 0 || len(naks) != 1 {
					t.Fatalf("delivery %d of TT-1's %s: %d acks, %d terms, returns %v; want one return", n, tc.name, acks, terms, naks)
				}
			}
			if refused := warnings(logs, tc.refused); len(refused) != 1 || !strings.Contains(refused[0], " delivered=1 ") {
				t.Errorf("two refusals of TT-1 within a minute warned %q, want one warning, at the first delivery:\n%s", refused, logs)
			}
			if failed := warnings(logs, tc.failed); len(failed) != 1 || !strings.Contains(failed[0], " delivered=3 ") {
				t.Errorf("two reconcile errors of TT-1 after its refusals, within a minute, warned %q, want one warning, at the first error:\n%s", failed, logs)
			}
		})
	}
}

// TestANotificationWhoseEventDispatchDoesNotStoreIsDroppedOnce checks that a missing event is the
// only failure before the intake acknowledges the notification. An old unconfirmed event is checked
// by ID. Young notifications, stored events, failed reads and independent failures are retried.
func TestANotificationWhoseEventDispatchDoesNotStoreIsDroppedOnce(t *testing.T) {
	t.Parallel()
	pair := readBackPair(t, "issue-updated")
	errBehind := errors.New("workflow is behind the notification")
	errUnavailable := errors.New("Dispatch answered 503 to the read of the event")
	errClose := errors.New("could not read the committed close")
	notStored := func(hint IssueHint) *DispatchEventNotStoredError {
		return &DispatchEventNotStoredError{Issue: hint.Issue, Event: hint.Event, Revision: hint.Revision}
	}
	unconfirmed := func(hint IssueHint) error {
		return &DispatchEventUnconfirmedError{Issue: hint.Issue, Event: hint.Event, Revision: hint.Revision, Err: errBehind}
	}
	stores := func(hint IssueHint) (json.RawMessage, bool, error) {
		raw, err := json.Marshal(dispatch.Event{ID: hint.Event, Seq: hint.Revision, Type: hint.Kind, IssueKey: hint.Issue})
		return raw, true, err
	}
	for _, tc := range []struct {
		name    string
		answer  func(IssueHint) error
		read    func(IssueHint) (json.RawMessage, bool, error)
		age     time.Duration
		dropped bool
		reads   int
	}{
		{name: "the worker answers that Dispatch does not store the event", dropped: true, answer: func(hint IssueHint) error {
			return notStored(hint)
		}},
		{name: "the missing event is the only wrapped failure", dropped: true, answer: func(hint IssueHint) error {
			return fmt.Errorf("reconcile the issue: %w", errors.Join(notStored(hint), nil))
		}},
		{name: "the event is missing and reading the close fails", answer: func(hint IssueHint) error {
			return errors.Join(notStored(hint), errClose)
		}},
		{name: "reading the close fails and the event is missing", answer: func(hint IssueHint) error {
			return errors.Join(errClose, notStored(hint))
		}},
		{name: "an old unconfirmed notification with an independent failure", age: time.Minute,
			answer: func(hint IssueHint) error { return errors.Join(unconfirmed(hint), errClose) },
			read:   func(IssueHint) (json.RawMessage, bool, error) { return nil, false, nil }},
		{name: "an old unconfirmed notification whose event Dispatch does not store", answer: unconfirmed, age: time.Minute, dropped: true, reads: 1,
			read: func(IssueHint) (json.RawMessage, bool, error) { return nil, false, nil }},
		{name: "an old unconfirmed notification whose event Dispatch stores", answer: unconfirmed, age: time.Minute, reads: 1, read: stores},
		{name: "an old unconfirmed notification whose read fails", answer: unconfirmed, age: time.Minute, reads: 1,
			read: func(IssueHint) (json.RawMessage, bool, error) { return nil, false, errUnavailable }},
		{name: "a young unconfirmed notification", answer: unconfirmed, read: stores},
		{name: "the worker's read of the event fails", answer: func(IssueHint) error { return errUnavailable }, age: time.Minute},
		{name: "the worker answers about another notification's event", age: time.Minute, answer: func(hint IssueHint) error {
			return &DispatchEventNotStoredError{Issue: hint.Issue, Event: hint.Event + 1, Revision: hint.Revision + 1}
		}},
		{name: "the worker answers about a different issue", answer: func(hint IssueHint) error {
			return &DispatchEventNotStoredError{Issue: "ACME-2", Event: hint.Event, Revision: hint.Revision}
		}},
		{name: "the worker answers about a different event ID", answer: func(hint IssueHint) error {
			return &DispatchEventNotStoredError{Issue: hint.Issue, Event: hint.Event + 1, Revision: hint.Revision}
		}},
		{name: "the worker answers about a different revision", answer: func(hint IssueHint) error {
			return &DispatchEventNotStoredError{Issue: hint.Issue, Event: hint.Event, Revision: hint.Revision + 1}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logs := &lockedBuffer{}
			spec := returnSpec(t, logs)
			spec.Project = "ACME"
			var offered []IssueHint
			spec.HandoffIssue = func(_ context.Context, hint IssueHint, complete func(error)) bool {
				offered = append(offered, hint)
				complete(tc.answer(hint))
				return true
			}
			var reads int
			spec.ReadDispatchEvent = func(_ context.Context, issue string, id int64) (json.RawMessage, bool, error) {
				reads++
				if tc.read == nil || len(offered) != 1 || issue != offered[0].Issue || id != offered[0].Event {
					t.Errorf("the intake read event %d of %s; want no read but of the notification's event", id, issue)
					return nil, false, errUnavailable
				}
				return tc.read(offered[0])
			}
			run := consumerRun{spec: spec, pool: testpg.ForProject(migratedPool(t)), names: &issueNames{}, remade: &remadeFailures{}, warned: &issueWarnings{}}
			delivery := newDelivery(t, dispatchConsumerName(spec.Project), pair.subject, pair.envelope, 1, spec.Clock.Now().Add(-tc.age))
			consumers := Consumers{spec: spec}
			if !consumers.handoffIssue(t.Context(), delivery, &delivery.metadata, run) || len(offered) != 1 {
				t.Fatalf("the issue receiver passed over the notification; offered %v", offered)
			}
			if hint := offered[0]; hint.Issue != pair.key || hint.Event != pair.id || hint.Revision != pair.seq {
				t.Fatalf("the issue worker received %+v; want %s event %d at revision %d", hint, pair.key, pair.id, pair.seq)
			}
			if reads != tc.reads {
				t.Fatalf("the intake read the notification's event %d times; want %d", reads, tc.reads)
			}
			acks, terms, naks := delivery.asked()
			dropLines := warnings(logs, DispatchEventNotStoredLine)
			if !tc.dropped {
				if acks != 0 || terms != 0 || len(naks) != 1 || len(dropLines) != 0 {
					t.Fatalf("a notification the worker could not settle: %d acks, %d terms, returns %v, drop lines %q; want one return and no drop",
						acks, terms, naks, dropLines)
				}
				return
			}
			if acks != 1 || terms != 0 || len(naks) != 0 {
				t.Fatalf("a notification whose event Dispatch does not store: %d acks, %d terms, returns %v; want it acknowledged once", acks, terms, naks)
			}
			if len(dropLines) != 1 || !strings.Contains(dropLines[0], "event_id="+DispatchEventID(offered[0].Event)) ||
				!strings.Contains(dropLines[0], "subject="+pair.subject) {
				t.Fatalf("the drop lines = %q; want one naming event_id %s and subject %s", dropLines, DispatchEventID(offered[0].Event), pair.subject)
			}
		})
	}
}
