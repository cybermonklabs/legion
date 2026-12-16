package workflow

// A merge forward is asked, held, asked again, named and dropped on the pull request of the task
// it acts for, never on the pull request of the task that merges: the move of a task's step reads
// the task of the step that enters (mergeForwardOnEntry), and a move into implementing drops
// that task's ask alone; the hold of a worker sent its work again, the ask again at a launch and
// the clause of a failed claim's notice read the task whose running step the role's agent holds
// (holdSentWorker, askAgain, owedAskClause); and a leave of the issue drops the ask of each task's
// pull request (clearMergeForward).

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// The heads of ownTaskIssue's two pull requests: a's #42 and b's #45, each confirmed conflicting
// with main.
const (
	ownTaskHeadA = "head-a"
	ownTaskHeadB = "head-b"
)

// ownTaskAskedAt is when the asks ownTaskIssue seeds were made.
var ownTaskAskedAt = time.Date(2026, 11, 17, 0, 30, 0, 0, time.UTC)

// ownTaskIssue seeds LEGION-208 standing in at, implementing or testing, at generation 1, whose plan
// holds task b, `implementer tester`, running at the step of at, and task a, `implementer tester`,
// which needs b and waits, so a is the task that merges and b is not (aWaitsOnB). Each step is its
// own agent's: b's implementer-2 and tester-2, a's implementer and tester. a took the issue's own
// branch, whose pull request is #42 at ownTaskHeadA, and b legion/LEGION-208.b, whose pull request is
// #45 at ownTaskHeadB: each is open, its head confirmed conflicting with main, and its record holds
// ask, made of its own head. The phases row of each step of b up to at names b's agent of it, and
// each such step ran under that agent's claim, its start raising the role's entry 1 on its run (b's
// entries), the step at at open and the earlier one ended; each pull request is recorded before
// those runs start, so each run names its task's own pull request, b's ended implementer run too,
// which the readers of a run's pull request read (askAgain). It answers the engine the test drives,
// returnEngine.
func ownTaskIssue(t *testing.T, pool *pgxpool.Pool, at phase.Phase, ask record.MergeForward) *Engine {
	t.Helper()
	root := stepRoot(t, pool, at)
	step := 1
	if at == phase.Testing {
		step = 2
	}
	aWaitsOnB(t, pool, root, []string{"implementer", "tester"}, []claim.Agent{"implementer", "tester"},
		[]string{"implementer", "tester"}, []claim.Agent{"implementer-2", "tester-2"}, step)
	// Each pull request is recorded before the runs of its task start, so each run names its task's
	// own pull request from its start (insertRun), the ended one of b's implementer too.
	for _, row := range []struct {
		number       int
		branch, head string
	}{{42, claim.IssueBranch(root.Key), ownTaskHeadA}, {45, "legion/LEGION-208.b", ownTaskHeadB}} {
		asked := ask
		asked.Head = row.head
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: row.number, Branch: row.branch,
			Base: "main", HeadSHA: row.head, ConflictingHead: row.head, Failing: []string{}, MergeForward: &asked})
	}
	for i, agent := range []claim.Agent{"implementer-2", "tester-2"}[:step] {
		role := []claim.Role{claim.RoleImplementer, claim.RoleTester}[i]
		place := record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: i + 1}
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: role, Claim: agentClaim(t, root.Key, agent), StepTask: "b", StepPlace: i + 1})
		seedRunAt(t, pool, root.Key, root.Generation, place, agentClaim(t, root.Key, agent), record.RunEntry{Entry: 1}, stepClock, i+1 == step)
	}
	standAsRows(t, pool, root.Key)
	return returnEngine()
}

// aWaitsOnB writes the plan of root at its generation through the daemon's own writes, so that
// task a, of the steps aSteps worked by aAgents, holds the issue's own branch and waits on task b,
// of bSteps worked by bAgents, which runs on legion/<key>.b at its step at: version 1 holds a alone,
// which starts on the issue's own branch (recordtest.PutPlan) and its owner stops; version 2 adds b
// and a's need on b (record.Store.PutPlan), so a's start again waits at no act with its pass
// raised, and b starts (record.Store.StartTask), its join ends and it moves to its step at. Each
// step takes the type its role has among Legion's own roles.
func aWaitsOnB(t *testing.T, pool *pgxpool.Pool, root record.Issue, aSteps []string, aAgents []claim.Agent, bSteps []string, bAgents []claim.Agent, at int) {
	t.Helper()
	roles := plan.BuiltinRoles()
	stepsOf := func(task string, words []string, agents []claim.Agent) []record.PlanStep {
		steps := make([]record.PlanStep, len(words))
		for i, role := range words {
			steps[i] = record.PlanStep{Issue: root.Key, Generation: root.Generation, Task: task, Position: i + 1, Role: role,
				Type: roles[role].Type, Agent: agents[i]}
		}
		return steps
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		version := record.PlanVersion{Issue: root.Key, Generation: root.Generation, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect)), GivenAt: stepClock}
		a := record.PlanTask{Issue: root.Key, Generation: root.Generation, Task: "a", PlanVersion: 1, BlockText: "Do a.",
			State: record.TaskStopped, Place: stepPlace(1), StoppedReason: "the owner stopped it"}
		if err := recordtest.PutPlan(ctx, tx, records, version, []record.PlanTask{a}, stepsOf("a", aSteps, aAgents)); err != nil {
			return err
		}
		version.Version = 2
		given := []record.PlanTask{
			{Issue: root.Key, Generation: root.Generation, Task: "a", PlanVersion: 2, BlockText: "Do a.", Needs: []string{"b"}, State: record.TaskWaiting},
			{Issue: root.Key, Generation: root.Generation, Task: "b", PlanVersion: 2, BlockText: "Do b.", State: record.TaskWaiting},
		}
		if err := records.PutPlan(ctx, tx, version, given, append(stepsOf("a", aSteps, aAgents), stepsOf("b", bSteps, bAgents)...)); err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, root.Key, root.Generation, "a"), record.TaskPlace{}, record.TaskWaiting); err != nil {
			return err
		}
		if err := records.PutReturnCounts(ctx, tx, root.Key, root.Generation, "a", record.ReturnCounts{Pass: 1}); err != nil {
			return err
		}
		b := storedTaskID(t, tx, records, root.Key, root.Generation, "b")
		if _, err := records.StartTask(ctx, tx, b, stepPlace(1), stepClock); err != nil {
			return err
		}
		if err := records.EndJoin(ctx, tx, root.Key, root.Generation, "b", record.JoinEnd{}); err != nil {
			return err
		}
		if at == 1 {
			return nil
		}
		return records.MoveTask(ctx, tx, b, stepPlace(at), record.TaskRunning)
	})
	seedTaskBranch(t, pool, root.Key, "a", claim.IssueBranch(root.Key))
	seedTaskBranch(t, pool, root.Key, "b", claim.TaskBranch(root.Key, "b"))
}

// ownTaskAsk is the implementer's ask of the merge forward of a head, made in at for a check the
// base requires that is not green, not landed: ownTaskIssue sets its head on each pull request.
func ownTaskAsk(at phase.Phase) record.MergeForward {
	return record.MergeForward{Base: "main", Role: claim.RoleImplementer, Phase: at, Own: at == phase.Implementing, Why: record.ConflictCheckNotGreen, AskedAt: ownTaskAskedAt}
}

// ownTaskMessage is the merge-forward message of step to role about b's #45 at ownTaskHeadB, naming
// testing, on the claim of agent, b's agent of role.
func ownTaskMessage(t *testing.T, role claim.Role, agent claim.Agent, step record.MergeForwardStep) record.MergeForwardMessage {
	t.Helper()
	return record.MergeForwardMessage{Role: role, Claim: agentClaim(t, "LEGION-208", agent), Step: step, Head: ownTaskHeadB, Base: "main",
		Phase: phase.Testing, PullRequest: 45, Why: record.ConflictCheckNotGreen}
}

// ownTaskPullRequest is the pull request of task of LEGION-208 as the record holds it.
func ownTaskPullRequest(t *testing.T, pool *pgxpool.Pool, task string) record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		records := record.NewStore()
		pr, err = records.PullRequestOfTask(t.Context(), tx, storedTaskID(t, tx, records, "LEGION-208", 1, task))
		return err
	})
	if pr == nil {
		t.Fatalf("task %s of LEGION-208 has no pull request recorded", task)
	}
	return *pr
}

// assertMergingTaskAsSeeded fails unless the record's ask on a's #42 stands as ownTaskIssue seeded
// it: ask, made of ownTaskHeadA.
func assertMergingTaskAsSeeded(t *testing.T, pool *pgxpool.Pool, ask record.MergeForward) {
	t.Helper()
	ask.Head = ownTaskHeadA
	want, err := json.Marshal(ask)
	if err != nil {
		t.Fatalf("encode a's ask: %v", err)
	}
	got := ownTaskPullRequest(t, pool, "a").MergeForward
	if got == nil {
		t.Fatalf("a's #42 holds no ask, want %s as seeded", want)
	}
	if encoded, err := json.Marshal(*got); err != nil || string(encoded) != string(want) {
		t.Fatalf("a's #42 holds the ask %s (%v), want %s as seeded", encoded, err, want)
	}
}

// Tasks a, which merges, and b, which does not, of the issue each have a pull request whose head
// conflicts with main and whose record holds an ask of the merge forward of that head (ownTaskIssue).
// Each row acts for b, and asks, holds, names or drops b's ask on b's #45 alone, leaving a's #42 as
// it was:
//   - b's step enters testing at its head while the ask of implementing stands (mergeForwardOnEntry):
//     by main's rule (classify.ConflictDefersForRound, withdrawUnowed) that ask is
//     withdrawn on b's #45, the record keeping it marked withdrawn, and no worker is held;
//   - the ready of test-c, b's held worker, holds it again for b's head (holdSentWorker);
//   - the ready of implementer-2's launch 2, which owes the ask made in testing while b stands at
//     its tester's step, asks it again for b's head at that launch (askAgain);
//   - the failure of implementer-2's claim names the merge of b's head as owed to it, and test-c as
//     held for it (owedAskClause);
//   - b's tester's fail moves b back into implementing, which drops b's ask alone
//     (mergeForwardOnEntry).
//
// The fault it catches is a reader of the pull request of the task that merges (its control: each
// of the readers reads a's #42, so each row asks, holds, names, withdraws or drops a's ask of a's
// head, and a's record changes where a row writes it).
func TestAConflictOfATaskThatDoesNotMergeIsAskedForItsOwnPullRequest(t *testing.T) {
	t.Parallel()

	t.Run("b's step enters testing", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		ask := ownTaskAsk(phase.Implementing)
		engine := ownTaskIssue(t, pool, phase.Implementing, ask)

		taskMoves(t, pool, engine, "LEGION-208", "b", TriggerImplementationReady, "")

		withdrawn := ask
		withdrawn.Head, withdrawn.Withdrawn = ownTaskHeadB, true
		want, err := json.Marshal(withdrawn)
		if err != nil {
			t.Fatalf("encode b's withdrawn ask: %v", err)
		}
		mf := ownTaskPullRequest(t, pool, "b").MergeForward
		if mf == nil {
			t.Fatalf("b's #45 after b's move into testing holds no ask, want %s", want)
		}
		if got, err := json.Marshal(*mf); err != nil || string(got) != string(want) {
			t.Fatalf("b's #45 after b's move into testing holds the ask %s (%v), want %s: the ask of implementing withdrawn", got, err, want)
		}
		for _, message := range mergeForwardMessages(t, pool) {
			if message.Step == record.MergeForwardHold {
				t.Fatalf("after b's move into testing the merge forward holds %+v, want no worker held", message)
			}
		}
		assertMergingTaskAsSeeded(t, pool, ask)
	})

	t.Run("the hold of b's sent worker", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		ask := ownTaskAsk(phase.Testing)
		engine := ownTaskIssue(t, pool, phase.Testing, ask)
		seedRunAt(t, pool, "LEGION-208", 1, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2},
			agentClaim(t, "LEGION-208", "test-c"), record.RunEntry{Entry: 1}, stepClock, true)

		applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleTester, Claim: agentClaim(t, "LEGION-208", "test-c"), Launch: 1})

		want := []record.MergeForwardMessage{ownTaskMessage(t, claim.RoleTester, "test-c", record.MergeForwardHold)}
		if got, repo := mergeForwardMessages(t, pool), storedIssue(t, pool, "LEGION-208").GitHubRepo; !reflect.DeepEqual(effectiveRepos(got, repo), effectiveRepos(want, repo)) {
			t.Fatalf("after test-c's ready the merge-forward messages are %+v, want %+v", got, want)
		}
		assertMergingTaskAsSeeded(t, pool, ask)
	})

	t.Run("the ask again at b's agent's launch", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		ask := ownTaskAsk(phase.Testing)
		engine := ownTaskIssue(t, pool, phase.Testing, ask)

		applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleImplementer,
			Claim: agentClaim(t, "LEGION-208", "implementer-2"), Launch: 2})

		want := []record.MergeForwardMessage{sentAgain(ownTaskMessage(t, claim.RoleImplementer, "implementer-2", record.MergeForwardAsk), 2)}
		if got, repo := mergeForwardMessages(t, pool), storedIssue(t, pool, "LEGION-208").GitHubRepo; !reflect.DeepEqual(effectiveRepos(got, repo), effectiveRepos(want, repo)) {
			t.Fatalf("after implementer-2's ready of launch 2 the merge-forward messages are %+v, want %+v", got, want)
		}
		assertMergingTaskAsSeeded(t, pool, ask)
	})

	t.Run("the owed-ask clause of b's agent's failed claim", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		ask := ownTaskAsk(phase.Testing)
		engine := ownTaskIssue(t, pool, phase.Testing, ask)

		applyRefusingNothing(t, pool, engine, failedClaimOf(t, "LEGION-208", claim.RoleImplementer, "implementer-2"))

		owed := ". The merge of main forward onto head " + ownTaskHeadB + " is owed to the implementer, and its ask is sent again " +
			"when the implementer starts again; the tester is held for it"
		died := noticesOfKind(t, pool, "LEGION-208", "worker-died")
		if len(died) != 1 || !strings.HasSuffix(died[0].Reason, owed) {
			t.Fatalf("the worker-died notices of LEGION-208 are %+v, want one ending %q", died, owed)
		}
		assertMergingTaskAsSeeded(t, pool, ask)
	})

	t.Run("b's move back into implementing", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		ask := ownTaskAsk(phase.Testing)
		engine := ownTaskIssue(t, pool, phase.Testing, ask)

		taskMoves(t, pool, engine, "LEGION-208", "b", TriggerTesterFailed, "the widget breaks")

		assertTask(t, tasksOf(t, pool, engine, "LEGION-208"), "b", record.TaskRunning, stepPlace(1))
		if mf := ownTaskPullRequest(t, pool, "b").MergeForward; mf != nil {
			t.Fatalf("b's #45 after b's move into implementing holds the ask %+v, want none", mf)
		}
		assertMergingTaskAsSeeded(t, pool, ask)
	})
}

// The hold of a merge forward reaches the agent of the held step of the task it holds, whatever
// claim the role's phases row now names: the issue's task b stands at its tester's step, whose
// agent is test-c, and b's #45 holds the implementer's ask of b's head, made in testing, which holds
// the tester (ownTaskIssue). b's tester row names test-c, as b's entry wrote it, and a later run of
// a's tester step holds the role's highest entry, 2 (record.RoleEntryRun): a's tester is the role's
// own agent, so its entry names no claim. The failure of test-c holds b, and the owner's retry
// starts test-c again, at the entry b's row names, which leaves a's row the role's row now, and
// holds it for the merge: one hold, to test-c, naming #45.
//
// The fault it catches is the worker selected for the issue's role instead of the task's. The
// first control is holdOf calling RoleWorker over the same runs instead of
// mergeForwardAskedWorker(s, worker, runs): a's tester claim receives b's hold instead of test-c.
// The second is claimWorksOn reading the role's worker over the issue's open runs instead of e.taskWorkerOf:
// test-c's failure is then not recognized as b's worker's, so b is not held.
func TestTheHoldOfATaskThatDoesNotMergeReachesTheAgentOfItsOwnStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := ownTaskIssue(t, pool, phase.Testing, ownTaskAsk(phase.Testing))
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, StepTask: "a", StepPlace: 2, Entry: 2})
	seedRunAt(t, pool, "LEGION-208", 1, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2},
		agentClaim(t, "LEGION-208", "test-c"), record.RunEntry{Entry: 1}, stepClock, true)
	apply := applyFacts(t, pool, engine)

	mustTake(t, "the failure of b's tester", apply("tester-failed", failedClaimOf(t, "LEGION-208", claim.RoleTester, "test-c")))
	assertHeld(t, tasksOf(t, pool, engine, "LEGION-208"), "b", stepPlace(2), "")
	mustTake(t, "the owner's retry of b", apply("retry-b", intake.RetryOrEscalate{Issue: "LEGION-208", Decision: intake.RetryDecision}))

	want := []record.MergeForwardMessage{ownTaskMessage(t, claim.RoleTester, "test-c", record.MergeForwardHold)}
	if got, repo := mergeForwardMessages(t, pool), storedIssue(t, pool, "LEGION-208").GitHubRepo; !reflect.DeepEqual(effectiveRepos(got, repo), effectiveRepos(want, repo)) {
		t.Fatalf("after the retry of b the merge-forward messages are %+v, want %+v: the hold of b's tester test-c", got, want)
	}
}

// A leave of an issue drops the merge forward of the pull request of each of its tasks: tasks a,
// which merges, and b, which does not, of LEGION-208 each have a pull request whose record holds an
// ask of the merge forward of its head that stands, owed in testing, where b stands (ownTaskIssue).
// The issue moves to the backlog, and the record of neither pull request holds an ask after it.
//
// The fault it catches is a clear of the issue's one pull request (its control: clearMergeForward
// writes the pull request on the issue's own branch alone, a's #42, and b's ask stands).
func TestALeaveClearsTheMergeForwardOfEachTasksPullRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := ownTaskIssue(t, pool, phase.Testing, ownTaskAsk(phase.Testing))
	if at := issuePhase(t, pool); at != phase.Testing {
		t.Fatalf("the issue before its leave stands in %s, want testing", at)
	}
	for _, task := range []string{"a", "b"} {
		pr := ownTaskPullRequest(t, pool, task)
		pr.ForwardRead = &record.ForwardRead{ForwardMergeRead: record.ForwardMergeRead{ID: "obs-" + task, Generation: 1, Task: task,
			Repo: pr.Repo, Number: pr.Number, BaseBranch: pr.Base, Head: pr.HeadSHA}}
		seedPR(t, pool, pr)
	}

	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, "LEGION-208")
		if err != nil {
			return err
		}
		return engine.leave(ctx, tx, *issue, "backlog", "a test")
	})

	for _, task := range []string{"a", "b"} {
		pr := ownTaskPullRequest(t, pool, task)
		if pr.MergeForward != nil || pr.ForwardRead != nil {
			t.Errorf("task %s's pull request after the leave holds ask %+v and read %+v, want neither", task, pr.MergeForward, pr.ForwardRead)
		}
	}
}

// The ask again of a launch reads the pull request the claim's run names, an ended run's too, and
// not the one the ranking of its task's branch now prefers. b's #45, which implementer-2's ended
// run names (ownTaskIssue), stands onto a base of its own and holds the implementer's ask of its
// head; #46 opens on b's branch onto main, the issue's default branch, which the ranking prefers
// (record.Store.PullRequestOfTask) and which holds no ask. The ready of implementer-2's launch 2
// asks #45's head again, as it does with no #46 beside it, and a's #42 stands as seeded.
//
// The fault it catches is the task's own pull request ranked among its branch's rows again where
// the claim's run names one (its control: askAgain choosing b's first row among each task's, #46,
// which holds no ask, so that nothing is sent).
func TestTheAskAgainAtALaunchReadsThePullRequestItsEndedRunNames(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ask := ownTaskAsk(phase.Testing)
	engine := ownTaskIssue(t, pool, phase.Testing, ask)
	asked := ask
	asked.Head = ownTaskHeadB
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 45, Branch: "legion/LEGION-208.b",
		Base: "release/b", HeadSHA: ownTaskHeadB, ConflictingHead: ownTaskHeadB, Failing: []string{}, MergeForward: &asked})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 46, Branch: "legion/LEGION-208.b",
		Base: "main", HeadSHA: "head-b-later", Failing: []string{}})
	if own := ownTaskPullRequest(t, pool, "b"); own.Number != 46 {
		t.Fatalf("the ranked pull request of task b is #%d, want #46 onto main: the premise of the case", own.Number)
	}

	applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleImplementer,
		Claim: agentClaim(t, "LEGION-208", "implementer-2"), Launch: 2})

	want := []record.MergeForwardMessage{sentAgain(ownTaskMessage(t, claim.RoleImplementer, "implementer-2", record.MergeForwardAsk), 2)}
	if got, repo := mergeForwardMessages(t, pool), storedIssue(t, pool, "LEGION-208").GitHubRepo; !reflect.DeepEqual(effectiveRepos(got, repo), effectiveRepos(want, repo)) {
		t.Fatalf("after implementer-2's ready of launch 2 the merge-forward messages are %+v, want %+v: the ask of #45, which its ended run names", got, want)
	}
	assertMergingTaskAsSeeded(t, pool, ask)
}
