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
// runner (store.TransactScoped), the daemon's wrapper of it (serializedTx), or a take of the
// barrier inside a caller's transaction (treelock.Take, Ensure, RequireTrees, RequireIssues),
// keyed by its file and enclosing function, with the scope it passes as source text.
type lockSite struct{ file, function, call, scope string }

func (s lockSite) String() string {
	return fmt.Sprintf("%s %s %s(%s)", s.file, s.function, s.call, s.scope)
}

// barrierCalls is each call that takes the barrier, with the index of its scope argument; -1 is a
// call whose name is its scope.
var barrierCalls = map[string]int{
	"store.TransactScoped":   3,
	"TransactScoped":         3,
	"serializedTx":           3,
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
// barrier, and each call that takes the barrier inside a closure handed to a plain transaction:
// such a wrapper opens its own transaction around the take, outside the gate and the runner.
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
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Name.Name == "serializedTx" {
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
				if !lifecycleTakes[callee] && !strings.HasPrefix(callee, "treelock.") {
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
// scope it passes: the 33 calls of intake.SerializeFacts, store.Pool.FactTurn and
// treelifecycle.Serialize at f7705423 and the five inside treelifecycle, as this change replaced
// them, and the wrappers that opened a transaction of their own around a treelifecycle call.
var wantLockSites = []string{
	"internal/daemon/backfill.go fillRepositories serializedTx(treelock.Exclusive())",
	"internal/daemon/backfill.go nameRepositories serializedTx(treelock.Exclusive())",
	"internal/daemon/conflict_notice.go outbox.conflictRoleMessage store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/design_news.go workflowRuntime.queueDesignNews store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/merge_forward.go outbox.endMergeForwardAsk store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/notice_exceptions.go outbox.noReaderNoticeDelivered store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/outbox.go outbox.settling store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/outbox_close_wait.go outbox.closeWaitPublish store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/outbox_task_branch.go outbox.writeJoinConflicts serializedTx(treelock.Exclusive())",
	"internal/daemon/parked_decision.go outbox.settleUnderFacts store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/rename_pass.go renamePass.write serializedTx(treelock.Exclusive())",
	"internal/daemon/repositories.go workflowRuntime.followListing store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/repositories.go workflowRuntime.refreshLive serializedTx(treelock.Exclusive())",
	"internal/daemon/workflow.go workflowRuntime.openUncountedRuns store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/workflow.go workflowRuntime.reconcileListing store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/workflow.go workflowRuntime.repairOpenChecks store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/workflow.go workflowRuntime.rootTask store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/workspace_check.go outbox.checkLeftPodWorkspace store.TransactScoped(treelock.Exclusive())",
	"internal/daemon/workspace_check.go outbox.declineRelease store.TransactScoped(treelock.Exclusive())",
	"internal/intake/facts.go ApplyFact store.TransactScoped(treelock.Exclusive())",
	"internal/intake/facts.go recordDuplicate store.TransactScoped(treelock.Exclusive())",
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
		t.Errorf("a barrier take inside a plain transaction, outside the gate and the runner: %s", problem)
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

// The walk's own control: a planted tree with one site through the runner and one wrapper that
// opens a plain transaction around a treelifecycle call answers the first as a site and the second
// as wrapped, and an empty tree answers an error, not an empty list.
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
		"internal/store/helper_site.go": "package store\nfunc helper(ctx context.Context, tx pgx.Tx) error {\n" +
			"\treturn treelock.Ensure(ctx, tx)\n}\n",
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
		"internal/store/scoped_site.go Store.Scoped TransactScoped(treelock.Exclusive())",
	}
	if !slices.Equal(got, want) {
		t.Errorf("sites = %q, want %q", got, want)
	}
	if len(wrapped) != 1 || !strings.HasPrefix(wrapped[0], "internal/store/plain_site.go:4 Store.Plain: treelifecycle.ConfirmCleanup inside a closure Transact opens") {
		t.Errorf("wrapped = %q, want the plain transaction around ConfirmCleanup alone", wrapped)
	}
}
