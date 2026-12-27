package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type admissionBoard struct {
	*outboxDispatch
	mu      sync.Mutex
	seq     int64
	entered chan struct{}
	release chan struct{}
	refuse  map[string]error
	written []string
}

func (b *admissionBoard) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return dispatch.Issue{Key: key, Project: "LEGION", Title: key, Status: "todo", Labels: []string{dispatch.LegionLabel}, HandedOver: true,
		Eligible: new(true), LastSeq: b.seq, ResolvedRepo: "acme/widgets"}, nil
}

func (b *admissionBoard) SetStatusAtKeyed(ctx context.Context, issue dispatch.Issue, status, _ string) (dispatch.Issue, error) {
	return b.SetStatusAt(ctx, issue, status)
}

func (b *admissionBoard) SetStatusAt(_ context.Context, issue dispatch.Issue, status string) (dispatch.Issue, error) {
	b.mu.Lock()
	b.written = append(b.written, issue.Key+" "+status)
	entered, release, refusal := b.entered, b.release, b.refuse[issue.Key]
	b.entered = nil
	b.mu.Unlock()
	if entered != nil {
		close(entered)
	}
	if release != nil {
		<-release
	}
	return dispatch.Issue{}, refusal
}

type admissionWriteRig struct {
	t        *testing.T
	ctx      context.Context
	pool     *store.Pool
	records  record.Store
	handlers []intake.Handler
	sup      *supervisor
	rt       *fake.Runtime
	board    *admissionBoard
	trees    *store.Store
	runner   *outbox
}

func newAdmissionWriteRig(t *testing.T, slots int, seq int64) *admissionWriteRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	trees := outboxTreeStore(t, pool)
	onTheClaimsStore(sup, trees, false)
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Linger: time.Hour}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, slots, "LEGION", quietLogger())
	handlers := []intake.Handler{blockers.NewMirror(records, "LEGION"), engine, admission}
	board := &admissionBoard{outboxDispatch: &outboxDispatch{}, seq: seq, refuse: map[string]error{}}
	r := &admissionWriteRig{t: t, ctx: context.Background(), pool: pool, records: records, handlers: handlers, sup: sup, rt: rt, board: board, trees: trees}
	r.runner = &outbox{
		dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, trees: trees, tokens: outboxTokens{}, project: "legion",
		stateDir: t.TempDir(), dispatch: board, handlers: handlers, now: time.Now, log: quietLogger(),
		acts: outboxActs{provision: func(_ context.Context, req workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + req.Issue}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	return r
}

func (r *admissionWriteRig) todo(key, rank string, seq int64) {
	r.t.Helper()
	applyFact(r.t, r.pool, "dispatch", fmt.Sprintf("todo:%s:%d", key, seq), intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: seq,
		Type: "issue.updated", Status: "todo", Title: key, Rank: rank, HandedOver: true, Eligible: new(true)}, r.handlers...)
	settleOwedPasses(r.t, r.pool, r.handlers...)
}

func (r *admissionWriteRig) rows(issue string, kind record.OutboxKind) []record.OutboxRow {
	r.t.Helper()
	due, err := r.runner.listDue(r.ctx, "", nil, time.Now().UTC().Add(time.Hour))
	if err != nil {
		r.t.Fatalf("list the outbox rows: %v", err)
	}
	return slices.DeleteFunc(due, func(row record.OutboxRow) bool { return row.Issue != issue || row.Kind != kind })
}

func (r *admissionWriteRig) treeStarts(tree string) map[string]int {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select issue from outbox where kind = 'supervise' and payload->>'op' = 'start' and payload->>'tree' = $1`, tree)
	if err != nil {
		r.t.Fatalf("read the starts of the tree of %s: %v", tree, err)
	}
	defer rows.Close()
	starts := map[string]int{}
	for rows.Next() {
		var issue string
		if err := rows.Scan(&issue); err != nil {
			r.t.Fatalf("read a start of the tree of %s: %v", tree, err)
		}
		starts[issue]++
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the starts of the tree of %s: %v", tree, err)
	}
	return starts
}

func (r *admissionWriteRig) slots() []string {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select issue from slots order by index`)
	if err != nil {
		r.t.Fatalf("read the slots: %v", err)
	}
	defer rows.Close()
	var held []string
	for rows.Next() {
		var issue string
		if err := rows.Scan(&issue); err != nil {
			r.t.Fatalf("read a slot: %v", err)
		}
		held = append(held, issue)
	}
	return held
}

func (r *admissionWriteRig) run(rows ...record.OutboxRow) {
	r.t.Helper()
	for _, row := range rows {
		_ = r.runner.runRow(r.ctx, row)
	}
	for _, m := range r.sup.supervised() {
		testwait.Returns(r.t, "the decisions in flight of "+string(m.Published().Token)+"'s machine to end", m.Wait)
	}
}

func (r *admissionWriteRig) dueStarts() []record.OutboxRow {
	r.t.Helper()
	due, err := r.runner.listDue(r.ctx, "", nil, time.Now().UTC())
	if err != nil {
		r.t.Fatalf("list the due outbox rows: %v", err)
	}
	return slices.DeleteFunc(due, func(row record.OutboxRow) bool { return row.Kind != record.OutboxKindSupervise })
}

func TestATodoRootsFirstTurnWaitsForTheAdmissionWriteDispatchHolds(t *testing.T) {
	t.Parallel()
	const root = "LEGION-208"
	r := newAdmissionWriteRig(t, 1, 0)
	r.todo(root, "A", 2)
	writes, starts := r.rows(root, record.OutboxKindDispatchStatus), r.rows(root, record.OutboxKindSupervise)
	if len(writes) != 1 || len(starts) != 1 {
		t.Fatalf("after the grant %s queued status writes %+v and starts %+v, want the one in_progress write and its architect's start", root, writes, starts)
	}

	entered, release := make(chan struct{}), make(chan struct{})
	r.board.mu.Lock()
	r.board.entered, r.board.release = entered, release
	r.board.mu.Unlock()
	written := make(chan error, 1)
	go func() { written <- r.runner.runRow(r.ctx, writes[0]) }()
	testwait.Receive(t, "the in_progress write reached Dispatch", entered)
	r.run(starts...)
	spawned := spawnedRoles(r.rt)
	close(release)
	testwait.Receive(t, "the in_progress write's run", written)
	if len(spawned) != 0 {
		t.Fatalf("while Dispatch held the in_progress write of %s, the runtime launched %v; want no turn before the issue moves to in_progress (R48)", root, spawned)
	}
	if got := r.rows(root, record.OutboxKindDispatchStatus); len(got) != 0 {
		t.Fatalf("after Dispatch answered, the status rows of %s = %+v, want the write finished", root, got)
	}

	r.run(r.dueStarts()...)
	if got := spawnedRoles(r.rt); !slices.Equal(got, []claim.Role{claim.RoleArchitect}) {
		t.Fatalf("after the in_progress write landed, the runtime launched %v, want the architect of %s once", got, root)
	}
}

func TestAPersonStartedRootsFirstTurnStartsOnItsSlotWithNoStatusWrite(t *testing.T) {
	t.Parallel()
	const root = "LEGION-208"
	r := newAdmissionWriteRig(t, 1, 0)
	putOutboxIssue(t, r.pool, r.records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: root, Title: root, Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 2})
	holdSlot(t, r.pool, root)
	if _, err := r.trees.OpenTreeLifecycle(r.ctx, "legion", root, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("admit the tree of %s: %v", root, err)
	}
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, root, record.SuperviseRequest{Op: "start", Tree: root, Role: claim.RoleArchitect, Generation: 1}, time.Now()))

	r.run(r.dueStarts()...)
	r.run(r.dueStarts()...)
	if got := spawnedRoles(r.rt); !slices.Equal(got, []claim.Role{claim.RoleArchitect}) {
		t.Fatalf("the root %s a person set to in_progress, holding its slot with no admission write queued, launched %v; want its architect exactly once, at once: an active entry's first turn waits on no write (R48)", root, got)
	}
	if len(r.board.written) != 0 {
		t.Fatalf("the active root's first turn sent the status writes %v to Dispatch, want none: an active entry moves no status again (R48)", r.board.written)
	}
}

func TestARefusedAdmissionWriteReleasesTheGrantAndEndsEveryStartItQueued(t *testing.T) {
	t.Parallel()
	const root, member, next = "LEGION-208", "LEGION-209", "LEGION-300"
	r := newAdmissionWriteRig(t, 1, 2)
	putOutboxIssue(t, r.pool, r.records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: root, Title: root, Phase: phase.Done, Generation: 1, Status: "done", Rank: "A", HandedOver: true, LastDispatchSeq: 1})
	confirmOutboxNeverMerged(t, r.pool, root)
	parent := root
	putOutboxIssue(t, r.pool, r.records, record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: root, Parent: &parent, Title: member, Phase: phase.Testing, Generation: 1, Status: "in_progress", Rank: "B", LastDispatchSeq: 1})

	r.todo(root, "A", 2)
	r.todo(next, "C", 2)
	if got := r.slots(); !slices.Equal(got, []string{root}) {
		t.Fatalf("slots after the re-admission = %v, want %s's alone, with %s waiting", got, root, next)
	}
	if starts := r.treeStarts(root); starts[root] != 1 || starts[member] != 1 {
		t.Fatalf("starts of the re-admitted tree = %v, want its architect's and the mid-phase member's: without both this test proves nothing", starts)
	}
	writes := r.rows(root, record.OutboxKindDispatchStatus)
	if len(writes) != 1 {
		t.Fatalf("status writes of %s after its grant = %+v, want the one in_progress write", root, writes)
	}

	r.board.mu.Lock()
	r.board.refuse[root] = &dispatch.Error{Status: http.StatusUnprocessableEntity, Code: "INVALID_STATUS", Message: "in_progress is refused for this issue"}
	r.board.mu.Unlock()
	r.run(writes[0])

	if got := r.slots(); !slices.Equal(got, []string{next}) {
		t.Fatalf("slots after Dispatch refused %s's in_progress = %v, want the slot released and given to %s, the next eligible issue (R58)", root, got, next)
	}
	if got := readIssue(t, r.pool, root); got == nil || got.Status != "todo" {
		t.Fatalf("%s after the refusal = %+v, want it recorded at todo: the grant Dispatch refused is not the daemon's either", root, got)
	}
	if starts := r.treeStarts(root); len(starts) != 0 {
		t.Fatalf("starts of %s's tree after the refusal = %v, want none: every start the refused grant queued ends", root, starts)
	}
	r.run(r.dueStarts()...)
	if got := spawnedRoles(r.rt); len(got) != 0 {
		t.Fatalf("after the refusal the runtime launched %v, want no turn: neither the root nor its member holds a slot", got)
	}
}

// landAdmissionWrites runs and finishes each queued admission write of issue, as the daemon's outbox does
// before any start of the issue's tree runs (R48). The runner's Dispatch must show the issue as real
// Dispatch does when admission grants it: at todo, eligible, with the legion label.
func landAdmissionWrites(t *testing.T, pool *store.Pool, records record.Store, runner *outbox, issue string) {
	t.Helper()
	ctx := context.Background()
	rows, err := pool.Query(ctx, `select id, kind, issue, payload from outbox
		where issue = $1 and kind = $2 and payload->>'kind' = $3 order by id`,
		issue, string(record.OutboxKindDispatchStatus), string(record.AdmissionStatusRow))
	if err != nil {
		t.Fatalf("read the admission writes of %s: %v", issue, err)
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		var out record.OutboxRow
		return out, row.Scan(&out.ID, &out.Kind, &out.Issue, &out.Payload)
	})
	if err != nil {
		t.Fatalf("scan the admission writes of %s: %v", issue, err)
	}
	for _, row := range queued {
		row.LeaseToken = leaseOutboxRow(t, pool, row.ID)
		if err := runner.execute(ctx, row); err != nil {
			t.Fatalf("run the admission write row %d of %s: %v", row.ID, issue, err)
		}
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken)
		}); err != nil {
			t.Fatalf("finish the admission write row %d of %s: %v", row.ID, issue, err)
		}
	}
}
