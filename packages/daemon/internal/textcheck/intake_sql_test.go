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
var intakeTables = []string{"processed_events", "intake_epochs", "intake_failures"}

// storeLayer is the store layer, by directory under packages/daemon: the only packages that may
// send a statement on a table intake owns.
var storeLayer = []string{"internal/record", "internal/store"}

// intakeSQLExempt names the functions outside the store layer that send a statement on a table
// intake owns, by file and function, each with why.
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

// statementWords open a statement that reads or writes a table.
var statementWords = regexp.MustCompile(`(?i)\b(select|insert|update|delete|merge|truncate)\b`)

// intakeSQLOutsideTheStore reads every Go file under root but its tests and names, by file:line
// and function, each string literal outside the store layer that holds a statement on one of
// tables, leaving out the exempt functions, keyed by their file relative to root and their name; it
// names each exemption that matched no statement, and each table the store layer sends no statement
// on. A run of literals joined with + is read as one.
func intakeSQLOutsideTheStore(t *testing.T, root string, tables []string, exempt map[string]string) []string {
	t.Helper()
	names := make(map[string]*regexp.Regexp, len(tables))
	for _, table := range tables {
		names[table] = regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(table) + `\b`)
	}
	var problems []string
	inStore := map[string]int{}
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
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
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
						inStore[table]++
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
		if inStore[table] == 0 {
			problems = append(problems, "the walk saw no statement on "+table+" in the store layer, so it cannot say none is outside it")
		}
	}
	return problems
}

// eachLiteral gives found the text of each string literal under node, and of each run of literals
// joined with +, read as one text with a space for each part that is not a literal, at the run's
// start. Comments are not literals, so prose is not read.
func eachLiteral(node ast.Node, found func(text string, at token.Pos)) {
	var visit func(ast.Node) bool
	visit = func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.BinaryExpr:
			if node.Op != token.ADD {
				return true
			}
			var parts []string
			var others []ast.Expr
			joined(node, &parts, &others)
			if len(parts) > 0 {
				found(strings.Join(parts, " "), node.Pos())
			}
			for _, other := range others {
				ast.Inspect(other, visit)
			}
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

// joined adds to parts the text of each string literal of the + run expr, in order, and to others
// each operand of the run that is not a literal.
func joined(expr ast.Expr, parts *[]string, others *[]ast.Expr) {
	switch expr := expr.(type) {
	case *ast.BinaryExpr:
		if expr.Op == token.ADD {
			joined(expr.X, parts, others)
			joined(expr.Y, parts, others)
			return
		}
	case *ast.ParenExpr:
		joined(expr.X, parts, others)
		return
	case *ast.BasicLit:
		if expr.Kind == token.STRING {
			*parts = append(*parts, literalText(expr))
			return
		}
	}
	*parts = append(*parts, "")
	*others = append(*others, expr)
}

func literalText(literal *ast.BasicLit) string {
	text, err := strconv.Unquote(literal.Value)
	if err != nil {
		return literal.Value
	}
	return text
}
