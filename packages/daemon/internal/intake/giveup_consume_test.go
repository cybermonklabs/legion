package intake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/record"
=======
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testnats"
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestFailedIntakeSettlesByEventOwner(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, consumer, subject, id, role, claim string
		agent, seed, retry, task                 bool
	}{
		{name: "one agent", consumer: WakeConsumerName("CAPTURE"), subject: legionWakeSubject, id: "intake-agent-event",
			role: "grader", claim: "legion-capture-capture-3-grader-2", agent: true, seed: true, retry: true},
		{name: "one issue", consumer: dispatchConsumerName("CAPTURE"), subject: "notifications.dispatch.issue.CAPTURE-3.issue.updated",
			id: "dispatch-15", role: "architect", seed: true, retry: true},
		{name: "no Legion issue", consumer: dispatchConsumerName("CAPTURE"), subject: "notifications.dispatch.issue.CAPTURE-3.issue.updated",
			id: "dispatch-15"},
		{name: "task receiver with an architect", consumer: dispatchConsumerName("CAPTURE"),
			subject: "notifications.dispatch.issue.CAPTURE-3.pull_request.finalized", id: "dispatch-16", role: "architect",
			seed: true, retry: true, task: true},
		{name: "task receiver with no Legion issue", consumer: dispatchConsumerName("CAPTURE"),
			subject: "notifications.dispatch.issue.CAPTURE-3.pull_request.finalized", id: "dispatch-16", task: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			pool := migratedPool(t)
			registerCaptureController(t, pool)
			if tc.seed {
				seedGiveUpIssue(t, pool)
			}
			data := capturedIssueUpdatedEnvelope(t)
			const session = "ses-intake-grader-two"
			if tc.agent {
				_, err := pool.Exec(ctx, `insert into claims
					(token, project, tree, issue, role, generation, session, session_file, state, serving_generation,
					 launch_failures, prompt_failures, prompt_retires, uncertain_streak)
					values ('legion-capture-capture-3-grader', 'capture', 'CAPTURE-3', 'CAPTURE-3', 'grader', 1,
					        'ses-intake-grader', '/sessions/grader.jsonl', 'working', 1, 0, 0, 0, 0),
					       ($1, 'capture', 'CAPTURE-3', 'CAPTURE-3', 'grader', 1,
					        $2, '/sessions/grader-2.jsonl', 'working', 1, 0, 0, 0, 0)`, tc.claim, session)
				if err != nil {
					t.Fatal(err)
				}
				data = envelopeJSON(t, tc.id, "envoy", fmt.Sprintf(`{"kind":"agent_message","session":%q,"at":%d}`, session, time.Now().UnixMilli()))
			}
			js, stream := testJetStream(t)
			spec := boundSpec(&lockedBuffer{}, 2, time.Nanosecond)
			spec.AckWait = time.Minute
			var handled atomic.Int32
			if tc.task {
				data = envelopeJSON(t, tc.id, "dispatch", `{"id":16,"seq":3,"issue_key":"CAPTURE-3","type":"pull_request.finalized",
					"actor":{"kind":"system","id":"pull-request-finalized"},
					"payload":{"repository":"sjawhar/legion","number":42,"head":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","state":"closed"}}`)
				spec.HandoffIssue = func(_ context.Context, hint IssueHint, complete func(error)) bool {
					if hint.Kind != "pull_request.finalized" || hint.Issue != "CAPTURE-3" || hint.Event != 16 || !hint.Reload {
						t.Errorf("the task receiver got %+v, want the finalized pull request's issue hint", hint)
					}
					handled.Add(1)
					complete(errAlwaysFails)
					return true
				}
			}
			defer startConsume(t, js, spec, pool, handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
				if tc.task {
					t.Error("the task receiver's message reached the retained fact handler")
				}
				switch v := fact.(type) {
				case ListenerWake:
					if !tc.agent || v.Session != session {
						t.Errorf("received wake for %q, want %q in the agent case", v.Session, session)
					}
				case DispatchIssue:
					if tc.agent || v.Key != "CAPTURE-3" {
						t.Errorf("received issue %q, want CAPTURE-3 in the issue case", v.Key)
					}
				default:
					t.Errorf("received %T", fact)
				}
				handled.Add(1)
				return Result{}, errAlwaysFails
			}))()
			reports, err := js.Conn().SubscribeSync("$JS.EVENT.ADVISORY.CONSUMER.*." + notificationStream + "." + tc.consumer)
			if err != nil {
				t.Fatal(err)
			}
			if err := js.Conn().FlushWithContext(ctx); err != nil {
				t.Fatal(err)
			}
			sent := publish(t, js, tc.subject, data)
			deliveries := uint64(1)
			if tc.retry {
				requireGiveUpSettlement(t, reports, sent.Sequence, "MSG_NAKED", 1)
				deliveries++
			}
			requireGiveUpSettlement(t, reports, sent.Sequence, "MSG_TERMINATED", deliveries)
			assertAcknowledgedThrough(t, stream, tc.consumer, sent)
			if got := handled.Load(); got != int32(deliveries) {
				t.Errorf("the handler saw %d deliveries, want %d", got, deliveries)
			}
			failures := intakeRecords(t, pool)
			if !tc.retry && len(failures) != 0 {
				t.Errorf("the unowned event left %d failure records, want zero", len(failures))
			}
			if tc.retry && (len(failures) != 1 || failures[0].EventID != tc.id || !failures[0].GivenUp() ||
				failures[0].StreamSeq != sent.Sequence || failures[0].Deliveries != int(deliveries)) {
				t.Errorf("intake failures = %+v, want one give-up of %s after %d deliveries", failures, tc.id, deliveries)
			}
			var total, addressed int
			if err := pool.QueryRow(ctx, `select count(*), count(*) filter (where kind = 'notice'
				and issue = 'CAPTURE-3' and payload->>'kind' = 'event-given-up' and payload->>'role' = $1
				and coalesce(payload->>'claim', '') = $2 and strpos(payload->>'reason', $3) > 0)
				from outbox where kind in ('notice', 'controller_notice')`, tc.role, tc.claim, tc.id).Scan(&total, &addressed); err != nil {
				t.Fatal(err)
			}
			want := 0
			if tc.retry {
				want = 1
			}
			if total != want || addressed != want {
				t.Errorf("queued %d notices, %d to the expected owner with the event ID, want %d of each", total, addressed, want)
			}
		})
	}
}

func TestUndecodableIssueEventSettlesByOwnership(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		owned bool
		want  int
	}{
		{name: "unowned"},
		{name: "owned", owned: true, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			pool := migratedPool(t)
			registerCaptureController(t, pool)
			if tc.owned {
				seedGiveUpIssue(t, pool)
			}
			js, stream := testJetStream(t)
			spec := boundSpec(&lockedBuffer{}, 2, time.Nanosecond)
			consumer := dispatchConsumerName(spec.Project)
			defer startConsume(t, js, spec, pool, handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
				t.Error("the invalid event reached the fact handler")
				return Result{}, errAlwaysFails
			}))()
			settlements, err := js.Conn().SubscribeSync("$JS.EVENT.ADVISORY.CONSUMER.*." + notificationStream + "." + consumer)
			if err != nil {
				t.Fatal(err)
			}
			if err := js.Conn().FlushWithContext(ctx); err != nil {
				t.Fatal(err)
			}
			sent := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", []byte(`{"event_id":`))
			requireGiveUpSettlement(t, settlements, sent.Sequence, "MSG_TERMINATED", 1)
			assertAcknowledgedThrough(t, stream, consumer, sent)
			failures := intakeRecords(t, pool)
			if len(failures) != tc.want {
				t.Errorf("undecodable event left %d failure records, want %d", len(failures), tc.want)
			}
			if tc.owned && (len(failures) != 1 || failures[0].StreamSeq != sent.Sequence || !failures[0].GivenUp()) {
				t.Errorf("failure records %+v, want the owned stream sequence %d given up", failures, sent.Sequence)
			}
			var notices, addressed int
			if err := pool.QueryRow(ctx, `select count(*), count(*) filter (
				where kind = 'notice' and issue = 'CAPTURE-3' and payload->>'kind' = 'event-given-up'
				and payload->>'role' = 'architect') from outbox where kind in ('notice', 'controller_notice')`).Scan(&notices, &addressed); err != nil {
				t.Fatal(err)
			}
			if notices != tc.want || addressed != tc.want {
				t.Errorf("undecodable event queued %d notices, %d to the architect, want %d of each", notices, addressed, tc.want)
			}
		})
	}
}

func seedGiveUpIssue(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return recordtest.WriteIssue(ctx, tx, record.NewStore(), record.Issue{
			Key: "CAPTURE-3", Tree: "CAPTURE-3", Project: "CAPTURE", Generation: 1, Status: "in_progress",
			DispatchStatus: "in_progress", Phase: phase.Implementing, Title: "Captured issue", Rank: "UUU",
			Repo: "sjawhar/legion", GitHubRepo: "sjawhar/legion", DefaultBranch: "main",
		})
	}); err != nil {
		t.Fatal(err)
	}
}

func requireGiveUpSettlement(t *testing.T, reports *nats.Subscription, seq uint64, kind string, deliveries uint64) {
	t.Helper()
	msg, err := reports.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("wait for %s of stream sequence %d: %v", kind, seq, err)
	}
	var report struct {
		Sequence   uint64 `json:"stream_seq"`
		Deliveries uint64 `json:"deliveries"`
	}
	if err := json.Unmarshal(msg.Data, &report); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(msg.Subject, "$JS.EVENT.ADVISORY.CONSUMER."+kind+".") ||
		report.Sequence != seq || report.Deliveries != deliveries {
		t.Fatalf("JetStream settled stream sequence %d on %s after %d deliveries, want %s for sequence %d at delivery %d",
			report.Sequence, msg.Subject, report.Deliveries, kind, seq, deliveries)
	}
}

func boundSpec(logs *lockedBuffer, deliveries int, after time.Duration) ConsumerSpec {
	spec := consumerSpec(logs)
	spec.NakDelay, spec.NakDelayCap = 20*time.Millisecond, 160*time.Millisecond
	spec.GiveUpDeliveries, spec.GiveUpAfter = deliveries, after
	return spec
}

var errAlwaysFails = errors.New("the handler always fails")

func TestAMessageWhoseHandlerAlwaysFailsIsGivenUpAfterItsCountAndItsHour(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	recordCaptureIssue(t, pool, "CAPTURE-3")
=======
	seedGiveUpIssue(t, pool)
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	js, stream := testJetStream(t)
	logs := &lockedBuffer{}
	spec := boundSpec(logs, 6, time.Second)
	spec.HandlerLimit, _ = HandlerLimitFor(spec.AckWait)
	spec.AckWait = testwait.Remaining(t)
	var mu sync.Mutex
	var calls []time.Time
	var givenUpWhileHandled bool
	var readErr error
	handler := handlerFunc(func(ctx context.Context, _ pgx.Tx, _ Fact) (Result, error) {
		records, err := readIntakeRecords(ctx, pool)
		given := slices.ContainsFunc(records, record.IntakeFailure.GivenUp)
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, time.Now())
		givenUpWhileHandled = givenUpWhileHandled || given
		readErr = errors.Join(readErr, err)
		return Result{}, errAlwaysFails
	})
	stop := startConsume(t, js, spec, pool, handler)
	defer stop()

	sent := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	dispatch := dispatchConsumerName(spec.Project)
	given := waitGivenUp(t, pool, dispatch, sent.Sequence)
	assertAcknowledgedThrough(t, stream, dispatch, sent)
	info := consumerInfo(t, stream, dispatch)

	mu.Lock()
	defer mu.Unlock()
	if info.Delivered.Consumer != uint64(len(calls)) {
		t.Fatalf("JetStream delivered the message %d times, want the %d the handler ran", info.Delivered.Consumer, len(calls))
	}
	if readErr != nil || givenUpWhileHandled {
		t.Fatalf("a give-up record was there while the handler ran: %t (%v), want none before the last failure", givenUpWhileHandled, readErr)
	}
	if given.GiveUpReason != record.GiveUpBound || given.Deliveries < spec.GiveUpDeliveries || given.Deliveries != len(calls) {
		t.Fatalf("the record = %+v after %d handler calls, want it given up at the bound, at a delivery of %d or more that the handler ran", given, len(calls), spec.GiveUpDeliveries)
	}
	if age := given.GivenUpAt.Sub(given.FirstFailedAt); age < spec.GiveUpAfter {
		t.Fatalf("given up %s after its first failure, want %s or more: the count alone gives nothing up", age, spec.GiveUpAfter)
	}
	for i := 1; i < len(calls); i++ {
		want := min(spec.NakDelay<<(i-1), spec.NakDelayCap)
		if gap := calls[i].Sub(calls[i-1]); gap < want {
			t.Errorf("delivery %d came %s after delivery %d, want %s or more", i+1, gap, i, want)
		}
	}
	for delivered := 1; delivered < len(calls); delivered++ {
		requireLogLine(t, logs, "level=WARN", "retryable intake processing failure", "delivered="+strconv.Itoa(delivered)+" ")
	}
	requireLogLine(t, logs, "level=ERROR", "intake: a message was given up", "delivered="+strconv.Itoa(len(calls))+" ", "reason=bound")
}

func TestAMessageWhoseHandlingNeverEndsIsGivenUpWithoutRunningItAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		refuseCommit bool
	}{
		{name: "the give-up commits"},
		{name: "the give-up's commit fails", refuseCommit: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			raw := migratedPool(t)
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
			recordCaptureIssue(t, raw, "CAPTURE-3")
=======
			seedGiveUpIssue(t, raw)
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
			pool := &failingRecordPool{TxPool: testpg.ForProject(raw)}
			js, stream := testJetStream(t)
			spec := boundSpec(&lockedBuffer{}, 3, time.Nanosecond)
			var calls atomic.Int32
			entered := make(chan struct{}, 1)
			handler := handlerFunc(func(ctx context.Context, _ pgx.Tx, _ Fact) (Result, error) {
				calls.Add(1)
				entered <- struct{}{}
				<-ctx.Done()
				return Result{}, ctx.Err()
			})
			run := func() func() {
				consumers, err := OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec)
				if err != nil {
					t.Fatalf("OpenConsumers: %v", err)
				}
				return runConsumers(t, consumers, handler)
			}
			stop := run()
			sent := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
			for delivery := 1; delivery <= 3; delivery++ {
				if delivery > 1 {
					stop = run()
				}
				waitEntered(t, entered, "delivery "+strconv.Itoa(delivery))
				stop()
			}
			pool.refuseCommit.Store(row.refuseCommit)
			stop = run()
			defer stop()
			dispatch := dispatchConsumerName(spec.Project)
			if row.refuseCommit {
				testwait.Eventually(t, "the give-up's commit refused", func() bool { return pool.commitsRefused.Load() >= 1 })
				if f, _ := intakeRecordOf(t, raw, dispatch, sent.Sequence); f.GivenUp() {
					t.Fatalf("the record = %+v after its commit was refused, want no give-up", f)
				}
				pool.refuseCommit.Store(false)
			}
			given := waitGivenUp(t, raw, dispatch, sent.Sequence)
			assertAcknowledgedThrough(t, stream, dispatch, sent)
			if got := calls.Load(); got != 3 {
				t.Fatalf("the handler ran %d times, want the 3 deliveries that did not end and no more", got)
			}
			if given.GiveUpReason != record.GiveUpDidNotEnd || !strings.Contains(given.LastError,
				"did not end in a recorded failure: the daemon stopped or crashed while it ran, or the record of its failure was not written") {
				t.Fatalf("the record = %+v, want it given up because a delivery did not end", given)
			}
		})
	}
}

func TestAMessageTheStreamWouldDeleteBeforeItsNextDeliveryIsGivenUpAtOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		stop bool
	}{
		{name: "a failed delivery"},
		{name: "a delivery a stop ended", stop: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool := migratedPool(t)
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
			recordCaptureIssue(t, pool, "CAPTURE-3")
			js, stream := testJetStream(t)
=======
			seedGiveUpIssue(t, pool)
			js := testnats.JetStream(t)
			stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}, MaxAge: 3 * time.Second})
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
			spec := consumerSpec(&lockedBuffer{})
			clock := newSweepClock()
			clock.ahead.Store(int64(subjectforms.NotificationRetention - defaultRetentionMargin))
			spec.Clock, spec.NakDelay = clock, 2*time.Second
			var calls atomic.Int32
			entered := make(chan struct{}, 1)
			handler := handlerFunc(func(ctx context.Context, _ pgx.Tx, _ Fact) (Result, error) {
				calls.Add(1)
				if !row.stop {
					return Result{}, errAlwaysFails
				}
				entered <- struct{}{}
				<-ctx.Done()
				return Result{}, ctx.Err()
			})
			stop := startConsume(t, js, spec, pool, handler)
			defer stop()
			sent := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
			if row.stop {
				waitEntered(t, entered, "the first delivery")
				stop()
			}
			dispatch := dispatchConsumerName(spec.Project)
			given := waitGivenUp(t, pool, dispatch, sent.Sequence)
			if given.GiveUpReason != record.GiveUpRetention || given.Deliveries != 1 || calls.Load() != 1 {
				t.Fatalf("the record = %+v after %d handler calls, want it given up for retention at its first delivery", given, calls.Load())
			}
			if !row.stop {
				assertAcknowledgedThrough(t, stream, dispatch, sent)
			}
		})
	}
}

func TestAGiveUpRecordHoldsTheWholeMessage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		data    []byte
		header  nats.Header
		headers string
		decodes bool
	}{
		{name: "a decoded failing message with a header", data: capturedIssueUpdatedEnvelope(t), decodes: true,
			header: nats.Header{"Trace": {"one", "two"}}, headers: "NATS/1.0\r\nTrace: one\r\nTrace: two\r\n\r\n"},
		{name: "an undecodable message holding a NUL and an invalid byte", data: []byte("{\"a\x00b\xff"),
			header: nats.Header{"Trace": {"a\x00b\xffc"}}, headers: "NATS/1.0\r\nTrace: a\x00b\xffc\r\n\r\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool := migratedPool(t)
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
			recordCaptureIssue(t, pool, "CAPTURE-3")
=======
			seedGiveUpIssue(t, pool)
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
			js, stream := testJetStream(t)
			spec := boundSpec(&lockedBuffer{}, 2, time.Nanosecond)
			stop := startConsume(t, js, spec, pool, handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
				return Result{}, errAlwaysFails
			}))
			defer stop()
			const subject = "notifications.dispatch.issue.CAPTURE-3.issue.updated"
			sent, err := js.PublishMsg(context.Background(), &nats.Msg{Subject: subject, Data: row.data, Header: row.header})
			if err != nil {
				t.Fatalf("publish: %v", err)
			}
			stored, err := stream.GetMsg(context.Background(), sent.Sequence)
			if err != nil {
				t.Fatalf("read the stored message: %v", err)
			}
			dispatch := dispatchConsumerName(spec.Project)
			given := waitGivenUp(t, pool, dispatch, sent.Sequence)
			if given.Project != "CAPTURE" || given.Consumer != dispatch || given.Subject != subject || given.StreamSeq != sent.Sequence ||
				!given.StoredAt.Equal(stored.Time.Truncate(time.Microsecond)) {
				t.Errorf("the record's key = %s %s %s %d %s, want CAPTURE %s %s %d %s", given.Project, given.Consumer, given.Subject, given.StreamSeq,
					given.StoredAt, dispatch, subject, sent.Sequence, stored.Time.Truncate(time.Microsecond))
			}
			if !bytes.Equal(given.Payload, row.data) || string(given.Headers) != row.headers {
				t.Errorf("the record holds payload %q and headers %q, want %q and %q byte for byte", given.Payload, given.Headers, row.data, row.headers)
			}
			if given.FirstFailedAt.IsZero() || given.FirstFailedAt.After(given.GivenUpAt) {
				t.Errorf("the record's first failure = %s, given up at %s, want a first failure at or before the give-up", given.FirstFailedAt, given.GivenUpAt)
			}
			if row.decodes {
				if given.EventSource != "dispatch" || given.EventID != "dispatch-15" || given.Deliveries != 2 || given.LastError != errAlwaysFails.Error() {
					t.Errorf("the record = %+v, want the event dispatch-15 given up at its second delivery with the handler's error", given)
				}
			} else if given.EventID != "" || given.Deliveries != 1 || !strings.Contains(given.LastError, "decode Envoy envelope") {
				t.Errorf("the record = %+v, want no event id, its first delivery and the decode error", given)
			}
		})
	}
}

func waitEntered(t *testing.T, entered <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-entered:
	case <-time.After(testwait.Bounded(t, time.Minute, time.Second)):
		t.Fatalf("%s never reached the handler", what)
	}
}

func TestAGivenUpMessageMovesTheFloorAndTheMessagesBehindItApply(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	recordCaptureIssue(t, pool, "CAPTURE-3")
=======
	seedGiveUpIssue(t, pool)
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	createWrites(t, pool)
	js, _ := testJetStream(t)
	spec := boundSpec(&lockedBuffer{}, 2, time.Nanosecond)
	consumers, err := OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	stop := runConsumers(t, consumers, handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		if issue, ok := fact.(DispatchIssue); ok && issue.Key == "CAPTURE-3" {
			return Result{}, errAlwaysFails
		}
		_, err := tx.Exec(ctx, `insert into intake_test_writes (handler) values ('behind')`)
		return Result{}, err
	}))
	defer stop()

	failing := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	behind := publish(t, js, "notifications.dispatch.issue.CAPTURE-4.issue.created", capturedIssueCreatedEnvelope(t))
	testwait.Eventually(t, "the Dispatch floor past the given-up event and the one behind it", func() bool {
		position, err := consumers.DispatchPosition(context.Background(), NoBarrier())
		return err == nil && position.AckFloorStream >= int64(behind.Sequence)
	})
	if given := waitGivenUp(t, pool, dispatchConsumerName(spec.Project), failing.Sequence); given.GiveUpReason != record.GiveUpBound {
		t.Fatalf("the failing event's record = %+v, want it given up at the bound", given)
	}
	if got := writeCount(t, pool); got != 1 {
		t.Fatalf("the event behind the given-up one applied %d times, want once", got)
	}
}

//nolint:paralleltest // it stops and restarts its consumers mid-test and counts the handler's runs, work a broker may repeat, exactly at consumerSpec's 200 ms acknowledgement window; the margin such a count rests on closes under the load of tests beside it.
func TestTheCountAndTheFirstFailureSurviveARestartOfTheConsumers(t *testing.T) {
	for _, row := range []struct {
		name  string
		taken int
	}{
		{name: "the restart falls between two deliveries"},
		{name: "a delivery the stop takes is never handled", taken: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
			defer cancel()
			pool := migratedPool(t)
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
			recordCaptureIssue(t, pool, "CAPTURE-3")
=======
			seedGiveUpIssue(t, pool)
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
			js, stream := testJetStream(t)
			spec := boundSpec(&lockedBuffer{}, 4, time.Nanosecond)
			dispatch := dispatchConsumerName(spec.Project)
			var calls atomic.Int32
			paused := make(chan error, 1)
			handler := handlerFunc(func(ctx context.Context, _ pgx.Tx, _ Fact) (Result, error) {
				if calls.Add(1) == 2 {
					_, err := js.PauseConsumer(ctx, notificationStream, dispatch, time.Now().Add(time.Hour))
					paused <- err
				}
				return Result{}, errAlwaysFails
			})
			stop := startConsume(t, js, spec, pool, handler)
			sent := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
			if err := testwait.Receive(t, "the second handler run's pause of the Dispatch durable", paused); err != nil {
				t.Fatalf("pause the Dispatch durable: %v", err)
			}
			var before record.IntakeFailure
			testwait.Eventually(t, "two failed deliveries recorded", func() bool {
				f, ok := intakeRecordOf(t, pool, dispatch, sent.Sequence)
				before = f
				return ok && f.EndedDelivery >= 2
			})
			stop()
			handled := calls.Load()
			if handled != 2 {
				t.Fatalf("the handler ran %d times before the restart, want the 2 before the pause", handled)
			}
			if err := js.Conn().FlushWithContext(ctx); err != nil {
				t.Fatalf("flush the stopped consumers' unsubscribe: %v", err)
			}
			if _, err := js.ResumeConsumer(ctx, notificationStream, dispatch); err != nil {
				t.Fatalf("resume the Dispatch durable: %v", err)
			}
			consumer, err := stream.Consumer(ctx, dispatch)
			if err != nil {
				t.Fatalf("look up the Dispatch durable: %v", err)
			}
			for range row.taken {
				takeDelivery(t, consumer)
			}
			info, err := consumer.Info(ctx)
			if err != nil {
				t.Fatalf("read the Dispatch durable's deliveries: %v", err)
			}
			delivered := info.Delivered.Consumer
			if want := uint64(2 + row.taken); delivered != want {
				t.Fatalf("JetStream delivered the message %d times before the restart, want %d", delivered, want)
			}

			defer startConsume(t, js, spec, pool, handler)()
			given := waitGivenUp(t, pool, dispatch, sent.Sequence)
			assertAcknowledgedThrough(t, stream, dispatch, sent)
			if !given.FirstFailedAt.Equal(before.FirstFailedAt) {
				t.Fatalf("the first failure after the restart = %s, want %s from before it", given.FirstFailedAt, before.FirstFailedAt)
			}
			after := calls.Load() - handled
			if given.GiveUpReason != record.GiveUpBound || given.Deliveries != spec.GiveUpDeliveries || int(after) != spec.GiveUpDeliveries-int(delivered) {
				t.Fatalf("the record = %+v after %d handler calls after the restart, which JetStream had delivered the message %d times before; want it given up at the bound's delivery %d, counting those before the restart",
					given, after, delivered, spec.GiveUpDeliveries)
			}
		})
	}
}

func takeDelivery(t *testing.T, consumer jetstream.Consumer) {
	t.Helper()
	batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(testwait.Remaining(t)))
	if err != nil {
		t.Fatalf("take a delivery of %s: %v", consumer.CachedInfo().Name, err)
	}
	if _, ok := <-batch.Messages(); !ok {
		t.Fatalf("take a delivery of %s: none came: %v", consumer.CachedInfo().Name, batch.Error())
	}
}

func TestAFactThatFailsBelowTheBoundAppliesAndLeavesNoRecord(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedGiveUpIssue(t, pool)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	data := capturedIssueUpdatedEnvelope(t)
	var calls atomic.Int32
	var mu sync.Mutex
	var open []record.IntakeFailure
	var readErr error
	stop := startConsume(t, js, spec, pool, handlerFunc(func(ctx context.Context, tx pgx.Tx, _ Fact) (Result, error) {
		if calls.Add(1) == 1 {
			return Result{}, errAlwaysFails
		}
		committed, err := readIntakeRecords(ctx, pool)
		mu.Lock()
		open, readErr = committed, err
		mu.Unlock()
		_, err = tx.Exec(ctx, `insert into intake_test_writes (handler) values ('applied')`)
		return Result{}, err
	}))
	defer stop()
	sent := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", data)
	dispatch := dispatchConsumerName(spec.Project)
	assertAcknowledgedThrough(t, stream, dispatch, sent)
	testwait.Eventually(t, "the fact applied once", func() bool { return writeCount(t, pool) == 1 })

	mu.Lock()
	defer mu.Unlock()
	if readErr != nil || len(open) != 1 {
		t.Fatalf("the open failures the second delivery found = %+v (%v), want the one the first failure wrote", open, readErr)
	}
	f := open[0]
	if f.GivenUp() || f.Consumer != dispatch || f.StreamSeq != sent.Sequence || !bytes.Equal(f.Payload, data) || f.EventID != "dispatch-15" ||
		f.EndedDelivery != 1 || f.LastError != errAlwaysFails.Error() || f.FirstFailedAt.IsZero() {
		t.Fatalf("the open failure = %+v, want the whole message, its first failure's time and error, open", f)
	}
	if records := intakeRecords(t, pool); len(records) != 0 {
		t.Fatalf("intake_failures after the fact applied = %+v, want none", records)
	}
}

func TestAnotherProjectsUndecodableIssueEventMakesNoRecord(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	defer startConsume(t, js, spec, pool, writeHandler("applied", nil))()
	publish(t, js, "notifications.dispatch.issue.LEGION-7.issue.updated", []byte(`{`))
	publish(t, js, "notifications.dispatch.issue.LEGION.LEGION-7.issue.updated", []byte(`{`))
	last := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	assertAcknowledgedThrough(t, stream, dispatchConsumerName(spec.Project), last)
	if records := intakeRecords(t, pool); len(records) != 0 {
		t.Fatalf("intake_failures = %+v, want no record of another project's events", records)
	}
	if strings.Contains(logs.String(), "intake: a message was given up") {
		t.Fatalf("another project's events were given up:\n%s", logs)
	}
}

func TestAnAppliedFactDeletesItsOpenFailureInItsOwnTransaction(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		remade    bool
		restarted bool
	}{
		{name: "a fact that applies at its third delivery"},
		{name: "a fact a consumer made again delivers once more", remade: true},
		{name: "a fact a consumer made again delivers to the daemon's next process", remade: true, restarted: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedGiveUpIssue(t, pool)
			js, stream := testJetStream(t)
			spec := consumerSpec(&lockedBuffer{})
			spec.AckWait = testwait.Remaining(t)
			dispatch := dispatchConsumerName(spec.Project)
			var failing atomic.Bool
			failing.Store(true)
			var calls atomic.Int32
			type seen struct{ inTransaction, committed, processed int }
			var mu sync.Mutex
			var saw *seen
			var readErr error
			handler := handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
				if issue, ok := fact.(DispatchIssue); !ok || issue.Key != "CAPTURE-3" {
					return Result{}, nil
				}
				if n := calls.Add(1); failing.Load() && (row.remade || n < 3) {
					return Result{}, errAlwaysFails
				}
				var got seen
				err := errors.Join(
					tx.QueryRow(ctx, `select count(*) from intake_failures where consumer = $1 and given_up_at is null`, dispatch).Scan(&got.inTransaction),
					tx.QueryRow(ctx, `select count(*) from processed_events where event_id = 'dispatch-15'`).Scan(&got.processed),
					pool.QueryRow(ctx, `select count(*) from intake_failures where consumer = $1 and given_up_at is null`, dispatch).Scan(&got.committed))
				mu.Lock()
				saw, readErr = &got, err
				mu.Unlock()
				return Result{}, nil
			})
			consumers, err := OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec)
			if err != nil {
				t.Fatalf("OpenConsumers: %v", err)
			}
			stop := runConsumers(t, consumers, handler)
			defer func() { stop() }()
			var sent *jetstream.PubAck
			if row.remade {
				applied := publish(t, js, "notifications.dispatch.issue.CAPTURE-4.issue.created", capturedIssueCreatedEnvelope(t))
				assertAcknowledgedThrough(t, stream, dispatch, applied)
				sent = publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
				testwait.Eventually(t, "the open failure of the failing message", func() bool {
					_, found := intakeRecordOf(t, pool, dispatch, sent.Sequence)
					return found
				})
				stop()
				if err := stream.DeleteConsumer(context.Background(), dispatch); err != nil {
					t.Fatalf("delete the Dispatch durable: %v", err)
				}
				failing.Store(false)
				if consumers, err = OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec); err != nil {
					t.Fatalf("OpenConsumers at the stored position: %v", err)
				}
				if row.restarted {
					if consumers, err = OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec); err != nil {
						t.Fatalf("OpenConsumers of the next process: %v", err)
					}
				}
				stop = runConsumers(t, consumers, handler)
			} else {
				sent = publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
			}
			assertAcknowledgedThrough(t, stream, dispatch, sent)
			mu.Lock()
			defer mu.Unlock()
			if readErr != nil || saw == nil || saw.inTransaction != 0 || saw.committed != 1 || saw.processed != 1 {
				t.Fatalf("the applying handler saw %+v (%v), want no open failure in its transaction beside its processed_events row, and the one committed before it", saw, readErr)
			}
			if _, found := intakeRecordOf(t, pool, dispatch, sent.Sequence); found {
				t.Fatal("the open failure outlived the fact that applied")
			}
		})
	}
}
