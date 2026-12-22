package daemon

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

var outboxMutation = regexp.MustCompile(`(?is)\b(?:delete\s+from|update)\s+(?:public\.)?outbox\b`)
var outboxUpsert = regexp.MustCompile(`(?is)\binsert\s+into\s+(?:public\.)?outbox\b[^;]*\bon\s+conflict\b[^;]*\bdo\s+update\b`)
var gatewayClassUpsert = regexp.MustCompile(`(?is)^\s*on\s+conflict\s*\(\s*issue\s*,\s*payload\s*\)\s+where\s+kind\s*=\s*'gateway_class'\s+do\s+update\b`)

// outboxChange is one function of the daemon's production source that runs SQL which deletes,
// updates or upserts stored outbox rows: how many such statements it runs, how many of those
// carry the predicate of readable rows, and its source.
type outboxChange struct {
	statements, guarded int
	source              string
}

// outboxChanges lists every function of the daemon's production source that runs SQL which
// deletes, updates or upserts stored outbox rows, keyed "<file under packages/daemon>:<function>".
// A statement a package-level variable holds counts for the function that runs it (aliases). A
// statement carries the predicate where the expression that builds it names outboxReadable, the
// identifier of record's predicate and of store's copy.
func outboxChanges(t *testing.T) map[string]outboxChange {
	t.Helper()
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the daemon source")
	}
	root := filepath.Dir(filepath.Dir(filepath.Dir(testcheckout.Runfile(source))))
	aliases := map[string]string{
		"internal/record/store.go:claimRowSQL":                         "internal/record/store_outbox_leases.go:ClaimRow",
		"internal/record/store.go:markPauseHeldRowsSQL":                "internal/record/store_outbox_readers.go:MarkPauseHeldRows",
		"internal/record/store_outbox_queue.go:enqueueGatewayClassSQL": "internal/record/store_outbox_queue.go:enqueueGatewayClass",
	}
	changes := map[string]outboxChange{}
	err := filepath.WalkDir(filepath.Join(root, "internal"), func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if entry.Name() == "testdata" || strings.HasPrefix(entry.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		for _, decl := range file.Decls {
			owner := func(ast.Node) string { return "" }
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				key := rel + ":" + decl.Name.Name
				var text bytes.Buffer
				if err := format.Node(&text, fset, decl); err != nil {
					return err
				}
				change := changes[key]
				change.source = text.String()
				changes[key] = change
				owner = func(ast.Node) string { return key }
			case *ast.GenDecl:
				owner = func(n ast.Node) string {
					for _, spec := range decl.Specs {
						value, ok := spec.(*ast.ValueSpec)
						if !ok || len(value.Names) != 1 || n.Pos() < value.Pos() || n.End() > value.End() {
							continue
						}
						return aliases[rel+":"+value.Names[0].Name]
					}
					return ""
				}
			}
			var stack []ast.Node
			ast.Inspect(decl, func(n ast.Node) bool {
				if n == nil {
					stack = stack[:len(stack)-1]
					return true
				}
				stack = append(stack, n)
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				text, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Errorf("%s: %v", fset.Position(lit.Pos()), err)
					return true
				}
				if !outboxMutation.MatchString(text) && !outboxUpsert.MatchString(text) && !gatewayClassUpsert.MatchString(text) {
					return true
				}
				key := owner(lit)
				if key == "" {
					t.Errorf("%s: outbox-changing SQL in %s that no function runs and no alias names", fset.Position(lit.Pos()), rel)
					return true
				}
				change := changes[key]
				change.statements++
				if namesReadable(statementOf(stack)) {
					change.guarded++
				}
				changes[key] = change
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for key, change := range changes {
		if change.statements == 0 {
			delete(changes, key)
		}
	}
	if len(changes) == 0 {
		t.Fatal("found no outbox-changing SQL; the inventory did not read the source")
	}
	return changes
}

// statementOf is the expression that builds the statement whose literal ends stack: the literal
// with every concatenation, parenthesis and conversion around it.
func statementOf(stack []ast.Node) ast.Node {
	statement := stack[len(stack)-1]
	for i := len(stack) - 2; i >= 0; i-- {
		switch parent := stack[i].(type) {
		case *ast.BinaryExpr:
			if parent.Op != token.ADD {
				return statement
			}
		case *ast.ParenExpr:
		case *ast.CallExpr:
			if len(parent.Args) != 1 {
				return statement
			}
		default:
			return statement
		}
		statement = stack[i]
	}
	return statement
}

// namesReadable is whether expression names the identifier outboxReadable.
func namesReadable(expression ast.Node) bool {
	found := false
	ast.Inspect(expression, func(n ast.Node) bool {
		if ident, ok := n.(*ast.Ident); ok && ident.Name == "outboxReadable" {
			found = true
		}
		return !found
	})
	return found
}

// everyOutboxChangeHasReadableGuard fails for each function of outboxChanges that does not take
// its rows from outboxread.LockReadable, and for each of its statements that does not carry the
// predicate of readable rows.
func everyOutboxChangeHasReadableGuard(t *testing.T) {
	changes := outboxChanges(t)
	count := 0
	for site, change := range changes {
		count += change.statements
		if change.source == "" {
			t.Errorf("%s has %d outbox-changing statements but no owning function", site, change.statements)
			continue
		}
		if !strings.Contains(change.source, "outboxread.LockReadable(") {
			t.Errorf("%s has %d outbox-changing statements and takes no readable-row lock", site, change.statements)
		}
		if change.guarded != change.statements {
			t.Errorf("%s has %d outbox-changing statements and %d carry the readable-row predicate", site, change.statements, change.guarded)
		}
	}
	t.Logf("inventoried %d outbox-changing statements in %d owners", count, len(changes))
}
