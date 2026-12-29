package daemon

import (
	"bytes"
	"context"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type overNoticeResult struct {
	queued    []string
	remaining int
	delivered int
	log       string
}

func overNoticeOutcome(t *testing.T, keep bool) overNoticeResult {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, true)
	st := openClaimsStore(t, pool)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, keep)
	token := mustClaimToken(t, "LEGION-1", claim.RoleArchitect)
	putOverClaim(t, st, pool, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleArchitect, Session: "ses_arch"})
	loadOverMachine(t, sup, token)
	requireOverMachines(t, sup, keep)
	var logged bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}))
	publisher := &holderPublisher{}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	runner := &outbox{log: log, pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
		project: "legion", now: func() time.Time { return now }}
	notice := record.Notice{Kind: "phase-finished", Role: claim.RoleReviewer, Phase: phase.Reviewing, Summary: "approved the head"}
	report := laneReport{"evt-exception", "delivery_failed", architectTopic(t, "LEGION-1"), "phase-finished on LEGION-2", notice, "legion-outbox:78", "ses_arch"}
	if err := runner.rehold(ctx, report.envelope(t)); err != nil {
		t.Fatal(err)
	}
	queued := queuedNotices(t, pool)
	copied := notice
	copied.Resends, copied.ResendOf = 1, 78
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", copied, now))
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	_, delivered := publisher.snapshot()
	return overNoticeResult{queued: queued, remaining: outboxRows(t, pool), delivered: len(delivered), log: logged.String()}
}

func TestEvictedArchitectNoticesMatchRetained(t *testing.T) {
	t.Parallel()
	retained := overNoticeOutcome(t, true)
	evicted := overNoticeOutcome(t, false)
	if !reflect.DeepEqual(retained, evicted) {
		t.Fatalf("retained: %+v\nevicted: %+v", retained, evicted)
	}
	if len(evicted.queued) != 0 || evicted.remaining != 0 || evicted.delivered != 0 {
		t.Fatalf("the over architect's notice was not ended undelivered: %+v", evicted)
	}
}

func overUpdateAskOutcome(t *testing.T, keep bool) (string, int) {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st := openClaimsStore(t, pool)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, keep)
	putOutboxIssue(t, pool, record.NewStore(), runningRoot("LEGION-209", phase.Implementing))
	token := mustClaimToken(t, "LEGION-209", claim.RoleTester)
	putOverClaim(t, st, pool, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-209", Issue: "LEGION-209", Role: claim.RoleTester,
		Session: "ses_fixed", UpdateRound: "round-old"})
	loadOverMachine(t, sup, token)
	requireOverMachines(t, sup, keep)
	var logged bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}))
	publisher := &holderPublisher{}
	runner := &outbox{log: log, project: "legion", notices: publisher, supervisor: sup}
	row := record.OutboxRow{ID: 42, Issue: "LEGION-209"}
	ask := record.UpdateAsk{Role: claim.RoleTester, Round: "round-new", Pod: "pod", Text: "answer the round"}
	if err := runner.updateAsk(ctx, row, ask); err != nil {
		t.Fatal(err)
	}
	attempts, _ := publisher.snapshot()
	return logged.String(), attempts
}

func TestEvictedUpdateAskMatchesRetained(t *testing.T) {
	t.Parallel()
	retained, retainedAttempts := overUpdateAskOutcome(t, true)
	evicted, evictedAttempts := overUpdateAskOutcome(t, false)
	if retained != evicted || retainedAttempts != evictedAttempts {
		t.Fatalf("retained: %q, %d publishes; evicted: %q, %d publishes", retained, retainedAttempts, evicted, evictedAttempts)
	}
	if evictedAttempts != 0 || !strings.Contains(evicted, "current=round-old") {
		t.Fatalf("over ask: %q, %d publishes; want the stored round and no publish", evicted, evictedAttempts)
	}
}

func TestEvictedConflictNoticeMatchesRetained(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		keep bool
	}{
		{name: "retained", keep: true},
		{name: "evicted", keep: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const issue = "LEGION-208"
			publisher := &holderPublisher{}
			runner, sup, pool, logs := conflictNoticeRunner(t, publisher)
			st := openClaimsStore(t, pool)
			onTheClaimsStore(sup, st, tc.keep)
			token := mustClaimToken(t, issue, claim.RoleTester)
			pr, payload := recordConflictDelivery(t, runner, token)
			enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, issue, payload, time.Now().Add(-time.Minute)))
			row := soleConflictNoticeRow(t, runner, issue)
			if row.ID == int64(pr.Number) {
				t.Fatalf("fixture: outbox row ID %d equals pull request number %d", row.ID, pr.Number)
			}
			putOverClaim(t, st, pool, supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue,
				Role: claim.RoleTester, Session: "ses_fixed", Generation: 2})
			loadOverMachine(t, sup, token)
			requireOverMachines(t, sup, tc.keep)

			drainAt(t, runner, 0, "settle the over tester's saved conflict notice")
			if rows := roleMessageRows(t, pool, issue); len(rows) != 0 {
				t.Fatalf("terminal conflict row %d left %+v pending, want the exact row settled with no successor", row.ID, rows)
			}
			if attempts, _ := publisher.snapshot(); attempts != 0 {
				t.Fatalf("terminal conflict row %d made %d publish attempts, want zero", row.ID, attempts)
			}
			if got, want := readConflictNoticeState(t, runner, pr), *pr.ConflictNotice; got != want {
				t.Fatalf("terminal conflict row %d left notice %+v, want %+v without delivery or launch credit", row.ID, got, want)
			}
			lines := loggedLines(t, logs.String(), "outbox conflict notice finished undelivered: the workflow no longer owes it")
			if len(lines) != 1 || lines[0]["row"] != float64(row.ID) || lines[0]["issue"] != issue ||
				lines[0]["role"] != string(claim.RoleTester) || lines[0]["head"] != pr.HeadSHA {
				t.Fatalf("conflict end lines = %v, want one for row %d on %s naming the tester and head %s", lines, row.ID, issue, pr.HeadSHA)
			}
		})
	}
}

func overNumberedConflictRole(t *testing.T, keep bool) string {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st := openClaimsStore(t, pool)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, keep)
	putOutboxIssue(t, pool, record.NewStore(), runningRoot("LEGION-208", phase.Implementing))
	token := agentClaimToken(t, "LEGION-208", "reviewer-2")
	putOverClaim(t, st, pool, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleReviewer, Session: "ses_reviewer_2", Generation: 2})
	loadOverMachine(t, sup, token)
	requireOverMachines(t, sup, keep)
	logs := &syncBuffer{}
	runner := &outbox{log: slog.New(slog.NewJSONHandler(logs, nil)), pool: pool, records: record.NewStore(), supervisor: sup,
		project: "legion", now: time.Now}
	payload := record.RoleMessage{Role: string(token), Conflict: &record.ConflictDelivery{Generation: 1, Phase: phase.Reviewing,
		Repo: "acme/widgets", Number: 86, Head: "sha-1"}}
	if err := runner.conflictRoleMessage(ctx, record.OutboxRow{ID: 7, Issue: "LEGION-208"}, payload); err != nil {
		t.Fatalf("keep=%t: the conflict notice: %v", keep, err)
	}
	lines := loggedLines(t, logs.String(), "outbox conflict notice finished undelivered: the workflow no longer owes it")
	if len(lines) != 1 {
		t.Fatalf("keep=%t: conflict end lines = %v, want one", keep, lines)
	}
	role, _ := lines[0]["role"].(string)
	return role
}

func TestANumberedAgentsConflictNoticeNamesItsRoleHeldOrEvicted(t *testing.T) {
	t.Parallel()
	held := overNumberedConflictRole(t, true)
	evicted := overNumberedConflictRole(t, false)
	if held != string(claim.RoleReviewer) || evicted != string(claim.RoleReviewer) {
		t.Fatalf("the numbered reviewer's conflict notice names role %q held and %q evicted, want %q both", held, evicted, claim.RoleReviewer)
	}
}
