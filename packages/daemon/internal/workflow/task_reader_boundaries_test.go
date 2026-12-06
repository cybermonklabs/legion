package workflow

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A failed claim whose task has retired still carries its given entry. With two tasks at the
// implementer's step, that entry names b despite a's higher row. Dropping the entry from the fact,
// or not reading its phases rows, leaves b running instead of holding the failed claim's task.
func TestAFailedClaimsGivenEntryHoldsItsOwnTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{""}, state: record.TaskRunning, place: stepPlace(1)})
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1, Entry: 3, EntryRaisedAt: stepClock})
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, StepTask: "b", StepPlace: 1, Entry: 2, EntryRaisedAt: stepClock})
	fact := failedClaim(root.Key, claim.RoleImplementer)
	fact.Entry = 2
	mustTake(t, "the failure on b's entry", applyFacts(t, pool, engine)("failed-on-b", fact))
	tasks := tasksOf(t, pool, engine, root.Key)
	assertHeld(t, tasks, "b", stepPlace(1), "")
	assertRuns(t, tasks, "a", stepPlace(1))
}

// An undelivered ask row of b's pull request must be asked again at the launch its end reads.
// Reading no task instead of the row's pull request's task loses the ask on a run with plan rows.
func TestAnUndeliveredAskOfATasksPullRequestIsAskedAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	asked := ownTaskAsk(phase.Testing)
	engine := otherRoleIssue(t, pool, phase.Testing, &asked)
	applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleImplementer, Launch: 2})
	askRowEnds(t, pool, engine, false, 0, 2)
	want := []record.MergeForwardMessage{sentAgain(otherRoleMessage(claim.RoleImplementer, record.MergeForwardAsk), 2)}
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("the undelivered end of b's ask leaves messages %+v, want %+v", got, want)
	}
	assertMergingTaskAsSeeded(t, pool, asked)
}

// The owed entry being sent is b's even while the tester's claim has no entry naming b yet.
// Choosing a pull request from that claim instead of the scope of the send loses b's hold.
func TestAnOwedEntryOfATaskHoldsItsWorkerForThatTasksMerge(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	asked := ownTaskAsk(phase.Testing)
	engine := otherRoleIssue(t, pool, phase.Testing, &asked)
	seedGivenEntry(t, pool, agentClaim(t, "LEGION-208", "tester"), 0)
	onTask(t, pool, engine, "LEGION-208", "b", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		row, err := engine.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleTester)
		if err != nil {
			return err
		}
		return engine.SendOwedEntry(ctx, tx, s, claim.RoleTester, row)
	})
	want := []record.MergeForwardMessage{otherRoleMessage(claim.RoleTester, record.MergeForwardHold)}
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("the send of b's owed entry queues messages %+v, want %+v", got, want)
	}
}

// A keyed agent works b's implementer and tester steps, while a's implementer runs on another
// claim. The tester's new launch must receive b's implementer's ask too. Reading the implementer's
// claim by role rather than by the pull request's task mistakes a's running claim for b's.
func TestAKeyedWorkersLaunchAsksTheMergeOfItsOwnTaskAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Testing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"implementer:keyed", "tester:keyed"}, agents: []claim.Agent{"keyed", "keyed"}, state: record.TaskWaiting})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		for _, task := range []string{"a", "b"} {
			if _, err := record.NewStore().AssignTaskBranch(t.Context(), tx, root.Key, root.Generation, task); err != nil {
				return err
			}
		}
		if err := record.NewStore().MoveTask(t.Context(), tx, root.Key, root.Generation, "a", stepPlace(1), record.TaskRunning); err != nil {
			return err
		}
		if err := record.NewStore().MoveTask(t.Context(), tx, root.Key, root.Generation, "b", stepPlace(2), record.TaskRunning); err != nil {
			return err
		}
		return nil
	})
	asked := ownTaskAsk(phase.Testing)
	asked.Head = ownTaskHeadB
	seedPR(t, pool, record.PullRequest{Issue: root.Key, State: record.PullRequestOpen, Repo: root.GitHubRepo,
		Number: 45, Branch: "legion/LEGION-208.b", Base: "main", HeadSHA: ownTaskHeadB, MergeForward: &asked})
	key := agentClaim(t, root.Key, "keyed")
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1,
		Claim: agentClaim(t, root.Key, "implementer"), Entry: 2})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, StepTask: "b", StepPlace: 1, Claim: key, Entry: 1})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, StepTask: "b", StepPlace: 2, Claim: key, Entry: 1})
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, "LEGION-208")
		if err != nil {
			return err
		}
		stored, err := engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		b, _ := record.TaskOf("b")
		_, err = askAgain(ctx, engine.store, tx, *issue, stored, claim.RoleTester, key, b, 2, engine.now(), nil, nil)
		return err
	})
	want := []record.MergeForwardMessage{sentAgain(otherRoleMessage(claim.RoleImplementer, record.MergeForwardAsk), 2)}
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("the shared worker's launch queues %+v, want %+v", got, want)
	}
}

// A ready claim on b's entry resumes b's step, not the first open step of its role. Both tasks
// use the implementer's own claim, with a named for the role and b unnamed.
func TestAReadyClaimResumesTheTaskOfItsGivenEntry(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{""}, state: record.TaskRunning, place: stepPlace(1)})
	token := seedPhaseWorker(t, pool, root.Key, claim.RoleImplementer, "")
	seedGivenEntry(t, pool, token, 2)
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1, Entry: 1, EntryTask: "Do a.", EntryRaisedAt: stepClock})
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, StepTask: "b", StepPlace: 1, Entry: 2, EntryTask: "Do b.", EntryRaisedAt: stepClock})
	applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: root.Key, Role: claim.RoleImplementer, Launch: 2})
	starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
	if len(starts) != 1 || starts[0].PlanTask != "b" {
		t.Fatalf("the ready queues starts %+v, want b's resume alone", starts)
	}
}

// The silence repair chooses b from the claim's given entry before composing its resume. Reading
// the first open implementer step instead sends a's work to a claim that was working b.
func TestASilentClaimsRepairResendsItsOwnTasksWork(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{""}, state: record.TaskRunning, place: stepPlace(1)})
	token := seedReturningWorker(t, pool, claim.RoleImplementer)
	seedGivenEntry(t, pool, token, 2)
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1, Entry: 1, EntryTask: "Do a.", EntryRaisedAt: stepClock})
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, StepTask: "b", StepPlace: 1, Entry: 2, EntryTask: "Do b.", EntryRaisedAt: stepClock})
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		read, err := engine.phaseWorkerRecord(ctx, tx, root.Key, root.Generation, claim.RoleImplementer)
		if err != nil {
			return err
		}
		if read == nil {
			t.Fatal("the silence repair found no worker, want b's implementer")
		}
		return engine.repairSilence(ctx, tx, read.scope, read.root, read.run, read.row,
			intake.WorkerSilent{Issue: root.Key, Role: claim.RoleImplementer, Generation: 1, LastStep: stepClock.Add(-2 * time.Hour), Bound: time.Hour}, engine.now())
	})
	starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
	if len(starts) != 1 || starts[0].PlanTask != "b" {
		t.Fatalf("the silence repair queues starts %+v, want b's resume alone", starts)
	}
}

// A start carrying b's entry but no plan task names b's branch, although the role's named agent
// runs a and b's agent is unnamed. Looking up the branch by agent name selects a instead.
func TestAStartWithAnEntryNamesTheUnnamedAgentsTaskBranch(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	issue := branchStartIssue()
	seedIssue(t, pool, issue)
	seedTasks(t, pool, issue.Key, issue.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{""}, state: record.TaskWaiting})
	seedPhase(t, pool, record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, StepTask: "b", StepPlace: 1, Entry: 2, EntryRaisedAt: stepClock})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		for _, task := range []string{"a", "b"} {
			if _, err := record.NewStore().AssignTaskBranch(t.Context(), tx, issue.Key, issue.Generation, task); err != nil {
				return err
			}
			if err := record.NewStore().MoveTask(t.Context(), tx, issue.Key, issue.Generation, task, stepPlace(1), record.TaskRunning); err != nil {
				return err
			}
		}
		start := startRowOf(t, tx, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer,
			Task: "Continue.", Generation: 1, Phase: phase.Implementing, Entry: 2})
		if start.Branch != "legion/LEGION-209.b" {
			t.Fatalf("the start on b's entry names branch %q, want legion/LEGION-209.b", start.Branch)
		}
		return nil
	})
}

// A reviewer's start for b names b's reviewed head and entry despite a's higher row. Reading the
// role's latest row without its task tells b to review the wrong range and report the wrong entry.
func TestAReviewersRoundNamesTheRowOfItsStartsTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Reviewing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"reviewer"}, agents: []claim.Agent{""}, state: record.TaskRunning, place: stepPlace(1)})
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, StepTask: "a", StepPlace: 1,
		Entry: 3, EntryTask: "Review a.", ReviewedHead: "head-a", EntryRaisedAt: stepClock})
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, StepTask: "b", StepPlace: 1,
		Entry: 2, EntryTask: "Review b.", ReviewedHead: "head-b", EntryRaisedAt: stepClock})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		b, _ := record.TaskOf("b")
		got, err := ReviewerTask(t.Context(), tx, record.NewStore(), root.Key, b, "Review b.")
		if err == nil && got != "Review b. "+reviewround.CommitLabel+": head-b. "+reviewround.EntryLabel+": 2." {
			t.Fatalf("b's reviewer is told %q, want its own reviewed head head-b and entry 2", got)
		}
		return err
	})
}

// An entry of b's implementer keeps b's last record and counts, never a's higher row. A first
// run starts with none; a later run keeps its own. Reading the role's latest row across tasks
// either imports a's records into a new step or changes the record a repeated step must replace.
func TestAStepsEntryKeepsItsOwnTasksLastRecord(t *testing.T) {
	t.Parallel()
	for _, exists := range []bool{false, true} {
		name := "a first run"
		if exists {
			name = "a repeated run"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Implementing)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{""}, state: record.TaskRunning, place: stepPlace(1)})
			seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1,
				Entry: 3, LastHandoff: "implement-a", Rounds: 7, EntryRaisedAt: stepClock})
			wantRecord, wantRounds := "", 0
			if exists {
				wantRecord, wantRounds = "implement-b", 2
				seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, StepTask: "b", StepPlace: 1,
					Entry: 2, LastHandoff: wantRecord, Rounds: wantRounds, EntryRaisedAt: stepClock})
			}
			onTask(t, pool, engine, root.Key, "b", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				_, _, err := engine.enter(ctx, tx, &s, claim.RoleImplementer, "Do b.", "", false, nil)
				return err
			})
			row := rolesRows(t, pool, root.Key, claim.RoleImplementer)[rowStep{"b", 1}]
			if row.Entry != 4 || row.LastHandoff != wantRecord || row.Rounds != wantRounds {
				t.Fatalf("b's raised row = %+v, want entry 4, last record %q and rounds %d", row, wantRecord, wantRounds)
			}
		})
	}
}

// The first implementer step's keyed claim is excepted, but the second step's distinct keyed
// claim is not stored or excepted. Closing the issue must still queue the role's catch-all row;
// checking only the first step's claim leaves the later claim untouched.
func TestEveryClaimIncludesARoleWhoseSecondStepsClaimIsNotNamed(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:first"}, agents: []claim.Agent{"first"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer:second"}, agents: []claim.Agent{"second"}, state: record.TaskRunning, place: stepPlace(1)})
	first, second := agentClaim(t, root.Key, "first"), agentClaim(t, root.Key, "second")
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1, Claim: first, Entry: 1})
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, StepTask: "b", StepPlace: 1, Claim: second, Entry: 2})
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.everyClaim(ctx, tx, root, "issue_close", "the run ended", first)
	})
	var found int
	for _, row := range superviseRowsOf(t, pool, root.Key, "issue_close") {
		if row.Role == claim.RoleImplementer && row.Claim == "" {
			found++
		}
	}
	if found != 1 {
		t.Fatalf("the close queued %d implementer catch-all rows, want one for the second step's unrecorded claim", found)
	}
}

// A retro after a close of a planned run belongs to the keyed worker named by that task's
// implementer row. Using the role's own token, either directly or in the task-scope reader,
// changes both the retro's recorded agent and the step start written for it.
func TestAPlannedRunsRetroAfterCloseUsesItsTasksKeyedClaim(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	seedTasks(t, r.pool, "LEGION-209", 3,
		planTask{id: "a", steps: []string{"implementer:keyed"}, agents: []claim.Agent{"keyed"}, state: record.TaskWaiting})
	r.runTo(t, "LEGION-209", phase.Implementing)
	agent := agentClaim(t, "LEGION-209", "keyed")
	if _, err := r.pool.Exec(t.Context(), `update phases set claim = $1, step_task = 'a', step_place = 1 where issue = 'LEGION-209' and role = 'implementer'`, string(agent)); err != nil {
		t.Fatalf("record the keyed worker of a's step: %v", err)
	}
	mark := r.mark(t)
	r.person(t, "LEGION-209", "done")
	if row, found := runRetroOf(t, r.pool, "LEGION-209", 3); !found || row.agent != string(agent) {
		t.Fatalf("the planned run's retro = %+v (found %t), want agent %s", row, found, agent)
	}
	if steps, _, _ := retroStepsSince(t, r.pool, "LEGION-209", mark); len(steps) != 1 || steps[0].Agent != string(agent) {
		t.Fatalf("the planned run's retro starts = %+v, want one by %s", steps, agent)
	}
}

// An unnamed implementer waiting for the role's claim comes before a newly ready task. When
// a finishes, r becomes ready but must wait behind p. Comparing the waiter's agent name with
// the claim's name skips p's empty name and lets r take the free claim first.
func TestAFreedRoleClaimGoesToItsUnnamedWaiterBeforeANewTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "a", steps: []string{"implementer"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "p", steps: []string{"implementer"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "r", steps: []string{"implementer"}, needs: []string{"a"}, state: record.TaskWaiting},
		keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"p", "r"}, state: record.TaskWaiting})
	since := stepClock.Add(-time.Hour)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().SetStepWait(t.Context(), tx, root.Key, root.Generation, "p", record.StepWaitAgent, &since)
	})
	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
	tasks := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "p", stepPlace(1), record.StepWaitNone)
	assertWaits(t, tasks, "r", stepPlace(1), record.StepWaitAgent)
	assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleImplementer), "p")
	assertNothingStarted(t, pool, root.Key, "r", stepPlace(1))
}

// The retro of an unnamed implementer follows its own step before an older waiter for the
// role's claim. Matching the recorded step by agent name instead of claim loses that priority.
func TestTheRetroOfAnUnnamedAgentFollowsItsStepBeforeAWaiter(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"c"}, state: record.TaskWaiting, merges: true},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{""}, state: record.TaskWaiting, merges: true},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, state: record.TaskWaiting})
	firstStep(t, pool, engine, root.Key)
	taskMoves(t, pool, engine, root.Key, "c", TriggerTesterPassed, "")
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(1), record.StepWaitAgent)
	taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
	tasks := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "b", atRetro, record.StepWaitNone)
	assertWaits(t, tasks, "a", stepPlace(1), record.StepWaitAgent)
	assertNothingStarted(t, pool, root.Key, "a", stepPlace(1))
	if start := newestStart(t, pool, root.Key, claim.RoleImplementer); start.PlanTask != "b" || !strings.Contains(start.Task, "Phase: retro.") {
		t.Fatalf("the newest implementer start = %+v, want b's retro", start)
	}
}

// A tester's move back carries the entry of task r's tester step, but names no task: the route
// read the claim while r was out of the plan. Before the fact applies, a later version gives r
// again, waiting at no act, while the parent waits on its open child. The move is of r's work,
// so it is refused BACKWARD_REFUSED, as a move no row of r's admitted serves. Reading the move
// with no entry finds no task while two tasks merge and answers WAITING_ON_CHILDREN instead,
// which tells the tester its own work waits on the child.
func TestABackwardMoveOfARestoredTasksEntryIsNotReadAsAWaitOnChildren(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := childrenTasks(t, pool)
	taskMoves(t, pool, engine, root.Key, "b", TriggerTesterPassed, "")
	if waiting := issueOf(t, pool, engine, root.Key); waiting.Phase != phase.AwaitingChildren {
		t.Fatalf("%s after b's tester passed stands in %s, want awaiting_children", root.Key, waiting.Phase)
	}
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleTester, StepTask: "r", StepPlace: 2, Entry: 99, EntryRaisedAt: stepClock})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		store := record.NewStore()
		stored, err := store.Plan(t.Context(), tx, root.Key, root.Generation)
		if err != nil {
			return err
		}
		version := stored.Version
		version.Version++
		r := record.PlanTask{Issue: root.Key, Generation: root.Generation, Task: "r", PlanVersion: version.Version, BlockText: "Do r.",
			State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: root.Key, Generation: root.Generation, Task: "r", Position: 1, Role: "implementer", Type: "implementation", Agent: ""},
			{Issue: root.Key, Generation: root.Generation, Task: "r", Position: 2, Role: "tester", Type: "testing", Agent: ""},
		}
		return store.PutPlan(t.Context(), tx, version, []record.PlanTask{r}, steps)
	})

	result := applyFacts(t, pool, engine)("back-on-restored-entry", intake.BackwardMove{Issue: root.Key, Requester: claim.RoleTester,
		To: phase.Implementing, Reason: "r's test failed", PhaseEntry: 99})

	if result.Refusal == nil || result.Refusal.Code != "BACKWARD_REFUSED" {
		t.Fatalf("the move on r's entry = %+v, want BACKWARD_REFUSED: it is of r, which waits at no act", result.Refusal)
	}
	if waiting := issueOf(t, pool, engine, root.Key); waiting.Phase != phase.AwaitingChildren {
		t.Fatalf("%s after the refused move stands in %s, want awaiting_children as before", root.Key, waiting.Phase)
	}
}

// A boot stops two tasks that still need a lost checker role. The first task held the
// implementer's claim and the second only waited for it. After stopping the holder, no running
// step holds the claim, but stopping the waiter must not queue a second stop for an act that
// never started. Looking only for another running holder loses that distinction.
func TestABootStoppingAHolderAndItsWaiterStopsTheClaimOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := lostChecker()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "checker"}, agents: []claim.Agent{"implementer", "checker"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer", "checker"}, agents: []claim.Agent{"", ""}, state: record.TaskRunning, place: stepPlace(1)})
	if _, err := pool.Exec(t.Context(), `update plan_steps set type = 'testing' where issue = $1 and role = 'checker'`, root.Key); err != nil {
		t.Fatalf("record the lost checker's step type: %v", err)
	}
	since := stepClock
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().SetStepWait(t.Context(), tx, root.Key, root.Generation, "b", record.StepWaitAgent, &since)
	})
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.stopLostRoles(ctx, tx)
	})
	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskStopped, stepPlace(1))
	assertTask(t, tasks, "b", record.TaskStopped, stepPlace(1))
	if stops := superviseRowsOf(t, pool, root.Key, "step_stop"); len(stops) != 1 || stops[0].Role != claim.RoleImplementer {
		t.Fatalf("the boot's step stops = %+v, want one: a ran on the claim and b never did", stops)
	}
}

// The claim of a's keyed implementer has only an obsolete retro start queued after a moved back
// to its implementation step. b's retro belongs to a distinct keyed claim. Counting b's phase
// as a's makes the obsolete start look like a wake of a's current work and hides a stranded claim.
func TestAStrandedKeyedClaimIsNotWokenAtAnotherClaimsStepPhase(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	c := strandedClaim(t, key, key, claim.RoleImplementer, supervise.StateFailed)
	c.Token = agentClaim(t, key, "first")
	other := agentClaim(t, key, "second")
	issue := strandedIssue(key, key, phase.Implementing)
	issue.Running = record.RunningOf(issue, true, []pods.RunningRow{
		{Task: "a", Kind: record.PlaceStep, Position: 1, Role: "implementer", Agent: "first", At: 1},
		{Task: "b", Kind: record.PlaceRetro, Role: "implementer", Agent: "second", At: 1},
	})
	rows := []record.PhaseRow{
		{Issue: key, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1, Entry: 3, Claim: c.Token},
		{Issue: key, Role: claim.RoleImplementer, StepTask: "b", Entry: 2, Claim: other},
	}
	s := &strandedStore{issues: []record.Issue{issue}, slots: slotsOf(key), claims: map[claim.Token]supervise.Claim{c.Token: c},
		phases: map[string][]record.PhaseRow{key: rows},
		queued: map[claim.Token][]record.QueuedSupervise{c.Token: {
			{ID: 7, Request: record.SuperviseRequest{Op: "start", Role: claim.RoleImplementer, Phase: phase.Retro, PlanTask: "a", Claim: c.Token}},
		}}}
	got, err := Stranded(t.Context(), nil, s, "LEGION", nil, []supervise.Claim{c}, nil, strandedNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Token != c.Token {
		t.Fatalf("the stranded claims = %+v, want a's %s: its current implementation has no start", got, c.Token)
	}
}
