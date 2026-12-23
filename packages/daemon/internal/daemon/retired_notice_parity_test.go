package daemon

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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

type overMergeForwardResult struct {
	attempts   int
	remaining  int
	sentLaunch uint64
	why        string
}

func overMergeForwardOutcome(t *testing.T, keep bool) overMergeForwardResult {
	t.Helper()
	ctx := context.Background()
	asked := &record.MergeForward{Head: "sha-1", Base: "main", Phase: phase.Testing, Why: record.ConflictCheckNotGreen, AskedAt: time.Now()}
	publisher := &holderPublisher{}
	runner, sup, pool, logs := mergeForwardRunner(t, publisher, asked)
	st := openClaimsStore(t, pool)
	onTheClaimsStore(sup, st, keep)
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	putOverClaim(t, st, pool, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer,
		Session: "ses_fixed", Generation: 2})
	loadOverMachine(t, sup, token)
	requireOverMachines(t, sup, keep)
	ask := record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: "sha-1", Base: "main",
		Phase: phase.Testing, PullRequest: 86, Why: record.ConflictCheckNotGreen}
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", ask, time.Now().Add(-time.Minute)))
	drainAt(t, runner, 0, "the over implementer's ask")
	attempts, _ := publisher.snapshot()
	lines := loggedLines(t, logs.String(), mergeForwardLeftLine)
	if len(lines) != 1 {
		t.Fatalf("keep=%t: merge-forward end lines = %v, want one", keep, lines)
	}
	var sent uint64
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := runner.records.PullRequestByNumber(ctx, tx, "acme/widgets", 86)
		if err != nil {
			return err
		}
		if pr == nil || pr.MergeForward == nil {
			return errors.New("the merge-forward record is missing")
		}
		sent = pr.MergeForward.SentLaunch
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	why, _ := lines[0]["why"].(string)
	return overMergeForwardResult{attempts: attempts, remaining: outboxRows(t, pool), sentLaunch: sent, why: why}
}

func TestEvictedMergeForwardMatchesRetained(t *testing.T) {
	t.Parallel()
	retained := overMergeForwardOutcome(t, true)
	evicted := overMergeForwardOutcome(t, false)
	if retained != evicted {
		t.Fatalf("retained: %+v; evicted: %+v", retained, evicted)
	}
	if evicted.attempts != 0 || evicted.remaining != 0 || evicted.sentLaunch != 0 || !strings.Contains(evicted.why, "left the workflow") {
		t.Fatalf("over merge-forward ask = %+v, want no publish, no row, no credited launch and the end of an issue that left the workflow", evicted)
	}
}

type overConflictResult struct {
	attempts  int
	remaining int
	notice    record.ConflictNoticeState
	role      string
}

func overConflictOutcome(t *testing.T, keep bool) overConflictResult {
	t.Helper()
	ctx := context.Background()
	publisher := &holderPublisher{}
	runner, sup, pool, logs := mergeForwardRunner(t, publisher, nil)
	st := openClaimsStore(t, pool)
	onTheClaimsStore(sup, st, keep)
	token := mustClaimToken(t, "LEGION-208", claim.RoleTester)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	read := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1",
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
		Rules: &record.BaseRules{Required: []string{"ci"}}, ReadAt: time.Now().Add(-2 * time.Minute)}
	applyFact(t, pool, "github", "conflict-first", read, engine)
	read.ReadAt = read.ReadAt.Add(time.Minute)
	applyFact(t, pool, "github", "conflict-second", read, engine)
	putOverClaim(t, st, pool, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleTester,
		Session: "ses_fixed", Generation: 2})
	loadOverMachine(t, sup, token)
	requireOverMachines(t, sup, keep)
	drainAt(t, runner, 0, "the over tester's conflict notice")
	attempts, _ := publisher.snapshot()
	lines := loggedLines(t, logs.String(), "outbox conflict notice finished undelivered: the workflow no longer owes it")
	if len(lines) != 1 {
		t.Fatalf("keep=%t: conflict end lines = %v, want one", keep, lines)
	}
	var notice record.ConflictNoticeState
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := runner.records.PullRequestByNumber(ctx, tx, "acme/widgets", 86)
		if err != nil {
			return err
		}
		if pr == nil || pr.ConflictNotice == nil {
			return errors.New("the conflict notice record is missing")
		}
		notice = *pr.ConflictNotice
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	role, _ := lines[0]["role"].(string)
	return overConflictResult{attempts: attempts, remaining: outboxRows(t, pool), notice: notice, role: role}
}

func TestEvictedConflictNoticeMatchesRetained(t *testing.T) {
	t.Parallel()
	retained := overConflictOutcome(t, true)
	evicted := overConflictOutcome(t, false)
	if retained != evicted {
		t.Fatalf("retained: %+v; evicted: %+v", retained, evicted)
	}
	if evicted.attempts != 0 || evicted.notice.Delivered || evicted.notice.SentLaunch != 0 || evicted.role != string(claim.RoleTester) {
		t.Fatalf("over conflict notice = %+v, want no publish, no credited launch and the tester's role on the end", evicted)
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

// A conflict notice's recipient is judged by its claim's role (recipientRole), whether the daemon
// holds the claim's machine or evicted it and reads the stored claim. A numbered agent's slot
// (reviewer-2) names no role, so a reader that fell back to the slot's name once the machine left
// memory would name the role reviewer-2.
func TestANumberedAgentsConflictNoticeNamesItsRoleHeldOrEvicted(t *testing.T) {
	t.Parallel()
	held := overNumberedConflictRole(t, true)
	evicted := overNumberedConflictRole(t, false)
	if held != string(claim.RoleReviewer) || evicted != string(claim.RoleReviewer) {
		t.Fatalf("the numbered reviewer's conflict notice names role %q held and %q evicted, want %q both", held, evicted, claim.RoleReviewer)
	}
}
