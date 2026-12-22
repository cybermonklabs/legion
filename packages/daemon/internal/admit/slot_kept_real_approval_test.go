package admit

import (
	"context"
	"fmt"
	"slices"
	"strings"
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
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// reviewedRoot records key as a root of a live tree of its own in reviewing, holding the cap's
// slot index since keptAdmittedAt and waiting on the Dispatch issues waits names, with what a
// review of its round reads: its approved design gate, its pull request #42 open at head-42 and
// mergeable, and its reviewer's round completed on that head. It answers the slot.
func reviewedRoot(t *testing.T, pool *pgxpool.Pool, key string, index int, waits ...string) record.Slot {
	t.Helper()
	slot := slottedRoot(t, pool, key, phase.Reviewing, "needs_review", "B", index, waits...)
	seedGate(t, pool, record.DesignGate{Issue: key, ArtifactID: "spec-" + key, LatestVersion: 1, ApprovedVersion: new(1)})
	pwPullRequest(t, pool, key, record.PullRequestOpen)
	seedStandingEntry(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: roleToken(t, key, claim.RoleReviewer), Summary: pwReviewSummary,
		HandoffCommit: "head-42", HandoffRecord: "review-1", HandoffVersion: 1, CompletedAt: fixedNow.Add(-time.Hour)}, 1, "", fixedNow.Add(-2*time.Hour))
	return slot
}

// approve applies a maintainer's approval of head-42 as the daemon applies a GitHub fact: through
// the mirror of Dispatch's issues, the workflow engine and the admission pass, in one transaction
// (pwApplied). It fails unless the approval moves key from reviewing to accepting.
func approve(t *testing.T, pool *pgxpool.Pool, admission *Admission, key string) {
	t.Helper()
	pwApplied(t, pool, admission, "github", "approval-"+key, pwReview("APPROVED", "the change is right"))
	standsIn(t, pool, key, phase.Accepting, "the approval of the head the reviewer completed its round on moves it to its acceptance")
}

// TestARealApprovalKeepsApprovedWorkMovingUnderTheCap applies GitHub approvals in the same
// transaction as admission. Approved work keeps its row by its phase, or its permit takes back a
// row it gave up for a wait, even under a full ceiling. The approved work's next start can be
// claimed, but no new run takes a slot. An old-head approval moves nothing.
func TestARealApprovalKeepsApprovedWorkMovingUnderTheCap(t *testing.T) {
	t.Parallel()
	t.Run("the approval keeps the slot, and a send-back runs on it before any pass", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 1)
		const reviewed, fresh = "LEGION-200", "LEGION-91"
		kept := reviewedRoot(t, pool, reviewed, 0)
		seedWaiting(t, pool, fresh, "Z")

		tick(t, pool, admission, "pass-in-reviewing")
		assertSlots(t, pool, []record.Slot{kept})
		heldWithNoSlot(t, pool, fresh)

		approve(t, pool, admission, reviewed)
		assertSlots(t, pool, []record.Slot{kept})
		heldWithNoSlot(t, pool, fresh)

		// The engine alone applies the move back, so the reading after it is of the start the
		// transition wrote, before any admission pass could grant the issue a slot.
		by, generation, entry := rootArchitectsRead(t, pool, reviewed)
		accepted(t, pool, "sent-back", intake.BackwardMove{Issue: reviewed, Requester: claim.RoleArchitect,
			To: phase.Implementing, Reason: "the change needs work the acceptance found", By: by, Generation: generation, Entry: entry},
			admission.engine)
		standsIn(t, pool, reviewed, phase.Implementing, "the architect sent the work back to implementing")
		onItsSlot(t, pool, reviewed, claim.RoleImplementer, "the send-back starts the implementer on the slot the issue kept")
		assertSlots(t, pool, []record.Slot{kept})

		tick(t, pool, admission, "pass-after-the-send-back")
		assertSlots(t, pool, []record.Slot{kept})
		onItsSlot(t, pool, reviewed, claim.RoleImplementer, "the pass after the send-back leaves the implementer on the same slot")
		heldWithNoSlot(t, pool, fresh)
	})

	t.Run("the approved run takes back the row it gave up for a wait", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 1)
		const released, prerequisite, fresh = "LEGION-220", "LEGION-920", "LEGION-91"
		reviewedRoot(t, pool, released, 0, prerequisite)
		seedMirror(t, pool, prerequisite, "in_progress")
		seedWaiting(t, pool, fresh, "Z")

		tick(t, pool, admission, "pass-in-reviewing")
		if got := issue(t, pool, released); holdsSlot(t, pool, released) || got.ReleasedForWaitAt == nil {
			t.Fatalf("%s on slots %#v carries the release mark %v, want its slot given back for its wait on %s",
				released, slots(t, pool), got.ReleasedForWaitAt, prerequisite)
		}
		if !holdsSlot(t, pool, fresh) {
			t.Fatalf("slots = %#v, want the slot the wait gave back on the new run at the head of the line", slots(t, pool))
		}
		holders := slots(t, pool)
		const waiting = "LEGION-92"
		seedWaiting(t, pool, waiting, "A")

		approve(t, pool, admission, released)
		keptAdmittedNow(t, pool, released)
		restored := slots(t, pool)
		if len(restored) != 2 {
			t.Fatalf("slots after approval = %+v, want the new run's and the approved run's above the ceiling of one", restored)
		}
		for _, slot := range holders {
			if !slices.ContainsFunc(restored, func(got record.Slot) bool {
				return got.Issue == slot.Issue && got.Index == slot.Index && got.AdmittedAt.Equal(slot.AdmittedAt)
			}) {
				t.Fatalf("slots after approval = %+v, want the competing slot unchanged: %+v", restored, slot)
			}
		}
		heldWithNoSlot(t, pool, waiting)

		signOffForKeptSlot(t, pool, admission, released)
		standsIn(t, pool, released, phase.Retro, "the sign-off starts its retro")
		onItsSlot(t, pool, released, claim.RoleImplementer, "the retro runs on the row the permit took back")
		retro, _ := keptWorkerStart(t, pool, released, claim.RoleImplementer)
		keptClaimsStartOf(t, pool, retro, claim.RoleImplementer, phase.Retro)
		// Any new grant in a later pass would now have a different grant time.
		admission.now = func() time.Time { return fixedNow.Add(time.Minute) }
		tick(t, pool, admission, "pass-after-sign-off")
		assertSlots(t, pool, restored)
		heldWithNoSlot(t, pool, waiting)

		// In implementing the wait would give back the slot again. End it before sending
		// the work back, so the next pass tests the send-back rather than the link rule.
		pwApplied(t, pool, admission, "dispatch", "prerequisite-done", intake.DispatchIssue{
			Key: prerequisite, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "done", Title: prerequisite,
		})
		sendBackKeptWork(t, pool, admission, released, phase.Retro)
		onItsSlot(t, pool, released, claim.RoleImplementer, "the send-back runs on the row the permit took back")
		implementer, _ := keptWorkerStart(t, pool, released, claim.RoleImplementer)
		keptClaimsStartOf(t, pool, implementer, claim.RoleImplementer, phase.Implementing)
		tick(t, pool, admission, "pass-after-send-back")
		assertSlots(t, pool, restored)
		heldWithNoSlot(t, pool, waiting)
	})

	t.Run("approval of an earlier head restores no slot", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 1)
		const reviewed, prerequisite = "LEGION-220", "LEGION-920"
		reviewedRoot(t, pool, reviewed, 0, prerequisite)
		seedMirror(t, pool, prerequisite, "in_progress")
		seedWaiting(t, pool, "LEGION-91", "Z")
		inTx(t, pool, func(tx pgx.Tx) {
			records, ctx := record.NewStore(), t.Context()
			pr, err := records.PullRequestOnBranch(ctx, tx, reviewed, claim.IssueBranch(reviewed))
			if err != nil || pr == nil {
				t.Fatalf("read the pull request of %s: %v", reviewed, err)
			}
			pr.HeadSHA = "head-after-the-review"
			if err := records.PutPullRequest(ctx, tx, *pr); err != nil {
				t.Fatalf("record the pull request's newer head: %v", err)
			}
		})
		tick(t, pool, admission, "release-before-approval")
		heldWithNoSlot(t, pool, reviewed)
		holders := slots(t, pool)

		review := pwReview("APPROVED", "the earlier head is right")
		review.HeadSHA = "head-after-the-review"
		pwApplied(t, pool, admission, "github", "approval-of-earlier-head", review)
		standsIn(t, pool, reviewed, phase.Reviewing, "the reviewer's round and the approval concern an earlier head")
		heldWithNoSlot(t, pool, reviewed)
		assertSlots(t, pool, holders)
	})

	// An owner's plan with no review between the implementer and the acceptance: the run gave its
	// row back for a wait in implementing, and in accepting it waits on nothing (accepting gives no
	// row back for a wait), so its permit takes the row back in the completion's own pass. A
	// review after the acceptance waits on the prerequisite again and gives the row back for it.
	for _, tc := range []struct {
		name  string
		next  phase.Phase
		steps []string
	}{
		{"an owner plan has no review", phase.Retro, []string{"implementer", "acceptance:owner"}},
		{"an owner plan accepts before review", phase.Reviewing, []string{"implementer", "acceptance:owner", "reviewer"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := pwAdmission(t, 1)
			const work, prerequisite, fresh = "LEGION-230", "LEGION-930", "LEGION-91"
			slottedRoot(t, pool, work, phase.Implementing, "in_progress", "B", 0, prerequisite)
			seedGate(t, pool, record.DesignGate{Issue: work, ArtifactID: "spec-" + work, LatestVersion: 1, ApprovedVersion: new(1)})
			pwPullRequest(t, pool, work, record.PullRequestOpen)
			seedKeptSlotPlan(t, pool, work, 1, tc.steps...)
			seedMirror(t, pool, prerequisite, "in_progress")
			seedWaiting(t, pool, fresh, "Z")
			tick(t, pool, admission, "release-in-implementing")
			heldWithNoSlot(t, pool, work)
			if !holdsSlot(t, pool, fresh) {
				t.Fatalf("slots = %+v, want the new run holding the row the wait gave back", slots(t, pool))
			}

			// The completion comes from the claim that runs the step, the only one the step-worker
			// fence takes (intake.StepWorkerFence).
			accepted(t, pool, "implementation-complete", intake.HandoffComplete{Issue: work, Role: claim.RoleImplementer,
				Generation: 1, Claim: roleToken(t, work, claim.RoleImplementer), Commit: "head-42", Summary: "implemented",
				HandoffRecord: "implement-1", HandoffVersion: 1}, admission.engine, admission)
			standsIn(t, pool, work, phase.Accepting, "the implementer handed work to its owner, not a reviewer")
			if !holdsSlot(t, pool, work) || !holdsSlot(t, pool, fresh) {
				t.Fatalf("slots = %+v, want the new run's row and the row %s's permit took back in accepting", slots(t, pool), work)
			}

			signOffForKeptSlot(t, pool, admission, work)
			standsIn(t, pool, work, tc.next, "the owner signed off without a reviewer approval")
			role := recordtest.LineRole(tc.next)
			id, marked := keptWorkerStart(t, pool, work, role)
			if tc.next == phase.Reviewing {
				if holdsSlot(t, pool, work) || !marked || keptDue(t, pool, work, id) {
					t.Fatalf("the review start %d is marked %t on slots %+v, want it marked and not due: the review waits on %s again",
						id, marked, slots(t, pool), prerequisite)
				}
				if _, claimed := keptClaim(t, pool, id); claimed {
					t.Fatalf("the review start %d was claimed while its run waits on %s", id, prerequisite)
				}
			} else {
				onItsSlot(t, pool, work, role, "the retro runs on the row the permit took back")
				if _, claimed := keptClaim(t, pool, id); !claimed {
					t.Fatalf("the retro start %d could not be claimed on its row", id)
				}
			}
		})
	}
}

// seedKeptSlotPlan replaces the seeded default plan with the owner's task a at the named step.
func seedKeptSlotPlan(t *testing.T, pool *pgxpool.Pool, key string, position int, words ...string) {
	t.Helper()
	version, tasks, _ := ownersPlanRows(t, key, key, 1, record.PlanTask{State: record.TaskWaiting})
	roles := plan.BuiltinRoles()
	steps := make([]record.PlanStep, 0, len(words))
	for i, word := range words {
		role, agent, _ := strings.Cut(word, ":")
		steps = append(steps, record.PlanStep{Issue: key, Generation: version.Generation, Task: tasks[0].Task,
			Position: i + 1, Role: role, Type: roles[role].Type, AgentKey: agent})
	}
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := t.Context(), record.NewStore()
		at := record.PhaseAt(record.Line(steps, true), record.TaskPlace{Kind: record.PlaceStep, Position: position}, record.TaskRunning)
		if err := replaceSeededPlan(ctx, tx, records, key, version, tasks, steps, at); err != nil {
			t.Fatalf("place %s on its owner's plan: %v", key, err)
		}
		if at == phase.Reviewing {
			if _, err := recordtest.SeedEntry(ctx, tx, records, key, claim.RoleReviewer, record.RunEntry{Entry: 1}, fixedNow.Add(-2*time.Hour)); err != nil {
				t.Fatalf("seed task a's review entry: %v", err)
			}
			row := record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: roleToken(t, key, claim.RoleReviewer),
				StepTask: "a", StepPlace: position, Summary: pwReviewSummary, HandoffCommit: "head-42",
				HandoffRecord: "review-1", HandoffVersion: 1, CompletedAt: fixedNow.Add(-time.Hour)}
			if err := records.PutPhase(ctx, tx, row); err != nil {
				t.Fatalf("seed task a's completed review: %v", err)
			}
		}
	})
}

// signOffForKeptSlot applies the owner's sign-off with the generation and step its route reads.
func signOffForKeptSlot(t *testing.T, pool *pgxpool.Pool, admission *Admission, key string) {
	t.Helper()
	by, generation, entry := rootArchitectsRead(t, pool, key)
	accepted(t, pool, "sign-off-"+key, intake.SignOff{Issue: key, By: by, Generation: generation, Entry: entry},
		admission.engine, admission)
}

// The stored approval still serves rollback readers. Exercise its invalidation at committed
// workflow boundaries, independently of the permit-based capacity rule.
func TestTaskTransitionsClearOnlyObsoleteApprovalBindings(t *testing.T) {
	t.Parallel()
	const work = pathsChild
	setup := func(t *testing.T, withPlan, member bool) (*pgxpool.Pool, *Admission, record.SlotBinding) {
		t.Helper()
		pool, admission := migratedPool(t), pwAdmission(t, 1)
		reviewedRoot(t, pool, work, 0)
		if member {
			slotlessRoot(t, pool, pathsRoot, phase.Implementing, "in_progress", "A")
			child := issue(t, pool, work)
			child.Tree, child.Parent = pathsRoot, new(pathsRoot)
			putIssue(t, pool, child)
			seedMirrorChild(t, pool, work, "needs_review", pathsRoot)
		}
		if withPlan {
			seedKeptSlotPlan(t, pool, work, 2, "implementer", "reviewer", "acceptance:owner")
		}
		competing(t, pool, "LEGION-300")
		approve(t, pool, admission, work)
		binding := issue(t, pool, work).LiveSlotBinding()
		if binding == nil || binding.PullRequest != 42 || binding.Head != "head-42" {
			t.Fatalf("real effective approval wrote binding %+v", binding)
		}
		return pool, admission, *binding
	}
	assertBinding := func(t *testing.T, pool *pgxpool.Pool, key string, want *record.SlotBinding) {
		t.Helper()
		got := issue(t, pool, key).SlotBinding
		if want == nil {
			if got != nil {
				t.Fatalf("%s retained persisted approval %+v", key, got)
			}
		} else if got == nil || *got != *want {
			t.Fatalf("%s has persisted approval %+v, want unchanged %+v", key, got, want)
		}
	}
	status := func(key, to string, seq int64) intake.DispatchIssue {
		return intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: seq,
			Type: "issue.updated", Status: to, Title: key, Rank: "B", HandedOver: true}
	}
	t.Run("replacement pull request", func(t *testing.T) {
		pool, admission, _ := setup(t, false, false)
		signOffForKeptSlot(t, pool, admission, work)
		start, marked := keptWorkerStart(t, pool, work, claim.RoleImplementer)
		if !marked || !keptDue(t, pool, work, start) {
			t.Fatalf("retro start %d before replacement = marked %t or not due", start, marked)
		}
		pwApplied(t, pool, admission, "github", "replacement", intake.PullRequestOpened{Repo: "acme/widgets", Number: 43,
			Branch: claim.IssueBranch(work), Base: "main", HeadSHA: "head-43", UpdatedAt: fixedNow.Add(time.Minute)})
		standsIn(t, pool, work, phase.Retro, "replacement records a PR without moving the task")
		assertBinding(t, pool, work, nil)
		if after, marked := keptWorkerStart(t, pool, work, claim.RoleImplementer); after != start || !marked || !keptDue(t, pool, work, after) {
			t.Fatalf("replacement changed the pending retro: start %d marked %t, want %d on its existing slot", after, marked, start)
		}
		assertRowHolders(t, pool, work)
	})
	for _, change := range []string{"restart", "steps", "replacement"} {
		t.Run(change, func(t *testing.T) {
			pool, admission, binding := setup(t, true, false)
			pwApplied(t, pool, admission, "api", "stop", intake.TaskStopped{
				Issue: work, Task: "a", By: architectClaim(t, work), Generation: 1})
			if got := issue(t, pool, work); !record.HeldFor(got, record.HoldTaskStopped) {
				t.Fatalf("task did not stop: %+v", got.Hold)
			}
			assertBinding(t, pool, work, &binding)
			if change == "restart" {
				pwApplied(t, pool, admission, "dispatch", "restart", status(work, "todo", 2))
			} else {
				var deletion *bindingAtTaskRemoval
				task := "a"
				if change == "replacement" {
					task = "b"
					deletion = &bindingAtTaskRemoval{Store: record.NewStore(), key: work, task: "a"}
					admission.engine = workflow.New(deletion, workflow.Config{Project: testProject, Repositories: testRepositories,
						Steps: config.DesignGateRootIssues.Steps(), Clock: func() time.Time { return fixedNow }}, silent(), workflowtest.Core)
				}
				applyOwnersCall(t, pool, admission, "new-plan", intake.PlanGiven{Issue: work, Generation: 1,
					GivenBy: architectClaim(t, work), Plan: plan.Plan{ArtifactID: pathsArtifact, Version: 2,
						Tasks: []plan.Task{{ID: task, Text: "Build the replacement widget.", Steps: []plan.Step{{Role: "implementer"}, {Role: "tester"}}}}}})
				if got := taskOf(t, pool, work); got.Task != task || got.PlanVersion != 2 || got.Place.Position != 1 {
					t.Fatalf("new plan left task %+v", got)
				}
				if change == "replacement" {
					if !deletion.removed {
						t.Fatal("the plan replacement did not exercise the deletion of task a")
					}
					var old int
					if err := pool.QueryRow(t.Context(), "select count(*) from plan_tasks where issue = $1 and task = 'a'", work).Scan(&old); err != nil || old != 0 {
						t.Fatalf("removed task a still has %d rows: %v", old, err)
					}
				}
			}
			standsIn(t, pool, work, phase.Implementing, "new attempt starts at its first step")
			assertBinding(t, pool, work, nil)
		})
	}
	t.Run("tree generation resets unchanged members too", func(t *testing.T) {
		pool, admission, binding := setup(t, false, true)
		pwApplied(t, pool, admission, "dispatch", "park-tree", status(pathsRoot, "backlog", 2))
		assertBinding(t, pool, work, &binding)
		generation := issue(t, pool, work).Generation
		pwApplied(t, pool, admission, "dispatch", "rerun-tree", status(pathsRoot, "todo", 3))
		if got := issue(t, pool, work); got.Generation != generation {
			t.Fatalf("member generation changed from %d to %d before its readmission", generation, got.Generation)
		}
		assertBinding(t, pool, work, nil)
	})
	t.Run("workflow leave and rerun", func(t *testing.T) {
		pool, admission, _ := setup(t, false, false)
		pwApplied(t, pool, admission, "dispatch", "leave", status(work, "backlog", 2))
		standsIn(t, pool, work, phase.Done, "root left the workflow")
		assertBinding(t, pool, work, nil)
		pwApplied(t, pool, admission, "dispatch", "rerun", status(work, "todo", 3))
		if got := issue(t, pool, work); got.Generation != 2 {
			t.Fatalf("rerun generation = %d, want 2", got.Generation)
		}
		assertBinding(t, pool, work, nil)
	})
	for _, lingering := range []bool{false, true} {
		name := "merge in running tree"
		if lingering {
			name = "merge in lingering tree"
		}
		t.Run(name, func(t *testing.T) {
			pool, admission, binding := setup(t, false, true)
			signOffForKeptSlot(t, pool, admission, work)
			runStart(t, pool, work)
			completeKeptRetro(t, pool, admission, work)
			standsIn(t, pool, work, phase.Merging, "retro completed")
			if lingering {
				pwApplied(t, pool, admission, "dispatch", "park-tree", status(pathsRoot, "backlog", 2))
			}
			assertBinding(t, pool, work, &binding)
			pwApplied(t, pool, admission, "github", "merged", intake.PullRequestMerged{
				Repo: "acme/widgets", Number: 42, HeadSHA: "head-42", MergeSHA: "merge-42"})
			standsIn(t, pool, work, phase.Verifying, "merge waits for its checks")
			assertBinding(t, pool, work, nil)
		})
	}
	t.Run("orphan carrying a task retains its approval record", func(t *testing.T) {
		pool, admission, binding := setup(t, false, true)
		signOffForKeptSlot(t, pool, admission, work)
		runStart(t, pool, work)
		pwApplied(t, pool, admission, "dispatch", "close-source-tree", status(pathsRoot, "done", 2))
		pwApplied(t, pool, admission, "timer", "source-linger-ended", intake.LingerExpired{Issue: pathsRoot, Generation: 1})
		handover := status(work, "todo", 2)
		handover.Parent, handover.DaemonActor = pathsRoot, true
		pwApplied(t, pool, admission, "dispatch", "carry-orphan", handover)
		assertCarriedOrphan(t, pool, phase.Retro, nil)
		binding.Tree, binding.Generation = work, 2
		assertBinding(t, pool, work, &binding)
	})
	t.Run("adoption without carrying a task", func(t *testing.T) {
		pool, admission, binding := setup(t, false, true)
		pwApplied(t, pool, admission, "dispatch", "close-tree", status(pathsRoot, "done", 2))
		pwApplied(t, pool, admission, "timer", "linger-ended", intake.LingerExpired{Issue: pathsRoot, Generation: 1})
		child := issue(t, pool, work)
		child.Phase, child.Status, child.DispatchStatus = phase.Admitted, "backlog", "backlog"
		putIssue(t, pool, child)
		assertBinding(t, pool, work, &binding)
		const target = "LEGION-400"
		slotlessRoot(t, pool, target, phase.Accepting, "needs_review", "A")
		pwApplied(t, pool, admission, "api", "adopt", intake.ChildAdoption{Tree: target,
			Children: []intake.AdoptedChild{{Issue: work, Parent: target, Seq: 2}}})
		if got := issue(t, pool, work); got.Tree != target || got.Generation != 2 || got.Phase != phase.Done {
			t.Fatalf("adoption without task left %+v", got)
		}
		assertBinding(t, pool, work, nil)
	})
	t.Run("ordinary send-back retains approval", func(t *testing.T) {
		pool, admission, binding := setup(t, false, false)
		signOffForKeptSlot(t, pool, admission, work)
		runStart(t, pool, work)
		sendBackKeptWork(t, pool, admission, work, phase.Retro)
		standsIn(t, pool, work, phase.Implementing, "send-back restarts implementation without ending the task")
		assertBinding(t, pool, work, &binding)
	})
	t.Run("text-only plan edit retains approval", func(t *testing.T) {
		pool, admission, binding := setup(t, true, false)
		applyOwnersCall(t, pool, admission, "text-edit", intake.PlanGiven{Issue: work, Generation: 1,
			GivenBy: architectClaim(t, work), Plan: plan.Plan{ArtifactID: pathsArtifact, Version: 2,
				Tasks: []plan.Task{{ID: "a", Text: "Reword the same widget task.", Steps: []plan.Step{
					{Role: "implementer"}, {Role: "reviewer"}, {Role: "acceptance", Key: "owner"},
				}}}}})
		standsIn(t, pool, work, phase.Accepting, "text edit keeps the current task")
		if got := taskOf(t, pool, work); got.Task != "a" || got.PlanVersion != 2 {
			t.Fatalf("text edit did not update the same task to version 2: %+v", got)
		}
		assertBinding(t, pool, work, &binding)
	})
	t.Run("clean forward merge retains approval", func(t *testing.T) {
		pool, admission, binding := setup(t, false, false)
		signOffForKeptSlot(t, pool, admission, work)
		inTx(t, pool, func(tx pgx.Tx) {
			records := record.NewStore()
			pr, err := records.PullRequestOnBranch(t.Context(), tx, work, claim.IssueBranch(work))
			if err != nil || pr == nil {
				t.Fatalf("read approved PR: %v", err)
			}
			pr.MergeForward = &record.MergeForward{Head: binding.Head, Base: "main", Role: claim.RoleImplementer}
			if err := records.PutPullRequest(t.Context(), tx, *pr); err != nil {
				t.Fatal(err)
			}
		})
		const head = "head-with-main"
		pwApplied(t, pool, admission, "github", "forward-push", intake.PullRequestSynchronized{Repo: "acme/widgets",
			Number: 42, Branch: claim.IssueBranch(work), Base: "main", Before: binding.Head, HeadSHA: head, UpdatedAt: fixedNow.Add(time.Minute)})
		inTx(t, pool, func(tx pgx.Tx) {
			pr, err := record.NewStore().PullRequestOnBranch(t.Context(), tx, work, claim.IssueBranch(work))
			if err != nil || pr == nil || pr.HeadSHA != head || pr.MergeForward == nil || pr.MergeForward.Landed != head {
				t.Fatalf("forward merge did not record its landing: %+v, %v", pr, err)
			}
		})
		pwApplied(t, pool, admission, "github", "forward-clean", intake.PullRequestMergeability{Repo: "acme/widgets",
			Number: 42, Base: "main", HeadSHA: head, Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
			ReadAt: fixedNow.Add(2 * time.Minute)})
		standsIn(t, pool, work, phase.Retro, "clean forward merge keeps the current task")
		assertBinding(t, pool, work, &binding)
	})
}

// The new task's restart can clear obsolete approval by itself. Read immediately
// after deletion to check that the old task's removal also clears it.
type bindingAtTaskRemoval struct {
	record.Store
	key, task string
	removed   bool
}

func (s *bindingAtTaskRemoval) DeleteTasks(ctx context.Context, tx pgx.Tx, key string, generation uint64, tasks []string) error {
	if err := s.Store.DeleteTasks(ctx, tx, key, generation, tasks); err != nil {
		return err
	}
	if key != s.key || !slices.Contains(tasks, s.task) {
		return nil
	}
	got, err := s.Issue(ctx, tx, key)
	if err != nil {
		return err
	}
	if got == nil || got.SlotBinding != nil {
		return fmt.Errorf("%s did not clear the approval for task %s when it was deleted", key, s.task)
	}
	s.removed = true
	return nil
}
