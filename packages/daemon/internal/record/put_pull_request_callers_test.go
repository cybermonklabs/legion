package record

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// putPullRequestCallers are the functions of the daemon's source that may call PutPullRequest, by
// package and name (functionName), each with the one kind of write it passes: the engine's one
// write path, which asks the merge-state read a moved base or a reopen owes (workflow's
// putPullRequest), passes PullRequestWriteMove, and the three that write back a row they read with
// its base and state unchanged pass PullRequestWriteBack. No function of the daemon's source passes
// PullRequestWritePut, a test's own fixture's.
var putPullRequestCallers = map[string]string{
	"internal/admit (*Admission).readmit":        "PullRequestWriteBack",
	"internal/workflow (*Engine).checks":         "PullRequestWriteBack",
	"internal/workflow (*Engine).putPullRequest": "PullRequestWriteMove",
	"internal/workflow recordAskEnd":             "PullRequestWriteBack",
	"internal/workflow (*Engine).reopenLeftRow":  "PullRequestWriteBack",
	"internal/workflow (*Engine).writeLeftRow":   "PullRequestWriteLeftEnd",
}

// PutPullRequest's upsert is the one statement that may change a pull request's base or state:
// it names its kind of write for the database for that statement alone (underPullRequestWrite).
// Nothing in the daemon reads the kind. In tests the base and state log (on every testpg clone,
// sqlcheck.InstallBaseStateLog) logs a write of either column under no kind, and a move under
// PullRequestWriteBack, and the test that made it fails once it ends. So the kind a caller passes
// is the privilege: only the engine's write path may pass the kind that moves, and a new caller
// would move a pull request's base, or reopen it, without the merge-state read a shared fact's
// read of the open pull requests on a base relies on (treelock.ProjectReadOfBase). Each call names
// its kind by the constant, so the scan reads the kind at the call. The control is that the scan
// finds each listed caller passing its kind.
func TestOnlyTheEngineWritePathCallsPutPullRequest(t *testing.T) {
	t.Parallel()
	scan := scanPullRequestWrites(t)
	for caller, kind := range putPullRequestCallers {
		if !slices.Contains(scan.calls, caller+" | "+kind) {
			t.Errorf("the scan finds no call of PutPullRequest in %s passing %s, which putPullRequestCallers lists: it cannot see the callers", caller, kind)
		}
	}
	for _, call := range scan.calls {
		caller, kind, _ := strings.Cut(call, " | ")
		if want, listed := putPullRequestCallers[caller]; !listed || kind != want {
			t.Errorf("%s calls PutPullRequest with %s: only the engine's write path (workflow's putPullRequest) may pass PullRequestWriteMove, and putPullRequestCallers lists the three that may pass PullRequestWriteBack", caller, kind)
		}
	}
}

// Only PutPullRequest names a kind of write for the database: it sets the setting
// pullRequestWriteSetting through underPullRequestWrite for its own statement and resets it before
// it returns, so no other statement of the transaction is written under it. A function that set
// the setting itself would write under the engine's kind with no check of what it writes. So
// underPullRequestWrite is called from PutPullRequest alone, the constant naming the setting is
// read by underPullRequestWrite alone, the setting's name is spelled nowhere else in the daemon's
// source but in that constant and in the tests' trigger that reads it (sqlcheck's baseStateLog,
// which cannot import record), and no function outside record names a kind of write but as the
// kind it passes to PutPullRequest (TestOnlyTheEngineWritePathCallsPutPullRequest), nor converts a
// value to the kind's type. The control is that the scan finds each of the allowed places.
func TestOnlyPutPullRequestNamesAPullRequestWrite(t *testing.T) {
	t.Parallel()
	scan := scanPullRequestWrites(t)
	allowed := map[string][]string{
		"the setting's name":      {"internal/record/pull_request_write.go a package-level declaration", "internal/testpg/sqlcheck/basestate.go a package-level declaration"},
		"pullRequestWriteSetting": {"internal/record underPullRequestWrite"},
		"underPullRequestWrite": {"internal/record (*Postgres).PutPullRequest", "internal/record (*Postgres).ReopenPullRequestEndedWhileLeft",
			"internal/record (*Postgres).ReopenPullRequestsEndedWhileLeft"},
	}
	found := map[string][]string{"the setting's name": scan.settingName, "pullRequestWriteSetting": scan.setting, "underPullRequestWrite": scan.setter}
	for what, places := range allowed {
		for _, place := range places {
			if !slices.Contains(found[what], place) {
				t.Errorf("the scan finds %s in no place of %s, which it allows: it cannot see where the source names it", what, place)
			}
		}
		for _, place := range found[what] {
			if !slices.Contains(places, place) {
				t.Errorf("%s names %s: only PutPullRequest may name a kind of write of a pull request for the database, for its own statement", place, what)
			}
		}
	}
	for _, reference := range scan.kinds {
		t.Errorf("%s: outside record a kind of write is named only as the kind a listed caller passes to PutPullRequest", reference)
	}
}

// recordPath is the import path of package record.
const recordPath = "github.com/sjawhar/legion/daemon/internal/record"

// settingName is the name of the setting that names a write of a pull request (pullRequestWriteSetting).
const settingName = "legion.pull_request_write"

// pullRequestWriteScan is what the daemon's non-test source names of a write of a pull request.
type pullRequestWriteScan struct {
	// calls is each call of PutPullRequest, "<package> <function> | <kind>", with the kind the
	// constant its last argument names; a use of PutPullRequest that is no call, or whose kind is
	// not a constant of record's, says so in place of the kind.
	calls []string
	// kinds is each reference outside record to a kind of write, or to the kinds' type, that is not
	// the last argument of a call of PutPullRequest.
	kinds []string
	// settingName is each place that spells the setting's name in a string literal, by file and
	// function, and each SQL file that holds it, by file.
	settingName []string
	// setting and setter are the functions of record that name pullRequestWriteSetting and
	// underPullRequestWrite.
	setting, setter []string
}

// pullRequestWriteNames are record's kinds of write of a pull request, and their type.
var pullRequestWriteNames = []string{"PullRequestWriteMove", "PullRequestWriteBack", "PullRequestWritePut", "PullRequestWriteLeftEnd", "PullRequestWrite"}

// scanPullRequestWrites reads every non-test Go file and every SQL file under cmd and internal of
// the daemon's source. It reads no other file: under Bazel the walk also reaches the test's own
// binary, which holds the setting's name.
func scanPullRequestWrites(t *testing.T) pullRequestWriteScan {
	t.Helper()
	root := filepath.Join("..", "..")
	var scan pullRequestWriteScan
	files, sqlFiles := 0, 0
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(file string, entry fs.DirEntry, err error) error {
			if err == nil && entry.IsDir() && (entry.Name() == "testdata" || strings.HasPrefix(entry.Name(), ".") || strings.HasPrefix(entry.Name(), "_")) {
				return filepath.SkipDir
			}
			if err != nil || entry.IsDir() || strings.HasSuffix(file, "_test.go") {
				return err
			}
			rel, err := filepath.Rel(root, file)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if strings.HasSuffix(file, ".sql") {
				sqlFiles++
				body, err := os.ReadFile(file)
				if err == nil && strings.Contains(string(body), settingName) {
					scan.settingName = append(scan.settingName, rel)
				}
				return err
			}
			if !strings.HasSuffix(file, ".go") {
				return nil
			}
			files++
			parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			scan.file(rel, parsed)
			return nil
		})
		if err != nil {
			t.Fatalf("read the source under %s: %v", dir, err)
		}
	}
	if files < 100 || sqlFiles < 50 {
		t.Fatalf("read %d non-test Go files and %d SQL files of the daemon's source, want the whole of it", files, sqlFiles)
	}
	return scan
}

// file adds what parsed, the file rel, names of a write of a pull request.
func (scan *pullRequestWriteScan) file(rel string, parsed *ast.File) {
	pkg := filepath.ToSlash(filepath.Dir(rel))
	inRecord := pkg == "internal/record"
	local := ""
	for _, spec := range parsed.Imports {
		if strings.Trim(spec.Path.Value, `"`) != recordPath {
			continue
		}
		local = "record"
		if spec.Name != nil {
			local = spec.Name.Name
		}
	}
	// kindOf is the kind of write an expression names, "" for none.
	kindOf := func(node ast.Node) string {
		switch typed := node.(type) {
		case *ast.SelectorExpr:
			if x, ok := typed.X.(*ast.Ident); ok && local != "" && x.Name == local && slices.Contains(pullRequestWriteNames, typed.Sel.Name) {
				return typed.Sel.Name
			}
		case *ast.Ident:
			if (inRecord || local == ".") && slices.Contains(pullRequestWriteNames, typed.Name) {
				return typed.Name
			}
		}
		return ""
	}
	for _, decl := range parsed.Decls {
		function := "a package-level declaration"
		declared := map[*ast.Ident]bool{}
		switch typed := decl.(type) {
		case *ast.FuncDecl:
			function = functionName(typed)
			declared[typed.Name] = true
		case *ast.GenDecl:
			for _, spec := range typed.Specs {
				switch named := spec.(type) {
				case *ast.ValueSpec:
					for _, name := range named.Names {
						declared[name] = true
					}
				case *ast.TypeSpec:
					declared[named.Name] = true
				}
			}
		}
		name := pkg + " " + function
		calls := map[ast.Node]bool{}
		passed := map[ast.Node]bool{}
		ast.Inspect(decl, func(node ast.Node) bool {
			switch typed := node.(type) {
			case *ast.CallExpr:
				if selector, ok := typed.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "PutPullRequest" {
					calls[selector] = true
					kind := "no constant of record's kinds of write"
					if len(typed.Args) > 0 {
						last := typed.Args[len(typed.Args)-1]
						if named := kindOf(last); named != "" && named != "PullRequestWrite" {
							kind = named
							passed[last] = true
						}
					}
					scan.calls = append(scan.calls, name+" | "+kind)
				}
			case *ast.SelectorExpr:
				if typed.Sel.Name == "PutPullRequest" && !calls[typed] {
					scan.calls = append(scan.calls, name+" | no kind, as a function value")
				}
			case *ast.BasicLit:
				if typed.Kind == token.STRING && strings.Contains(typed.Value, settingName) {
					scan.settingName = append(scan.settingName, rel+" "+function)
				}
			case *ast.Ident:
				if inRecord && !declared[typed] {
					switch typed.Name {
					case "pullRequestWriteSetting":
						scan.setting = append(scan.setting, name)
					case "underPullRequestWrite":
						scan.setter = append(scan.setter, name)
					}
				}
			}
			if !inRecord && !passed[node] {
				if kind := kindOf(node); kind != "" {
					scan.kinds = append(scan.kinds, name+" names "+local+"."+kind)
				}
			}
			return true
		})
	}
}
