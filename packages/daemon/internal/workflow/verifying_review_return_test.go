package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestARestartWaitingForItsNeedDoesNotEndVerifying(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		want       record.IssueState
		beforeStep bool
	}{
		{name: "m verifies", want: record.IssueVerifying},
		{name: "m verifies and r stopped before its first step", want: record.IssueVerifying, beforeStep: true},
		{name: "control: nothing verifies", want: record.IssueStateNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			verifies := tc.want == record.IssueVerifying
			rig, gen := walkedReviewerBesideA(t, verifies)
			apply := applyFactsRaw(t, rig.pool, rig.engine)
			mustTake(t, "the owner's stop of a", apply("stop-a", ownersStop(t, rig.issue(waitRoot), "a")))
			rPlace := stepPlace(1)
			if tc.beforeStep {
				r := tasksOf(t, rig.pool, rig.engine, waitRoot)["r"]
				rPlace = record.TaskPlace{}
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					return record.NewStore().MoveTask(t.Context(), tx, r.ID, rPlace, record.TaskWaiting)
				})
			}
			mustTake(t, "the owner's stop of r", apply("stop-r", ownersStop(t, rig.issue(waitRoot), "r")))
			if !verifies {
				mustTake(t, "the owner's stop of m", apply("stop-m", ownersStop(t, rig.issue(waitRoot), "m")))
			}
			stopped := rig.issue(waitRoot)
			if stopped.Phase != phase.Held || stopped.OwnState != tc.want {
				t.Fatalf("before the todo the issue stands in %s with own state %q, want held with own state %q",
					stopped.Phase, stopped.OwnState, tc.want)
			}
			tasks := tasksOf(t, rig.pool, rig.engine, waitRoot)
			assertTask(t, tasks, "a", record.TaskStopped, stepPlace(1))
			assertTask(t, tasks, "r", record.TaskStopped, rPlace)

			todo := personsTodo(waitRoot)
			todo.Seq = stopped.LastDispatchSeq + 1
			mustTake(t, "a person's todo on the stopped root", apply("todo", todo))
			tasks = tasksOf(t, rig.pool, rig.engine, waitRoot)
			assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
			assertTask(t, tasks, "r", record.TaskWaiting, record.TaskPlace{})
			if issue := rig.issue(waitRoot); issue.OwnState != tc.want {
				t.Errorf("after the todo, with r waiting at no act, the issue's own state = %q, want %q", issue.OwnState, tc.want)
			}

			deliverStart(t, rig.pool, waitRoot, "a", claim.RoleImplementer)
			again := completedBy(t, waitRoot, claim.RoleImplementer, "impl-a", "a", "")
			again.Generation, again.Commit, again.HandoffRecord = gen, "head-a", "a-again"
			again.Entry = taskRoleRun(t, rig.pool, rig.engine, waitRoot, "a", claim.RoleImplementer).Entry.Entry
			mustTake(t, "a's implementation again at head-a", apply("a-again", again))
			tasks = tasksOf(t, rig.pool, rig.engine, waitRoot)
			assertTask(t, tasks, "a", record.TaskPassed, stepPlace(1))
			assertTask(t, tasks, "r", record.TaskRunning, stepPlace(1))
			if issue := rig.issue(waitRoot); issue.OwnState != tc.want {
				t.Errorf("after a passed and r started, the issue's own state = %q, want %q", issue.OwnState, tc.want)
			}
		})
	}
}

func TestALingeringMemberEndsVerificationInEitherTaskOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		other string
	}{
		{name: "m sorts first", other: "z"},
		{name: "m sorts last", other: "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, retro, gen := walkedMergeBesideTasks(t, []planTask{
				{id: tc.other, steps: []string{"implementer"}, agents: []claim.Agent{"impl-side"}, state: record.TaskPassed, place: stepPlace(1)},
			}, []string{tc.other})
			mergeOwnPullRequest(rig)
			mustTake(t, "m's retro report", reportRetro(rig, retro, gen))
			member := rig.issue(waitRoot)
			if member.OwnState != record.IssueVerifying || member.Phase != phase.Verifying {
				t.Fatalf("before the checks read the issue stands in %s with own state %q, want verifying", member.Phase, member.OwnState)
			}

			tree := "LEGION-207"
			until := rig.now.Add(time.Hour)
			seedAt(t, rig.pool, record.Issue{Key: tree, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: tree,
				Project: member.Project, Title: "root", Generation: gen, Status: record.DoneStatus, DispatchStatus: record.DoneStatus,
				Rank: "U", LingerUntil: &until, LastDispatchSeq: 1}, phase.Done)
			member.Tree, member.Parent = tree, &tree
			seedIssue(t, rig.pool, member)
			rig.engine.cfg.ProductionCheckRole = ""
			mustTake(t, "the member's checks read", applyFactsRaw(t, rig.pool, rig.engine)("member-checks", passingRead(waitRoot, gen)))
			closedOnChecks(t, rig, waitRoot)
			if issue := rig.issue(waitRoot); issue.OwnState != record.IssueDone {
				t.Fatalf("after the checks close the member's own state = %q, want done", issue.OwnState)
			}
			tasks := tasksOf(t, rig.pool, rig.engine, waitRoot)
			assertTask(t, tasks, "m", record.TaskDone, record.TaskPlace{Kind: record.PlaceMerge})
			assertTask(t, tasks, tc.other, record.TaskDone, stepPlace(1))
			if got := noticesOfKind(t, rig.pool, waitRoot, "child-closed"); len(got) != 1 {
				t.Fatalf("the close queued %d child-closed notices, want one from the lingering close", len(got))
			}
		})
	}
}

func TestARestartWhereNothingVerifiesWritesNoOwnState(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := loggedEngine()
	root := stoppedAtTesting(t, pool, engine)
	if before := issueOf(t, pool, engine, root.Key); before.OwnState == record.IssueVerifying || before.Phase != phase.Held {
		t.Fatalf("before the todo %s stands in %s with own state %q, want held with no verifying", root.Key, before.Phase, before.OwnState)
	}
	mustTake(t, "a person's todo on the stopped root", applyFactsRaw(t, pool, engine)("todo", personsTodo(root.Key)))
	if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskRunning || task.Place != stepPlace(1) {
		t.Fatalf("after the todo the task is %s at %+v, want running again at step 1", task.State, task.Place)
	}
	if issue := issueOf(t, pool, engine, root.Key); issue.OwnState != record.IssueStateNone || issue.Phase != phase.Implementing {
		t.Fatalf("after the todo %s stands in %s with own state %q, want implementing with no own state", root.Key, issue.Phase, issue.OwnState)
	}
}

func walkedReviewerBesideA(t *testing.T, merged bool) (*waitRig, uint64) {
	return walkedAttesterBesideA(t, merged, []string{"reviewer"}, []claim.Agent{"rev-r"})
}

func walkedAttesterBesideA(t *testing.T, merged bool, steps []string, agents []claim.Agent) (*waitRig, uint64) {
	t.Helper()
	rig, retroClaim, gen := walkedMergeBesideTasks(t, []planTask{
		{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		{id: "r", steps: steps, agents: agents, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(len(steps))},
	}, []string{"r"},
		record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: 44,
			Branch: claim.IssueBranch(waitRoot) + ".a", Base: "main", HeadSHA: "head-a", Failing: []string{}},
		record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: 45,
			Branch: claim.IssueBranch(waitRoot) + ".r", Base: "main", HeadSHA: "head-r", Failing: []string{}})
	for pos := 2; pos <= len(steps); pos++ {
		seedRunAt(t, rig.pool, waitRoot, gen, record.StepPlace{Task: "r", Kind: record.PlaceStep, Place: pos},
			agentClaim(t, waitRoot, agents[pos-1]), record.RunEntry{Entry: 1}, stepClock.Add(-time.Hour), false)
	}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), record.NewStore()
		if err := store.SetJoinedHeads(ctx, tx, waitRoot, gen, "r", "head-r", map[string]string{"a": "head-a"}); err != nil {
			return err
		}
		return store.PutAttestation(ctx, tx, record.Attestation{Issue: waitRoot, Generation: gen, Task: "a", Attester: "r",
			Position: 1, Entry: 1, SourceHead: "head-a", ReadHead: "head-r", Verdict: "pass"})
	})
	if merged {
		mergeOwnPullRequest(rig)
		mustTake(t, "m's retro report", reportRetro(rig, retroClaim, gen))
		if issue := rig.issue(waitRoot); issue.OwnState != record.IssueVerifying {
			t.Fatalf("after m's merge and its retro the issue's own state is %q, want verifying", issue.OwnState)
		}
	}
	return rig, gen
}
