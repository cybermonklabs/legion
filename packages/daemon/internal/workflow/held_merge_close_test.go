package workflow

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// heldMergedChild is the wait rig's tree, in a project that runs no production check, with its
// child LEGION-209 held from admitted with its task stopped, holding tasks, whose pull request #43
// on its own branch then merged: the root stands in implementing, and the root's architect holds
// its claim as session-architect. Task a is the plan's task that merges, stopped at no act, as the
// owner's stop leaves a task that never ran, on the child's own branch, so #43 is its own pull
// request; any other task stands on legion/LEGION-209.<id>. The merge comes while the child stands
// held, which does not await its merge (awaitsMerge), so the merge moves it nowhere.
func heldMergedChild(t *testing.T, tasks ...planTask) *waitRig {
	t.Helper()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	parent := waitRoot
	seedIssue(t, rig.pool, record.Issue{Key: waitChild, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: waitChild, Parent: &parent, Phase: phase.Held, Hold: &record.Hold{From: phase.Admitted, Reason: record.HoldTaskStopped},
		Generation: waitGeneration, Status: "todo", DispatchStatus: "todo", Rank: "V", LastDispatchSeq: 1})
	seedTasks(t, rig.pool, waitChild, waitGeneration, tasks...)
	for _, task := range tasks {
		branch := claim.IssueBranch(waitChild)
		if task.id != "a" {
			branch += "." + task.id
		}
		seedTaskBranch(t, rig.pool, waitChild, task.id, branch)
	}
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitChild, Repo: waitRepo, Number: waitChildNumber,
		Branch: claim.IssueBranch(waitChild), Base: "main", HeadSHA: headTwo, Failing: []string{}})
	seedArchitectClaim(t, rig.pool, waitRoot)
	rig.mergeChild()
	return rig
}

// stoppedBeforeItsFirstStep is the child's one task, a, stopped before its first step went out.
var stoppedBeforeItsFirstStep = planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"},
	state: record.TaskStopped}

// doneBy is session's done on the child in Dispatch, which resolves the child to its own repository.
func doneBy(rig *waitRig, session string) {
	rig.t.Helper()
	rig.fact(intake.DispatchIssue{Key: waitChild, ResolvedRepo: waitRepo, Seq: 2, Type: "issue.closed", Status: "done", Title: waitChild,
		Parent: waitRoot, Rank: "V", ActorSession: session})
}

// architectsDone is the root's architect writing done on the child, as its owning architect.
func architectsDone(rig *waitRig) {
	rig.t.Helper()
	doneBy(rig, "session-architect")
}

// setBack is the one close-waits notice told on the root, whose architect wrote the done: the
// set-back of that done.
func setBack(rig *waitRig) record.Notice {
	rig.t.Helper()
	notices := noticesOfKind(rig.t, rig.pool, waitRoot, "close-waits")
	if len(notices) != 1 {
		rig.t.Fatalf("close-waits notices on %s = %+v, want the one set-back of the done its architect wrote", waitRoot, notices)
	}
	return notices[0]
}

// statusRows is each Dispatch status write queued for issue, oldest first.
func statusRows(rig *waitRig, issue string) []record.StatusWrite {
	rig.t.Helper()
	var writes []record.StatusWrite
	for _, row := range issueOutboxOf(rig.t, rig.pool, issue, "dispatch_status") {
		var write record.StatusWrite
		if err := json.Unmarshal(row.payload, &write); err != nil {
			rig.t.Fatalf("decode %s's status write %d: %v", issue, row.id, err)
		}
		writes = append(writes, write)
	}
	return writes
}

// The owning architect's done on a child held with its task stopped, whose own pull request merged
// in this generation, stands the child in verifying at that merge in the same move, as a merge in
// merging does (entryStands): the status testing, the merge snapshot of that merge, the stored
// wait with the entry's moment and the read it waits for, one row for close-wait.md, one read of
// its checks and one close-waits notice of the entry. Its status rows are the move's testing,
// observed at the done, and then the set-back of the done, the daemon's testing re-asserted over
// it at the done's sequence. The child holds no hold, its task is done at its merge, and the
// set-back of the done is told on the root, whose architect wrote it.
//
// The fault it catches is a done set back over a child its merge moved nowhere, which leaves it
// held, where nothing reads its checks (its control: architectsDoneSetBack without the move, under
// which the child stays held).
func TestAnArchitectsDoneStandsAHeldMergedChildInVerifying(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	architectsDone(rig)
	rig.entryStands(waitChild, waitChildNumber, waitChildMerge, headTwo)
	want := []record.StatusWrite{record.OrdinaryStatusWrite("testing", "done", ""), record.ReassertStatusWrite("testing", "done", 2)}
	if got := statusRows(rig, waitChild); !slices.Equal(got, want) {
		t.Fatalf("%s's status rows = %+v, want %+v: the move's testing, then the testing re-asserted over the done", waitChild, got, want)
	}
	if hold := rig.issue(waitChild).Hold; hold != nil {
		t.Fatalf("%s stands in verifying with the hold %+v, want none", waitChild, hold)
	}
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskDone, record.TaskPlace{Kind: record.PlaceMerge})
	if notice := setBack(rig); !strings.Contains(notice.Reason, "so its checks or a person close it") {
		t.Fatalf("the set-back = %q, want it to say that the child's checks or a person close it", notice.Reason)
	}
}

// A child its owning architect's done stood in verifying closes on its checks, as any merged child
// does: the read of its checks, each with a pass, closes it, done on the record and in Dispatch.
func TestAHeldMergedChildItsArchitectsDoneStoodInVerifyingClosesOnItsChecks(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	architectsDone(rig)
	rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
	closedOnChecks(t, rig, waitChild)
}

// A child its owning architect's done stood in verifying stays there while a check of its goal has
// no pass: the read that answers c-child with no result writes no done, and close-wait.md, which
// the stored wait renders, names the check it waits for.
func TestAHeldMergedChildItsArchitectsDoneStoodInVerifyingWaitsForACheckWithNoPass(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	architectsDone(rig)
	rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
	rig.stands(waitChild, phase.Verifying, "testing")
	if got := rig.statusWrites(waitChild, "done"); got != 0 {
		t.Fatalf("%s's done status writes = %d, want none while a check has no pass", waitChild, got)
	}
	if stored := rig.stored(waitChild); len(stored.Checks) != 1 || stored.Checks[0].ID != "c-child" || stored.Checks[0].Reason != dispatch.PassStandsReasonNoResult {
		t.Fatalf("%s's stored wait's checks = %+v, want c-child with no result", waitChild, stored.Checks)
	}
	document, err := record.CloseWaitDocument(rig.issue(waitChild))
	if err != nil {
		t.Fatalf("render %s's close-wait.md: %v", waitChild, err)
	}
	if !strings.Contains(document, "`c-child`") {
		t.Fatalf("%s's close-wait.md names no c-child:\n%s", waitChild, document)
	}
}

// The owning architect's done that stands a held merged child in verifying is still the child's
// state once Dispatch has run the status writes the daemon queued for it. Each write, oldest first,
// lands as the outbox runs it, while Dispatch still shows the status the write observed, and comes
// back as an issue event of the daemon's own session, which the daemon applies. After every echo
// the child still stands in verifying at its generation with the status testing, Dispatch shows
// testing, and the architect above it is told of no re-entry.
//
// The fault it catches is a set-back of the done queued at the status the held child had before
// the move (todo): Dispatch shows the daemon's own todo, and its echo re-enters the child at a new
// generation (ReenterChild), so the move is undone and the child's work starts again (its control:
// sessionStatusWrite's set-back queued at the held child's todo before stoppedMergeVerifies moves
// it, under which the child stands in admitted at generation 4).
func TestTheEchoOfTheDaemonsStatusWritesLeavesAHeldMergedChildItsDoneStoodInVerifyingThere(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	architectsDone(rig)
	shown := echoStatusWrites(rig, "done", 2)
	if got := rig.issue(waitChild); got.Phase != phase.Verifying || got.Status != "testing" || got.Generation != waitGeneration {
		t.Fatalf("after Dispatch's echoes of the daemon's status writes %s stands in %s at status %s and generation %d, want verifying at testing and generation %d",
			waitChild, got.Phase, got.Status, got.Generation, waitGeneration)
	}
	if shown != "testing" {
		t.Fatalf("Dispatch shows %s at %s after the daemon's status writes ran, want testing", shown, waitChild)
	}
	if got := noticesOfKind(t, rig.pool, waitChild, "child-status"); len(got) != 0 {
		t.Fatalf("child-status notices on %s after the echoes = %+v, want none: nothing re-entered", waitChild, got)
	}
}

// echoStatusWrites runs the child's queued Dispatch status writes, oldest first, on a Dispatch that
// shows shown at sequence seq, as the outbox runs them: a write lands only while Dispatch shows the
// status it observed and not already its own (the outbox's statusMoved), and each one that lands
// comes back as an issue event of the daemon's own session, carrying the child's legion label,
// which the rig applies before the next write runs. A write an echo queues runs too. It answers
// the status Dispatch shows at the end.
func echoStatusWrites(rig *waitRig, shown string, seq int64) string {
	rig.t.Helper()
	var ran int64
	for range 10 {
		var next *outboxRow
		for _, row := range issueOutboxOf(rig.t, rig.pool, waitChild, "dispatch_status") {
			if row.id > ran {
				next = &row
				break
			}
		}
		if next == nil {
			return shown
		}
		ran = next.id
		var write record.StatusWrite
		if err := json.Unmarshal(next.payload, &write); err != nil {
			rig.t.Fatalf("decode %s's status write %d: %v", waitChild, next.id, err)
		}
		if shown != write.ObservedStatus || shown == write.Status {
			continue
		}
		shown, seq = write.Status, seq+1
		rig.fact(intake.DispatchIssue{Key: waitChild, Seq: seq, Type: "issue.updated", Status: shown, Title: waitChild, Parent: waitRoot, Rank: "V",
			ResolvedRepo: waitRepo, HandedOver: true, DaemonActor: true, ClaimKnown: true, StatusChanged: true})
	}
	rig.t.Fatalf("%s's status writes did not settle in 10 writes", waitChild)
	return shown
}

// staysHeld fails the test unless the child still stands held from admitted for its stopped task, at
// the status todo, with no row for close-wait.md, no read of its checks and no testing written:
// nothing after stood it in verifying.
func staysHeld(rig *waitRig, after string) {
	rig.t.Helper()
	rig.stands(waitChild, phase.Held, "todo")
	if hold := rig.issue(waitChild).Hold; hold == nil || hold.From != phase.Admitted || hold.Reason != record.HoldTaskStopped {
		rig.t.Fatalf("%s's hold after %s = %+v, want it held from admitted for its stopped task", waitChild, after, hold)
	}
	for _, kind := range []string{"close_wait_publish", "close_read"} {
		if got := rig.rows(waitChild, kind); got != 0 {
			rig.t.Fatalf("%s's %s rows after %s = %d, want none", waitChild, kind, after, got)
		}
	}
	if got := rig.statusWrites(waitChild, "testing"); got != 0 {
		rig.t.Fatalf("%s's testing status writes after %s = %d, want none", waitChild, after, got)
	}
}

// The merge alone of a child held with its task stopped moves it nowhere, as before: the child
// stays held, its task stopped at no act, and its architect is told the merge came outside merging.
// Only the owning architect's done stands such a child in verifying.
func TestAMergeAloneLeavesAChildHeldWithItsTaskStoppedWhereItStands(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	staysHeld(rig, "its merge")
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskStopped, record.TaskPlace{})
	if got := noticesOfKind(t, rig.pool, waitChild, "pr-merged"); len(got) != 1 {
		t.Fatalf("pr-merged notices on %s = %+v, want one", waitChild, got)
	}
}

// A done on a merged child held with its task stopped that a session of its tree writes, and that is
// not its owning architect's, moves nothing: the child's own implementer writes it, the done is set
// back as any session's write is, and the child stays held, its task stopped at no act.
//
// The fault it catches is a move made on the done of any session that claims the tree, each of whose
// done the daemon sets back (its control: architectsDoneSetBack without its read of the owner).
func TestAWorkersDoneLeavesAHeldMergedChildHeld(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	implementer, err := claim.NewToken("legion", waitChild, claim.RoleImplementer)
	if err != nil {
		t.Fatalf("the implementer token of %s: %v", waitChild, err)
	}
	if _, err := rig.pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'LEGION', $2, $3, 'implementer', 1, 'session-implementer', '', 'working', 0, 0, 0, 0)`,
		string(implementer), waitRoot, waitChild); err != nil {
		t.Fatalf("seed the implementer claim of %s: %v", waitChild, err)
	}
	doneBy(rig, "session-implementer")
	staysHeld(rig, "the implementer's done")
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskStopped, record.TaskPlace{})
}

// The owning architect's done on a merged child held with its task stopped while another task of its
// plan is not done leaves the child held, where its tasks put it: task a, which merges and needs b,
// stays stopped, and so does b, at its implementer's step. The set-back tells the architect why the
// child stays held and names b.
//
// The fault it catches is a move into verifying that ends only the task that merges, under which the
// child, read where its tasks put it, stands held over a stored wait and a read of its checks (its
// control: stoppedMergeVerifies without its read of the plan's other tasks).
func TestAnArchitectsDoneLeavesAHeldMergedChildHeldWhileAnotherTaskIsOpen(t *testing.T) {
	t.Parallel()
	merges := planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"b"}, state: record.TaskStopped}
	needed := planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskStopped, place: stepPlace(1)}
	rig := heldMergedChild(t, merges, needed)
	architectsDone(rig)
	staysHeld(rig, "the done")
	tasks := tasksOf(t, rig.pool, rig.engine, waitChild)
	assertTask(t, tasks, "a", record.TaskStopped, record.TaskPlace{})
	assertTask(t, tasks, "b", record.TaskStopped, stepPlace(1))
	if notice := setBack(rig); !strings.Contains(notice.Reason, "stays held with its task stopped: its plan holds tasks that are not done: b.") {
		t.Fatalf("the set-back = %q, want it to say that the child stays held while b is not done", notice.Reason)
	}
}
