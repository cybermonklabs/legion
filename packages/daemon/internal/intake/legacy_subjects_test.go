package intake

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The two forms of an issue event's name (dispatch://INFRA-3862): the old form names the issue's
// key alone, notifications.dispatch.issue.<KEY>.<type>, and the new one the key's project first,
// notifications.dispatch.issue.<PROJECT>.<KEY>.<type>. The daemon reads both before any producer
// moves to the new one, since a daemon that read only the old one would take every renamed event
// for another project's and acknowledge it with no fact.

func projectFormIssueCreatedEnvelope(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/dispatch/issue-created-project-form.json")
	if err != nil {
		t.Fatalf("read the issue.created envelope named in the new form: %v", err)
	}
	return data
}

// An issue event named in the new form decodes to the very fact the same event named in the old
// form does, and only the old form is reported as such (decodedMessage.LegacyName).
func TestAnIssueEventDecodesToOneFactInEitherFormOfItsName(t *testing.T) {
	t.Parallel()
	old, err := decodeMessage("notifications.dispatch.issue.CAPTURE-4.issue.created", "CAPTURE", capturedRepositories, nil, capturedIssueCreatedEnvelope(t), nil)
	if err != nil {
		t.Fatalf("decode the old form: %v", err)
	}
	current, err := decodeMessage("notifications.dispatch.issue.CAPTURE.CAPTURE-4.issue.created", "CAPTURE", capturedRepositories, nil, projectFormIssueCreatedEnvelope(t), nil)
	if err != nil {
		t.Fatalf("decode the new form: %v, want the fact the old form decodes to", err)
	}
	if current.Fact == nil {
		t.Fatal("the new form decoded to no fact, as another project's event would")
	}
	if !reflect.DeepEqual(current.Fact, old.Fact) || current.EventID != old.EventID {
		t.Fatalf("the new form's fact = %#v (%s), want the old form's %#v (%s)", current.Fact, current.EventID, old.Fact, old.EventID)
	}
	if !old.LegacyName || current.LegacyName {
		t.Fatalf("old form reported legacy %v and new form %v, want true and false", old.LegacyName, current.LegacyName)
	}
}

// Another project's issue event is no fact in either form, as it always was in the old one: the
// stream carries every project's events and this daemon acts on its own.
func TestAnotherProjectsIssueEventIsNoFactInEitherForm(t *testing.T) {
	t.Parallel()
	for subject, legacy := range map[string]bool{
		"notifications.dispatch.issue.CAPTURE-4.issue.created":         true,
		"notifications.dispatch.issue.CAPTURE.CAPTURE-4.issue.created": false,
	} {
		decoded, err := decodeMessage(subject, "LEGION", capturedRepositories, nil, capturedIssueCreatedEnvelope(t), nil)
		if err != nil || decoded.Fact != nil || decoded.LegacyName != legacy {
			t.Errorf("decode %s for LEGION = %#v legacy %v, %v; want no fact, legacy %v, no error", subject, decoded.Fact, decoded.LegacyName, err, legacy)
		}
	}
}

// A name of the issue family that carries its key in neither form is poison
// (errIssueNameInNeitherForm), never another project's event acknowledged with no fact: a daemon
// that acknowledged a name it could not read would stop working its project in silence.
func TestAnIssueNameInNeitherFormIsPoison(t *testing.T) {
	t.Parallel()
	for _, subject := range []string{
		"notifications.dispatch.issue.CAPTURE.issue.created",
		"notifications.dispatch.issue.LEGION.CAPTURE-4.issue.created",
		"notifications.dispatch.issue._.CAPTURE-4.issue.created",
		"notifications.dispatch.issue.capture-4.issue.created",
		"notifications.dispatch.issue.CAPTURE.CAPTURE.CAPTURE-4.issue.created",
		"notifications.dispatch.issue.",
	} {
		decoded, err := decodeMessage(subject, "CAPTURE", capturedRepositories, nil, capturedIssueCreatedEnvelope(t), nil)
		if !errors.Is(err, errIssueNameInNeitherForm) {
			t.Errorf("decode %s = %#v, %v; want poison naming a name in neither form", subject, decoded.Fact, err)
		}
	}
}

// Through the Dispatch durable: an issue event named in the new form is applied; one named in the
// old form is applied too, and logged at INFO with its subject and the running count of old-form
// names the consumer has read, the first at once and then at most one line a minute, since every
// daemon hears every project's events; and one whose name is in neither form is given up as a
// message that does not decode: its give-up line at ERROR names its subject, its stream sequence
// and the running count of such names, one given-up record holds it, and it is terminated. It
// leaves the stream as a give-up does, never acknowledged in silence.
//
// Negative control, run when this was written: make decodeMessage answer a name in neither
// form with no fact and no error, as the merge base did for a key it could not read; the wait for
// the ERROR line times out, the name acknowledged with nothing logged.
func TestTheDispatchDurableReadsBothFormsAndRefusesANameInNeither(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	clock := clocktest.New(time.Date(2026, 11, 16, 3, 0, 0, 0, time.UTC))
	spec.Clock = clock
	stop := startConsume(t, js, spec, pool, writeHandler("applied", nil))
	defer stop()
	dispatch := dispatchConsumerName(spec.Project)
	const oldFormLine = "an issue event named in the old form"

	last := publish(t, js, "notifications.dispatch.issue.CAPTURE.CAPTURE-4.issue.created", projectFormIssueCreatedEnvelope(t))
	assertAcknowledgedThrough(t, stream, dispatch, last)
	if got := writeCount(t, pool); got != 1 {
		t.Fatalf("the new form's event applied %d facts, want 1", got)
	}
	if strings.Contains(logs.String(), oldFormLine) {
		t.Fatalf("the new form was logged as the old one:\n%s", logs)
	}

	last = publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	assertAcknowledgedThrough(t, stream, dispatch, last)
	if got := writeCount(t, pool); got != 2 {
		t.Fatalf("the old form's event applied %d facts in all, want 2", got)
	}
	requireLogLine(t, logs, oldFormLine, "subject=notifications.dispatch.issue.CAPTURE-3.issue.updated", "legacy_count=1")

	// Another project's event in the old form, inside the minute: counted, no second line.
	last = publish(t, js, "notifications.dispatch.issue.LEGION-7.issue.updated", capturedIssueUpdatedEnvelope(t))
	assertAcknowledgedThrough(t, stream, dispatch, last)
	if got := strings.Count(logs.String(), oldFormLine); got != 1 {
		t.Fatalf("%d old-form lines inside one minute, want 1:\n%s", got, logs)
	}
	clock.Advance(time.Minute)
	last = publish(t, js, "notifications.dispatch.issue.LEGION-8.issue.updated", capturedIssueUpdatedEnvelope(t))
	assertAcknowledgedThrough(t, stream, dispatch, last)
	requireLogLine(t, logs, oldFormLine, "subject=notifications.dispatch.issue.LEGION-8.issue.updated", "legacy_count=3")

	neither := publish(t, js, "notifications.dispatch.issue.CAPTURE.issue.updated", capturedIssueUpdatedEnvelope(t))
	testwait.Eventually(t, "the name in neither form given up at ERROR", func() bool {
		return logLine(logs.String(), "level=ERROR", "intake: a message was given up", "subject=notifications.dispatch.issue.CAPTURE.issue.updated") != ""
	})
	requireLogLine(t, logs, "intake: a message was given up", "reason=undecodable", "neither_form_count=1", "stream_seq="+strconv.FormatUint(neither.Sequence, 10))
	if given := waitGivenUp(t, pool, dispatch, neither.Sequence); given.GiveUpReason != record.GiveUpUndecodable {
		t.Fatalf("the record of the name in neither form = %+v, want it given up as undecodable", given)
	}
	if records := intakeRecords(t, pool); len(records) != 1 {
		t.Fatalf("intake_failures holds %d rows, want the one give-up of the name in neither form", len(records))
	}
	assertNoAckPending(t, stream, dispatch)
	if got := writeCount(t, pool); got != 2 {
		t.Fatalf("%d facts applied in all, want 2: a name in neither form applies nothing", got)
	}
}

// Through the Dispatch durable: one issue event published under both forms of its name, as
// Dispatch publishes each one, is prepared once and applied once, and its second copy is
// acknowledged while the test holds the pool's fact gate (store.Pool.FactGate) and the project
// barrier, as a fact applying at that moment holds them. The copy that comes first is handled as
// every event is. The second carries the fact the consumer applied from the first, which the store
// holds as applied, so consumeMessage drops it before handleMessage (consumerRun.appliedCopy).
// The copy is acknowledged without the gate or barrier, and the checkpoint advances separately.
// The duplicate line is written as ApplyFact's duplicate's is. Without that check the copy reaches
// readDispatchFact, which also finds it applied before any preparation but records it through
// recordDuplicate, and recordDuplicate waits for the gate the test holds, so the copy is not
// acknowledged before the test's deadline. The control is an event whose handler leaves it
// unspent, so the store no longer holds it as applied: its second copy, published once the gate
// and the barrier are free, is prepared and applied again, as any delivery of it would be.
func TestTheSecondCopyOfAnAppliedIssueEventTakesNoFactGateOrBarrier(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	raw := migratedPool(t)
	createWrites(t, raw)
	pool := testpg.ForProject(raw).(*store.Pool)
	js, stream := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	// A hang guard, not the subject: a copy delivered again while it is handled is prepared
	// again, which would miscount the row, so the window is testwait.Remaining, and no handling
	// here comes near it.
	spec.AckWait = testwait.Remaining(t)
	var mu sync.Mutex
	prepared := map[string]int{}
	spec.PrepareRepository = func(_ context.Context, issue DispatchIssue) (DispatchIssue, error) {
		mu.Lock()
		defer mu.Unlock()
		prepared[issue.Key]++
		return issue, nil
	}
	preparations := func(key string) int {
		mu.Lock()
		defer mu.Unlock()
		return prepared[key]
	}
	unspent := handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		issue, ok := fact.(DispatchIssue)
		return Result{Unspent: ok && issue.Key == "CAPTURE-3"}, nil
	})
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	stop := runConsumers(t, consumers, writeHandler("applied", nil), unspent)
	defer stop()
	dispatch := dispatchConsumerName(spec.Project)

	first := publish(t, js, "notifications.dispatch.issue.CAPTURE-4.issue.created", capturedIssueCreatedEnvelope(t))
	assertAcknowledgedThrough(t, stream, dispatch, first)
	gate, err := pool.FactGate(ctx, true)
	if err != nil {
		t.Fatalf("take the pool's fact gate: %v", err)
	}
	defer gate()
	locker, err := pool.BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the transaction that holds the project barrier: %v", err)
	}
	defer func() { _ = locker.Rollback(context.Background()) }()
	if err := testpg.TakeExclusive(ctx, locker); err != nil {
		t.Fatalf("take the project barrier: %v", err)
	}
	second := publish(t, js, "notifications.dispatch.issue.CAPTURE.CAPTURE-4.issue.created", projectFormIssueCreatedEnvelope(t))
	assertAcknowledgedThrough(t, stream, dispatch, second)
	if got := preparations("CAPTURE-4"); got != 1 {
		t.Fatalf("CAPTURE-4, published under both forms of its name, was prepared %d times, want once: its second copy carries a fact already applied", got)
	}
	if got := writeCount(t, raw); got != 1 {
		t.Fatalf("CAPTURE-4's two copies applied %d facts, want 1", got)
	}
	requireLogLine(t, logs, droppedDuplicateLine, "subject=notifications.dispatch.issue.CAPTURE.CAPTURE-4.issue.created",
		"stream_seq="+strconv.FormatUint(second.Sequence, 10), "delivered=1")
	// The checkpointer writes the acknowledged prefix outside every fact transaction, so it passes
	// the dropped copy while this test still holds the fact gate and project barrier.
	testwait.Eventually(t, dispatch+"'s checkpoint past the copy it dropped", func() bool {
		var checkpoint int64
		if err := raw.QueryRow(ctx, `select coalesce(max(checkpoint_seq), 0) from intake_epochs where consumer = $1`, dispatch).Scan(&checkpoint); err != nil {
			t.Fatalf("read %s's checkpoint: %v", dispatch, err)
		}
		return checkpoint >= int64(second.Sequence)
	})
	gate()
	if err := locker.Rollback(ctx); err != nil {
		t.Fatalf("release the project barrier: %v", err)
	}

	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	last := publish(t, js, "notifications.dispatch.issue.CAPTURE.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	assertAcknowledgedThrough(t, stream, dispatch, last)
	if got := preparations("CAPTURE-3"); got != 2 {
		t.Fatalf("CAPTURE-3, left unspent by its handler, was prepared %d times, want twice: the store no longer holds its fact as applied", got)
	}
	if got := writeCount(t, raw); got != 3 {
		t.Fatalf("%d facts applied in all, want 3: CAPTURE-4 once and the unspent CAPTURE-3 twice", got)
	}
}

// requireLogLine fails the test unless one line of logs holds every one of terms.
func requireLogLine(t *testing.T, logs *lockedBuffer, terms ...string) {
	t.Helper()
	if logLine(logs.String(), terms...) == "" {
		t.Fatalf("no log line holds %q:\n%s", terms, logs)
	}
}
