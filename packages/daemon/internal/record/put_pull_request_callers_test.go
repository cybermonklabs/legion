package record

import (
	"go/ast"
	"path"
	"path/filepath"
	"slices"
	"testing"
)

// putPullRequestCallers are the functions of the daemon's source that may name PutPullRequest, by
// package and name (functionName): the engine's one write path, which asks the merge-state read a
// moved base or a reopen owes (workflow's putPullRequest), and the three that write back a row they
// read with its base and state unchanged.
var putPullRequestCallers = []string{
	"internal/admit (*Admission).readmit",
	"internal/workflow (*Engine).checks",
	"internal/workflow (*Engine).putPullRequest",
	"internal/workflow recordAskEnd",
}

// PutPullRequest's upsert is the one statement that may change a pull request's base or state
// (the database refuses a write of either column under no mark of that path: testpg's clones carry
// the log sqlcheck.InstallBaseStateLog adds), and only the engine's write
// path and the three callers that write back a row unchanged name it: a new caller would move a
// pull request's base, or reopen it, without the merge-state read a shared fact's read of the open
// pull requests on a base relies on (treelock.ProjectReadOfBase). The control is that the scan finds
// each listed caller.
func TestOnlyTheEngineWritePathCallsPutPullRequest(t *testing.T) {
	t.Parallel()
	var callers []string
	files := 0
	for _, dir := range []string{"cmd", "internal"} {
		files += eachDeclaration(t, filepath.Join("..", ".."), dir, func(file, function string, decl ast.Decl) {
			ast.Inspect(decl, func(node ast.Node) bool {
				if selector, ok := node.(*ast.SelectorExpr); ok && selector.Sel.Name == "PutPullRequest" {
					callers = append(callers, path.Dir(file)+" "+function)
				}
				return true
			})
		})
	}
	if files < 100 {
		t.Fatalf("read %d non-test Go files of the daemon's source, want the whole of it", files)
	}
	for _, caller := range putPullRequestCallers {
		if !slices.Contains(callers, caller) {
			t.Errorf("the scan finds no use of PutPullRequest in %s, which putPullRequestCallers lists: it cannot see the callers", caller)
		}
	}
	for _, caller := range callers {
		if !slices.Contains(putPullRequestCallers, caller) {
			t.Errorf("%s names PutPullRequest: only the engine's write path (workflow's putPullRequest) may write a pull request whose base or state it changes, and putPullRequestCallers lists the others", caller)
		}
	}
}
