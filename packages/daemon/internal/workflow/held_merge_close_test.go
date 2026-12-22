package workflow

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// recordedPullRequestOf is the pull request of task of key as the record reads it whole, nil for
// none.
func recordedPullRequestOf(t *testing.T, pool *pgxpool.Pool, key, task string) *record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		records := record.NewStore()
		issue, err := records.Issue(t.Context(), tx, key)
		if err != nil {
			return err
		}
		pr, err = records.PullRequestOfTask(t.Context(), tx, storedTaskID(t, tx, records, key, issue.Generation, task))
		return err
	})
	return pr
}

// heldChild is the wait rig's tree, in a project that runs no production check, with its child
// LEGION-209 held with its task stopped, holding tasks, and its pull request #43 open
// (heldChildIn).
func heldChild(t *testing.T, tasks ...planTask) *waitRig {
	t.Helper()
	return heldChildIn(newWaitRig(t, ""), tasks...)
}

// heldChildIn is heldChild on rig: the root stands in implementing, and the root's architect holds
// its claim as session-architect. tasks are given in the order they started, and each task that
// started holds the branch its start gave it: the child's own for the first, which no task stopped
// before its first step held then, and legion/LEGION-209.<id> for each after it. A task that never
// ran holds none. Task a is the plan's task that merges, and #43 is its own pull request: on the
// branch its start gave it, or, where a never ran, on the child's own branch, which a takes at its
// first start where it needs no other task (record.StoredPlan.TaskOfBranch).
func heldChildIn(rig *waitRig, tasks ...planTask) *waitRig {
	t := rig.t
	t.Helper()
	rig.seedRoot(phase.Implementing, "in_progress")
	parent := waitRoot
	seedIssue(t, rig.pool, record.Issue{Key: waitChild, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: waitChild, Parent: &parent, Phase: phase.Held, Hold: &record.Hold{From: phase.Admitted, Reason: record.HoldTaskStopped},
		Generation: waitGeneration, Status: "todo", DispatchStatus: "todo", Rank: "V", LastDispatchSeq: 1})
	seedTasks(t, rig.pool, waitChild, waitGeneration, tasks...)
	merges, first := claim.IssueBranch(waitChild), true
	for _, task := range tasks {
		if !task.place.Started() {
			continue
		}
		branch := claim.IssueBranch(waitChild)
		if !first {
			branch += "." + task.id
		}
		first = false
		seedTaskBranch(t, rig.pool, waitChild, task.id, branch)
		if task.id == "a" {
			merges = branch
		}
	}
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitChild, Repo: waitRepo, Number: waitChildNumber,
		Branch: merges, Base: "main", HeadSHA: headTwo, Failing: []string{}})
	seedArchitectClaim(t, rig.pool, waitRoot)
	return rig
}

// heldMergedChild is heldChild once #43 merged. The merge comes while the child stands held, which
// does not await its merge (awaitsMerge), so the merge moves it nowhere.
func heldMergedChild(t *testing.T, tasks ...planTask) *waitRig {
	t.Helper()
	rig := heldChild(t, tasks...)
	rig.mergeChild()
	return rig
}

// heldChildAfterReplan is the wait rig's tree with its child LEGION-209 where the daemon's own facts
// leave a child whose one task ran on its own branch, was stopped, and was then made to need a new
// task: the root stands in implementing, and the root's architect holds its claim as
// session-architect. The owner's version 1 gives the child one task, a, which the child's first step
// starts on the child's own branch (startReady), where #43 opens as a's own pull request. The owner
// stops a, and version 2 makes a need a new task, b: a waits at no act and keeps its branch, which no
// write of a stop, a move or a version clears, and b starts on legion/LEGION-209.b. leaveB then
// leaves b at its step, not done, and the owner stops a where it waits. The child stands held from
// admitted with its task stopped, at in_progress, the status a's start wrote.
func heldChildAfterReplan(t *testing.T, leaveB func(rig *waitRig)) *waitRig {
	t.Helper()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Admitted, "todo")
	seedArchitectClaim(t, rig.pool, waitRoot)
	const session = "session-architect"
	a := givenTask(t, "Build the widget.", "implementer", "tester")
	given := ownersPlan(t, waitChild, waitGeneration, 1, a)
	given.Session = session
	mustTake(t, "version 1", rig.fact(given))
	firstStep(t, rig.pool, rig.engine, waitChild)
	rig.fact(intake.PullRequestOpened{Repo: waitRepo, Number: waitChildNumber, Branch: claim.IssueBranch(waitChild), Base: "main", HeadSHA: headTwo,
		UpdatedAt: rig.now})
	stop := ownersStop(t, rig.issue(waitChild), "a")
	stop.Session = session
	mustTake(t, "the owner's stop of a", rig.fact(stop))
	a.Needs = []string{"b"}
	b := givenTask(t, "Build the part.", "implementer", "tester")
	b.ID = "b"
	given = ownersPlan(t, waitChild, waitGeneration, 2, a, b)
	given.Session = session
	mustTake(t, "version 2", rig.fact(given))
	leaveB(rig)
	stop = ownersStop(t, rig.issue(waitChild), "a")
	stop.Session = session
	mustTake(t, "the owner's stop of a where it waits", rig.fact(stop))
	tasks := tasksOf(t, rig.pool, rig.engine, waitChild)
	if a, b := tasks["a"], tasks["b"]; a.Branch != claim.IssueBranch(waitChild) || b.Branch != claim.IssueBranch(waitChild)+".b" {
		t.Fatalf("after the re-plan a holds %q and b %q, want a on %s and b on its own branch: the fixture's premise", a.Branch, b.Branch,
			claim.IssueBranch(waitChild))
	}
	if pr := recordedPullRequestOf(t, rig.pool, waitChild, "a"); pr == nil || pr.Number != waitChildNumber {
		t.Fatalf("a's own pull request after the re-plan = %+v, want #%d: the fixture's premise", pr, waitChildNumber)
	}
	return rig
}

// mergeInRun is GitHub's merge of #43 at the rig's clock. The child's run started at its first step,
// on that clock, after waitMergedAt, and a merge GitHub made before the run started is no merge of
// that run (madeInRun), so mergeChild's merge at waitMergedAt would leave the child's work unmerged.
func mergeInRun(rig *waitRig) {
	rig.t.Helper()
	rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: waitChildNumber, MergeSHA: waitChildMerge, HeadSHA: headTwo, MergedAt: rig.now})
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

// setBack is the one close-waits notice told on told: the set-back of a done, told on the issue of
// the architect claim its writer holds, or on the child where its writer holds none.
func setBack(rig *waitRig, told string) record.Notice {
	rig.t.Helper()
	notices := noticesOfKind(rig.t, rig.pool, told, "close-waits")
	if len(notices) != 1 {
		rig.t.Fatalf("close-waits notices on %s = %+v, want the one set-back of the done", told, notices)
	}
	return notices[0]
}

// heldDoneSetBack is what the set-back of a done that tried no move on a held merged child says
// after naming the done: the done of a writer that is not the child's owning architect.
const heldDoneSetBack = " Its pull request merged, but it stays held with its task stopped. Only the done of the architect that owns it stands it in verifying, where its checks close it, or a person closes it."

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
	if got := statusWrites(t, rig.pool, waitChild); !slices.Equal(got, want) {
		t.Fatalf("%s's status rows = %+v, want %+v: the move's testing, then the testing re-asserted over the done", waitChild, got, want)
	}
	if hold := rig.issue(waitChild).Hold; hold != nil {
		t.Fatalf("%s stands in verifying with the hold %+v, want none", waitChild, hold)
	}
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskDone, record.TaskPlace{Kind: record.PlaceMerge})
	if notice := setBack(rig, waitRoot); !strings.Contains(notice.Reason, "so its checks or a person close it") {
		t.Fatalf("the set-back = %q, want it to say that the child's checks or a person close it", notice.Reason)
	}
}

// The owning architect's done on a merged child held with its task stopped on a next change
// (record.OnNextChange) stands it in verifying at that merge as on any generation, and the take ends
// the change there, as a next change's merge in merging does (changeMerged): the clear that started
// the change deleted every pull request row that was not open, and the change follows no merge of
// #43 (followedMerge), so the merged #43 is the change's own merge. The child stands in verifying
// as an entry leaves it, at its generation with no next change open, the reason the change carried
// is marked merged, the stored wait says the change ended at #43, and the set-back tells its
// architect that its checks or a person close it.
//
// The fault it catches is a held child on a next change that its owning architect's done leaves
// held, told that no merge of the change is recorded while the change's own merge is (its control:
// stoppedMergeVerifies answering that the next change is open before it reads the merge, under which
// the child stays held).
func TestAnArchitectsDoneStandsAHeldMergedChildOnItsNextChangeInVerifying(t *testing.T) {
	t.Parallel()
	rig := heldChild(t, stoppedBeforeItsFirstStep)
	child := rig.issue(waitChild)
	child.NextChange, child.NextChanges = waitGeneration, 1
	seedIssue(t, rig.pool, child)
	var carried int64
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		carried, err = record.NewStore().PutDefect(t.Context(), tx, record.Defect{Issue: waitChild, Generation: waitGeneration - 1,
			Kind: record.DefectKindDefect, Text: "The page is blank after a save.", Role: claim.RoleArchitect, Head: headTwo, ReportedAt: rig.now,
			CarriedBy: waitGeneration})
		return err
	})
	rig.mergeChild()
	architectsDone(rig)
	rig.entryStands(waitChild, waitChildNumber, waitChildMerge, headTwo)
	if got := rig.issue(waitChild); got.Generation != waitGeneration || got.NextChange != 0 {
		t.Fatalf("%s stands at generation %d with change %d open, want %d with none: its merge ended the change", waitChild, got.Generation,
			got.NextChange, waitGeneration)
	}
	if rows := rig.defectRows(waitChild); len(rows) != 1 || rows[0].id != carried || rows[0].carriedBy != waitGeneration || !rows[0].merged ||
		rows[0].withdrawn {
		t.Fatalf("the reasons of %s = %+v, want defect %d carried by change %d and merged", waitChild, rows, carried, waitGeneration)
	}
	if ended := rig.stored(waitChild).Ended; ended == nil || ended.Generation != waitGeneration || ended.PullRequest != waitChildNumber {
		t.Fatalf("the stored wait's end = %+v, want change %d ended at #%d", ended, waitGeneration, waitChildNumber)
	}
	if notice := setBack(rig, waitRoot); !strings.Contains(notice.Reason, "so its checks or a person close it") {
		t.Fatalf("the set-back = %q, want it to say that the child's checks or a person close it", notice.Reason)
	}
}

// The owning architect's done on a child held with its task stopped on a next change, whose one
// merged pull request is the merge the change follows, leaves the child held: the change follows
// #43 (Issue.NextChangeFollows and NextChangeFollowsRepo), whose row the clear that started the
// change deleted and whose opened and merge, delivered again, wrote back (followedMerge), so the
// change has merged no pull request of its own. The change stays open at the child's generation,
// the reason it carries is not marked merged, the stored wait records no end of it, the child
// stays held with its task stopped at no act, and the set-back tells its architect that the next
// change has merged no pull request of its own.
//
// The fault it catches is a take of the merge the change follows as the change's own, which ends
// the change and marks the reasons it carries merged while it merged nothing (its control:
// stoppedMergeVerifies without its guard of a next change that merged no pull request of its own,
// under which the change ends at #43).
func TestAnArchitectsDoneLeavesAHeldChildHeldOnANextChangeThatMergedNothingOfItsOwn(t *testing.T) {
	t.Parallel()
	rig := heldChild(t, stoppedBeforeItsFirstStep)
	child := rig.issue(waitChild)
	child.NextChange, child.NextChanges = waitGeneration, 1
	child.NextChangeFollows, child.NextChangeFollowsRepo = waitChildNumber, waitRepo
	seedIssue(t, rig.pool, child)
	var carried int64
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		carried, err = record.NewStore().PutDefect(t.Context(), tx, record.Defect{Issue: waitChild, Generation: waitGeneration - 1,
			Kind: record.DefectKindDefect, Text: "The page is blank after a save.", Role: claim.RoleArchitect, Head: headTwo, ReportedAt: rig.now,
			CarriedBy: waitGeneration})
		return err
	})
	rig.mergeChild()
	architectsDone(rig)
	if got := rig.issue(waitChild); got.Generation != waitGeneration || got.NextChange != waitGeneration {
		t.Fatalf("%s stands at generation %d with change %d open, want %d with change %d still open: the change merged nothing of its own",
			waitChild, got.Generation, got.NextChange, waitGeneration, waitGeneration)
	}
	if rows := rig.defectRows(waitChild); len(rows) != 1 || rows[0].id != carried || rows[0].carriedBy != waitGeneration || rows[0].merged ||
		rows[0].withdrawn {
		t.Fatalf("the reasons of %s = %+v, want defect %d carried by change %d and not merged", waitChild, rows, carried, waitGeneration)
	}
	if ended := rig.stored(waitChild).Ended; ended != nil {
		t.Fatalf("the stored wait's end = %+v, want none: change %d merged nothing of its own", ended, waitGeneration)
	}
	staysHeld(rig, phase.Admitted, "todo", "the done")
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskStopped, record.TaskPlace{})
	if notice := setBack(rig, waitRoot); !strings.Contains(notice.Reason, "stays held with its task stopped: its next change has merged no pull request of its own.") {
		t.Fatalf("the set-back = %q, want it to say that the child stays held while its next change has merged no pull request of its own", notice.Reason)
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

// staysHeld fails the test unless the child still stands held from from for its stopped task, at
// status, the one it showed before, with no row for close-wait.md, no read of its checks and no
// testing written: nothing after stood it in verifying.
func staysHeld(rig *waitRig, from phase.Phase, status, after string) {
	rig.t.Helper()
	rig.stands(waitChild, phase.Held, status)
	if hold := rig.issue(waitChild).Hold; hold == nil || hold.From != from || hold.Reason != record.HoldTaskStopped {
		rig.t.Fatalf("%s's hold after %s = %+v, want it held from %s for its stopped task", waitChild, after, hold, from)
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
	staysHeld(rig, phase.Admitted, "todo", "its merge")
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskStopped, record.TaskPlace{})
	if got := noticesOfKind(t, rig.pool, waitChild, "pr-merged"); len(got) != 1 {
		t.Fatalf("pr-merged notices on %s = %+v, want one", waitChild, got)
	}
}

func TestAHeldTasksLastRunClosingOnMergeJoinsItsManagingTree(t *testing.T) {
	t.Parallel()
	pool, engine, root, _ := seedMergeShape(t, mergeShape{tasks: []planTask{
		atStep("a", record.TaskRunning), atMerge("b", record.TaskRunning),
	}})
	if open := openRunsNow(t, pool, root.Key); len(open) != 1 || open[0].Ref.Task().String() != "b" {
		t.Fatalf("before the merge, the open runs = %+v, want only b's merger", open)
	}
	const destination = "LEGION-850"
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		receiving := record.Issue{Key: destination, Tree: destination, Project: root.Project,
			Repo: root.Repo, GitHubRepo: root.GitHubRepo, DefaultBranch: root.DefaultBranch, Status: "todo", Generation: 1}
		if err := records.PutStanding(ctx, tx, receiving, record.PhaseCopy{Phase: phase.Admitted}); err != nil {
			return err
		}
		take := record.TakeIn{Operation: "2c5bf893-b209-40fa-bde6-bdc3dd64f071", Issue: root.Key, Tree: destination,
			Parent: destination, State: record.TakeInPending, Kind: record.TakeInKindTakeover, Issues: []string{root.Key}}
		if err := records.PutTakeIn(ctx, tx, take); err != nil {
			return err
		}
		if err := records.PutIssueManager(ctx, tx, root.Key, record.Manager{Tree: destination, ManagedAway: true, Operation: take.Operation}); err != nil {
			return err
		}
		take.State = record.TakeInTaken
		return records.SettleTakeIn(ctx, tx, take, map[string]uint64{root.Key: root.Generation})
	})
	mustSpend(t, "the person's merge of b's pull request", applyFacts(t, pool, engine)("merged-b",
		intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 45, MergeSHA: "merge-b", HeadSHA: "head-b"}))
	joined := issueOf(t, pool, engine, root.Key)
	if joined.Tree != destination || joined.Generation != root.Generation {
		t.Fatalf("after the last run closed, issue stands in %s at generation %d, want %s at %d",
			joined.Tree, joined.Generation, destination, root.Generation)
	}
}

// A done on a merged child held with its task stopped that a session of its tree writes, and that is
// not its owning architect's, moves nothing: the child's own implementer writes it, the done is set
// back as any session's write is, and the child stays held, its task stopped at no act. The
// implementer holds no architect claim, so the set-back is told on the child: it names the session,
// says the child stays held with its task stopped and that only the done of the architect that owns
// it stands it in verifying, and points to no close-wait.md, which a held child has none of.
//
// The fault it catches is a move made on the done of any session that claims the tree, each of whose
// done the daemon sets back. The implementer holds no architect claim of the tree, so the read of the
// writer's architect claim refuses the move before the owner is read (its control:
// architectsDoneSetBack without its reads of the writer's architect claim and of the owner, under
// which the implementer's done stands the child in verifying). The read of the owner alone is held by
// TestTheChildsOwnArchitectsDoneLeavesAHeldMergedChildHeld. It also catches a set-back that tells
// the writer the child's checks close it and to read its close-wait.md while nothing reads them (its
// control: architectsDoneSetBack without the notice of a done that tried no move).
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
	staysHeld(rig, phase.Admitted, "todo", "the implementer's done")
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskStopped, record.TaskPlace{})
	want := "Session session-implementer set " + waitChild + " to done, and the daemon set it back." + heldDoneSetBack
	if notice := setBack(rig, waitChild); notice.Reason != want {
		t.Fatalf("the set-back = %q, want %q", notice.Reason, want)
	}
}

// A done on a merged child held with its task stopped that an architect of its tree writes, and that
// is not its owning architect's, moves nothing: the child's own architect writes it on its own issue,
// which only an architect above it owns (record.OwnsUnder). The done is set back at the child's
// todo, the one status write queued for it, and the child stays held, its task stopped at no act.
// The set-back is told on the child's own issue, whose architect wrote the done: it says the child
// stays held with its task stopped and that only the done of the architect that owns it stands it
// in verifying, and points to no close-wait.md, which a held child has none of.
//
// The fault it catches is a move made on the done of any architect of the tree, where only the
// owning architect's done stands the child in verifying (its control: architectsDoneSetBack without
// its read of the owner, architectOwns, under which the child's own architect's done stands it in
// verifying). It also catches a set-back that tells that architect the child's checks close it and
// to read its close-wait.md while nothing reads them (its control: architectsDoneSetBack without the
// notice of a done that tried no move).
func TestTheChildsOwnArchitectsDoneLeavesAHeldMergedChildHeld(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	// seedArchitectClaimIn records the claim under the session ses.
	seedArchitectClaimIn(t, rig.pool, waitRoot, waitChild, waitGeneration, supervise.StateWorking, "")
	doneBy(rig, "ses")
	staysHeld(rig, phase.Admitted, "todo", "its own architect's done")
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskStopped, record.TaskPlace{})
	want := []record.StatusWrite{record.ReassertStatusWrite("todo", "done", 2)}
	if got := statusWrites(t, rig.pool, waitChild); !slices.Equal(got, want) {
		t.Fatalf("%s's status rows = %+v, want %+v: the daemon's todo re-asserted over the done", waitChild, got, want)
	}
	told := "The daemon set your done on " + waitChild + " back." + heldDoneSetBack
	if notice := setBack(rig, waitChild); notice.Reason != told {
		t.Fatalf("the set-back = %q, want %q", notice.Reason, told)
	}
}

// The owning architect's done on a merged child held with its task stopped while another task of its
// plan is not done leaves the child held, where its tasks put it (heldChildAfterReplan): #43, a's own
// pull request on the child's own branch, merges; task a, which merges and needs b, stays stopped at
// no act, and so does b, at its implementer's step. The set-back tells the architect why the child
// stays held and names b.
//
// The fault it catches is a move into verifying that ends only the task that merges while another
// task is stopped (its control: stoppedMergeVerifies counting a stopped task as done, under which the
// done's move into verifying fails, since the take of the merge leaves the child held).
func TestAnArchitectsDoneLeavesAHeldMergedChildHeldWhileAnotherTaskIsOpen(t *testing.T) {
	t.Parallel()
	rig := heldChildAfterReplan(t, func(rig *waitRig) {
		stop := ownersStop(t, rig.issue(waitChild), "b")
		stop.Session = "session-architect"
		mustTake(t, "the owner's stop of b", rig.fact(stop))
	})
	mergeInRun(rig)
	architectsDone(rig)
	staysHeld(rig, phase.Admitted, PhaseStatus(phase.Implementing), "the done")
	tasks := tasksOf(t, rig.pool, rig.engine, waitChild)
	assertTask(t, tasks, "a", record.TaskStopped, record.TaskPlace{})
	assertTask(t, tasks, "b", record.TaskStopped, stepPlace(1))
	if notice := setBack(rig, waitRoot); !strings.Contains(notice.Reason, "stays held with its task stopped: its plan holds tasks that are not done: b.") {
		t.Fatalf("the set-back = %q, want it to say that the child stays held while b is not done", notice.Reason)
	}
}

// The owning architect's done on a merged child held with its task stopped stands it in verifying
// though task b of its plan is not done, where b stands as merged: the child stands as in the
// attestation case (heldChildAwaitingAttestation), with b's own pull request, #45 on the child's own
// branch that b's start gave it, which b's run names; #45 then merged, so no return can change b
// and it holds neither a task that needs it nor the merge. #43 merges, and the done stands the child
// in verifying with b passed.
//
// The fault it catches is the stopped merge's read of the plan's other tasks counting b as open,
// under which the child stays held for a task nothing can return.
func TestAnArchitectsDoneStandsAHeldMergedChildInVerifyingBesideATaskThatStandsAsMerged(t *testing.T) {
	t.Parallel()
	rig := heldChildAwaitingAttestation(t, true)
	seedPR(t, rig.pool, ownPullRequestOfB(record.PullRequestMerged))
	rig.mergeChild()
	architectsDone(rig)
	rig.entryStands(waitChild, waitChildNumber, waitChildMerge, headTwo)
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "b", record.TaskPassed, stepPlace(1))
}

// The owning architect's done on a merged child held with its task stopped while another task stands
// held at its step for a failed claim leaves the child held, where its tasks put it
// (heldChildAfterReplan): the claim of b's agent fails, which holds b at its implementer's step, and
// the owner stops a where it waits. #43 merges, and the done leaves a stopped at no act and b held.
// The set-back tells the architect why the child stays held and names b.
//
// The fault it catches is a move into verifying that ends only the task that merges while another
// task is held (its control: stoppedMergeVerifies counting a held task as done).
func TestAnArchitectsDoneLeavesAHeldMergedChildHeldWhileAnotherTaskIsHeld(t *testing.T) {
	t.Parallel()
	rig := heldChildAfterReplan(t, func(rig *waitRig) {
		step := planStandingOf(t, rig.pool, rig.engine, waitChild, waitGeneration).plan.Steps["b"][0]
		mustTake(t, "the failure of b's agent's claim", rig.fact(failedClaimOf(t, waitChild, claim.RoleImplementer, step.Agent)))
	})
	mergeInRun(rig)
	architectsDone(rig)
	staysHeld(rig, phase.Admitted, PhaseStatus(phase.Implementing), "the done")
	tasks := tasksOf(t, rig.pool, rig.engine, waitChild)
	assertTask(t, tasks, "a", record.TaskStopped, record.TaskPlace{})
	assertTask(t, tasks, "b", record.TaskHeld, stepPlace(1))
	if notice := setBack(rig, waitRoot); !strings.Contains(notice.Reason, "stays held with its task stopped: its plan holds tasks that are not done: b.") {
		t.Fatalf("the set-back = %q, want it to say that the child stays held while b is not done", notice.Reason)
	}
}

// The owning architect's done on a merged child held with its task stopped while another task of its
// plan has passed its steps and waits for its attestation, neither done nor left, leaves the child
// held, where its tasks put it (heldChildAwaitingAttestation). #43 merges, and the done leaves a
// stopped and b passed. The set-back tells the architect why the child stays held and names b.
//
// The fault it catches is a move into verifying that ends only the task that merges while another
// task has passed but is not done (its control: stoppedMergeVerifies without its read of the plan's
// other tasks, under which the done stands the child in verifying at status testing).
func TestAnArchitectsDoneLeavesAHeldMergedChildHeldWhileAnotherTaskAwaitsItsAttestation(t *testing.T) {
	t.Parallel()
	rig := heldChildAwaitingAttestation(t, false)
	rig.mergeChild()
	architectsDone(rig)
	staysHeld(rig, phase.Implementing, PhaseStatus(phase.Implementing), "the done")
	tasks := tasksOf(t, rig.pool, rig.engine, waitChild)
	assertTask(t, tasks, "a", record.TaskStopped, stepPlace(1))
	assertTask(t, tasks, "b", record.TaskPassed, stepPlace(1))
	if notice := setBack(rig, waitRoot); !strings.Contains(notice.Reason, "stays held with its task stopped: its plan holds tasks that are not done: b.") {
		t.Fatalf("the set-back = %q, want it to say that the child stays held while b is not done", notice.Reason)
	}
}

// heldChildAwaitingAttestation is the held child whose run takes task attestations: task b's own
// step passed, so b stands passed on the child's own branch, waiting for the run's final
// attestation, its run naming #45, its own pull request there, open, where bOpened says so. Task a,
// which merges and needs b, started after it on a branch of its own, its join ended on b's passed
// head, its implementer's step ran with #43 as its own pull request, and its owner stopped it there.
// Its rows are written through the store in the daemon's order.
func heldChildAwaitingAttestation(t *testing.T, bOpened bool) *waitRig {
	t.Helper()
	pool := attestationPool(t)
	// The child's run started at its first phase, before either step ran, as a run of this release
	// starts (record.Store.MarkRunStarted), so it takes task attestations.
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().MarkRunStarted(t.Context(), tx, waitChild, waitGeneration, waitRoot, waitMergedAt.Add(-time.Hour), true)
	})
	needed := planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskPassed, place: stepPlace(1)}
	merges := planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"b"}, state: record.TaskRunning,
		place: stepPlace(1)}
	rig := heldChildIn(newWaitRigOn(t, pool, ""), needed, merges)
	assertAttestationRun(t, pool, waitChild, waitGeneration)
	ran := waitMergedAt.Add(-time.Hour)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		// a's start waited for the join of b, which ended on b's passed head (the workflow's taskJoined).
		if _, err := records.WaitForJoin(ctx, tx, waitChild, waitGeneration, "a", ran); err != nil {
			return err
		}
		if err := records.SetJoinedHeads(ctx, tx, waitChild, waitGeneration, "a", "joined-a", map[string]string{"b": "head-b"}); err != nil {
			return err
		}
		if err := records.SetJoinResult(ctx, tx, waitChild, waitGeneration, "a", nil, false); err != nil {
			return err
		}
		return records.SetStepWait(ctx, tx, waitChild, waitGeneration, "a", record.StepWaitNone, nil)
	})
	// a's arrival at its implementer's step showed the child in implementing's status, which its stop
	// leaves as it was.
	child := rig.issue(waitChild)
	child.Status, child.DispatchStatus = PhaseStatus(phase.Implementing), PhaseStatus(phase.Implementing)
	seedIssue(t, pool, child)
	if bOpened {
		// A run names the own pull request its branch holds at its start (record.Store.StartRun).
		seedPR(t, pool, ownPullRequestOfB(record.PullRequestOpen))
	}
	// The ended run of a's step names #43, by which the done reads the child's merge
	// (record.Store.MergeRunPullRequestRow), and b's ended run is the entry its attestation read takes.
	for _, task := range []planTask{needed, merges} {
		seedRunAt(t, pool, waitChild, waitGeneration, record.StepPlace{Task: task.id, Kind: record.PlaceStep, Place: 1},
			agentClaim(t, waitChild, task.agents[0]), record.RunEntry{Entry: 1}, ran, false)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return records.StopTask(t.Context(), tx, storedTaskID(t, tx, records, waitChild, waitGeneration, "a"), "the owner stopped it")
	})
	standAsRows(t, pool, waitChild)
	return rig
}

// ownPullRequestOfB is #45, task b's own pull request on the child's own branch, which b's start
// gave it (heldChildAwaitingAttestation), at head-b, in state.
func ownPullRequestOfB(state record.PullRequestState) record.PullRequest {
	return record.PullRequest{State: state, Issue: waitChild, Repo: waitRepo, Number: 45, Branch: claim.IssueBranch(waitChild), Base: "main",
		HeadSHA: "head-b", Failing: []string{}}
}
