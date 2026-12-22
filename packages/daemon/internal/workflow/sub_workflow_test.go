package workflow

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const subWorkflowReference = "parts"

func seedContainingPlan(t *testing.T, rig *waitRig, bound bool) {
	t.Helper()
	ctx := t.Context()
	rig.seedRoot(phase.Merging, "retro")
	root := rig.issue(waitRoot)
	seedAt(t, rig.pool, record.Issue{Key: waitChild, Project: root.Project, Tree: waitChild,
		Title: "child", Repo: root.Repo, DefaultBranch: root.DefaultBranch, GitHubRepo: root.GitHubRepo,
		Generation: waitGeneration, Status: "in_progress", Rank: "V"}, phase.Admitted)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		owner, err := claim.NewToken("legion", waitRoot, claim.RoleArchitect)
		if err != nil {
			return err
		}
		const mergeTask = "join"
		version := record.PlanVersion{Issue: waitRoot, Generation: waitGeneration, Version: 2,
			Source: record.PlanSourceOwner, ArtifactID: "plan-parent", GivenBy: owner, GivenAt: rig.now}
		tasks := []record.PlanTask{{Issue: waitRoot, Generation: waitGeneration, Task: mergeTask, PlanVersion: 2, BlockID: "join-block",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceMerge}, Branch: claim.IssueBranch(waitRoot)}}
		if bound {
			tasks[0].Needs = []string{subWorkflowReference}
			tasks = append(tasks, record.PlanTask{Issue: waitRoot, Generation: waitGeneration, Task: subWorkflowReference,
				PlanVersion: 2, BlockID: "parts-block", Owner: "architect", State: record.TaskWaiting})
		}
		steps := []record.PlanStep{{Issue: waitRoot, Generation: waitGeneration, Task: mergeTask, Position: 1,
			Role: string(claim.RoleImplementer), Type: plan.TypeImplementation, Agent: claim.Agent(claim.RoleImplementer)}}
		if err := records.DeletePlan(ctx, tx, waitRoot, waitGeneration); err != nil {
			return err
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if !bound {
			return nil
		}
		return records.PutSubWorkflows(ctx, tx, waitRoot, waitGeneration, []record.SubWorkflow{{Child: waitChild,
			Issue: waitRoot, Generation: waitGeneration, Task: subWorkflowReference, Owner: "architect"}})
	})
}

func TestPassedBoundChildStaysOpenForItsContainingMerge(t *testing.T) {
	t.Parallel()
	for _, partsOnly := range []bool{true, false} {
		name := "ordinary task control"
		if partsOnly {
			name = "bound work awaiting containing merge"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, claim.RoleTester)
			seedContainingPlan(t, rig, partsOnly)
			rig.seedChild(waitChild, phase.Testing, "testing")
			const task = "work"
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				if err := rig.engine.store.DeletePlan(t.Context(), tx, waitChild, waitGeneration); err != nil {
					return err
				}
				version := record.PlanVersion{Issue: waitChild, Generation: waitGeneration, Version: 1,
					Source: record.PlanSourceOwner, ArtifactID: "child-plan", GivenAt: rig.now, PartsOnly: partsOnly}
				rows := []record.PlanTask{{Issue: waitChild, Generation: waitGeneration, Task: task, PlanVersion: 1,
					BlockID: task, State: record.TaskPassed, Place: stepPlace(2)}}
				steps := []record.PlanStep{
					{Issue: waitChild, Generation: waitGeneration, Task: task, Position: 1, Role: "implementer", Agent: "implementer"},
					{Issue: waitChild, Generation: waitGeneration, Task: task, Position: 2, Role: "tester", Agent: "tester"},
				}
				if err := rig.engine.store.PutPlan(t.Context(), tx, version, rows, steps); err != nil {
					return err
				}
				return rig.engine.store.SetPassedHead(t.Context(), tx, waitChild, waitGeneration, task, headTwo)
			})
			child := rig.issue(waitChild)
			factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
				stored, err := rig.engine.store.Plan(ctx, tx, waitChild, waitGeneration)
				if err != nil {
					return err
				}
				if stored == nil || len(stored.Tasks) != 1 || stored.Tasks[0].State != record.TaskPassed {
					t.Fatalf("expected a single passed task before projecting child standing: %+v", stored)
				}
				return rig.engine.PutTaskStanding(ctx, tx, child, task)
			})
			child = rig.issue(waitChild)
			closes := rig.statusWrites(waitChild, "done")
			if partsOnly {
				writes := statusWrites(t, rig.pool, waitChild)
				if !record.InWorkflow(child) || child.Phase != phase.AwaitingInclusion || child.Status != "testing" || len(writes) != 0 {
					t.Fatalf("passed child before any containing merge: phase %s, status %s, writes %+v; want awaiting inclusion with its existing open Dispatch status", child.Phase, child.Status, writes)
				}
			} else if child.Phase != phase.Done || closes != 1 {
				t.Fatalf("ordinary passed child: phase %s, %d close writes; want done and one write", child.Phase, closes)
			}
		})
	}
}

// Without recording the parent merge before the child reports, an otherwise valid later report
// cannot prove inclusion. The same merge with no binding must not reserve an inclusion for the child.
func TestContainingMergeIsRecordedBeforeTheBoundChildReports(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		bound bool
		want  int
	}{{"unbound control", false, 0}, {"bound without a report", true, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			seedContainingPlan(t, rig, tc.bound)
			rig.mergeRoot()
			if got := rig.issue(waitRoot).Merge.SHA; got != waitRootMerge {
				t.Fatalf("parent merge = %s, want %s", got, waitRootMerge)
			}
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				merges, err := record.NewStore().SubWorkflowMerges(t.Context(), tx, waitChild)
				if err != nil {
					return err
				}
				if len(merges) != tc.want {
					t.Fatalf("containing merges = %+v, want %d", merges, tc.want)
				}
				if tc.bound {
					m := merges[0]
					if m.MergeCommit != waitRootMerge || m.Head != headOne || m.Number != waitRootNumber || m.Repo != waitRepo || len(m.RequiredHeads) != 0 {
						t.Fatalf("pending inclusion = %+v, want the parent pull request's merge and final head without any accepted child heads", m)
					}
				}
				return nil
			})
		})
	}
}

func TestTheParentsFinalMergeWaitsForASeparatelyMergingBoundChildInVerifying(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	seedContainingPlan(t, rig, true)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		// Both tasks merge by default because there is no dependency between them.
		if _, err := tx.Exec(ctx, `update plan_tasks set needs = '{}' where issue = $1 and generation = $2 and task = 'join'`,
			waitRoot, waitGeneration); err != nil {
			return err
		}
		return records.MarkSubWorkflowStarted(ctx, tx, waitChild)
	})
	rig.mergeRoot()
	root := rig.issue(waitRoot)
	if root.Phase != phase.Verifying || root.Merge.SHA != waitRootMerge {
		t.Fatalf("parent stands %s at merge %q, want verifying at its own merge while the child works", root.Phase, root.Merge.SHA)
	}
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("verified", waitRootMerge)))
	if root := rig.issue(waitRoot); root.Phase != phase.Verifying || rig.statusWrites(waitRoot, "done") != 0 {
		t.Fatalf("parent stands %s, want its close to wait for the bound child's independent merge and verification", root.Phase)
	}
}

// The parent waits on its binding even when Dispatch lists no open hierarchical child. A done
// child with a report of a superseded plan must still hold the close; the current report releases it.
func TestParentCloseWaitNamesSeparatelyRunningBoundChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		bound           bool
		reportedVersion int
		wantWait        bool
	}{
		{name: "unbound control"},
		{name: "bound child still running", bound: true, wantWait: true},
		{name: "done child with a current report", bound: true, reportedVersion: 2},
		{name: "done child with a stale report", bound: true, reportedVersion: 1, wantWait: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			seedContainingPlan(t, rig, tc.bound)
			if tc.reportedVersion != 0 {
				seedStepsPlan(t, rig.pool, waitChild, waitGeneration, "tester")
				rig.standIn(waitChild, phase.Done, "done")
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					ctx, records := t.Context(), record.NewStore()
					if err := records.MarkSubWorkflowStarted(ctx, tx, waitChild); err != nil {
						return err
					}
					changed, err := records.PutSubWorkflowReport(ctx, tx, waitChild, waitGeneration, tc.reportedVersion,
						map[string]string{waitRepo: headTwo}, nil, nil)
					if err == nil && !changed {
						t.Fatal("fixture did not record the child's report")
					}
					return err
				})
			}
			rig.mergeRoot()
			rig.read(waitRoot, answerOf(waitRoot, nil, passing("verified", waitRootMerge)))
			root := rig.issue(waitRoot)
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				view, err := rig.engine.closeWaitFrom(t.Context(), tx, root, waitMergedAt)
				if err != nil {
					return err
				}
				if named := slices.Contains(view.wait.Beneath, waitChild); named != tc.wantWait || view.wait.Done() == tc.wantWait {
					t.Fatalf("parent close wait = %+v, want hold on %s: %t", view.wait, waitChild, tc.wantWait)
				}
				return nil
			})
		})
	}
}

// The same view reads passing checks while its declaring task is still running, then reads failing
// checks once that task is done. Neither is sufficient to close it, and no view starts a checker.
func TestInlineViewClosesOnlyOnceItsTaskAndChecksPass(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Merging, "retro")
	ctx := t.Context()
	const task = "group"
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.DeletePlan(ctx, tx, waitRoot, waitGeneration); err != nil {
			return err
		}
		owner, err := claim.NewToken("legion", waitRoot, claim.RoleArchitect)
		if err != nil {
			return err
		}
		version := record.PlanVersion{Issue: waitRoot, Generation: waitGeneration, Version: 2,
			Source: record.PlanSourceOwner, ArtifactID: "plan-parent", GivenBy: owner, GivenAt: rig.now}
		tasks := []record.PlanTask{{Issue: waitRoot, Generation: waitGeneration, Task: task, PlanVersion: 2,
			BlockID: "group-block", Owner: "architect", State: record.TaskRunning, Place: stepPlace(1)}}
		steps := []record.PlanStep{{Issue: waitRoot, Generation: waitGeneration, Task: task, Position: 1,
			Role: string(claim.RoleSubOwner), Agent: claim.Agent(claim.RoleSubOwner)}}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		return nil
	})
	receipt := intake.SubWorkflowBound{Issue: waitRoot, Generation: waitGeneration, Task: task, BlockID: "group-block", Child: waitChild, Revision: 1, View: true}
	rig.fact(receipt)
	rig.fact(receipt)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		view, ok, err := record.NewStore().SubWorkflowOf(ctx, tx, waitChild)
		if err == nil && (!ok || !view.View || view.Revision != 1 || view.Task != task) {
			t.Fatalf("replayed view receipt = %+v, want the original binding at revision 1", view)
		}
		return err
	})
	read := func(answer record.CheckReadAnswer) {
		rig.fact(intake.CloseChecksRead{Issue: waitChild, Generation: waitGeneration, ReadAt: rig.now.Add(1),
			Answer: &answer, ViewStatus: "triage"})
	}
	read(answerOf(waitChild, nil))
	if got := rig.statusWrites(waitChild, "done"); got != 0 {
		t.Fatalf("done writes while the group's step runs = %d, want 0", got)
	}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, waitRoot, waitGeneration, task), stepPlace(1), record.TaskDone)
	})
	read(answerOf(waitChild, nil, dispatch.CheckBlock{BlockID: "pending",
		When: dispatch.CheckBeforeMerge, PassStands: dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult}}))
	if got := rig.statusWrites(waitChild, "done"); got != 0 {
		t.Fatalf("done writes while a view check is pending = %d, want 0", got)
	}
	passed := answerOf(waitChild, nil, dispatch.CheckBlock{BlockID: "pending",
		When: dispatch.CheckBeforeMerge, PassStands: dispatch.PassStands{Answer: dispatch.PassStandsYes}})
	read(passed)
	read(passed)
	if got := rig.statusWrites(waitChild, "done"); got != 1 {
		t.Fatalf("done writes after the view's work and checks pass = %d, want 1", got)
	}
	if err := rig.pool.QueryRow(ctx, `select key from issues where key = $1`, waitChild).Scan(new(string)); err != pgx.ErrNoRows {
		t.Fatalf("view has its own workflow record or read failed: %v", err)
	}
}

// Taking a merge stores the declaring task done even though the issue still verifies.
// The merge must ask for the view's checks against the new task state, not the old one.
func TestTakingAnInlineGroupsMergeQueuesItsViewChecks(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	ctx := t.Context()
	const taskID, blockID = "group", "group-block"
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.DeletePlan(ctx, tx, waitRoot, waitGeneration); err != nil {
			return err
		}
		owner, err := claim.NewToken("legion", waitRoot, claim.RoleArchitect)
		if err != nil {
			return err
		}
		version := record.PlanVersion{Issue: waitRoot, Generation: waitGeneration, Version: 2, Source: record.PlanSourceOwner,
			ArtifactID: "plan-parent", GivenBy: owner, GivenAt: rig.now}
		task := record.PlanTask{Issue: waitRoot, Generation: waitGeneration, Task: taskID, BlockID: blockID, PlanVersion: 2,
			Owner: "architect", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceMerge}, Branch: claim.IssueBranch(waitRoot)}
		step := record.PlanStep{Issue: waitRoot, Generation: waitGeneration, Task: taskID, Position: 1,
			Role: string(claim.RoleSubOwner), Agent: claim.Agent(claim.RoleSubOwner)}
		part := record.PlanTask{Issue: waitRoot, Generation: waitGeneration, Task: "part", BlockID: "part-block", PlanVersion: 2,
			PartOf: taskID, State: record.TaskDone, Place: stepPlace(1)}
		partStep := record.PlanStep{Issue: waitRoot, Generation: waitGeneration, Task: part.Task, Position: 1,
			Role: string(claim.RoleImplementer), Type: plan.TypeImplementation, Agent: claim.Agent(claim.RoleImplementer)}
		return records.PutPlan(ctx, tx, version, []record.PlanTask{task, part}, []record.PlanStep{step, partStep})
	})
	rig.fact(intake.SubWorkflowBound{Issue: waitRoot, Generation: waitGeneration, Task: taskID, BlockID: blockID,
		Child: waitChild, Revision: 1, View: true})
	const closeRead = string(record.OutboxKindCloseRead)
	if got := rig.rows(waitChild, closeRead); got != 0 {
		t.Fatalf("view check reads before the merge = %d, want none", got)
	}
	rig.mergeRoot()
	rig.stands(waitRoot, phase.Verifying, "testing")
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		stored, err := record.NewStore().Plan(ctx, tx, waitRoot, waitGeneration)
		if err != nil {
			return err
		}
		task, found := stored.TaskOf(taskID)
		if !found || task.State != record.TaskDone {
			t.Fatalf("declaring task after the merge = %+v, want a recorded done task", task)
		}
		return nil
	})
	if got := rig.rows(waitChild, closeRead); got != 1 {
		t.Fatalf("view check reads after the merge moved its task to done = %d, want one", got)
	}
}

// A report pinned only to a head would survive a return at that same head. A containing merge
// accepted from that old report would give the child's verification the wrong attempt.
func TestContainingMergeUsesOnlyTheCurrentBoundChildReport(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	seedContainingPlan(t, rig, true)
	rig.mergeRoot()
	ctx := t.Context()
	const part = "api"
	owner, err := claim.NewToken("legion", waitChild, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := claim.NewToken("legion", waitChild, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.DeletePlan(ctx, tx, waitChild, waitGeneration); err != nil {
			return err
		}
		err := records.PutPlan(ctx, tx, record.PlanVersion{Issue: waitChild, Generation: waitGeneration, Version: 2,
			Source: record.PlanSourceOwner, ArtifactID: "plan-child", GivenBy: owner, GivenAt: rig.now, PartsOnly: true},
			[]record.PlanTask{{Issue: waitChild, Generation: waitGeneration, Task: part, PlanVersion: 2, BlockID: "api-block",
				State: record.TaskRunning, Place: stepPlace(1)}},
			[]record.PlanStep{{Issue: waitChild, Generation: waitGeneration, Task: part, Position: 1,
				Role: string(claim.RoleTester), Type: plan.TypeTesting, Agent: claim.Agent(claim.RoleTester)}})
		if err != nil {
			return err
		}
		return records.MarkSubWorkflowStarted(ctx, tx, waitChild)
	})
	started := func(ended bool) record.Run {
		return seedRunAt(t, rig.pool, waitChild, waitGeneration, record.StepPlace{Task: part, Kind: record.PlaceStep, Place: 1},
			worker, record.RunEntry{}, rig.now, !ended)
	}
	complete := func() record.Run {
		t.Helper()
		run := started(true)
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			if err := records.SetPassedHead(ctx, tx, waitChild, waitGeneration, part, headTwo); err != nil {
				return err
			}
			return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, waitChild, waitGeneration, part), stepPlace(1), record.TaskDone)
		})
		return run
	}
	reportOf := func(run record.Run) intake.SubWorkflowReported {
		return intake.SubWorkflowReported{Issue: waitChild, Generation: waitGeneration, Version: 2, By: owner,
			Heads:  map[string]string{waitRepo: headTwo},
			Tasks:  map[string]record.SubWorkflowTaskFence{part: {Place: run.Ref.Place(), Starts: run.Ref.Starts(), PassedHead: headTwo}},
			Inputs: []record.SubWorkflowInput{{Task: part, Repo: waitRepo, Head: headTwo}}}
	}
	assertRefused := func(report intake.SubWorkflowReported, code string) {
		t.Helper()
		if result := rig.fact(report); result.Refusal == nil || result.Refusal.Code != code {
			t.Fatalf("report answer = %+v, want %s", result, code)
		}
	}
	binding := func() record.SubWorkflow {
		t.Helper()
		var b record.SubWorkflow
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			var err error
			b, _, err = record.NewStore().SubWorkflowOf(ctx, tx, waitChild)
			return err
		})
		return b
	}
	assertRefused(reportOf(started(false)), "PARTS_NOT_DONE")
	first := reportOf(complete())
	wrong := first
	wrong.Inputs = nil
	assertRefused(wrong, "PARTS_NOT_JOINED")
	seedRunClaim(t, rig.pool, waitChild, claim.RoleArchitect, waitGeneration, "working", "", "current-manager")
	for _, session := range []string{"replaced-manager", "current-manager"} {
		actor := intake.WithArchitectSession(ctx, owner, session)
		read, err := intake.ApplyFact(actor, corePool(rig.pool), "api", "report-"+session, first, rig.engine, admissionStub{})
		if err != nil {
			t.Fatal(err)
		}
		if session == "replaced-manager" {
			if read.Refusal == nil || read.Refusal.Code != "GRANT_REVOKED" {
				t.Fatalf("report from the replaced manager's session = %+v, want GRANT_REVOKED", read)
			}
		} else {
			mustTake(t, "current manager's report of a finished part", read)
		}
	}
	old := binding()
	if !old.ReportCurrent || old.ReportRevision != 1 {
		t.Fatalf("first accepted report = %+v, want current revision 1", old)
	}
	if got := rig.rows(waitRoot, string(record.OutboxKindSubWorkflowInclusion)); got != 2 {
		t.Fatalf("inclusion reads queued at the merge and at the first report = %d, want 2", got)
	}
	rig.fact(first)
	if got := binding().ReportRevision; got != old.ReportRevision {
		t.Fatalf("identical report changed revision from %d to %d", old.ReportRevision, got)
	}
	applyInTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, waitChild, waitGeneration, part), stepPlace(1), record.TaskRunning); err != nil {
			return err
		}
		return rig.engine.subWorkflowChanged(ctx, tx, waitChild)
	})
	if got := binding(); got.ReportCurrent || got.ReportRevision <= old.ReportRevision {
		t.Fatalf("report after a return = %+v, want an invalidated higher revision", got)
	}
	current := reportOf(complete())
	assertRefused(first, "REPORT_STALE")
	mustTake(t, "replacement report at the same head", rig.fact(current))
	request := record.SubWorkflowInclusionRequest{Issue: waitRoot, Generation: waitGeneration,
		Repo: waitRepo, Number: waitRootNumber, Head: headOne, MergeCommit: waitRootMerge, Children: []string{waitChild}}
	rig.fact(intake.SubWorkflowIncluded{Request: request, Children: map[string]int64{waitChild: old.ReportRevision}})
	if issue := rig.issue(waitChild); issue.Merge.Merged() || issue.Phase == phase.Verifying {
		t.Fatalf("the old read started verification: %+v", issue)
	}
	taken := intake.SubWorkflowIncluded{Request: request, Children: map[string]int64{waitChild: binding().ReportRevision}}
	rig.fact(taken)
	rig.fact(taken)
	rig.entryStands(waitChild, waitRootNumber, waitRootMerge, headOne)
	rig.read(waitChild, answerOf(waitChild, nil, noResult("verified", waitRootMerge)))
	rig.stands(waitChild, phase.Verifying, "testing")
	rig.read(waitChild, answerOf(waitChild, nil, passing("verified", waitRootMerge)))
	rig.stands(waitChild, phase.Done, "done")
	if got := rig.statusWrites(waitChild, "done"); got != 1 {
		t.Fatalf("the canonical child's done writes = %d, want 1", got)
	}
}

func TestAnEmptyBoundChildReportStartsVerificationWithoutAMerge(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	seedContainingPlan(t, rig, true)
	seedTreeLifecycle(t, rig.pool, waitChild)
	seedArchitectClaimIn(t, rig.pool, waitChild, waitChild, waitGeneration, supervise.StateWorking, "")
	ctx := t.Context()
	owner, err := record.OwnerClaim(rig.issue(waitChild))
	if err != nil {
		t.Fatal(err)
	}
	const version = 2
	records := record.NewStore()
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, record.PlanVersion{Issue: waitChild, Generation: waitGeneration, Version: version,
			Source: record.PlanSourceOwner, ArtifactID: "empty-child-plan", GivenBy: owner, GivenAt: rig.now, PartsOnly: true}, nil, nil); err != nil {
			return err
		}
		if err := records.MarkSubWorkflowStarted(ctx, tx, waitChild); err != nil {
			return err
		}
		m, err := SubWorkflowMilestone(ctx, tx, records, waitChild)
		if err != nil {
			return err
		}
		if m.Binding.Child != waitChild || m.Binding.View || !m.Binding.Started || m.Binding.ReportCurrent ||
			m.Generation != waitGeneration || m.Version != version || len(m.Pending)+len(m.Tasks)+len(m.Nested)+len(m.Inputs) != 0 {
			t.Fatalf("child milestone before the report = %+v, want the started binding and selected empty plan without a report", m)
		}
		return nil
	})
	if got := rig.rows(waitChild, string(record.OutboxKindCloseRead)); got != 0 {
		t.Fatalf("close reads before the report = %d, want none", got)
	}

	report := intake.SubWorkflowReported{Issue: waitChild, Generation: waitGeneration, Version: version, By: owner,
		Heads: map[string]string{}, Tasks: map[string]record.SubWorkflowTaskFence{}, Nested: map[string]record.SubWorkflowNestedFence{}}
	actor := intake.WithArchitectSession(ctx, owner, "ses")
	apply := func(id string) intake.Result {
		t.Helper()
		result, err := intake.ApplyFact(actor, corePool(rig.pool), "api", id, report, rig.engine, admissionStub{})
		if err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
		return result
	}
	assertReceipt := func() {
		t.Helper()
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			b, found, err := records.SubWorkflowOf(ctx, tx, waitChild)
			if err != nil {
				return err
			}
			if !found || !b.ReportCurrent || b.ReportRevision != 1 || b.ReportedGeneration != waitGeneration || b.ReportedVersion != version ||
				len(b.ReportedHeads)+len(b.ReportedTasks)+len(b.ReportedNested) != 0 {
				t.Fatalf("empty report receipt = %+v, want current revision 1 of generation %d version %d with no heads, steps or nested receipts", b, waitGeneration, version)
			}
			return nil
		})
	}
	mustTake(t, "empty bound child report", apply("empty-child-report"))
	assertReceipt()
	if child := rig.issue(waitChild); child.Phase != phase.Verifying || child.Generation != waitGeneration || child.Merge != (record.Merge{}) {
		t.Fatalf("child after empty report: phase %s, generation %d, merge %+v; want verifying on generation %d without a merge", child.Phase, child.Generation, child.Merge, waitGeneration)
	}
	if wait := rig.stored(waitChild); wait.Entered.IsZero() {
		t.Fatalf("child's stored verification wait = %+v, want an entry", wait)
	}
	if got := rig.rows(waitChild, string(record.OutboxKindCloseRead)); got != 1 {
		t.Fatalf("child's queued check reads = %d, want one", got)
	}

	// Use a distinct event ID so the receipt, not intake's event deduplication, decides the replay.
	if replay := apply("empty-child-report-replay"); !replay.Duplicate || replay.Refusal != nil {
		t.Fatalf("identical empty report = %+v (refusal %+v), want unchanged", replay, replay.Refusal)
	}
	assertReceipt()
	if got := rig.rows(waitChild, string(record.OutboxKindCloseRead)); got != 1 {
		t.Fatalf("child's queued check reads after replay = %d, want one", got)
	}
}
