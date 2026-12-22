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

// Drive each automatic close with a failing and a passing read so the test can
// distinguish bypassing the close judge from never reaching it.
func TestEachDoorToDoneOfAMergedIssueJudgesItsClose(t *testing.T) {
	t.Parallel()

	// A passing result with no merge basis cannot satisfy the close's check read.
	t.Run("a/a read: no result, then a basis of no merge, then all pass", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Merging, "retro")
		rig.mergeRoot()
		holdsItsWait(t, rig, waitRoot, "retro")
		rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
		holdsItsWait(t, rig, waitRoot, "testing")
		rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", "")))
		holdsItsWait(t, rig, waitRoot, "testing")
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
		holdsItsWait(t, rig, waitRoot, "testing")
		rig.ranOut(waitRoot, "close_read")
		rig.report(waitRoot, 1, "pass", "the check passed in production", nil)
		holdsItsWait(t, rig, waitRoot, "testing")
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
		holdsItsWait(t, rig, waitRoot, "testing")
		rig.noChange(waitRoot, waitGeneration)
		rig.withdraw(waitRoot, defect, "same as the merged fix")
		closedOnChecks(t, rig, waitRoot)
	})

	// The term of the issues beneath: a read of passing checks while a child runs, the child's leave
	// (a person's icebox), whose loop over the ancestors judges the root, a read that still holds it
	// on the iceboxed child, then a read after the child's close.
	t.Run("a/an issue beneath, its leave, then all pass", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Merging, "retro")
		rig.seedChild(waitChild, phase.Implementing, "in_progress")
		rig.mergeRoot()
		rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: waitChild, Status: "in_progress"}}, passing("c-after", waitRootMerge)))
		holdsItsWait(t, rig, waitRoot, "retro")
		rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.updated", Status: "icebox", Title: waitChild, Parent: waitRoot, Rank: "V"})
		holdsItsWait(t, rig, waitRoot, "retro")
		rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: waitChild, Status: "icebox"}}, passing("c-after", waitRootMerge)))
		holdsItsWait(t, rig, waitRoot, "retro")
		rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: waitChild, Status: "done"}}, passing("c-after", waitRootMerge)))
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
		holdsItsWait(t, rig, waitRoot, "testing")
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
		holdsItsWait(t, rig, waitChild, "testing")
		rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
		closedOnChecks(t, rig, waitChild)
	})

	t.Run("a/the close of a member whose root left the workflow", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		seedDoneWaitRoot(t, rig)
		rig.seedChild(waitChild, phase.Merging, "retro")
		rig.mergeChild()
		holdsItsWait(t, rig, waitChild, "retro")
		rig.read(waitChild, answerOf(waitChild, nil, noResult("c-after", waitChildMerge)))
		holdsItsWait(t, rig, waitChild, "testing")
		rig.read(waitChild, answerOf(waitChild, nil, passing("c-after", waitChildMerge)))
		closedOnChecks(t, rig, waitChild)
	})

	// Even a counted passing read cannot close an issue at its merge. The controller's
	// tick must judge the read separately.
	for _, tree := range []struct {
		name    string
		key     string
		seed    func(*testing.T, *waitRig)
		merge   func(*waitRig)
		mergeAt string
	}{
		{name: "a running tree", key: waitRoot, seed: func(_ *testing.T, rig *waitRig) { rig.seedRoot(phase.Merging, "retro") },
			merge: (*waitRig).mergeRoot, mergeAt: waitRootMerge},
		{name: "a stopped tree", key: waitChild, seed: func(t *testing.T, rig *waitRig) {
			seedDoneWaitRoot(t, rig)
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
				holdsItsWait(t, rig, tree.key, "retro")
			})
			t.Run("its close waits for nothing", func(t *testing.T) {
				t.Parallel()
				rig := newWaitRig(t, "")
				tree.seed(t, rig)
				readStampedAfter(t, rig, tree.key, answerOf(tree.key, nil, passing("c-after", tree.mergeAt)))
				tree.merge(rig)
				holdsItsWait(t, rig, tree.key, "retro")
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

	// A person's park ends the wait without recording a check pass.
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

func holdsItsWait(t *testing.T, rig *waitRig, key, status string) {
	t.Helper()
	rig.stands(key, phase.Verifying, status)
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
// counts where it began after the entry into verifying (record.CloseFacts.ReadCounts).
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

func seedDoneWaitRoot(t *testing.T, rig *waitRig) {
	t.Helper()
	seedAt(t, rig.pool, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: "root", Phase: phase.Done, Generation: waitGeneration, Status: "done", DispatchStatus: "done", Rank: "U", LastDispatchSeq: 1}, phase.Done)
}

// The census covers workflow, admission's issue writer, and the workflow core's adapter.
// Classes: (a) the automatic close through judgeCloseNoting, (b) a leave through an authorized
// status or close_root, and (n) a site that does not close an issue in verifying.
var closeDoorSites = map[string]string{
	"judgeClose: judgeCloseNoting":                 "a: common close judge",
	"waitNamesDefects: judgeCloseNoting":           "a: judge reached after a defect withdrawal",
	"judgeCloseNoting: closeOnChecks":              "a: judge found no outstanding terms",
	"closeOnChecks: TriggerChecksPassed":           "a: select and apply the verifying-to-done row",
	`closeOnChecks: leave("done")`:                 "a: publish the checked close",
	"TableOf: TriggerChecksPassed":                 "a: the only row out of verifying",
	"arrive: TriggerChecksPassed":                  "a: a checked close ends the whole plan",
	"arrive: endTasks(to, record.DoneStatus)":      "a: end every task at its own place",
	"arrive: moveTask(to, state)":                  "n: a phase move, including a step of a line with no merge",
	"putScopeAt: OwnState = record.IssueStateNone": "n: leave an open next change to its judge",
	"putScopeAt: OwnState = record.IssueVerifying": "n: the last non-merging task finished after another task merged",
	`transitionReporting: leave("done")`:           "n: the shared task writer found no merge or open change",
	"takeHeldTaskMerge: MoveTask(record.TaskDone)": "n: a held issue's task merged alone; the issue stays held, its close untaken",

	"moveTask: MoveTask(state)":                                 "stored task move from the engine",
	"putStanding: PutStanding":                                  "persist the phase selected by the engine",
	"PutTaskStanding: putScopeWithFinish":                       "route the core's task completion through the same writer as arrive",
	"workflowcore.Save: PutTaskStanding":                        "derive the issue standing after the core's task move",
	"workflowcore.Save: WriteIssue":                             "clear an owed merger completion without completing a task",
	"workflowcore.saveTasks: MoveTask(recordState(task.State))": "persist the core's task move before Save derives the issue standing",

	// (b) A leave through a Dispatch status or close_root is not a check pass.
	"dispatchIssue: leave(fact.Status)":                  "b: after the writer and wait checks",
	"leaveSteps: endTaskWithLeave":                       "b: end a child's task",
	"stopTree: endTaskWithLeave":                         "b: end the root's task",
	"leaveUnderOperator: endTaskWithLeave":               "b: leave a root of the operator's tree",
	"endTaskWithLeave: endTasks(phase.Done, status)":     "b: end the tasks on leave",
	"endTasks: moveTask(to, leaveState(s.walk, status))": "b: move to done on leave or verifying when a change ends",
	"endTasks: OwnState = s.issue.OwnState":              "b: take the state computed by moveTask",
	"endTasks: OwnState = record.IssueStateNone":         "b: clear each task scope's own state before its move recomputes it",
	`closeRoot: leave("done")`:                           "b: a root close is refused after the merge",
	// (n) No write of done for an issue in verifying.
	"LeaveUnslotted: leave(root.Status)":                        "n: cannot leave an unslotted root in verifying",
	"endChange: endTasks(phase.Verifying, record.DoneStatus)":   "n: put the issue back in verifying",
	"finishAttested: moveTask(phase.Done, record.TaskDone)":     "n: mark a task done at the merge gate, never close from verifying",
	"goBack: moveTask(to, record.TaskRunning)":                  "n: a running task cannot derive done",
	"holdForChildren: moveTask(to, record.TaskRunning)":         "n: a running task waits for children",
	"holdFirstStep: moveTask(first, record.TaskRunning)":        "n: a running task waits at its first step",
	"startAtFirstStep: moveTask(first, record.TaskRunning)":     "n: a task starts running",
	"stopTask: moveTask(from, record.TaskRunning)":              "n: the task remains in its assigned phase",
	"waitAtNoAct: moveTask(phase.Admitted, record.TaskWaiting)": "n: the task has not started",
	"moveTask: OwnState = own":                                  "the shared writer; done comes only from a move to done",
	"moveIntoTree: OwnState = record.IssueDone":                 "n: forget a prior run while adopting an unstarted issue",
	"StartNextChange: OwnState = record.IssueAdmitted":          "n: admit the next generation",
	"enterChild: OwnState: record.IssueAdmitted":                "n: admit a new child",
	"admit.putNewRoot: OwnState: record.IssueAdmitted":          "n: admit a new root",
	"admit.readmit: OwnState = record.IssueAdmitted":            "n: admit a later generation",
	"admit.promoteHolds: OwnState = record.IssueAdmitted":       "n: resume a root that awaited a person",
}

// The writes that can stand an issue in done are the listed ones, each classified: a new write, or
// a write changed, fails here until it is classified, and a classified write that is gone fails as
// stale. The control plants a move to done and a write of the own state outside the judge in a file
// of its own, and the reading names both as unclassified.
func TestTheWritesOfDoneAreTheClassifiedOnes(t *testing.T) {
	t.Parallel()
	sources := map[string]string{filepath.Join("..", "admit", "admit.go"): ""}
	for _, dir := range []string{".", filepath.Join("..", "corerun", "workflowcore")} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		before := len(sources)
		for _, file := range files {
			if !strings.HasSuffix(file, "_test.go") {
				sources[file] = ""
			}
		}
		if len(sources) == before {
			t.Fatalf("no production Go files found in %s", dir)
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
	t.Run("control: a second task state write in the core adapter is named", func(t *testing.T) {
		t.Parallel()
		planted := doneSites(t, map[string]string{filepath.Join("..", "corerun", "workflowcore", "save.go"): `package workflowcore
func (c Core) saveTasks() error {
	return c.store.MoveTask(ctx, tx, l.task.ID, l.taskPlace(task.At), record.TaskDone)
}`})
		unclassified, _ := classifySites(planted)
		want := []string{"workflowcore.saveTasks: MoveTask(record.TaskDone)"}
		if !slices.Equal(unclassified, want) {
			t.Fatalf("unclassified writes of the planted core writer = %q, want %q", unclassified, want)
		}
	})
	t.Run("control: a core snapshot is not an issue write", func(t *testing.T) {
		t.Parallel()
		planted := doneSites(t, map[string]string{filepath.Join("..", "corerun", "workflowcore", "load.go"): `package workflowcore
func (c Core) Load() error {
	_ = workflow.State{OwnState: string(issue.OwnState)}
	return c.flow.WriteIssue(ctx, tx, record.Issue{OwnState: record.IssueDone})
}`})
		unclassified, _ := classifySites(planted)
		want := []string{"workflowcore.Load: OwnState: record.IssueDone", "workflowcore.Load: WriteIssue"}
		if !slices.Equal(unclassified, want) {
			t.Fatalf("unclassified writes of the planted core load = %q, want %q", unclassified, want)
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
		coreWriter := prefix == "workflowcore." || filepath.Base(name) == "core_doors.go"
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			at := prefix + fn.Name.Name
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if site := doneSite(node, coreWriter); site != "" {
					sites = append(sites, at+": "+site)
				}
				return true
			})
		}
	}
	slices.Sort(sites)
	return sites
}

// doneSite describes a node that can stand an issue in done, and returns "" otherwise.
func doneSite(node ast.Node, coreWriter bool) string {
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
		case "MoveTask":
			return fmt.Sprintf("MoveTask(%s)", arg(n, 4))
		case "PutTaskStanding", "PutStanding":
			return sel.Sel.Name
		case "putScope", "putScopeAt", "putScopeWithFinish", "putStanding", "WriteIssue":
			if coreWriter {
				return sel.Sel.Name
			}
		case "endTasks":
			return fmt.Sprintf("endTasks(%s, %s)", arg(n, 3), arg(n, 4))
		case "leave":
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == "e" {
				return fmt.Sprintf("leave(%s)", arg(n, 3))
			}
		case "endTaskWithLeave", "judgeCloseNoting", "closeOnChecks":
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
	case *ast.CompositeLit:
		// A core snapshot copies the recorded state. It does not write the issue.
		if coreWriter && n.Type != nil && types.ExprString(n.Type) == "workflow.State" {
			return ""
		}
		for _, elt := range n.Elts {
			if field, ok := elt.(*ast.KeyValueExpr); ok {
				if key, ok := field.Key.(*ast.Ident); ok && key.Name == "OwnState" {
					return "OwnState: " + types.ExprString(field.Value)
				}
			}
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
	mustTake(t, "b's final test report", rig.fact(intake.HandoffComplete{
		Issue: waitRoot, Generation: waitGeneration, Task: "b", Role: claim.RoleTester, Claim: tester, Entry: 1,
		Verdict: "pass", Commit: headTwo, Summary: "Tests passed.", HandoffRecord: "b-tested", HandoffVersion: 1,
	}))
	holdsItsWait(t, rig, waitRoot, status)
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
	holdsItsWait(t, rig, waitRoot, "testing")
	if ended := rig.stored(waitRoot).Ended; ended == nil || ended.Generation != changeGeneration || ended.PullRequest != 0 {
		t.Fatalf("the stored wait's end = %+v, want change %d ended without a pull request", ended, changeGeneration)
	}
	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	closedOnChecks(t, rig, waitRoot)
}
