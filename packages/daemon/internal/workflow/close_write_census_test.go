package workflow

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var closeDoorSites = map[string]int{
	// Dispatch judges an automatic close. The scheduler requests it from the
	// settled task graph or retries a verified-close outbox row.
	"daemon.applyTaskSnapshot: requestSettledTaskClose(ctx, snapshot)":           1,
	"daemon.requestSettledTaskClose: dispatch.CloseRequest":                      1,
	"daemon.requestSettledTaskClose: requestClose(ctx, snapshot.Issue, request)": 1,
	"daemon.status: requestVerifiedClose(ctx, row, payload)":                     1,
	"daemon.requestVerifiedClose: dispatch.CloseRequest":                         1,
	"daemon.requestVerifiedClose: requestClose(ctx, row.Issue, request)":         1,

	// The ordinary outbox status path follows its own observed-status and
	// authority checks. A verified-close row leaves that path before the write.
	"daemon.status: writeStatus(ctx, row, payload, rule, issue)":                       1,
	"daemon.writeStatus: patchStatus(ctx, row, payload, read)":                         1,
	"daemon.patchStatus: SetStatusAt(ctx, read, payload.Status)":                       1,
	"daemon.patchStatus: SetStatusAtKeyed(ctx, read, payload.Status, asker.Operation)": 1,

	// The workflow records an observed Dispatch close, a cancellation, or a
	// leave already authorized by its event, operator, tree or stop rule.
	"apply: closeRoot":                                    1,
	"dispatchIssue: leaveCancelledChild":                  2,
	"dispatchIssue: leaveHolding(fact.Status)":            1,
	"labelRemoved: leaveHolding(labelRemovedLeave)":       1,
	"transitionReporting: leaveClosed":                    1,
	"leaveHolding: stopLeaving(status)":                   1,
	"applyStop: stopTrees(status)":                        1,
	"stopReached: stopLeaving(receivedLeave(fact.Cause))": 1,
	"closeRoot: leave(record.DoneStatus)":                 1,
	"leaveClosed: leave(record.DoneStatus)":               1,
	"leaveCancelledChild: Status = record.DoneStatus":     1,
	"leaveCancelledChild: endTaskWithLeave":               1,
	"managingParentPark: leave(fact.Status)":              1,
	"LeaveUnslotted: leave(root.Status)":                  1,
	"leave: leave(status)":                                1,
	"leaveHolding: leave(status)":                         1,
	"stopLeaving: leave(status)":                          1,
	"stopTrees: leave(status)":                            1,
	"leaveSteps: endTaskWithLeave":                        1,
	"beginLinger: endTaskWithLeave":                       1,
	"leaveUnderOperator: endTaskWithLeave":                1,
	"stopMembers: endTaskWithLeave":                       1,
	"endTaskWithLeave: endTasks(phase.Done, status)":      1,
	"endTasks: moveTask(to, leaveState(s.walk, status))":  1,
	"endTasks: OwnState = record.IssueStateNone":          1,
	"endTasks: OwnState = s.issue.OwnState":               1,

	// A task ending, starting or waiting can change the stored phase. The
	// shared writers derive the standing and the transition table keeps its
	// explicit verifying-to-done row.
	"TableOf: TriggerChecksPassed":                              1,
	"arrive: moveTask(to, state)":                               1,
	"finishAttested: moveTask(phase.Done, record.TaskDone)":     1,
	"goBack: moveTask(to, record.TaskRunning)":                  1,
	"holdForChildren: moveTask(to, record.TaskRunning)":         1,
	"holdFirstStep: moveTask(first, record.TaskRunning)":        1,
	"startAtFirstStep: moveTask(first, record.TaskRunning)":     1,
	"stopTask: moveTask(from, record.TaskRunning)":              1,
	"waitAtNoAct: moveTask(phase.Admitted, record.TaskWaiting)": 1,
	"moveTask: MoveTask(state)":                                 1,
	"moveTask: OwnState = own":                                  2,
	"putStanding: PutStanding":                                  1,
	"PutTaskStanding: putScopeWithFinish":                       1,
	"workflowcore.Save: PutTaskStanding":                        1,
	"workflowcore.Save: PutStanding":                            1,
	"workflowcore.saveTasks: MoveTask(recordState(task.State))": 1,
	"workflowcore.Load: OwnState: string(issue.OwnState)":       1,

	// Admission and adoption set or reset the standing of a run.
	"moveIntoTree: OwnState = record.IssueDone":             1,
	"StartRequestedChange: OwnState = record.IssueAdmitted": 1,
	"enterChild: OwnState: record.IssueAdmitted":            1,
	"admit.putNewRoot: OwnState: record.IssueAdmitted":      1,
	"admit.readmit: OwnState = record.IssueAdmitted":        1,
	"admit.promoteHolds: OwnState = record.IssueAdmitted":   1,
}

func TestTheWritesOfDoneAreTheClassifiedOnes(t *testing.T) {
	t.Parallel()
	sources := map[string]string{filepath.Join("..", "admit", "admit.go"): ""}
	for _, dir := range []string{".", filepath.Join("..", "corerun", "workflowcore"), filepath.Join("..", "daemon")} {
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

	for _, tc := range []struct {
		name, path, source string
		want               []string
	}{
		{
			name: "a planted write and task move outside the close path",
			path: "planted.go",
			source: `package workflow
func (e *Engine) plantedClose(ctx context.Context, tx pgx.Tx, s TaskScope) error {
	s.issue.OwnState = record.IssueDone
	return e.moveTask(ctx, tx, &s, phase.Done, s.walk.Place, record.TaskDone)
}`,
			want: []string{"plantedClose: OwnState = record.IssueDone", "plantedClose: moveTask(phase.Done, record.TaskDone)"},
		},
		{
			name: "a second leave cannot reuse the observed-close classification",
			path: "close_root.go",
			source: `package workflow
func (e *Engine) leaveClosed() error {
	if bypass { return e.leave(ctx, tx, issue, record.DoneStatus, by) }
	return e.leave(ctx, tx, issue, record.DoneStatus, by)
}
func (e *Engine) transitionReporting() error {
	if bypass { return e.leaveClosed(ctx, tx, written, by) }
	return e.leaveClosed(ctx, tx, written, by)
}`,
			want: []string{"leaveClosed: leave(record.DoneStatus)", "transitionReporting: leaveClosed"},
		},
		{
			name: "a second task state write in the core adapter",
			path: filepath.Join("..", "corerun", "workflowcore", "save.go"),
			source: `package workflowcore
func (c Core) saveTasks() error {
	return c.store.MoveTask(ctx, tx, l.task.ID, l.taskPlace(task.At), record.TaskDone)
}`,
			want: []string{"workflowcore.saveTasks: MoveTask(record.TaskDone)"},
		},
		{
			name: "a new request outside the scheduler close decision",
			path: filepath.Join("..", "daemon", "planted.go"),
			source: `package daemon
func (w *workflowRuntime) bypassClose() error {
	request := dispatch.CloseRequest{ExpectedRevision: snapshot.Revision}
	_, err := w.requestClose(ctx, snapshot.Issue, request)
	return err
}`,
			want: []string{"daemon.bypassClose: dispatch.CloseRequest", "daemon.bypassClose: requestClose(ctx, snapshot.Issue, request)"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			planted := doneSites(t, map[string]string{tc.path: tc.source})
			unclassified, _ := classifySites(planted)
			if !slices.Equal(unclassified, tc.want) {
				t.Fatalf("unclassified writes of the planted case = %q, want %q", unclassified, tc.want)
			}
		})
	}
}

func classifySites(sites []string) (unclassified, stale []string) {
	unused := maps.Clone(closeDoorSites)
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
	fset := token.NewFileSet()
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
		dir := filepath.Dir(name)
		prefix := ""
		if dir != "." {
			prefix = filepath.Base(dir) + "."
		}
		coreWriter := prefix == "workflowcore." || filepath.Base(name) == "core_doors.go"
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if site := doneSite(node, coreWriter, prefix == "daemon."); site != "" {
					sites = append(sites, prefix+fn.Name.Name+": "+site)
				}
				return true
			})
		}
	}
	slices.Sort(sites)
	return sites
}

func doneSite(node ast.Node, coreWriter, daemonWriter bool) string {
	switch n := node.(type) {
	case *ast.CallExpr:
		sel, ok := n.Fun.(*ast.SelectorExpr)
		if !ok {
			return ""
		}
		name := sel.Sel.Name
		switch name {
		case "requestClose", "RequestClose", "requestVerifiedClose", "requestSettledTaskClose",
			"writeStatus", "patchStatus", "SetStatusAt", "SetStatusAtKeyed":
			args := make([]string, len(n.Args))
			for i, arg := range n.Args {
				args[i] = types.ExprString(arg)
			}
			return name + "(" + strings.Join(args, ", ") + ")"
		}
		if daemonWriter {
			return ""
		}
		return workflowDoneCall(n, sel, coreWriter)
	case *ast.AssignStmt:
		for i, lhs := range n.Lhs {
			sel, ok := lhs.(*ast.SelectorExpr)
			if !ok {
				continue
			}
			name := sel.Sel.Name
			rhs := n.Rhs[0]
			if len(n.Rhs) == len(n.Lhs) {
				rhs = n.Rhs[i]
			}
			if doneField(name, rhs, daemonWriter) {
				return name + " = " + types.ExprString(rhs)
			}
		}
	case *ast.KeyValueExpr:
		if key, ok := n.Key.(*ast.Ident); ok && doneField(key.Name, n.Value, daemonWriter) {
			return key.Name + ": " + types.ExprString(n.Value)
		}
	case *ast.Ident:
		if !daemonWriter && n.Name == "TriggerChecksPassed" {
			return n.Name
		}
	case *ast.CompositeLit:
		if sel, ok := n.Type.(*ast.SelectorExpr); ok && types.ExprString(sel) == "dispatch.CloseRequest" {
			return "dispatch.CloseRequest"
		}
	}
	return ""
}

func doneField(name string, value ast.Expr, daemonWriter bool) bool {
	if name == "OwnState" {
		return !daemonWriter
	}
	if name != "Status" && name != "DispatchStatus" {
		return false
	}
	valueText := types.ExprString(value)
	return valueText == "record.DoneStatus" || valueText == `"done"`
}

func workflowDoneCall(call *ast.CallExpr, sel *ast.SelectorExpr, coreWriter bool) string {
	arg := func(at int) string {
		if at < len(call.Args) {
			return types.ExprString(call.Args[at])
		}
		return "?"
	}
	switch name := sel.Sel.Name; name {
	case "moveTask":
		return fmt.Sprintf("moveTask(%s, %s)", arg(3), arg(5))
	case "MoveTask":
		return fmt.Sprintf("MoveTask(%s)", arg(4))
	case "PutTaskStanding", "PutStanding", "endTaskWithLeave", "judgeCloseNoting", "closeOnChecks", "closeLingeringMember",
		"closeRoot", "leaveClosed", "leaveCancelledChild":
		return name
	case "putScope", "putScopeAt", "putScopeWithFinish", "putStanding", "WriteIssue":
		if coreWriter {
			return name
		}
	case "endTasks":
		return fmt.Sprintf("endTasks(%s, %s)", arg(3), arg(4))
	case "leaveHolding", "stopLeaving", "stopTrees":
		return fmt.Sprintf("%s(%s)", name, arg(3))
	case "leave", "leaveCutting":
		if x, ok := sel.X.(*ast.Ident); ok && x.Name == "e" {
			return fmt.Sprintf("leave(%s)", arg(3))
		}
	}
	return ""
}
