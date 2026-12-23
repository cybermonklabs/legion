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

	"github.com/sjawhar/envoy/dispatchwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	failureRecipientIssue   = "CAPTURE-3"
	failureRecipientSubject = "notifications.dispatch.issue.CAPTURE-3.issue.updated"
	failureRecipientNotice  = "event-given-up"
	failureDeliveryNak      = "MSG_NAKED"
	failureDeliveryTerm     = "MSG_TERMINATED"
)

func TestAnEventNoLegionIssueOwnsIsDroppedAtOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedFailureRecipientIssue(t, pool)
	registerCaptureController(t, pool)
	// The pull request must reach the failing handler. Its branch does not determine the
	// owner; the transport supplies a separate answer for this exact envelope.
	const branch = "legion/CAPTURE-999"
	data := githubEventEnvelope(t, "unowned", map[string]any{
		"kind": "pr", "action": "opened", "number": "42", "head_ref": branch,
		"head_repo": "sjawhar/legion", "head_sha": "head-42", "base_ref": "main",
	})
	logs := &lockedBuffer{}
	spec := boundSpec(logs, 2, time.Nanosecond)
	var readSeq uint64
	var readEvent string
	spec.ReadGitHubFailureOwner = func(_ context.Context, seq uint64, event string) (dispatchwire.IntakeOwner, error) {
		readSeq, readEvent = seq, event
		return dispatchwire.IntakeOwner{Kind: dispatchwire.IntakeOwnerUnowned}, nil
	}
	delivery := openFailureRecipientDelivery(t, pool, spec,
		githubConsumerName("CAPTURE"), "notifications.github.sjawhar.legion.pr.42", data)
	var seen Fact
	settlement := delivery.apply(t, 1, handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		seen = fact
		return Result{}, errAlwaysFails
	}))
	if pr, ok := seen.(PullRequestOpened); !ok || pr.Number != 42 || pr.Branch != branch || pr.Repo != "sjawhar/legion" {
		t.Fatalf("handler received %#v, want the opened pull request sjawhar/legion#42 on %s to fail at delivery 1", seen, branch)
	}
	if readSeq != delivery.sent.Sequence || readEvent != "github-inventory-unowned" {
		t.Errorf("authority read = (%d, %q); want the stored sequence %d and exact envelope ID",
			readSeq, readEvent, delivery.sent.Sequence)
	}
	if settlement != failureDeliveryTerm {
		t.Errorf("the broker reported %s at delivery 1, want %s", settlement, failureDeliveryTerm)
	} else {
		assertAcknowledgedThrough(t, delivery.stream, delivery.consumerName, delivery.sent)
	}
	if failures := intakeRecords(t, pool); len(failures) != 0 {
		t.Errorf("the unowned pull request left intake_failures rows: %+v; want none", failures)
	}
	if notices := readFailureRecipientNotices(t, pool); len(notices) != 0 {
		t.Errorf("the unowned pull request queued notices: %+v; want none", notices)
	}
	if strings.Contains(logs.String(), giveUpLine) {
		t.Errorf("the unowned pull request wrote a give-up line:\n%s", logs)
	}
}

func TestALegacyGitHubEnvelopeDoesNotProveNoIssueOwnsIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	registerCaptureController(t, pool)
	// This publication predates the ownership answer. Its branch name cannot prove that
	// Dispatch has no association for the pull request.
	const branch = "legion/CAPTURE-999"
	data := githubEventEnvelope(t, "legacy-owner-missing", map[string]any{
		"kind": "pr", "action": "opened", "number": "42", "head_ref": branch,
		"head_repo": "sjawhar/legion", "head_sha": "head-42", "base_ref": "main",
	})
	logs := &lockedBuffer{}
	d := openFailureRecipientDelivery(t, pool, boundSpec(logs, 2, time.Nanosecond),
		githubConsumerName("CAPTURE"), "notifications.github.sjawhar.legion.pr.42", data)
	var seen Fact
	got := d.apply(t, 1, handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		seen = fact
		return Result{}, errAlwaysFails
	}))
	if pr, ok := seen.(PullRequestOpened); !ok || pr.Number != 42 || pr.Branch != branch {
		t.Fatalf("handler received %#v; want the legacy PR event to reach the injected handler failure", seen)
	}
	if got != failureDeliveryNak {
		t.Errorf("the broker reported %s for a failed legacy envelope with no ownership answer; want %s", got, failureDeliveryNak)
	}
	open, found := intakeRecordOf(t, pool, d.consumerName, d.sent.Sequence)
	if !found || open.GivenUp() || open.Deliveries != 1 || open.EndedDelivery != 1 || open.FailureClass != "owner_unread" {
		t.Errorf("legacy failure record = %+v (found %t); want one open owner_unread failure for delivery 1", open, found)
	}
	if notices := readFailureRecipientNotices(t, pool); len(notices) != 0 {
		t.Errorf("the failed legacy publication queued notices: %+v; want none", notices)
	}
	if strings.Contains(logs.String(), giveUpLine) {
		t.Errorf("the first failure of the legacy publication wrote a give-up line:\n%s", logs)
	}
}

func TestAGitHubFailureRetriesUnreadOwnershipAndUsesTheIssueAnswer(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedFailureRecipientIssue(t, pool)
	registerCaptureController(t, pool)
	recordPullRequest(t, pool, "CAPTURE-9", 42)
	const event = "github-inventory-late-owner"
	payload := githubEventEnvelope(t, "late-owner", map[string]any{
		"kind": "pr", "action": "opened", "number": "42", "head_ref": "legion/CAPTURE-9",
		"head_repo": "sjawhar/legion", "head_sha": "head-42", "base_ref": "main",
	})
	spec := boundSpec(&lockedBuffer{}, 2, time.Nanosecond)
	var reads []uint64
	var readable bool
	spec.ReadGitHubFailureOwner = func(_ context.Context, seq uint64, id string) (dispatchwire.IntakeOwner, error) {
		if id != event {
			t.Errorf("read ownership of envelope %q; want %q", id, event)
		}
		reads = append(reads, seq)
		if !readable {
			return dispatchwire.IntakeOwner{Kind: dispatchwire.IntakeOwnerUnread}, nil
		}
		return dispatchwire.IntakeOwner{Kind: dispatchwire.IntakeOwnerIssue, Issue: failureRecipientIssue}, nil
	}
	d := openFailureRecipientDelivery(t, pool, spec,
		githubConsumerName("CAPTURE"), "notifications.github.sjawhar.legion.pr.42", payload)
	fail := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) { return Result{}, errAlwaysFails })
	if got := d.apply(t, 1, fail); got != failureDeliveryNak {
		t.Fatalf("first settlement = %s; want %s", got, failureDeliveryNak)
	}
	open, found := intakeRecordOf(t, pool, d.consumerName, d.sent.Sequence)
	if !found || open.GivenUp() || open.FailureClass != "owner_unread" || len(readFailureRecipientNotices(t, pool)) != 0 {
		t.Fatalf("first failure = %+v (found %t); want one unread record with no notice", open, found)
	}
	if got := d.apply(t, 2, fail); got != failureDeliveryNak {
		t.Fatalf("unread settlement at the retry bound = %s; want %s", got, failureDeliveryNak)
	}
	retried, found := intakeRecordOf(t, pool, d.consumerName, d.sent.Sequence)
	if !found || retried.ID != open.ID || retried.GivenUp() || retried.FailureClass != record.IntakeOwnerUnread ||
		len(readFailureRecipientNotices(t, pool)) != 0 {
		t.Fatalf("unread failure at the retry bound = %+v (found %t); want the same open unread row with no notice", retried, found)
	}
	readable = true
	if got := d.apply(t, 3, fail); got != failureDeliveryTerm {
		t.Fatalf("settlement once ownership is proved = %s; want %s", got, failureDeliveryTerm)
	}
	given, found := intakeRecordOf(t, pool, d.consumerName, d.sent.Sequence)
	if !found || given.ID != open.ID || !given.GivenUp() || given.FailureClass != "" {
		t.Fatalf("failure once ownership is proved = %+v (found %t); want the same record superseded by known ownership", given, found)
	}
	// The last redelivery checks crash recovery before the handler records its failure.
	if len(reads) != 4 || reads[0] != d.sent.Sequence || reads[1] != d.sent.Sequence ||
		reads[2] != d.sent.Sequence || reads[3] != d.sent.Sequence {
		t.Fatalf("ownership reads = %v; want four reads of %d", reads, d.sent.Sequence)
	}
	assertFailureRecipientNotice(t, pool, d, "architect", "", given.EventID)
}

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
	// There are two claims of the dynamic role grader. Rebuilding the claim token from just
	// the issue and role would address the first claim, not the session this wake was for.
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

func TestAGivenUpIssueEventReachesTheIssuesArchitect(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedFailureRecipientIssue(t, pool)
	registerCaptureController(t, pool)
	const eventID = "dispatch-15"
	delivery := openFailureRecipientDelivery(t, pool, boundSpec(&lockedBuffer{}, 2, time.Nanosecond),
		dispatchConsumerName("CAPTURE"), failureRecipientSubject, capturedIssueUpdatedEnvelope(t))
	delivery.giveUpAfterRetry(t, pool, failureRecipientIssueHandler(t), eventID)
	assertFailureRecipientNotice(t, pool, delivery, "architect", "", eventID)
}

func TestAnUndecodableIssueEventReachesTheIssuesArchitect(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedFailureRecipientIssue(t, pool)
	registerCaptureController(t, pool)
	// This event has no readable envelope. The owner must come from the project-qualified subject.
	const subject = "notifications.dispatch.issue.CAPTURE.CAPTURE-3.issue.updated"
	delivery := openFailureRecipientDelivery(t, pool, consumerSpec(&lockedBuffer{}),
		dispatchConsumerName("CAPTURE"), subject, []byte(`{`))
	if got := delivery.apply(t, 1, handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
		t.Error("the undecodable event reached the handler")
		return Result{}, errAlwaysFails
	})); got != failureDeliveryTerm {
		t.Fatalf("the broker reported %s for the undecodable issue event, want %s", got, failureDeliveryTerm)
	}
	given, found := intakeRecordOf(t, pool, delivery.consumerName, delivery.sent.Sequence)
	if !found || !given.GivenUp() || given.Subject != subject || given.GiveUpReason != record.GiveUpUndecodable ||
		given.Deliveries != 1 || given.EventID != "" || string(given.Payload) != "{" || !strings.Contains(given.LastError, "decode Envoy envelope") {
		t.Fatalf("the record = %+v (found %t), want the malformed envelope given up at delivery 1 with no decoded ID", given, found)
	}
	assertFailureRecipientNotice(t, pool, delivery, "architect", "", "")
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
	})); got != failureDeliveryNak {
		t.Fatalf("the broker reported %s for an undecodable review, want NAK", got)
	}
	open, ok := intakeRecordOf(t, pool, d.consumerName, d.sent.Sequence)
	if !ok || open.GivenUp() || open.EndedDelivery != 1 || open.FailureClass != record.IntakeOwnerUnread ||
		string(open.Payload) != string(payload) || !strings.Contains(open.LastError, "review_id") {
		t.Fatalf("failure = %+v (found %t), want the original review with its decoding error in an open unread row", open, ok)
	}
	if notices := readFailureRecipientNotices(t, pool); len(notices) != 0 {
		t.Fatalf("malformed GitHub review queued notices: %+v; want none", notices)
	}
}

func TestAControllerReportRetriesOnlyIfItsRetainedPublicationMatches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project string
		sameKey       bool
		breakRead     bool
		want          string
	}{
		{"matching publish", "CAPTURE", true, false, failureDeliveryNak},
		{"publication read fails", "CAPTURE", true, true, failureDeliveryNak},
		{"same row ID with a different original publish key", "CAPTURE", false, false, failureDeliveryTerm},
		{"same publish key from another project", "OTHER", true, false, failureDeliveryTerm},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			pool := migratedPool(t)
			now := time.Now().UTC()
			const id int64 = 42
			key := record.OutboxPublishKey(id, now)
			retainedKey := key
			if !tc.sameKey {
				retainedKey = record.OutboxPublishKey(id, now.Add(-time.Minute))
			}
			batch, err := json.Marshal(map[string]any{"kind": "intake-gave-up", "key": retainedKey, "count": 2,
				"giveUps": []map[string]any{{"id": 7, "consumer": "dispatch", "subject": failureRecipientSubject},
					{"id": 8, "consumer": "dispatch", "subject": "notifications.dispatch.issue.CAPTURE-4.issue.updated"}}})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.RetainControllerNotice(ctx, store.NewPool(pool), tc.project, id, tc.project, batch, now); err != nil {
				t.Fatal(err)
			}
			const reportID = "report-for-a-controller-batch"
			data := editedJSON(t, envelopeJSON(t, reportID, "envoy", `{}`), func(fields map[string]any) {
				fields["dedupe_key"] = "envoy.dead-letter.legion-capture-controller.19"
				fields["source_dedupe_key"] = key
			})
			spec := boundSpec(&lockedBuffer{}, 2, time.Nanosecond)
			spec.ControllerReports = true
			d := openFailureRecipientDelivery(t, pool, spec, WakeConsumerName("CAPTURE"), controllerReportSubject("CAPTURE"), data)
			if tc.breakRead {
				if _, err := pool.Exec(ctx, `alter table published_controller_notices rename column payload to unavailable_payload`); err != nil {
					t.Fatalf("make the retained publication unreadable: %v", err)
				}
			}
			called := false
			if got := d.apply(t, 1, handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
				called = true
				if fact != (ControllerNoticeDeadLetter{Key: key}) {
					t.Errorf("handler received %#v, want report for %s", fact, key)
				}
				return Result{}, errors.New("cannot settle the retained controller publication")
			})); !called || got != tc.want {
				t.Fatalf("the report reached the handler: %t, broker settlement %q, want handler and %q", called, got, tc.want)
			}
			wantFailures := 0
			if tc.want == failureDeliveryNak && !tc.breakRead {
				wantFailures = 1
			}
			if failures := intakeRecords(t, pool); len(failures) != wantFailures || (wantFailures != 0 && failures[0].GivenUp()) {
				t.Fatalf("the report left unexpected intake records: %+v; want %d open failures", failures, wantFailures)
			}
			if notices := readFailureRecipientNotices(t, pool); len(notices) != 0 {
				t.Fatalf("the failed controller report queued notices: %+v", notices)
			}
		})
	}
}

func TestAnUnownedCrashRedeliveryClearsItsOpenFailureBeforeTermination(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const subject = "notifications.github.sjawhar.legion.pr.42"
	payload := githubEventEnvelope(t, "unowned-crash", map[string]any{
		"kind": "pr", "action": "opened", "number": "42", "head_ref": "legion/CAPTURE-999",
		"head_repo": "sjawhar/legion", "head_sha": "head-42", "base_ref": "main",
	})
	now := time.Now().UTC().Truncate(time.Microsecond)
	consumer := githubConsumerName("CAPTURE")
	first := newDelivery(t, consumer, subject, payload, 42, now.Add(-2*time.Hour))
	seedFailure(t, pool, record.IntakeMessage{Project: "CAPTURE", Consumer: consumer, Subject: subject,
		StreamSeq: 42, StoredAt: now.Add(-2 * time.Hour), Payload: payload, EventSource: "github", EventID: "github-inventory-unowned-crash"},
		1, 22, now.Add(-2*time.Hour))
	run := productionRun(t, pool, &lockedBuffer{}, nil)
	run.spec.ReadGitHubFailureOwner = func(context.Context, uint64, string) (dispatchwire.IntakeOwner, error) {
		return dispatchwire.IntakeOwner{Kind: dispatchwire.IntakeOwnerUnowned}, nil
	}
	last := first.deliveredAgain(23)
	failuresAtTerm := -1
	last.onTerm = func() { failuresAtTerm = len(intakeRecords(t, pool)) }
	consumeDelivery(testwait.Context(t), last, run, handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
		t.Error("the crash redelivery reached the handler again")
		return Result{}, errAlwaysFails
	}))
	if acks, terms, naks := last.asked(); acks != 0 || terms != 1 || len(naks) != 0 || failuresAtTerm != 0 {
		t.Fatalf("settlement = %d acknowledgements, %d terminations, naks %v, %d failures at Term; want one Term and no failure", acks, terms, naks, failuresAtTerm)
	}
}

func TestACrashAtTheRetryBoundDoesNotSettleUnreadGitHubOwnership(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedFailureRecipientIssue(t, pool)
	registerCaptureController(t, pool)
	const subject = "notifications.github.sjawhar.legion.pr.42"
	const event = "github-inventory-unread-crash"
	payload := githubEventEnvelope(t, "unread-crash", map[string]any{
		"kind": "pr", "action": "opened", "number": "42", "head_ref": "legion/CAPTURE-999",
		"head_repo": "sjawhar/legion", "head_sha": "head-42", "base_ref": "main",
	})
	now := time.Now().UTC().Truncate(time.Microsecond)
	consumer := githubConsumerName("CAPTURE")
	stored := now.Add(-2 * time.Hour)
	first := newDelivery(t, consumer, subject, payload, 42, stored)
	seedFailure(t, pool, record.IntakeMessage{Project: "CAPTURE", Consumer: consumer, Subject: subject,
		StreamSeq: 42, StoredAt: stored, Payload: payload, EventSource: "github", EventID: event}, 1, 22, stored)
	run := productionRun(t, pool, &lockedBuffer{}, clocktest.New(now))
	run.spec.GiveUpAfter = time.Nanosecond
	var reads int
	readable := false
	run.spec.ReadGitHubFailureOwner = func(_ context.Context, sequence uint64, id string) (dispatchwire.IntakeOwner, error) {
		if sequence != 42 || id != event {
			t.Fatalf("owner read = (%d, %q); want (42, %q)", sequence, id, event)
		}
		reads++
		if readable {
			return dispatchwire.IntakeOwner{Kind: dispatchwire.IntakeOwnerIssue, Issue: failureRecipientIssue}, nil
		}
		return dispatchwire.IntakeOwner{Kind: dispatchwire.IntakeOwnerUnread}, nil
	}
	handler := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
		t.Error("the crash-bound redelivery reached the handler")
		return Result{}, errAlwaysFails
	})
	unread := first.deliveredAgain(23)
	consumeDelivery(testwait.Context(t), unread, run, handler)
	acks, terms, naks := unread.asked()
	open, found := intakeRecordOf(t, pool, consumer, 42)
	if reads != 1 || acks != 0 || terms != 0 || len(naks) != 1 || !found || open.GivenUp() ||
		open.FailureClass != record.IntakeOwnerUnread || len(readFailureRecipientNotices(t, pool)) != 0 {
		t.Fatalf("unread crash: %d owner reads, %d acks, %d terms, naks %v, record %+v (found %t); want an open unread row, one NAK and no notice", reads, acks, terms, naks, open, found)
	}
	readable = true
	known := first.deliveredAgain(24)
	consumeDelivery(testwait.Context(t), known, run, handler)
	acks, terms, naks = known.asked()
	given, found := intakeRecordOf(t, pool, consumer, 42)
	if reads != 2 || acks != 0 || terms != 1 || len(naks) != 0 || !found || given.ID != open.ID ||
		given.GiveUpReason != record.GiveUpDidNotEnd || given.FailureClass != "" {
		t.Fatalf("known crash: %d owner reads, %d acks, %d terms, naks %v, record %+v (found %t); want the same row given up with proved ownership", reads, acks, terms, naks, given, found)
	}
	notices := readFailureRecipientNotices(t, pool)
	if len(notices) != 1 || notices[0].role != "architect" || notices[0].issue != failureRecipientIssue {
		t.Fatalf("known crash notices = %+v; want one architect notice", notices)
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
	// Make the first failure due for give-up. As in boundRun, set the age after spec normalization.
	delivery.run.spec.GiveUpAfter = 0

	// Keep the issue in this test's private database but make record.Store.Issue's read fail.
	// Dispatch read-back and its applied-sequence guard do not read issues.title.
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

// Pull one delivery at a time from the real durable so a retry cannot race the database checks.
// The broker advisory distinguishes Term from Ack, which advance the same acknowledgement floor.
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
	consumers, err := OpenConsumers(ctx, js, store.NewPool(pool), spec)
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
