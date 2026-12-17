package textcheck

import (
	"cmp"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// readerSite is one function of the daemon's source: the file it is in, relative to the module
// root, and its name, a method's prefixed with its receiver type (functionName).
type readerSite struct{ file, fn string }

// functionName is fn's name, a method's prefixed with its receiver type.
func functionName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	receiver := fn.Recv.List[0].Type
	if pointer, ok := receiver.(*ast.StarExpr); ok {
		receiver = pointer.X
	}
	if named, ok := receiver.(*ast.Ident); ok {
		return named.Name + "." + fn.Name.Name
	}
	return fn.Name.Name
}

// loadRecordPackage loads record's non-test package with its types from the checkout (moduleDir),
// and answers it with the module's root as an absolute path, which each site's file is relative to.
func loadRecordPackage(t *testing.T) (*packages.Package, string) {
	t.Helper()
	root := moduleDir(t)
	loaded, err := packages.Load(&packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
		Dir:  root,
	}, "./internal/record")
	if err != nil {
		t.Fatalf("UNKNOWN: load %s/internal/record: %v", modulePath, err)
	}
	if len(loaded) != 1 || loaded[0].PkgPath != modulePath+"/internal/record" {
		t.Fatalf("UNKNOWN: loading %s/internal/record gave %d packages", modulePath, len(loaded))
	}
	for _, loadErr := range loaded[0].Errors {
		t.Fatalf("UNKNOWN: load %s: %v", loaded[0].PkgPath, loadErr)
	}
	absoluteRoot, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	return loaded[0], absoluteRoot
}

// issueRecordWrite is a statement that inserts into, updates or deletes from a table an issue's
// record is read from (record's issueColumns): its row of issues, its hold's row of issue_holds and
// its plan's rows of issue_plans, plan_tasks and plan_steps. PostgreSQL takes a table name right
// after each of those verbs, so the update of an upsert (on conflict do update set) and a row lock
// (for update) name no table and match nothing.
var issueRecordWrite = regexp.MustCompile(`(?i)\b(?:insert\s+into|update|delete\s+from)\s+(?:only\s+)?(issues|issue_holds|issue_plans|plan_tasks|plan_steps)\b`)

// writerNamingTest is record's test that runs each writer of an issue's record and wants the
// issues its statement wrote named (IssueRecordsSince). A case's writer field names the function
// of record its write runs, and the write calls that function. A control's name opens with
// "control: ", and a control holds only that a write that matches no row names nothing.
const writerNamingTest = "TestEachWriterOfAnIssueRecordNamesTheIssuesItWrote"

// recordFunction is a function of record's non-test source: its site, its name, whether a caller
// outside record can run it, the tables of an issue's record its own statements write
// (issueRecordWrite), and each function of record that calls it or takes it as a value.
type recordFunction struct {
	site     readerSite
	name     string
	exported bool
	tables   []string
	callers  []*recordFunction
}

// Admission reads again, by key, only the issues a fact's writes named (record.IssueRecordsSince,
// admit's refreshWritten), so a writer of an issue's record that names no issue leaves admission
// a stale record and raises no error. record's writerNamingTest runs each writer and wants the
// issues it wrote named; this test fails each writer that no case names in its writer field and
// runs, and each case whose write calls no function of the name its writer field holds
// (writerCases). It reads record's non-test package with its types. A writer is each function whose
// SQL writes a table of an issue's record (issueRecordWrite): the string constants of its body,
// each literal and each constant expression folded whole, and the initializers of the package's
// variables it uses. A test runs an exported function, so an unexported writer is held by the case
// of each exported function of record that reaches it through its callers.
func TestEveryWriterOfAnIssueRecordIsACaseOfItsNamingTest(t *testing.T) {
	t.Parallel()
	pkg, absoluteRoot := loadRecordPackage(t)
	functions := readRecordFunctions(t, pkg, absoluteRoot)
	cases := writerCases(t, filepath.Join(absoluteRoot, "internal", "record"))

	writers := 0
	for _, writer := range functions {
		if len(writer.tables) == 0 {
			continue
		}
		writers++
		tables := strings.Join(writer.tables, ", ")
		entries := exportedEntries(writer)
		if len(entries) == 0 {
			t.Errorf("%s's %s writes %s, and no exported function of record reaches it through its callers, so no case of record's %s runs it: delete it, or call it from an exported writer and add a case whose writer field names that writer and whose write runs it",
				writer.site.file, writer.site.fn, tables, writerNamingTest)
		}
		for _, entry := range entries {
			switch {
			case cases[entry.name]:
			case entry == writer:
				t.Errorf("%s's %s writes %s, and no case of record's %s names it in its writer field and runs it: add a case whose writer field names it, whose write runs it and that wants named each issue whose rows its statement wrote",
					writer.site.file, writer.site.fn, tables, writerNamingTest)
			default:
				t.Errorf("%s's %s writes %s, and no case of record's %s names %s's %s, which reaches it, in its writer field and runs it: add a case whose writer field names %s, whose write runs it and that wants named each issue whose rows the statement wrote",
					writer.site.file, writer.site.fn, tables, writerNamingTest, entry.site.file, entry.site.fn, entry.name)
			}
		}
	}
	if writers == 0 {
		t.Fatalf("no function of record writes %s: the scan read no statement", issueRecordWrite)
	}
}

// readRecordFunctions is every function declaration of pkg, record's non-test package, in site
// order, each with its file relative to root, the tables of an issue's record its statements write
// and its callers in record.
func readRecordFunctions(t *testing.T, pkg *packages.Package, root string) []*recordFunction {
	t.Helper()
	info := pkg.TypesInfo
	initializers := map[*types.Var]ast.Expr{}
	for _, file := range pkg.Syntax {
		for _, decl := range file.Decls {
			general, ok := decl.(*ast.GenDecl)
			if !ok || general.Tok != token.VAR {
				continue
			}
			for _, spec := range general.Specs {
				value := spec.(*ast.ValueSpec)
				for i, name := range value.Names {
					variable, ok := info.Defs[name].(*types.Var)
					if !ok {
						continue
					}
					switch len(value.Values) {
					case len(value.Names):
						initializers[variable] = value.Values[i]
					case 1:
						initializers[variable] = value.Values[0]
					}
				}
			}
		}
	}

	byObject := map[*types.Func]*recordFunction{}
	bodies := map[*recordFunction]*ast.BlockStmt{}
	for _, file := range pkg.Syntax {
		relative, err := filepath.Rel(root, pkg.Fset.Position(file.Pos()).Filename)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			declared, ok := decl.(*ast.FuncDecl)
			if !ok || declared.Body == nil {
				continue
			}
			object, ok := info.Defs[declared.Name].(*types.Func)
			if !ok {
				t.Fatalf("%s declares %s, which its types name as no function", relative, functionName(declared))
			}
			fn := &recordFunction{
				site:     readerSite{file: filepath.ToSlash(relative), fn: functionName(declared)},
				name:     declared.Name.Name,
				exported: declared.Name.IsExported(),
				tables:   writtenTables(info, declared.Body, initializers),
			}
			byObject[object], bodies[fn] = fn, declared.Body
		}
	}
	functions := make([]*recordFunction, 0, len(bodies))
	for caller, body := range bodies {
		functions = append(functions, caller)
		called := map[*recordFunction]bool{}
		ast.Inspect(body, func(node ast.Node) bool {
			if ident, ok := node.(*ast.Ident); ok {
				if used, ok := info.Uses[ident].(*types.Func); ok {
					if callee := byObject[used.Origin()]; callee != nil && callee != caller && !called[callee] {
						called[callee] = true
						callee.callers = append(callee.callers, caller)
					}
				}
			}
			return true
		})
	}
	slices.SortFunc(functions, bySite)
	return functions
}

// bySite orders functions by file and then by name, so a failure lists them in one order whatever
// order a map walk gives.
func bySite(a, b *recordFunction) int {
	return cmp.Or(strings.Compare(a.site.file, b.site.file), strings.Compare(a.site.fn, b.site.fn))
}

// writtenTables is each table of an issue's record that the SQL under node writes, sorted: each
// string constant there, a literal or a constant expression the type checker folded whole, and the
// initializer of each package-level variable of record node uses, read the same way.
func writtenTables(info *types.Info, node ast.Node, initializers map[*types.Var]ast.Expr) []string {
	var tables []string
	read := map[*types.Var]bool{}
	var walk func(node ast.Node)
	walk = func(node ast.Node) {
		ast.Inspect(node, func(node ast.Node) bool {
			expr, ok := node.(ast.Expr)
			if !ok {
				return true
			}
			if typed, ok := info.Types[expr]; ok && typed.Value != nil && typed.Value.Kind() == constant.String {
				for _, match := range issueRecordWrite.FindAllStringSubmatch(constant.StringVal(typed.Value), -1) {
					tables = append(tables, strings.ToLower(match[1]))
				}
				return false
			}
			if ident, ok := expr.(*ast.Ident); ok {
				if variable, ok := info.Uses[ident].(*types.Var); ok && initializers[variable] != nil && !read[variable] {
					read[variable] = true
					walk(initializers[variable])
				}
			}
			return true
		})
	}
	walk(node)
	slices.Sort(tables)
	return slices.Compact(tables)
}

// exportedEntries is each exported function of record that runs writer, by site: writer itself
// when it is exported, else each exported function its callers reach through unexported callers.
func exportedEntries(writer *recordFunction) []*recordFunction {
	if writer.exported {
		return []*recordFunction{writer}
	}
	var entries []*recordFunction
	seen := map[*recordFunction]bool{writer: true}
	queue := slices.Clone(writer.callers)
	for len(queue) > 0 {
		fn := queue[0]
		queue = queue[1:]
		if seen[fn] {
			continue
		}
		seen[fn] = true
		if fn.exported {
			entries = append(entries, fn)
			continue
		}
		queue = append(queue, fn.callers...)
	}
	slices.SortFunc(entries, bySite)
	return entries
}

// writerCases is the name of each writer a case of writerNamingTest runs, read from the test files
// of dir, record's directory: the string literal of each case's writer field, controls left out. A
// function is named alone, a method without its receiver. A case that is no control and names no
// writer fails the test, and so does a case whose write calls no function of the name its writer
// field holds: the call counts in the write's own closure, or in the closure or closure factory
// that a := statement of the test's body declares and the write field names, never in a helper
// that closure hands its work to; neither names a writer here.
func writerCases(t *testing.T, dir string) map[string]bool {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	declared := false
	cases := map[string]bool{}
	for _, path := range paths {
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			test, ok := decl.(*ast.FuncDecl)
			if !ok || test.Recv != nil || test.Body == nil || test.Name.Name != writerNamingTest {
				continue
			}
			declared = true
			values := declaredValues(test.Body)
			ast.Inspect(test.Body, func(node ast.Node) bool {
				literal, ok := node.(*ast.CompositeLit)
				if !ok {
					return true
				}
				fields := map[string]ast.Expr{}
				for _, element := range literal.Elts {
					field, ok := element.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					if key, ok := field.Key.(*ast.Ident); ok {
						fields[key.Name] = field.Value
					}
				}
				name, ok := stringLiteral(t, fset, fields["name"])
				if !ok || strings.HasPrefix(name, "control: ") {
					return true
				}
				at := fset.Position(literal.Pos())
				writer, ok := stringLiteral(t, fset, fields["writer"])
				switch {
				case !ok:
					t.Errorf("%s: the case %q of %s is no control and names no writer: set its writer field to a string literal that names the function of record its write runs",
						at, name, writerNamingTest)
				case !calledNames(fields["write"], values)[writer]:
					t.Errorf("%s: the case %q of %s names the writer %s, and its write calls no function of that name: set its writer field to the function of record its write runs",
						at, name, writerNamingTest, writer)
				default:
					cases[writer] = true
				}
				return true
			})
		}
	}
	if !declared {
		t.Fatalf("no test file of %s declares %s", dir, writerNamingTest)
	}
	if len(cases) == 0 {
		t.Fatalf("%s has no case that is no control and names the writer its write runs", writerNamingTest)
	}
	return cases
}

func stringLiteral(t *testing.T, fset *token.FileSet, expr ast.Expr) (string, bool) {
	t.Helper()
	literal, ok := expr.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(literal.Value)
	if err != nil {
		t.Fatalf("%s: the string %s: %v", fset.Position(literal.Pos()), literal.Value, err)
	}
	return value, true
}

func declaredValues(body *ast.BlockStmt) map[string]ast.Expr {
	values := map[string]ast.Expr{}
	for _, statement := range body.List {
		assign, ok := statement.(*ast.AssignStmt)
		if !ok || assign.Tok != token.DEFINE || len(assign.Lhs) != len(assign.Rhs) {
			continue
		}
		for i, name := range assign.Lhs {
			if ident, ok := name.(*ast.Ident); ok {
				values[ident.Name] = assign.Rhs[i]
			}
		}
	}
	return values
}

// The naming cases share closures and closure factories with their seeds, so the expression
// supplying write must be resolved before its calls are read. Following values from the body,
// arguments or receivers would credit calls the case itself does not make.
func calledNames(expr ast.Expr, values map[string]ast.Expr) map[string]bool {
	called := map[string]bool{}
	read := map[string]bool{}
	for expr != nil {
		switch node := ast.Unparen(expr).(type) {
		case *ast.Ident:
			if read[node.Name] {
				return called
			}
			read[node.Name] = true
			expr = values[node.Name]
		case *ast.CallExpr:
			expr = node.Fun
		default:
			ast.Inspect(expr, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					switch fn := ast.Unparen(call.Fun).(type) {
					case *ast.Ident:
						called[fn.Name] = true
					case *ast.SelectorExpr:
						called[fn.Sel.Name] = true
					}
				}
				return true
			})
			return called
		}
	}
	return called
}
