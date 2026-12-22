package daemon

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	givenUpNoticeIssue = "LEGION-2"
	givenUpNoticeFirst = claim.Token("legion-legion-legion-2-grader")
	givenUpNoticeClaim = claim.Token("legion-legion-legion-2-grader-2")
	givenUpNoticeRole  = claim.Role("grader")
	givenUpNoticeTopic = notify.RoleTopicPrefix + string(givenUpNoticeClaim)
)

// The architect-only exception filter used to discard this report before writing a retry.
func TestAGivenUpEventFailedForwardRetriesItsExactClaim(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, records := givenUpNoticeStore(t)
	runner, listener := givenUpNoticeRunner(t, pool, records, time.Now)
	worker := givenUpNoticeWorker(supervise.StateWorking)
	if _, _, err := createPinnedForTest(t, runner.supervisor, ctx, worker, ""); err != nil {
		t.Fatalf("create the second grader: %v", err)
	}
	listener.holdBy(func() string { return worker.Session })
	original := givenUpNotice()
	enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, givenUpNoticeIssue, original, runner.now()))
	id := noticeRowID(t, runner.pool)
	key := rowKey(t, runner.pool, id)
	otherKey := fmt.Sprintf("legion-outbox:%d:%d", id, rowCreatedAt(t, runner.pool, id).UnixMicro()+1)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if _, sent := listener.snapshot(); len(sent) != 1 || sent[0].topic != givenUpNoticeTopic || sent[0].key != key {
		t.Fatalf("original publishes = %+v, want one to %s under %s", sent, givenUpNoticeTopic, key)
	}

	valid := laneReport{eventID: "failed-forward", reason: "delivery_failed", topic: givenUpNoticeTopic,
		summary: "event-given-up on LEGION-2", payload: original, key: key, recipient: worker.Session}
	for _, tc := range []struct {
		name  string
		alter func(*laneReport)
	}{
		{"first grader", func(r *laneReport) { r.topic = notify.RoleTopicPrefix + string(givenUpNoticeFirst) }},
		{"parent architect", func(r *laneReport) { r.topic = architectTopic(t, "LEGION-1") }},
		{"another issue", func(r *laneReport) { r.summary = "event-given-up on LEGION-3" }},
		{"another topic project", func(r *laneReport) { r.topic = notify.RoleTopicPrefix + "OTHER." + string(givenUpNoticeClaim) }},
		{"another token project", func(r *laneReport) {
			payload := original
			payload.Claim = "legion-other-legion-2-grader-2"
			r.payload, r.topic = payload, notify.RoleTopicPrefix+"LEGION."+string(payload.Claim)
		}},
		{"another store's key", func(r *laneReport) { r.key = otherKey }},
		{"ordinary notice on a worker topic", func(r *laneReport) {
			r.payload = record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
			r.summary = "pull-request-missing on LEGION-2"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := valid
			tc.alter(&report)
			payload, err := json.Marshal(report.payload)
			if err != nil {
				t.Fatal(err)
			}
			// Check identity before any report can mark the publish processed.
			_, accepted, err := runner.exceptionNotice(t.Context(), roleLaneException{
				OriginalTopic: report.topic, PayloadSummary: report.summary, Payload: string(payload), DedupeKey: report.key,
			})
			if err != nil || accepted {
				t.Fatalf("nonmatching exception accepted = %t, error = %v; want it ignored", accepted, err)
			}
		})
	}

	valid.topic = notify.RoleTopicPrefix + "LEGION." + string(givenUpNoticeClaim)
	if err := runner.rehold(ctx, valid.envelope(t)); err != nil {
		t.Fatalf("process matching failed-forward report: %v", err)
	}
	if got := queuedNotices(t, runner.pool); len(got) != 1 {
		t.Fatalf("matching failed-forward report queued %v, want one copy for the second grader", got)
	}
	var originalRow int64
	if err := runner.pool.QueryRow(ctx, `select (payload->>'resend_of')::bigint from outbox where kind = 'notice' and issue = $1`,
		givenUpNoticeIssue).Scan(&originalRow); err != nil || originalRow != id {
		t.Fatalf("queued retry names original row %d, %v; want %d", originalRow, err, id)
	}
	valid.eventID = "duplicate-failed-forward"
	valid.topic = givenUpNoticeTopic
	if err := runner.rehold(ctx, valid.envelope(t)); err != nil {
		t.Fatalf("process duplicate failed-forward report: %v", err)
	}
	if got := queuedNotices(t, runner.pool); len(got) != 1 {
		t.Fatalf("duplicate failed-forward report left %v, want the one existing copy", got)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	_, sent := listener.snapshot()
	if len(sent) != 2 || sent[1].topic != givenUpNoticeTopic || sent[1].key != key {
		t.Fatalf("publishes after the report = %+v, want just one retry to %s under %s", sent, givenUpNoticeTopic, key)
	}
	if retry := sent[1].payload.(record.Notice); retry.Kind != original.Kind || retry.Claim != givenUpNoticeClaim ||
		retry.Role != givenUpNoticeRole || retry.Resends != 1 || retry.ResendOf != 0 {
		t.Fatalf("retried notice = %+v, want one copy addressed to %s without the internal row reference", retry, givenUpNoticeClaim)
	}
}

// An architect-only pending-start lookup finishes the row even when the second grader's start
// is in Postgres. A lookup by role alone could instead wait for the first grader's start.
func TestAGivenUpEventWaitsForItsExactClaimsPersistedRestart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// The role's first claim is encoded by omitting the named claim on its start row.
		startClaim claim.Token
		wait       bool
	}{
		{name: "the first grader's restart"},
		{name: "the second grader's restart", startClaim: givenUpNoticeClaim, wait: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			now := time.Now().UTC().Truncate(time.Microsecond)
			pool, records := givenUpNoticeStore(t)
			claims := outboxTreeStore(t, pool)
			worker := givenUpNoticeWorker(supervise.StateFailed)
			if err := claims.PutClaim(ctx, worker); err != nil {
				t.Fatalf("persist the failed grader claim before restarting the daemon: %v", err)
			}
			enqueueOutbox(t, pool, records, mustOutboxRow(t, givenUpNoticeIssue, record.SuperviseRequest{
				Op: "start", Tree: worker.Tree, Role: givenUpNoticeRole, Claim: tc.startClaim, Generation: 1,
				Phase: phase.Planning, Task: "resume grading",
			}, now.Add(time.Hour)))
			enqueueOutbox(t, pool, records, mustOutboxRow(t, givenUpNoticeIssue, givenUpNotice(), now))
			runner, listener := givenUpNoticeRunner(t, pool, records, func() time.Time { return now })
			runner.supervisor.store = claims
			if _, ok := runner.supervisor.Machine(givenUpNoticeClaim); ok {
				t.Fatal("the restarted outbox must read the second grader's failed claim from Postgres")
			}
			listener.setAbsent(givenUpNoticeTopic)
			var id int64
			if err := runner.pool.QueryRow(ctx, `select id from outbox where kind = 'notice' and issue = $1`, givenUpNoticeIssue).Scan(&id); err != nil {
				t.Fatalf("read the notice row to retry: %v", err)
			}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if attempts, sent := listener.snapshot(); attempts != 1 || len(sent) != 0 {
				t.Fatalf("publish attempts = %d, successful publishes = %+v, want only a refusal from the second grader's topic", attempts, sent)
			}
			if got := queuedNotices(t, runner.pool); !tc.wait {
				if len(got) != 0 {
					t.Fatalf("queued notices = %v, want no retry for the first grader's start", got)
				}
				return
			} else if len(got) != 1 {
				t.Fatalf("queued notices = %v, want the notice to wait for the second grader's persisted start", got)
			}
			var lastError string
			if err := runner.pool.QueryRow(ctx, `select next_at, last_error from outbox where id = $1 and attempts = 1`, id).Scan(&now, &lastError); err != nil {
				t.Fatalf("read the waiting notice after the first attempt: %v", err)
			}
			if !strings.Contains(lastError, errNoticeWaits.Error()) || !strings.Contains(lastError, string(givenUpNoticeClaim)) {
				t.Fatalf("notice did not wait for its exact claim: %s", lastError)
			}

			// Persist the claim's return and let the retry run as soon as its own backoff expires.
			worker.State = supervise.StateReady
			if err := claims.PutClaim(ctx, worker); err != nil {
				t.Fatalf("persist the second grader's return: %v", err)
			}
			listener.setAbsent()
			listener.holdBy(func() string { return worker.Session })
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if attempts, sent := listener.snapshot(); attempts != 2 || len(sent) != 1 || sent[0].topic != givenUpNoticeTopic || sent[0].holder != worker.Session {
				t.Fatalf("publish attempts = %d, successful publishes = %+v, want the retry to %s on %s", attempts, sent, givenUpNoticeTopic, worker.Session)
			}
			if got := queuedNotices(t, runner.pool); len(got) != 0 {
				t.Fatalf("queued notices after delivery = %v, want none", got)
			}
		})
	}
}

func givenUpNoticeStore(t *testing.T) (*store.Pool, record.Store) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	return pool, records
}

func givenUpNoticeRunner(t *testing.T, pool *store.Pool, records record.Store, now func() time.Time) (*outbox, *holderPublisher) {
	t.Helper()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_architect")
	first := givenUpNoticeWorker(supervise.StateWorking)
	first.Token, first.Session = givenUpNoticeFirst, "ses_grader_1"
	if _, _, err := createPinnedForTest(t, sup, t.Context(), first, ""); err != nil {
		t.Fatalf("create the first grader: %v", err)
	}
	listener := &holderPublisher{}
	return &outbox{pool: pool, records: records, supervisor: sup, notices: listener, log: quietLogger(),
		project: "legion", dispatchProject: "LEGION", now: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}, listener
}

func givenUpNotice() record.Notice {
	return record.Notice{Kind: record.EventGivenUpNotice, Role: givenUpNoticeRole, Claim: givenUpNoticeClaim,
		Reason: "Legion could not process event wake-27. Read record 27 with legion intake."}
}

func givenUpNoticeWorker(state supervise.ClaimState) supervise.Claim {
	return supervise.Claim{Token: givenUpNoticeClaim, Project: "legion", Tree: "LEGION-1", Issue: givenUpNoticeIssue,
		Role: givenUpNoticeRole, Generation: 1, Session: "ses_grader_2", State: state}
}
