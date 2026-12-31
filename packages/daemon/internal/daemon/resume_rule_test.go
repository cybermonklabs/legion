package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func readyClaimOf(t *testing.T, sup *supervisor, token claim.Token, role claim.Role) {
	t.Helper()
	readyClaimAs(t, sup, token, role, "ses-"+string(role))
}

func readyClaimAs(t *testing.T, sup *supervisor, token claim.Token, role claim.Role, session string) {
	t.Helper()
	machine, ok := sup.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	generation := machine.Claim().Generation
	file := "/tmp/" + strings.TrimPrefix(session, "ses-") + ".jsonl"
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: session, SessionFile: file},
		supervise.RequestReady{Claim: token, Generation: generation, Session: session},
	} {
		if err := machine.Handle(context.Background(), ev); err != nil {
			t.Fatalf("handle %T for %s: %v", ev, token, err)
		}
	}
}

func launchedClaim(t *testing.T, sup *supervisor, tree, issue string, role claim.Role) claim.Token {
	t.Helper()
	token := mustClaimToken(t, issue, role)
	launchedClaimAs(t, sup, tree, issue, role, "ses-"+string(role), token)
	return token
}

func launchedClaimAs(t *testing.T, sup *supervisor, tree, issue string, role claim.Role, session string, token claim.Token) *supervise.Machine {
	t.Helper()
	machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{
		Token: token, Project: "legion", Tree: tree, Issue: issue, Role: role, State: supervise.StateQueued,
	})
	if err != nil {
		t.Fatalf("create %s: %v", token, err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	if err := machine.Handle(context.Background(), supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatalf("spawn %s: %v", token, err)
	}
	readyClaimAs(t, sup, token, role, session)
	return machine
}

func resumesOf(rt *fake.Runtime, token claim.Token) []fake.Call {
	var of []fake.Call
	for _, call := range rt.CallsOf("Resume") {
		if call.Spec.Claim == token || call.Locator.Claim == token {
			of = append(of, call)
		}
	}
	return of
}

func resumeTaskOf(t testing.TB, pool *store.Pool, engine *workflow.Engine, key string) string {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the read of the resume task of %s: %v", key, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	issue, err := record.NewStore().Issue(ctx, tx, key)
	if err != nil || issue == nil {
		t.Fatalf("read the record of %s: %+v, %v", key, issue, err)
	}
	s, err := engine.PromotedScope(ctx, tx, *issue, issue.RunWorkerAt(nil, "", issue.Phase))
	if err != nil {
		t.Fatalf("read the scope of %s for its resume task: %v", key, err)
	}
	task, err := engine.ResumeTask(ctx, tx, s)
	if err != nil {
		t.Fatalf("compose the resume task of %s: %v", key, err)
	}
	return task
}

func implementerStartHolds(task, resume, branch string) bool {
	line, rest, ok := strings.Cut(resume, "\n")
	inserted, opened := strings.CutPrefix(task, line+"\n")
	if !ok || !opened || !strings.HasSuffix(inserted, rest) {
		return false
	}
	inserted = strings.TrimSuffix(inserted, rest)
	return strings.HasPrefix(inserted, "Run `\"$(which legion)\" working-copy --branch "+branch+" ") && !strings.Contains(rest, "working-copy --branch ")
}

func TestABootRuleResumeThatSpendsTheLaunchBudgetFinishes(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	tester := launchedClaim(t, sup, issue.Tree, issue.Key, claim.RoleTester)
	machine, _ := sup.Machine(tester)
	if err := machine.Handle(context.Background(), supervise.RequestEnd{Claim: tester, Reason: "LEGION-208 is backlog"}); err != nil {
		t.Fatalf("the daemon's end of the session: %v", err)
	}
	unschedulable := errors.New("the pod was never scheduled")
	for range 20 {
		rt.ScriptResume(fake.SpawnResult{Err: unschedulable})
	}
	clock := time.Now()
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion",
		now: func() time.Time { return clock }, tokens: outboxTokens{}, stateDir: t.TempDir(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
		acts: outboxActs{provision: func(_ context.Context, request workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + request.Issue}, nil
		}}}
	engine := workflow.New(records, workflow.Config{Project: issue.Project}, quietLogger(), workflowtest.Core)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester,
		Generation: 1, Phase: phase.Testing, Task: resumeTaskOf(t, pool, engine, issue.Key), ResumeTask: true, RuleResume: true}, clock))

	for tick := range 6 {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("tick %d: %v", tick, err)
		}
		testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
		clock = clock.Add(2 * time.Minute)
	}
	limit := sup.deps.Limits.LaunchFailures
	if got := machine.Claim().State; got != supervise.StateFailed || len(resumesOf(rt, tester)) != limit || outboxRows(t, pool) != 0 {
		t.Fatalf("after six ticks the tester is %s after %d launches with %d rows left; want failed after its budget of %d launches and the row finished",
			got, len(resumesOf(rt, tester)), outboxRows(t, pool), limit)
	}
}

func TestTheLingersEndWaitsForTheArchitectsTurnToEnd(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	until := time.Now().Add(time.Hour)
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}
	putOutboxIssue(t, pool, records, root)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	clock := newWaveClock()
	sup.deps.Clock = clock
	architect := launchedClaim(t, sup, root.Key, root.Key, claim.RoleArchitect)
	machine, _ := sup.Machine(architect)
	ctx := context.Background()
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: architect}); err != nil {
		t.Fatalf("the architect's turn: %v", err)
	}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion", now: time.Now,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "end_session", Tree: root.Tree, Role: claim.RoleArchitect,
		Generation: 1, Reason: "the tree of LEGION-208 lingers"}, time.Now()))

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the linger's end: %v", err)
	}
	clock.advance(3 * sup.deps.Timeouts.Stop)
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if got := machine.Claim().State; got != supervise.StateWorking || len(rt.CallsOf("Stop")) != 0 {
		t.Fatalf("three stop timeouts into the turn the architect is %s after %d stops, want its turn still running",
			got, len(rt.CallsOf("Stop")))
	}
	var pendingEnd int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'end_session'`,
		root.Key).Scan(&pendingEnd); err != nil || pendingEnd != 1 {
		t.Fatalf("the running architect has %d pending end rows (%v), want the original end held for retry", pendingEnd, err)
	}
	endTurn(ctx, t, machine, architect)
	if _, err := pool.Exec(ctx, `update outbox set next_at = now()`); err != nil {
		t.Fatal(err)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the linger's end again after the turn: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if got := machine.Claim().State; got != supervise.StateQueued || len(rt.CallsOf("Stop")) != 1 || outboxRows(t, pool) != 0 {
		t.Fatalf("after its turn the architect is %s after %d stops with %d rows queued, want its session ended once and the row finished",
			got, len(rt.CallsOf("Stop")), outboxRows(t, pool))
	}
}

func suspendedBefore0038(t *testing.T, sup *supervisor, tree, issue string, role claim.Role) claim.Token {
	t.Helper()
	token := claim.ControllerToken("legion")
	if role != claim.RoleController {
		token = mustClaimToken(t, issue, role)
	}
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: tree, Issue: issue, Role: role,
		Generation: 1, State: supervise.StateQueued,
		Session: "ses-" + string(role), SessionFile: "/tmp/" + string(role) + ".jsonl"}); err != nil {
		t.Fatalf("create the pre-0038 suspended %s: %v", role, err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	return token
}

func TestAStartResumesAClaimSuspendedBeforeItsSourceWasRecorded(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	tester := suspendedBefore0038(t, sup, issue.Tree, issue.Key, claim.RoleTester)
	clock := time.Now()
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion",
		now: func() time.Time { return clock }, tokens: outboxTokens{}, stateDir: t.TempDir(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
		acts: outboxActs{provision: func(_ context.Context, request workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + request.Issue}, nil
		}}}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester,
		Generation: 1, Phase: phase.Testing, Task: "Test it."}, clock))

	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the start: %v", err)
	}
	machine, _ := sup.Machine(tester)
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if got := machine.Claim(); len(resumesOf(rt, tester)) != 1 || got.State != supervise.StateLaunching || outboxRows(t, pool) != 0 ||
		got.Pending == nil || got.Pending.Task != "Test it." {
		t.Fatalf("after the start the tester is %s with %d resumes, %d rows and pending %+v; want its session relaunched once, the start run and its task held",
			got.State, len(resumesOf(rt, tester)), outboxRows(t, pool), got.Pending)
	}
}

func TestTheControllerKeeperResumesAControllerSuspendedBeforeItsSourceWasRecorded(t *testing.T) {
	t.Parallel()
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token := suspendedBefore0038(t, sup, "", "", claim.RoleController)
	machine, _ := sup.Machine(token)
	keeper := newControllerKeeper(context.Background(), sup, "legion", time.Minute, quietLogger())
	if err := keeper.keep(); err != nil {
		t.Fatalf("keep the controller: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if len(resumesOf(rt, token)) != 1 || machine.Claim().State != supervise.StateLaunching {
		t.Fatalf("the keeper left the controller %s after %d resumes, want it resumed once", machine.Claim().State, len(resumesOf(rt, token)))
	}
}

const (
	readmitTreeRoot     = "LEGION-208"
	readmitTreeChild    = "LEGION-209"
	readmitTreeTask     = "build"
	readmitTreeArtifact = "artifact-1"
)

type readmitTreeDispatch struct {
	*childArchitectBoard
	dispatch.RunReports
	definition dispatch.WorkflowTask
	placement  report.Placement
	mu         sync.Mutex
	slot       dispatch.WorkflowTaskSlot
	attempts   []dispatch.WorkflowAttempt
	readiness  int64
	grants     []string
	released   []string
	closed     map[string]dispatch.TaskRelease
	confirmed  []dispatch.TaskLaunchEnd
	releases   int
	opened     []string
}

func (d *readmitTreeDispatch) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	recorded, err := store.ReadOnly(ctx, d.rig.pool, "read the record of "+key+" for the rig's workflow read", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return d.rig.records.Issue(ctx, tx, key)
	})
	if err != nil {
		return dispatch.WorkflowSnapshot{}, err
	}
	if recorded == nil {
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("the rig records no issue %s", key)
	}
	move, last, err := d.latest(key)
	if err != nil {
		return dispatch.WorkflowSnapshot{}, err
	}
	status, labeled := cmp.Or(recorded.DispatchStatus, recorded.Status), true
	if move != nil {
		status, labeled = move.Payload.Status, dispatch.CarriesLegionLabel(move.Payload.Labels)
	}
	generation := max(1, recorded.Generation)
	snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Revision: max(last, recorded.LastDispatchSeq), Open: status != record.DoneStatus,
		Status: status, Labeled: labeled, Plan: &dispatch.WorkflowPlan{ID: workflow.PlanID(key, generation), Generation: int64(generation),
			Source: record.PlanSourceDefault, Tasks: []dispatch.WorkflowTask{{ID: "default"}}}}
	snapshot.Admission.Eligible = snapshot.Open && labeled && (status == "todo" || slices.Contains(dispatchStatusesInFlight, status))
	if key != readmitTreeChild {
		return snapshot, nil
	}
	snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: readmitTreeRoot, TaskKey: "default/" + key}
	snapshot.Plan.Tasks = []dispatch.WorkflowTask{d.definition}
	snapshot.PullRequests = []dispatch.WorkflowPull{{Repository: secondDeathRepo, Number: secondDeathPull, Head: secondDeathHead}}
	d.mu.Lock()
	defer d.mu.Unlock()
	snapshot.Tasks = []dispatch.WorkflowTaskSlot{d.slot}
	snapshot.Attempts = slices.Clone(d.attempts)
	return snapshot, nil
}

func (d *readmitTreeDispatch) ready() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.readiness++
	d.slot = dispatch.WorkflowTaskSlot{ID: readmitTreeTask, Key: readmitTreeTask, Role: string(claim.RoleImplementer), Ready: true, ReadinessRevision: d.readiness}
	d.attempts = nil
}

func (d *readmitTreeDispatch) TakeTask(_ context.Context, issue, task string, take dispatch.TaskTake) (dispatch.TaskGrant, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if issue != readmitTreeChild || task != readmitTreeTask || take.RequestID == "" || take.TeamRun == "" || !d.slot.Ready {
		return dispatch.TaskGrant{}, fmt.Errorf("unexpected take of %s task %s over the slot %+v: %+v", issue, task, d.slot, take)
	}
	attempt := fmt.Sprintf("a73401a7-e801-46bd-b838-%012d", len(d.grants)+1)
	d.grants = append(d.grants, attempt)
	d.readiness++
	d.slot = dispatch.WorkflowTaskSlot{ID: task, Key: task, Role: string(claim.RoleImplementer), TeamRun: take.TeamRun, Attempt: attempt,
		LaunchReady: true, ReadinessRevision: d.readiness}
	for i := range d.attempts {
		d.attempts[i].Current = false
	}
	d.attempts = append(d.attempts, dispatch.WorkflowAttempt{ID: attempt, TaskKey: task, TeamRun: take.TeamRun, Current: true, Definition: d.definition})
	return dispatch.TaskGrant{Task: task, Attempt: attempt, TeamRun: take.TeamRun}, nil
}

func (d *readmitTreeDispatch) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	if binding.BindingID == "" || binding.TeamRun == "" {
		return report.Confirmation{}, fmt.Errorf("unexpected confirmation of %s attempt %s launch %d: %+v", issue, attempt, number, binding)
	}
	d.mu.Lock()
	if launch := (dispatch.TaskLaunchEnd{Attempt: attempt, Number: number, BindingID: binding.BindingID}); !slices.Contains(d.confirmed, launch) {
		d.confirmed = append(d.confirmed, launch)
	}
	d.mu.Unlock()
	placement := d.placement
	return report.Confirmation{Placement: &placement}, nil
}

func (d *readmitTreeDispatch) CloseTaskRelease(_ context.Context, _, task string, closed dispatch.TaskReleaseClose) (dispatch.TaskRelease, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if release, done := d.closed[closed.Attempt]; done {
		return release, nil
	}
	if d.slot.Attempt != closed.Attempt || d.slot.TeamRun != closed.TeamRun {
		return dispatch.TaskRelease{}, fmt.Errorf("stale close of attempt %s for team %s over the slot %+v", closed.Attempt, closed.TeamRun, d.slot)
	}
	at := time.Now()
	d.releases++
	release := dispatch.TaskRelease{Task: task, ReleaseID: cmp.Or(closed.ReleaseID, fmt.Sprintf("5e1ea5e0-0000-4000-8000-%012d", d.releases)), ClosedAt: &at,
		Launches: d.confirmedOf(closed.Attempt), ScopeEndCensus: true}
	d.closed[closed.Attempt] = release
	d.released = append(d.released, closed.Attempt)
	d.readiness++
	d.slot.ClosedAt, d.slot.ReleaseID, d.slot.Ready, d.slot.LaunchReady, d.slot.ReadinessRevision = &at, release.ReleaseID, false, false, d.readiness
	for i := range d.attempts {
		d.attempts[i].Current = false
	}
	return release, nil
}

func (d *readmitTreeDispatch) confirmedOf(attempt string) []dispatch.TaskLaunchEnd {
	ended := []dispatch.TaskLaunchEnd{}
	for _, launch := range d.confirmed {
		if launch.Attempt == attempt {
			ended = append(ended, launch)
		}
	}
	return ended
}

func (d *readmitTreeDispatch) OpenTaskRelease(_ context.Context, issue, task string, open dispatch.TaskReleaseOpen) (dispatch.TaskRelease, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if issue != readmitTreeChild || task != d.slot.Key || d.slot.ClosedAt == nil || open.ReleaseID != d.slot.ReleaseID || open.TeamRun != d.slot.TeamRun {
		return dispatch.TaskRelease{}, fmt.Errorf("stale Open of %s task %s over the slot %+v: %+v", issue, task, d.slot, open)
	}
	required := d.confirmedOf(d.slot.Attempt)
	if open.Ended == nil || len(open.Ended) != len(required) || slices.ContainsFunc(required, func(end dispatch.TaskLaunchEnd) bool {
		return end.BindingID == "" || !slices.Contains(open.Ended, end)
	}) {
		return dispatch.TaskRelease{}, fmt.Errorf("the end proof %+v of release %s does not name each confirmed launch %+v", open.Ended, open.ReleaseID, required)
	}
	d.opened = append(d.opened, d.slot.Attempt)
	d.readiness++
	d.slot = dispatch.WorkflowTaskSlot{ID: d.slot.ID, Key: d.slot.Key, Role: d.slot.Role, Ready: true, ReadinessRevision: d.readiness}
	return dispatch.TaskRelease{Task: task, ReleaseID: open.ReleaseID, Launches: required}, nil
}

func (d *readmitTreeDispatch) currentSlot() dispatch.WorkflowTaskSlot {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.slot
}

func (d *readmitTreeDispatch) RetireReportLaunch(context.Context, string, string, uint64) (report.Retirement, error) {
	return report.Retirement{}, nil
}

func (d *readmitTreeDispatch) granted() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.grants)
}

func (d *readmitTreeDispatch) releasedAttempts() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.released)
}

func (d *readmitTreeDispatch) CheckIssueAdmission(ctx context.Context, key string, revision int64, _ string, moveToActive bool) (int64, error) {
	row, err := d.IssueRow(ctx, key)
	if err != nil {
		return 0, err
	}
	if row.LastSeq != revision {
		return 0, nil
	}
	if !moveToActive || row.Status == "in_progress" {
		return row.LastSeq, nil
	}
	written, err := d.daemonWrite(row, "in_progress")
	return written.LastSeq, err
}

type readmitTreeOutboxDispatch struct {
	*outboxDispatch
	tasks *readmitTreeDispatch
}

func (d readmitTreeOutboxDispatch) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	return d.tasks.WorkflowSnapshot(ctx, key)
}

type readmitTreeRig struct {
	*childArchitectRig
	st             *store.Store
	work           *workflowRuntime
	tasks          *readmitTreeDispatch
	architect      claim.Token
	childArchitect claim.Token
	implementer    claim.Token
	passes         int
	facts          int
}

func newReadmitTreeRig(t *testing.T) *readmitTreeRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st := outboxTreeStore(t, pool, readmitTreeRoot)
	records := record.NewStore()
	parent := readmitTreeRoot
	putOutboxIssue(t, pool, records, record.Issue{Key: readmitTreeRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: readmitTreeRoot, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "U", HandedOver: true, LastDispatchSeq: 5})
	putOutboxIssue(t, pool, records, record.Issue{Key: readmitTreeChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: readmitTreeRoot, Parent: &parent, Title: "Child", Phase: phase.Admitted, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "V", HandedOver: true, LastDispatchSeq: 3})
	approved := 1
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutGate(ctx, tx, record.DesignGate{Issue: readmitTreeRoot, Step: record.DesignStepSpec, ArtifactID: readmitTreeArtifact,
			LatestVersion: 1, ApprovedVersion: &approved})
	}); err != nil {
		t.Fatalf("open the root's design gate: %v", err)
	}
	holdSlot(t, pool, readmitTreeRoot, readmitTreeChild)
	logs := &syncBuffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the daemon's log:\n%s", logs.String())
		}
	})
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	answers := &workflowRuntime{pool: pool, records: records, dispatchProject: "LEGION", log: logger}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour},
		logger, answers.workflowCore)
	admission := admit.New(records, engine, 3, "LEGION", logger)
	handlers := []intake.Handler{blockers.NewMirror(records, "LEGION"), engine, admission}
	answers.engine, answers.handlers = engine, handlers
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, false)
	sup.deps.TaskClaim, sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	sup.deps.StepStands, sup.deps.RootHears, sup.deps.RootTask = answers.stepStands, answers.rootHears, answers.rootTask
	sup.OnDurableState(answers.claimDurableState)
	client := &outboxDispatch{issue: dispatch.Issue{Key: readmitTreeRoot, Status: "in_progress"}, statusApplied: true}
	ca := &childArchitectRig{t: t, ctx: ctx, pool: pool, records: records, handlers: handlers, admission: admission, sup: sup, rt: rt,
		published: &outboxPublisher{}, dispatch: client,
		runner: &outbox{log: logger, pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: st, tokens: outboxTokens{},
			project: "legion", stateDir: t.TempDir(), githubAPI: newBranchGitHub(t, nil, branchExists).url,
			dispatch: client, handlers: handlers, now: time.Now, owedDelivered: answers.owedTaskDelivered,
			acts: outboxActs{
				provision: func(_ context.Context, req workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + req.Issue}, nil
				},
			},
			corePoint: refuseCorePoint, coreNow: time.Now,
		},
	}
	ca.runner.notices = ca.published
	ca.board = &childArchitectBoard{rig: ca, event: 5000, events: map[string][]json.RawMessage{}}
	client.issueRow, client.statusWritten = ca.board.IssueRow, ca.board.daemonWrite
	place := "worktree"
	tasks := &readmitTreeDispatch{childArchitectBoard: ca.board, closed: map[string]dispatch.TaskRelease{},
		definition: dispatch.WorkflowTask{ID: readmitTreeTask, Role: string(claim.RoleImplementer), Agent: string(claim.RoleImplementer), Workspace: &place,
			Repository: secondDeathRepo, PullRequest: secondDeathPull},
		placement: report.Placement{Workspace: place, PlaceKey: readmitTreeChild + "/" + readmitTreeTask, Repository: secondDeathRepo,
			PullRequest: secondDeathPull, Revision: secondDeathHead}}
	ca.runner.dispatch = readmitTreeOutboxDispatch{outboxDispatch: client, tasks: tasks}
	work := &workflowRuntime{pool: pool, records: records, engine: engine, admission: admission, handlers: handlers, dispatch: tasks, dispatchProject: "LEGION",
		projectID: "legion", bootStore: st, outbox: ca.runner, log: logger, now: time.Now, issueReconcileWake: make(chan struct{}, 1)}
	queue, err := newTaskIssueQueue(work, tasks, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
		return work.applyTaskSnapshot(ctx, snapshot, tasks, nil)
	})
	if err != nil {
		t.Fatalf("build the task issue queue: %v", err)
	}
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	work.life, queue.life, queue.lifecycleHandlers = life, life, admit.Handlers(records, "LEGION", engine, admission)
	work.taskIssues, ca.queue = queue, queue
	admission.UseTaskReader(func(issue string) {
		work.readAdmittedTask(issue)
		work.wakeAdmittedArchitect(issue)
	})
	admission.UseTaskAdmission(tasks.WorkflowSnapshot, work.wakeIssueReconcile)
	admission.UseTaskWorkReadiness(work.taskWorkNeedsSlot)
	admission.UseTaskWaitOwnership(work.ownsStandingAdmissionWait)
	admission.UseTaskGrantFence(func(ctx context.Context, r record.SlotReservation) (int64, error) {
		check := func() (int64, error) {
			return tasks.CheckIssueAdmission(ctx, r.Issue, r.Revision, r.ID, r.MoveToActive)
		}
		if !r.MoveToActive || r.LocalRevision > r.Revision {
			return check()
		}
		var revision int64
		var cleanupErr error
		err := intake.WriteOwnStatus(ctx, work.pool, work.records, intake.OwnWrite{
			Asker: record.OwnWriteAsker{Issue: r.Issue, ReadingSeq: r.Revision, Status: "in_progress",
				Operation: "legion:admission:" + r.ID},
			RetakesSameWrite: true,
			Send: func(_ record.OwnWriteAsker, _ bool) (bool, error) {
				var err error
				revision, err = check()
				return revision == 0 && err == nil, err
			},
			DropFailed: func(_ record.OwnWriteAsker, err error) { cleanupErr = err },
		})
		return revision, errors.Join(err, cleanupErr)
	})
	r := &readmitTreeRig{childArchitectRig: ca, st: st, work: work, tasks: tasks}
	r.architect = mustClaimToken(t, readmitTreeRoot, claim.RoleArchitect)
	r.childArchitect = mustClaimToken(t, readmitTreeChild, claim.RoleArchitect)
	r.implementer = mustClaimToken(t, readmitTreeChild, claim.RoleImplementer)
	launchedClaimAs(t, sup, readmitTreeRoot, readmitTreeRoot, claim.RoleArchitect, "ses-architect", r.architect)
	launchedClaimAs(t, sup, readmitTreeRoot, readmitTreeChild, claim.RoleArchitect, "ses-child-architect", r.childArchitect)
	return r
}

func (r *readmitTreeRig) settleAll() {
	r.t.Helper()
	ctx := pg.Worker(r.ctx, pg.ClassSupervise)
	q := r.queue
	idle := func() bool {
		q.mu.Lock()
		defer q.mu.Unlock()
		return len(q.issues) == 0 && len(q.retryReads) == 0 && !q.retryRoster
	}
	for round := 0; ; round++ {
		if round == 8 {
			r.t.Fatal("the task issue queue, the issue reconcile and admission did not settle in 8 rounds")
		}
		testwait.Eventually(r.t, "the task issue queue and the issue reconcile to settle", func() bool {
			if !idle() {
				q.retry(r.ctx)
				return false
			}
			if r.work.owesIssueReconcile() {
				r.work.reconcileOwed(r.ctx)
				return false
			}
			return idle() && !r.work.owesIssueReconcile()
		})
		paid := 0
		for {
			owed, done, last := r.admission.OwedPasses()
			if owed <= done {
				break
			}
			if paid == 3 {
				r.t.Fatalf("admission owes %d passes after %d paid, want them settled", owed, done)
			}
			paid++
			r.passes++
			if _, err := r.work.applyOwedAdmissionPass(r.admissionCtx(ctx), fmt.Sprintf("owed-pass:readmit-tree:%d", r.passes), intake.OwedPass{Since: last.Began}); err != nil {
				r.t.Fatalf("pay an owed admission pass: %v", err)
			}
		}
		if err := testrank.DrainAdmission(r.admissionCtx(ctx), r.pool, r.admission, r.handlers...); err != nil {
			r.t.Fatalf("answer admission's rank asks: %v", err)
		}
		if paid == 0 && idle() && !r.work.owesIssueReconcile() {
			return
		}
	}
}

func (r *readmitTreeRig) drainOutbox() {
	r.t.Helper()
	began := time.Now().UTC()
	for range 8 {
		r.settleAll()
		due, err := r.runner.listDue(r.ctx, "", nil, time.Now().UTC())
		if err != nil {
			r.t.Fatalf("list the due outbox rows: %v", err)
		}
		due = slices.DeleteFunc(due, func(row record.OutboxRow) bool {
			if row.Attempts > 0 && row.NextAt.After(began) {
				return true
			}
			return (row.Kind == record.OutboxKindProjectControllerPublish && r.runner.putProjectController == nil) ||
				!r.runner.runsLane(record.LaneOf(row.Kind))
		})
		if len(due) == 0 {
			break
		}
		for _, row := range due {
			_ = r.runner.runRow(r.ctx, row)
		}
		for _, m := range r.sup.supervised() {
			testwait.Returns(r.t, "the decisions in flight of "+string(m.Published().Token)+"'s machine to end", m.Wait)
		}
	}
	r.settleAll()
}

func (r *readmitTreeRig) read(key string) {
	r.t.Helper()
	applied := make(chan error, 1)
	if err := r.queue.enqueue(r.ctx, intake.IssueHint{Issue: key, Reload: true}, func(err error) { applied <- err }); err != nil {
		r.t.Fatalf("offer the read of %s: %v", key, err)
	}
	if err := <-applied; err != nil {
		r.t.Fatalf("the read of %s: %v", key, err)
	}
	r.settleAll()
}

func (r *readmitTreeRig) personMovesTo(key, status string) {
	r.t.Helper()
	r.settleAll()
	move := intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: r.board.revision(key) + 1, Type: "issue.updated", Status: status,
		Title: "Workflow", Rank: "U", HandedOver: true, PersonActor: "a-person", StatusChanged: true}
	if key == readmitTreeChild {
		move.Title, move.Rank, move.Parent = "Child", "V", readmitTreeRoot
	}
	r.lifecycle(move)
	r.drainOutbox()
}

func (r *readmitTreeRig) applyFact(fact intake.Fact) {
	r.t.Helper()
	r.facts++
	result, err := intake.ApplyFact(r.admissionCtx(r.ctx), r.pool, "readmit-tree", fmt.Sprint(r.facts), fact, r.handlers...)
	if err != nil || result.Refusal != nil || result.Duplicate {
		r.t.Fatalf("apply %T: %+v, %v; want it applied", fact, result, err)
	}
	r.drainOutbox()
}

func (r *readmitTreeRig) personApprovesTheRootsSpec() {
	r.t.Helper()
	r.applyFact(intake.GateRegistered{Issue: readmitTreeRoot, Step: record.DesignStepSpec, ArtifactID: readmitTreeArtifact, Version: 1, DispatchVersion: 1})
	r.applyFact(intake.DispatchArtifact{Key: readmitTreeRoot, ArtifactID: readmitTreeArtifact, Kind: intake.DispatchArtifactApproved, Version: 1,
		Actor: dispatch.Actor{Kind: "user", ID: "a-person"}, Mark: record.EventMark{Seq: r.board.revision(readmitTreeRoot) + 1, At: time.Now()}})
	gates, err := store.ReadOnly(r.ctx, r.pool, "read the root's design gates", func(ctx context.Context, tx pgx.Tx) (map[record.DesignStep]record.DesignGate, error) {
		return r.records.GatesOf(ctx, tx, readmitTreeRoot)
	})
	if err != nil || !(record.TreeGate{Steps: config.DesignGateRootIssues.Steps(), Rows: gates}.Open()) {
		r.t.Fatalf("premise: a person's approval of the re-admitted root's spec leaves its design gates %+v (%v), want them open", gates, err)
	}
}

func (r *readmitTreeRig) wantClosedGrant(when, attempt string) {
	r.t.Helper()
	if slot := r.tasks.currentSlot(); slot.ClosedAt == nil || slot.Attempt != attempt || slot.ReleaseID == "" || slot.Ready || slot.LaunchReady {
		r.t.Fatalf("%s, Dispatch shows the child's task slot as %+v, want it closed on attempt %s until its release opens", when, slot, attempt)
	}
}

func (r *readmitTreeRig) openClosedGrant() {
	r.t.Helper()
	slot := r.tasks.currentSlot()
	receipt, err := r.tasks.CloseTaskRelease(r.ctx, readmitTreeChild, slot.Key, dispatch.TaskReleaseClose{TeamRun: slot.TeamRun, Attempt: slot.Attempt, ReleaseID: slot.ReleaseID})
	if err != nil {
		r.t.Fatalf("read the standing release of %s's closed attempt %s: %v", readmitTreeChild, slot.Attempt, err)
	}
	if err := r.work.openEndedTaskGrant(r.ctx, r.tasks, readmitTreeChild, slot.TeamRun, receipt); err != nil {
		r.t.Fatalf("the executing daemon's Open of %s's closed attempt %s, with the proof that its launches ended: %v", readmitTreeChild, slot.Attempt, err)
	}
	r.read(readmitTreeChild)
}

func (r *readmitTreeRig) claimOf(token claim.Token) supervise.Claim {
	r.t.Helper()
	machine, unpin, found, err := r.sup.MachineOf(r.ctx, token)
	if err != nil || !found {
		r.t.Fatalf("the supervisor holds no claim %s (%v)", token, err)
	}
	defer unpin()
	testwait.Returns(r.t, "the decisions in flight of "+string(token)+"'s machine to end", machine.Wait)
	return machine.Claim()
}

func (r *readmitTreeRig) childLaunchesSince(after int) []fake.Call {
	var launches []fake.Call
	for _, call := range r.rt.Calls()[after:] {
		if (call.Method == "Spawn" || call.Method == "Resume") && (call.Spec.Issue == readmitTreeChild || call.Spec.Claim == r.implementer) {
			launches = append(launches, call)
		}
	}
	return launches
}

func (r *readmitTreeRig) childStoppedBy() string {
	r.t.Helper()
	by, err := r.st.IssueStopSource(r.ctx, readmitTreeChild)
	if err != nil {
		r.t.Fatalf("read the stop source of %s: %v", readmitTreeChild, err)
	}
	return by
}

// TestReadmissionResumesTheClaimsTheTreesCloseSuspended checks R36 on a running tree. The root
// LEGION-208 has its architect working in its own session. Its open child LEGION-209 has its own
// architect and, on the task attempt Dispatch granted for the child's task, its implementer, each
// working in its own session. A person's Backlog of the root stops the local teams of the root and
// the child, and Dispatch's stop notice marks the child as stopped by the root. The daemon closes
// the release of the child's attempt, and Dispatch keeps that closed attempt on the task until the
// release opens. The person's todo of the root re-admits it and relaunches its architect once, in
// the architect's session. After a person approves the re-admitted root's spec, the executing
// daemon opens the child's release with the proof that the attempt's launch ended, and Dispatch
// shows the child's task as ready. The child keeps its stop and gets no process start. The person's
// todo of the child clears its stop. Admission then gives the child a slot and relaunches the
// child's architect once, in its session. Task reconciliation takes the child's ready task and
// launches the attempt Dispatch grants. That launch relaunches the child's implementer once, in the
// implementer's session, and the stored launch of the granted attempt belongs to that claim.
func TestReadmissionResumesTheClaimsTheTreesCloseSuspended(t *testing.T) {
	t.Parallel()
	r := newReadmitTreeRig(t)
	r.tasks.ready()
	r.read(readmitTreeChild)
	first := r.tasks.granted()
	if len(first) != 1 {
		t.Fatalf("premise: the child's first read takes attempts %v, want one", first)
	}
	r.claimOf(r.implementer)
	r.sup.deps.Conns.(*fake.Conns).Register(r.implementer, fake.NewConn())
	readyClaimAs(t, r.sup, r.implementer, claim.RoleImplementer, "ses-implementer")
	r.drainOutbox()

	r.personMovesTo(readmitTreeRoot, "backlog")
	if by := r.childStoppedBy(); by != readmitTreeRoot {
		t.Fatalf("after a person's backlog of %s, %s is stopped by %q, want the stop of %s", readmitTreeRoot, readmitTreeChild, by, readmitTreeRoot)
	}
	for token, session := range map[claim.Token]string{r.architect: "ses-architect", r.childArchitect: "ses-child-architect", r.implementer: "ses-implementer"} {
		if c := r.claimOf(token); c.State != supervise.StateQueued || c.Session != session {
			t.Fatalf("after a person's backlog of %s, %s is %s in session %q, want it stopped and queued with %s kept", readmitTreeRoot, token,
				c.State, c.Session, session)
		}
	}
	if released := r.tasks.releasedAttempts(); !slices.Equal(released, first) {
		t.Fatalf("after a person's backlog of %s, Dispatch closed the releases of attempts %v, want %v", readmitTreeRoot, released, first)
	}
	r.wantClosedGrant("after a person's backlog of "+readmitTreeRoot, first[0])

	mark := len(r.rt.Calls())
	r.personMovesTo(readmitTreeRoot, "todo")
	r.personApprovesTheRootsSpec()
	r.wantClosedGrant("after a person's todo of "+readmitTreeRoot, first[0])
	r.openClosedGrant()
	if slot := r.tasks.currentSlot(); !slot.Ready || slot.Attempt != "" || slot.ClosedAt != nil {
		t.Fatalf("after the Open of attempt %s, Dispatch shows the child's task slot as %+v, want it ready with no attempt", first[0], slot)
	}
	resumes := resumesOf(r.rt, r.architect)
	if len(resumes) != 1 || resumes[0].Spec.ResumeSessionID != "ses-architect" {
		t.Fatalf("after a person's todo of %s, its architect has resumes %+v, want its session ses-architect relaunched once", readmitTreeRoot, resumes)
	}
	if by, launches := r.childStoppedBy(), r.childLaunchesSince(mark); by != readmitTreeRoot || len(launches) != 0 {
		t.Fatalf("after a person's todo of %s, %s is stopped by %q with process starts %+v, want it still stopped by %s with none (R36)",
			readmitTreeRoot, readmitTreeChild, by, launches, readmitTreeRoot)
	}
	if granted := r.tasks.granted(); !slices.Equal(granted, first) {
		t.Fatalf("after a person's todo of %s, Dispatch granted attempts %v, want only %v", readmitTreeRoot, granted, first)
	}

	mark = len(r.rt.Calls())
	r.personMovesTo(readmitTreeChild, "todo")
	if by := r.childStoppedBy(); by != "" {
		t.Fatalf("after a person's todo of %s, it is stopped by %q, want its stop cleared", readmitTreeChild, by)
	}
	granted := r.tasks.granted()
	launches := r.childLaunchesSince(mark)
	relaunched := map[claim.Token]string{}
	for _, call := range launches {
		if call.Method == "Resume" {
			relaunched[call.Spec.Claim] = call.Spec.ResumeSessionID
		}
	}
	want := map[claim.Token]string{r.childArchitect: "ses-child-architect", r.implementer: "ses-implementer"}
	if len(granted) != 2 || len(launches) != len(want) || !maps.Equal(relaunched, want) {
		t.Fatalf("after a person's todo of %s, Dispatch granted attempts %v and its process starts are %+v, want a second attempt and each of %v relaunched once in its own session",
			readmitTreeChild, granted, launches, want)
	}
	c := r.claimOf(r.implementer)
	launch, found, err := r.st.LatestTaskLaunch(r.ctx, readmitTreeChild, readmitTreeTask, granted[1])
	if err != nil || !found || launch.Claim != r.implementer || launch.ProcessGeneration != c.Generation || launch.EndedAt != nil {
		t.Fatalf("the stored launch of attempt %s = %+v (found %t, %v), want a running launch of %s at its generation %d", granted[1], launch, found, err,
			r.implementer, c.Generation)
	}
}

func seedWorkflowTree(t *testing.T, dsn, project string, root record.Issue, claims ...supervise.Claim) {
	t.Helper()
	st, err := testpg.OpenStore(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	seedWorkflowTreeIn(t, st, project, root, claims...)
}

func seedWorkflowTreeIn(t *testing.T, st *store.Store, project string, root record.Issue, claims ...supervise.Claim) {
	t.Helper()
	ctx := context.Background()
	records := record.NewStore()
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, root, root.Phase); err != nil {
			return err
		}
		if !record.KeepsSlot(root) {
			return nil
		}
		taken, err := records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		index := 0
		for _, slot := range taken {
			if slot.Index >= index {
				index = slot.Index + 1
			}
		}
		return records.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: index, AdmittedAt: time.Now()})
	}); err != nil {
		t.Fatalf("record the tree of %s: %v", root.Key, err)
	}
	if _, err := st.OpenTreeLifecycle(ctx, project, root.Key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", root.Key, err)
	}
	for _, c := range claims {
		if _, err := st.AdmitClaim(ctx, c); err != nil {
			t.Fatalf("put %s: %v", c.Token, err)
		}
		if c.Pending != nil {
			if err := st.PutDelivery(ctx, c.Token, *c.Pending); err != nil {
				t.Fatalf("put the pending delivery of %s: %v", c.Token, err)
			}
		}
	}
}

func TestABootResumesASuspendedClaimThatOwnsItsIssuesPhase(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	ctx := t.Context()
	root := r.key(1)
	const revision = 6
	issue := r.rootAt(root, phase.Admitted)
	issue.LastDispatchSeq = revision
	r.seedRoot(issue)
	r.board.sequence(root, issue.Rank, revision)
	holdSlot(t, r.st.Pool(), root)
	worker, err := claim.NewToken(r.project, root, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	sessionFile := filepath.Join(r.cfg.StateDir, "implementer.jsonl")
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: worker, Project: r.project, Tree: root, Issue: root, Role: claim.RoleImplementer, Generation: 1,
		State: supervise.StateQueued, Session: "ses_implementer", SessionFile: sessionFile,
	}); err != nil {
		t.Fatal(err)
	}
	writePrompt(t, r.cfg, worker)
	hostWorkspace(t, r.cfg.StateDir, liveRepo, root)

	const task, attempt = "build", custodyTestAttempt
	take, err := r.st.ReserveTaskTake(ctx, root, task, revision-1)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.RecordTaskTake(ctx, take, attempt); err != nil {
		t.Fatal(err)
	}
	key := claim.TaskLaunch{Issue: root, Task: task, Attempt: attempt, Launch: 1}
	saved, err := r.st.ReserveTaskLaunch(ctx, key, take.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	definition := dispatch.WorkflowTask{ID: task, Role: string(claim.RoleImplementer), Type: "implementation"}
	snapshot := dispatch.WorkflowSnapshot{
		Issue: root, Project: r.cfg.Project, Open: true, Labeled: true, Status: "in_progress", Revision: revision,
		Repository: new(liveRepo),
		Plan:       &dispatch.WorkflowPlan{ID: "selected", Generation: 1, Source: "owner", Tasks: []dispatch.WorkflowTask{definition}},
		Tasks:      []dispatch.WorkflowTaskSlot{{ID: task, Key: task, TeamRun: take.TeamRun, Attempt: attempt, ReadinessRevision: revision, LaunchReady: true}},
		Attempts: []dispatch.WorkflowAttempt{{ID: attempt, TaskKey: task, Task: task, Definition: definition,
			TeamRun: take.TeamRun, TeamProject: r.cfg.Project, PlanID: "selected", Current: true}},
	}
	launchPath := "/api/v2/issues/" + root + "/runs/" + attempt + "/launches/1"
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		var body any
		switch {
		case cutoverSnapshot(req, root):
			body = snapshot
		case req.Method == http.MethodPut && req.URL.Path == launchPath:
			var binding report.Binding
			if err := json.NewDecoder(req.Body).Decode(&binding); err != nil || binding.TeamRun != take.TeamRun ||
				binding.BindingID != saved.BindingID || binding.ReadinessRevision != revision {
				t.Errorf("confirm resumed worker launch = %+v, %v, want its retained task binding", binding, err)
				w.WriteHeader(http.StatusConflict)
				return true
			}
			body = report.Confirmation{
				ReportWriteRoute: report.DurableWriteRoute,
				Placement: &report.Placement{
					Workspace: "issue", PlaceKey: root, Repository: liveRepo, Revision: "0123456789abcdef0123456789abcdef01234567",
				},
			}
		default:
			return false
		}
		writeOutsideTaskTestJSON(t, w, body)
		return true
	})

	r.boot()
	resume := testwait.Until(t, "the booted daemon to resume the selected task's queued claim", func() (fake.Call, bool) {
		if calls := resumesOf(r.rt, worker); len(calls) > 0 {
			return calls[0], true
		}
		return fake.Call{}, false
	})
	if resume.Spec.ResumeSessionFile != sessionFile || resume.Spec.ResumeSessionID != "ses_implementer" {
		t.Fatalf("resumed %+v, want the queued worker's own session and file", resume.Spec)
	}
	launch, found, err := r.st.LatestTaskLaunch(ctx, root, task, attempt)
	if err != nil || !found || launch.BindingID != saved.BindingID || launch.Claim != worker || launch.ProcessGeneration != resume.Spec.Generation {
		t.Fatalf("boot bound the resumed process to %+v, found %t, %v, want the original task launch and process generation %d",
			launch, found, err, resume.Spec.Generation)
	}
}
