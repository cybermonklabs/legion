package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	failureRecipientIssue   = "CAPTURE-3"
	failureRecipientSubject = "notifications.dispatch.issue.CAPTURE-3.issue.updated"
	failureRecipientNotice  = "event-given-up"
	failureDeliveryNak      = "MSG_NAKED"
	failureDeliveryTerm     = "MSG_TERMINATED"
)

func TestAGivenUpListenerWakeReachesItsClaim(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedFailureRecipientIssue(t, pool)
	registerCaptureController(t, pool)
	const (
		token   = "legion-capture-capture-3-grader-2"
		session = "ses-intake-grader-two"
		eventID = "listener-recipient-wake"
	)
	if _, err := pool.Exec(testwait.Context(t), `insert into claims
		(token, project, tree, issue, role, generation, session, session_file, state,
		 serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ('legion-capture-capture-3-grader', 'capture', $1, $1, 'grader', 1,
		        'ses-intake-grader', '/sessions/grader.jsonl', 'working', 1, 0, 0, 0, 0),
		       ($2, 'capture', $1, $1, 'grader', 1, $3, '/sessions/grader-2.jsonl', 'working', 1, 0, 0, 0, 0)`,
		failureRecipientIssue, token, session); err != nil {
		t.Fatalf("record the two grader claims: %v", err)
	}
	payload := fmt.Sprintf(`{"kind":"agent_message","session":%q,"at":%d}`, session, time.Now().UnixMilli())
	delivery := openFailureRecipientDelivery(t, pool, boundSpec(&lockedBuffer{}, 2, time.Nanosecond),
		WakeConsumerName("CAPTURE"), legionWakeSubject, envelopeJSON(t, eventID, "envoy", payload))
	handler := handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		if wake, ok := fact.(ListenerWake); !ok || wake.Session != session || wake.Kind != ListenerWakeAgent {
			t.Errorf("handler received %#v, want the agent-message wake for %s", fact, session)
		}
		return Result{}, errAlwaysFails
	})
	delivery.giveUpAfterRetry(t, pool, handler, eventID)
	assertFailureRecipientNotice(t, pool, delivery, "grader", token, eventID)
}

func TestAGivenUpRoleWakeReachesItsStoredClaimWithoutAController(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedFailureRecipientIssue(t, pool)
	token := seedIntakeWakeClaim(t, pool, failureRecipientIssue, "ses-intake-role")
	const eventID = "role-recipient-wake"
	payload := fmt.Sprintf(`{"kind":"role_message","role":%q,"at":%d}`, token, time.Now().UnixMilli())
	delivery := openFailureRecipientDelivery(t, pool, boundSpec(&lockedBuffer{}, 2, time.Nanosecond),
		WakeConsumerName("CAPTURE"), legionWakeSubject, envelopeJSON(t, eventID, "envoy", payload))
	handler := handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		if wake, ok := fact.(ListenerWake); !ok || wake.Role != string(token) || wake.Kind != ListenerWakeRole {
			t.Errorf("handler received %#v, want the role-message wake for %s", fact, token)
		}
		return Result{}, errAlwaysFails
	})
	delivery.giveUpAfterRetry(t, pool, handler, eventID)
	assertFailureRecipientNotice(t, pool, delivery, "implementer", string(token), eventID)
}

func TestAnUndecodableReviewDoesNotGuessFromARecordedPullRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	recordPullRequest(t, pool, failureRecipientIssue, 42)
	const subject = "notifications.github.sjawhar.legion.pr.42.review"
	payload := githubEventEnvelope(t, "bad-review-id", map[string]any{
		"kind": "review", "action": "submitted", "number": "42", "review_id": "not an ID",
	})
	d := openFailureRecipientDelivery(t, pool, consumerSpec(&lockedBuffer{}), githubConsumerName("CAPTURE"), subject, payload)
	if got := d.apply(t, 1, handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
		t.Error("the malformed review reached the handler")
		return Result{}, errAlwaysFails
	})); got != failureDeliveryTerm {
		t.Fatalf("the broker reported %s for an undecodable review, want %s", got, failureDeliveryTerm)
	}
	given, ok := intakeRecordOf(t, pool, d.consumerName, d.sent.Sequence)
	if !ok || !given.GivenUp() || given.GiveUpReason != record.GiveUpUndecodable || given.Deliveries != 1 ||
		string(given.Payload) != string(payload) || !strings.Contains(given.LastError, "review_id") {
		t.Fatalf("record = %+v (found %t), want the original review given up at delivery 1 with its decoding error", given, ok)
	}
	if notices := readFailureRecipientNotices(t, pool); len(notices) != 0 {
		t.Fatalf("malformed GitHub review queued notices: %+v; want none", notices)
	}
}

func TestAnOwnerReadErrorNaksTheEvent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedFailureRecipientIssue(t, pool)
	registerCaptureController(t, pool)
	logs := &lockedBuffer{}
	delivery := openFailureRecipientDelivery(t, pool, boundSpec(logs, 1, time.Nanosecond),
		dispatchConsumerName("CAPTURE"), failureRecipientSubject, capturedIssueUpdatedEnvelope(t))
	delivery.run.spec.GiveUpAfter = 0

	ctx := testwait.Context(t)
	if _, err := pool.Exec(ctx, `alter table issues rename column title to unreadable_issue_title`); err != nil {
		t.Fatalf("make the issue read fail: %v", err)
	}
	readErr := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().Issue(ctx, tx, failureRecipientIssue)
		return err
	})
	var postgresErr *pgconn.PgError
	if !errors.As(readErr, &postgresErr) || postgresErr.Code != "42703" {
		t.Fatalf("read the issue with title renamed: %v, want PostgreSQL's undefined-column error", readErr)
	}
	called := false
	fail := failureRecipientIssueHandler(t)
	got := delivery.apply(t, 1, handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		called = true
		return fail.Apply(ctx, tx, fact)
	}))
	if !called {
		t.Fatal("the Dispatch issue event never reached the injected handler failure")
	}
	if got != failureDeliveryNak {
		t.Errorf("the broker reported %s after the issue read failed, want %s", got, failureDeliveryNak)
	}
	if !strings.Contains(logs.String(), "SQLSTATE 42703") {
		t.Errorf("the failed delivery did not record its PostgreSQL owner-read error:\n%s", logs)
	}
	if given, _ := intakeRecordOf(t, pool, delivery.consumerName, delivery.sent.Sequence); given.GivenUp() {
		t.Errorf("the event was given up despite the failed owner read: %+v", given)
	}
	if notices := readFailureRecipientNotices(t, pool); len(notices) != 0 {
		t.Errorf("the failed owner read queued notices: %+v; want none", notices)
	}
	if strings.Contains(logs.String(), giveUpLine) {
		t.Errorf("the failed owner read wrote a give-up line:\n%s", logs)
	}
}

func seedFailureRecipientIssue(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedOwnedIntakeIssue(t, pool, failureRecipientIssue)
}

func seedOwnedIntakeIssue(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := recordtest.SeedAt(ctx, tx, record.NewStore(), record.Issue{
			Key: key, Tree: key, Title: "issue that has an owner", Project: claim.ProjectOfKey(key),
			Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "M",
			Repo: "sjawhar/legion", GitHubRepo: "sjawhar/legion", DefaultBranch: "main",
		}, phase.Implementing)
		return err
	}); err != nil {
		t.Fatalf("seed %s: %v", key, err)
	}
}

func seedIntakeWakeClaim(t *testing.T, pool *pgxpool.Pool, issue, session string) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken(claim.ProjectOfKey(issue))
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, issue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(testwait.Context(t), `insert into claims
		(token, project, tree, issue, role, generation, session, session_file, state,
		 serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, $3, $3, 'implementer', 1,
		        $4, '/sessions/intake.jsonl', 'working', 1, 0, 0, 0, 0)`, token, project, issue, session); err != nil {
		t.Fatalf("seed the wake's claim: %v", err)
	}
	return token
}

func failureRecipientIssueHandler(t *testing.T) Handler {
	return handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		if issue, ok := fact.(DispatchIssue); !ok || issue.Key != failureRecipientIssue {
			t.Errorf("handler received %#v, want the Dispatch event for %s", fact, failureRecipientIssue)
		}
		return Result{}, errAlwaysFails
	})
}

const failureAdvisoryPrefix = "$JS.EVENT.ADVISORY.CONSUMER."

type failureRecipientDelivery struct {
	run          consumerRun
	stream       jetstream.Stream
	consumer     jetstream.Consumer
	consumerName string
	advisory     *nats.Subscription
	sent         *jetstream.PubAck
	subject      string
}

func openFailureRecipientDelivery(t *testing.T, pool *pgxpool.Pool, spec ConsumerSpec, consumerName, subject string, payload []byte) failureRecipientDelivery {
	t.Helper()
	js, stream := testJetStream(t)
	ctx := testwait.Context(t)
	spec.AckWait = time.Minute
	consumers, err := OpenConsumers(ctx, js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("open intake consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumer, err := stream.Consumer(ctx, consumerName)
	if err != nil {
		t.Fatalf("open broker consumer %s: %v", consumerName, err)
	}
	advisory, err := js.Conn().SubscribeSync(failureAdvisoryPrefix + "*." + notificationStream + "." + consumerName)
	if err != nil {
		t.Fatalf("subscribe to broker settlement reports: %v", err)
	}
	if err := js.Conn().FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the settlement subscription: %v", err)
	}
	return failureRecipientDelivery{
		run: consumerRun{spec: consumers.spec, pool: consumers.pool, repositories: consumers.repositories(), links: consumers.links,
			maxAge: consumers.maxAge, created: consumers.created, names: &issueNames{}, remade: consumers.remade,
			refused: NewRecentKeys[string](DroppedSettlementsKept)},
		stream: stream, consumer: consumer, consumerName: consumerName, advisory: advisory,
		sent: publish(t, js, subject, payload), subject: subject,
	}
}

func (d failureRecipientDelivery) apply(t *testing.T, count uint64, handler Handler) string {
	t.Helper()
	message, err := d.consumer.Next(jetstream.FetchMaxWait(testwait.Remaining(t)))
	if err != nil {
		t.Fatalf("fetch delivery %d of %s: %v", count, d.subject, err)
	}
	metadata, err := message.Metadata()
	if err != nil {
		t.Fatalf("read the broker delivery metadata: %v", err)
	}
	if metadata.Sequence.Stream != d.sent.Sequence || metadata.NumDelivered != count || message.Subject() != d.subject {
		t.Fatalf("received %s stream sequence %d delivery %d; want %s stream sequence %d delivery %d",
			message.Subject(), metadata.Sequence.Stream, metadata.NumDelivered, d.subject, d.sent.Sequence, count)
	}
	consumeMessage(testwait.Context(t), message, metadata, d.run, []Handler{handler})
	report, err := d.advisory.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("read broker termination or negative-acknowledgement report for %s delivery %d: %v", d.subject, count, err)
	}
	var observed struct {
		StreamSeq  uint64 `json:"stream_seq"`
		Deliveries uint64 `json:"deliveries"`
	}
	if err := json.Unmarshal(report.Data, &observed); err != nil {
		t.Fatalf("decode the broker settlement report: %v", err)
	}
	if observed.StreamSeq != d.sent.Sequence || observed.Deliveries != count {
		t.Fatalf("broker reported settlement for stream sequence %d delivery %d; want %d delivery %d",
			observed.StreamSeq, observed.Deliveries, d.sent.Sequence, count)
	}
	return strings.TrimSuffix(strings.TrimPrefix(report.Subject, failureAdvisoryPrefix), "."+notificationStream+"."+d.consumerName)
}

func (d failureRecipientDelivery) giveUpAfterRetry(t *testing.T, pool *pgxpool.Pool, handler Handler, eventID string) {
	t.Helper()
	if got := d.apply(t, 1, handler); got != failureDeliveryNak {
		t.Fatalf("the broker reported %s at the first failed delivery, want %s", got, failureDeliveryNak)
	}
	open, found := intakeRecordOf(t, pool, d.consumerName, d.sent.Sequence)
	if !found || open.GivenUp() || open.EndedDelivery != 1 || open.LastError != errAlwaysFails.Error() {
		t.Fatalf("the first failure's record = %+v (found %t), want an open failure from the handler at delivery 1", open, found)
	}
	if got := d.apply(t, 2, handler); got != failureDeliveryTerm {
		t.Fatalf("the broker reported %s at the give-up bound, want %s", got, failureDeliveryTerm)
	}
	given, found := intakeRecordOf(t, pool, d.consumerName, d.sent.Sequence)
	if !found || !given.GivenUp() || given.ID != open.ID || given.Deliveries != 2 || given.GiveUpReason != record.GiveUpBound ||
		given.LastError != errAlwaysFails.Error() || given.EventID != eventID {
		t.Fatalf("the record = %+v (found %t), want event %s given up at delivery 2 on failure record %d", given, found, eventID, open.ID)
	}
}

type failureRecipientQueuedNotice struct {
	lane, issue, kind, role, claim, reason string
}

func readFailureRecipientNotices(t *testing.T, pool *pgxpool.Pool) []failureRecipientQueuedNotice {
	t.Helper()
	rows, err := pool.Query(testwait.Context(t), `select kind, issue, payload->>'kind', coalesce(payload->>'role', ''),
		coalesce(payload->>'claim', ''), coalesce(payload->>'reason', '') from outbox
		where kind in ('notice', 'controller_notice') order by id`)
	if err != nil {
		t.Fatalf("read notices from the outbox: %v", err)
	}
	defer rows.Close()
	var notices []failureRecipientQueuedNotice
	for rows.Next() {
		var n failureRecipientQueuedNotice
		if err := rows.Scan(&n.lane, &n.issue, &n.kind, &n.role, &n.claim, &n.reason); err != nil {
			t.Fatalf("read the notice recipient: %v", err)
		}
		notices = append(notices, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the outbox notices: %v", err)
	}
	return notices
}

func assertFailureRecipientNotice(t *testing.T, pool *pgxpool.Pool, d failureRecipientDelivery, role, claim, eventID string) {
	t.Helper()
	notices := readFailureRecipientNotices(t, pool)
	if len(notices) != 1 {
		t.Fatalf("outbox notices = %+v, want exactly one %s notice to %s on %s", notices, failureRecipientNotice, role, failureRecipientIssue)
	}
	n := notices[0]
	if n.lane != "notice" || n.kind != failureRecipientNotice || n.issue != failureRecipientIssue || n.role != role || n.claim != claim {
		t.Fatalf("outbox notice = %+v, want %s to role %s claim %q on %s, not a controller notice",
			n, failureRecipientNotice, role, claim, failureRecipientIssue)
	}
	given, ok := intakeRecordOf(t, pool, d.consumerName, d.sent.Sequence)
	if !ok || !given.GivenUp() {
		t.Fatal("the notice has no give-up record")
	}
	for _, text := range []string{d.subject, d.consumerName, fmt.Sprintf("event ID %q", eventID),
		fmt.Sprintf("Record %d;", given.ID), fmt.Sprintf("deliveries %d;", given.Deliveries),
		fmt.Sprintf("stream sequence %d;", d.sent.Sequence), string(given.GiveUpReason), "legion intake"} {
		if !strings.Contains(n.reason, text) {
			t.Errorf("notice reason %q does not name %q", n.reason, text)
		}
	}
}
