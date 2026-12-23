package daemon

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The admission pass's move of a parent into awaiting_children writes a `retire_task` row for the
// worker it stops (workflow's StopForChildren), and the outbox runs it through the claim's
// machine: the task the claim held for the stopped phase, not yet sent, is gone. After the return
// puts the issue back in that phase in the same issue generation, on a new step run and entry —
// where the phase fence the daemon wires holds its new task — the worker that comes up is sent
// nothing of the stopped phase, and only the return's own start reaches it.
func TestTheMovesRetirementLeavesNoTaskOfTheStoppedPhase(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Parent", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
	token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{
		Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer, State: supervise.StateQueued,
	}, "")
	if err != nil {
		t.Fatalf("create the implementer claim: %v", err)
	}
	runner := &outbox{
		pool: pool, records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		log: quietLogger(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	const stopped = "Continue Parent. Issue: LEGION-208. Phase: implementing. Reason: a review asked for changes."
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.SuperviseRequest{
		Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Entry: 1, Task: stopped,
	}, time.Now())); err != nil {
		t.Fatalf("start the implementer on its phase: %v", err)
	}
	if p := machine.Claim().Pending; p == nil || p.Task != stopped {
		t.Fatalf("pending after the start = %+v, want the phase's task held for the worker coming up", p)
	}

	// The move: the parent waits on its children, and its row retires the stopped phase's task.
	waiting := issue
	waiting.Phase = phase.AwaitingChildren
	waiting.ChildrenWait = &record.ChildrenWait{Start: phase.Implementing, Task: stopped, Reason: "a child is open", Since: time.Now()}
	putOutboxIssue(t, pool, records, waiting)
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.SuperviseRequest{
		Op: "retire_task", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Entry: 1,
	}, time.Now())); err != nil {
		t.Fatalf("run the retirement: %v", err)
	}
	if p := machine.Claim().Pending; p != nil {
		t.Fatalf("pending after the retirement = %+v, want none", p)
	}

	// The return stays in the issue's generation, but opens a new step run and raises entry 2,
	// as ReturnFromChildren does. Merely seeding the unchanged task place opens no run.
	const back = "Continue Parent. Issue: LEGION-208. Phase: implementing. LEGION-208 waited on its children: merge forward."
	returnedAt := time.Now()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		task := storedTaskID(t, tx, records, issue.Key, issue.Generation, "default")
		_, err := records.StartRun(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.RunStart{
			Claim: token, StartedAt: returnedAt, Entry: record.RunEntry{Entry: 2, Task: back, Given: back, From: phase.AwaitingChildren, MovedBack: true},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(issue.Key, issue.Generation, ref.Place(), ref.Starts()),
					Task: "default", Kind: record.PlaceStep, Step: 2, Role: string(claim.RoleImplementer),
					Agent: string(token), Generation: issue.Generation, StartedAt: &returnedAt}
			},
		})
		if err != nil {
			return err
		}
		_, err = seedIssueAt(ctx, tx, records, issue, phase.Implementing)
		return err
	}); err != nil {
		t.Fatalf("open the return's run and entry: %v", err)
	}
	conn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(token, conn)
	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl"},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-impl"},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	// A send the ready made would run on the machine's send goroutine: wait for it.
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if pending, prompts := machine.Claim().Pending, conn.Prompts(); pending != nil || len(prompts) != 0 {
		t.Fatalf("once the worker came up: pending %+v, prompts %+v; want neither: the stopped phase's task was retired", pending, prompts)
	}

	// The return's own start, on an entry of its own, is what reaches the worker.
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.SuperviseRequest{
		Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Entry: 2, Task: back,
	}, time.Now())); err != nil {
		t.Fatalf("run the return's start: %v", err)
	}
	testwait.Eventually(t, "the return's task to reach the worker", func() bool { return len(conn.Prompts()) > 0 })
	for _, prompt := range conn.Prompts() {
		if !strings.Contains(prompt.Message, "merge forward") || strings.Contains(prompt.Message, "a review asked for changes") {
			t.Fatalf("prompts = %+v, want the return's task alone", conn.Prompts())
		}
	}
}

// The supervisor reads an issue's wait on its open children from the record
// (supervise.Deps.WaitsOnChildren, workflowRuntime.waitsOnChildren): true for an issue at
// awaiting_children with its wait recorded, false for the same issue moved back to implementing
// with no wait, and false for a key the daemon does not record.
func TestWaitsOnChildrenReadsTheIssuesWaitFromTheRecord(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Parent", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	waiting := issue
	waiting.Phase = phase.AwaitingChildren
	waiting.ChildrenWait = &record.ChildrenWait{Start: phase.Implementing, Task: "Continue Parent.", Reason: "a child is open", Since: time.Now()}
	w := &workflowRuntime{pool: pool, records: records}
	for _, tc := range []struct {
		name string
		seed *record.Issue
		key  string
		want bool
	}{
		{"an issue at awaiting_children with its wait recorded", &waiting, issue.Key, true},
		{"the same issue moved back to implementing with no wait", &issue, issue.Key, false},
		{"a key the daemon does not record", nil, "LEGION-999", false},
	} {
		if tc.seed != nil {
			putOutboxIssue(t, pool, records, *tc.seed)
		}
		got, err := w.waitsOnChildren(context.Background(), tc.key)
		if err != nil || got != tc.want {
			t.Fatalf("waitsOnChildren(%s) for %s = %v, %v; want %v", tc.key, tc.name, got, err, tc.want)
		}
	}
}

// A parent's implementer whose process dies while the parent waits on its open children is
// retired, its session kept, and nothing starts it, with the record's answers wired as the daemon
// wires them (workflowRuntime.waitsOnChildren, workflowRuntime.stepStands). Once the wait is over,
// the return's start, run through the outbox's start of a retired claim, launches it again in that
// session: one Resume, and no Spawn beside the first.
func TestAWaitingParentsImplementerIsRetiredAtItsDeathAndTheReturnLaunchesIt(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Parent", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	w := &workflowRuntime{pool: pool, records: records}
	sup.deps.StepStands, sup.deps.WaitsOnChildren = w.stepStands, w.waitsOnChildren
	token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{
		Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer, State: supervise.StateQueued,
	}, "")
	if err != nil {
		t.Fatalf("create the implementer claim: %v", err)
	}
	runner := &outbox{
		pool: pool, records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		log: quietLogger(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	const stopped = "Continue Parent. Issue: LEGION-208. Phase: implementing. Reason: a review asked for changes."
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.SuperviseRequest{
		Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Entry: 1, Task: stopped,
	}, time.Now())); err != nil {
		t.Fatalf("start the implementer on its phase: %v", err)
	}

	// The parent moves into awaiting_children, and its row retires the stopped phase's task.
	waiting := issue
	waiting.Phase = phase.AwaitingChildren
	waiting.ChildrenWait = &record.ChildrenWait{Start: phase.Implementing, Task: stopped, Reason: "a child is open", Since: time.Now()}
	putOutboxIssue(t, pool, records, waiting)
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.SuperviseRequest{
		Op: "retire_task", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Entry: 1,
	}, time.Now())); err != nil {
		t.Fatalf("run the retirement: %v", err)
	}

	// The implementer comes up holding nothing, and its process dies while the parent waits.
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl"},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-impl"},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	spawns, resumes := len(rt.CallsOf("Spawn")), len(rt.CallsOf("Resume"))
	if err := machine.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: time.Now()}}); err != nil {
		t.Fatalf("end the implementer's process: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if c := machine.Claim(); c.State != supervise.StateRetired || c.Session != "ses-impl" || c.Locator != nil || c.Budgets != (supervise.Budgets{}) {
		t.Fatalf("the implementer after its death is %s over the session %q, recording %+v, with budgets %+v; want it retired over ses-impl with no process and nothing charged",
			c.State, c.Session, c.Locator, c.Budgets)
	}
	if gotSpawns, gotResumes := len(rt.CallsOf("Spawn")), len(rt.CallsOf("Resume")); gotSpawns != spawns || gotResumes != resumes {
		t.Fatalf("the runtime's Spawn and Resume calls after the death are %d and %d, want %d and %d: nothing relaunches the implementer",
			gotSpawns, gotResumes, spawns, resumes)
	}

	// The wait ends: the return stays in the issue's generation, opens a new step run and raises
	// entry 2, as ReturnFromChildren does, and its start reaches the retired claim.
	const back = "Continue Parent. Issue: LEGION-208. Phase: implementing. LEGION-208 waited on its children: merge forward."
	returnedAt := time.Now()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		task := storedTaskID(t, tx, records, issue.Key, issue.Generation, "default")
		_, err := records.StartRun(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.RunStart{
			Claim: token, StartedAt: returnedAt, Entry: record.RunEntry{Entry: 2, Task: back, Given: back, From: phase.AwaitingChildren, MovedBack: true},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(issue.Key, issue.Generation, ref.Place(), ref.Starts()),
					Task: "default", Kind: record.PlaceStep, Step: 2, Role: string(claim.RoleImplementer),
					Agent: string(token), Generation: issue.Generation, StartedAt: &returnedAt}
			},
		})
		if err != nil {
			return err
		}
		_, err = seedIssueAt(ctx, tx, records, issue, phase.Implementing)
		return err
	}); err != nil {
		t.Fatalf("open the return's run and entry: %v", err)
	}
	if waits, err := w.waitsOnChildren(ctx, issue.Key); err != nil || waits {
		t.Fatalf("waitsOnChildren(%s) after the return = %v, %v; want false", issue.Key, waits, err)
	}
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.SuperviseRequest{
		Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Entry: 2, Task: back,
	}, time.Now())); err != nil {
		t.Fatalf("run the return's start: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if gotSpawns, gotResumes := len(rt.CallsOf("Spawn")), len(rt.CallsOf("Resume")); gotSpawns != spawns || gotResumes != resumes+1 {
		t.Fatalf("the runtime's Spawn and Resume calls after the return's start are %d and %d, want %d and %d: one Resume of the kept session",
			gotSpawns, gotResumes, spawns, resumes+1)
	}
}

// waitOnAnOpenChild records parent, which seedWorkflowTree recorded at the phase it stands in, as
// waiting on its open children at awaiting_children, holding the start of that phase, with child
// filed under it in Dispatch and never released: the open child every admission pass reads
// (record.LineFacts.StartedParentWaits), so no pass takes the parent back from the wait.
func waitOnAnOpenChild(t *testing.T, pool *store.Pool, parent record.Issue, child string) {
	t.Helper()
	records := record.NewStore()
	waiting := parent
	waiting.Phase = phase.AwaitingChildren
	waiting.ChildrenWait = &record.ChildrenWait{Start: parent.Phase, Task: "Continue " + parent.Key + ".", Reason: "a child is open", Since: time.Now()}
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, waiting, waiting.Phase); err != nil {
			return err
		}
		return records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: child, Project: parent.Project, Seq: 1,
			Status: record.Carry("backlog"), Parent: record.Carry(parent.Key), Blockers: record.Carry[[]string](nil)})
	}); err != nil {
		t.Fatalf("put %s in awaiting_children on its open child %s: %v", parent.Key, child, err)
	}
}

// The daemon booted through run retires a waiting parent's implementer whose process ends, and
// relaunches the same implementer of a parent that does not wait: run wires the workflow's reading
// of the wait into every machine it builds (plan.waitsOnChildren, supervise.Deps.WaitsOnChildren),
// and only a daemon run with the workflow open reads both wiring lines. The implementer is idle on
// the process it records when the daemon boots, holding no task, and the fake runtime's sweep then
// reports that process gone.
func TestTheDaemonRetiresAWaitingParentsImplementerWhoseProcessEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		waiting bool
	}{
		{"the parent waits on an open child: the implementer is retired and nothing is launched", true},
		{"the control: the parent does not wait, and the implementer is relaunched", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, cfg, o, rt := startedAgainDaemon(t)
			project, err := claim.ProjectToken(cfg.Project)
			if err != nil {
				t.Fatal(err)
			}
			root, child := cfg.Project+"-1", cfg.Project+"-2"
			implementer, err := claim.NewToken(project, root, claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			parent := startedAgainIssue(cfg, root, root, phase.Implementing)
			worker := supervise.Claim{Token: implementer, Project: project, Tree: root, Issue: root, Role: claim.RoleImplementer, Generation: 1,
				State: supervise.StateIdle, Session: "ses_implementer", SessionFile: filepath.Join(cfg.StateDir, "implementer.jsonl"),
				PluginContract: api.DaemonAPIVersion(), Locator: workingPane(implementer)}
			seedWorkflowTree(t, cfg.PostgresDSN, project, parent, worker)
			if tc.waiting {
				waitOnAnOpenChild(t, pool, parent, child)
			}
			writePrompt(t, cfg, implementer)
			d := startDaemon(t, cfg, o)

			rt.Emit(runtime.Observation{Locator: *worker.Locator, Kind: runtime.Gone})

			testwait.Eventually(t, "the end of "+string(implementer)+"'s process to retire it or launch it again", func() bool {
				return d.claim(implementer).State == string(supervise.StateRetired) || len(launchesOf(rt, implementer)) > 0
			})
			launches, resumes := launchesOf(rt, implementer), resumesOf(rt, implementer)
			if !tc.waiting {
				if len(launches) != 1 || len(resumes) != 1 || resumes[0].Spec.ResumeSessionFile != worker.SessionFile {
					t.Fatalf("after its process ended the runtime launched %s %d times, %d of them resumes (%+v), want one resume of %q: a parent that does not wait has its implementer relaunched",
						implementer, len(launches), len(resumes), resumes, worker.SessionFile)
				}
				return
			}
			if state := d.claim(implementer).State; state != string(supervise.StateRetired) || len(launches) != 0 {
				t.Fatalf("after its process ended %s reads %s and the runtime launched it %d times, want it %s and no Spawn or Resume of it: a waiting parent's implementer is retired",
					implementer, state, len(launches), supervise.StateRetired)
			}
			if stored := storedClaim(t, cfg, implementer); stored.State != supervise.StateRetired || stored.Session != worker.Session || stored.Locator != nil {
				t.Fatalf("the store holds %s as %s over the session %q, recording %+v; want it retired over %q with no process",
					implementer, stored.State, stored.Session, stored.Locator, worker.Session)
			}
		})
	}
}
