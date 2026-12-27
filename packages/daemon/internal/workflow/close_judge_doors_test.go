package workflow

import (
	"context"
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
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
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

var closeDoorSites = map[string]string{
	"judgeClose: judgeCloseNoting":                              "a: common close judge",
	"waitNamesDefects: judgeCloseNoting":                        "a: judge reached after a defect withdrawal",
	"judgeCloseNoting: closeOnChecks":                           "a: judge found no outstanding terms",
	"closeOnChecks: TriggerChecksPassed":                        "a: select and apply the verifying-to-done row",
	"closeOnChecks: closeLingeringMember":                       "a: publish the checked close in a lingering tree",
	`closeOnChecks: leave("done")`:                              "a: publish the checked close in a running tree",
	"closeLingeringMember: TriggerChecksPassed":                 "a: select the verifying-to-done row for a lingering tree member",
	"closeLingeringMember: endTasks(row.To, record.DoneStatus)": "a: end the member's tasks with that row's close",
	"TableOf: TriggerChecksPassed":                              "a: the only row out of verifying",
	"arrive: moveTask(to, state)":                               "a: apply a checked close or finish a step of a line with no merge",
	"putScopeAt: OwnState = record.IssueStateNone":              "n: leave an open next change to its judge",
	"putScopeAt: OwnState = record.IssueVerifying":              "n: the last non-merging task finished after another task merged",
	`transitionReporting: leave("done")`:                        "n: the shared task writer found no merge or open change",
	"takeMerge: moveTask(row.To, record.TaskDone)":              "n: taken merge enters verifying in a lingering tree",

	"moveTask: MoveTask(state)":                                 "stored task move from the engine",
	"putStanding: PutStanding":                                  "persist the phase selected by the engine",
	"PutTaskStanding: putScopeWithFinish":                       "route the core's task completion through the same writer as arrive",
	"workflowcore.Save: PutTaskStanding":                        "derive the issue standing after the core's task move",
	"workflowcore.Save: PutStanding":                            "persist an owed merger completion without completing a task",
	"workflowcore.saveTasks: MoveTask(recordState(task.State))": "persist the core's task move before Save derives the issue standing",
	"adjustChangedMerges: MoveTask(record.TaskRunning)":         "n: reopen the merge gate for a task newly selected to deliver",
	"adjustChangedMerges: MoveTask(state)":                      "n: settle a task whose merge was removed by the accepted plan",

	"dispatchIssue: leave(fact.Status)":                         "b: after the writer and wait checks",
	"leaveSteps: endTaskWithLeave":                              "b: end a child's task",
	"beginLinger: endTaskWithLeave":                             "b: end the root's task",
	"leaveUnderOperator: endTaskWithLeave":                      "b: leave a root of the operator's tree",
	"endTaskWithLeave: endTasks(phase.Done, status)":            "b: end the tasks on leave",
	"endTasks: moveTask(to, leaveState(s.walk, status))":        "b: move to done on leave or verifying when a change ends",
	"endTasks: OwnState = s.issue.OwnState":                     "b: take the state computed by moveTask",
	"endTasks: OwnState = record.IssueStateNone":                "b: clear each task scope's own state before its move recomputes it",
	`closeRoot: leave("done")`:                                  "b: a root close is refused after the merge",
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
	"leave: leave(status)":                                      "the shared leave; it hands its caller's status to leaveCutting",
	"moveIntoTree: OwnState = record.IssueDone":                 "n: forget a prior run while adopting an unstarted issue",
	"StartNextChange: OwnState = record.IssueAdmitted":          "n: admit the next generation",
	"enterChild: OwnState: record.IssueAdmitted":                "n: admit a new child",
	"admit.putNewRoot: OwnState: record.IssueAdmitted":          "n: admit a new root",
	"admit.readmit: OwnState = record.IssueAdmitted":            "n: admit a later generation",
	"admit.promoteHolds: OwnState = record.IssueAdmitted":       "n: resume a root that awaited a person",
	"workflowcore.Load: OwnState: string(issue.OwnState)":       "n: the core's load copies the record's own state into its State; it writes no issue",
}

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
}

func classifySites(sites []string) (unclassified, stale []string) {
	unused := make(map[string]int, len(closeDoorSites))
	for site := range closeDoorSites {
		unused[site] = 1
	}
	unused["closeOnChecks: TriggerChecksPassed"]++
	unused["moveTask: OwnState = own"]++
	unused["putScopeAt: OwnState = record.IssueStateNone"]++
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
		case "leave", "leaveCutting":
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
	rig := lastNonMergingTaskFinishedAfterMerge(t)
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	closedOnChecks(t, rig, waitRoot)
}

func lastNonMergingTaskFinishedAfterMerge(t *testing.T) *waitRig {
	t.Helper()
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
	return rig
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

func TestTwoTaskDeliveriesWaitForTheLastWorkerTheLinkedBranchReadAndBothMergeChecks(t *testing.T) {
	t.Parallel()
	for firstPass, name := range []string{"only the earlier merge passes", "only the later merge passes"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			replayTwoTaskDeliveries(t, firstPass, deliveryUninterrupted)
		})
	}
}

func TestAMergerReportDoesNotSkipTheQueuedLinkedBranchRead(t *testing.T) {
	t.Parallel()
	replayTwoTaskDeliveries(t, 0, deliveryReportBeforeBranchAnswer)
}

func TestTwoTaskDeliveriesSurviveABootBetweenMerges(t *testing.T) {
	t.Parallel()
	replayTwoTaskDeliveries(t, 0, deliveryBootBetweenMerges)
}

func TestAMergeIntoAnotherBranchDoesNotReleaseItsDependent(t *testing.T) {
	t.Parallel()
	replayTwoTaskDeliveries(t, 0, deliveryOffDefaultBranch)
}

func TestTheSameMergeCanCompleteItsMissingDeliveryEvidence(t *testing.T) {
	t.Parallel()
	t.Run("missing base", func(t *testing.T) {
		replayTwoTaskDeliveries(t, 0, deliveryMissingBase)
	})
	t.Run("missing merge commit", func(t *testing.T) {
		replayTwoTaskDeliveries(t, 0, deliveryMissingMergeCommit)
	})
}

type deliveryReplay uint8

const (
	deliveryUninterrupted deliveryReplay = iota
	deliveryReportBeforeBranchAnswer
	deliveryBootBetweenMerges
	deliveryOffDefaultBranch
	deliveryMissingBase
	deliveryMissingMergeCommit
)

func replayTwoTaskDeliveries(t *testing.T, firstPass int, schedule deliveryReplay) {
	t.Helper()
	const left, right, follow = "left", "right", "follow"
	const followRole claim.Role = "follow-check"
	rig := newWaitRigOn(t, attestationPool(t), claim.RoleTester)
	root := stepRootIssue(t, rig.pool, waitRoot, phase.Retro, waitGeneration)
	mergePlace, retroPlace, followPlace := record.TaskPlace{Kind: record.PlaceMerge}, record.TaskPlace{Kind: record.PlaceRetro}, stepPlace(1)
	leftBranch := claim.IssueBranch(waitRoot)
	rightBranch := claim.TaskBranchOfGive(waitRoot, right, 1)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		version := record.PlanVersion{Issue: waitRoot, Generation: waitGeneration, Version: 1, ArtifactID: "separate-deliveries",
			Source: record.PlanSourceOwner, GivenBy: claim.Token(treeRoleToken(t, waitRoot, claim.RoleArchitect)), GivenAt: waitMergedAt.Add(-time.Hour)}
		tasks := []record.PlanTask{
			{Issue: waitRoot, Generation: waitGeneration, PlanVersion: 1, Task: left, BlockText: "Deliver the first change.",
				Merges: true, State: record.TaskRunning, Place: mergePlace},
			{Issue: waitRoot, Generation: waitGeneration, PlanVersion: 1, Task: right, BlockText: "Deliver the independent change.",
				Merges: true, State: record.TaskRunning, Place: retroPlace},
			{Issue: waitRoot, Generation: waitGeneration, PlanVersion: 1, Task: follow, BlockText: "Read the first delivered change.",
				Needs: []string{left}, State: record.TaskWaiting},
		}
		steps := []record.PlanStep{
			{Issue: waitRoot, Generation: waitGeneration, Task: left, Position: 1, Role: "implementer", Agent: "implementer", Type: plan.TypeImplementation},
			{Issue: waitRoot, Generation: waitGeneration, Task: right, Position: 1, Role: "implementer", Agent: "implementer-2", Type: plan.TypeImplementation},
			{Issue: waitRoot, Generation: waitGeneration, Task: follow, Position: 1, Role: string(followRole), Agent: "follow-check", Type: plan.TypeDesign},
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if err := records.PutPlanRoles(ctx, tx, waitRoot, waitGeneration, 1, planRolesOf(waitRoot, waitGeneration, 1, steps, nil)); err != nil {
			return err
		}
		if err := records.SetPassedHead(ctx, tx, waitRoot, waitGeneration, left, headOne); err != nil {
			return err
		}
		if err := records.SetPassedHead(ctx, tx, waitRoot, waitGeneration, right, headTwo); err != nil {
			return err
		}
		return records.MarkRunStarted(ctx, tx, waitRoot, waitGeneration, waitRoot, waitMergedAt.Add(-time.Hour), true)
	})
	seedTaskBranch(t, rig.pool, waitRoot, left, leftBranch)
	seedTaskBranch(t, rig.pool, waitRoot, right, rightBranch)
	walksTodaysLine(t, rig.pool, waitRoot, waitGeneration)
	standAsRows(t, rig.pool, waitRoot)
	assertAttestationRun(t, rig.pool, waitRoot, waitGeneration)
	merges := []record.Merge{
		{Repo: waitRepo, Number: waitRootNumber, Head: headOne, SHA: waitRootMerge, Base: "main", MergedAt: waitMergedAt},
		{Repo: waitRepo, Number: waitChildNumber, Head: headTwo, SHA: waitLaterMerge, Base: "main", MergedAt: waitMergedAt.Add(time.Minute)},
	}
	branches, mergingTasks := []string{leftBranch, rightBranch}, []string{left, right}
	for i, merge := range merges {
		task := mergingTasks[i]
		if i == 0 && (schedule == deliveryMissingBase || schedule == deliveryMissingMergeCommit) {
			mustTake(t, "open the task pull request", rig.fact(intake.PullRequestOpened{
				Repo: merge.Repo, Number: merge.Number, Branch: branches[i], Base: merge.Base,
				HeadSHA: merge.Head, UpdatedAt: merge.MergedAt.Add(-time.Minute),
			}))
			pr := storedPullRequest(t, rig.pool, merge.Repo, merge.Number)
			if pr == nil || pr.Task != task || pr.State != record.PullRequestOpen || pr.Generation != 0 {
				t.Fatalf("ordinary open recorded %+v, want the selected task pull before any check settlement", pr)
			}
			continue
		}
		seedPR(t, rig.pool, record.PullRequest{Issue: waitRoot, Task: task, Generation: waitGeneration, Repo: waitRepo,
			Number: merge.Number, Branch: branches[i], Base: merge.Base, HeadSHA: merge.Head, State: record.PullRequestOpen, Failing: []string{}})
	}
	merger := wakeTokenOf(t, waitRoot, claim.RoleMerger)
	seedPhase(t, rig.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleMerger, Claim: merger, StepTask: left, HandoffCommit: headOne})
	leftRun := seedRunAt(t, rig.pool, waitRoot, waitGeneration, mergePlace.StepPlace(left), merger,
		record.RunEntry{Entry: 1, Task: "Merge left."}, waitMergedAt.Add(-time.Minute), true)
	implementer := agentClaim(t, waitRoot, "implementer-2")
	rightRetro := seedRunAt(t, rig.pool, waitRoot, waitGeneration, retroPlace.StepPlace(right), implementer,
		record.RunEntry{Entry: 1, Task: "Review the work of right."}, waitMergedAt.Add(-time.Minute), true)
	reportMerge := func(task string, run record.Run, head string) {
		t.Helper()
		mustTake(t, task+"'s merger report", rig.fact(intake.HandoffComplete{
			Issue: waitRoot, Generation: waitGeneration, Task: task, Role: claim.RoleMerger, Claim: run.Claim,
			Entry: run.Entry.Entry, Summary: "Merged the task's pull request.", Commit: head,
		}))
	}
	linkDeploy(t, rig.pool, rig.apply, waitRoot, "", 2, "fix/deploy")
	if starts := taskStarts(t, rig.pool, waitRoot, follow); len(starts) != 0 {
		t.Fatalf("fixture: read-only task started before its input merged: %+v", starts)
	}
	var publish func(subject, source string, payload map[string]any) string
	receiveMerge := func(t *testing.T, publish func(string, string, map[string]any) string, i int, merge record.Merge) {
		t.Helper()
		number := fmt.Sprint(merge.Number)
		id := publish("notifications.github.sjawhar.legion.pr."+number, "github", map[string]any{
			"kind": "pr", "action": "closed", "repo": waitRepo, "number": number, "head_ref": branches[i],
			"head_repo": waitRepo, "head_sha": merge.Head, "base_ref": merge.Base, "merged": "true", "merge_commit_sha": merge.SHA,
			"merged_at": merge.MergedAt.Format(time.RFC3339), "updated_at": merge.MergedAt.Format(time.RFC3339),
		})
		if !processedEvent(t, rig.pool, id) {
			t.Fatalf("fixture: GitHub merge #%d was not received (event %s)", merge.Number, id)
		}
	}
	assertDelivery := func(t *testing.T, i int) {
		t.Helper()
		merge := merges[i]
		pr := storedPullRequest(t, rig.pool, waitRepo, merge.Number)
		if pr == nil || pr.Task != mergingTasks[i] || !pr.MergedAsOwn || pr.State != record.PullRequestMerged ||
			pr.Base != merge.Base || pr.HeadSHA != merge.Head || pr.MergeSHA != merge.SHA || !pr.MergedAt.Equal(merge.MergedAt) {
			t.Fatalf("merge #%d persisted as %+v, want task %s's own delivery at %s", merge.Number, pr, mergingTasks[i], merge.SHA)
		}
		assertTask(t, tasksOf(t, rig.pool, rig.engine, waitRoot), mergingTasks[i], record.TaskDone, mergePlace)
	}
	deliverMerge := func(t *testing.T, publish func(string, string, map[string]any) string, i int) {
		t.Helper()
		receiveMerge(t, publish, i, merges[i])
		assertDelivery(t, i)
	}
	noVerification := func(after string) {
		t.Helper()
		issue := rig.issue(waitRoot)
		if issue.Phase == phase.Verifying || issue.Status == record.DoneStatus || !rig.stored(waitRoot).Entered.IsZero() ||
			rig.statusWrites(waitRoot, record.DoneStatus) != 0 {
			t.Fatalf("after %s, issue stands in %s with status %s; want no verification entry or close", after, issue.Phase, issue.Status)
		}
		notClosedByItself(t, rig, waitRoot)
	}
	if schedule == deliveryOffDefaultBranch {
		release := merges[0]
		release.Base = "release"
		receiveMerge(t, streamPublisher(t, rig.pool, rig.engine), 0, release)
		pr := storedPullRequest(t, rig.pool, waitRepo, waitRootNumber)
		if pr == nil || pr.Base != "release" || pr.State != record.PullRequestMerged || pr.MergeSHA != waitRootMerge {
			t.Fatalf("merged pull request = %+v, want the observed merge into release", pr)
		}
		if starts := taskStarts(t, rig.pool, waitRoot, follow); len(starts) != 0 {
			t.Fatalf("the merge into release queued the dependent: %+v", starts)
		}
		assertTask(t, tasksOf(t, rig.pool, rig.engine, waitRoot), left, record.TaskRunning, mergePlace)
		assertTask(t, tasksOf(t, rig.pool, rig.engine, waitRoot), follow, record.TaskWaiting, record.TaskPlace{})
		if got := rig.issue(waitRoot).Merge; got.Merged() {
			t.Fatalf("the merge into release became delivery evidence: %+v", got)
		}
		checkOfEachMerge(t, rig.pool, waitRoot, "the merge into release")
		noVerification("the merge into release")
		return
	}
	if schedule == deliveryMissingBase || schedule == deliveryMissingMergeCommit {
		observeMerge := func(merge record.Merge) {
			t.Helper()
			mustTake(t, "observe task merge", rig.fact(intake.PullRequestMerged{
				Repo: merge.Repo, Number: merge.Number, HeadSHA: merge.Head, MergeSHA: merge.SHA,
				Base: merge.Base, MergedAt: merge.MergedAt,
			}))
		}
		incomplete := merges[0]
		if schedule == deliveryMissingBase {
			incomplete.Base = ""
		} else {
			incomplete.SHA = ""
		}
		observeMerge(incomplete)
		mismatch := merges[0]
		mismatch.Head = headTwo
		observeMerge(mismatch)
		pr := storedPullRequest(t, rig.pool, waitRepo, waitRootNumber)
		if pr == nil || pr.State != record.PullRequestMerged || pr.Base != incomplete.Base ||
			pr.MergeSHA != incomplete.SHA || pr.HeadSHA != incomplete.Head {
			t.Fatalf("incomplete or conflicting evidence changed the observed merge: %+v", pr)
		}
		if starts := taskStarts(t, rig.pool, waitRoot, follow); len(starts) != 0 {
			t.Fatalf("incomplete or conflicting evidence queued the dependent: %+v", starts)
		}
		checkOfEachMerge(t, rig.pool, waitRoot, "incomplete evidence")

		observeMerge(merges[0])
		assertDelivery(t, 0)
		check := checkOfEachMerge(t, rig.pool, waitRoot, "completed evidence", merges[0])[0]
		observeMerge(merges[0])
		assertDelivery(t, 0)
		if starts := taskStarts(t, rig.pool, waitRoot, follow); len(starts) != 1 {
			t.Fatalf("completed and repeated evidence queued %d dependent starts, want one", len(starts))
		}
		if again := checkOfEachMerge(t, rig.pool, waitRoot, "duplicate evidence", merges[0])[0]; !again.OpenedAt.Equal(check.OpenedAt) || again.Looks != check.Looks {
			t.Fatalf("duplicate evidence restarted the production check: before %+v, after %+v", check, again)
		}
		noVerification("recovery of only the first task's delivery")
		return
	}
	if schedule == deliveryBootBetweenMerges {
		if !t.Run("first delivery on the original daemon", func(t *testing.T) {
			deliverMerge(t, streamPublisher(t, rig.pool, rig.engine), 0)
		}) {
			return
		}
	} else {
		publish = streamPublisher(t, rig.pool, rig.engine)
		deliverMerge(t, publish, 0)
	}
	noVerification("the first delivery with the second still running")
	if pr := storedPullRequest(t, rig.pool, waitRepo, waitChildNumber); pr == nil || pr.State != record.PullRequestOpen {
		t.Fatalf("after the first delivery the second pull request = %+v, want it still open", pr)
	}
	if run := taskRoleRun(t, rig.pool, rig.engine, waitRoot, right, claim.RoleImplementer); run.Ref != rightRetro.Ref || run.Mark != record.RunOpen {
		t.Fatalf("first delivery interrupted the independent worker: %+v, want its original retro still open", run)
	}
	start := deliverStart(t, rig.pool, waitRoot, follow, followRole)
	run := taskRoleRun(t, rig.pool, rig.engine, waitRoot, follow, followRole)
	if run.Mark != record.RunOpen || run.PullRequest != nil {
		t.Fatalf("first delivery released %+v, want an open read-only run with no pull request", run)
	}

	reportMerge(left, leftRun, headOne)
	var workerSession string
	if schedule == deliveryBootBetweenMerges {
		worker := returnWalk{attestationFixture: &attestationFixture{t: t, pool: rig.pool, engine: rig.engine, issue: root}}
		workerSession = worker.working(follow, phase.Step, run)
		factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
			return rig.engine.OwedStartFinished(ctx, tx, record.OwedStart{Issue: waitRoot, OwedEffect: start.OwedEffect})
		})
		firstCheck := checkOfEachMerge(t, rig.pool, waitRoot, "the first delivery before boot", merges[0])[0]
		restarted := newWaitRigOn(t, rig.pool, claim.RoleTester)
		restarted.now, restarted.facts = rig.now.Add(time.Second), rig.facts
		rig = restarted
		const bootID = "boot:LEGION:1"
		rig.engine.AwaitBoot("daemon", bootID)
		result, err := intake.ApplyFact(t.Context(), testpg.ForProject(rig.pool), "daemon", bootID,
			intake.DaemonBooted{Boot: 1}, rig.engine, admissionStub{})
		if err != nil {
			t.Fatalf("apply restart boot between deliveries: %v", err)
		}
		mustTake(t, "the restart boot between deliveries", result)
		if !processedEvent(t, rig.pool, bootID) {
			t.Fatalf("the restart boot has no receipt under %s", bootID)
		}
		factLeft(t, rig.pool)
		noVerification("boot with only the first delivery and a working dependent")
		if got := rig.issue(waitRoot).Merge; got.Number != waitRootNumber || got.SHA != waitRootMerge || !got.MergedAt.Equal(waitMergedAt) {
			t.Fatalf("boot changed the recorded first merge: got %+v, want #%d at %s", got, waitRootNumber, waitRootMerge)
		}
		if got := checkOfEachMerge(t, rig.pool, waitRoot, "boot between the deliveries", merges[0])[0]; !got.OpenedAt.Equal(firstCheck.OpenedAt) || got.Looks != firstCheck.Looks {
			t.Fatalf("boot repeated the first merge's check: before %+v, after %+v", firstCheck, got)
		}
		if got := taskRoleRun(t, rig.pool, rig.engine, waitRoot, follow, followRole); got.Ref != run.Ref || got.Mark != record.RunOpen {
			t.Fatalf("boot changed the read-only worker's run: before %+v, after %+v", run, got)
		}
		if starts := taskStarts(t, rig.pool, waitRoot, follow); len(starts) != 0 {
			t.Fatalf("boot repeated the read-only worker's start: %+v", starts)
		}
		if got := taskRoleRun(t, rig.pool, rig.engine, waitRoot, right, claim.RoleImplementer); got.Ref != rightRetro.Ref || got.Mark != record.RunOpen {
			t.Fatalf("boot changed the unfinished independent worker's retro: before %+v, after %+v", rightRetro, got)
		}
		if pr := storedPullRequest(t, rig.pool, waitRepo, waitChildNumber); pr == nil || pr.State != record.PullRequestOpen {
			t.Fatalf("boot changed the second pull request before its merge: %+v", pr)
		}
		publish = streamPublisher(t, rig.pool, rig.engine)
	}
	mustTake(t, "the independent task finishes its retro", rig.fact(intake.HandoffComplete{
		Issue: waitRoot, Generation: waitGeneration, Task: right, Role: claim.RoleImplementer, Claim: rightRetro.Claim,
		Entry: rightRetro.Entry.Entry, Summary: "The second change is ready to merge.", Commit: headTwo,
	}))
	rightStart := deliverStart(t, rig.pool, waitRoot, right, claim.RoleMerger)
	rightRun := taskRoleRun(t, rig.pool, rig.engine, waitRoot, right, claim.RoleMerger)
	if rightRun.Mark != record.RunOpen || rightRun.Entry.Entry <= leftRun.Entry.Entry || rightStart.Entry != rightRun.Entry.Entry {
		t.Fatalf("the independent task's start = %+v and run = %+v, want its own new merger entry after %d", rightStart, rightRun, leftRun.Entry.Entry)
	}
	deliverMerge(t, publish, 1)
	if schedule != deliveryReportBeforeBranchAnswer {
		reportMerge(right, rightRun, headTwo)
	}
	noVerification("the second delivery with the read-only worker still running")
	if got := rig.issue(waitRoot).Merge; got.Number != waitChildNumber || got.SHA != waitLaterMerge {
		t.Fatalf("after both deliveries, issue merge = %+v, want the second delivery at %s", got, waitLaterMerge)
	}

	const reportID = "follow-report"
	mustTake(t, "the read-only report", completeRaw(t, rig.pool, rig.engine, reportID, intake.HandoffComplete{
		Issue: waitRoot, Claim: startClaim(t, waitRoot, start), Task: follow, Role: followRole, Generation: waitGeneration,
		Place: 1, Entry: run.Entry.Entry, Verdict: "pass", Summary: "Read the protected delivery.", Commit: waitRootMerge, Session: workerSession,
	}))
	if !processedEvent(t, rig.pool, reportID) {
		t.Fatal("the accepted read-only report has no receipt")
	}
	f := attestationFixture{t: t, pool: rig.pool, engine: rig.engine, issue: root}
	read, queued := f.queuedRead(follow)
	if !queued || read.AttestationEntry != run.Entry.Entry || read.AttestationPosition != 1 {
		t.Fatalf("queued read of the report = %+v (found %t), want step 1 entry %d", read, queued, run.Entry.Entry)
	}
	f.answerRead(read, waitRootMerge, nil, map[string]string{"head:" + follow: waitRootMerge})
	settleOnce(t, rig.pool, rig.engine, waitRoot)
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitRoot), follow, record.TaskDone, followPlace)
	if pr := storedPullRequest(t, rig.pool, deployLink.Repo, deployLink.Number); pr == nil || !pr.Linked || pr.State != record.PullRequestOpen {
		t.Fatalf("after the last report the unrelated link = %+v, want it still open", pr)
	}
	noVerification("the last report with the unrelated pull request still open")
	correct := answerOf(waitRoot, nil, passing("c-after", waitLaterMerge))
	if rig.rows(waitRoot, string(record.OutboxKindCloseRead)) != 0 {
		mustSpend(t, "the early production look's read", rig.runQueuedRead(waitRoot, correct))
		noVerification("the early read while the link is still open")
	}

	linkedClose := deployClosed
	linkedClose.ClosedAt, linkedClose.UpdatedAt = rig.now, rig.now
	mustSpend(t, "the unrelated pull request closes without merging", rig.fact(linkedClose))
	noVerification("the close event before the branch read answers")
	if reads := rig.rows(waitRoot, string(record.OutboxKindCloseRead)); reads != 0 {
		t.Fatalf("closing the link queued %d close reads before the branch read answered, want none", reads)
	}
	reads := branchReadsOf(t, rig.pool, waitRoot)
	if len(reads) != 1 || reads[0].Generation != waitGeneration ||
		reads[0].Repo != deployLink.Repo || reads[0].Number != deployLink.Number ||
		!slices.Contains(reads[0].Branches, leftBranch) || !slices.Contains(reads[0].Branches, rightBranch) {
		t.Fatalf("closing the link queued branch reads %+v, want one covering both task branches for %s", reads, linkedPR)
	}
	if schedule == deliveryReportBeforeBranchAnswer {
		kind := string(record.OutboxKindPullRequestBranchRead)
		rows := issueOutboxOf(t, rig.pool, waitRoot, kind)
		if len(rows) != 1 || !rig.issue(waitRoot).MergerCompletionOwed {
			t.Fatalf("fixture: after the linked close, want one branch read and the right merger's report still owed; reads %+v", rows)
		}
		row := rows[0]
		reportMerge(right, rightRun, headTwo)
		noVerification("the accepted merger report while the branch read is queued")
		if count := rig.rows(waitRoot, string(record.OutboxKindCloseRead)); count != 0 {
			t.Fatalf("the merger report queued %d close reads before the branch read answered, want none", count)
		}
		if pending := issueOutboxOf(t, rig.pool, waitRoot, kind); len(pending) != 1 || pending[0].id != row.id {
			t.Fatalf("the merger report left branch reads %+v, want the original row %d", pending, row.id)
		}
		read := reads[0]
		id := fmt.Sprintf("branch-read:%s:%d", waitRoot, row.id)
		result, err := intake.ApplyFact(t.Context(), testpg.ForProject(rig.pool), "outbox", id, intake.PullRequestBranchReadDone{
			Issue: waitRoot, Generation: read.Generation, Repo: read.Repo, Number: read.Number,
		}, rig.engine, admissionStub{})
		if err != nil {
			t.Fatalf("apply branch answer with row %d still queued: %v", row.id, err)
		}
		mustTake(t, "the branch answer applied before acknowledgement", result)
		if !processedEvent(t, rig.pool, id) {
			t.Fatalf("the branch answer has no receipt under %s", id)
		}
		closedDone(t, rig.pool, waitRoot, "the branch answer before acknowledgement")
		ack, err := rig.pool.Exec(t.Context(), "delete from outbox where id = $1", row.id)
		if err != nil || ack.RowsAffected() != 1 {
			t.Fatalf("acknowledge the answered branch read row %d: %d rows, %v", row.id, ack.RowsAffected(), err)
		}
		factLeft(t, rig.pool)
	} else {
		readBranches(t, rig.pool, rig.apply, waitRoot)
	}
	closedDone(t, rig.pool, waitRoot, "the answer that neither task branch has an open pull request")
	if reads := rig.rows(waitRoot, string(record.OutboxKindCloseRead)); reads != 1 {
		t.Fatalf("the branch read released the link but queued %d verification reads, want one", reads)
	}

	rig.read(waitRoot, correct)
	checks := checkOfEachMerge(t, rig.pool, waitRoot, "the first verification read", merges...)
	reportPass := func(i int) {
		t.Helper()
		check := checks[i]
		if !check.Open() || !check.LookOpen || check.Generation != waitGeneration || check.Task != mergingTasks[i] {
			t.Fatalf("production check of %s = %+v, want its own open look for generation %d", mergingTasks[i], check, waitGeneration)
		}
		mustSpend(t, "the named production pass of "+mergingTasks[i], rig.fact(intake.CheckReport{
			Issue: waitRoot, OpenedAt: check.OpenedAt, Look: check.Looks, Verdict: "pass", Summary: "Passed at " + check.MergeSHA,
		}))
		if got := readNamedCheck(t, rig, check); got.Open() || got.Outcome != record.CheckRecorded || got.MergeSHA != check.MergeSHA {
			t.Fatalf("production pass of %s persisted %+v, want only its check closed as recorded", mergingTasks[i], got)
		}
	}
	reportPass(firstPass)
	rig.read(waitRoot, correct)
	holdsItsWait(t, rig, waitRoot)
	other := checks[1-firstPass]
	if holds := rig.stored(waitRoot).ProductionChecks; len(holds) != 1 || holds[0].MergeSHA != other.MergeSHA {
		t.Fatalf("with only %s passed, production holds = %+v, want just the check at %s", checks[firstPass].MergeSHA, holds, other.MergeSHA)
	}
	reportPass(1 - firstPass)
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	holdsItsWait(t, rig, waitRoot)
	if wait := rig.stored(waitRoot); wait.Unread == nil || len(wait.ProductionChecks) != 0 {
		t.Fatalf("with both production passes but a stale basis, wait = %+v; want only the verification read held", wait)
	}
	rig.read(waitRoot, correct)
	closedOnChecks(t, rig, waitRoot)

	var ends []record.StepRecord
	for _, row := range stepWrites(t, rig.pool, waitRoot) {
		if row.Task == follow && isEnd(row) {
			ends = append(ends, row)
		}
	}
	if len(ends) != 1 || resultOf(ends[0]) != "passed" || ends[0].EndCommit == nil || *ends[0].EndCommit != waitRootMerge || ends[0].ReturnedTo != nil {
		t.Fatalf("read-only worker's step results = %+v, want one pass at the first delivered revision without a return", ends)
	}
	if starts := taskStarts(t, rig.pool, waitRoot, follow); len(starts) != 0 {
		t.Fatalf("read-only worker was started again after its report: %+v", starts)
	}
}
