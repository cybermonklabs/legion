package textcheck

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// intakeTables are the tables whose statements intake owns.
var intakeTables = []string{"consumer_positions", "processed_events"}

var storeLayer = []string{"internal/record", "internal/store"}

var intakeSQLExempt = map[string]string{
	"internal/daemon/launch_profile.go replayLaunches": "the boot's read of the launch rows with no applied fact is a " +
		"statement over claims, which the claims inventory (store/testdata/claims-statements.txt) and its plan and " +
		"trace tests key by this caller; it reads processed_events only to leave out a launch already applied",
}

// Only the store layer sends a statement on a table intake owns. The check reads every Go file of
// the daemon module but its tests and lists each string literal outside the store layer that holds
// a statement on one of intakeTables, a literal joined with + read whole. Each table must have such
// a statement in the store layer too, so a walk that finds nothing fails instead of passing.
func TestOnlyTheStoreLayerHoldsIntakeSQL(t *testing.T) {
	t.Parallel()
	for _, problem := range intakeSQLOutsideTheStore(t, "../..", intakeTables, intakeSQLExempt) {
		t.Error(problem)
	}
}

// The walk finds a statement outside the store layer, whether it is one literal or literals joined
// with +, and reads neither a test file, nor a comment, nor a literal that names a table in no
// statement; it leaves out an exempt function and names an exemption that matches none, and a table
// the store layer sends no statement on.
func TestTheIntakeSQLWalkFindsAStatementOutsideTheStoreLayer(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	statement := "select event_id from " + "processed_events where source = $1"
	files := map[string]string{
		"internal/record/read.go": "package record\n\nconst read = `" + statement + "`\n",
		"internal/intake/read.go": "package intake\n\n// " + statement + "\nconst table = \"processed_events\"\n\n" +
			"func read(column string) string {\n\treturn \"select \" + column + \" from \" + table +\n\t\t\" join processed_events using (source)\"\n}\n",
		"internal/intake/read_test.go": "package intake\n\nconst inTest = `" + statement + "`\n",
		"internal/daemon/boot.go":      "package daemon\n\nfunc census() string {\n\treturn `" + statement + "`\n}\n",
	}
	for name, source := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	exempt := map[string]string{"internal/daemon/boot.go census": "planted", "internal/daemon/gone.go read": "planted"}
	got := intakeSQLOutsideTheStore(t, root, []string{"processed_events", "intake_failures"}, exempt)
	want := []string{
		filepath.ToSlash(filepath.Join(root, "internal/intake/read.go")) + ":7 read sends a statement on processed_events outside the store layer",
		"internal/daemon/gone.go read: exempt, but it sends no statement on an intake table any more; take it out of the exemptions",
		"the walk saw no statement on intake_failures in the store layer, so it cannot say none is outside it",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the walk over a planted tree answered\n\t%s\nwant\n\t%s", strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
}

var statementWords = regexp.MustCompile(`(?i)\b(select|insert|update|delete|merge|truncate)\b`)

func intakeSQLOutsideTheStore(t *testing.T, root string, tables []string, exempt map[string]string) []string {
	t.Helper()
	names := make(map[string]*regexp.Regexp, len(tables))
	for _, table := range tables {
		names[table] = regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(table) + `\b`)
	}
	var problems []string
	inStore := map[string]bool{}
	used := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name := entry.Name(); name == "node_modules" || name == "vendor" || name == "testdata" || (strings.HasPrefix(name, ".") && path != root) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		relative := relativePath(root, path)
		store := slices.Contains(storeLayer, filepath.ToSlash(filepath.Dir(relative)))
		fileSet := token.NewFileSet()
		file, err := parser.ParseFile(fileSet, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			function := ""
			if declared, ok := decl.(*ast.FuncDecl); ok {
				function = declared.Name.Name
			}
			eachLiteral(decl, func(text string, at token.Pos) {
				if !statementWords.MatchString(text) {
					return
				}
				for _, table := range tables {
					if !names[table].MatchString(text) {
						continue
					}
					if store {
						inStore[table] = true
						continue
					}
					if key := relative + " " + function; exempt[key] != "" {
						used[key] = true
						continue
					}
					problems = append(problems, filepath.ToSlash(path)+":"+strconv.Itoa(fileSet.Position(at).Line)+" "+function+
						" sends a statement on "+table+" outside the store layer")
				}
			})
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read the daemon's Go files: %v", err)
	}
	for key := range exempt {
		if !used[key] {
			problems = append(problems, key+": exempt, but it sends no statement on an intake table any more; take it out of the exemptions")
		}
	}
	slices.Sort(problems)
	for _, table := range tables {
		if !inStore[table] {
			problems = append(problems, "the walk saw no statement on "+table+" in the store layer, so it cannot say none is outside it")
		}
	}
	return problems
}

func eachLiteral(node ast.Node, found func(text string, at token.Pos)) {
	var visit func(ast.Node) bool
	visit = func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.BinaryExpr:
			if node.Op != token.ADD {
				return true
			}
			var parts []string
			for _, operand := range joined(node) {
				if literal, ok := operand.(*ast.BasicLit); ok && literal.Kind == token.STRING {
					parts = append(parts, literalText(literal))
				} else {
					ast.Inspect(operand, visit)
				}
			}
			found(strings.Join(parts, " "), node.Pos())
			return false
		case *ast.BasicLit:
			if node.Kind == token.STRING {
				found(literalText(node), node.Pos())
			}
		}
		return true
	}
	ast.Inspect(node, visit)
}

func joined(expr ast.Expr) []ast.Expr {
	switch expr := expr.(type) {
	case *ast.BinaryExpr:
		if expr.Op == token.ADD {
			return append(joined(expr.X), joined(expr.Y)...)
		}
	case *ast.ParenExpr:
		return joined(expr.X)
	}
	return []ast.Expr{expr}
}

func literalText(literal *ast.BasicLit) string {
	text, err := strconv.Unquote(literal.Value)
	if err != nil {
		return literal.Value
	}
	return text
}
