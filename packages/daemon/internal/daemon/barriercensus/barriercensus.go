package barriercensus

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
)

const (
	Module         = "github.com/sjawhar/legion/daemon"
	daemonInternal = Module + "/internal/"
	testpgImport   = daemonInternal + "testpg"
)

var Analyzer = &analysis.Analyzer{
	Name: "barriercensus",
	Doc:  "check that each daemon call that takes the tree barrier is a row of the barrier census, and that each row still takes it",
	Run:  run,
}

var barrierCalls = map[string]int{
	"store.TransactScoped":   3,
	"store.ReadScoped":       3,
	"TransactScoped":         3,
	"ReadScoped":             3,
	"transactScoped":         3,
	"treelock.Take":          2,
	"treelock.Ensure":        -1,
	"treelock.RequireTrees":  -1,
	"treelock.RequireIssues": -1,
}

var plainTransactions = map[string]bool{
	"store.Transact": true, "Transact": true, "store.TransactWith": true, "TransactWith": true, "pg.TransactRaw": true,
}

var lifecycleTakes = map[string]bool{
	"treelifecycle.Open": true, "treelifecycle.BindWork": true, "treelifecycle.CheckWork": true,
	"treelifecycle.ReserveCleanup": true, "treelifecycle.CheckReservation": true, "treelifecycle.ConfirmCleanup": true,
}

var census = []string{
	"internal/corerun/apply.go Runner.ApplyJudged store.TransactScoped(treelock.Exclusive())",
	"internal/corerun/apply.go Runner.DeliverPoint store.TransactScoped(treelock.Exclusive())",
	"internal/corerun/workflowcore/composed.go composedCore.LockComposition treelock.Ensure(treelock.Ensure)",
	"internal/api/pod_release.go server.confirmPodRelease store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/backfill.go fillRepositories store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/backfill.go nameRepositories store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/conflict_notice.go outbox.conflictRoleMessage store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/design_news.go workflowRuntime.queueDesignNews store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/forward_merge.go outbox.baseSettlement store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/late_count_boot.go workflowRuntime.recoverLateCounts store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/merge_state_batches.go workflowRuntime.finishBaseReadTarget store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/merge_state_batches.go workflowRuntime.reaskLeasedBaseRead store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/notice_exceptions.go outbox.noReaderNoticeDelivered store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/notice_exceptions.go outbox.noReaderRecordEnded store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/notice_exceptions.go outbox.reholdNotice store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/outbox.go outbox.cancelRelease store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/outbox.go outbox.endRefusedNoReader store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/outbox.go outbox.settling store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/outbox_close_wait.go outbox.closeWaitPublish store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/parked_decision.go outbox.settleUnderFacts store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/rename_pass.go renamePass.write store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/repositories.go workflowRuntime.followListing store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/repositories.go workflowRuntime.refreshLive store.ReadScoped(treelock.Exclusive())",
	"internal/daemon/supervisor.go supervision.countLateFinal store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/wait.go workflowRuntime.waitHolds store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/workflow.go workflowRuntime.reconcileListing store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/workflow_boot.go workflowRuntime.openUncountedRuns store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/workflow_boot.go workflowRuntime.repairOpenChecks store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/workflow_lifecycle.go workflowRuntime.connect store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/workflow_root_tasks.go workflowRuntime.rootTask store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/workspace_check.go outbox.checkLeftPodWorkspace store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/workspace_check.go outbox.declineRelease store.TransactScoped(treelock.Exclusive())",
	"internal/intake/facts.go applyFactAttempt store.TransactScoped(treelock.Exclusive())",
	"internal/intake/facts.go recordDuplicate store.TransactScoped(treelock.Exclusive())",
	"internal/pause/pause.go Service.Pause store.TransactScoped(treelock.Exclusive())",
	"internal/pause/pause.go Service.Resume store.TransactScoped(treelock.Exclusive())",
	"internal/store/idle.go Store.ReleaseIdleIssue TransactScoped(treelock.Exclusive())",
	"internal/store/idle.go Store.declinePodDelete TransactScoped(treelock.Exclusive())",
	"internal/store/idle.go releaseIdleIssueTx treelock.Ensure(treelock.Ensure)",
	"internal/store/issue_release.go NoteConfirmedIssueReleaseTx treelock.Ensure(treelock.Ensure)",
	"internal/store/issue_release.go Store.issueRelease transactScoped(treelock.Exclusive())",
	"internal/store/issue_suspend.go Store.IssueSuspension ReadScoped(treelock.Exclusive())",
	"internal/store/pause.go Store.Pause TransactScoped(treelock.Exclusive())",
	"internal/store/project_release.go Store.StartProjectRelease TransactScoped(treelock.Exclusive())",
	"internal/store/release_cancel.go Store.cancelIssueRelease TransactScoped(treelock.Exclusive())",
	"internal/store/retired_outbox.go Store.RetireMergeForwardAtBoot TransactScoped(treelock.Exclusive())",
	"internal/store/tree_lifecycle.go Store.AdmitClaim TransactScoped(treelock.Exclusive())",
	"internal/store/tree_lifecycle.go Store.CheckLaunch TransactScoped(treelock.Exclusive())",
	"internal/store/tree_lifecycle.go Store.CleanupReservedTree TransactScoped(treelock.Exclusive())",
	"internal/store/tree_lifecycle.go Store.ReopenTreeForRetro TransactScoped(treelock.Exclusive())",
	"internal/store/tree_lifecycle.go Store.ReserveOperatorTreeCleanup TransactScoped(treelock.Exclusive())",
	"internal/store/tree_lifecycle.go Store.ReserveWorkflowTreeCleanup TransactScoped(treelock.Exclusive())",
	"internal/store/tree_lifecycle.go Store.openTreeLifecycle TransactScoped(treelock.Exclusive())",
	"internal/store/workspace_no_reader_notice.go ReopenNoReaderNoticeTx treelock.Ensure(treelock.Ensure)",
	"internal/store/workspace_release.go EndNoReaderNoticeTx treelock.Ensure(treelock.Ensure)",
	"internal/store/workspace_release.go Store.ConfirmPodRelease TransactScoped(treelock.Exclusive())",
	"internal/store/workspace_release.go Store.PodReleaseConfirmationNow ReadScoped(treelock.Exclusive())",
	"internal/store/workspace_release.go Store.UsePodReleaseConfirmation TransactScoped(treelock.Exclusive())",
	"internal/treelifecycle/lifecycle.go BindWork treelock.RequireTrees(treelock.RequireTrees)",
	"internal/treelifecycle/lifecycle.go CheckReservation treelock.RequireTrees(treelock.RequireTrees)",
	"internal/treelifecycle/lifecycle.go ConfirmCleanup treelock.RequireTrees(treelock.RequireTrees)",
	"internal/treelifecycle/lifecycle.go Open treelock.RequireTrees(treelock.RequireTrees)",
	"internal/treelifecycle/lifecycle.go ReserveCleanup treelock.RequireTrees(treelock.RequireTrees)",
}

func rowDir(row string) string {
	file, _, _ := strings.Cut(row, " ")
	return path.Dir(file)
}

func RequiredPackages() []string {
	var dirs []string
	for _, row := range census {
		if dir := rowDir(row); !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	slices.Sort(dirs)
	return dirs
}

func Receipt() string {
	var receipt strings.Builder
	receipt.WriteString(Analyzer.Name + " validated\n")
	for _, dir := range RequiredPackages() {
		receipt.WriteString("packages/daemon/" + dir + "\n")
	}
	return receipt.String()
}

func run(pass *analysis.Pass) (any, error) {
	dir, ok := strings.CutPrefix(pass.Pkg.Path(), Module+"/")
	if !ok {
		return nil, nil
	}
	Check(dir, pass.Files, pass.IgnoredFiles, pass.TypesInfo, pass.Fset, pass.ReadFile, pass.Report)
	return nil, nil
}

func walked(dir, filename string) bool {
	switch {
	case dir == "internal/treelock" || strings.HasPrefix(dir, "internal/treelock/"):
		return false
	case dir == "internal/testpg" || strings.HasPrefix(dir, "internal/testpg/"):
		return false
	case !strings.HasSuffix(filename, ".go") || strings.HasSuffix(filename, "_test.go"):
		return false
	}
	return path.Join(dir, path.Base(filename)) != "internal/store/scoped.go"
}

func importsBarrier(path string) bool {
	return path == daemonInternal+"store" || path == daemonInternal+"treelock" || path == daemonInternal+"treelifecycle"
}

type site struct {
	file, function, call, scope string
	pos                         token.Pos
}

func (s site) String() string {
	return fmt.Sprintf("%s %s %s(%s)", s.file, s.function, s.call, s.scope)
}

type problem struct {
	pos     token.Pos
	message string
}

func Check(dir string, files []*ast.File, ignored []string, info *types.Info, fset *token.FileSet, read func(string) ([]byte, error), report func(analysis.Diagnostic)) int {
	inStore := dir == "internal/store"
	var at token.Pos
	var sites []site
	var wrapped, untyped []problem
	for _, file := range files {
		filename := fset.File(file.FileStart).Name()
		if !walked(dir, filename) {
			continue
		}
		if at == token.NoPos {
			at = file.Package
		}
		found, marks := walkFile(path.Join(dir, path.Base(filename)), file, info, fset, inStore)
		sites = append(sites, found...)
		wrapped = append(wrapped, marks...)
	}
	for _, filename := range ignored {
		if !walked(dir, filename) {
			continue
		}
		name := path.Join(dir, path.Base(filename))
		if inStore {
			untyped = append(untyped, problem{message: fmt.Sprintf("barrier census: %s is outside the typed Go build", name)})
		}
		src, err := read(filename)
		if err != nil {
			untyped = append(untyped, problem{message: fmt.Sprintf("barrier census: read %s: %v", name, err)})
			continue
		}
		local := token.NewFileSet()
		file, err := parser.ParseFile(local, filename, src, parser.SkipObjectResolution)
		if err != nil {
			untyped = append(untyped, problem{message: fmt.Sprintf("parse %s: %v", name, err)})
			continue
		}
		for _, spec := range file.Imports {
			if imported := strings.Trim(spec.Path.Value, `"`); importsBarrier(imported) {
				untyped = append(untyped, problem{message: fmt.Sprintf("barrier census: %s imports %s outside the typed Go build", name, imported)})
			}
		}
		_, marks := walkFile(name, file, nil, local, inStore)
		for _, mark := range marks {
			wrapped = append(wrapped, problem{message: mark.message})
		}
	}
	for _, p := range untyped {
		report(analysis.Diagnostic{Pos: at, Message: p.message})
	}
	for _, p := range wrapped {
		report(analysis.Diagnostic{Pos: cmp.Or(p.pos, at), Message: "a barrier take or a runner's mark outside the gate and the runner: " + p.message})
	}
	got := map[string]bool{}
	for _, s := range sites {
		key := s.String()
		got[key] = true
		if !slices.Contains(census, key) {
			report(analysis.Diagnostic{Pos: s.pos, Message: "a barrier use is not in the table, or has another scope: " + key})
		}
	}
	for _, row := range census {
		if rowDir(row) == dir && !got[row] {
			report(analysis.Diagnostic{Pos: at, Message: "a site of the table takes neither barrier: " + row})
		}
	}
	return len(sites)
}

func walkFile(name string, file *ast.File, info *types.Info, fset *token.FileSet, inStore bool) ([]site, []problem) {
	var sites []site
	var wrapped []problem
	for _, spec := range file.Imports {
		imported := strings.Trim(spec.Path.Value, `"`)
		if imported == testpgImport || strings.HasPrefix(imported, testpgImport+"/") {
			wrapped = append(wrapped, problem{spec.Pos(), fmt.Sprintf("%s:%d: imports internal/testpg, whose helpers forge the runner's mark",
				name, fset.Position(spec.Pos()).Line)})
		}
	}
	for _, decl := range file.Decls {
		node, function := ast.Node(decl), "<package>"
		if fn, ok := decl.(*ast.FuncDecl); ok {
			if fn.Body == nil {
				continue
			}
			node, function = fn.Body, funcName(fn)
		}
		var stack []ast.Node
		ast.Inspect(node, func(node ast.Node) bool {
			if node == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			stack = append(stack, node)
			if ident, ok := node.(*ast.Ident); ok {
				callee := lockFunctionName(info, ident, inStore)
				if _, takes := barrierCalls[callee]; (takes || lifecycleTakes[callee]) && !isDirectCallee(stack) {
					sites = append(sites, site{file: name, function: function, call: callee, scope: "function value", pos: ident.Pos()})
				}
			}
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			callee := calleeName(info, call, inStore)
			line := fset.Position(call.Pos()).Line
			if selector, ok := call.Fun.(*ast.SelectorExpr); ok {
				switch selector.Sel.Name {
				case "MarkRunner":
					wrapped = append(wrapped, problem{call.Pos(), fmt.Sprintf("%s:%d %s: marks a held record as the runner's outside store.TransactScoped",
						name, line, function)})
				case "HoldExclusiveForTests":
					wrapped = append(wrapped, problem{call.Pos(), fmt.Sprintf("%s:%d %s: calls treelock.HoldExclusiveForTests, a test's holder of the barrier, which panics outside a test binary",
						name, line, function)})
				case "WaiveForTests":
					wrapped = append(wrapped, problem{call.Pos(), fmt.Sprintf("%s:%d %s: waives a held record's barrier (treelock.Held.WaiveForTests), which panics outside a test binary",
						name, line, function)})
				}
			}
			index, takes := barrierCalls[callee]
			if takes {
				scope := callee
				if index >= 0 && index < len(call.Args) {
					scope = types.ExprString(call.Args[index])
				}
				sites = append(sites, site{file: name, function: function, call: callee, scope: scope, pos: call.Pos()})
			}
			if takes && !strings.HasPrefix(callee, "treelock.") {
				return true
			}
			if !takes && !lifecycleTakes[callee] {
				return true
			}
			if opener := plainOpener(info, stack, inStore); opener != "" {
				wrapped = append(wrapped, problem{call.Pos(), fmt.Sprintf("%s:%d %s: %s inside a closure %s opens", name, line, function, callee, opener)})
			}
			return true
		})
	}
	return sites, wrapped
}

func funcName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) != 1 {
		return fn.Name.Name
	}
	recv := fn.Recv.List[0].Type
	if star, ok := recv.(*ast.StarExpr); ok {
		recv = star.X
	}
	switch generic := recv.(type) {
	case *ast.IndexExpr:
		recv = generic.X
	case *ast.IndexListExpr:
		recv = generic.X
	}
	if ident, ok := recv.(*ast.Ident); ok {
		return ident.Name + "." + fn.Name.Name
	}
	return fn.Name.Name
}

func calleeName(info *types.Info, call *ast.CallExpr, inStore bool) string {
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		return lockFunctionName(info, fun, inStore)
	case *ast.SelectorExpr:
		return lockFunctionName(info, fun.Sel, inStore)
	default:
		return ""
	}
}

func lockFunctionName(info *types.Info, name *ast.Ident, inStore bool) string {
	if info == nil {
		return ""
	}
	fn, ok := info.Uses[name].(*types.Func)
	if !ok || fn.Pkg() == nil || fn.Pkg().Scope().Lookup(fn.Name()) != fn {
		return ""
	}
	switch fn.Pkg().Path() {
	case daemonInternal + "store":
		if inStore {
			return fn.Name()
		}
		return "store." + fn.Name()
	case daemonInternal + "platform/pg":
		return "pg." + fn.Name()
	case daemonInternal + "treelock":
		return "treelock." + fn.Name()
	case daemonInternal + "treelifecycle":
		return "treelifecycle." + fn.Name()
	}
	return ""
}

func isDirectCallee(stack []ast.Node) bool {
	operand := stack[len(stack)-1]
	for i := len(stack) - 2; i >= 0; i-- {
		switch parent := stack[i].(type) {
		case *ast.SelectorExpr:
			if parent.Sel != operand {
				return false
			}
		case *ast.ParenExpr:
		case *ast.CallExpr:
			return parent.Fun == operand
		default:
			return false
		}
		operand = stack[i]
	}
	return false
}

func plainOpener(info *types.Info, stack []ast.Node, inStore bool) string {
	for i := len(stack) - 2; i >= 0; i-- {
		literal, ok := stack[i].(*ast.FuncLit)
		if !ok {
			continue
		}
		if i == 0 {
			return ""
		}
		call, ok := stack[i-1].(*ast.CallExpr)
		if !ok {
			return ""
		}
		if name := calleeName(info, call, inStore); plainTransactions[name] && slices.Contains(call.Args, ast.Expr(literal)) {
			return name
		}
		return ""
	}
	return ""
}
