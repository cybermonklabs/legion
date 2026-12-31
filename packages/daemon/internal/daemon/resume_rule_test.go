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
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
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

// retainedPerson is who moves readmissionRig's root back to todo.
var retainedPerson = dispatch.Actor{Kind: "user", ID: "sami"}

// retainedBoard is Dispatch for readmissionRig's tree: the rows and event logs of the root and its
// member, the rank of the line, and the workflow of each. The member's workflow holds its selected
// plan with one ready task. A take grants that task an attempt, and the workflow then shows the task
// launch-ready on the attempt, with each launch Dispatch confirmed, as Dispatch shows a taken task.
type retainedBoard struct {
	*readmitTaskBoard
	mu        sync.Mutex
	rows      map[string]dispatch.Issue
	logs      map[string][]json.RawMessage
	member    string
	parent    dispatch.WorkflowTaskReference
	plans     map[string]dispatch.WorkflowPlan
	slot      dispatch.WorkflowTaskSlot
	attempt   *dispatch.WorkflowAttempt
	confirmed int
	// admitted holds the revision each admission check that moved an issue to in_progress answered,
	// by its reservation, as Dispatch keeps a keyed request's answer.
	admitted map[string]int64
}

func newRetainedBoard(root, member record.Issue, definition dispatch.WorkflowTask) *retainedBoard {
	tasks := newReadmitTaskBoard(member.Project)
	tasks.placement = report.Placement{Workspace: "issue", PlaceKey: member.Key, Repository: member.Repo}
	row := func(issue record.Issue, status string) dispatch.Issue {
		return dispatch.Issue{Key: issue.Key, Project: issue.Project, Title: issue.Title, Status: status, Parent: issue.Parent, Rank: issue.Rank,
			Labels: []string{dispatch.LegionLabel}, HandedOver: true, LastSeq: issue.LastDispatchSeq, ResolvedRepo: issue.Repo, LinksKnown: true}
	}
	plan := dispatch.WorkflowPlan{ID: workflow.PlanID(member.Key, member.Generation), Generation: int64(member.Generation),
		Source: record.PlanSourceDefault, Tasks: []dispatch.WorkflowTask{definition}}
	return &retainedBoard{readmitTaskBoard: tasks,
		rows:     map[string]dispatch.Issue{root.Key: row(root, cmp.Or(root.DispatchStatus, root.Status)), member.Key: row(member, cmp.Or(member.DispatchStatus, member.Status))},
		logs:     map[string][]json.RawMessage{},
		admitted: map[string]int64{},
		member:   member.Key,
		parent:   dispatch.WorkflowTaskReference{Issue: root.Key, TaskKey: "default/" + member.Key},
		plans:    map[string]dispatch.WorkflowPlan{member.Key: plan},
		slot:     dispatch.WorkflowTaskSlot{ID: definition.ID, Key: importedTaskKey(definition), Role: definition.Role, Ready: true, ReadinessRevision: 1}}
}

// row answers the row of key; the caller holds b.mu.
func (b *retainedBoard) row(key string) (dispatch.Issue, error) {
	row, found := b.rows[key]
	if !found {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "no issue " + key}
	}
	return row, nil
}

// listed answers the board's listing; the caller holds b.mu.
func (b *retainedBoard) listed() []dispatch.IssueSummary {
	listed := make([]dispatch.IssueSummary, 0, len(b.rows))
	for _, key := range slices.Sorted(maps.Keys(b.rows)) {
		listed = append(listed, summaryOf(b.rows[key]))
	}
	return listed
}

// commit stores the status move of key by actor at the issue's next revision, as Dispatch commits it,
// and answers the row as moved; the caller holds b.mu.
func (b *retainedBoard) commit(key, status string, actor dispatch.Actor) (dispatch.Issue, error) {
	row, err := b.row(key)
	if err != nil {
		return dispatch.Issue{}, err
	}
	row.Status = status
	row.LastSeq++
	b.rows[key] = row
	payload := map[string]any{"key": key, "title": row.Title, "status": status, "rank": row.Rank, "labels": row.Labels,
		"resolved_repo": row.ResolvedRepo, "external_links": []any{}, "changed": []string{"status"}}
	if row.Parent != nil {
		payload["parent"] = *row.Parent
	}
	b.logs[key] = append(b.logs[key], issueEvent(key, row.LastSeq, "issue.updated", actor, payload))
	return row, nil
}

// personMove is a person's move of key to status. It answers the move's revision.
func (b *retainedBoard) personMove(t *testing.T, key, status string) int64 {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	row, err := b.commit(key, status, retainedPerson)
	if err != nil {
		t.Fatalf("move %s to %s: %v", key, status, err)
	}
	return row.LastSeq
}

// daemonWrite commits the daemon's own status write as Dispatch commits it: by the daemon's session at
// the issue's next revision, refused with ISSUE_CHANGED when the issue moved past the revision it read.
func (b *retainedBoard) daemonWrite(issue dispatch.Issue, status string) (dispatch.Issue, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	row, err := b.row(issue.Key)
	if err != nil {
		return dispatch.Issue{}, err
	}
	if issue.LastSeq != row.LastSeq {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHANGED",
			Message: fmt.Sprintf("the issue changed since the sequence you read: read %d, now %d", issue.LastSeq, row.LastSeq)}
	}
	return b.commit(issue.Key, status, dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(issue.Key)})
}

func (b *retainedBoard) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.listed(), nil
}

func (b *retainedBoard) ListChildren(_ context.Context, parent string) ([]dispatch.IssueSummary, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var children []dispatch.IssueSummary
	for _, summary := range b.listed() {
		if intake.ParentKey(summary.Parent) == parent {
			children = append(children, summary)
		}
	}
	return children, nil
}

func (b *retainedBoard) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.row(key)
}

func (b *retainedBoard) EventsPage(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, err := b.row(key); err != nil {
		return dispatch.EventPage{}, err
	}
	page := dispatch.EventPage{Last: after}
	for _, raw := range b.logs[key] {
		var event struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return dispatch.EventPage{}, err
		}
		if event.Seq > after {
			page.Events, page.Last = append(page.Events, raw), event.Seq
		}
	}
	return page, nil
}

func (b *retainedBoard) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return storedEvent(b.logs[key], key, id)
}

func (b *retainedBoard) DeliveryRank(_ context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return rankFromListing(project, returned, starting, holding, waiting, b.listed()), nil
}

func (b *retainedBoard) WorkflowSnapshot(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	row, err := b.row(key)
	if err != nil {
		return dispatch.WorkflowSnapshot{}, err
	}
	open := row.Status != record.DoneStatus
	rank := row.Rank
	snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: row.Project, Revision: row.LastSeq, Open: open, Status: row.Status,
		Labeled: row.HandedOver, Admission: dispatch.WorkflowAdmission{Rank: &rank,
			Eligible: open && row.HandedOver && !dispatch.Parked(row.Status) && row.Status != "triage"}}
	if plan, selected := b.plans[key]; selected {
		snapshot.Plan = &plan
	}
	if key != b.member {
		return snapshot, nil
	}
	parent := b.parent
	snapshot.Parent, snapshot.Tasks = &parent, []dispatch.WorkflowTaskSlot{b.slot}
	if b.attempt != nil {
		attempt := *b.attempt
		attempt.Launches = slices.Clone(attempt.Launches)
		snapshot.Attempts = []dispatch.WorkflowAttempt{attempt}
	}
	return snapshot, nil
}

// PutTaskPlan selects the plan the issue worker writes for an issue that has none, as Dispatch does.
func (b *retainedBoard) PutTaskPlan(_ context.Context, issue, id string, write dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, err := b.row(issue); err != nil {
		return dispatch.WorkflowPlan{}, err
	}
	if plan, selected := b.plans[issue]; selected {
		return plan, nil
	}
	plan := dispatch.WorkflowPlan{ID: id, Generation: int64(write.Generation), Source: write.Source, Tasks: write.Tasks}
	b.plans[issue] = plan
	return plan, nil
}

func (*retainedBoard) OutsideTaskGrants(context.Context, string) ([]dispatch.OutsideTaskGrant, error) {
	return nil, nil
}

func (b *retainedBoard) TakeTask(ctx context.Context, issue, task string, take dispatch.TaskTake) (dispatch.TaskGrant, error) {
	if issue != b.member {
		return dispatch.TaskGrant{}, fmt.Errorf("the board holds no task of %s", issue)
	}
	grant, err := b.readmitTaskBoard.TakeTask(ctx, issue, task, take)
	if err != nil {
		return grant, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.slot.Attempt, b.slot.TeamRun = grant.Attempt, grant.TeamRun
	b.slot.Ready, b.slot.LaunchReady = false, true
	b.slot.ReadinessRevision++
	plan := b.plans[issue]
	b.attempt = &dispatch.WorkflowAttempt{ID: grant.Attempt, Task: b.slot.ID, TaskKey: b.slot.Key, TeamRun: grant.TeamRun,
		TeamProject: b.rows[issue].Project, PlanID: plan.ID, Current: true, Definition: plan.Tasks[0]}
	return grant, nil
}

// ConfirmTaskLaunch confirms a launch of the taken task at the board's placement. As Dispatch's
// workflowstore ConfirmTaskLaunch does, the first confirmation of a launch number stores the launch
// with its session, binding, agent and placement, a later one fills in a session the launch lacked,
// and the workflow shows the launch on the attempt.
func (b *retainedBoard) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	confirmed, err := b.readmitTaskBoard.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
	if err != nil {
		return confirmed, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.confirmed++
	if b.attempt == nil || b.attempt.ID != attempt {
		return confirmed, nil
	}
	held := slices.IndexFunc(b.attempt.Launches, func(launch dispatch.WorkflowLaunch) bool { return launch.Number == number })
	if held < 0 && len(b.attempt.Launches) > 0 {
		fmt.Printf("TESTER-STALE new launch %d while launch %+v is held, binding %+v\n", number, b.attempt.Launches[len(b.attempt.Launches)-1], binding)
		return report.Confirmation{}, fmt.Errorf("tester: Dispatch would answer stale: new launch %d while a launch is held", number)
	}
	if held >= 0 {
		stored := b.attempt.Launches[held]
		if stored.BindingID != binding.BindingID || stored.Session != "" && binding.Session != "" && stored.Session != binding.Session ||
			stored.Agent != "" && binding.AgentKey != "" && stored.Agent != binding.AgentKey {
			fmt.Printf("TESTER-STALE launch %d stored %+v, confirmed again with %+v\n", number, stored, binding)
			return report.Confirmation{}, fmt.Errorf("tester: Dispatch would answer stale: launch %d confirmed with another binding", number)
		}
		fmt.Printf("TESTER-RECONFIRM launch %d stored session=%q binding=%s agent=%q, again session=%q binding=%s agent=%q\n", number, stored.Session, stored.BindingID, stored.Agent, binding.Session, binding.BindingID, binding.AgentKey)
	}
	if held < 0 {
		placement := *confirmed.Placement
		b.attempt.Launches = append(b.attempt.Launches, dispatch.WorkflowLaunch{Number: number, Session: binding.Session,
			Agent: binding.AgentKey, BindingID: binding.BindingID, Placement: &placement})
	} else if stored := &b.attempt.Launches[held]; stored.Session == "" && binding.Session != "" {
		stored.Session, stored.Agent = binding.Session, binding.AgentKey
	}
	return confirmed, nil
}

// CheckIssueAdmission answers the issue's revision while Dispatch still admits it at the revision the
// daemon read, and with moveToActive moves the todo issue to in_progress by the daemon's session under
// the reservation's request key, once; a refused check answers 0, as the production client does.
func (b *retainedBoard) CheckIssueAdmission(_ context.Context, key string, revision int64, reservation string, moveToActive bool) (int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if moved, replayed := b.admitted[reservation]; moveToActive && replayed {
		return moved, nil
	}
	row, err := b.row(key)
	if err != nil {
		return 0, nil
	}
	if row.LastSeq != revision || !row.HandedOver || row.Status == record.DoneStatus || dispatch.Parked(row.Status) || row.Status == "triage" {
		return 0, nil
	}
	if !moveToActive {
		return row.LastSeq, nil
	}
	moved, err := b.commit(key, "in_progress", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(key)})
	if err != nil {
		return 0, err
	}
	b.admitted[reservation] = moved.LastSeq
	return moved.LastSeq, nil
}

func (b *retainedBoard) launchesConfirmed() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.confirmed
}

// specApproval answers Dispatch's approval of the root's spec: a person approved version 1, the latest,
// at the root's revision 2. The approval stays current while the spec is unchanged (Dispatch
// core/reviews.go applyApprovals), and a request for approval of the unchanged spec opens no ask and
// leaves it approved (usecases/asking/approval.go RequestApproval).
func (b *retainedBoard) specApproval() dispatch.Approval {
	version := 1
	return dispatch.Approval{State: "approved", LatestVersion: version, Version: &version, Seq: 2,
		At: time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC), By: retainedPerson, Primary: true}
}

// retainedOutboxDispatch is the outbox's Dispatch client beside a readmissionDaemon: the outbox fake, whose
// issue reads and status writes the board answers, with the board's workflow read, which the
// production client offers too.
type retainedOutboxDispatch struct {
	*outboxDispatch
	board *retainedBoard
}

func (d retainedOutboxDispatch) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	return d.board.WorkflowSnapshot(ctx, key)
}

// seedApprovedSpec records the design gate of a tree that ran its members' implementation: a person
// had approved version 1 of its spec, the approval the board's specApproval answers.
func seedApprovedSpec(t *testing.T, pool *store.Pool, records record.Store, root string) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutGate(ctx, tx, record.DesignGate{Issue: root, Step: record.DesignStepSpec, ArtifactID: "spec-" + root,
			LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true})
	}); err != nil {
		t.Fatalf("seed the approved spec of %s: %v", root, err)
	}
}

// readmissionDaemon is the daemon's task workflow over a retainedBoard, wired as configureTaskWorkflow
// wires it (useTaskAdmission): admission reads Dispatch's workflow of each issue it decides on and
// whether its task work needs a slot, checks each reserved slot with Dispatch, and asks the issue
// worker to read each issue it admits; the issue worker's task issue queue reads the issue's workflow
// from Dispatch and applies it with applyTaskSnapshot.
type readmissionDaemon struct {
	pool       *store.Pool
	board      *retainedBoard
	worker     *workflowRuntime
	queue      *taskIssueQueue
	passes     int
	registered bool
	mu         sync.Mutex
	read       map[string]int
}

func newReadmissionDaemon(t *testing.T, pool *store.Pool, records record.Store, engine *workflow.Engine, admission *admit.Admission,
	board *retainedBoard, trees *store.Store, sup *supervisor, runner *outbox, logs *syncBuffer, logger *slog.Logger, root record.Issue) *readmissionDaemon {
	t.Helper()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch granted %v and confirmed %d launches; the daemon logged:\n%s", board.granted(), board.launchesConfirmed(), logs.String())
		}
	})
	repos := newRepositories(root.Project, ghrepo.Renames{})
	repos.fill(ghrepo.MustParse(root.Repo))
	branches := newDefaultBranches(roleTokens{}, repos, "", defaultBranchTTL, time.Now)
	branches.read[root.Repo] = defaultBranchRead{repository: ghbranch.Repository{Name: ghrepo.MustParse(root.Repo), DefaultBranch: "main"}, at: time.Now()}
	life, end := context.WithCancel(context.Background())
	t.Cleanup(end)
	d := &readmissionDaemon{pool: pool, board: board, read: map[string]int{}}
	d.worker = &workflowRuntime{pool: pool, records: records, admission: admission, engine: engine, handlers: []intake.Handler{engine, admission},
		repositories: repos, defaultBranches: branches, dispatch: board, dispatchProject: root.Project, projectID: "legion",
		bootStore: trees, outbox: runner, log: logger, now: time.Now, life: life, installs: &installations{},
		issueReconcileWake: make(chan struct{}, 1)}
	queue, err := newTaskIssueQueue(d.worker, board, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
		d.mu.Lock()
		d.read[snapshot.Issue]++
		d.mu.Unlock()
		if err := d.worker.recordEventPriorities(ctx, snapshot, hint); err != nil {
			return err
		}
		return d.worker.applyTaskSnapshot(ctx, snapshot, board, nil)
	})
	if err != nil {
		t.Fatalf("open the task issue queue: %v", err)
	}
	queue.lifecycleHandlers = admit.Handlers(records, root.Project, engine, admission)
	queue.life = life
	d.worker.taskIssues, d.queue = queue, queue
	d.worker.useTaskAdmission(board)
	// The daemon observes each claim's durable state, as workflow_supervision_attach.go wires it: a task
	// claim's ready process wakes the read of its task issue, which delivers the claim its task.
	sup.OnDurableState(d.worker.claimDurableState)
	return d
}

// reads answers how many reads of key's workflow the issue worker applied.
func (d *readmissionDaemon) reads(key string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.read[key]
}

// readAsked answers whether the issue worker holds a read of key's workflow, in flight or deferred, or
// applied one after the first before reads. A read leaves the queue only once it is applied.
func (d *readmissionDaemon) readAsked(key string, before int) bool {
	d.queue.mu.Lock()
	_, inFlight := d.queue.issues[key]
	_, deferred := d.queue.retryReads[key]
	d.queue.mu.Unlock()
	return inFlight || deferred || d.reads(key) > before
}

func (d *readmissionDaemon) idle() bool {
	d.queue.mu.Lock()
	defer d.queue.mu.Unlock()
	return len(d.queue.issues) == 0 && len(d.queue.retryReads) == 0 && !d.queue.retryRoster
}

// launched answers whether Dispatch holds the launch of a task and the daemon owes nothing more.
func (d *readmissionDaemon) launched() bool {
	return d.board.launchesConfirmed() > 0 && d.idle() && !d.worker.owesIssueReconcile()
}

// settle runs the daemon's own loops after root's move back to todo at Dispatch revision todo, until
// settled holds: the owed admission pass (applyOwedAdmissionPass), which re-admits the root, the
// delivery rank read, the task issue queue's retries, the issue reconcile, and tick, which runs the
// outbox. Re-admission clears the tree's design gate with its old generation (admit.go readmit,
// ClearTreeGeneration), and the resumed architect's start has it register that gate again
// (workflow/architect_start.go writeEarlierGeneration): registerSpec does so once the architect is
// resumed.
func (d *readmissionDaemon) settle(t *testing.T, sup *supervisor, rt *fake.Runtime, root record.Issue, architect claim.Token, todo int64, what string, settled func() bool, tick func()) {
	t.Helper()
	ctx := context.Background()
	supervised := pg.Worker(ctx, pg.ClassSupervise)
	admission := d.worker.admission
	testwait.Eventually(t, what, func() bool {
		if settled() {
			return true
		}
		if owed, paid, last := admission.OwedPasses(); owed > paid {
			d.passes++
			if _, err := d.worker.applyOwedAdmissionPass(supervised, fmt.Sprintf("owed-pass:readmission:%d", d.passes), intake.OwedPass{Since: last.Began}); err != nil {
				t.Fatalf("pay the owed admission pass %d: %v", d.passes, err)
			}
			return false
		}
		if ask, asked := admission.TakeRankAsk(); asked {
			d.worker.applyRankFact(supervised, fmt.Sprintf("delivery-rank:%s:readmission:%d", ask.Project, ask.ID), d.worker.fetchDeliveryRank(supervised, ask))
			return false
		}
		if !d.idle() {
			d.queue.retry(ctx)
			return false
		}
		if d.worker.owesIssueReconcile() {
			d.worker.reconcileOwed(ctx)
			return false
		}
		if !d.registered && len(resumesOf(rt, architect)) == 1 {
			d.registered = true
			d.registerSpec(t, sup, root, architect, todo)
			return false
		}
		tick()
		return settled()
	})
}

// registerSpec registers the re-admitted tree's spec step as its resumed architect does, through the
// daemon API's gate route (api/architect.go gateRegister): the route reads Dispatch's approval of the
// spec with intake.ReadApproval at the root's current revision and records what it read. The approval
// it reads is the one a person gave before the re-admission at revision todo, so the gate opens again
// with no person answering.
func (d *readmissionDaemon) registerSpec(t *testing.T, sup *supervisor, root record.Issue, architect claim.Token, todo int64) {
	t.Helper()
	ctx := context.Background()
	machine, _ := sup.Machine(architect)
	start := machine.Claim().Pending
	if start == nil || !strings.Contains(start.Task, "register that step of its design gate again") {
		t.Fatalf("the resumed architect of %s holds the start %+v, want the re-admitted tree's start, which has it register its design gate again", root.Key, start)
	}
	t.Logf("the resumed architect's start: %s", start.Task)
	readmitted := readIssue(t, d.pool, root.Key)
	row, err := d.board.IssueRow(ctx, root.Key)
	if err != nil {
		t.Fatal(err)
	}
	approval := d.board.specApproval()
	read := intake.ReadApproval(approval, row.LastSeq, time.Now().UTC(), false)
	if read.Kind != intake.DispatchArtifactApproved || read.Version != approval.LatestVersion || read.Mark.Seq >= todo {
		t.Fatalf("the gate route reads Dispatch's approval of %s's spec at revision %d as %+v, want version %d approved before the re-admission at revision %d: the gate opens again with no person answering",
			root.Key, row.LastSeq, read, approval.LatestVersion, todo)
	}
	if _, err := intake.ApplyFact(ctx, d.pool, "api", fmt.Sprintf("gate:%s:%d:spec", root.Key, readmitted.Generation), intake.GateRegistered{
		Issue: root.Key, Step: record.DesignStepSpec, ArtifactID: "spec-" + root.Key, Version: approval.LatestVersion,
		ReviewedBy: read.Actor, DispatchVersion: approval.LatestVersion, Since: record.EventMark{Seq: row.LastSeq}, RequestAsk: approval.AskID,
		ApprovedVersion: read.Version, ApprovedMark: read.Mark, By: architect, Generation: readmitted.Generation}, d.worker.handlers...); err != nil {
		t.Fatalf("register the approved spec of %s: %v", root.Key, err)
	}
}

// readmissionRig seeds a tree whose root Dispatch closed while its member LEGION-209 kept its
// implementer, and suspend ends the root's architect and the member's implementer as the tree's
// linger does. The daemon runs as a readmissionDaemon. readmit moves the root back to todo as a person
// does and settles the daemon with Dispatch holding the launch of the member's task.
func readmissionRig(t *testing.T, suspend func(*supervisor, claim.Token)) (rt *fake.Runtime, sup *supervisor, architect, implementer claim.Token, readmit func(), tick func(time.Duration)) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	until := time.Now().Add(time.Hour)
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Done, Generation: 3, Status: "done", Rank: "U",
		LingerUntil: &until, LastDispatchSeq: 5, HandedOver: true}
	putOutboxIssue(t, pool, records, root)
	parent := root.Key
	member := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root.Key, Parent: &parent, Title: "Child",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 3}
	putOutboxIssue(t, pool, records, member)
	seedApprovedSpec(t, pool, records, root.Key)
	sup, rt = newOutboxSupervisor(t, "legion", t.TempDir())
	trees := outboxTreeStore(t, pool, root.Key)
	onTheClaimsStore(sup, trees, false)
	architect = launchedClaim(t, sup, root.Key, root.Key, claim.RoleArchitect)
	implementer = launchedClaim(t, sup, root.Key, member.Key, claim.RoleImplementer)
	suspend(sup, architect)
	suspend(sup, implementer)
	logs := &syncBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, logger, workflowtest.Core)
	admission := admit.New(records, engine, 2, "LEGION", logger)
	definition := dispatch.WorkflowTask{ID: string(claim.RoleImplementer), Role: string(claim.RoleImplementer), Agent: string(claim.RoleImplementer),
		Type: "implementation", Repository: member.Repo}
	board := newRetainedBoard(root, member, definition)
	outboxClient := &outboxDispatch{issue: dispatch.Issue{Key: root.Key, Status: "todo"}, approval: board.specApproval()}
	outboxClient.issueRow, outboxClient.statusWritten = board.IssueRow, board.daemonWrite
	var clock time.Time
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, trees: trees, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		notices:   &outboxPublisher{},
		githubAPI: newBranchGitHub(t, nil, branchExists).url,
		dispatch:  retainedOutboxDispatch{outboxDispatch: outboxClient, board: board}, handlers: []intake.Handler{engine, admission},
		now: func() time.Time { return clock }, log: logger,
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
			},
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
	}
	daemon := newReadmissionDaemon(t, pool, records, engine, admission, board, trees, sup, runner, logs, logger, root)
	tick = func(by time.Duration) {
		t.Helper()
		clock = time.Now().Add(by)
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the outbox: %v", err)
		}
		for _, token := range []claim.Token{architect, implementer} {
			machine, _ := sup.Machine(token)
			testwait.Returns(t, "the decisions in flight of "+string(token)+"'s machine to end", machine.Wait)
		}
	}
	readmit = func() {
		t.Helper()
		confirmOutboxNeverMerged(t, pool, root.Key)
		todo := board.personMove(t, root.Key, "todo")
		applyFact(t, pool, "dispatch", "todo-again", asTheIssueWorkerReads(t, pool, intake.DispatchIssue{Key: root.Key, ResolvedRepo: root.Repo, Seq: todo, Type: "issue.updated", Status: "todo",
			Title: root.Title, Rank: root.Rank, HandedOver: true}), engine, admission)
		applyFact(t, pool, "controller", "tick-after-the-readmission", intake.ControllerTick{}, engine, admission)
		daemon.settle(t, sup, rt, root, architect, todo, "the daemon to settle with Dispatch holding the launch of "+member.Key+"'s task", daemon.launched, func() { tick(0) })
		tick(0)
	}
	return rt, sup, architect, implementer, readmit, tick
}

func TestReadmissionResumesTheClaimsTheTreesCloseSuspended(t *testing.T) {
	t.Parallel()
	rt, sup, architect, implementer, readmit, _ := readmissionRig(t, func(sup *supervisor, token claim.Token) {
		machine, _ := sup.Machine(token)
		if err := machine.Handle(context.Background(), supervise.RequestEnd{Claim: token, Reason: "the tree of LEGION-208 lingers"}); err != nil {
			t.Fatalf("the linger's end of %s: %v", token, err)
		}
	})
	readmit()
	for _, token := range []claim.Token{architect, implementer} {
		machine, _ := sup.Machine(token)
		if got := machine.Claim().State; got != supervise.StateLaunching || len(resumesOf(rt, token)) != 1 {
			t.Fatalf("after re-admission %s is %s with %d resumes, want its session relaunched once", token, got, len(resumesOf(rt, token)))
		}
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
