//go:build !race

// The functions behind lock_wait_scan_test.go's reading of a statement: the server's migrations
// as the lock-wait inventory reads them, the SQL functions they define whose body only takes a
// lock that waits, and a statement whose only work is to call one; and the locals of a Go function
// that the scan folds into its statements. It declares no Test* function of its own.

package api

//ci:reads packages/envoy/internal/dispatch/store/migrations/*.up.sql `packages/envoy/internal/dispatch/api/lock_wait_functions_test.go#readServerMigrations` reads every forward migration of the server as text, for the lock functions it defines, when `packages/envoy/internal/dispatch/api/lock_wait_scan_test.go#takeLockWaitInventory` runs for `packages/envoy/internal/dispatch/api/lock_wait_guard_test.go#TestEveryLockOnlyStatementWaitsThroughTheLockWaitHelpers`, `packages/envoy/internal/dispatch/api/lock_wait_guard_test.go#TestTheLockWaitGuardSeesAPlantedLock`, `packages/envoy/internal/dispatch/api/lock_wait_spelling_test.go#TestTheLockWaitGuardSeesATableLockSpelledWithoutTable` and `packages/envoy/internal/dispatch/api/lock_wait_spelling_test.go#TestTheLockWaitGuardSeesATableLockWithARuntimeNameASemicolonOrAStatementBeforeIt`

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// sqlMigration is one forward migration of the server: its file's name and its text.
type sqlMigration struct {
	name, text string
}

// sharedServerMigrations is the server's forward migrations, read once per test binary, as
// sharedModuleSources is the module's source.
var sharedServerMigrations = sync.OnceValues(func() ([]sqlMigration, error) {
	return readServerMigrations(moduleRoot + "/internal/dispatch/store/migrations")
})

// readServerMigrations reads every forward migration of dir (<version>_<name>.up.sql), in the
// order a runner applies them: by version, a number, as pgmigrate.Load orders them.
func readServerMigrations(dir string) ([]sqlMigration, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.up.sql"))
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("%s holds no forward migration", dir)
	}
	versions := map[string]uint64{}
	migrations := make([]sqlMigration, 0, len(paths))
	for _, path := range paths {
		name := filepath.Base(path)
		digits, _, _ := strings.Cut(name, "_")
		version, err := strconv.ParseUint(digits, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("migration %s: its name starts with no version: %w", name, err)
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		versions[name] = version
		migrations = append(migrations, sqlMigration{name: name, text: string(text)})
	}
	slices.SortFunc(migrations, func(a, b sqlMigration) int { return cmp.Compare(versions[a.name], versions[b.name]) })
	return migrations, nil
}

var (
	// createFunction is the head of a statement that defines a SQL function: create, or create or
	// replace, function, its name in schema public or with no schema, and the parenthesis that
	// opens its arguments.
	createFunction = regexp.MustCompile(`(?i)^create\s+(?:or\s+replace\s+)?function\s+(?:public\.)?([a-z_][a-z0-9_]*)\s*\(`)
	// dollarQuote is the delimiter of a dollar-quoted string, with a tag or none, at the start of
	// a text.
	dollarQuote = regexp.MustCompile(`^\$(?:[A-Za-z_][A-Za-z0-9_]*)?\$`)
	// functionLanguage is the language clause of a function the inventory reads: plpgsql or sql.
	functionLanguage = regexp.MustCompile(`(?i)\blanguage\s+'?(?:plpgsql|sql)\b`)
	// callOnlyStatement is a normalised select or perform whose only work is one call, with an
	// alias or none: the name it calls, schema-qualified or not, and the text inside its
	// parentheses.
	callOnlyStatement = regexp.MustCompile(`^(?:select|perform) ((?:[a-z_][a-z0-9_]*\.)?[a-z_][a-z0-9_]*) ?\((.*)\)(?: as [a-z_][a-z0-9_]*)?;?$`)
	// advisoryLockFunction is the name of an advisory lock function that waits, with any schema
	// before it or none.
	advisoryLockFunction = regexp.MustCompile(`^(?:[a-z_][a-z0-9_]*\.)?pg_advisory_(?:xact_)?lock(?:_shared)?$`)
)

// lockFunctionsIn answers the lock functions migrations define, in the order given: each SQL
// function in plpgsql or sql whose dollar-quoted body takes a lock that waits and does no other
// work (lockOnlyBody). A later definition of a name replaces the earlier one.
func lockFunctionsIn(migrations []sqlMigration) map[string]bool {
	functions := map[string]bool{}
	for _, migration := range migrations {
		for _, statement := range sqlStatementsOf(migration.text) {
			name, body, ok := functionDefinition(statement)
			switch {
			case !ok:
			case lockOnlyBody(body, functions):
				functions[name] = true
			default:
				delete(functions, name)
			}
		}
	}
	return functions
}

// sqlStatementsOf splits text, SQL, into its statements at each semicolon outside a quoted string,
// a quoted name, a dollar-quoted string and a comment, with its comments left out, each statement
// trimmed. It answers no empty statement.
func sqlStatementsOf(text string) []string {
	var statements []string
	var statement strings.Builder
	end := func() {
		if trimmed := strings.TrimSpace(statement.String()); trimmed != "" {
			statements = append(statements, trimmed)
		}
		statement.Reset()
	}
	for len(text) > 0 {
		length := 1
		switch {
		case strings.HasPrefix(text, "--"), strings.HasPrefix(text, "/*"):
			closer := "\n"
			if text[0] == '/' {
				closer = "*/"
			}
			length = len(text)
			if at := strings.Index(text[2:], closer); at >= 0 {
				length = 2 + at + len(closer)
			}
			statement.WriteByte(' ')
			text = text[length:]
			continue
		case text[0] == ';':
			end()
			text = text[1:]
			continue
		case text[0] == '\'' || text[0] == '"':
			length = len(text)
			for at := 1; at < len(text); at++ {
				if text[at] != text[0] {
					continue
				}
				if at+1 < len(text) && text[at+1] == text[0] {
					at++
					continue
				}
				length = at + 1
				break
			}
		case text[0] == '$':
			if tag := dollarQuote.FindString(text); tag != "" {
				length = len(text)
				if at := strings.Index(text[len(tag):], tag); at >= 0 {
					length = 2*len(tag) + at
				}
			}
		}
		statement.WriteString(text[:length])
		text = text[length:]
	}
	end()
	return statements
}

// functionDefinition answers the name, lowercased, and the body of statement where it defines a
// SQL function (createFunction): the text of its first dollar-quoted string, or none where the
// function is in neither plpgsql nor sql or its body is not dollar-quoted.
func functionDefinition(statement string) (string, string, bool) {
	head := createFunction.FindStringSubmatch(statement)
	if head == nil {
		return "", "", false
	}
	name, rest := strings.ToLower(head[1]), statement[len(head[0]):]
	for at := 0; at < len(rest); at++ {
		tag := ""
		if rest[at] == '$' {
			tag = dollarQuote.FindString(rest[at:])
		}
		if tag == "" {
			continue
		}
		length := strings.Index(rest[at+len(tag):], tag)
		if length < 0 || !functionLanguage.MatchString(rest[:at]+" "+rest[at+2*len(tag)+length:]) {
			break
		}
		return name, rest[at+len(tag) : at+len(tag)+length], true
	}
	return name, "", true
}

// lockOnlyBody reports whether body, a SQL function's, takes a lock that waits and does no other
// work: beside its begin and its end, each of its statements is a perform or a select of an
// advisory lock that waits (advisoryLockFunction), or of a lock function of known
// (lockFunctionCall), or a table lock with no nowait (tableLockStatement).
func lockOnlyBody(body string, known map[string]bool) bool {
	locks := 0
	for _, statement := range sqlStatementsOf(body) {
		statement = strings.TrimPrefix(normalSQL(statement), "begin ")
		if statement == "end" {
			continue
		}
		name, call := callOnly(statement)
		if !(call && advisoryLockFunction.MatchString(name)) && !lockFunctionCall(statement, known) && !tableLockStatement.MatchString(statement) {
			return false
		}
		locks++
	}
	return locks > 0
}

// callOnly answers the name statement, normalised, calls where its only work is that one call
// (callOnlyStatement) and the parentheses of the call's arguments balance, so `select f(a), g(b)`
// is no such statement.
func callOnly(statement string) (string, bool) {
	match := callOnlyStatement.FindStringSubmatch(statement)
	if match == nil {
		return "", false
	}
	depth := 0
	for _, char := range match[2] {
		switch char {
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 {
				return "", false
			}
		}
	}
	return match[1], depth == 0
}

// lockFunctionCall reports whether statement, normalised, does no work but call a lock function of
// lockFunctions, named in schema public or with no schema.
func lockFunctionCall(statement string, lockFunctions map[string]bool) bool {
	name, ok := callOnly(statement)
	return ok && lockFunctions[strings.TrimPrefix(name, "public.")]
}

// foldedLocals are the locals of a function that the scan folds into its statements
// (foldableLocals), each with every value it can take, sorted.
type foldedLocals map[string][]string

// foldableLocals are the locals of function the scan folds (foldedLocals): each name that a `+`
// chain in function concatenates and that function declares once, from a literal or a constant
// or as a string with no value, and assigns only from literals or constants (constantText). A
// name function also declares as a parameter, a result or a range's variable, or assigns from
// anything else, with an operator such as +=, or beside other names from one value, or whose
// address it takes, is no such local: what it holds is known only at run time.
func foldableLocals(function *ast.FuncDecl, pkg string, constants map[string]string) foldedLocals {
	values := map[string][]string{}
	declared, unknown, chained := map[string]int{}, map[string]bool{}, map[string]bool{}
	take := func(name string, value ast.Expr) {
		if text, ok := constantText(value, pkg, constants); ok {
			values[name] = append(values[name], text)
		} else {
			unknown[name] = true
		}
	}
	ast.Inspect(function, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncType:
			for _, fields := range []*ast.FieldList{node.Params, node.Results} {
				if fields == nil {
					continue
				}
				for _, field := range fields.List {
					for _, name := range field.Names {
						unknown[name.Name] = true
					}
				}
			}
		case *ast.AssignStmt:
			for index, target := range node.Lhs {
				name, ok := target.(*ast.Ident)
				if !ok {
					continue
				}
				if node.Tok == token.DEFINE {
					declared[name.Name]++
				}
				if (node.Tok == token.DEFINE || node.Tok == token.ASSIGN) && len(node.Lhs) == len(node.Rhs) {
					take(name.Name, node.Rhs[index])
				} else {
					unknown[name.Name] = true
				}
			}
		case *ast.GenDecl:
			for _, spec := range node.Specs {
				spec, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				typ, typed := spec.Type.(*ast.Ident)
				for index, name := range spec.Names {
					declared[name.Name]++
					switch {
					case len(spec.Values) == len(spec.Names):
						take(name.Name, spec.Values[index])
					case len(spec.Values) == 0 && node.Tok == token.VAR && typed && typ.Name == "string":
						values[name.Name] = append(values[name.Name], "")
					default:
						unknown[name.Name] = true
					}
				}
			}
		case *ast.RangeStmt:
			for _, variable := range []ast.Expr{node.Key, node.Value} {
				if name, ok := variable.(*ast.Ident); ok {
					unknown[name.Name] = true
				}
			}
		case *ast.UnaryExpr:
			if name, ok := node.X.(*ast.Ident); ok && node.Op == token.AND {
				unknown[name.Name] = true
			}
		case *ast.BinaryExpr:
			for _, name := range chainIdents(node) {
				chained[name.Name] = true
			}
		}
		return true
	})
	locals := foldedLocals{}
	for name, taken := range values {
		if declared[name] == 1 && !unknown[name] && chained[name] {
			slices.Sort(taken)
			locals[name] = slices.Compact(taken)
		}
	}
	return locals
}

// constantText is the text of expression where it is a literal, a constant, or a `+` chain of
// them with every part resolved: what a local the scan folds may be assigned from.
func constantText(expression ast.Expr, pkg string, constants map[string]string) (string, bool) {
	switch node := ast.Unparen(expression).(type) {
	case *ast.BinaryExpr:
		if node.Op != token.ADD {
			return "", false
		}
		left, leftOK := constantText(node.X, pkg, constants)
		right, rightOK := constantText(node.Y, pkg, constants)
		return left + right, leftOK && rightOK
	case *ast.BasicLit, *ast.Ident, *ast.SelectorExpr:
		return literalText(node, pkg, constants)
	}
	return "", false
}

// chainIdents are the identifiers that expression's `+` chain concatenates, as literalText reads
// its operands, and none where expression is no `+` chain.
func chainIdents(expression ast.Expr) []*ast.Ident {
	chain, ok := expression.(*ast.BinaryExpr)
	if !ok || chain.Op != token.ADD {
		return nil
	}
	var idents []*ast.Ident
	for _, operand := range []ast.Expr{chain.X, chain.Y} {
		if ident, ok := operand.(*ast.Ident); ok {
			idents = append(idents, ident)
		}
		idents = append(idents, chainIdents(operand)...)
	}
	return idents
}

// foldedTexts is the text literalText renders of expression: once for each value that the locals
// of locals its `+` chain concatenates can take, where it concatenates any, and none where it is
// not text.
func foldedTexts(expression ast.Expr, pkg string, constants map[string]string, locals foldedLocals) []string {
	var names []string
	for _, ident := range chainIdents(expression) {
		if _, ok := locals[ident.Name]; ok {
			names = append(names, ident.Name)
		}
	}
	if len(names) == 0 {
		if text, ok := literalText(expression, pkg, constants); ok {
			return []string{text}
		}
		return nil
	}
	slices.Sort(names)
	combinations := []map[string]string{{}}
	for _, name := range slices.Compact(names) {
		var next []map[string]string
		for _, combination := range combinations {
			for _, value := range locals[name] {
				folded := map[string]string{name: value}
				maps.Copy(folded, combination)
				next = append(next, folded)
			}
		}
		combinations = next
	}
	texts := make([]string, 0, len(combinations))
	for _, combination := range combinations {
		if text, ok := literalText(withLocals(expression, combination), pkg, constants); ok {
			texts = append(texts, text)
		}
	}
	return texts
}

// withLocals is expression with each identifier its `+` chain concatenates that values names put
// in place as a literal of its value.
func withLocals(expression ast.Expr, values map[string]string) ast.Expr {
	switch node := expression.(type) {
	case *ast.Ident:
		if value, ok := values[node.Name]; ok {
			return &ast.BasicLit{Kind: token.STRING, Value: strconv.Quote(value)}
		}
	case *ast.BinaryExpr:
		if node.Op == token.ADD {
			return &ast.BinaryExpr{X: withLocals(node.X, values), Op: token.ADD, Y: withLocals(node.Y, values)}
		}
	}
	return expression
}

// foldedStatementsIn is sqlStatementsIn over node with each statement whose `+` chain concatenates
// a local of locals rendered once for each value its locals can take (foldedTexts).
func foldedStatementsIn(node ast.Node, pkg string, constants map[string]string, locals foldedLocals) []string {
	var statements []string
	ast.Inspect(node, func(visited ast.Node) bool {
		expression, ok := visited.(ast.Expr)
		if !ok {
			return true
		}
		texts := foldedTexts(expression, pkg, constants, locals)
		for _, text := range texts {
			statements = append(statements, sqlWhitespace.ReplaceAllString(strings.ToLower(text), " "))
		}
		// The whole concatenation is one statement; its parts are not statements of their own.
		return len(texts) == 0
	})
	return statements
}
