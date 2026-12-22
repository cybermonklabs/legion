package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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

func putRetiredNoticeClaim(t *testing.T, sup *supervisor, pool *store.Pool, c supervise.Claim, keep bool) {
	t.Helper()
	st := openClaimsStore(t, pool)
	onTheClaimsStore(sup, st, keep)
	c.State = supervise.StateRetired
	if err := st.PutClaim(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	loadRetiredMachine(t, sup, c.Token)
	requireRetiredMachines(t, sup, keep)
}

func checkRetiredNoticeFallback(t *testing.T, outputs noticeTestOutputs, issue, words, alertKey string) {
	t.Helper()
	posts := outputs.requireCount(t, issue, 1)
	if !strings.Contains(posts[0], "so it is written here") || !strings.Contains(posts[0], words) {
		t.Fatalf("issue %s got %q, want the undelivered notice with %q", issue, posts[0], words)
	}
	_, alerts := outputs.alerts.state()
	if got := alerts[0]["key"]; got != "legion/LEGION/"+alertKey {
		t.Fatalf("fallback alert key = %q, want legion/LEGION/%s", got, alertKey)
	}
}

func retiredNoticeOutcome(t *testing.T, keep bool) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, true)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	token := mustClaimToken(t, "LEGION-1", claim.RoleArchitect)
	putRetiredNoticeClaim(t, sup, pool, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1",
		Role: claim.RoleArchitect, Session: "ses_arch"}, keep)
	publisher := &holderPublisher{}
	clock := outboxKeyTestTime()
	now := func() time.Time { return clock }
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
		project: "legion", now: now, coreNow: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint}
	outputs := captureNoticeOutputs(t, runner)

	// A dead letter without a matching owed notice cannot create a row.
	applyFact(t, pool, "envoy", "evt-expired", intake.NoticeReport{Kind: intake.NoticeReportExpired, Role: string(token),
		Key: "legion-outbox:78", At: clock, Report: "evt-expired"}, noticeReports{r: runner})
	if left := outboxRows(t, pool); left != 0 {
		t.Fatalf("keep=%t: unmatched dead letter queued %v, want no notice", keep, standingRows(t, pool))
	}
	outputs.requireCount(t, "LEGION-2", 0)

	// A legacy copy already in the outbox still falls back; it keeps its original undated identity.
	copied := record.Notice{Kind: "phase-finished", Role: claim.RoleReviewer, Phase: phase.Reviewing,
		Summary: "approved the head", Resends: 1, ResendOf: 78}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", copied, clock))
	runOnce(t, runner)
	runOnce(t, runner)
	if attempts, _ := publisher.snapshot(); attempts != 0 || outboxRows(t, pool) != 0 {
		t.Fatalf("keep=%t: made %d publishes and left %v; want no publish and the legacy copy finished", keep, attempts, standingRows(t, pool))
	}
	checkRetiredNoticeFallback(t, outputs, "LEGION-2", "approved the head", "outbox/78")
}

func TestEvictedArchitectNoticesMatchRetained(t *testing.T) {
	t.Parallel()
	t.Run("held", func(t *testing.T) { retiredNoticeOutcome(t, true) })
	t.Run("evicted", func(t *testing.T) { retiredNoticeOutcome(t, false) })
}

func retiredUpdateAskOutcome(t *testing.T, keep bool) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	token := mustClaimToken(t, "LEGION-209", claim.RoleTester)
	putRetiredNoticeClaim(t, sup, pool, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-209", Issue: "LEGION-209",
		Role: claim.RoleTester, Session: "ses_fixed", UpdateRound: "round-old"}, keep)
	logged := &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(logged, nil))
	publisher := &holderPublisher{}
	clock := outboxKeyTestTime()
	now := func() time.Time { return clock }
	runner := &outbox{log: log, pool: pool, records: records, dispatchProject: "LEGION", project: "legion", notices: publisher, supervisor: sup,
		now: now, coreNow: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint}
	outputs := captureNoticeOutputs(t, runner)
	ask := record.UpdateAsk{Role: claim.RoleTester, Round: "round-new", Pod: "pod", Text: "answer the round"}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-209", ask, clock))
	runOnce(t, runner)
	if attempts, _ := publisher.snapshot(); attempts != 0 || outboxRows(t, pool) != 0 {
		t.Fatalf("keep=%t: the stale ask made %d publishes and left %v, want no publish and the row finished", keep, attempts, standingRows(t, pool))
	}
	outputs.requireCount(t, "LEGION-209", 0)
	lines := loggedLines(t, logged.String(), "outbox update ask finished without a publish: the claim no longer records its round")
	if len(lines) != 1 || lines[0]["current"] != "round-old" || lines[0]["round"] != "round-new" {
		t.Fatalf("keep=%t: stale ask's end = %+v, want the one round-new ask dropped because the claim records round-old", keep, lines)
	}
}

func TestEvictedUpdateAskMatchesRetained(t *testing.T) {
	t.Parallel()
	t.Run("held", func(t *testing.T) { retiredUpdateAskOutcome(t, true) })
	t.Run("evicted", func(t *testing.T) { retiredUpdateAskOutcome(t, false) })
}

func retiredMergeForwardOutcome(t *testing.T, keep bool) {
	t.Helper()
	clock := time.Now().UTC()
	asked := &record.MergeForward{Head: "sha-1", Base: "main", Phase: phase.Testing, Why: record.ConflictCheckNotGreen, AskedAt: clock}
	publisher := &holderPublisher{}
	runner, sup, pool, _ := mergeForwardRunner(t, publisher, asked)
	runner.now = func() time.Time { return clock }
	runner.coreNow = runner.now
	outputs := captureNoticeOutputs(t, runner)
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	putRetiredNoticeClaim(t, sup, pool, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleImplementer, Session: "ses_fixed", Generation: 2}, keep)
	ask := record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: "sha-1", Base: "main",
		Phase: phase.Testing, PullRequest: 86, Why: record.ConflictCheckNotGreen}
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", ask, clock))
	id := mergeForwardRowID(t, pool)
	alertKey := fmt.Sprintf("outbox/%d/%d", id, rowCreatedAt(t, pool, id).UnixMicro())
	runOnce(t, runner)
	runOnce(t, runner)
	attempts, _ := publisher.snapshot()
	remaining := rowsOf(t, pool, record.OutboxKindMergeForward)
	var sent uint64
	if err := pool.QueryRow(t.Context(), `select coalesce((merge_forward->>'sentLaunch')::bigint, 0)
		from pull_requests where issue = 'LEGION-208' and merge_forward is not null`).Scan(&sent); err != nil {
		t.Fatalf("keep=%t: read the merge-forward record after fallback: %v", keep, err)
	}
	if attempts != 0 || remaining != 0 || sent != 0 {
		t.Fatalf("keep=%t: retired merge-forward ask made %d publishes, left %d rows and credited launch %d; want none", keep, attempts, remaining, sent)
	}
	checkRetiredNoticeFallback(t, outputs, "LEGION-208", ask.MessageOf("LEGION-208", record.PullRequest{Repo: "acme/widgets"}, false), alertKey)
}

func TestEvictedMergeForwardMatchesRetained(t *testing.T) {
	t.Parallel()
	t.Run("held", func(t *testing.T) { retiredMergeForwardOutcome(t, true) })
	t.Run("evicted", func(t *testing.T) { retiredMergeForwardOutcome(t, false) })
}

func retiredConflictOutcome(t *testing.T, keep bool) {
	t.Helper()
	ctx := t.Context()
	publisher := &holderPublisher{}
	runner, sup, pool, _ := mergeForwardRunner(t, publisher, nil)
	clock := time.Now().UTC()
	runner.now = func() time.Time { return clock }
	runner.coreNow = runner.now
	outputs := captureNoticeOutputs(t, runner)
	token := mustClaimToken(t, "LEGION-208", claim.RoleTester)
	putRetiredNoticeClaim(t, sup, pool, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleTester, Session: "ses_fixed", Generation: 2}, keep)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories, Clock: runner.now}, quietLogger(), workflowtest.Core)
	read := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1",
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
		Rules: &record.BaseRules{Required: []string{"ci"}}, ReadAt: clock.Add(-2 * time.Minute)}
	applyFact(t, pool, "github", "conflict-first", read, engine)
	read.ReadAt = read.ReadAt.Add(time.Minute)
	applyFact(t, pool, "github", "conflict-second", read, engine)
	var id int64
	if err := pool.QueryRow(ctx, `select id from outbox where issue = 'LEGION-208' and kind = 'role_message' and payload ? 'conflict'`).Scan(&id); err != nil {
		t.Fatalf("keep=%t: read the retired tester's queued conflict notice: %v", keep, err)
	}
	alertKey := fmt.Sprintf("outbox/%d/%d", id, rowCreatedAt(t, pool, id).UnixMicro())
	runOnce(t, runner)
	runOnce(t, runner)
	if attempts, _ := publisher.snapshot(); attempts != 0 || rowsOf(t, pool, record.OutboxKindRoleMessage) != 0 {
		t.Fatalf("keep=%t: retired conflict notice made %d publishes and left %v; want no publish and the row finished", keep, attempts, standingRows(t, pool))
	}
	checkRetiredNoticeFallback(t, outputs, "LEGION-208", "at sha-1 conflicts with main", alertKey)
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
	want := record.ConflictNoticeState{Head: "sha-1", Generation: 1, Phase: phase.Testing, Owner: token}
	if notice != want {
		t.Fatalf("keep=%t: the conflict notice record is %+v, want %+v: the tester owns the notice but no launch took it", keep, notice, want)
	}
}

func TestEvictedConflictNoticeMatchesRetained(t *testing.T) {
	t.Parallel()
	t.Run("held", func(t *testing.T) { retiredConflictOutcome(t, true) })
	t.Run("evicted", func(t *testing.T) { retiredConflictOutcome(t, false) })
}

// retiredNumberedConflictRole is the role the conflict notice's row executor names for a retired
// claim of a numbered agent, reviewer-2, whose slot names no role, with the claim's machine kept in
// memory where keep holds and evicted otherwise. The row's notice is one the workflow no longer
// owes (no record holds its issue), so the executor ends it at once, naming the recipient's role.
func retiredNumberedConflictRole(t *testing.T, keep bool) string {
	t.Helper()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	token := agentClaimToken(t, "LEGION-208", "reviewer-2")
	putRetiredNoticeClaim(t, sup, pool, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleReviewer, Session: "ses_reviewer_2", Generation: 2}, keep)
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
	held := retiredNumberedConflictRole(t, true)
	evicted := retiredNumberedConflictRole(t, false)
	if held != string(claim.RoleReviewer) || evicted != string(claim.RoleReviewer) {
		t.Fatalf("the numbered reviewer's conflict notice names role %q held and %q evicted, want %q both", held, evicted, claim.RoleReviewer)
	}
}
