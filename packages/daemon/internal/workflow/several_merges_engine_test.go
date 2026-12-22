package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// independentMerges seeds a plan whose tasks a and b each merge by themselves: a stands at its merge
// and b at secondAt, and a needs c, done, so the plan records its needs and the hold of a plan's
// unrecorded needs (record.NeedsUnrecorded) does not hold it.
func independentMerges(t *testing.T, pool *pgxpool.Pool, secondAt record.TaskPlace) record.Issue {
	t.Helper()
	root := stepRoot(t, pool, phase.Merging)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, state: record.TaskDone,
			place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
		planTask{id: "a", steps: []string{"implementer", "reviewer", "acceptance:owner"}, agents: []claim.Agent{"implementer", "reviewer", "architect"}, needs: []string{"c"}, state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}},
		planTask{id: "b", steps: []string{"implementer", "reviewer", "acceptance:owner"}, agents: []claim.Agent{"implementer-2", "reviewer-2", "architect"}, state: record.TaskRunning, place: secondAt})
	branch := claim.IssueBranch(root.Key)
	seedTaskBranch(t, pool, root.Key, "a", branch)
	seedTaskBranch(t, pool, root.Key, "b", branch+".b")
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 45,
		Branch: branch + ".b", Base: "main", HeadSHA: "head-b", Failing: []string{}})
	return root
}

// applyLiveMerge acts on a seeded running plan, not a plan requiring reconstruction at boot.
// The current boot's singleton line cannot supply a run for two tasks at their merge places.
func applyLiveMerge(t *testing.T, pool *pgxpool.Pool, engine *Engine) func(string, intake.Fact) intake.Result {
	t.Helper()
	return func(id string, fact intake.Fact) intake.Result {
		t.Helper()
		result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "api", id, fact, engine, admissionStub{})
		if err != nil {
			t.Fatalf("apply merge %s: %v", id, err)
		}
		return result
	}
}

// A merge before the last ends its task and not the issue (D2), on GitHub's merge event: a and b
// each merge by themselves, a stands at its merge and b at its first step, and the merge of a's own
// pull request leaves a done, b running and the issue implementing, where b puts it; the same event
// sent again changes nothing. Its control is the merge that takes the issue into verifying.
func TestAMergeBeforeTheLastEndsItsTaskAndNotTheIssue(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := independentMerges(t, pool, record.TaskPlace{Kind: record.PlaceStep, Position: 1})
	apply := applyLiveMerge(t, pool, noCheckEngine())
	merged := ownMergedFact()
	merged.MergedAt = stepClock
	mustTake(t, "the merge of a's pull request", apply("merged-a", merged))
	if a := mergeTaskState(t, pool, root, "a"); a != record.TaskDone {
		t.Fatalf("a stands %q after its merge, want done while b still works", a)
	}
	if b := mergeTaskState(t, pool, root, "b"); b != record.TaskRunning {
		t.Fatalf("b stands %q after a's merge, want running", b)
	}
	stillOpen(t, pool, root.Key, phase.Implementing, "a's early merge")
	_ = apply("merged-a-again", merged)
	stillOpen(t, pool, root.Key, phase.Implementing, "redelivery of a's early merge")
	if a := mergeTaskState(t, pool, root, "a"); a != record.TaskDone {
		t.Fatalf("redelivering a's merge changed its task to %q", a)
	}
}

func TestAnIncompleteReadAfterAnEarlyTakeDoesNotStartVerification(t *testing.T) {
	t.Parallel()
	bPull := record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: 44,
		Branch: claim.IssueBranch(waitRoot) + ".b", Base: "main", HeadSHA: "head-b", Failing: []string{}}
	rig, _, gen := walkedMergeBesideTasks(t, []planTask{
		{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, state: record.TaskDone, place: stepPlace(1)},
		{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, needs: []string{"c"}, state: record.TaskPassed, place: stepPlace(1)},
	}, []string{"b"}, bPull)
	tasks := func() map[string]record.PlanTask { return tasksOf(t, rig.pool, rig.engine, waitRoot) }
	notVerifying := func(after string) {
		t.Helper()
		if issue := rig.issue(waitRoot); issue.OwnState != record.IssueStateNone || issue.Phase == phase.Verifying || issue.Status == record.DoneStatus {
			t.Fatalf("%s: issue phase = %s, own state = %q, status = %q; want the issue still open and not verifying",
				after, issue.Phase, issue.OwnState, issue.Status)
		}
	}
	answer := func(head string, covered map[string]string) {
		t.Helper()
		b := tasks()["b"]
		if b.State != record.TaskPassed || b.JoinedHead != head {
			t.Fatalf("before answering at %s: b is %s at %s; want b passed", head, b.State, b.JoinedHead)
		}
		run := taskRoleRun(t, rig.pool, rig.engine, waitRoot, "b", claim.RoleImplementer)
		for _, row := range issueOutboxOf(t, rig.pool, waitRoot, string(record.OutboxKindTaskBranch)) {
			payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindTaskBranch, Issue: waitRoot, Payload: row.payload})
			if err != nil {
				t.Fatal(err)
			}
			read := payload.(record.TaskBranch)
			if !read.ReadAttestations || read.Task != "b" || !b.ReadsRun(run, read.AttestationPosition, read.AttestationEntry) || read.Attempt != b.JoinAttempt {
				continue
			}
			mustTake(t, "the ancestry read of b", rig.fact(intake.TaskJoined{
				Issue: waitRoot, Generation: read.Generation, Task: "b", Branch: b.BranchOf(waitRoot),
				Needs: b.Needs, Attempt: read.Attempt, Allocation: read.Allocation, Head: head,
				SourceHeads: map[string]string{"c": "head-c"}, Inputs: covered,
				ReadAttestations: true, AttestationPosition: read.AttestationPosition, AttestationEntry: read.AttestationEntry,
			}))
			return
		}
		t.Fatalf("no ancestry read of b's current run at %s", head)
	}

	mergeOwnPullRequest(rig)
	if got := tasks(); got["m"].State != record.TaskDone || got["b"].State != record.TaskPassed {
		t.Fatalf("after the early take: m = %s, b = %s; want m done and b passed", got["m"].State, got["b"].State)
	}
	notVerifying("after the early take")

	answer("head-b", map[string]string{record.HeadReadKey("b"): "head-b"})
	notVerifying("after b's read found no coverage of c")
	assertTask(t, tasks(), "b", record.TaskRunning, stepPlace(1))

	deliverStart(t, rig.pool, waitRoot, "b", claim.RoleImplementer)
	mustTake(t, "b's repair pushed", rig.fact(intake.PullRequestSynchronized{
		Repo: bPull.Repo, Number: bPull.Number, Branch: bPull.Branch, Before: bPull.HeadSHA, HeadSHA: "fixed-b",
	}))
	fixed := completedBy(t, waitRoot, claim.RoleImplementer, "impl-b", "b", "")
	fixed.Generation, fixed.Commit = gen, "fixed-b"
	fixed.Entry = taskRoleRun(t, rig.pool, rig.engine, waitRoot, "b", claim.RoleImplementer).Entry.Entry
	mustTake(t, "b's repair reported", rig.fact(fixed))
	notVerifying("before the read of b's repair")
	answer("fixed-b", map[string]string{record.HeadReadKey("b"): "fixed-b", "c": "head-c"})

	final := tasks()
	assertTask(t, final, "b", record.TaskDone, stepPlace(1))
	if !final["m"].VerifyingOver {
		t.Fatal("verification did not record m as the task whose merge it waits on")
	}
	if got := rig.issue(waitRoot); got.OwnState != record.IssueVerifying || got.Phase != phase.Verifying || got.Merge.Number != waitRootNumber {
		t.Fatalf("after b's attestation: phase = %s, own state = %q, merge = #%d; want verifying over the earlier merge",
			got.Phase, got.OwnState, got.Merge.Number)
	}
}
