package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// lockSite is one call of the daemon's production code that takes the project barrier: the
// scoped runner, or a take of the barrier inside a caller's transaction
// (treelock.Take, Ensure, RequireTrees, RequireIssues), keyed by its file and enclosing function,
// with the scope it passes as source text.
type lockSite struct{ file, function, call, scope string }

func (s lockSite) String() string {
	return fmt.Sprintf("%s %s %s(%s)", s.file, s.function, s.call, s.scope)
}

// barrierCalls is each call that takes the barrier, with the index of its scope argument; -1 is a
// call whose name is its scope.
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

// plainTransactions is each call that opens a transaction without the gate and the runner.
var plainTransactions = map[string]bool{
	"store.Transact": true, "Transact": true, "store.TransactWith": true, "TransactWith": true, "pg.TransactRaw": true,
}

// lifecycleTakes is each treelifecycle function that takes the barrier and its tree's key.
var lifecycleTakes = map[string]bool{
	"treelifecycle.Open": true, "treelifecycle.BindWork": true, "treelifecycle.CheckWork": true,
	"treelifecycle.ReserveCleanup": true, "treelifecycle.CheckReservation": true, "treelifecycle.ConfirmCleanup": true,
}

// walkedPaths is the daemon's production Go source: the runner's own package files that define
// the runner and the barrier take are left out, as is the test-only database package.
var walkedPaths = []string{"--", "*.go", ":!*_test.go", ":!**/testdata/**", ":!internal/treelock/**", ":!internal/testpg/**",
	":!internal/store/scoped.go"}

const daemonInternal = "github.com/sjawhar/legion/daemon/internal/"

// testpgImport is the test-only database package, which production code must not import: its
// TakeExclusive and Held stand a test's transaction in for the runner's (treelock.Held.MarkRunner).
// Its Bazel target is testonly as well.
const testpgImport = daemonInternal + "testpg"

// calleeName names a direct call to a package function using the resolved object. A
// local variable or a method with the same spelling cannot certify a barrier take.
func calleeName(info *types.Info, call *ast.CallExpr, inStore bool) string {
	if info == nil {
		return ""
	}
	var name *ast.Ident
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		name = fun
	case *ast.SelectorExpr:
		name = fun.Sel
	default:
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

type lockSource struct {
	file *ast.File
	info *types.Info
}

func importsBarrier(path string) bool {
	return path == daemonInternal+"store" || path == daemonInternal+"treelock" || path == daemonInternal+"treelifecycle"
}

// typedLockSources uses the Go build's selected source files and the compiler's
// export data so package aliases and local shadows resolve as they do at build time.
func typedLockSources(module string, fset *token.FileSet) (map[string]lockSource, error) {
	type listedPackage struct {
		ImportPath, Dir, Export  string
		Imports, CompiledGoFiles []string
		DepOnly                  bool
	}
	cmd := exec.Command("go", "list", "-deps", "-export", "-compiled",
		"-json=ImportPath,Dir,Export,Imports,CompiledGoFiles,DepOnly", "./...")
	cmd.Dir = module
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("list Go packages for the barrier census: %w\n%s", err, stderr.String())
	}
	exports := map[string]string{}
	var roots []listedPackage
	decoder := json.NewDecoder(bytes.NewReader(output))
	for {
		var p listedPackage
		if err := decoder.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("decode Go package list for the barrier census: %w", err)
		}
		exports[p.ImportPath] = p.Export
		if !p.DepOnly && (p.ImportPath == daemonInternal+"store" || slices.ContainsFunc(p.Imports, importsBarrier)) {
			roots = append(roots, p)
		}
	}
	conf := types.Config{Importer: importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		if filename := exports[path]; filename != "" {
			return os.Open(filename)
		}
		return nil, fmt.Errorf("go list returned no export data for %s", path)
	})}
	sources := map[string]lockSource{}
	for _, p := range roots {
		files := make([]*ast.File, 0, len(p.CompiledGoFiles))
		info := &types.Info{Uses: map[*ast.Ident]types.Object{}}
		for _, filename := range p.CompiledGoFiles {
			if !filepath.IsAbs(filename) {
				filename = filepath.Join(p.Dir, filename)
			}
			file, err := parser.ParseFile(fset, filename, nil, parser.SkipObjectResolution)
			if err != nil {
				return nil, fmt.Errorf("parse %s: %w", filename, err)
			}
			files = append(files, file)
			sources[filename] = lockSource{file, info}
		}
		if _, err := conf.Check(p.ImportPath, fset, files, info); err != nil {
			return nil, fmt.Errorf("type-check %s for the barrier census: %w", p.ImportPath, err)
		}
	}
	if len(sources) == 0 {
		return nil, errors.New("the barrier census has no type-checked source files")
	}
	return sources, nil
}

// walkLockSites parses every production file of module and answers each site that takes the
// barrier, and each problem: a call that takes the barrier inside a closure handed to a plain
// transaction, which opens its own transaction around the take, outside the gate and the runner
// (treelock refuses such a take at any depth, ErrNotRunner; the walk names the ones a closure makes
// itself), a mark of a held record as the runner's anywhere but in the runner, a waiver of a held
// record's barrier (treelock.Held.WaiveForTests) and a call of treelock.HoldExclusiveForTests, which
// pass in a test binary and panic in production, and an import of testpg (or a package under it),
// whose TakeExclusive, Held and unserialized transactions mark a record as the runner's for a
// test's own transaction.
func walkLockSites(module string) ([]lockSite, []string, error) {
	list := exec.Command("git", append([]string{"ls-files", "-z"}, walkedPaths...)...)
	list.Dir = module
	files, err := list.Output()
	if err != nil {
		return nil, nil, fmt.Errorf("enumerate production Go files: %w", err)
	}
	if len(files) == 0 {
		return nil, nil, fmt.Errorf("enumerate production Go files of %s: none found", module)
	}
	fset := token.NewFileSet()
	sources, err := typedLockSources(module, fset)
	if err != nil {
		return nil, nil, err
	}
	var sites []lockSite
	var wrapped []string
	for _, name := range bytes.Split(bytes.TrimSuffix(files, []byte{0}), []byte{0}) {
		path := string(name)
		inStore := filepath.Dir(path) == "internal/store"
		filename := filepath.Join(module, path)
		source := sources[filename]
		file := source.file
		if file == nil {
			file, err = parser.ParseFile(fset, filename, nil, parser.SkipObjectResolution)
			if err != nil {
				return nil, nil, fmt.Errorf("parse %s: %w", path, err)
			}
			if inStore {
				return nil, nil, fmt.Errorf("barrier census: %s is outside the typed Go build", path)
			}
		}
		for _, spec := range file.Imports {
			imported := strings.Trim(spec.Path.Value, `"`)
			if source.info == nil && importsBarrier(imported) {
				return nil, nil, fmt.Errorf("barrier census: %s imports %s outside the typed Go build", path, imported)
			}
			if imported == testpgImport || strings.HasPrefix(imported, testpgImport+"/") {
				wrapped = append(wrapped, fmt.Sprintf("%s:%d: imports internal/testpg, whose helpers forge the runner's mark",
					path, fset.Position(spec.Pos()).Line))
			}
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			function := fn.Name.Name
			if fn.Recv != nil && len(fn.Recv.List) == 1 {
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
					function = ident.Name + "." + function
				}
			}
			var stack []ast.Node
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if node == nil {
					stack = stack[:len(stack)-1]
					return true
				}
				stack = append(stack, node)
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				callee := calleeName(source.info, call, inStore)
				if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "MarkRunner" {
					wrapped = append(wrapped, fmt.Sprintf("%s:%d %s: marks a held record as the runner's outside store.TransactScoped",
						path, fset.Position(call.Pos()).Line, function))
				}
				if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "HoldExclusiveForTests" {
					wrapped = append(wrapped, fmt.Sprintf("%s:%d %s: calls treelock.HoldExclusiveForTests, a test's holder of the barrier, which panics outside a test binary",
						path, fset.Position(call.Pos()).Line, function))
				}
				if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "WaiveForTests" {
					wrapped = append(wrapped, fmt.Sprintf("%s:%d %s: waives a held record's barrier (treelock.Held.WaiveForTests), which panics outside a test binary",
						path, fset.Position(call.Pos()).Line, function))
				}
				index, takes := barrierCalls[callee]
				if takes {
					scope := callee
					if index >= 0 && index < len(call.Args) {
						var text bytes.Buffer
						if err := formatNode(&text, fset, call.Args[index]); err == nil {
							scope = text.String()
						}
					}
					sites = append(sites, lockSite{file: path, function: function, call: callee, scope: scope})
				}
				if takes && !strings.HasPrefix(callee, "treelock.") {
					return true
				}
				// Only a take is refused in a plain transaction's closure: a treelock call that takes no
				// lock and marks no record (a read's guard, treelock.ProjectRead, or a scope's constructor)
				// may sit there, as internal/record's fence test puts a read's guard on the context the
				// read runs under.
				if !takes && !lifecycleTakes[callee] {
					return true
				}
				if opener := plainOpener(source.info, stack, inStore); opener != "" {
					wrapped = append(wrapped, fmt.Sprintf("%s:%d %s: %s inside a closure %s opens", path,
						fset.Position(call.Pos()).Line, function, callee, opener))
				}
				return true
			})
		}
	}
	return sites, wrapped, nil
}

// plainOpener is the plain transaction (plainTransactions) whose closure is the innermost function
// literal around the last node of stack, or "" where that literal is handed to no plain
// transaction or there is none.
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

// formatNode writes node's source text.
func formatNode(out *bytes.Buffer, fset *token.FileSet, node ast.Node) error {
	start, end := fset.Position(node.Pos()), fset.Position(node.End())
	text, err := os.ReadFile(start.Filename)
	if err != nil {
		return err
	}
	out.Write(text[start.Offset:end.Offset])
	return nil
}

// wantLockSites is every site that takes the project barrier, by file, enclosing function and the
// scope it passes: every holder of the fact lock and every lifecycle operation, the wrappers that
// opened a transaction of their own around a treelifecycle call, the callers whose transaction
// a barrier take joins (Service.Pause, the pod release route, cancelRelease, the no-reader notice's
// end and re-hold, and the finish of a refused no-reader notice), and the workflow core's runner
// and its lock of the composition.
var wantLockSites = []string{
	"internal/corerun/apply.go Runner.Apply store.TransactScoped(treelock.Exclusive())",
	"internal/corerun/apply.go Runner.DeliverPoint store.TransactScoped(treelock.Exclusive())",
	"internal/corerun/workflowcore/composed.go composedCore.LockComposition treelock.Ensure(treelock.Ensure)",
	"internal/api/pod_release.go server.confirmPodRelease store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/backfill.go fillRepositories store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/backfill.go nameRepositories store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/conflict_notice.go outbox.conflictRoleMessage store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/design_news.go workflowRuntime.queueDesignNews store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/late_count_boot.go workflowRuntime.recoverLateCounts store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/merge_forward.go outbox.endMergeForwardAsk store.TransactScoped(treelock.Exclusive())",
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
	"internal/daemon/workflow_root_tasks.go workflowRuntime.rootTask store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/workspace_check.go outbox.checkLeftPodWorkspace store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/workspace_check.go outbox.declineRelease store.TransactScoped(treelock.Exclusive())",
	"internal/intake/facts.go applyFactAttempt store.TransactScoped(treelock.Exclusive())",
	"internal/intake/facts.go recordDuplicate store.TransactScoped(treelock.Exclusive())",
	"internal/pause/pause.go Service.Pause store.TransactScoped(treelock.Exclusive())",
	"internal/store/idle.go Store.ReleaseIdleIssue TransactScoped(treelock.Exclusive())",
	"internal/store/idle.go Store.declinePodDelete TransactScoped(treelock.Exclusive())",
	"internal/store/idle.go releaseIdleIssueTx treelock.Ensure(treelock.Ensure)",
	"internal/store/issue_release.go Store.issueRelease transactScoped(treelock.Exclusive())",
	"internal/store/issue_suspend.go Store.IssueSuspension ReadScoped(treelock.Exclusive())",
	"internal/store/pause.go Store.Pause TransactScoped(treelock.Exclusive())",
	"internal/store/project_release.go Store.StartProjectRelease TransactScoped(treelock.Exclusive())",
	"internal/store/release_cancel.go Store.cancelIssueRelease TransactScoped(treelock.Exclusive())",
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

func TestEveryTreeWriterTakesTheBarrier(t *testing.T) {
	t.Parallel()
	sites, wrapped, err := walkLockSites(testcheckout.In(t, "../.."))
	if err != nil {
		t.Fatal(err)
	}
	if len(sites) == 0 {
		t.Fatal("the walk saw no lock sites")
	}
	for _, problem := range wrapped {
		t.Errorf("a barrier take or a runner's mark outside the gate and the runner: %s", problem)
	}
	var got []string
	for _, site := range sites {
		got = append(got, site.String())
	}
	slices.Sort(got)
	want := slices.Clone(wantLockSites)
	slices.Sort(want)
	for _, site := range got {
		if !slices.Contains(want, site) {
			t.Errorf("a site takes the barrier that the table does not hold, or with another scope: %s", site)
		}
	}
	for _, site := range want {
		if !slices.Contains(got, site) {
			t.Errorf("a site of the table takes neither barrier: %s", site)
		}
	}
}
