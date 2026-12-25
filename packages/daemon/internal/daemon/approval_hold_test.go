package daemon

import (
	"context"
	"encoding/json"
	"errors"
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
	fail  bool
	read  int
}

func (b *approvalBoard) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.read++
	if b.fail {
		return dispatch.WorkflowSnapshot{}, errors.New("connection reset")
	}
	snapshot := dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Open: true, Status: "in_progress", Labeled: true, Revision: 1,
		Plan: &dispatch.WorkflowPlan{ID: "plan-740", Generation: 1, Source: "owner"}}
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
	w      *workflowRuntime
	rt     *fake.Runtime
	clock  time.Time
}

type approvalStartRow struct {
	id        int64
	attempts  int
	nextAt    time.Time
	lastError string
}

func (a approvalStartRow) same(b approvalStartRow) bool {
	return a.id == b.id && a.attempts == b.attempts && a.nextAt.Equal(b.nextAt) && a.lastError == b.lastError
}

type approvalStart struct {
	role     claim.Role
	at, from phase.Phase
}

var (
	implementationStart = approvalStart{role: claim.RoleImplementer, at: phase.Implementing, from: phase.Planning}
	planningStart       = approvalStart{role: claim.RolePlanner, at: phase.Planning, from: phase.Admitted}
)

const approvalHeldText = "waits on Dispatch's approval fact"

func newApprovalHoldRig(t *testing.T, at approvalStart, basis *dispatch.WorkflowApprovalBasis) *approvalHoldRig {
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
	r.w = &workflowRuntime{pool: pool, bootStore: openOutboxStore(t, pool), records: records, dispatch: r.board,
		dispatchProject: "LEGION", projectID: "legion", log: quietLogger(), now: func() time.Time { return r.clock }}
	putOutboxIssue(t, pool, records, record.Issue{Key: approvalHoldIssue, Tree: approvalHoldIssue, Rank: "U", Repo: "acme/widgets",
		DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Title: approvalHoldIssue, Phase: at.at,
		Generation: 1, Status: "in_progress"})
	start := record.SuperviseRequest{Op: "start", Tree: approvalHoldIssue, Role: at.role, Generation: 1,
		Phase: at.at, Entry: 1, Task: "Work it."}
	if err := store.Transact(r.ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: approvalHoldIssue, Role: at.role}); err != nil {
			return err
		}
		if _, err := recordtest.SeedEntry(ctx, tx, records, approvalHoldIssue, at.role,
			record.RunEntry{Entry: 1, Task: start.Task, From: at.from}, r.clock); err != nil {
			return err
		}
		return records.Enqueue(ctx, tx, mustOutboxRow(t, approvalHoldIssue, start, r.clock))
	}); err != nil {
		t.Fatalf("record %s's %s at %s and queue its start: %v", approvalHoldIssue, at.role, at.at, err)
	}
	return r
}

func (r *approvalHoldRig) pass() {
	r.t.Helper()
	if err := r.runner.RunOnce(r.ctx); err != nil {
		r.t.Fatalf("the outbox's pass over its due rows: %v", err)
	}
}

func (r *approvalHoldRig) wake() {
	r.t.Helper()
	snapshot, err := r.board.WorkflowSnapshot(r.ctx, approvalHoldIssue)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.w.applyTaskSnapshot(r.ctx, snapshot, nil, nil); err != nil {
		r.t.Fatalf("the task engine's apply of %s's snapshot: %v", approvalHoldIssue, err)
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

func (r *approvalHoldRig) heldFor(id int64) string {
	r.t.Helper()
	var name string
	if err := r.pool.QueryRow(r.ctx, `select held_for from outbox where id = $1`, id).Scan(&name); err != nil {
		r.t.Fatalf("read the hold name of row %d: %v", id, err)
	}
	return name
}

func (r *approvalHoldRig) heldOnce(what string) approvalStartRow {
	r.t.Helper()
	held := r.starts()
	if spawns := r.spawns(); spawns != 0 || len(held) != 1 {
		r.t.Fatalf("%s: %d processes started and start rows %+v; want no process and the one start row kept", what, spawns, held)
	}
	if held[0].attempts != 1 || !strings.Contains(held[0].lastError, approvalHeldText) || !held[0].nextAt.After(r.clock) {
		r.t.Fatalf("%s: the start row is %+v; want it held on its first attempt's wait on Dispatch's approval fact", what, held[0])
	}
	return held[0]
}

func (r *approvalHoldRig) keeps(what string, held approvalStartRow) {
	r.t.Helper()
	if left := r.starts(); r.spawns() != 0 || len(left) != 1 || !left[0].same(held) {
		r.t.Fatalf("%s: start rows %+v and %d processes started; want the row held as it was, %+v", what, left, r.spawns(), held)
	}
}

func (r *approvalHoldRig) holdForRelease(id int64) {
	r.t.Helper()
	r.runner.holdForRelease(r.ctx, record.OutboxRow{ID: id, Kind: record.OutboxKindSupervise, Issue: approvalHoldIssue})
}

func TestAStartTheProjectReleaseHoldsIsNotExpeditedByAnApprovalWake(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		released  bool
		expedited bool
	}{
		{name: "the project release holds the start the approval held before it", released: true},
		{name: "control: the approval's hold is the one that stands", expedited: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newApprovalHoldRig(t, implementationStart, approvalRequired(false, 3))

			r.pass()
			held := r.heldOnce("Dispatch requires approval of the cited documents and shows none")
			if name := r.heldFor(held.id); name != approvalHoldName {
				t.Fatalf("the held row names the hold %q, want %q", name, approvalHoldName)
			}
			if tc.released {
				r.holdForRelease(held.id)
				if name := r.heldFor(held.id); name != "" {
					t.Fatalf("the row the project release holds names the hold %q, want none: the approval no longer holds it", name)
				}
			}

			r.board.says(approvalRequired(true, 4))
			r.wake()

			rows := r.starts()
			if len(rows) != 1 {
				t.Fatalf("start rows after the wake = %+v, want the one row", rows)
			}
			if expedited := !rows[0].nextAt.After(r.clock); expedited != tc.expedited {
				t.Fatalf("the wake left the row due at %s with the clock at %s (expedited %t), want expedited %t",
					rows[0].nextAt, r.clock, expedited, tc.expedited)
			}
		})
	}
}

func TestAnImplementationStartWaitsForTheApprovalDispatchRequiresUntilItsWake(t *testing.T) {
	t.Parallel()
	r := newApprovalHoldRig(t, implementationStart, approvalRequired(false, 3))

	r.pass()
	held := r.heldOnce("Dispatch requires approval of the cited documents and shows none")
	if reads := r.board.reads(); reads != 1 {
		t.Fatalf("Dispatch's workflow was read %d times, want once", reads)
	}

	r.wake()
	r.clock = held.nextAt.Add(-time.Second)
	r.pass()
	r.keeps("control: a wake on a snapshot that still shows no approval, then a pass before the row's next_at", held)

	r.board.says(approvalRequired(true, 4))
	r.pass()
	r.keeps("control: Dispatch shows the approval, no wake comes, and a pass runs before the row's next_at", held)

	r.wake()
	r.pass()
	if spawns, left := r.spawns(), r.starts(); spawns != 1 || len(left) != 0 {
		t.Fatalf("once the task engine applied the snapshot that shows the approval, the pass before the row's next_at started %d processes and left start rows %+v; want one process and no row", spawns, left)
	}
}

// The wake reads the row's hold name, not the words of its message, so a reworded hold still
// releases. The rewrite stands for any later wording of the same hold.
func TestARewordedApprovalHoldIsStillReleasedByItsWake(t *testing.T) {
	t.Parallel()
	r := newApprovalHoldRig(t, implementationStart, approvalRequired(false, 3))

	r.pass()
	held := r.heldOnce("Dispatch requires approval of the cited documents and shows none")
	reworded := "the words of this hold are not the words the daemon wrote"
	if _, err := r.pool.Exec(r.ctx, `update outbox set last_error = $2 where id = $1`, held.id, reworded); err != nil {
		t.Fatalf("reword the held row's message: %v", err)
	}
	if name := r.heldFor(held.id); name != approvalHoldName {
		t.Fatalf("the reworded row names the hold %q, want %q: the wake finds the row by that name", name, approvalHoldName)
	}

	r.board.says(approvalRequired(true, 4))
	r.wake()
	r.pass()

	if spawns, left := r.spawns(), r.starts(); spawns != 1 || len(left) != 0 {
		t.Fatalf("the wake of a reworded hold started %d processes and left start rows %+v; want one process and no row", spawns, left)
	}
}

func TestAnImplementationStartWaitsWhileDispatchStatesNoApproval(t *testing.T) {
	t.Parallel()
	r := newApprovalHoldRig(t, implementationStart, nil)

	r.pass()

	r.heldOnce("Dispatch's workflow holds no approval fact")
}

func TestTheApprovalHoldHoldsAnImplementationStartWhateverPhaseCameFirst(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		start approvalStart
		held  bool
	}{
		{name: "an implementer's start after the planning phase", start: implementationStart, held: true},
		{name: "control: a planner's start in the first phase", start: planningStart},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newApprovalHoldRig(t, row.start, approvalRequired(false, 3))

			r.pass()

			if row.held {
				r.heldOnce("Dispatch requires approval and shows none")
				return
			}
			if spawns, left, reads := r.spawns(), r.starts(), r.board.reads(); spawns != 1 || len(left) != 0 || reads != 0 {
				t.Fatalf("a start that is no implementation started %d processes, left start rows %+v and read Dispatch's workflow %d times; want one process, no row and no read", spawns, left, reads)
			}
		})
	}
}

func TestAnImplementationStartRetriesAFailedReadOfTheApprovalOnItsBackoff(t *testing.T) {
	t.Parallel()
	r := newApprovalHoldRig(t, implementationStart, approvalRequired(false, 3))
	r.board.fail = true

	r.pass()

	held := r.starts()
	if r.spawns() != 0 || len(held) != 1 || !strings.Contains(held[0].lastError, "could not read") || !held[0].nextAt.Before(r.clock.Add(time.Minute)) {
		t.Fatalf("a failed read of Dispatch's workflow left start rows %+v and started %d processes; want the row retried within a minute, naming the failed read", held, r.spawns())
	}
}
