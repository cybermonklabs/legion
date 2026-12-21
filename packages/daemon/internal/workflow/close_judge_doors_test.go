package workflow

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"go/types"
	"maps"
	"path/filepath"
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

// The doors of a merged issue's close: an issue whose pull request merged closes by itself only
// where every agreed check passed, and a person's close is no such close. An issue in verifying
// stands in done once its own state is done (derivedStanding), and the one automatic writer of that
// is closeOnChecks, which judgeCloseNoting alone calls, where the close waits for nothing
// (record.CloseWait.Done) and the boot has taken the links. Each case drives one door with a close
// that still waits and asserts the issue stays in verifying with no done written; each door of the
// automatic close is then driven with a close that waits for nothing, and closes, so every case can
// fail. The merge enters verifying whatever the close waits for, in a lingering tree too, and
// writes no done itself (Close.Doors.decide, Close.Faults.MergeCloses). A person's done and a
// person's backlog end the wait as a person's acts, never marked as a close on the checks.
func TestEachDoorToDoneOfAMergedIssueJudgesItsClose(t *testing.T) {
	t.Parallel()

	// The automatic close in a tree that does not linger (closeOnChecks's arrive and leave), on a
	// read of the checks: a check with no result, a check whose basis is no merge of the issue
	// (Unread), then every check passing.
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

	// The production term: a read of passing checks while the production check the read opens is
	// still open, then the check's pass, whose close queues the read that closes the issue.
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

	// The defect term: a read of passing checks while a reported defect is open (the merger's
	// completion is owed, so the defect starts no change), then the owner's withdrawal, which judges
	// the close (waitNamesDefects, judgeCloseNoting with the withdrawal).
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

	// The term of the issues beneath: a read of passing checks while a child runs, the child's leave
	// (a person's icebox), whose loop over the ancestors judges the root, then a read after it.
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

	// The controller's tick judges each issue in verifying on the read it holds
	// (judgeEachOnChecks): with a check that has no result, it closes nothing.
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

	// D16 door 7: the owning architect's done on a merged child is set back and judges the close
	// (setBackAndJudge), which a check with no result keeps waiting.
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

	// The automatic close in a lingering tree (closeOnChecks's closeLingeringMember).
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

	// The merge of a tree that does not linger (the table's one row out of merging) and of a
	// lingering one (takeMerge's own move): it enters verifying even where a read stamped after the
	// merge already passes every check, and closes nothing itself. The controller's tick after it
	// judges that read and closes the issue through the judge (closeOnChecks), which marks the close
	// on its checks. Against the merge's old row into done, guarded on that same predicate read at
	// the merge, the second case fails.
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

	// D16 door 6: a person's done closes an issue whose close still waits, as a person's act: the
	// person wrote it in Dispatch, so the daemon writes no done, and nothing marks a close on the
	// checks.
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

	// A person's backlog, icebox or triage of a root or a child whose close waits in verifying takes
	// it out of the workflow (beginLinger for the root, leave for the child), with no judge: the
	// record stands at done under the status the person wrote, no done is written, and nothing marks
	// a close on the checks, so the act records no pass.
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

// holdsItsWait fails the test unless key stands in verifying with the status testing, no done
// written for it and no close on its checks marked: what a door leaves where the close of a merged
// issue waits for something.
func holdsItsWait(t *testing.T, rig *waitRig, key string) {
	t.Helper()
	rig.stands(key, phase.Verifying, "testing")
	if got := rig.statusWrites(key, record.DoneStatus); got != 0 {
		t.Fatalf("%s's done status writes = %d, want none while its close waits", key, got)
	}
	notClosedByItself(t, rig, key)
}

// endedByAnAct fails the test unless key stands at done with no done written by the daemon and no
// close on its checks marked: what a person's own status leaves.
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

// notClosedByItself fails the test unless key carries no mark of a close on its checks
// (issues.closed_on_checks_at), which closeOnChecks alone writes.
func notClosedByItself(t *testing.T, rig *waitRig, key string) {
	t.Helper()
	if at := rig.issue(key).ClosedOnChecksAt; at != nil {
		t.Fatalf("%s is marked closed on its checks at %s, want no such mark", key, at)
	}
}

// readStampedAfter stores, as key's newest read of its checks, one that began an hour after the
// clock's moment and answered answer: a merge applied before that moment counts it, since a read
// counts where it began after the entry into verifying (record.CloseFacts' freshAnswer).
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

// seedLingeringWaitRoot records the rig's root closed, its tree lingering for an hour.
func seedLingeringWaitRoot(t *testing.T, rig *waitRig) {
	t.Helper()
	until := rig.now.Add(time.Hour)
	seedAt(t, rig.pool, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: "root", Phase: phase.Done, Generation: waitGeneration, Status: "done", DispatchStatus: "done", Rank: "U", LingerUntil: &until, LastDispatchSeq: 1}, phase.Done)
}

// closeDoorSites is each write of this package's own source (its test files left out) and of
// admission's admit.go that can stand an issue in done, by its class. An issue
// in verifying stands in done once its own state is done (derivedStanding, ownStateOf), so the
// writes are each move of a task (moveTask, with the phase and the state it names), each write of
// an issue's own state, each leave and end of tasks, and the close's own calls and its trigger.
// Classes: (a) the automatic close, reached through judgeCloseNoting alone; (b) a leave, reached
// from a person's status in Dispatch, from the owning architect's on a child whose close does not
// wait, or from close_root, refused for a merged root (closeWaitDoor sets back every other writer's
// status out of the workflow on an issue whose close waits:
// TestNoAgentsStatusEndsTheCloseWaitOfAMergedChild); (n) no write of done for an issue in verifying,
// with why. The merge writes no done (Close.Faults.MergeCloses): it enters verifying.
var closeDoorSites = map[string]string{
	// (a) The automatic close: judgeClose and the withdrawal's judge reach judgeCloseNoting, which
	// calls closeOnChecks only where the wait is done and the boot has taken the links
	// (close_wait.go:1237-1243); every event that changes an input calls judgeClose.
	"judgeClose: judgeCloseNoting":                            "a: close_wait.go:1206",
	"waitNamesDefects: judgeCloseNoting":                      "a: defects.go:273",
	"judgeCloseNoting: closeOnChecks":                         "a: close_wait.go:1243",
	"closeOnChecks: TriggerChecksPassed":                      "a: close_wait.go:1461, 1473, the row out of verifying and the arrive on it",
	"closeOnChecks: closeLingeringMember":                     "a: close_wait.go:1471, a lingering tree",
	`closeOnChecks: leave("done")`:                            "a: close_wait.go:1477, a tree that does not linger",
	"closeLingeringMember: TriggerChecksPassed":               "a: close_wait.go:1492",
	"closeLingeringMember: moveTask(row.To, record.TaskDone)": "a: close_wait.go:1495",
	"TableOf: TriggerChecksPassed":                            "a: table.go:189, the one row out of verifying",
	// arrive's target is done from closeOnChecks (a) and from transitionReporting's row into done of
	// the last step of a line with no merge (no merged issue). Its other callers (EnterStep,
	// enterVerifying, holdBeforeRetro, startReady, returnAttested) name a phase of a line or
	// verifying.
	"arrive: moveTask(to, state)":                  "a: engine_transition.go:388, or a line with no merge",
	"arrive: OwnState = record.IssueVerifying":     "n: the last non-merging task finished after another task merged",
	"arrive: TriggerChecksPassed":                  "a: a successful close judge can move to done; a last task after a merge cannot",
	`transitionReporting: leave("done")`:           "n: arrive has checked that this generation has no merge",
	"takeMerge: moveTask(row.To, record.TaskDone)": "n: pullrequest.go:1587, the merge's move into verifying in a lingering tree",
	// (b) A leave: a status out of the workflow written in Dispatch (dispatchIssue), by a person
	// (D16 door 6), the operator's set_status among them, or by the owning architect on a child whose
	// close does not wait (owningArchitectsMove); and close_root.
	"dispatchIssue: leave(fact.Status)":                  "b: engine_dispatch.go:294",
	"leave: endTaskWithLeave":                            "b: linger.go:230, a child",
	"beginLinger: endTaskWithLeave":                      "b: linger.go:1032, a root",
	"leaveUnderOperator: endTaskWithLeave":               "b: linger.go:550, a root under the operator's tree (D16 door 11)",
	"endTaskWithLeave: endTasks(phase.Done, status)":     "b: linger.go:439",
	"endTasks: moveTask(to, leaveState(s.walk, status))": "b: linger.go:461, done from endTaskWithLeave, verifying from endChange",
	"endTasks: OwnState = s.issue.OwnState":              "b: linger.go:466, moveTask's own state copied",
	`closeRoot: leave("done")`:                           "b: close_root.go:77, refused CLOSE_AFTER_MERGE in verifying (close_root.go:101-110, close_wait.go:1833)",
	// (n) No write of done for an issue in verifying.
	"LeaveUnslotted: leave(root.Status)":                        "n: linger.go:566, never for verifying (admit.go:4130)",
	"endChange: endTasks(phase.Verifying, record.DoneStatus)":   "n: next_change.go:579, enters verifying",
	"finishAttested: moveTask(phase.Done, record.TaskDone)":     "n: attestation.go:148, a passed task alone, reached from the merge gate (mergeAttested), never from verifying",
	"goBack: moveTask(to, record.TaskRunning)":                  "n: awaiting_children.go:1057, a running state never derives done (line.go:529)",
	"holdForChildren: moveTask(to, record.TaskRunning)":         "n: awaiting_children.go:486",
	"holdFirstStep: moveTask(first, record.TaskRunning)":        "n: tasks.go:237",
	"startAtFirstStep: moveTask(first, record.TaskRunning)":     "n: plan_stop.go:519",
	"stopTask: moveTask(from, record.TaskRunning)":              "n: plan_stop.go:89",
	"waitAtNoAct: moveTask(phase.Admitted, record.TaskWaiting)": "n: plan_stop.go:590",
	"moveTask: OwnState = own":                                  "the one writer: line.go:522, 558, done only for a move to done (ownStateOf)",
	"moveIntoTree: OwnState = record.IssueDone":                 "n: adopt.go:354, at the next generation, of a member at admitted or a root that never ran (adopt.go:45-50, 81)",
	"StartNextChange: OwnState = record.IssueAdmitted":          "n: next_change.go:148, at the next generation",
	"enterChild: OwnState: record.IssueAdmitted":                "n: engine_children.go:198, a new record",
	"admit.putNewRoot: OwnState: record.IssueAdmitted":          "n: admit.go:1692, a new record",
	"admit.readmit: OwnState = record.IssueAdmitted":            "n: admit.go:2285, at the next generation (admit.go:2303)",
	"admit.promoteHolds: OwnState = record.IssueAdmitted":       "n: admit.go:3655, the resume of a root that waited on a person at admitted",
}

// The writes that can stand an issue in done are the listed ones, each classified: a new write, or
// a write changed, fails here until it is classified, and a classified write that is gone fails as
// stale. The control plants a move to done and a write of the own state outside the judge in a file
// of its own, and the reading names both as unclassified.
func TestTheWritesOfDoneAreTheClassifiedOnes(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	sources := map[string]string{filepath.Join("..", "admit", "admit.go"): ""}
	for _, file := range files {
		if !strings.HasSuffix(file, "_test.go") {
			sources[file] = ""
		}
	}
	sites := doneSites(t, sources)
	unclassified, stale := classifySites(sites)
	for _, site := range unclassified {
		t.Errorf("unclassified write that can stand an issue in done: %q", site)
	}
	for _, site := range stale {
		t.Errorf("classified write no longer in the source: %q", site)
	}
	t.Logf("writes read: %d, classified: %d", len(sites), len(sites)-len(unclassified))

	t.Run("control: a door planted outside the judge is named", func(t *testing.T) {
		t.Parallel()
		planted := doneSites(t, map[string]string{"planted.go": `package workflow
func (e *Engine) plantedClose(ctx context.Context, tx pgx.Tx, s TaskScope) error {
	s.issue.OwnState = record.IssueDone
	return e.moveTask(ctx, tx, &s, phase.Done, s.walk.Place, record.TaskDone)
}`})
		unclassified, _ := classifySites(planted)
		want := []string{"plantedClose: OwnState = record.IssueDone", "plantedClose: moveTask(phase.Done, record.TaskDone)"}
		if !slices.Equal(unclassified, want) {
			t.Fatalf("unclassified writes of the planted door = %q, want %q", unclassified, want)
		}
	})
	t.Run("control: a second dispatch leave cannot reuse the existing classification", func(t *testing.T) {
		t.Parallel()
		planted := doneSites(t, map[string]string{"engine_dispatch.go": `package workflow
func (e *Engine) dispatchIssue() error {
	if bypass {
		return e.leave(ctx, tx, *issue, fact.Status, movedBy(fact))
	}
	e.closeWaitDoor(ctx, tx, *issue, fact)
	return e.leave(ctx, tx, *issue, fact.Status, movedBy(fact))
}`})
		unclassified, _ := classifySites(planted)
		want := []string{"dispatchIssue: leave(fact.Status)"}
		if !slices.Equal(unclassified, want) {
			t.Fatalf("unclassified writes of the planted duplicate = %q, want %q", unclassified, want)
		}
	})
}

// classifySites consumes one classification per actual occurrence.
func classifySites(sites []string) (unclassified, stale []string) {
	unused := make(map[string]int, len(closeDoorSites))
	for site := range closeDoorSites {
		unused[site] = 1
	}
	// The close selects and applies its row. The task move assigns the state with and without plan rows.
	unused["closeOnChecks: TriggerChecksPassed"]++
	unused["moveTask: OwnState = own"]++
	for _, site := range sites {
		if unused[site] == 0 {
			unclassified = append(unclassified, site)
		} else {
			unused[site]--
		}
	}
	for _, site := range slices.Sorted(maps.Keys(unused)) {
		for range unused[site] {
			stale = append(stale, site)
		}
	}
	return unclassified, stale
}

// doneSites reads each of sources (a path to its source, "" to read the file at the path) and
// answers each write in it that can stand an issue in done, as "function: write", sorted, with the
// package's directory before the function for a file outside this package.
func doneSites(t *testing.T, sources map[string]string) []string {
	t.Helper()
	fset := gotoken.NewFileSet()
	var sites []string
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		var src any
		if sources[name] != "" {
			src = sources[name]
		}
		parsed, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		prefix := ""
		if dir := filepath.Dir(name); dir != "." {
			prefix = filepath.Base(dir) + "."
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			at := prefix + fn.Name.Name
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if site := doneSite(node); site != "" {
					sites = append(sites, at+": "+site)
				}
				return true
			})
		}
	}
	slices.Sort(sites)
	return sites
}

// doneSite is the write node is, where it is one that can stand an issue in done, and "" otherwise.
func doneSite(node ast.Node) string {
	arg := func(call *ast.CallExpr, at int) string {
		if at < len(call.Args) {
			return types.ExprString(call.Args[at])
		}
		return "?"
	}
	switch n := node.(type) {
	case *ast.CallExpr:
		sel, ok := n.Fun.(*ast.SelectorExpr)
		if !ok {
			return ""
		}
		switch sel.Sel.Name {
		case "moveTask":
			return fmt.Sprintf("moveTask(%s, %s)", arg(n, 3), arg(n, 5))
		case "endTasks":
			return fmt.Sprintf("endTasks(%s, %s)", arg(n, 3), arg(n, 4))
		case "leave":
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == "e" {
				return fmt.Sprintf("leave(%s)", arg(n, 3))
			}
		case "endTaskWithLeave", "judgeCloseNoting", "closeOnChecks", "closeLingeringMember":
			return sel.Sel.Name
		}
	case *ast.AssignStmt:
		for i, lhs := range n.Lhs {
			if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "OwnState" {
				rhs := n.Rhs[0]
				if len(n.Rhs) == len(n.Lhs) {
					rhs = n.Rhs[i]
				}
				return "OwnState = " + types.ExprString(rhs)
			}
		}
	case *ast.KeyValueExpr:
		if key, ok := n.Key.(*ast.Ident); ok && key.Name == "OwnState" {
			return "OwnState: " + types.ExprString(n.Value)
		}
	case *ast.Ident:
		if n.Name == "TriggerChecksPassed" {
			return "TriggerChecksPassed"
		}
	}
	return ""
}

// Out of verifying the table holds one row, the close on the checks into done, in every line that
// merges; out of merging on the merge it holds one row too, into verifying, which every snapshot
// takes: no row of the merge writes done (Close.Faults.MergeCloses). A line with no merge holds
// neither.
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
	// Seed the two task walks directly. seedRoot would add a third, default task at merging.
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
	taskMovesRaw(t, rig.pool, rig.engine, waitRoot, "b", TriggerTesterPassed, "")
	holdsItsWait(t, rig, waitRoot)
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitRoot), "b", record.TaskDone, testPlace)
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	closedOnChecks(t, rig, waitRoot)
}
