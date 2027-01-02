package intake

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	gitHubPullRequestSubject = "notifications.github.acme.widgets.pull_request"
	architectSession         = "ses_architect"
	architectClaim           = "legion-capture-capture-3-architect"
)

// No intake consumer reads a GitHub subject and decodeMessage refuses one, so no fact of a GitHub
// event names a Legion issue: no Legion issue owns it. Each way its failure can end drops it at once,
// with no record, no notice and no retry, though the project records CAPTURE-3 and its architect.
func TestAGitHubEventNoLegionIssueOwnsIsDroppedAtOnce(t *testing.T) {
	t.Parallel()
	first := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	data := envelopeJSON(t, "github-delivery-42", "github", `{"action":"opened","number":42}`)
	failOnce := func(ctx context.Context, run consumerRun, d *fakeDelivery) {
		run.failed(ctx, d, &d.metadata, decodedMessage{Source: "github", EventID: "github-delivery-42"},
			nakOutcome("handle the GitHub event", "nak the GitHub event", errAlwaysFails))
	}
	for _, tc := range []struct {
		name  string
		bound bool
		end   func(ctx context.Context, run consumerRun, d *fakeDelivery)
	}{
		{name: "undecodable", end: func(ctx context.Context, run consumerRun, d *fakeDelivery) { consumeDelivery(ctx, d, run) }},
		{name: "first failure", end: failOnce},
		{name: "at the bound", bound: true, end: failOnce},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedArchitect(t, pool)
			logs := &lockedBuffer{}
			run := productionRun(t, pool, logs, clocktest.New(first))
			if tc.bound {
				run.spec.GiveUpDeliveries, run.spec.GiveUpAfter = 1, 0
			}
			queued := outboxRows(t, pool)
			delivery := newDelivery(t, githubConsumerName("CAPTURE"), gitHubPullRequestSubject, data, 42, first)
			tc.end(t.Context(), run, delivery)
			if acks, terms, naks := delivery.asked(); acks != 0 || terms != 1 || len(naks) != 0 {
				t.Errorf("the GitHub event asked %d acks, %d terms and naks %v, want one term and no retry", acks, terms, naks)
			}
			requireNothingKept(t, pool, queued)
			requireLogLine(t, logs, droppedFailedEventLine, "subject="+gitHubPullRequestSubject)
		})
	}
	t.Run("swept", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		seedArchitect(t, pool)
		logs := &lockedBuffer{}
		run := productionRun(t, pool, logs, clocktest.New(first.Add(time.Minute)))
		open := seedOpenFailure(t, pool, record.IntakeMessage{Project: "CAPTURE", Consumer: githubConsumerName("CAPTURE"),
			Subject: gitHubPullRequestSubject, StreamSeq: 42, StoredAt: first, Payload: data, EventSource: "github", EventID: "github-delivery-42"}, first)
		queued := outboxRows(t, pool)
		sweep := &failureSweep{spec: run.spec, pool: run.pool}
		if err := sweep.giveUpPassed(t.Context(), []int64{open.ID}, first.Add(time.Second), 42); err != nil {
			t.Fatalf("the sweep of the open failure: %v", err)
		}
		requireNothingKept(t, pool, queued)
		requireLogLine(t, logs, droppedFailedEventLine, "subject="+gitHubPullRequestSubject)
	})
}

// A GitHub event reaches a Legion agent as a hand-off to the agent's session, on the daemon's own
// subject. The agent it was for owns it, so its give-up keeps its record and is told to that agent,
// here the architect of CAPTURE-3. This is the control of the case above: the same give-ups of an
// event from GitHub, which the daemon can map to an owner.
func TestAGitHubEventHandedToAnArchitectIsToldWhenGivenUp(t *testing.T) {
	t.Parallel()
	first := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	consumer := handoffConsumerName(captureToken)
	subject := listenerwire.LegionHandoffSubject(captureToken, architectSession)
	data, err := json.Marshal(Handoff{OriginalTopic: gitHubPullRequestSubject, TargetSession: architectSession, RoleToken: architectClaim,
		Project: captureToken, Envelope: HandoffEnvelope{EventID: "github-delivery-7", Source: "github", SourceEventID: "delivery-7",
			Topic: gitHubPullRequestSubject, DedupeKey: "github.delivery-7", IssuedAt: 1, PayloadSummary: "pull request 42 opened",
			TraceID: "trace-7", GithubEvent: "pull_request"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		reason record.IntakeGiveUpReason
	}{
		{name: "at the bound", reason: record.GiveUpBound},
		{name: "swept", reason: record.GiveUpConsumerMovedPast},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedArchitect(t, pool)
			logs := &lockedBuffer{}
			if tc.reason == record.GiveUpBound {
				run := boundRun(t, pool, logs, clocktest.New(first))
				delivery := newDelivery(t, consumer, subject, data, 7, first)
				run.failed(t.Context(), delivery, &delivery.metadata, decodedMessage{Source: "github", EventID: "github-delivery-7"},
					nakOutcome("hand-off not recorded; it is delivered again", "nak hand-off", errAlwaysFails))
				if acks, terms, naks := delivery.asked(); acks != 0 || terms != 1 || len(naks) != 0 {
					t.Fatalf("the hand-off asked %d acks, %d terms and naks %v, want one term at the bound", acks, terms, naks)
				}
			} else {
				run := productionRun(t, pool, logs, clocktest.New(first.Add(time.Minute)))
				open := seedOpenFailure(t, pool, record.IntakeMessage{Project: "CAPTURE", Consumer: consumer, Subject: subject, StreamSeq: 7,
					StoredAt: first, Payload: data, EventSource: "github", EventID: "github-delivery-7"}, first)
				sweep := &failureSweep{spec: run.spec, pool: run.pool}
				if err := sweep.giveUpPassed(t.Context(), []int64{open.ID}, first.Add(time.Second), 7); err != nil {
					t.Fatalf("the sweep of the open failure: %v", err)
				}
			}
			if given, found := intakeRecordOf(t, pool, consumer, 7); !found || !given.GivenUp() || given.GiveUpReason != tc.reason {
				t.Fatalf("the hand-off's record = %+v (found %t), want it kept, given up as %q", given, found, tc.reason)
			}
			var notices int
			var issue, role, claimed string
			if err := pool.QueryRow(t.Context(), `select count(*), coalesce(max(issue), ''), coalesce(max(payload->>'role'), ''),
				coalesce(max(payload->>'claim'), '') from outbox where kind = 'notice' and payload->>'kind' = 'event-given-up'`).
				Scan(&notices, &issue, &role, &claimed); err != nil {
				t.Fatal(err)
			}
			if notices != 1 || issue != "CAPTURE-3" || role != "architect" || claimed != architectClaim {
				t.Fatalf("queued %d give-up notices, to %q as %q by claim %q; want one to CAPTURE-3's architect, claim %s",
					notices, issue, role, claimed, architectClaim)
			}
		})
	}
}

// seedArchitect records CAPTURE-3 as a Legion tree root with an architect working in ses_architect.
func seedArchitect(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedGiveUpIssue(t, pool)
	if _, err := pool.Exec(t.Context(), `insert into claims
		(token, project, tree, issue, role, generation, session, session_file, state, serving_generation,
		 launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'capture', 'CAPTURE-3', 'CAPTURE-3', 'architect', 1, $2, '/sessions/architect.jsonl', 'working', 1, 0, 0, 0, 0)`,
		architectClaim, architectSession); err != nil {
		t.Fatal(err)
	}
}

func seedOpenFailure(t *testing.T, pool *pgxpool.Pool, message record.IntakeMessage, first time.Time) record.IntakeFailure {
	t.Helper()
	seedFailure(t, pool, message, 1, 1, first)
	open, found := intakeRecordOf(t, pool, message.Consumer, message.StreamSeq)
	if !found || open.GivenUp() {
		t.Fatalf("UNKNOWN: the seeded failure reads %+v (found %t), no open failure, so the sweep has nothing to give up", open, found)
	}
	return open
}

func outboxRows(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox`).Scan(&rows); err != nil {
		t.Fatalf("count the outbox rows: %v", err)
	}
	return rows
}

// requireNothingKept fails unless the dropped event left no intake record and queued no outbox row
// beyond the queued rows there before it.
func requireNothingKept(t *testing.T, pool *pgxpool.Pool, queued int) {
	t.Helper()
	if records := intakeRecords(t, pool); len(records) != 0 {
		t.Errorf("the dropped event left the intake records %+v, want none", records)
	}
	if rows := outboxRows(t, pool); rows != queued {
		t.Errorf("the dropped event queued %d outbox rows, want none", rows-queued)
	}
}
