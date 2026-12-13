package daemon

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// lockSite is one call of the daemon's production code that takes the project barrier: the
// runner (store.TransactScoped), or a take of the barrier inside a caller's transaction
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
	"TransactScoped":         3,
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

// testpgImport is the test-only database package, which production code must not import: its
// TakeExclusive and Held stand a test's transaction in for the runner's (treelock.Held.MarkRunner).
// Its Bazel target is testonly as well.
const testpgImport = "github.com/sjawhar/legion/daemon/internal/testpg"

// calleeName is call's callee as source text, "pkg.Name" or "Name", or "" for any other callee.
func calleeName(call *ast.CallExpr) string {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		if pkg, ok := fun.X.(*ast.Ident); ok {
			return pkg.Name + "." + fun.Sel.Name
		}
	}
	return ""
}

// walkLockSites parses every production file of module and answers each site that takes the
// barrier, and each problem: a call that takes the barrier inside a closure handed to a plain
// transaction, which opens its own transaction around the take, outside the gate and the runner
// (treelock refuses such a take at any depth, ErrNotRunner; the walk names the ones a closure makes
// itself), a mark of a held record as the runner's anywhere but in the runner, a call of
// treelock.HoldExclusiveForTests, which passes in a test binary and panics in production, and an
// import of testpg (or a package under it), whose TakeExclusive and Held mark a record as the
// runner's for a test's own transaction.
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
	var sites []lockSite
	var wrapped []string
	for _, name := range bytes.Split(bytes.TrimSuffix(files, []byte{0}), []byte{0}) {
		path := string(name)
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, filepath.Join(module, path), nil, 0)
		if err != nil {
			return nil, nil, fmt.Errorf("parse %s: %w", path, err)
		}
		for _, spec := range file.Imports {
			if imported := strings.Trim(spec.Path.Value, `"`); imported == testpgImport || strings.HasPrefix(imported, testpgImport+"/") {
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
				callee := calleeName(call)
				if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "MarkRunner" {
					wrapped = append(wrapped, fmt.Sprintf("%s:%d %s: marks a held record as the runner's outside store.TransactScoped",
						path, fset.Position(call.Pos()).Line, function))
				}
				if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "HoldExclusiveForTests" {
					wrapped = append(wrapped, fmt.Sprintf("%s:%d %s: calls treelock.HoldExclusiveForTests, a test's holder of the barrier, which panics outside a test binary",
						path, fset.Position(call.Pos()).Line, function))
				}
				if index, ok := barrierCalls[callee]; ok {
					scope := callee
					if index >= 0 && index < len(call.Args) {
						var text bytes.Buffer
						if err := formatNode(&text, fset, call.Args[index]); err == nil {
							scope = text.String()
						}
					}
					sites = append(sites, lockSite{file: path, function: function, call: callee, scope: scope})
				}
				if _, take := barrierCalls[callee]; take && !strings.HasPrefix(callee, "treelock.") {
					return true
				}
				// Only a take is refused in a plain transaction's closure: a treelock call that takes no
				// lock and marks no record (a read's guard, treelock.ProjectRead, or a scope's constructor)
				// may sit there, as internal/record's fence test puts a read's guard on the context the
				// read runs under.
				if _, take := barrierCalls[callee]; !take && !lifecycleTakes[callee] {
					return true
				}
				if opener := plainOpener(stack); opener != "" {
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
func plainOpener(stack []ast.Node) string {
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
		if name := calleeName(call); plainTransactions[name] && slices.Contains(call.Args, ast.Expr(literal)) {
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
// opened a transaction of their own around a treelifecycle call, and the callers whose transaction
// a barrier take joins (Service.Pause, the pod release route, cancelRelease, the no-reader notice's
// end and re-hold, and the finish of a refused no-reader notice).
var wantLockSites = []string{
	"internal/api/pod_release.go server.confirmPodRelease store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/backfill.go fillRepositories store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/backfill.go nameRepositories store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/conflict_notice.go outbox.conflictRoleMessage store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/design_news.go workflowRuntime.queueDesignNews store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/merge_forward.go outbox.endMergeForwardAsk store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/notice_exceptions.go outbox.noReaderNoticeDelivered store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/notice_exceptions.go outbox.noReaderRecordEnded store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/notice_exceptions.go outbox.reholdNotice store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/outbox.go outbox.cancelRelease store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/outbox.go outbox.endRefusedNoReader store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/outbox.go outbox.settling store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/outbox_close_wait.go outbox.closeWaitPublish store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/outbox_task_branch.go outbox.writeJoinConflicts store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/parked_decision.go outbox.settleUnderFacts store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/rename_pass.go renamePass.write store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/repositories.go workflowRuntime.followListing store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/repositories.go workflowRuntime.refreshLive store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/workflow.go workflowRuntime.openUncountedRuns store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/workflow.go workflowRuntime.reconcileListing store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/workflow.go workflowRuntime.repairOpenChecks store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/workflow.go workflowRuntime.rootTask store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/workspace_check.go outbox.checkLeftPodWorkspace store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/workspace_check.go outbox.declineRelease store.TransactScoped(treelock.Exclusive())",
	"internal/intake/facts.go ApplyFact store.TransactScoped(treelock.Exclusive())",
	"internal/intake/facts.go recordDuplicate store.TransactScoped(treelock.Exclusive())",
	"internal/pause/pause.go Service.Pause store.TransactScoped(treelock.Exclusive())",
	"internal/store/idle.go Store.ReleaseIdleIssue TransactScoped(treelock.Exclusive())",
	"internal/store/idle.go Store.declinePodDelete TransactScoped(treelock.Exclusive())",
	"internal/store/idle.go releaseIdleIssueTx treelock.Ensure(treelock.Ensure)",
	"internal/store/issue_release.go Store.issueRelease TransactScoped(treelock.Exclusive())",
	"internal/store/issue_suspend.go Store.IssueSuspension TransactScoped(treelock.Exclusive())",
	"internal/store/pause.go Store.Pause TransactScoped(treelock.Exclusive())",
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
	"internal/store/workspace_release.go Store.PodReleaseConfirmationNow TransactScoped(treelock.Exclusive())",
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

// The walk's own control: a planted tree with one site through the runner, one wrapper that opens a
// plain transaction around a treelifecycle call, one around a treelock take, one mark of a held
// record as the runner's outside the runner, one production *Tx helper that calls
// treelock.HoldExclusiveForTests (which panics in a production binary), and one production file
// that imports testpg (whose TakeExclusive and Held mark the record) answers the first as a site and
// the other five as problems, and an empty tree answers an error, not an empty list. A plain
// transaction whose closure guards its read with treelock.ProjectRead, which takes and marks
// nothing, is no problem.
func TestTheWriterWalkSeesAPlainTransactionAroundALifecycleTake(t *testing.T) {
	t.Parallel()
	fixture := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", fixture).CombinedOutput(); err != nil {
		t.Fatalf("init control: %v: %s", err, out)
	}
	if _, _, err := walkLockSites(fixture); err == nil {
		t.Fatal("the walk of a tree with no Go files answered no error")
	}
	for name, text := range map[string]string{
		"internal/store/scoped_site.go": "package store\nfunc (s *Store) Scoped(ctx context.Context) error {\n" +
			"\treturn TransactScoped(ctx, s.pool, \"w\", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {\n" +
			"\t\t_, err := treelifecycle.Open(ctx, tx, \"P\", \"T\", treelifecycle.AuthorityWorkflow)\n\t\treturn err\n\t})\n}\n",
		"internal/store/plain_site.go": "package store\nfunc (s *Store) Plain(ctx context.Context) error {\n" +
			"\treturn Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {\n" +
			"\t\treturn treelifecycle.ConfirmCleanup(ctx, tx, \"P\", \"T\", 1)\n\t})\n}\n",
		"internal/store/plain_take_site.go": "package store\nfunc (s *Store) PlainTake(ctx context.Context) error {\n" +
			"\treturn Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {\n" +
			"\t\treturn treelock.Take(ctx, tx, treelock.Exclusive())\n\t})\n}\n",
		"internal/store/plain_guard_site.go": "package store\nfunc (s *Store) PlainGuard(ctx context.Context) error {\n" +
			"\treturn Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {\n" +
			"\t\tif err := treelock.ProjectRead(ctx); err != nil {\n\t\t\treturn err\n\t\t}\n\t\treturn nil\n\t})\n}\n",
		"internal/store/helper_site.go": "package store\nfunc helper(ctx context.Context, tx pgx.Tx) error {\n" +
			"\treturn treelock.Ensure(ctx, tx)\n}\n",
		"internal/store/mark_site.go": "package store\nfunc mark(ctx context.Context) {\n" +
			"\ttreelock.HeldOf(ctx).MarkRunner()\n}\n",
		"internal/store/hold_site.go": "package store\nfunc zzHoldTx(ctx context.Context, tx pgx.Tx, project string) error {\n" +
			"\treturn treelock.HoldExclusiveForTests(ctx, tx, project)\n}\n",
		"internal/daemon/forged_site.go": "package daemon\nimport \"github.com/sjawhar/legion/daemon/internal/testpg\"\n" +
			"func forged(ctx context.Context, tx pgx.Tx) error {\n\treturn testpg.TakeExclusive(ctx, tx)\n}\n",
	} {
		path := filepath.Join(fixture, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	add := exec.Command("git", "add", "--all")
	add.Dir = fixture
	if out, err := add.CombinedOutput(); err != nil {
		t.Fatalf("track control files: %v: %s", err, out)
	}
	sites, wrapped, err := walkLockSites(fixture)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, site := range sites {
		got = append(got, site.String())
	}
	slices.Sort(got)
	want := []string{
		"internal/store/helper_site.go helper treelock.Ensure(treelock.Ensure)",
		"internal/store/plain_take_site.go Store.PlainTake treelock.Take(treelock.Exclusive())",
		"internal/store/scoped_site.go Store.Scoped TransactScoped(treelock.Exclusive())",
	}
	if !slices.Equal(got, want) {
		t.Errorf("sites = %q, want %q", got, want)
	}
	slices.Sort(wrapped)
	wantWrapped := []string{
		"internal/daemon/forged_site.go:2: imports internal/testpg, whose helpers forge the runner's mark",
		"internal/store/hold_site.go:3 zzHoldTx: calls treelock.HoldExclusiveForTests",
		"internal/store/mark_site.go:3 mark: marks a held record as the runner's outside store.TransactScoped",
		"internal/store/plain_site.go:4 Store.Plain: treelifecycle.ConfirmCleanup inside a closure Transact opens",
		"internal/store/plain_take_site.go:4 Store.PlainTake: treelock.Take inside a closure Transact opens",
	}
	if len(wrapped) != len(wantWrapped) {
		t.Errorf("wrapped = %q, want the testpg import, the call of HoldExclusiveForTests, the mark outside the runner and the plain transactions around ConfirmCleanup and Take, and not the read guard", wrapped)
		return
	}
	for i, prefix := range wantWrapped {
		if !strings.HasPrefix(wrapped[i], prefix) {
			t.Errorf("wrapped[%d] = %q, want %q…", i, wrapped[i], prefix)
		}
	}
}
