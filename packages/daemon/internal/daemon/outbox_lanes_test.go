package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The lanes (outbox_lanes.go) as the daemon runs them: woken by the commit that writes a row, by
// the timer armed for a row due later, and by the sweep; one issue's lifecycle rows one at a time
// and its board rows beside them; a running row's lease renewed under it; and a stop that joins
// every lane. Every test here drives Run on a held clock (heldClock) and waits on what it can
// observe — Dispatch writes, publishes, Spawn calls, the rows left, the log — never on time.

// runLanes starts runner.Run on clock and waits for its boot sweep to arm the first sweep timer,
// for the runner's own interval (sweepInterval), so every row a test writes after it is one the
// boot sweep never saw. It returns the stop that
// cancels Run and waits for it to return, run at cleanup too; the stop first runs every release
// given, since a lane blocked in a gated call would hold Run's join forever.
func runLanes(t *testing.T, runner *outbox, clock *heldClock, releases ...func()) func() {
	t.Helper()
	runner.now, runner.clock = clock.Now, clock
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		runner.Run(ctx)
		close(done)
	}()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			for _, release := range releases {
				release()
			}
			cancel()
			testwait.Receive(t, "the outbox's Run to return", done)
		})
	}
	t.Cleanup(stop)
	testwait.Eventually(t, "Run armed its sweep", func() bool {
		live, _ := clock.armed(runner.sweepInterval())
		return live == 1
	})
	return stop
}

// fireSweep fires the one sweep timer Run armed and waits for Run to arm the next, which it does
// once the sweep has woken every lane with a row.
func fireSweep(t *testing.T, clock *heldClock) {
	t.Helper()
	_, before := clock.armed(outboxLease)
	if fired := clock.fire(outboxLease); fired != 1 {
		t.Fatalf("sweep timers fired = %d, want the one Run armed", fired)
	}
	testwait.Eventually(t, "the sweep ran and the next was armed", func() bool {
		live, total := clock.armed(outboxLease)
		return live == 1 && total == before+1
	})
}

// liveLanes is how many lanes the registry runs: the one internal reading these tests make, for a
// lane's exit.
func liveLanes(runner *outbox) int {
	runner.mu.Lock()
	defer runner.mu.Unlock()
	return len(runner.lanes)
}

// gate holds a fake's call until the test opens it, counting the calls that reached it.
type gate struct {
	mu      sync.Mutex
	entered int
	release chan struct{}
	once    sync.Once
}

func newGate() *gate { return &gate{release: make(chan struct{})} }

// enter counts the call and holds it until the gate is open.
func (g *gate) enter() {
	g.mu.Lock()
	g.entered++
	g.mu.Unlock()
	<-g.release
}

// entries is how many calls reached the gate, held or let through.
func (g *gate) entries() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.entered
}

// open lets every call through, the held ones and every later one; opening twice is once.
func (g *gate) open() { g.once.Do(func() { close(g.release) }) }

// gatedSpawn is the fake runtime with its Spawn behind a gate: a start blocked in it is a lane
// blocked on the runtime, as a Sandbox launch waits on the cluster for its pod. The fake records
// the call only once it is let through, so its Spawn calls are the launches that completed.
type gatedSpawn struct {
	*fake.Runtime
	gate           *gate
	blockedRelease claim.Token
	releaseGate    *gate
}

func (g *gatedSpawn) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	g.gate.enter()
	return g.Runtime.Spawn(ctx, spec)
}

func (g *gatedSpawn) Release(ctx context.Context, known runtime.Known) error {
	if known.Claim == g.blockedRelease && g.releaseGate != nil {
		g.releaseGate.enter()
	}
	return g.Runtime.Release(ctx, known)
}

// gatedPublisher is holderPublisher with every publish behind a gate, kept or not: a notice
// blocked in it is a lane blocked on the listener.
type gatedPublisher struct {
	*holderPublisher
	gate *gate
}

func (g *gatedPublisher) Publish(ctx context.Context, topic, message string, payload any, key string) (string, error) {
	g.gate.enter()
	return g.holderPublisher.Publish(ctx, topic, message, payload, key)
}

func (g *gatedPublisher) PublishKept(ctx context.Context, topic, message string, payload any, key string) (bool, error) {
	g.gate.enter()
	return g.holderPublisher.PublishKept(ctx, topic, message, payload, key)
}

// postingDispatch is Dispatch as a message post meets it: the bodies posted, by issue, and no
// message read back, so each row posts once. It is read while a lane posts.
type postingDispatch struct {
	noArtifacts
	mu     sync.Mutex
	posted map[string][]string
	// t is the test IssueEvent fails, since the fake serves no stored Dispatch event
	// (dispatchtest.NoStoredEvents); a rig that hands the fake to a consumer sets it.
	t testing.TB
}

func (d *postingDispatch) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}
func (d *postingDispatch) ListChildren(context.Context, string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}
func (d *postingDispatch) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	return dispatch.Issue{Key: key}, nil
}
func (d *postingDispatch) SetStatusAtKeyed(ctx context.Context, issue dispatch.Issue, status, _ string) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
}
func (d *postingDispatch) SetStatusAt(context.Context, dispatch.Issue, string) (dispatch.Issue, error) {
	return dispatch.Issue{}, errors.New("postingDispatch takes no status")
}
func (d *postingDispatch) SetAcceptanceStatus(ctx context.Context, write dispatch.AcceptanceWrite) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, dispatch.Issue{Key: write.Issue, LastSeq: write.Sequence}, write.Status)
}
func (d *postingDispatch) SetStatusMarked(ctx context.Context, issue dispatch.Issue, status, _ string, _ int) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
}
func (d *postingDispatch) HandOver(context.Context, dispatch.Issue, string) error {
	return errors.New("postingDispatch takes no hand-over")
}
func (d *postingDispatch) ReleaseClaim(context.Context, string) error {
	return errors.New("postingDispatch releases no claim")
}
func (d *postingDispatch) PostMessage(_ context.Context, key, body, _ string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.posted == nil {
		d.posted = map[string][]string{}
	}
	d.posted[key] = append(d.posted[key], body)
	return nil
}
func (d *postingDispatch) EventsAfter(context.Context, string, int64) ([]json.RawMessage, error) {
	return nil, nil
}
func (d *postingDispatch) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "postingDispatch", key, id)
}
func (d *postingDispatch) ProjectEvent(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "postingDispatch", project, id)
}
func (d *postingDispatch) Approval(context.Context, string) (dispatch.Approval, error) {
	return dispatch.Approval{}, nil
}
func (d *postingDispatch) WriteHandoff(context.Context, dispatch.HandoffWrite) (dispatch.Handoff, error) {
	return dispatch.Handoff{}, nil
}
func (d *postingDispatch) WebhookAppInstalled(context.Context, string) (bool, error) {
	return true, nil
}
func (d *postingDispatch) ArtifactChanges(context.Context, string, int, int) (dispatch.ArtifactChanges, error) {
	return dispatch.ArtifactChanges{}, nil
}
func (d *postingDispatch) ApprovedVersionBefore(context.Context, string, int) (int, []dispatch.Review, error) {
	return 0, nil, nil
}
func (d *postingDispatch) PutGatedSteps(context.Context, string, []string) error {
	return nil
}
func (d *postingDispatch) PutStep(context.Context, string, string, dispatch.StepWrite) error {
	return nil
}
func (d *postingDispatch) PutStepRating(context.Context, string, string, dispatch.StepWrite, dispatch.PlanRating) error {
	return nil
}
func (d *postingDispatch) PutStepExperiment(context.Context, string, string, dispatch.StepWrite, dispatch.StepExperiment) error {
	return nil
}
func (d *postingDispatch) PutPlan(context.Context, string, string, dispatch.PlanWrite) error {
	return nil
}
func (d *postingDispatch) PutDesignGates(context.Context, string, []dispatch.DesignGateDocument, *bool) error {
	return nil
}

// postsTo is how many messages were posted on issue.
func (d *postingDispatch) postsTo(issue string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.posted[issue])
}

// laneBoard is one issue's Dispatch board as a lane writes it: it refuses the first failures
// writes, applies each after, and keeps the statuses that landed in order. It is read while the
// lane writes, which boardDispatch is not made for.
type laneBoard struct {
	noArtifacts
	mu       sync.Mutex
	status   string
	failures int
	landed   []string
	// t is the test IssueEvent fails, since the fake serves no stored Dispatch event
	// (dispatchtest.NoStoredEvents); a rig that hands the fake to a consumer sets it.
	t testing.TB
}

func (d *laneBoard) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}
func (d *laneBoard) ListChildren(context.Context, string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}
func (d *laneBoard) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return dispatch.Issue{Key: key, Status: d.status}, nil
}
func (d *laneBoard) SetStatusAtKeyed(ctx context.Context, issue dispatch.Issue, status, _ string) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
}
func (d *laneBoard) SetStatusAt(_ context.Context, _ dispatch.Issue, status string) (dispatch.Issue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failures > 0 {
		d.failures--
		return dispatch.Issue{}, errors.New("dispatch unavailable")
	}
	d.status = status
	d.landed = append(d.landed, status)
	return dispatch.Issue{}, nil
}
func (d *laneBoard) SetAcceptanceStatus(ctx context.Context, write dispatch.AcceptanceWrite) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, dispatch.Issue{Key: write.Issue, LastSeq: write.Sequence}, write.Status)
}
func (d *laneBoard) SetStatusMarked(ctx context.Context, issue dispatch.Issue, status, _ string, _ int) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
}
func (d *laneBoard) HandOver(context.Context, dispatch.Issue, string) error {
	return errors.New("laneBoard takes no hand-over")
}
func (d *laneBoard) ReleaseClaim(context.Context, string) error {
	return errors.New("laneBoard releases no claim")
}
func (d *laneBoard) PostMessage(context.Context, string, string, string) error { return nil }
func (d *laneBoard) EventsAfter(context.Context, string, int64) ([]json.RawMessage, error) {
	return nil, nil
}
func (d *laneBoard) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "laneBoard", key, id)
}
func (d *laneBoard) ProjectEvent(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "laneBoard", project, id)
}
func (d *laneBoard) Approval(context.Context, string) (dispatch.Approval, error) {
	return dispatch.Approval{}, nil
}
func (d *laneBoard) WriteHandoff(context.Context, dispatch.HandoffWrite) (dispatch.Handoff, error) {
	return dispatch.Handoff{}, nil
}
func (d *laneBoard) WebhookAppInstalled(context.Context, string) (bool, error) { return true, nil }
func (d *laneBoard) ArtifactChanges(context.Context, string, int, int) (dispatch.ArtifactChanges, error) {
	return dispatch.ArtifactChanges{}, nil
}
func (d *laneBoard) ApprovedVersionBefore(context.Context, string, int) (int, []dispatch.Review, error) {
	return 0, nil, nil
}
func (d *laneBoard) PutGatedSteps(context.Context, string, []string) error             { return nil }
func (d *laneBoard) PutStep(context.Context, string, string, dispatch.StepWrite) error { return nil }
func (d *laneBoard) PutStepRating(context.Context, string, string, dispatch.StepWrite, dispatch.PlanRating) error {
	return nil
}
func (d *laneBoard) PutStepExperiment(context.Context, string, string, dispatch.StepWrite, dispatch.StepExperiment) error {
	return nil
}
func (d *laneBoard) PutPlan(context.Context, string, string, dispatch.PlanWrite) error { return nil }
func (d *laneBoard) PutDesignGates(context.Context, string, []dispatch.DesignGateDocument, *bool) error {
	return nil
}

// statuses is each status that landed, in order.
func (d *laneBoard) statuses() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.landed...)
}

// enqueuing is an intake handler that writes rows inside the fact's transaction, as the workflow
// does; through the wake-decorated projectRecords, the commit wakes each row's lane.
type enqueuing struct {
	records record.Store
	rows    []record.OutboxRow
}

func (h enqueuing) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	for _, row := range h.rows {
		if err := h.records.Enqueue(ctx, tx, row); err != nil {
			return intake.Result{}, err
		}
	}
	return intake.Result{}, nil
}

// commitRows writes rows through records in one fact's transaction (intake.ApplyFact), under
// eventID, which must be new to the database.
func commitRows(t *testing.T, pool *store.Pool, records record.Store, eventID string, rows ...record.OutboxRow) {
	t.Helper()
	if _, err := intake.ApplyFact(context.Background(), pool, "lanes-test", eventID, intake.DaemonBooted{Boot: 1}, enqueuing{records: records, rows: rows}); err != nil {
		t.Fatalf("commit %s: %v", eventID, err)
	}
}

// wakingRecords is the store the workflow writes through (projectRecords): every row it writes
// wakes the row's lane once the write commits.
func wakingRecords(runner *outbox) projectRecords {
	return projectRecords{Store: record.NewStore(), project: "LEGION", wake: runner.wake, log: quietLogger()}
}

// microClock is a held clock at a microsecond, the precision the rows' next_at is stored at, so
// the wait a lane arms for a later row is exactly the duration the test fires.
func microClock() *heldClock {
	return &heldClock{at: time.Now().UTC().Truncate(time.Microsecond)}
}

// outboxIDs is every row's id, in id order.
func outboxIDs(t *testing.T, pool *store.Pool) []int64 {
	t.Helper()
	rows, err := pool.Query(context.Background(), "select id from outbox where "+notStateRows+" order by id")
	if err != nil {
		t.Fatalf("list outbox rows: %v", err)
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan outbox row: %v", err)
		}
		ids = append(ids, id)
	}
	return ids
}

// outboxRowsOf is how many rows issue has left.
func outboxRowsOf(t *testing.T, pool *store.Pool, issue string) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(context.Background(), "select count(*) from outbox where issue = $1", issue).Scan(&rows); err != nil {
		t.Fatalf("count the outbox rows of %s: %v", issue, err)
	}
	return rows
}

// outboxRowsOfKind is how many rows of kind issue has left. A finished row is deleted
// (record.Postgres.FinishOutbox).
func outboxRowsOfKind(t *testing.T, pool *store.Pool, issue string, kind record.OutboxKind) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(context.Background(), "select count(*) from outbox where issue = $1 and kind = $2", issue, string(kind)).Scan(&rows); err != nil {
		t.Fatalf("count the %s rows of %s: %v", kind, issue, err)
	}
	return rows
}

// rowState is what a row's claim, renewal and settle left on it.
type rowState struct {
	leaseToken string
	leaseUntil *time.Time
	attempts   int
	nextAt     time.Time
}

func rowStateOf(t *testing.T, pool *store.Pool, id int64) rowState {
	t.Helper()
	var state rowState
	if err := pool.QueryRow(context.Background(), "select lease_token, lease_until, attempts, next_at from outbox where id = $1", id).
		Scan(&state.leaseToken, &state.leaseUntil, &state.attempts, &state.nextAt); err != nil {
		t.Fatalf("read outbox row %d: %v", id, err)
	}
	return state
}

// spawnedRoles is the role of each launch the fake runtime recorded, in order.
func spawnedRoles(rt *fake.Runtime) []claim.Role {
	calls := rt.CallsOf("Spawn")
	roles := make([]claim.Role, len(calls))
	for i, call := range calls {
		roles[i] = call.Spec.Role
	}
	return roles
}

// laneTree is one root issue of its own tree whose lifecycle lane a test holds inside its
// architect's start: the issue, the outbox running on a supervisor whose runtime gates every
// Spawn, the clock, the store the test writes rows through as the workflow does, the Dispatch
// client its board rows write and the publisher its notices reach, and how many workspaces its
// starts provisioned.
type laneTree struct {
	pool       *store.Pool
	root       record.Issue
	runner     *outbox
	records    record.Store
	clock      *heldClock
	spawn      *gatedSpawn
	rt         *fake.Runtime
	client     *blockingDispatch
	publisher  *holderPublisher
	provisions atomic.Int32
}

// startLaneTree records the tree, builds the outbox on a gated runtime with the log given (quiet
// when nil) and starts its lanes.
func startLaneTree(t *testing.T, log *slog.Logger) *laneTree {
	t.Helper()
	tree := &laneTree{pool: isolatedOutboxPool(t), clock: microClock()}
	tree.root = record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}
	putOutboxIssue(t, tree.pool, record.NewStore(), tree.root)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	tree.rt = rt
	tree.spawn = &gatedSpawn{Runtime: rt, gate: newGate()}
	sup.deps.Runtime = tree.spawn
	tree.client = &blockingDispatch{issue: dispatch.Issue{Key: tree.root.Key, Status: "todo"}}
	tree.publisher = &holderPublisher{}
	if log == nil {
		log = quietLogger()
	}
	tree.runner = &outbox{
		pool: tree.pool, dispatchProject: "LEGION", records: record.NewStore(), supervisor: sup, tokens: outboxTokens{}, project: "legion",
		stateDir: t.TempDir(), dispatch: tree.client, notices: tree.publisher, log: log,
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				tree.provisions.Add(1)
				return workspace.Workspace{}, nil
			},
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	tree.records = wakingRecords(tree.runner)
	runLanes(t, tree.runner, tree.clock, tree.spawn.gate.open)
	return tree
}

// start is a start of role on the root, due now.
func (tree *laneTree) start(t *testing.T, role claim.Role) record.OutboxRow {
	t.Helper()
	return mustOutboxRow(t, tree.root.Key, record.SuperviseRequest{Op: "start", Tree: tree.root.Tree, Role: role, Generation: tree.root.Generation}, tree.clock.Now())
}

// commit writes rows as one committed fact, which wakes their lanes.
func (tree *laneTree) commit(t *testing.T, eventID string, rows ...record.OutboxRow) {
	t.Helper()
	commitRows(t, tree.pool, tree.records, eventID, rows...)
}

// holdArchitectStart commits the architect's start and waits until its lane is inside the gated
// Spawn: the lifecycle lane is blocked on the runtime from here until the gate opens.
func (tree *laneTree) holdArchitectStart(t *testing.T) {
	t.Helper()
	tree.commit(t, "architect-start", tree.start(t, claim.RoleArchitect))
	testwait.Eventually(t, "the architect's start reached Spawn", func() bool { return tree.spawn.gate.entries() == 1 })
}

// blocked fails the test unless the architect's start is still the one call held in Spawn and
// no launch has gone through.
func (tree *laneTree) blocked(t *testing.T, when string) {
	t.Helper()
	if entries, spawned := tree.spawn.gate.entries(), spawnedRoles(tree.rt); entries != 1 || len(spawned) != 0 {
		t.Fatalf("%s: %d calls reached Spawn and %v went through, want the architect's start alone, still held", when, entries, spawned)
	}
}

// A row's commit is what runs it: the fact that writes a dispatch_message row through the
// workflow's store (projectRecords) wakes the row's lane as it commits, and the message is posted
// with no drain called and no timer fired. A row written through the bare store wakes nothing and
// waits for the sweep: it is still queued once a row committed after it has posted, and posts
// when the sweep's timer fires.
func TestACommittedRowRunsOnItsLaneWithoutASweep(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	clock := microClock()
	client := &postingDispatch{}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: record.NewStore(), dispatch: client, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	runLanes(t, runner, clock)

	// The unwoken row goes first, so the woken row's post is the lanes running while it waited.
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-209", record.MessagePost{Body: "written outside the workflow"}, clock.Now()))
	commitRows(t, pool, wakingRecords(runner), "message", mustOutboxRow(t, "LEGION-208", record.MessagePost{Body: "committed by a fact"}, clock.Now()))
	testwait.Eventually(t, "the committed row's message was posted", func() bool {
		return client.postsTo("LEGION-208") == 1 && outboxRowsOf(t, pool, "LEGION-208") == 0
	})
	if _, sweeps := clock.armed(outboxLease); sweeps != 1 {
		t.Fatalf("sweep timers armed = %d, want the one Run armed at boot and never fired", sweeps)
	}
	if posts, left := client.postsTo("LEGION-209"), outboxRowsOf(t, pool, "LEGION-209"); posts != 0 || left != 1 {
		t.Fatalf("the row written outside the workflow: %d posts with %d rows left, want none and the row still queued", posts, left)
	}

	fireSweep(t, clock)
	testwait.Eventually(t, "the sweep ran the unwoken row", func() bool {
		return client.postsTo("LEGION-209") == 1 && outboxRows(t, pool) == 0
	})
}

// enqueuingByID writes rows with their ids, as workflow.EnqueueNaming writes a start or catch-up
// that claims kept decisions.
type enqueuingByID struct {
	records record.Store
	rows    []record.OutboxRow
}

func (h enqueuingByID) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	for _, row := range h.rows {
		if _, err := h.records.EnqueueID(ctx, tx, row); err != nil {
			return intake.Result{}, err
		}
	}
	return intake.Result{}, nil
}

// A row written with its id through the workflow's store wakes its lane as it commits, as a row
// written without one does: a catch-up that claims kept decisions (workflow.EnqueueNaming, the
// hand-over's and the ready's) is published at once rather than after the next sweep.
func TestARowWrittenWithItsIDRunsOnItsLaneWithoutASweep(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	clock := microClock()
	client := &postingDispatch{}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: record.NewStore(), dispatch: client, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	runLanes(t, runner, clock)

	row := mustOutboxRow(t, "LEGION-208", record.MessagePost{Body: "committed with its id"}, clock.Now())
	if _, err := intake.ApplyFact(context.Background(), pool, "lanes-test", "by-id", intake.DaemonBooted{Boot: 1},
		enqueuingByID{records: wakingRecords(runner), rows: []record.OutboxRow{row}}); err != nil {
		t.Fatalf("commit the row: %v", err)
	}
	testwait.Eventually(t, "the row written with its id was posted", func() bool {
		return client.postsTo("LEGION-208") == 1 && outboxRowsOf(t, pool, "LEGION-208") == 0
	})
	if _, sweeps := clock.armed(outboxLease); sweeps != 1 {
		t.Fatalf("sweep timers armed = %d, want the one Run armed at boot and never fired", sweeps)
	}
}

// startingWorker writes a phase worker's start inside the fact's transaction, as a transition
// does (workflow.StartOrOwe, which writes it through record.Store.EnqueueStart).
type startingWorker struct {
	records record.Store
	issue   record.Issue
	role    claim.Role
	task    string
	at      time.Time
}

func (h startingWorker) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	return intake.Result{}, workflow.StartOrOwe(ctx, tx, h.records, h.issue.Key, record.SuperviseRequest{
		Op: "start", Tree: h.issue.Tree, Role: h.role, Task: h.task, Generation: h.issue.Generation,
		Phase: h.issue.Phase, Entry: 1}, h.at)
}

// A phase worker's start runs on its lane as soon as the transition that wrote it commits, as
// every other row does. It is the one row written through record.Store.EnqueueStart, which is
// the statement workflow.StartOrOwe takes since the start became a row of its own, so the
// workflow's store wakes its lane there as it does at Enqueue (projectRecords.EnqueueStart):
// without that wake the worker whose phase has just been handed its work waits for the next
// sweep, up to one outbox lease after the transition.
func TestAWorkerStartRunsOnItsLaneWithoutASweep(t *testing.T) {
	t.Parallel()
	tree := startLaneTree(t, nil)
	tree.spawn.gate.open()
	ctx := context.Background()
	// A phase worker's start waits while its issue holds no admission slot (StartOrOwe's
	// NeedsSlot), so the slot is granted first, and through the bare store: projectRecords.PutSlot
	// wakes the issue's lifecycle lane itself, and that wake would stand in for the one under test.
	if err := store.Transact(ctx, tree.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutSlot(ctx, tx, record.Slot{Issue: tree.root.Key, Index: 0, AdmittedAt: tree.clock.Now()})
	}); err != nil {
		t.Fatalf("grant the admission slot of %s: %v", tree.root.Key, err)
	}
	if _, err := intake.ApplyFact(ctx, tree.pool, "lanes-test", "worker-start", intake.DaemonBooted{Boot: 1},
		startingWorker{records: tree.records, issue: tree.root, role: claim.RoleImplementer,
			task: "Implement it.", at: tree.clock.Now()}); err != nil {
		t.Fatalf("commit the start: %v", err)
	}
	testwait.Eventually(t, "the start launched its worker", func() bool {
		return fmt.Sprint(spawnedRoles(tree.rt)) == "[implementer]" && outboxRowsOf(t, tree.pool, tree.root.Key) == 0
	})
	if _, sweeps := tree.clock.armed(outboxLease); sweeps != 1 {
		t.Fatalf("sweep timers armed = %d, want the one Run armed at boot and never fired", sweeps)
	}
}

// A row due later runs at its moment and not before: the commit wakes its lane, which finds
// nothing due and arms one timer for the wait, and the row runs when that timer fires on the
// clock, with no sweep in between.
func TestARowDueLaterRunsWhenItsLanesTimerFires(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	clock := microClock()
	client := &postingDispatch{}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: record.NewStore(), dispatch: client, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	runLanes(t, runner, clock)

	commitRows(t, pool, wakingRecords(runner), "later", mustOutboxRow(t, "LEGION-208", record.MessagePost{Body: "due in an hour"}, clock.Now().Add(time.Hour)))
	testwait.Eventually(t, "the lane armed its wait for the hour", func() bool {
		live, total := clock.armed(time.Hour)
		return live == 1 && total == 1
	})
	if posts, left := client.postsTo("LEGION-208"), outboxRows(t, pool); posts != 0 || left != 1 {
		t.Fatalf("before the hour: %d posts with %d rows left, want none and the row waiting", posts, left)
	}

	clock.advance(time.Hour)
	if fired := clock.fire(time.Hour); fired != 1 {
		t.Fatalf("hour timers fired = %d, want the lane's", fired)
	}
	testwait.Eventually(t, "the row ran at its hour", func() bool {
		return client.postsTo("LEGION-208") == 1 && outboxRows(t, pool) == 0
	})
	if _, sweeps := clock.armed(outboxLease); sweeps != 1 {
		t.Fatalf("sweep timers armed = %d, want the one Run armed at boot and never fired", sweeps)
	}
}

// A close read the test hold defers stays unleased, so a read ask made while it is held reuses it
// and queues no second row. The hold reads the row's stored lease and applies the ask inside its
// own call, so no timing decides what either sees. The held row keeps its queued generation and
// one attempt, due again outboxHoldRecheck later, and once released it runs on its lane's recheck
// timer as the same row, its reply naming the issue's generation when the read began rather than
// the queued one.
func TestAHeldCloseReadStaysUnleasedAndAReadAskKeepsItsRow(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	clock := microClock()
	records := record.NewStore()
	issue := waitingIssue(t, clock.Now(), record.StoredWait{Entered: clock.Now()})
	putOutboxIssue(t, pool, records, issue)
	queuedGeneration := issue.Generation - 1
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.CloseRead{Generation: queuedGeneration}, clock.Now()))
	ids := outboxIDs(t, pool)
	if len(ids) != 1 {
		t.Fatalf("queued reads = %v, want one original row", ids)
	}
	id := ids[0]
	held := &outboxHold{}
	held.hold(issue.Key, record.OutboxKindCloseRead)
	handler := &outboxFactHandler{}
	board := &closeReadBoard{outboxDispatch: &outboxDispatch{}, results: dispatch.IssueResults{Issue: issue.Key}}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: board,
		handlers: []intake.Handler{handler}, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	engine := workflow.New(wakingRecords(runner), workflow.Config{Project: "LEGION", Clock: clock.Now}, quietLogger(), workflowtest.Core)
	type observation struct {
		row    record.OutboxRow
		state  rowState
		result intake.Result
		err    error
	}
	observed := make(chan observation, 1)
	var once sync.Once
	runner.hold = func(row record.OutboxRow) bool {
		if !held.holds(row) {
			return false
		}
		once.Do(func() {
			read := observation{row: row}
			read.err = pool.QueryRow(context.Background(), `select lease_token, lease_until, attempts, next_at from outbox where id = $1`, row.ID).
				Scan(&read.state.leaseToken, &read.state.leaseUntil, &read.state.attempts, &read.state.nextAt)
			if read.err == nil {
				read.result, read.err = intake.ApplyFact(context.Background(), pool, "lanes-test", "ask-held-read",
					intake.DispatchResultChanged{Key: issue.Key, Seq: 1}, engine)
			}
			observed <- read
		})
		return true
	}
	runLanes(t, runner, clock)
	read := testwait.Receive(t, "the hold observed the row and applied the read ask", observed)
	if read.err != nil || read.result.Duplicate || read.result.Unspent || read.result.Refusal != nil {
		t.Fatalf("the read ask during the hold = %+v, %v, want an applied fact", read.result, read.err)
	}
	if read.row.ID != id || read.row.Issue != issue.Key || read.row.Kind != record.OutboxKindCloseRead ||
		read.row.LeaseToken != "" || read.row.LeaseUntil != nil || read.state.leaseToken != "" || read.state.leaseUntil != nil {
		t.Fatalf("at the observation and read ask: listed row %+v, stored lease %+v; want original row %d unleased", read.row, read.state, id)
	}
	testwait.Eventually(t, "the held read armed its lane's recheck", func() bool {
		live, total := clock.armed(outboxHoldRecheck)
		return live == 1 && total == 1
	})
	if ids := outboxIDs(t, pool); len(ids) != 1 || ids[0] != id {
		t.Fatalf("rows after the read ask = %v, want original row %d alone", ids, id)
	}
	var generation uint64
	if err := pool.QueryRow(context.Background(), `select (payload->>'generation')::bigint from outbox where id = $1`, id).Scan(&generation); err != nil {
		t.Fatalf("read the held row's queued generation: %v", err)
	}
	state := rowStateOf(t, pool, id)
	if generation != queuedGeneration || state.leaseToken != "" || state.leaseUntil != nil ||
		state.attempts != 1 || !state.nextAt.Equal(clock.Now().Add(outboxHoldRecheck)) {
		t.Fatalf("held row %d: generation %d, state %+v; want queued generation %d, one unleased deferral to the recheck", id, generation, state, queuedGeneration)
	}
	if facts := handler.facts(); len(facts) != 0 {
		t.Fatalf("held read applied %v, want no reply before release", facts)
	}

	held.releaseRow(id)
	clock.advance(outboxHoldRecheck)
	if fired := clock.fire(outboxHoldRecheck); fired != 1 {
		t.Fatalf("recheck timers fired = %d, want the original row's lane", fired)
	}
	testwait.Eventually(t, "the released original read applied its reply and finished", func() bool {
		return len(handler.facts()) == 1 && outboxRows(t, pool) == 0
	})
	facts := handler.facts()
	reply, ok := facts[0].(intake.CloseChecksRead)
	if !ok || reply.Generation != issue.Generation || !reply.ReadAt.Equal(clock.Now()) || reply.Answer == nil || reply.Failure != "" {
		t.Fatalf("the released read's reply = %#v, want a successful read at generation %d and time %s", facts, issue.Generation, clock.Now())
	}
	var applied bool
	eventID := fmt.Sprintf("close-read:%s:%d:2", issue.Key, id)
	if err := pool.QueryRow(context.Background(), `select exists(select 1 from processed_events where source = 'outbox' and event_id = $1)`, eventID).Scan(&applied); err != nil || !applied {
		t.Fatalf("the original row's reply %s was applied = %t, %v", eventID, applied, err)
	}
}

// A notice waiting for a later attempt is released by its architect's ready (releaseWaiting): the
// expedite that makes it due wakes its lane as it commits, and the notice is published with no
// timer fired — neither the lane's wait for the hour it was due at nor the sweep.
func TestAReleasedNoticeRunsOnItsLaneWhenTheReleaseCommits(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	noticeTree(t, pool, record.NewStore(), false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architect := architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	clock := microClock()
	publisher := &holderPublisher{}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", notices: publisher, supervisor: sup, project: "legion", owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	runner.records = wakingRecords(runner)
	runLanes(t, runner, clock)

	commitRows(t, pool, runner.records, "held-notice", mustOutboxRow(t, "LEGION-2",
		record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, clock.Now().Add(time.Hour)))
	testwait.Eventually(t, "the lane armed its wait for the hour", func() bool {
		live, _ := clock.armed(time.Hour)
		return live == 1
	})
	if _, delivered := publisher.snapshot(); len(delivered) != 0 {
		t.Fatalf("delivered %+v before the release, want nothing", delivered)
	}

	if err := runner.releaseWaiting(context.Background(), architect); err != nil {
		t.Fatalf("release the architect's notices: %v", err)
	}
	testwait.Eventually(t, "the released notice was published and its lane dropped its wait", func() bool {
		_, delivered := publisher.snapshot()
		live, _ := clock.armed(time.Hour)
		return len(delivered) == 1 && outboxRows(t, pool) == 0 && live == 0
	})
	_, delivered := publisher.snapshot()
	if got := deliveredKinds(t, delivered); fmt.Sprint(got) != "[pull-request-missing to LEGION-1]" {
		t.Fatalf("delivered %v, want the held pull-request-missing at the root architect", got)
	}
	_, hours := clock.armed(time.Hour)
	_, sweeps := clock.armed(outboxLease)
	if hours != 1 || sweeps != 1 {
		t.Fatalf("hour timers armed = %d and sweep timers armed = %d, want one each and neither fired", hours, sweeps)
	}
}

func TestProjectRecordsExpediteWakesOnlyWhenItMovedARow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	base := record.NewStore()
	now := time.Date(2026, 11, 20, 2, 0, 0, 0, time.UTC)
	row := mustOutboxRow(t, "LEGION-208", record.MessagePost{Body: "wake once"}, now.Add(time.Hour))
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		id, err := base.EnqueueID(ctx, tx, row)
		if err != nil {
			return err
		}
		row.ID = id
		return nil
	}); err != nil {
		t.Fatalf("enqueue the row: %v", err)
	}
	var wakes []string
	records := projectRecords{Store: base, project: "LEGION", wake: func(issue string, kind record.OutboxKind) {
		wakes = append(wakes, issue+":"+string(kind))
	}, log: quietLogger()}
	expedite := func(want bool) {
		t.Helper()
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			moved, err := records.ExpediteOutbox(ctx, tx, row, now)
			if err != nil {
				return err
			}
			if moved != want {
				t.Fatalf("expedite moved %t, want %t", moved, want)
			}
			if len(wakes) != 0 {
				t.Fatalf("expedite woke %v before its transaction committed", wakes)
			}
			return nil
		}); err != nil {
			t.Fatalf("expedite the row: %v", err)
		}
	}
	expedite(true)
	if fmt.Sprint(wakes) != "[LEGION-208:dispatch_message]" {
		t.Fatalf("wakes after the moved expedite = %v, want its one lane", wakes)
	}
	wakes = nil
	expedite(false)
	if len(wakes) != 0 {
		t.Fatalf("wakes after a no-op expedite = %v, want none", wakes)
	}
}

// An unlabelled todo event creates a held intent through admission's real waking store. A
// no-controller paying pass consumes it, and that commit must wake its lane so the empty lane
// retires and stops its far-future timer. A rolled-back payment leaves both the row and its
// existing timer held. Neither the future timer nor the sweep is fired in this proof.
func TestAConsumedTodoIntentRetiresItsLaneWithoutFiringItsHeldTimer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	clock := microClock()
	runner := &outbox{pool: pool, dispatchProject: "LEGION", log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	records := wakingRecords(runner)
	runner.records = records
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Clock: clock.Now}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, "LEGION", quietLogger())
	admission.UseClock(clock.Now)
	runLanes(t, runner, clock)

	const issue = "LEGION-208"
	if _, err := intake.ApplyFact(ctx, pool, "dispatch", "held-todo", intake.DispatchIssue{Key: issue, Seq: 1,
		Type: "issue.updated", Status: "todo", Title: "An unlabelled todo", ResolvedRepo: "acme/widgets"}, admission); err != nil {
		t.Fatalf("commit the todo event: %v", err)
	}
	heldWait := record.TodoHeldAt.Sub(clock.Now())
	testwait.Eventually(t, "the todo lane armed its held-row timer", func() bool {
		live, total := clock.armed(heldWait)
		return liveLanes(runner) == 1 && live == 1 && total == 1
	})
	var heldID int64
	var next time.Time
	if err := pool.QueryRow(ctx, `select id, next_at from outbox
		where kind = 'controller_notice' and issue = $1 and payload->>'kind' = 'todo'`, issue).Scan(&heldID, &next); err != nil {
		t.Fatalf("read the held intent: %v", err)
	}
	if !next.Equal(record.TodoHeldAt) {
		t.Fatalf("todo row is due %s, want held at %s", next, record.TodoHeldAt)
	}
	abort := errors.New("abort the paying pass")
	if _, err := intake.ApplyFact(ctx, pool, "owed-pass", "consume-todo", intake.OwedPass{}, admission,
		applyFunc(func(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
			var left bool
			if err := tx.QueryRow(ctx, "select exists(select 1 from outbox where id = $1)", heldID).Scan(&left); err != nil {
				return intake.Result{}, err
			}
			if left {
				t.Fatal("the paying pass did not consume its held intent before the rollback")
			}
			return intake.Result{}, abort
		})); !errors.Is(err, abort) {
		t.Fatalf("aborted payment returned %v, want %v", err, abort)
	}
	var afterID int64
	if err := pool.QueryRow(ctx, `select id, next_at from outbox
		where kind = 'controller_notice' and issue = $1 and payload->>'kind' = 'todo'`, issue).Scan(&afterID, &next); err != nil {
		t.Fatalf("read the held intent after rollback: %v", err)
	}
	if afterID != heldID || !next.Equal(record.TodoHeldAt) {
		t.Fatalf("rollback left todo row %d due %s, want original row %d still held", afterID, next, heldID)
	}
	if live, total := clock.armed(heldWait); live != 1 || total != 1 || liveLanes(runner) != 1 {
		t.Fatalf("rollback left %d live held timers of %d armed and %d lanes, want the original timer and lane", live, total, liveLanes(runner))
	}
	if owed, paid, _ := admission.OwedPasses(); owed != 1 || paid != 0 {
		t.Fatalf("rollback left owed=%d paid=%d, want 1, 0", owed, paid)
	}

	if result, err := intake.ApplyFact(ctx, pool, "owed-pass", "consume-todo", intake.OwedPass{}, admission); err != nil || result.Duplicate {
		t.Fatalf("commit the paying pass: %+v, %v; want a new committed payment", result, err)
	}
	testwait.Eventually(t, "the consumed todo's lane retired and stopped its held timer", func() bool {
		live, _ := clock.armed(heldWait)
		return liveLanes(runner) == 0 && live == 0 && outboxRowsOf(t, pool, issue) == 0
	})
	if owed, paid, _ := admission.OwedPasses(); owed != 1 || paid != 1 {
		t.Fatalf("committed payment left owed=%d paid=%d, want 1, 1", owed, paid)
	}
	if _, total := clock.armed(heldWait); total != 1 {
		t.Fatalf("the held timer was armed %d times, want once and stopped without firing", total)
	}
	if live, total := clock.armed(runner.sweepInterval()); live != 1 || total != 1 {
		t.Fatalf("sweep timers: %d live of %d armed, want the original unfired sweep", live, total)
	}
}

// A start blocked on the runtime holds only its own issue's lifecycle rows. Another issue's status
// write made while it blocks lands at once; the issue's own second lifecycle row, written while
// its start blocks, waits — the lanes run on around it — and runs once the start has returned.
func TestAStartBlockedOnTheRuntimeHoldsOnlyItsOwnIssuesLifecycleLane(t *testing.T) {
	t.Parallel()
	tree := startLaneTree(t, nil)
	tree.holdArchitectStart(t)

	status := func(t *testing.T) record.OutboxRow {
		t.Helper()
		return mustOutboxRow(t, "LEGION-209", record.OrdinaryStatusWrite("in_progress", "todo", ""), tree.clock.Now())
	}
	tree.commit(t, "other-status", status(t))
	testwait.Eventually(t, "the other issue's status landed", func() bool {
		return tree.client.count() == 1 && outboxRowsOf(t, tree.pool, "LEGION-209") == 0
	})
	tree.blocked(t, "after the other issue's status landed")

	tree.commit(t, "own-implementer", tree.start(t, claim.RoleImplementer))
	// Another write of the other issue lands meanwhile, so the lanes ran while the row waited.
	tree.commit(t, "other-status-again", status(t))
	testwait.Eventually(t, "the other issue's second status landed", func() bool {
		return tree.client.count() == 2 && outboxRowsOf(t, tree.pool, "LEGION-209") == 0
	})
	ids := outboxIDs(t, tree.pool)
	if len(ids) != 2 {
		t.Fatalf("outbox rows = %v, want the blocked start and the implementer's start behind it", ids)
	}
	if held := rowStateOf(t, tree.pool, ids[1]); held.leaseToken != "" || tree.provisions.Load() != 1 {
		t.Fatalf("the implementer's start is leased %q after %d provisions, want unleased behind the blocked start, which provisioned once", held.leaseToken, tree.provisions.Load())
	}
	tree.blocked(t, "with the implementer's start behind it")

	tree.spawn.gate.open()
	testwait.Eventually(t, "both starts ran", func() bool { return outboxRows(t, tree.pool) == 0 })
	if got := spawnedRoles(tree.rt); fmt.Sprint(got) != "[architect implementer]" || tree.provisions.Load() != 2 {
		t.Fatalf("launched %v after %d provisions, want the architect then the implementer, each provisioned", got, tree.provisions.Load())
	}
}

func TestEngineRunStopReachesSiblingBesideBlockedLifecycleWork(t *testing.T) {
	for _, blocked := range []string{"start", "disconnected launcher"} {
		t.Run(blocked, func(t *testing.T) {
			tree := startLaneTree(t, nil)
			ctx := testwait.Context(t)
			sup := tree.runner.supervisor
			install := func(role claim.Role) record.EngineRunStop {
				t.Helper()
				token, err := claim.NewToken("legion", tree.root.Key, role)
				if err != nil {
					t.Fatal(err)
				}
				loc, err := tree.rt.Spawn(ctx, runtime.SpawnSpec{Claim: token, Role: role, Generation: 1})
				if err != nil {
					t.Fatal(err)
				}
				c := supervise.Claim{Token: token, Role: role, Issue: tree.root.Key, Tree: tree.root.Tree,
					Project: "legion", Generation: 1, Session: "ses-" + string(role), State: supervise.StateIdle, Locator: &loc}
				m, err := supervise.NewMachine(ctx, sup.deps, c)
				if err != nil {
					t.Fatal(err)
				}
				sup.mu.Lock()
				sup.add(token, m)
				sup.mu.Unlock()
				return record.EngineRunStop{Claim: token, Generation: c.Generation, Session: c.Session}
			}
			sibling := install(claim.RoleImplementer)
			rows := []record.OutboxRow{mustOutboxRow(t, tree.root.Key, sibling, tree.clock.Now())}
			if blocked == "start" {
				tree.holdArchitectStart(t)
			} else {
				first := install(claim.RoleTester)
				tree.spawn.blockedRelease, tree.spawn.releaseGate = first.Claim, newGate()
				t.Cleanup(tree.spawn.releaseGate.open)
				rows = append([]record.OutboxRow{mustOutboxRow(t, tree.root.Key, first, tree.clock.Now())}, rows...)
			}
			tree.commit(t, "run-stop", rows...)
			if tree.spawn.releaseGate != nil {
				testwait.Eventually(t, "the tester's release to reach its disconnected launcher", func() bool {
					return tree.spawn.releaseGate.entries() == 1
				})
			}
			testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the sibling's process to stop before the blocked call returns", func() bool {
				for _, call := range tree.rt.Calls() {
					if call.Method == "Release" && call.Released.Claim == sibling.Claim && call.Released.Locator != nil {
						return true
					}
				}
				return false
			})
		})
	}
}

// A fact of an issue whose lifecycle lane is blocked commits as any fact does: the wake its row
// registers returns at once rather than waiting on the lane, so the fact is applied within a
// bound, and the board row it wrote runs beside the blocked start.
func TestACommitOnABlockedLifecycleLanesIssueReturnsAtOnceAndItsBoardRowRuns(t *testing.T) {
	t.Parallel()
	tree := startLaneTree(t, nil)
	tree.holdArchitectStart(t)

	began := time.Now()
	tree.commit(t, "own-status", mustOutboxRow(t, tree.root.Key, record.OrdinaryStatusWrite("in_progress", "todo", ""), tree.clock.Now()))
	if took := time.Since(began); took > 2*time.Second {
		t.Fatalf("the fact took %s to commit with the issue's lifecycle lane blocked, want it back within 2s", took)
	}
	testwait.Eventually(t, "the issue's status landed beside its blocked start", func() bool {
		return tree.client.count() == 1 && outboxRowsOf(t, tree.pool, tree.root.Key) == 1
	})
	tree.blocked(t, "after the issue's status landed")

	tree.spawn.gate.open()
	testwait.Eventually(t, "the start ran", func() bool { return outboxRows(t, tree.pool) == 0 })
}

// One issue's status writes reach Dispatch in the order the workflow made them when the lane
// runs them: the newer row waits behind the older while it backs off, and once the backoff's
// timer fires the older lands and then the newer, nothing drained by hand.
func TestTheLaneWritesOneIssuesStatusesInOrderWhenTheOlderFailsFirst(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	clock := microClock()
	now := clock.Now()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("testing", "in_progress", ""), now))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("needs_review", "testing", ""), now))
	board := &laneBoard{status: "in_progress", failures: 1}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: board, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	runLanes(t, runner, clock)

	backoff := fault.Backoff(0)
	testwait.Eventually(t, "the older row failed and its lane armed its backoff", func() bool {
		live, _ := clock.armed(backoff)
		return live == 1
	})
	if landed, left := board.statuses(), outboxRows(t, pool); len(landed) != 0 || left != 2 {
		t.Fatalf("while the older row backs off: landed %v with %d rows left, want nothing landed and both rows kept", landed, left)
	}

	clock.advance(backoff)
	if fired := clock.fire(backoff); fired != 1 {
		t.Fatalf("backoff timers fired = %d, want the lane's", fired)
	}
	testwait.Eventually(t, "both statuses landed", func() bool { return outboxRows(t, pool) == 0 })
	if got := board.statuses(); fmt.Sprint(got) != "[testing needs_review]" {
		t.Fatalf("statuses landed %v, want testing then needs_review", got)
	}
}

// Two notices of one tree for one architect, from two issues, reach it in the order they were
// written though they run on two lanes: the newer finds the older unfinished and waits
// (errNoticeWaits) on its first backoff, and once the older has gone and that backoff's timer
// fires, the newer is published — after the older, never before it.
func TestANewerNoticeOnAnotherLaneWaitsBehindTheOlderAndFollowsItAfterOneBackoff(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	noticeTree(t, pool, record.NewStore(), false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	clock := microClock()
	publisher := &gatedPublisher{holderPublisher: &holderPublisher{}, gate: newGate()}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", notices: publisher, supervisor: sup, project: "legion", owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	runner.records = wakingRecords(runner)
	runLanes(t, runner, clock, publisher.gate.open)

	notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
	commitRows(t, pool, runner.records, "older", mustOutboxRow(t, "LEGION-2", notice, clock.Now()))
	testwait.Eventually(t, "the older notice reached the publisher", func() bool { return publisher.gate.entries() == 1 })
	commitRows(t, pool, runner.records, "newer", mustOutboxRow(t, "LEGION-3", notice, clock.Now()))
	backoff := fault.Backoff(0)
	testwait.Eventually(t, "the newer notice waited and its lane armed the backoff", func() bool {
		live, _ := clock.armed(backoff)
		return live == 1
	})
	if _, delivered := publisher.snapshot(); len(delivered) != 0 || publisher.gate.entries() != 1 || outboxRows(t, pool) != 2 {
		t.Fatalf("while the older notice is held in the publisher: delivered %+v, %d publishes, %d rows; want none, the older's alone, both rows",
			delivered, publisher.gate.entries(), outboxRows(t, pool))
	}

	publisher.gate.open()
	testwait.Eventually(t, "the older notice was published and finished", func() bool {
		_, delivered := publisher.snapshot()
		return len(delivered) == 1 && outboxRows(t, pool) == 1
	})
	clock.advance(backoff)
	if fired := clock.fire(backoff); fired != 1 {
		t.Fatalf("backoff timers fired = %d, want the newer notice's lane's", fired)
	}
	testwait.Eventually(t, "the newer notice followed", func() bool { return outboxRows(t, pool) == 0 })
	_, delivered := publisher.snapshot()
	messages := make([]string, len(delivered))
	for i, published := range delivered {
		messages[i] = published.message
	}
	want := []string{noticeSummary(notice.Kind, "LEGION-2"), noticeSummary(notice.Kind, "LEGION-3")}
	if fmt.Sprint(messages) != fmt.Sprint(want) {
		t.Fatalf("published %v, want %v: the older first, then the newer", messages, want)
	}
}

// One issue's lifecycle rows run one at a time, in id order: with two starts due, the second's
// provision and launch begin only once the first has returned from the runtime.
func TestALifecycleLaneRunsOneRowAtATimeInIdOrder(t *testing.T) {
	t.Parallel()
	tree := startLaneTree(t, nil)
	tree.commit(t, "two-starts", tree.start(t, claim.RoleArchitect), tree.start(t, claim.RoleImplementer))
	testwait.Eventually(t, "the architect's start reached Spawn", func() bool { return tree.spawn.gate.entries() == 1 })
	ids := outboxIDs(t, tree.pool)
	if len(ids) != 2 {
		t.Fatalf("outbox rows = %v, want the two starts", ids)
	}
	if second := rowStateOf(t, tree.pool, ids[1]); second.leaseToken != "" || tree.provisions.Load() != 1 {
		t.Fatalf("the second start is leased %q after %d provisions, want it unleased behind the first, which provisioned once", second.leaseToken, tree.provisions.Load())
	}
	tree.blocked(t, "with the second start due behind the first")

	tree.spawn.gate.open()
	testwait.Eventually(t, "both starts ran", func() bool { return outboxRows(t, tree.pool) == 0 })
	if got := spawnedRoles(tree.rt); fmt.Sprint(got) != "[architect implementer]" || tree.spawn.gate.entries() != 2 || tree.provisions.Load() != 2 {
		t.Fatalf("launched %v through %d Spawn calls after %d provisions, want the architect then the implementer, two of each", got, tree.spawn.gate.entries(), tree.provisions.Load())
	}
}

// An issue's notice runs on its board lane beside its blocked lifecycle lane: the notice is
// published to the issue's architect while that architect's start is still held in Spawn.
func TestAnIssuesNoticePublishesWhileItsLifecycleRowBlocksOnTheRuntime(t *testing.T) {
	t.Parallel()
	tree := startLaneTree(t, nil)
	tree.holdArchitectStart(t)

	tree.commit(t, "own-notice", mustOutboxRow(t, tree.root.Key, record.Notice{Kind: "design-approved", Version: 2}, tree.clock.Now()))
	testwait.Eventually(t, "the notice was published beside the blocked start", func() bool {
		_, delivered := tree.publisher.snapshot()
		return len(delivered) == 1 && outboxRowsOf(t, tree.pool, tree.root.Key) == 1
	})
	if _, delivered := tree.publisher.snapshot(); delivered[0].topic != architectTopic(t, tree.root.Key) {
		t.Fatalf("the notice went to %s, want the issue's architect's role topic", delivered[0].topic)
	}
	tree.blocked(t, "after the notice was published")

	tree.spawn.gate.open()
	testwait.Eventually(t, "the start ran", func() bool { return outboxRows(t, tree.pool) == 0 })
}

// A row that runs long keeps its lease: every third of the lease a tick moves the lease a whole
// lease ahead, so the sweep that comes while it runs — at the very moment the first lease would
// have lapsed — claims nothing again, and the row finishes once, with one write.
func TestALaneRenewsItsRunningRowsLeaseAndNoSweepClaimsItAgain(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	clock := microClock()
	entered, release := make(chan struct{}), make(chan struct{})
	var released sync.Once
	client := &blockingDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "todo"}, entered: entered, release: release}
	logs := &testlog.Buffer{}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, log: slog.New(slog.NewJSONHandler(logs, nil)), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("in_progress", "todo", ""), clock.Now()))
	runLanes(t, runner, clock, func() { released.Do(func() { close(release) }) })
	testwait.Receive(t, "the lane's status write", entered)

	id := outboxIDs(t, pool)[0]
	claimed := rowStateOf(t, pool, id)
	if claimed.leaseToken == "" || claimed.leaseUntil == nil || !claimed.leaseUntil.Equal(clock.Now().Add(outboxLease)) {
		t.Fatalf("the running row is leased %q until %v, want a lease of %s from its claim", claimed.leaseToken, claimed.leaseUntil, outboxLease)
	}
	lease := *claimed.leaseUntil
	renewEvery := outboxLease / 3
	for tick := range 6 {
		clock.advance(renewEvery)
		if fired := clock.fire(renewEvery); fired != 1 {
			t.Fatalf("tick %d: renewal timers fired = %d, want the running row's", tick, fired)
		}
		renewed := rowStateOf(t, pool, id)
		if renewed.leaseUntil == nil || !renewed.leaseUntil.After(lease) || !renewed.leaseUntil.Equal(clock.Now().Add(outboxLease)) {
			t.Fatalf("tick %d: lease_until = %v after %v, want it moved a whole lease ahead of now", tick, renewed.leaseUntil, lease)
		}
		lease = *renewed.leaseUntil
		if tick == 2 {
			// The sweep at the moment the first lease would have lapsed.
			fireSweep(t, clock)
		}
		if state := rowStateOf(t, pool, id); client.count() != 1 || state.leaseToken != claimed.leaseToken {
			t.Fatalf("tick %d: %d writes, lease token %q; want the one write under the one lease %q", tick, client.count(), state.leaseToken, claimed.leaseToken)
		}
	}

	released.Do(func() { close(release) })
	testwait.Eventually(t, "the row finished and its renewal stopped", func() bool {
		live, _ := clock.armed(renewEvery)
		return outboxRows(t, pool) == 0 && live == 0
	})
	if got := client.count(); got != 1 {
		t.Fatalf("status writes = %d, want the one", got)
	}
	// The run ended 60 s after its claim, past the claim's own lease, but within the lease its last
	// renewal committed: the lane logs no line of a run past its lease.
	if lines := loggedMessages(t, logs.String(), ranPastItsLeaseLine); len(lines) != 0 {
		t.Fatalf("the lane logged %d lines of a run past its lease for a row whose renewals kept its lease live: %v", len(lines), lines)
	}
}

// A row whose runner died mid-run — leased by a token nobody holds — runs again once the lease has
// lapsed, on the sweep after the lapse, with no restart: the sweep before the lapse starts its
// lane, which finds the row another's and exits.
func TestTheSweepAfterALeasesLapseStartsItsLaneAgainWithoutARestart(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	clock := microClock()
	client := &blockingDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "todo"}}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	runLanes(t, runner, clock)

	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("in_progress", "todo", ""), clock.Now()))
	if _, err := pool.Exec(context.Background(), "update outbox set lease_token = 'a-runner-that-died', lease_until = $1", clock.Now().Add(outboxLease/2)); err != nil {
		t.Fatalf("leave a lease nobody holds on the row: %v", err)
	}

	fireSweep(t, clock)
	testwait.Eventually(t, "the lane the sweep started found the row leased and exited", func() bool { return liveLanes(runner) == 0 })
	if got, left := client.count(), outboxRows(t, pool); got != 0 || left != 1 {
		t.Fatalf("before the lease lapsed: %d writes with %d rows left, want none and the leased row", got, left)
	}

	clock.advance(outboxLease)
	fireSweep(t, clock)
	testwait.Eventually(t, "the row ran after its lease lapsed", func() bool {
		return client.count() == 1 && outboxRows(t, pool) == 0
	})
}

// An outbox given a sweep interval of its own (sweepEvery, which a whole daemon takes from
// overrides.outboxSweep) arms each sweep for that interval, and the sweep it fires finds a lapsed
// lease as the daemon's would: a whole-daemon test that lets a lease lapse behind the daemon waits
// that interval for the row, not outboxLease of the wall clock.
func TestRunSweepsAtTheOutboxsOwnInterval(t *testing.T) {
	t.Parallel()
	const every = 5 * time.Second
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	clock := microClock()
	client := &blockingDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "todo"}}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, log: quietLogger(), sweepEvery: every, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	runLanes(t, runner, clock)
	if _, armed := clock.armed(outboxLease); armed != 0 {
		t.Fatalf("sweep timers armed for outboxLease = %d, want none: the outbox names an interval of its own", armed)
	}

	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("in_progress", "todo", ""), clock.Now()))
	if _, err := pool.Exec(context.Background(), "update outbox set lease_token = 'a-runner-that-died', lease_until = $1", clock.Now().Add(every/2)); err != nil {
		t.Fatalf("leave a lease nobody holds on the row: %v", err)
	}
	clock.advance(every)
	if fired := clock.fire(every); fired != 1 {
		t.Fatalf("sweep timers fired = %d, want the one Run armed", fired)
	}
	testwait.Eventually(t, "the row ran at the sweep after its lease lapsed", func() bool {
		return client.count() == 1 && outboxRows(t, pool) == 0
	})
}

// The daemon's stop joins its lanes: Run, its context cancelled while a lane holds a row blocked in
// Dispatch, returns only once that lane has. The row's write failed on the stop, so the row is
// retried with its lease cleared, on a settle the stop's context does not cut short; until the
// block lifts the row is still the lane's, under its lease.
func TestRunReturnsOnlyAfterItsLanesAndSettlesTheRowAStopInterrupted(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	clock := microClock()
	entered, release := make(chan struct{}), make(chan struct{})
	var released sync.Once
	client := &blockingDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "todo"}, entered: entered, release: release, fail: errors.New("dispatch: context canceled")}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, now: clock.Now, clock: clock, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: clock.Now}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("in_progress", "todo", ""), clock.Now()))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		runner.Run(ctx)
		close(done)
	}()
	defer func() {
		released.Do(func() { close(release) })
		cancel()
		testwait.Receive(t, "Run to return", done)
	}()
	testwait.Receive(t, "the lane's status write", entered)
	id := outboxIDs(t, pool)[0]

	cancel()
	select {
	case <-done:
		t.Fatal("Run returned while its lane held a row blocked in Dispatch")
	default:
	}
	if leased := rowStateOf(t, pool, id); leased.leaseToken == "" || leased.attempts != 0 {
		t.Fatalf("before the block lifted the row is leased %q with %d attempts, want still the lane's under its lease", leased.leaseToken, leased.attempts)
	}

	released.Do(func() { close(release) })
	testwait.Receive(t, "Run to return after the block lifted", done)
	retried := rowStateOf(t, pool, id)
	if retried.leaseToken != "" || retried.attempts != 1 || !retried.nextAt.Equal(clock.Now().Add(fault.Backoff(0))) {
		t.Fatalf("after Run returned the row is leased %q with %d attempts, due %v; want it retried unleased on its first backoff, due %v",
			retried.leaseToken, retried.attempts, retried.nextAt, clock.Now().Add(fault.Backoff(0)))
	}
	if got := client.count(); got != 1 {
		t.Fatalf("status writes = %d, want the one the stop interrupted", got)
	}
}

// heldWarnings is each line in the JSON log saying a row is held behind its issue's running
// lifecycle row, as (row, waitsOn).
func heldWarnings(t *testing.T, logged string) [][2]int64 {
	t.Helper()
	var warnings [][2]int64
	for _, line := range strings.Split(strings.TrimSpace(logged), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("read log line %q: %v", line, err)
		}
		if entry["msg"] != "outbox row held behind its issue's running lifecycle row" {
			continue
		}
		row, _ := entry["row"].(float64)
		waitsOn, _ := entry["waitsOn"].(float64)
		warnings = append(warnings, [2]int64{int64(row), int64(waitsOn)})
	}
	return warnings
}

// A lifecycle row that runs long is what an operator looks at when the issue's next start or stop
// does not happen: its lease renewal logs each lifecycle row held behind it, once, when that row
// has waited heldWarnAfter behind it, naming the held row and the running one — and nothing before
// then. The wait is counted from the later of the held row's due time and the moment the running
// row began its run: a row a project's pause held keeps the due time it had, which can be hours
// before the row ahead of it began.
func TestARunningLifecycleRowLogsEachRowHeldBehindItOnceItHasWaitedLong(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// due is how long before the running row began its run the held row fell due.
		due time.Duration
	}{
		{name: "a row due as the running row began"},
		{name: "a row a pause held, due an hour before the running row began", due: time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logged syncBuffer
			tree := startLaneTree(t, slog.New(slog.NewJSONHandler(&logged, nil)))
			tree.holdArchitectStart(t)
			implementer := tree.start(t, claim.RoleImplementer)
			implementer.NextAt = implementer.NextAt.Add(-tc.due)
			tree.commit(t, "own-implementer", implementer)
			ids := outboxIDs(t, tree.pool)
			if len(ids) != 2 {
				t.Fatalf("outbox rows = %v, want the running start and the one held behind it", ids)
			}
			running, held := ids[0], ids[1]

			renewEvery := outboxLease / 3
			tick := func() {
				t.Helper()
				tree.clock.advance(renewEvery)
				if fired := tree.clock.fire(renewEvery); fired != 1 {
					t.Fatalf("renewal timers fired = %d, want the running row's", fired)
				}
			}
			ticks := int(heldWarnAfter / renewEvery)
			for range ticks - 1 {
				tick()
			}
			if got := heldWarnings(t, logged.String()); len(got) != 0 {
				t.Fatalf("held rows logged %v after %s, want none before %s", got, heldWarnAfter-renewEvery, heldWarnAfter)
			}
			tick()
			if got := heldWarnings(t, logged.String()); len(got) != 1 || got[0] != [2]int64{held, running} {
				t.Fatalf("held rows logged %v after %s, want row %d held behind row %d, once", got, heldWarnAfter, held, running)
			}
			tick()
			if got := heldWarnings(t, logged.String()); len(got) != 1 {
				t.Fatalf("held rows logged %v after %s, want the one line, not one per tick", got, heldWarnAfter+renewEvery)
			}
			if lease := rowStateOf(t, tree.pool, running); lease.leaseUntil == nil || !lease.leaseUntil.Equal(tree.clock.Now().Add(outboxLease)) {
				t.Fatalf("the running row's lease_until = %v, want renewed to a lease ahead of now", lease.leaseUntil)
			}
			tree.blocked(t, "after the held row was logged")

			tree.spawn.gate.open()
			testwait.Eventually(t, "both starts ran", func() bool { return outboxRows(t, tree.pool) == 0 })
		})
	}
}

// The daemon's outbox (workflowRuntime.newOutbox) lists the core-point lane on the daemon's one
// clock and every other lane on the wall clock, which the store writes those rows due by: a
// pause's stops and releases are due at the database's now() (store's insertOutboxRow). The
// daemon's clock here stands an hour behind the wall, as a test's clock that stands still falls
// behind it. A notice written due at the database's now() is due on its lane at once; on the
// core-point lane a point due on the daemon's clock is due, and one due on the wall clock is not.
// Each lane's moment is the one its drain lists at (outbox.drain), read on an issue with no rows,
// so nothing runs.
func TestTheDaemonsOutboxListsTheCorePointLaneOnItsClockAndEveryOtherLaneOnTheWallClock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const issue, empty = "LEGION-208", "LEGION-209"
	behind := time.Now().Add(-time.Hour).UTC().Truncate(time.Millisecond)
	w := &workflowRuntime{pool: pool, records: records, projectID: "legion", dispatchProject: "LEGION", stateDir: t.TempDir(),
		log: quietLogger(), now: func() time.Time { return behind }}
	out := w.newOutbox(nil, nil, nil, nil, false)

	notice := mustOutboxRow(t, issue, record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, behind)
	var noticeID int64
	if err := pool.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
		values ($1, $2, $3, 0, now(), '', '') returning id`, string(notice.Kind), issue, string(notice.Payload)).Scan(&noticeID); err != nil {
		t.Fatalf("write the notice due at the database's now(): %v", err)
	}
	point := func(id int64, due time.Time) record.OutboxRow {
		return mustOutboxRow(t, issue, record.CorePoint{Core: workflowcore.Name, Project: "LEGION", ID: id, Due: due.UnixMilli(),
			Obligation: record.ObligationRef{Kind: "step", Subject: issue + "/default/1/implementer/1", Episode: 1}, Point: "work"}, due)
	}
	enqueueOutbox(t, pool, records, point(1, behind.Add(-time.Minute)))
	enqueueOutbox(t, pool, records, point(2, time.Now().UTC()))

	due := func(lane record.OutboxLane) []record.OutboxRow {
		t.Helper()
		kinds := record.LaneKinds(lane)
		drained, at := out.drain(ctx, empty, kinds)
		if !drained {
			t.Fatalf("the %s lane of %s, which has no rows, did not drain", lane, empty)
		}
		rows, err := out.listDue(ctx, issue, kinds, at)
		if err != nil {
			t.Fatalf("list the %s lane of %s at %s: %v", lane, issue, at, err)
		}
		return rows
	}
	if rows := due(record.LaneOf(record.OutboxKindNotice)); len(rows) != 1 || rows[0].ID != noticeID {
		t.Fatalf("the notice lane lists %+v, want the notice %d written due at the database's now(): the lane reads the wall clock", rows, noticeID)
	}
	rows := due(record.LaneCorePoint)
	if len(rows) != 1 {
		t.Fatalf("the core-point lane lists %+v, want the one point due on the daemon's clock: the lane reads the daemon's clock", rows)
	}
	decoded, err := record.DecodeOutboxPayload(rows[0])
	if p, ok := decoded.(record.CorePoint); err != nil || !ok || p.ID != 1 {
		t.Fatalf("the core-point lane lists %+v (%v), want point 1, due on the daemon's clock, and not point 2, due on the wall clock", decoded, err)
	}
}
