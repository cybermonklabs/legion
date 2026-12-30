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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func projectFormIssueCreatedEnvelope(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/dispatch/issue-created-project-form.json")
	if err != nil {
		t.Fatalf("read the issue.created envelope named in the new form: %v", err)
	}
	return data
}

func TestAnIssueEventDecodesToOneFactInEitherFormOfItsName(t *testing.T) {
	t.Parallel()
	old, err := decodeMessage("notifications.dispatch.issue.CAPTURE-4.issue.created", "CAPTURE", capturedIssueCreatedEnvelope(t), nil)
	if err != nil {
		t.Fatalf("decode the old form: %v", err)
	}
	current, err := decodeMessage("notifications.dispatch.issue.CAPTURE.CAPTURE-4.issue.created", "CAPTURE", projectFormIssueCreatedEnvelope(t), nil)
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

func TestAPrivateIssueEventIsReadOnlyOnTheSubjectThatNamesItsProjectBeforeItsKey(t *testing.T) {
	t.Parallel()
	const subject = "notifications.dispatch.issue.CAPTURE.CAPTURE-4.issue.created"
	data := projectFormIssueCreatedEnvelope(t)
	public, err := decodeMessage(subject, "CAPTURE", data, nil)
	if err != nil || public.Fact == nil {
		t.Fatalf("decode %s = %#v, %v; want a fact", subject, public.Fact, err)
	}
	private, err := decodeMessage("private.CAPTURE."+subject, "CAPTURE", data, nil)
	if err != nil || !reflect.DeepEqual(private, public) {
		t.Fatalf("decode private.CAPTURE.%s = %#v, %v; want its public form's %#v", subject, private, err, public)
	}
	const withoutProject = "private.CAPTURE.notifications.dispatch.issue.CAPTURE-4.issue.created"
	if decoded, err := decodeMessage(withoutProject, "CAPTURE", data, nil); err == nil {
		t.Fatalf("decode %s = %#v, want it refused", withoutProject, decoded.Fact)
	}
}

func TestAnotherProjectsIssueEventIsNoFactInEitherForm(t *testing.T) {
	t.Parallel()
	for subject, legacy := range map[string]bool{
		"notifications.dispatch.issue.CAPTURE-4.issue.created":         true,
		"notifications.dispatch.issue.CAPTURE.CAPTURE-4.issue.created": false,
	} {
		decoded, err := decodeMessage(subject, "LEGION", capturedIssueCreatedEnvelope(t), nil)
		if err != nil || decoded.Fact != nil || decoded.LegacyName != legacy {
			t.Errorf("decode %s for LEGION = %#v legacy %v, %v; want no fact, legacy %v, no error", subject, decoded.Fact, decoded.LegacyName, err, legacy)
		}
	}
}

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
		decoded, err := decodeMessage(subject, "CAPTURE", capturedIssueCreatedEnvelope(t), nil)
		if !errors.Is(err, errIssueNameInNeitherForm) {
			t.Errorf("decode %s = %#v, %v; want poison naming a name in neither form", subject, decoded.Fact, err)
		}
	}
}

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

func TestTheSecondCopyOfAnAppliedIssueEventTakesNoFactGateOrBarrier(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	raw := migratedPool(t)
	createWrites(t, raw)
	pool := testpg.ForProject(raw).(*store.Pool)
	js, stream := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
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
	var position int64
	if err := raw.QueryRow(ctx, `select stream_seq from consumer_positions where consumer = $1`, dispatch).Scan(&position); err != nil {
		t.Fatalf("read %s's position: %v", dispatch, err)
	}
	if position != int64(second.Sequence) {
		t.Fatalf("%s's position = stream sequence %d, want %d: the copy it dropped is behind it", dispatch, position, second.Sequence)
	}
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

func requireLogLine(t *testing.T, logs *lockedBuffer, terms ...string) {
	t.Helper()
	if logLine(logs.String(), terms...) == "" {
		t.Fatalf("no log line holds %q:\n%s", terms, logs)
	}
}
