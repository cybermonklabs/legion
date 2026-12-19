package textcheck

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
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
	root := "../.."
	names := make(map[string]*regexp.Regexp, len(intakeTables))
	for _, table := range intakeTables {
		names[table] = regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(table) + `\b`)
	}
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
				for _, table := range intakeTables {
					if !names[table].MatchString(text) {
						continue
					}
					if store {
						inStore[table] = true
						continue
					}
					if key := relative + " " + function; intakeSQLExempt[key] != "" {
						used[key] = true
						continue
					}
					t.Errorf("%s:%d %s sends a statement on %s outside the store layer", filepath.ToSlash(path), fileSet.Position(at).Line, function, table)
				}
			})
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read the daemon's Go files: %v", err)
	}
	for key := range intakeSQLExempt {
		if !used[key] {
			t.Errorf("%s: exempt, but it sends no statement on an intake table any more; take it out of the exemptions", key)
		}
	}
	for _, table := range intakeTables {
		if !inStore[table] {
			t.Errorf("the walk saw no statement on %s in the store layer, so it cannot say none is outside it", table)
		}
	}
}

var statementWords = regexp.MustCompile(`(?i)\b(select|insert|update|delete|merge|truncate)\b`)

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
