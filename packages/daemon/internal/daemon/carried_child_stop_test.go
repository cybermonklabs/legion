package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestACarriedChildsRoleStillInATurnStopsBeforeItsNewTreeLaunches(t *testing.T) {
	t.Parallel()
	const rootKey, childKey = "LEGION-207", "LEGION-208"
	carries := []struct {
		name     string
		handOver bool
	}{
		{"a person's label on the child", false},
		{"the root's hand-over at its linger's expiry", true},
	}
	stops := []struct {
		name       string
		closeAsked bool
	}{
		{"with the close's end asked", true},
		{"with nothing asked, as after a restart", false},
	}
	for _, cc := range carries {
		for _, sc := range stops {
			t.Run(cc.name+"/"+sc.name, func(t *testing.T) {
				carriedChildStops(t, rootKey, childKey, cc.handOver, sc.closeAsked)
			})
		}
	}
}

func carriedChildStops(t *testing.T, rootKey, childKey string, handOver, closeAsked bool) {
	const stopTimeout, linger = 7 * time.Second, time.Hour
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	start := time.Now().UTC().Truncate(time.Second)
	until := start.Add(linger)
	if handOver {
		until = start
	}
	parent := rootKey
	child := record.Issue{Key: childKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: rootKey,
		Project: "LEGION", Title: "child", Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "B", LastDispatchSeq: 1}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		seed := func(issue record.Issue) error {
			_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
			return err
		}
		puts := []error{
			seed(record.Issue{Key: rootKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: rootKey, Project: "LEGION", Title: "root", Phase: phase.Done,
				Generation: 1, Status: "done", Rank: "A", LingerUntil: &until, LastDispatchSeq: 1}),
			seed(child),
		}
		if handOver {
			puts = append(puts, records.PutHandover(ctx, tx, record.Handover{Issue: childKey, Tree: rootKey, Generation: 1}))
		}
		for _, put := range puts {
			if put != nil {
				return put
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the finished root and its child: %v", err)
	}
	trees := outboxTreeStore(t, pool, rootKey)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	machineClock := &heldClock{at: start}
	onTheClaimsStore(sup, trees, false)
	sup.deps.Clock, sup.deps.Timeouts.Stop = machineClock, stopTimeout
	sup.deps.TaskClaim, sup.deps.TaskProcessHeld = trees.HasTaskClaim, trees.TaskProcessHeld
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "legion", quietLogger())
	var taskReads int
	admission.UseTaskReader(func(key string) {
		if key == childKey {
			taskReads++
		}
	})
	clock := start
	dispatchBoard := &outboxDispatch{issue: dispatch.Issue{Key: childKey, Project: child.Project, Status: "todo",
		HandedOver: true, Labels: []string{dispatch.LegionLabel}, LastSeq: child.LastDispatchSeq + 1}}
	runner := &outbox{
		dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, trees: trees,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		githubAPI: newBranchGitHub(t, nil, branchExists).url, notices: &outboxPublisher{},
		dispatch: dispatchBoard,
		handlers: []intake.Handler{engine, admission}, now: func() time.Time { return clock },
		log: quietLogger(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + childKey}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
	}
	run := func(what string) {
		t.Helper()
		for range 3 {
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			clock = clock.Add(5 * time.Minute)
		}
	}

	implementer := launchedClaim(t, sup, rootKey, childKey, claim.RoleImplementer)
	machine, _ := sup.Machine(implementer)
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: implementer}); err != nil {
		t.Fatalf("the implementer's turn: %v", err)
	}
	if closeAsked {
		enqueueOutbox(t, pool, records, mustOutboxRow(t, childKey, record.SuperviseRequest{Op: "end_session", Tree: rootKey,
			Role: claim.RoleImplementer, Generation: 1, Reason: "the tree of LEGION-207 lingers"}, clock))
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the close's suspend: %v", err)
		}
		if got := machine.Claim(); got.State != supervise.StateWorking {
			t.Fatalf("the implementer after the close's suspend = %s; want it still working: the end cuts off no turn", got.State)
		}
	}

	todoSeq := child.LastDispatchSeq + 1
	if handOver {
		event := issueUpdatedEvent(child.Project, childKey, int(todoSeq), map[string]any{
			"status": dispatchBoard.issue.Status, "labels": dispatchBoard.issue.Labels, "changed": []string{"status", "labels"},
		}, start.Format(time.RFC3339Nano))
		event["actor"] = map[string]string{"kind": "session", "id": dispatch.DaemonSession(childKey)}
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		dispatchBoard.events = []json.RawMessage{raw}
		handover, err := runner.handoverFact(ctx, childKey, record.HandOverStatusWrite("todo", child.Status, rootKey, 1), dispatchBoard.issue)
		if err != nil {
			t.Fatalf("read the hand-over's todo from Dispatch history: %v", err)
		}
		applyFact(t, pool, "outbox", "handover:"+childKey, handover, engine, admission)
	} else {
		todo := intake.DispatchIssue{Key: childKey, ResolvedRepo: child.Repo, Seq: todoSeq, Type: "issue.updated",
			Status: "todo", StatusChanged: true, PersonActor: "alice", Title: child.Title, Parent: rootKey, Rank: child.Rank}
		applyFact(t, pool, "dispatch", "person-moves-the-child-to-todo", todo, engine, admission)
		before := readIssue(t, pool, childKey)
		if before == nil || before.Tree != rootKey || before.Generation != child.Generation || before.HandedOver ||
			before.DispatchStatus != "todo" || before.TodoMoveSeq != todoSeq || taskReads != 0 {
			t.Fatalf("the child's todo before the label = %+v with %d task reads, want its move recorded in the old tree without handing over", before, taskReads)
		}
		label := todo
		label.Seq, label.StatusChanged, label.HandedOver, label.Labels = todoSeq+1, false, true, dispatchBoard.issue.Labels
		dispatchBoard.issue.LastSeq = label.Seq
		applyFact(t, pool, "dispatch", "person-labels-the-child", label, engine, admission)
	}
	var carried *record.Issue
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		carried, err = records.Issue(ctx, tx, childKey)
		return err
	}); err != nil || carried == nil || carried.Tree != childKey || carried.Generation != 2 || carried.Phase != phase.Implementing ||
		carried.ReadmittedSeq != todoSeq {
		t.Fatalf("the carried child = %+v, %v; want its own tree at generation 2 in implementing, readmitted on move %d", carried, err, todoSeq)
	}
	var state, tree string
	if err := pool.QueryRow(ctx, `select state, tree from claims where token = $1`, string(implementer)).Scan(&state, &tree); err != nil ||
		state != string(supervise.StateWorking) || tree != rootKey {
		t.Fatalf("the implementer's stored claim at the carry = %s in %s, %v; want working in %s", state, tree, err, rootKey)
	}
	if taskReads == 0 {
		t.Fatalf("admission requested no task read for the carried child %s", childKey)
	}

	run("the carry's rows while the implementer's turn runs")
	wantStops := 1
	if closeAsked {
		wantStops = 2
	}
	rows, err := pool.Query(ctx, `select last_error from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'end_session'
		and payload->>'tree' = $2 and payload->>'role' = 'implementer' order by id`, childKey, rootKey)
	if err != nil {
		t.Fatalf("read the old tree's suspend rows: %v", err)
	}
	waited, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the old tree's suspend rows: %v", err)
	}
	want := "end_session of tree " + rootKey + ", which " + childKey + " has left for tree " + childKey + ", waits for " +
		string(implementer) + ":working in tree " + rootKey + " to stop"
	if len(waited) != wantStops {
		t.Fatalf("the old tree's suspend rows of the implementer last waited on %q; want %d, each waiting on %q", waited, wantStops, want)
	}
	for _, lastError := range waited {
		if !strings.Contains(lastError, want) {
			t.Fatalf("an old tree's suspend row of the implementer, of the earlier generation, last waited on %q; want it waiting on the implementer still running in tree %s (%q)",
				lastError, rootKey, want)
		}
	}
	architect := mustClaimToken(t, childKey, claim.RoleArchitect)
	launchesOf := func(method string, token claim.Token) []fake.Call {
		var of []fake.Call
		for _, call := range rt.CallsOf(method) {
			if call.Spec.Claim == token {
				of = append(of, call)
			}
		}
		return of
	}
	if spawns := launchesOf("Spawn", architect); len(spawns) != 0 {
		t.Fatalf("the new tree's architect launched %d times while the implementer still ran its turn in tree %s; want none", len(spawns), rootKey)
	}
	if got := machine.Claim(); got.State != supervise.StateWorking || got.Tree != rootKey {
		t.Fatalf("the implementer while its turn runs = %s in tree %s; want working in %s", got.State, got.Tree, rootKey)
	}

	retained, err := store.ReadOnly(ctx, pool, "read the carried task's instructions", func(ctx context.Context, tx pgx.Tx) (*record.StoredPlan, error) {
		return records.Plan(ctx, tx, childKey, carried.Generation)
	})
	if err != nil || retained == nil || len(retained.Tasks) != 1 || retained.Tasks[0].BlockText == "" {
		t.Fatalf("the carried child's task plan = %+v, %v; want its task and instructions", retained, err)
	}
	role := string(claim.RoleImplementer)
	definition := dispatch.WorkflowTask{ID: role, Role: role, Agent: role, Type: "implementation", Repository: carried.Repo,
		Text: retained.Tasks[0].BlockText}
	taskKey := "default/" + definition.ID
	custody := newReadmitTaskBoard(child.Project)
	custody.placement = report.Placement{Workspace: "issue", PlaceKey: childKey, Repository: carried.Repo, Revision: secondDeathHead}
	slot := dispatch.WorkflowTaskSlot{ID: definition.ID, Key: taskKey, Role: role, Ready: true, ReadinessRevision: dispatchBoard.issue.LastSeq}
	board := &carriedChildTaskBoard{readmitTaskBoard: custody, snapshot: dispatch.WorkflowSnapshot{
		Issue: childKey, Project: child.Project, Revision: dispatchBoard.issue.LastSeq, Open: true, Labeled: true, Status: carried.Status,
		Admission: dispatch.WorkflowAdmission{Eligible: true},
		Plan: &dispatch.WorkflowPlan{ID: workflow.PlanID(childKey, carried.Generation), Generation: int64(carried.Generation),
			Source: "default", Tasks: []dispatch.WorkflowTask{definition}},
		Tasks: []dispatch.WorkflowTaskSlot{slot},
	}}
	worker := &workflowRuntime{pool: pool, bootStore: trees, dispatch: board, dispatchProject: child.Project, projectID: runner.project,
		outbox: runner, records: records, engine: engine, log: quietLogger(), now: func() time.Time { return clock }}
	readTask := func(when string) {
		t.Helper()
		snapshot, err := board.WorkflowSnapshot(ctx, childKey)
		if err != nil {
			t.Fatalf("read the carried child's task %s: %v", when, err)
		}
		if err := worker.applyTaskSnapshot(ctx, snapshot, nil, nil); err != nil {
			t.Fatalf("reconcile the carried child's task %s: %v", when, err)
		}
	}
	readTask("to take the ready task")
	grants := custody.granted()
	team, err := trees.TaskTeamRun(ctx, childKey)
	if err != nil || team == "" || len(grants) != 1 {
		t.Fatalf("the carried child's team = %q with grants %v and error %v; want one authorized attempt", team, grants, err)
	}
	slot.Attempt, slot.TeamRun, slot.Ready, slot.LaunchReady = grants[0], team, false, true
	slot.ReadinessRevision++
	board.snapshot.Revision = slot.ReadinessRevision
	board.snapshot.Tasks = []dispatch.WorkflowTaskSlot{slot}
	board.snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: slot.Attempt, TaskKey: taskKey, TeamRun: team, Current: true, Definition: definition}}
	readTask("while the old turn is running")
	heldLaunch, found, err := trees.LatestTaskLaunch(ctx, childKey, taskKey, slot.Attempt)
	if err != nil || !found || heldLaunch.Claim != implementer || heldLaunch.ProcessGeneration != 0 {
		t.Fatalf("launch of the authorized attempt during the old turn = %+v, found %t, error %v; want it reserved for %s with no new process",
			heldLaunch, found, err, implementer)
	}
	if got := machine.Claim(); got.State != supervise.StateWorking || got.Tree != rootKey || len(launchesOf("Resume", implementer)) != 0 ||
		len(launchesOf("Spawn", implementer)) != 1 {
		t.Fatalf("the authorized attempt changed the worker while it ran its old turn: %+v", got)
	}

	endTurn(ctx, t, machine, implementer)
	if got := machine.Claim(); got.State == supervise.StateWorking || got.Locator == nil ||
		got.Session != "ses-implementer" || got.SessionFile != "/tmp/implementer.jsonl" {
		t.Fatalf("the implementer after its turn = %+v; want its turn ended and its process and session kept until a row ends it", got)
	}
	run("the carry's rows once the implementer's turn ended")
	if got := machine.Claim(); got.State != supervise.StateQueued || got.Locator != nil ||
		got.Session != "ses-implementer" || got.SessionFile != "/tmp/implementer.jsonl" {
		t.Fatalf("before the native launch the old implementer = %+v; want its process stopped and its session kept", got)
	}
	if spawns := launchesOf("Spawn", architect); len(spawns) != 1 || spawns[0].Spec.Tree != childKey {
		t.Fatalf("the architect's launches = %+v; want one, in tree %s", spawns, childKey)
	}
	readTask("after the old process stopped")
	testwait.Returns(t, "the carried implementer's launch decisions to end", machine.Wait)
	resumes := launchesOf("Resume", implementer)
	if len(resumes) != 1 || resumes[0].Spec.Tree != childKey || resumes[0].Spec.ResumeSessionFile != "/tmp/implementer.jsonl" {
		t.Fatalf("the implementer's resumes = %+v; want its session resumed once, in tree %s", resumes, childKey)
	}
	if got := machine.Claim(); got.Tree != childKey {
		t.Fatalf("the implementer's claim names tree %s, want %s", got.Tree, childKey)
	}
	launched, found, err := trees.LatestTaskLaunch(ctx, childKey, taskKey, slot.Attempt)
	if err != nil || !found || launched.Claim != implementer || launched.ProcessGeneration != machine.Claim().Generation {
		t.Fatalf("launch of the authorized attempt after the stop = %+v, found %t, error %v; want the resumed process", launched, found, err)
	}
	board.snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: launched.Launch, Placement: &custody.placement}}
	readyClaimOf(t, sup, implementer, claim.RoleImplementer)
	readTask("after the resumed session is ready")
	testwait.Returns(t, "the carried implementer's delivery decisions to end", machine.Wait)
	pending := machine.Claim().Pending
	if pending == nil || pending.TaskLaunch == nil || pending.TaskLaunch.Attempt != slot.Attempt || pending.PlanTask != taskKey ||
		!strings.Contains(pending.Task, retained.Tasks[0].BlockText) ||
		!strings.Contains(pending.Task, custody.placement.Repository+" at revision "+custody.placement.Revision) {
		t.Fatalf("the carried implementer's delivery = %+v; want its authorized task %s with the retained instructions and confirmed checkout", pending, taskKey)
}

type carriedChildTaskBoard struct {
	*readmitTaskBoard
	snapshot dispatch.WorkflowSnapshot
}

func (b *carriedChildTaskBoard) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if issue != b.snapshot.Issue {
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("read the carried child's tasks for the wrong issue %s", issue)
	}
	return b.snapshot, nil
}

func TestAnEndFromTheOldTreeReleasesTheCarriedProcess(t *testing.T) {
	t.Parallel()
	const oldTree, key = "LEGION-207", "LEGION-208"
	ctx := t.Context()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Planning, Generation: 2, Status: "todo", Rank: "V"})
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token := launchedClaim(t, sup, oldTree, key, claim.RoleImplementer)
	runner := &outbox{pool: pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, oldTree),
		project: "legion", log: quietLogger(), now: time.Now}
	payload := record.SuperviseRequest{Op: "end_session", Tree: oldTree, Role: claim.RoleImplementer, Generation: 1,
		Reason: "the stop queued before the tree changed", CutsTurn: true, Release: true}
	row := mustOutboxRow(t, key, payload, time.Now())
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("an end for %s in its old tree: %v", token, err)
	}
	stops, releases := rt.CallsOf("Stop"), rt.CallsOf("Release")
	if len(stops) != 0 || len(releases) != 1 || releases[0].Released.Claim != token {
		t.Fatalf("runtime calls for carried %s: Stop=%v Release=%v, want a single Release of that claim", token, stops, releases)
	}
}

func TestAStartOfAnIssueInItsOwnTreeWaitsOnNoSiblingsLaunch(t *testing.T) {
	t.Parallel()
	sup, fakeRuntime := newOutboxSupervisor(t, "legion", t.TempDir())
	rt := newStallingRuntime(t, fakeRuntime, false)
	sup.deps.Runtime = rt
	architect := architectClaim(t, sup, "LEGION-1", supervise.StateQueued)
	machine, _ := sup.Machine(architect)
	rt.stalling.Store(true)
	go func() { _ = machine.Handle(context.Background(), supervise.RequestSpawn{Claim: architect}) }()
	select {
	case <-rt.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the architect's launch never reached the runtime")
	}
	runner := &outbox{log: quietLogger(), supervisor: sup, project: "legion", owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	checked := make(chan error, 1)
	go func() {
		checked <- runner.stopElsewhere(context.Background(), record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1"})
	}()
	select {
	case err := <-checked:
		if err != nil {
			t.Fatalf("the check before a start of LEGION-1 in its own tree = %v, want nothing to wait for", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the check before a start waited on its architect's launch in the runtime")
	}
}
