package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// owArtifact is the plan document of the owned-wait cases' parent, spParent, whose versions its
// architect gives.
const owArtifact = "plan-artifact-300"

// owReason is the reason of the wait the owned-wait cases seed, as the admission pass's stop of a
// parent's implementing writes it.
const owReason = "the admission pass stopped the implementer's implementing phase, while these Dispatch children of LEGION-300 were open: LEGION-301 (todo)"

// owAdmission is an admission of one slot over testProject whose engine runs rule, which the pass
// reads through it (workflow.Engine.SlotRule), as do the engine's table and the slot mark of each
// start it writes: ruledAdmission over testProject, on the same fixed clock and the deployment's
// single design step.
func owAdmission(t *testing.T, rule record.SlotRule) *Admission {
	t.Helper()
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGate("").Steps(), Clock: func() time.Time { return fixedNow }, SlotRule: rule}, silent())
	admission := New(record.NewStore(), engine, 1, testProject, silent())
	admission.now = func() time.Time { return fixedNow }
	return admission
}

// owSeedWaiting records spParent, a released parent of one task, waiting in awaiting_children with
// no slot on its open Dispatch child spChild: version 1 of its owner's plan gives task a,
// `implementer reviewer`, which moves to its implementer's step, whose start the wait holds (its
// owner, named by its stored identity), and z, `tester`, needing a and merging, waiting. It answers
// the wait as the store reads it.
func owSeedWaiting(t *testing.T, pool *pgxpool.Pool) record.ChildrenWait {
	t.Helper()
	ctx, records := context.Background(), record.NewStore()
	waited := fixedNow.Add(-2 * time.Hour)
	inTx(t, pool, func(tx pgx.Tx) {
		version := record.PlanVersion{Issue: spParent, Generation: 1, Version: 1, ArtifactID: owArtifact, Source: record.PlanSourceOwner,
			GivenBy: architectClaim(t, spParent), GivenAt: waited.Add(-time.Hour)}
		tasks := []record.PlanTask{
			{Issue: spParent, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: record.TaskWaiting},
			{Issue: spParent, Generation: 1, Task: "z", PlanVersion: 1, BlockText: "Do z.", Needs: []string{"a"}, Merges: true,
				State: record.TaskWaiting},
		}
		steps := []record.PlanStep{
			{Issue: spParent, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: spParent, Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: "review"},
			{Issue: spParent, Generation: 1, Task: "z", Position: 1, Role: "tester", Type: "testing"},
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			t.Fatalf("seed the plan of %s: %v", spParent, err)
		}
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, spParent, 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 1},
			record.TaskRunning); err != nil {
			t.Fatalf("move task a of %s to its implementer's step: %v", spParent, err)
		}
		// The plan of several tasks is written first, so the seed holds the owner the test names
		// by the identity the store gave task a (recordtest.TaskOf) and places no task.
		owner := storedTaskID(t, tx, records, spParent, 1, "a")
		parent := record.Issue{Key: spParent, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
			Title: spParent, Tree: spParent, Phase: phase.AwaitingChildren, Generation: 1, Status: "in_progress", Rank: spParent, HandedOver: true,
			ChildrenWait:     &record.ChildrenWait{Owner: owner, Start: phase.Implementing, Task: "Implement a.", Reason: owReason, Since: waited},
			ChildrenWaitedAt: &waited}
		if err := seedPut(ctx, tx, records, parent); err != nil {
			t.Fatalf("seed %s waiting: %v", spParent, err)
		}
		// The root's design gate stands approved, as it stood when its task a first ran, so no step
		// of a task its later version adds waits on the gate.
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: spParent, ArtifactID: "artifact-300", LatestVersion: 1, ApprovedVersion: new(1)}); err != nil {
			t.Fatalf("seed the design gate of %s: %v", spParent, err)
		}
	})
	seedLifecycle(t, pool, spParent)
	seedMirrorChild(t, pool, spChild, "todo", spParent)
	stored := issue(t, pool, spParent)
	if stored.Phase != phase.AwaitingChildren || stored.ChildrenWait == nil || stored.ChildrenWait.Owner.String() != "a" {
		t.Fatalf("the premise: %s = phase %s holding %+v, want awaiting_children holding the start of its task a", spParent, stored.Phase, stored.ChildrenWait)
	}
	return *stored.ChildrenWait
}

// owAddedTasks is version 2 of spParent's plan, which its architect gives while the parent waits:
// task a as version 1 holds it, b and c, each `implementer` on an agent of its own and needing
// nothing, which no wait holds, and z, needing a, b and c.
func owAddedTasks(t *testing.T) intake.PlanGiven {
	t.Helper()
	return intake.PlanGiven{Issue: spParent, Generation: 1, GivenBy: architectClaim(t, spParent), Plan: plan.Plan{ArtifactID: owArtifact, Version: 2,
		Tasks: []plan.Task{
			{ID: "a", Text: "Do a.", Steps: []plan.Step{{Role: "implementer"}, {Role: "reviewer"}}},
			{ID: "b", Text: "Do b.", Steps: []plan.Step{{Role: "implementer", Key: "b"}}},
			{ID: "c", Text: "Do c.", Steps: []plan.Step{{Role: "implementer", Key: "c"}}},
			{ID: "z", Text: "Do z.", Needs: []string{"a", "b", "c"}, Steps: []plan.Step{{Role: "tester"}}},
		}}}
}

// owStarts is the count of the phase workers' starts queued for each task of spParent.
func owStarts(t *testing.T, pool *pgxpool.Pool) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for _, start := range workerStartsOf(t, pool, spParent) {
		if start.Role != claim.RoleImplementer || start.Phase != phase.Implementing {
			t.Fatalf("a start of %s = %+v, want only the implementer's starts of implementing", spParent, start)
		}
		counts[start.PlanTask]++
	}
	return counts
}

// owSlots is how many of the cap's slots spParent holds.
func owSlots(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	held := 0
	for _, slot := range slots(t, pool) {
		if slot.Issue == spParent {
			held++
		}
	}
	return held
}

// owSameWait says whether got is want, the same wait of the same owner on the same start, with the
// same task text, reason and moment.
func owSameWait(got *record.ChildrenWait, want record.ChildrenWait) bool {
	return got != nil && got.Owner == want.Owner && got.Start == want.Start && got.Task == want.Task && got.Reason == want.Reason &&
		got.Since.Equal(want.Since)
}

// owTask is task of spParent's plan at generation 1, which the test fails without.
func owTask(t *testing.T, pool *pgxpool.Pool, task string) record.PlanTask {
	t.Helper()
	row, ok := storedPlanAt(t, pool, spParent, 1).TaskOf(task)
	if !ok {
		t.Fatalf("the plan of %s holds no task %s", spParent, task)
	}
	return row
}

// owJoinsEnd ends the join of each of tasks whose step waits for one, as the executor of its
// task_branch row ends it (intake.TaskJoined): on the task's stored branch, needs and attempt, with
// no conflict, at the task's own head, head-<task>, of no inputs, since none of these tasks needs
// another. A task that started on the issue's own branch waits for no join and is passed over.
func owJoinsEnd(t *testing.T, pool *pgxpool.Pool, admission *Admission, tasks ...string) {
	t.Helper()
	for _, id := range tasks {
		task := owTask(t, pool, id)
		if task.StepWait != record.StepWaitJoin {
			continue
		}
		fact := intake.TaskJoined{Issue: spParent, Generation: 1, Task: id, Branch: task.BranchOf(spParent), Needs: task.Needs,
			Attempt: task.JoinAttempt, Head: "head-" + id, SourceHeads: map[string]string{}, Inputs: map[string]string{}}
		result, err := applyRankedFact(t, context.Background(), pool, "outbox", "join-"+id, fact, admission.engine, admission)
		if err != nil || result.Refusal != nil || result.Unspent || result.Duplicate {
			t.Fatalf("end the join of task %s of %s = %+v (%v), want it taken", id, spParent, result, err)
		}
	}
}

// owKept is how many of the cap's slots rule gives spParent standing in at, on its record as the
// store reads it now: one where the rule keeps a slot there (record.SlotRule.KeepsSlotAt), none
// where it keeps none.
func owKept(t *testing.T, pool *pgxpool.Pool, rule record.SlotRule, at phase.Phase) int {
	t.Helper()
	if rule.KeepsSlotAt(issue(t, pool, spParent), at) {
		return 1
	}
	return 0
}

// owAdmitted is the state the subcases of
// TestAnUnrelatedTaskKeepsAdmissionWhileItsSiblingWaitsForChildren go on from, on a pool of its own
// and an admission whose engine runs rule (owAdmission): spParent waiting on its open child, holding
// the start of a's implementing (owSeedWaiting), and its architect's version 2 taken (owAddedTasks),
// with the joins of b and c ended (owJoinsEnd).
// Its post-setup observations (aggregate and wait, starts, slots) each run as their own subtest,
// so a failure of one leaves the others reached and reported.
// It answers the pool, the admission and a's wait as seeded.
func owAdmitted(t *testing.T, rule record.SlotRule) (*pgxpool.Pool, *Admission, record.ChildrenWait) {
	t.Helper()
	pool := migratedPool(t)
	admission := owAdmission(t, rule)
	wait := owSeedWaiting(t, pool)

	applyOwnersCall(t, pool, admission, "version-2", owAddedTasks(t))
	// b and c each start on a branch of their own, so each waits for its join, which the
	// outbox's task_branch row ends before the step's start goes out.
	owJoinsEnd(t, pool, admission, "b", "c")

	t.Run("admitted-aggregate", func(t *testing.T) {
		got := issue(t, pool, spParent)
		if got.Phase != phase.Implementing || !owSameWait(got.ChildrenWait, wait) {
			t.Fatalf("%s after version 2 = phase %s holding %+v, want implementing, where b and c put it, a's wait unchanged: %+v",
				spParent, got.Phase, got.ChildrenWait, wait)
		}
	})
	t.Run("admitted-starts", func(t *testing.T) {
		if starts := owStarts(t, pool); starts["a"] != 0 || starts["b"] != 1 || starts["c"] != 1 {
			t.Fatalf("the implementer's starts of each task of %s = %v, want one of b and one of c, and none of a, whose start the wait holds",
				spParent, starts)
		}
	})
	t.Run("admitted-slots", func(t *testing.T) {
		if held, want := owSlots(t, pool), owKept(t, pool, rule, phase.Implementing); held != want {
			t.Fatalf("the slots %s holds in implementing under %q = %d, want %d, the rule's, counted once", spParent, rule.Name, held, want)
		}
	})
	return pool, admission, wait
}

// A task its issue's wait on open Dispatch children does not hold keeps admission while the task the
// wait holds waits. spParent, a released parent of one task,
// waits in awaiting_children with no slot on its open child, holding the start of its task a's
// implementing, a the wait's owner (owSeedWaiting). Its architect's version 2 adds b and c, each
// running at implementing on an agent of its own, the phase of a's held start among them: each
// starts once through the admission pass, the issue stands in implementing, where they put it, and
// holds the one slot the slot rule gives an issue there, counted once, while a's wait stands
// unchanged and a starts nothing (owAdmitted).
//
//   - sibling-completion: c's implementer completes c, a free task, as the completion route
//     applies a completion (the pull request open on c's branch at the completion's commit, then
//     the completion of c's one step under the claim and the entry of its run). c ends at its step,
//     and the wait and its owner stand as they stood, b still at work and the issue where b puts
//     it. c's end would change what the next two subcases read, so it runs on a pool of its own.
//   - sibling-leave: the owner's stop of c, a free task, leaves the wait and its owner as they
//     stand, b still at work and the issue where b puts it.
//   - last-free-task-ends: the stop of b, the last free task, leaves a unfinished, still the wait's
//     owner, and the issue back in awaiting_children, never done, verifying or admitted, holding
//     the slot the rule gives an issue there: none under record.MainRule.
//
// Each runs under record.MainRule and under the existing rule with awaiting_children's keep of a
// slot flipped (flippingSlotIn), so the slot each standing holds is the rule's.
//
// The faults it catches: the whole issue classified as slotless awaiting_children while its free
// tasks need admission; the owner's wait cleared on a free sibling's leave or completion; and the
// owned waiter ignored when the last free task ends.
func TestAnUnrelatedTaskKeepsAdmissionWhileItsSiblingWaitsForChildren(t *testing.T) {
	t.Parallel()
	for _, rule := range []record.SlotRule{record.MainRule, flippingSlotIn(phase.AwaitingChildren)} {
		t.Run(rule.Name, func(t *testing.T) {
			t.Parallel()
			pool, admission, wait := owAdmitted(t, rule)
			keeps := func(at phase.Phase) int { return owKept(t, pool, rule, at) }

			t.Run("later-independent-task", func(t *testing.T) {
				pool, admission, wait := owAdmitted(t, rule)
				applyOwnersCall(t, pool, admission, "version-3", intake.PlanGiven{Issue: spParent, Generation: 1,
					GivenBy: architectClaim(t, spParent), Plan: plan.Plan{ArtifactID: owArtifact, Version: 3,
						Tasks: []plan.Task{
							{ID: "a", Text: "Do a.", Steps: []plan.Step{{Role: "implementer"}, {Role: "reviewer"}}},
							{ID: "b", Text: "Do b.", Steps: []plan.Step{{Role: "implementer", Key: "b"}}},
							{ID: "c", Text: "Do c.", Steps: []plan.Step{{Role: "implementer", Key: "c"}}},
							{ID: "d", Text: "Do d.", Steps: []plan.Step{{Role: "implementer", Key: "d"}}},
							{ID: "z", Text: "Do z.", Needs: []string{"a", "b", "c", "d"}, Steps: []plan.Step{{Role: "tester"}}},
						}}})
				owJoinsEnd(t, pool, admission, "d")

				t.Run("running-place", func(t *testing.T) {
					if d := owTask(t, pool, "d"); d.State != record.TaskRunning ||
						d.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) ||
						d.StepWait != record.StepWaitNone || d.StepWaitSince != nil {
						t.Fatalf("task d of %s after its join = %+v, want it running at step 1 with no step wait", spParent, d)
					}
				})
				t.Run("queued-starts", func(t *testing.T) {
					if starts := owStarts(t, pool); starts["a"] != 0 || starts["b"] != 1 || starts["c"] != 1 || starts["d"] != 1 {
						t.Fatalf("the implementer's starts of each task of %s after version 3 = %v, want a0/b1/c1/d1", spParent, starts)
					}
				})
				var request record.SuperviseRequest
				for _, start := range workerStartsOf(t, pool, spParent) {
					if start.PlanTask == "d" {
						request = start
					}
				}
				t.Run("implementing-request", func(t *testing.T) {
					if request.PlanTask != "d" || request.Role != claim.RoleImplementer ||
						request.Phase != phase.Implementing || !request.NeedsSlot {
						t.Fatalf("task d's start of %s = %+v, want its own implementer's implementing request marked NeedsSlot", spParent, request)
					}
				})
				t.Run("owned-wait", func(t *testing.T) {
					if got := issue(t, pool, spParent); !owSameWait(got.ChildrenWait, wait) {
						t.Fatalf("%s after version 3 holds %+v, want a's unchanged owned wait: %+v", spParent, got.ChildrenWait, wait)
					}
					if a := owTask(t, pool, "a"); a.State != record.TaskRunning || a.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
						t.Fatalf("task a of %s after version 3 = %+v, want it running at its held step 1", spParent, a)
					}
				})
				t.Run("aggregate", func(t *testing.T) {
					if got := issue(t, pool, spParent); got.Phase != phase.Implementing {
						t.Fatalf("%s after version 3 = phase %s, want implementing, where b, c and d put it", spParent, got.Phase)
					}
				})
				t.Run("slots", func(t *testing.T) {
					if held, want := owSlots(t, pool), owKept(t, pool, rule, phase.Implementing); held != want {
						t.Fatalf("the slots %s holds after version 3 under %q = %d, want %d, the rule's in implementing", spParent, rule.Name, held, want)
					}
				})
				var startID int64
				for _, start := range convergeStarts(t, pool, spParent) {
					if start.role == request.Role && start.task == request.Task && start.entry == request.Entry {
						startID = start.id
					}
				}
				t.Run("start-due", func(t *testing.T) {
					if startID == 0 || !keptDue(t, pool, spParent, startID) {
						t.Fatalf("task d's implementing start row %d of %s is not due", startID, spParent)
					}
				})
				t.Run("start-claimable", func(t *testing.T) {
					keptClaimsStartOf(t, pool, startID, claim.RoleImplementer, phase.Implementing)
				})
			})

			t.Run("sibling-completion", func(t *testing.T) {
				// c's completion ends c, which the two subcases after this one stop and read on the
				// pool they share, so this one goes on from the same state on a pool of its own.
				pool, admission, wait := owAdmitted(t, rule)
				// The open run of c's one step names the claim that works it and the entry its start
				// raised, which the completion route reads from that claim.
				var run record.Run
				inTx(t, pool, func(tx pgx.Tx) {
					open, err := record.NewStore().OpenRuns(t.Context(), tx, []string{spParent})
					if err != nil {
						t.Fatal(err)
					}
					for _, each := range open {
						if each.Ref.Place() == (record.StepPlace{Task: "c", Kind: record.PlaceStep, Place: 1}) {
							run = each
						}
					}
				})
				if run.Claim == "" {
					t.Fatalf("%s holds no open run of task c's step 1", spParent)
				}
				// c's implementer completes as the completion route applies it: the pull request GitHub
				// shows open on c's branch at the completion's commit is recorded first, the opened the
				// route's read stands for (intake.OpenedRead), and then the completion of c's step at
				// that commit, under the claim and the entry of its run.
				const head = "head-c-implemented"
				pwApplied(t, pool, admission, "github", "opened-read-c", intake.PullRequestOpened{Repo: "acme/widgets", Number: 43,
					Branch: owTask(t, pool, "c").BranchOf(spParent), Base: "main", HeadSHA: head, UpdatedAt: fixedNow, ForCompletion: true})
				pwApplied(t, pool, admission, "api", "implemented-c", intake.HandoffComplete{Generation: 1, Issue: spParent,
					Role: claim.RoleImplementer, Claim: run.Claim, Task: "c", Entry: run.Entry.Entry, Summary: "implemented c", Commit: head,
					HandoffRecord: "implement-c", HandoffVersion: 1})

				// c does not merge, so the pass of its one step ends it there: passed where its run's
				// tasks attest, done where they do not (record.TaskState.StepsPassed).
				if c := owTask(t, pool, "c"); !c.State.StepsPassed() || c.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
					t.Fatalf("task c of %s after its implementer's completion = %+v, want it past its one step, at step 1", spParent, c)
				}
				got := issue(t, pool, spParent)
				if got.Phase != phase.Implementing || !owSameWait(got.ChildrenWait, wait) {
					t.Fatalf("%s after c's completion = phase %s holding %+v, want implementing, where b puts it, and a's wait as it stood: %+v",
						spParent, got.Phase, got.ChildrenWait, wait)
				}
				if a := owTask(t, pool, "a"); a.State != record.TaskRunning || a.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
					t.Fatalf("task a of %s after c's completion = %+v, want it running at its held step 1", spParent, a)
				}
				if b := owTask(t, pool, "b"); b.State != record.TaskRunning || b.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
					t.Fatalf("task b of %s after c's completion = %+v, want it still at work at its step 1", spParent, b)
				}
				if starts := owStarts(t, pool); starts["a"] != 0 || starts["b"] != 1 {
					t.Fatalf("the implementer's starts of %s after c's completion = %v, want b's one and none of a, whose start the wait holds",
						spParent, starts)
				}
				if held, want := owSlots(t, pool), owKept(t, pool, rule, phase.Implementing); held != want {
					t.Fatalf("the slots %s holds after c's completion = %d, want %d, the rule's in implementing", spParent, held, want)
				}
			})

			t.Run("sibling-leave", func(t *testing.T) {
				applyOwnersCall(t, pool, admission, "stop-c", intake.TaskStopped{Issue: spParent, Task: "c", By: architectClaim(t, spParent), Generation: 1})

				got := issue(t, pool, spParent)
				if got.Phase != phase.Implementing || !owSameWait(got.ChildrenWait, wait) {
					t.Fatalf("%s after c's stop = phase %s holding %+v, want implementing, where b puts it, and a's wait as it stood: %+v",
						spParent, got.Phase, got.ChildrenWait, wait)
				}
				if c := owTask(t, pool, "c"); c.State != record.TaskStopped {
					t.Fatalf("task c of %s after its stop = %+v, want it stopped", spParent, c)
				}
				if a := owTask(t, pool, "a"); a.State != record.TaskRunning || a.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
					t.Fatalf("task a of %s after c's stop = %+v, want it running at its held step 1", spParent, a)
				}
				// Admission finishes an undelivered start whose task stopped. The stored runs
				// still prove that b and c each started once and a never started.
				if starts := owStarts(t, pool); starts["a"] != 0 || starts["b"] != 1 || starts["c"] != 0 {
					t.Fatalf("the starts still queued after c's stop = %v, want b's alone and none of a or stopped c", starts)
				}
				inTx(t, pool, func(tx pgx.Tx) {
					runs, err := record.NewStore().Runs(t.Context(), tx, []string{spParent})
					if err != nil {
						t.Fatal(err)
					}
					counts := map[string]int64{}
					for _, run := range runs {
						if run.Ref.Generation() == 1 && run.Role == claim.RoleImplementer {
							counts[run.Ref.Task().String()] += run.Ref.Starts()
						}
					}
					if counts["a"] != 0 || counts["b"] != 1 || counts["c"] != 1 {
						t.Fatalf("the recorded implementer starts after c's stop = %v, want b's and c's one each and none of a", counts)
					}
				})
				if held, want := owSlots(t, pool), keeps(phase.Implementing); held != want {
					t.Fatalf("the slots %s holds after c's stop = %d, want %d, the rule's in implementing", spParent, held, want)
				}
			})

			t.Run("last-free-task-ends", func(t *testing.T) {
				applyOwnersCall(t, pool, admission, "stop-b", intake.TaskStopped{Issue: spParent, Task: "b", By: architectClaim(t, spParent), Generation: 1})

				got := issue(t, pool, spParent)
				if got.Phase != phase.AwaitingChildren || !owSameWait(got.ChildrenWait, wait) {
					t.Errorf("%s after its last free task's stop = phase %s holding %+v, want awaiting_children, not done, verifying or admitted, "+
						"its owner a still waiting: %+v", spParent, got.Phase, got.ChildrenWait, wait)
				}
				if a := owTask(t, pool, "a"); a.State != record.TaskRunning || a.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
					t.Fatalf("task a of %s after the last free task's stop = %+v, want it unfinished, running at its held step 1", spParent, a)
				}
				if starts := owStarts(t, pool); starts["a"] != 0 {
					t.Fatalf("the implementer's starts of a after the last free task's stop = %d, want none while its child is open", starts["a"])
				}
				if held, want := owSlots(t, pool), keeps(phase.AwaitingChildren); held != want {
					t.Fatalf("the slots %s holds back in awaiting_children under %q = %d, want %d, the rule's: released under the daemon's own",
						spParent, rule.Name, held, want)
				}
			})
		})
	}
}

// The re-admission of a carried hand-over, admission's own move that opens a generation (readmit),
// clears the wait on open children of the generation it leaves with the wait's owner: no task of the
// new generation, a's namesake among them, takes the wait or its start, task text, reason or moment.
// A child of the root, whose tree lingers after its close, waits in awaiting_children
// on its own open child, holding the start of its one task a's reviewing; the root handed
// it over, and Dispatch's todo of it re-admits it as a root of its own at generation 2, carrying its
// run. Any wait it holds there is one that generation began, of a task of that generation. The
// workflow's moves that open a generation are held in internal/workflow's test of this name.
//
// The fault it catches is a re-admission that keeps the old wait and owner, which the store refuses,
// or names the new generation's task a as its owner.
func TestEveryGenerationAdvanceClearsTheChildWaitOwner(t *testing.T) {
	t.Parallel()
	t.Run("re-admission of a carried hand-over", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		pool := migratedPool(t)
		admission := newAdmission(t, 1, silent())
		engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
			Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil)
		const root, child, grandchild, artifact = "LEGION-208", "LEGION-209", "LEGION-210", "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26"
		until, waited := fixedNow.Add(time.Hour), fixedNow.Add(-2*time.Hour)
		parent := root
		version := record.PlanVersion{Issue: child, Generation: 1, Version: 2, ArtifactID: "artifact-plan-209", Source: record.PlanSourceOwner,
			GivenBy: "legion-legion-legion-208-architect", GivenAt: fixedNow.Add(-3 * time.Hour)}
		task := record.PlanTask{Issue: child, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: child, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: child, Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: "review"},
		}
		inTx(t, pool, func(tx pgx.Tx) {
			records := record.NewStore()
			// The child's plan of one task first, its task moved to the reviewer's step whose start
			// the wait holds, so its seed names task a the owner of its wait.
			if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
				t.Fatalf("seed: %v", err)
			}
			if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, child, 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 2},
				record.TaskRunning); err != nil {
				t.Fatalf("seed: move task a of %s to its reviewer's step: %v", child, err)
			}
			for _, put := range []error{
				seedPut(ctx, tx, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
					Project: testProject, Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
				seedPut(ctx, tx, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
					Project: testProject, Title: child, Parent: &parent, Phase: phase.AwaitingChildren, Generation: 1, Status: "in_progress", Rank: "B",
					LastDispatchSeq: 1, ChildrenWait: &record.ChildrenWait{Start: phase.Reviewing, Task: "Review the widget.", Reason: "a child is open",
						Since: waited}, ChildrenWaitedAt: &waited}),
				records.PutGate(ctx, tx, record.DesignGate{Issue: root, ArtifactID: artifact, LatestVersion: 2, ApprovedVersion: new(2)}),
				records.PutPullRequest(ctx, tx, record.PullRequest{Issue: child, Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-209",
					HeadSHA: "head-42", Generation: 1, State: record.PullRequestOpen}),
				records.PutHandover(ctx, tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
			} {
				if put != nil {
					t.Fatalf("seed: %v", put)
				}
			}
		})
		seedMirrorChild(t, pool, grandchild, "todo", child)
		before := issue(t, pool, child)
		if old := before.ChildrenWait; old == nil || old.Owner.String() != "a" || old.Owner.Generation() != 1 {
			t.Fatalf("the premise: %s holds %+v, want the wait of its task a at generation 1", child, old)
		}

		apply(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
			Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true}, engine)

		got := issue(t, pool, child)
		if got.Tree != child || got.Generation != 2 {
			t.Fatalf("the handed-over child = tree %s at generation %d, want its own tree at generation 2: the fixture must be a carried hand-over",
				got.Tree, got.Generation)
		}
		if wait := got.ChildrenWait; wait != nil && (wait.Owner.Generation() != got.Generation || wait.Since.Equal(waited) ||
			wait.Reason == before.ChildrenWait.Reason) {
			t.Fatalf("%s at generation %d holds %+v, want no wait carried from generation 1 (%+v): its owner and all go with the generation",
				child, got.Generation, wait, before.ChildrenWait)
		}
	})
}
