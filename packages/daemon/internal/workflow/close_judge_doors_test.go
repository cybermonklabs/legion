package workflow

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestEachDoorToDoneOfAMergedIssueJudgesItsClose(t *testing.T) {
	t.Parallel()

	t.Run("a/a read: no result, then a basis of no merge, then all pass", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Merging, "retro")
		rig.mergeRoot()
		holdsItsWait(t, rig, waitRoot)
		rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
		holdsItsWait(t, rig, waitRoot)
		rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", "")))
		holdsItsWait(t, rig, waitRoot)
		rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
		closedOnChecks(t, rig, waitRoot)
	})

	t.Run("a/an open production check, then its pass", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, claim.RoleTester)
		rig.seedRoot(phase.Merging, "retro")
		rig.mergeRoot()
		rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
		holdsItsWait(t, rig, waitRoot)
		rig.ranOut(waitRoot, "close_read")
		rig.report(waitRoot, 1, "pass", "the check passed in production", nil)
		holdsItsWait(t, rig, waitRoot)
		rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
		closedOnChecks(t, rig, waitRoot)
	})

	t.Run("a/an open defect, then its withdrawal", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Merging, "retro")
		owedMerger(t, rig)
		rig.mergeRoot()
		defect := rig.seedDefect(waitRoot, "The page is blank after a save.")
		rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
		holdsItsWait(t, rig, waitRoot)
		rig.noChange(waitRoot, waitGeneration)
		rig.withdraw(waitRoot, defect, "same as the merged fix")
		closedOnChecks(t, rig, waitRoot)
	})

	t.Run("a/an issue beneath, its leave, then all pass", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Merging, "retro")
		rig.seedChild(waitChild, phase.Implementing, "in_progress")
		rig.mergeRoot()
		rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: waitChild, Status: "in_progress"}}, passing("c-after", waitRootMerge)))
		holdsItsWait(t, rig, waitRoot)
		rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.updated", Status: "icebox", Title: waitChild, Parent: waitRoot, Rank: "V"})
		holdsItsWait(t, rig, waitRoot)
		rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: waitChild, Status: "icebox"}}, passing("c-after", waitRootMerge)))
		closedOnChecks(t, rig, waitRoot)
	})

	t.Run("a/the controller's tick", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Merging, "retro")
		rig.mergeRoot()
		rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
		rig.fact(intake.ControllerTick{})
		holdsItsWait(t, rig, waitRoot)
		rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
		closedOnChecks(t, rig, waitRoot)
	})

	t.Run("a/the owning architect's done on a merged child", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Implementing, "in_progress")
		rig.seedChild(waitChild, phase.Merging, "retro")
		seedArchitectClaim(t, rig.pool, waitRoot)
		rig.mergeChild()
		rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
		rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.closed", Status: "done", Title: waitChild, Parent: waitRoot, Rank: "V",
			ActorSession: "session-architect"})
		holdsItsWait(t, rig, waitChild)
		rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
		closedOnChecks(t, rig, waitChild)
	})

	t.Run("a/the close of a lingering tree's member", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		seedLingeringWaitRoot(t, rig)
		rig.seedChild(waitChild, phase.Merging, "retro")
		rig.mergeChild()
		holdsItsWait(t, rig, waitChild)
		rig.read(waitChild, answerOf(waitChild, nil, noResult("c-after", waitChildMerge)))
		holdsItsWait(t, rig, waitChild)
		rig.read(waitChild, answerOf(waitChild, nil, passing("c-after", waitChildMerge)))
		closedOnChecks(t, rig, waitChild)
	})

	for _, tree := range []struct {
		name    string
		key     string
		seed    func(*testing.T, *waitRig)
		merge   func(*waitRig)
		mergeAt string
	}{
		{name: "a tree that does not linger", key: waitRoot, seed: func(_ *testing.T, rig *waitRig) { rig.seedRoot(phase.Merging, "retro") },
			merge: (*waitRig).mergeRoot, mergeAt: waitRootMerge},
		{name: "a lingering tree", key: waitChild, seed: func(t *testing.T, rig *waitRig) {
			seedLingeringWaitRoot(t, rig)
			rig.seedChild(waitChild, phase.Merging, "retro")
		}, merge: (*waitRig).mergeChild, mergeAt: waitChildMerge},
	} {
		t.Run("a/the merge of "+tree.name, func(t *testing.T) {
			t.Parallel()
			t.Run("its close waits", func(t *testing.T) {
				t.Parallel()
				rig := newWaitRig(t, "")
				tree.seed(t, rig)
				readStampedAfter(t, rig, tree.key, answerOf(tree.key, nil, noResult("c-after", tree.mergeAt)))
				tree.merge(rig)
				holdsItsWait(t, rig, tree.key)
			})
			t.Run("its close waits for nothing", func(t *testing.T) {
				t.Parallel()
				rig := newWaitRig(t, "")
				tree.seed(t, rig)
				readStampedAfter(t, rig, tree.key, answerOf(tree.key, nil, passing("c-after", tree.mergeAt)))
				tree.merge(rig)
				holdsItsWait(t, rig, tree.key)
				rig.fact(intake.ControllerTick{})
				closedOnChecks(t, rig, tree.key)
			})
		})
	}

	t.Run("b/a person's done", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Merging, "retro")
		rig.mergeRoot()
		rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
		rig.fact(intake.DispatchIssue{Key: waitRoot, ResolvedRepo: waitRepo, Seq: 2, Type: "issue.closed", Status: "done", Title: "root", Rank: "U"})
		endedByAnAct(t, rig, waitRoot)
		if messages := messageBodies(t, rig.pool); len(messages) != 1 || !strings.Contains(messages[0], "A person closed") {
			t.Fatalf("messages = %q, want the one that says a person closed it", messages)
		}
	})

	for _, status := range []string{"backlog", "icebox", "triage"} {
		t.Run("b/a person's "+status+" of a root", func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Merging, "retro")
			rig.mergeRoot()
			rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
			rig.fact(intake.DispatchIssue{Key: waitRoot, ResolvedRepo: waitRepo, Seq: 2, Type: "issue.updated", Status: status, Title: "root", Rank: "U"})
			endedByAnAct(t, rig, waitRoot)
		})
		t.Run("b/a person's "+status+" of a child", func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Implementing, "in_progress")
			rig.seedChild(waitChild, phase.Merging, "retro")
			rig.mergeChild()
			rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
			rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.updated", Status: status, Title: waitChild, Parent: waitRoot, Rank: "V"})
			endedByAnAct(t, rig, waitChild)
		})
	}
}

func holdsItsWait(t *testing.T, rig *waitRig, key string) {
	t.Helper()
	rig.stands(key, phase.Verifying, "testing")
	if got := rig.statusWrites(key, record.DoneStatus); got != 0 {
		t.Fatalf("%s's done status writes = %d, want none while its close waits", key, got)
	}
	notClosedByItself(t, rig, key)
}

func endedByAnAct(t *testing.T, rig *waitRig, key string) {
	t.Helper()
	if got := issueAt(t, rig.pool, key); got != phase.Done {
		t.Fatalf("%s stands at %s after a person's status, want done", key, got)
	}
	if got := rig.statusWrites(key, record.DoneStatus); got != 0 {
		t.Fatalf("%s's done status writes = %d, want none: the person's status is Dispatch's already", key, got)
	}
	notClosedByItself(t, rig, key)
}

func notClosedByItself(t *testing.T, rig *waitRig, key string) {
	t.Helper()
	if at := rig.issue(key).ClosedOnChecksAt; at != nil {
		t.Fatalf("%s is marked closed on its checks at %s, want no such mark", key, at)
	}
}

func readStampedAfter(t *testing.T, rig *waitRig, key string, answer record.CheckReadAnswer) {
	t.Helper()
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		kept, err := record.NewStore().PutCheckRead(t.Context(), tx, record.CheckRead{Issue: key, Generation: waitGeneration,
			ReadAt: rig.now.Add(time.Hour).Truncate(time.Microsecond), Answer: encoded, RecordedAt: rig.now})
		if err == nil && !kept {
			err = fmt.Errorf("the store kept no read of %s", key)
		}
		return err
	})
}

func seedLingeringWaitRoot(t *testing.T, rig *waitRig) {
	t.Helper()
	until := rig.now.Add(time.Hour)
	seedAt(t, rig.pool, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: "root", Phase: phase.Done, Generation: waitGeneration, Status: "done", DispatchStatus: "done", Rank: "U", LingerUntil: &until, LastDispatchSeq: 1}, phase.Done)
}

func TestTheOnlyRowOutOfVerifyingIsTheCloseOnTheChecks(t *testing.T) {
	t.Parallel()
	for _, line := range [][]phase.Phase{phase.Order, {phase.Implementing, phase.Retro, phase.Merging}, {phase.Implementing, phase.Testing}} {
		merges := slices.Contains(line, phase.Merging)
		out, mergeRows := 0, 0
		for _, row := range StoredTableOf(line) {
			switch {
			case row.From == phase.Verifying:
				out++
				if row.Trigger != TriggerChecksPassed || row.To != phase.Done {
					t.Errorf("line %v: row out of verifying %+v, want the close on the checks into done", line, row)
				}
			case row.From == phase.Merging && row.Trigger == TriggerPullRequestMerged:
				mergeRows++
				if row.To != phase.Verifying || !row.Guard(Snapshot{Phase: phase.Merging}) || !row.Guard(Snapshot{Phase: phase.Merging, HasOpenOrMergedPR: true}) {
					t.Errorf("line %v: the merge's row %+v, want one into verifying that every snapshot takes", line, row)
				}
			case row.To == phase.Verifying:
				t.Errorf("line %v: row %+v enters verifying, which only the merge enters", line, row)
			}
		}
		if want := map[bool]int{true: 1, false: 0}[merges]; out != want || mergeRows != want {
			t.Errorf("line %v: %d rows out of verifying and %d merge rows, want %d of each", line, out, mergeRows, want)
		}
	}
}

func TestTheLastNonMergingTaskCannotCloseAfterAnEarlierMerge(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	const status = "testing"
	seedIssue(t, rig.pool, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot,
		Project: "LEGION", Title: "root", Generation: waitGeneration, Status: status, DispatchStatus: status, Rank: "U", LastDispatchSeq: 1})
	seedTreeLifecycle(t, rig.pool, waitRoot)
	mergePlace := record.TaskPlace{Kind: record.PlaceMerge}
	testPlace := stepPlace(2)
	seedTasks(t, rig.pool, waitRoot, waitGeneration,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"},
			needs: []string{"b"}, state: record.TaskRunning, place: mergePlace},
		planTask{id: "b", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"},
			state: record.TaskRunning, place: testPlace})
	bBranch := claim.IssueBranch(waitRoot)
	aBranch := claim.TaskBranchOfGive(waitRoot, "a", 1)
	seedTaskBranch(t, rig.pool, waitRoot, "b", bBranch)
	seedTaskBranch(t, rig.pool, waitRoot, "a", aBranch)
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: waitRootNumber,
		Branch: aBranch, Base: "main", HeadSHA: headOne, Failing: []string{}})
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: waitChildNumber,
		Branch: bBranch, Base: "main", HeadSHA: headTwo, Failing: []string{}})
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return record.NewStore().MarkRunStarted(t.Context(), tx, waitRoot, waitGeneration, waitRoot, waitMergedAt.Add(-time.Hour), false)
	})
	merger, tester := wakeTokenOf(t, waitRoot, claim.RoleMerger), wakeTokenOf(t, waitRoot, claim.RoleTester)
	seedPhase(t, rig.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleMerger, Claim: merger, StepTask: "a", HandoffCommit: headOne})
	seedPhase(t, rig.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleTester, Claim: tester, StepTask: "b", StepPlace: testPlace.Position})
	seedRunAt(t, rig.pool, waitRoot, waitGeneration, mergePlace.StepPlace("a"),
		merger, record.RunEntry{Entry: 1, Task: "Merge a."}, waitMergedAt.Add(-time.Minute), true)
	seedRunAt(t, rig.pool, waitRoot, waitGeneration, testPlace.StepPlace("b"),
		tester, record.RunEntry{Entry: 1, Task: "Test b."}, waitMergedAt.Add(-time.Minute), true)

	rig.mergeRoot()
	rig.stands(waitRoot, phase.Testing, status)
	if got := rig.issue(waitRoot).Merge; got.Number != waitRootNumber || got.SHA != waitRootMerge {
		t.Fatalf("issue merge = %+v, want a's pull request #%d at %s", got, waitRootNumber, waitRootMerge)
	}
	if pr := pullRequestsOf(t, rig.pool, waitRoot)[waitRootNumber]; pr.Task != "a" || pr.State != record.PullRequestMerged || !pr.MergedAsOwn {
		t.Fatalf("pull request #%d = %+v, want a's own recorded merge", waitRootNumber, pr)
	}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		stored, err := record.NewStore().Plan(t.Context(), tx, waitRoot, waitGeneration)
		if err != nil {
			return err
		}
		if stored == nil || stored.TaskAttestations || len(stored.Tasks) != 2 {
			return fmt.Errorf("plan = %+v, want only two tasks with task attestations off", stored)
		}
		if merging, _ := stored.MergingTask(); merging != "a" || len(stored.Steps["b"]) != testPlace.Position {
			return fmt.Errorf("merging task = %q, b's steps = %+v; want a merging and b ending at step %d", merging, stored.Steps["b"], testPlace.Position)
		}
		tasks := tasksIn(stored)
		assertTask(t, tasks, "a", record.TaskDone, mergePlace)
		assertTask(t, tasks, "b", record.TaskRunning, testPlace)
		return nil
	})
	mustTake(t, "b's final test report", rig.fact(intake.HandoffComplete{
		Issue: waitRoot, Generation: waitGeneration, Task: "b", Role: claim.RoleTester, Claim: tester, Entry: 1,
		Verdict: "pass", Commit: headTwo, Summary: "Tests passed.", HandoffRecord: "b-tested", HandoffVersion: 1,
	}))
	holdsItsWait(t, rig, waitRoot)
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitRoot), "b", record.TaskDone, testPlace)
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	closedOnChecks(t, rig, waitRoot)
}

func TestTheLastNonMergingTaskLeavesTheNextChangeWithItsJudge(t *testing.T) {
	t.Parallel()
	t.Run("without task attestations", func(t *testing.T) {
		t.Parallel()
		lastNonMergingTaskLeavesTheNextChangeWithItsJudge(t, false)
	})
	t.Run("with task attestations", func(t *testing.T) {
		t.Parallel()
		lastNonMergingTaskLeavesTheNextChangeWithItsJudge(t, true)
	})
}

func lastNonMergingTaskLeavesTheNextChangeWithItsJudge(t *testing.T, attests bool) {
	pool := migratedPool
	if attests {
		pool = attestationPool
	}
	rig := newWaitRigOn(t, pool(t), "")
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	testPlace := stepPlace(2)
	var needs []string
	var inputs map[string]string
	if attests {
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			return record.NewStore().MarkRunStarted(t.Context(), tx, waitRoot, changeGeneration, waitRoot, rig.now, true)
		})
		assertAttestationRun(t, rig.pool, waitRoot, changeGeneration)
		needs = []string{"input"}
		inputs = map[string]string{"input": "head-input"}
	}
	tasks := []planTask{
		{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"},
			needs: []string{"b"}, state: record.TaskDone, place: stepPlace(1)},
		{id: "b", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"},
			needs: needs, state: record.TaskRunning, place: testPlace},
	}
	if attests {
		tasks = append(tasks, planTask{id: "input", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"},
			state: record.TaskDone, place: stepPlace(1)})
	}
	seedTasks(t, rig.pool, waitRoot, changeGeneration, tasks...)
	if attests {
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			ctx, records := t.Context(), record.NewStore()
			if err := records.SetPassedHead(ctx, tx, waitRoot, changeGeneration, "b", waitRootMerge); err != nil {
				return err
			}
			return records.SetJoinedHeads(ctx, tx, waitRoot, changeGeneration, "b", waitRootMerge, inputs)
		})
	}
	tester := wakeTokenOf(t, waitRoot, claim.RoleTester)
	seedPhase(t, rig.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleTester, Claim: tester, StepTask: "b", StepPlace: testPlace.Position})
	seedRunAt(t, rig.pool, waitRoot, changeGeneration, testPlace.StepPlace("b"),
		tester, record.RunEntry{Entry: 1, Task: "Test b."}, rig.now, true)

	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
	if notices := noticesOfKind(t, rig.pool, waitRoot, "next-change"); len(notices) != 1 {
		t.Fatalf("before the last task finished, next-change notices = %+v; want only the notice opening the change", notices)
	}
	wantState := record.TaskDone
	if attests {
		mustTake(t, "b's final test report", rig.fact(intake.HandoffComplete{
			Issue: waitRoot, Generation: changeGeneration, Task: "b", Role: claim.RoleTester, Claim: tester, Entry: 1,
			Verdict: "pass", Commit: waitRootMerge, Summary: "Tests passed.", HandoffRecord: "b-tested", HandoffVersion: 1,
		}))
		wantState = record.TaskPassed
	} else {
		taskMovesRaw(t, rig.pool, rig.engine, waitRoot, "b", TriggerTesterPassed, "")
	}
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitRoot), "b", wantState, testPlace)
	if got := rig.issue(waitRoot); got.Phase != phase.Testing || got.NextChange != changeGeneration {
		t.Errorf("after the last task, the issue stands in %s with change %d open, want testing with change %d open while its check fails",
			got.Phase, got.NextChange, changeGeneration)
	}
	if got := rig.issue(waitRoot); len(got.Running) != 0 {
		t.Errorf("after the last task, the issue still lists running steps: %+v", got.Running)
	}
	notices := noticesOfKind(t, rig.pool, waitRoot, "next-change")
	if len(notices) != 2 || notices[1].Role != claim.RoleArchitect || !strings.Contains(notices[1].Reason, "finished without opening a pull request") {
		t.Errorf("next-change notices = %+v; want one finished-work notice to the architect after the notice opening the change", notices)
	}
	if attests {
		f := &attestationFixture{t: t, pool: rig.pool, engine: rig.engine, issue: rig.issue(waitRoot)}
		read, queued := f.queuedRead("b")
		if !queued {
			t.Fatal("no ancestry read was queued for b's passed head")
		}
		f.answerRead(read, waitRootMerge, inputs, map[string]string{"input": "head-input", record.HeadReadKey("b"): waitRootMerge})
		assertTask(t, tasksOf(t, rig.pool, rig.engine, waitRoot), "b", record.TaskDone, testPlace)
		if got := noticesOfKind(t, rig.pool, waitRoot, "next-change"); len(got) != 2 {
			t.Errorf("after b's ancestry read and attestation settle, got %d next-change notices, want 2 (opening the change and finishing its work)", len(got))
		}
	}
	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	if got := rig.issue(waitRoot); got.Phase != phase.Testing || got.NextChange != changeGeneration {
		t.Fatalf("the read with no result left the issue in %s with change %d open, want testing with change %d open",
			got.Phase, got.NextChange, changeGeneration)
	}
	if notices := noticesOfKind(t, rig.pool, waitRoot, "next-change"); len(notices) != 2 {
		t.Errorf("the next read repeated the notice about the finished work: %+v", notices)
	}
	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	if got := rig.issue(waitRoot); got.NextChange != 0 {
		t.Fatalf("the passing read left change %d open in %s, want the change ended", got.NextChange, got.Phase)
	}
	holdsItsWait(t, rig, waitRoot)
	if ended := rig.stored(waitRoot).Ended; ended == nil || ended.Generation != changeGeneration || ended.PullRequest != 0 {
		t.Fatalf("the stored wait's end = %+v, want change %d ended without a pull request", ended, changeGeneration)
	}
	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	closedOnChecks(t, rig, waitRoot)
}
