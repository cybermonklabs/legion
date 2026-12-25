package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const approvalHoldIssue = "LEGION-740"

type approvalBoard struct {
	dispatch.Client
	t     testing.TB
	mu    sync.Mutex
	basis *dispatch.WorkflowApprovalBasis
	read  int
}

func (b *approvalBoard) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.read++
	snapshot := dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Open: true, Status: "in_progress", Labeled: true, Revision: 1}
	if b.basis != nil {
		basis := *b.basis
		snapshot.Revision, snapshot.Approval = basis.Revision, &basis
	}
	return snapshot, nil
}

func (b *approvalBoard) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(b.t, "approvalBoard", key, id)
}

func (b *approvalBoard) says(basis *dispatch.WorkflowApprovalBasis) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.basis = basis
}

func (b *approvalBoard) reads() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.read
}

func approvalRequired(approved bool, revision int64) *dispatch.WorkflowApprovalBasis {
	return &dispatch.WorkflowApprovalBasis{Required: true, Approved: approved, Revision: revision,
		Cited: []dispatch.WorkflowApprovalInput{{ArtifactID: "artifact-740", Name: "spec", Version: 2}}}
}

type approvalHoldRig struct {
	t      *testing.T
	ctx    context.Context
	pool   *store.Pool
	board  *approvalBoard
	runner *outbox
	rt     *fake.Runtime
	clock  time.Time
}

type approvalStartRow struct {
	id        int64
	attempts  int
	nextAt    time.Time
	lastError string
}

func newApprovalHoldRig(t *testing.T, basis *dispatch.WorkflowApprovalBasis) *approvalHoldRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	r := &approvalHoldRig{t: t, ctx: context.Background(), pool: pool, board: &approvalBoard{t: t, basis: basis}, rt: rt,
		clock: time.Now().UTC()}
	r.runner = &outbox{log: jsonLogger(&syncBuffer{}), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup,
		dispatch: r.board, trees: outboxTreeStore(t, pool, approvalHoldIssue), tokens: outboxTokens{}, project: "legion",
		stateDir: t.TempDir(), notices: &holderPublisher{}, now: func() time.Time { return r.clock },
		acts: outboxActs{provision: func(_ context.Context, request workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + request.Issue}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return r.clock },
	}
	putOutboxIssue(t, pool, records, record.Issue{Key: approvalHoldIssue, Tree: approvalHoldIssue, Rank: "U", Repo: "acme/widgets",
		DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Title: approvalHoldIssue, Phase: phase.Planning,
		Generation: 1, Status: "in_progress"})
	start := record.SuperviseRequest{Op: "start", Tree: approvalHoldIssue, Role: claim.RolePlanner, Generation: 1,
		Phase: phase.Planning, Entry: 1, Task: "Plan it."}
	if err := store.Transact(r.ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: approvalHoldIssue, Role: claim.RolePlanner}); err != nil {
			return err
		}
		if _, err := recordtest.SeedEntry(ctx, tx, records, approvalHoldIssue, claim.RolePlanner,
			record.RunEntry{Entry: 1, Task: start.Task, From: phase.Admitted}, r.clock); err != nil {
			return err
		}
		return records.Enqueue(ctx, tx, mustOutboxRow(t, approvalHoldIssue, start, r.clock))
	}); err != nil {
		t.Fatalf("record the first phase of %s and queue its start: %v", approvalHoldIssue, err)
	}
	return r
}

func (r *approvalHoldRig) pass() {
	r.t.Helper()
	if err := r.runner.RunOnce(r.ctx); err != nil {
		r.t.Fatalf("the outbox's pass over its due rows: %v", err)
	}
}

func (r *approvalHoldRig) spawns() int { return len(r.rt.CallsOf("Spawn")) }

func (r *approvalHoldRig) starts() []approvalStartRow {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id, attempts, next_at, last_error from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' order by id`, approvalHoldIssue)
	if err != nil {
		r.t.Fatalf("read the start rows of %s: %v", approvalHoldIssue, err)
	}
	starts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (approvalStartRow, error) {
		var held approvalStartRow
		err := row.Scan(&held.id, &held.attempts, &held.nextAt, &held.lastError)
		return held, err
	})
	if err != nil {
		r.t.Fatalf("read the start rows of %s: %v", approvalHoldIssue, err)
	}
	return starts
}

func (r *approvalHoldRig) heldOnce(what string) approvalStartRow {
	r.t.Helper()
	held := r.starts()
	if spawns := r.spawns(); spawns != 0 || len(held) != 1 {
		r.t.Fatalf("%s: %d processes started and start rows %+v; want no process and the one start row kept", what, spawns, held)
	}
	if held[0].attempts != 1 || !strings.Contains(held[0].lastError, "waits for Dispatch") || !held[0].nextAt.After(r.clock) {
		r.t.Fatalf("%s: the start row is %+v; want it retried later on its first attempt's wait for Dispatch", what, held[0])
	}
	return held[0]
}

func TestAFirstPhaseStartATimerRunsWaitsForTheApprovalDispatchRequires(t *testing.T) {
	t.Parallel()
	r := newApprovalHoldRig(t, approvalRequired(false, 3))

	r.pass()
	held := r.heldOnce("Dispatch requires approval of the cited documents and shows none")
	if reads := r.board.reads(); reads != 1 {
		t.Fatalf("Dispatch's workflow was read %d times, want once", reads)
	}

	r.board.says(approvalRequired(true, 4))
	r.clock = held.nextAt
	r.pass()

	if spawns, left := r.spawns(), r.starts(); spawns != 1 || len(left) != 0 {
		t.Fatalf("once Dispatch shows the approval, the held row's retry started %d processes and left start rows %+v; want one process and no row", spawns, left)
	}
}

func TestAFirstPhaseStartWaitsWhileDispatchStatesNoApproval(t *testing.T) {
	t.Parallel()
	r := newApprovalHoldRig(t, nil)

	r.pass()

	r.heldOnce("Dispatch's workflow holds no approval fact")
}
