// Package claimwalk lists every statement the daemon's non-test Go source sends that reads a named
// table, by parsing the source with go/parser and building nothing, so a test can hold the list
// to an inventory (internal/textcheck's TestEveryStatementThatReadsClaimsIsInTheInventory) and
// compare a statement's text at two commits (internal/store's
// TestTheMeasuredPairsCoverTheProblemAndEveryChangedStatement).
//
// A fragment is a string constant, variable or literal in which the table is a relation: in a
// from, join, using or update clause or a comma list of one, or the target of insert into; a
// table whose name only begins with the table's (claim_sessions) is not. A function that returns
// such text and sends nothing is a fragment too. A helper is a function that sends text one of its
// string parameters gives (readClaims, queryClaims, claimWhere, listenerClaim, claimInRelease).
// A statement is each call a function makes that sends a fragment (Query, QueryRow or Exec),
// directly or through a helper, named by the function and its order in that function.
package claimwalk

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Statement is one statement the walk found: the package (its directory under the root), the
// function that sends it (Type.Method for a method), its order among that function's statements,
// and its text as far as the source gives it: each part the walk cannot read is written {name}.
type Statement struct {
	Package, Function string
	Order             int
	Text              string
	File              string
	Line              int
}

// Key is the statement's name as an inventory line writes it: package, function and order.
func (s Statement) Key() string {
	return s.Package + " " + s.Function + " " + strconv.Itoa(s.Order)
}

// Call is one call of a named method the walk was asked to find.
type Call struct {
	Package, Function, Method string
	File                      string
	Line                      int
}

// Declaration is one method declaration: its package, receiver type and name.
type Declaration struct {
	Package, Receiver, Name string
}

// Result is what one walk found.
type Result struct {
	Statements   []Statement
	Calls        []Call
	Declarations []Declaration
}

// Matcher names the statements of a walk that a statement sent at run time can be: a test that
// records what a store sends (a pgx tracer) holds each statement to its inventory line with it.
type Matcher struct {
	statements []Statement
	patterns   []*regexp.Regexp
}

// unread is a part of a statement's text the walk could not read, as Statement.Text writes it.
var unread = regexp.MustCompile(`\{[^{}]*\}`)

// Matcher is a Matcher of r's statements.
func (r Result) Matcher() *Matcher {
	m := &Matcher{statements: r.Statements}
	for _, statement := range r.Statements {
		var pattern strings.Builder
		pattern.WriteString("^")
		last := 0
		for _, at := range unread.FindAllStringIndex(statement.Text, -1) {
			pattern.WriteString(regexp.QuoteMeta(statement.Text[last:at[0]]))
			pattern.WriteString(".*?")
			last = at[1]
		}
		pattern.WriteString(regexp.QuoteMeta(statement.Text[last:]))
		pattern.WriteString("$")
		m.patterns = append(m.patterns, regexp.MustCompile(pattern.String()))
	}
	return m
}

// Match is each statement whose text is the whole of sql once sql is flattened as the walk
// flattens a text, each part the walk could not read standing for any text.
func (m *Matcher) Match(sql string) []Statement {
	flat := flatten(sql)
	var found []Statement
	for i, pattern := range m.patterns {
		if pattern.MatchString(flat) {
			found = append(found, m.statements[i])
		}
	}
	return found
}

// Nearest is each statement whose text, up to its first part the walk could not read, begins sql
// once flattened, of those whose such beginning is the longest, and nothing where none begins it
// with at least minPrefix bytes: a statement whose function writes one of several clauses by a
// condition, of which the walk reads one, is still named by everything before that clause.
func (m *Matcher) Nearest(sql string, minPrefix int) []Statement {
	flat := flatten(sql)
	var found []Statement
	longest := minPrefix
	for _, statement := range m.statements {
		prefix := statement.Text
		if at := unread.FindStringIndex(prefix); at != nil {
			prefix = prefix[:at[0]]
		}
		switch {
		case len(prefix) < longest || !strings.HasPrefix(flat, prefix):
		case len(prefix) > longest:
			longest, found = len(prefix), []Statement{statement}
		default:
			found = append(found, statement)
		}
	}
	return found
}

// Walk lists every statement of the non-test Go files under root that sends a fragment of table,
// every call of a method named in methods, and every method declaration.
func Walk(root, table string, methods ...string) (Result, error) {
	w := &walker{
		relation:  regexp.MustCompile(`(?is)(?:\bfrom|\bjoin|\busing|\bupdate|\binto|,)\s+` + regexp.QuoteMeta(table) + `\b`),
		files:     token.NewFileSet(),
		constants: map[string]ast.Expr{},
		short:     map[string]ast.Expr{},
		constPkg:  map[string]string{},
		functions: map[string]*function{},
		funcShort: map[string]*function{},
		scopes:    map[*function]*scope{},
		methods:   methods,
	}
	if err := w.parse(root); err != nil {
		return Result{}, err
	}
	w.classify()
	return w.result(), nil
}

type function struct {
	pkg, name, file string
	decl            *ast.FuncDecl
	params          []string
	strings         map[string]bool
	// helper: the parameters whose text the function sends, by position.
	helperParams []int
	// template is the text the function sends, its parameters written {name}.
	template string
	// fragment: the function returns table text and sends nothing.
	fragment bool
	returned ast.Expr
}

type walker struct {
	relation  *regexp.Regexp
	files     *token.FileSet
	constants map[string]ast.Expr // pkg.Name -> value
	// short and funcShort key a package's constants and functions by its last path element, as
	// another package names them (record.X); constPkg is the package a short key's constant is of.
	short     map[string]ast.Expr
	constPkg  map[string]string
	functions map[string]*function
	funcShort map[string]*function
	scopes    map[*function]*scope
	order     []*function
	methods   []string
}

// maxDepth bounds the walk's descent into one expression.
const maxDepth = 64

// packageScope is the scope a package-level constant's value is read in.
func packageScope(pkg string) *scope {
	return &scope{fn: &function{pkg: pkg, strings: map[string]bool{}}, locals: map[string]ast.Expr{}}
}

func (w *walker) parse(root string) error {
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name := entry.Name(); name == "testdata" || name == "node_modules" || name == "vendor" || (strings.HasPrefix(name, ".") && path != root) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(w.files, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		pkg := filepath.ToSlash(rel)
		last := pkg[strings.LastIndex(pkg, "/")+1:]
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, name := range value.Names {
						if i < len(value.Values) {
							w.constants[pkg+"."+name.Name] = value.Values[i]
							w.short[last+"."+name.Name] = value.Values[i]
							w.constPkg[last+"."+name.Name] = pkg
						}
					}
				}
			case *ast.FuncDecl:
				f := &function{pkg: pkg, name: functionName(d), file: path, decl: d, strings: map[string]bool{}}
				for _, field := range d.Type.Params.List {
					isString := false
					if ident, ok := field.Type.(*ast.Ident); ok && ident.Name == "string" {
						isString = true
					}
					for _, name := range field.Names {
						f.params = append(f.params, name.Name)
						f.strings[name.Name] = isString
					}
					if len(field.Names) == 0 {
						f.params = append(f.params, "_")
					}
				}
				w.functions[pkg+"."+d.Name.Name] = f
				if d.Recv == nil {
					w.funcShort[last+"."+d.Name.Name] = f
				}
				w.order = append(w.order, f)
			}
		}
		return nil
	})
}

func functionName(d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return d.Name.Name
	}
	typ := d.Recv.List[0].Type
	if star, ok := typ.(*ast.StarExpr); ok {
		typ = star.X
	}
	if index, ok := typ.(*ast.IndexExpr); ok {
		typ = index.X
	}
	if ident, ok := typ.(*ast.Ident); ok {
		return ident.Name + "." + d.Name.Name
	}
	return d.Name.Name
}

// sendMethods are the calls that send a statement.
var sendMethods = map[string]bool{"Query": true, "QueryRow": true, "Exec": true}

// scope is one function's view of its locals: each assigned once from an expression the walk
// reads.
type scope struct {
	fn     *function
	locals map[string]ast.Expr
	env    map[string]string
}

func (w *walker) scopeOf(f *function) *scope {
	if cached, ok := w.scopes[f]; ok {
		return cached
	}
	s := &scope{fn: f, locals: map[string]ast.Expr{}}
	w.scopes[f] = s
	if f.decl.Body == nil {
		return s
	}
	ast.Inspect(f.decl.Body, func(n ast.Node) bool {
		switch a := n.(type) {
		case *ast.AssignStmt:
			if len(a.Lhs) == len(a.Rhs) {
				for i, lhs := range a.Lhs {
					if ident, ok := lhs.(*ast.Ident); ok && ident.Name != "_" {
						if _, seen := s.locals[ident.Name]; !seen {
							s.locals[ident.Name] = a.Rhs[i]
						}
					}
				}
			}
		case *ast.ValueSpec:
			for i, name := range a.Names {
				if i < len(a.Values) {
					s.locals[name.Name] = a.Values[i]
				}
			}
		}
		return true
	})
	return s
}

// fragmentful reports whether e holds table text.
func (w *walker) fragmentful(s *scope, e ast.Expr, depth int) bool {
	if depth > maxDepth || e == nil {
		return false
	}
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return false
		}
		text, err := strconv.Unquote(x.Value)
		return err == nil && w.relation.MatchString(text)
	case *ast.ParenExpr:
		return w.fragmentful(s, x.X, depth+1)
	case *ast.BinaryExpr:
		return w.fragmentful(s, x.X, depth+1) || w.fragmentful(s, x.Y, depth+1)
	case *ast.Ident:
		if local, ok := s.locals[x.Name]; ok {
			return w.fragmentful(s, local, depth+1)
		}
		if s.fn.strings[x.Name] || slices.Contains(s.fn.params, x.Name) {
			return false
		}
		if value, ok := w.constants[s.fn.pkg+"."+x.Name]; ok {
			return w.fragmentful(packageScope(s.fn.pkg), value, depth+1)
		}
		return false
	case *ast.SelectorExpr:
		if pkg, ok := x.X.(*ast.Ident); ok {
			if value, ok := w.short[pkg.Name+"."+x.Sel.Name]; ok {
				return w.fragmentful(packageScope(w.constPkg[pkg.Name+"."+x.Sel.Name]), value, depth+1)
			}
		}
		return false
	case *ast.CallExpr:
		if f := w.callee(s, x); f != nil && f.fragment {
			return true
		}
		for _, arg := range x.Args {
			if w.fragmentful(s, arg, depth+1) {
				return true
			}
		}
		return false
	}
	return false
}

// paramsIn is the string parameters of s's function that e's text holds.
func (w *walker) paramsIn(s *scope, e ast.Expr, depth int) []string {
	if depth > maxDepth || e == nil {
		return nil
	}
	var found []string
	switch x := e.(type) {
	case *ast.ParenExpr:
		return w.paramsIn(s, x.X, depth+1)
	case *ast.BinaryExpr:
		return append(w.paramsIn(s, x.X, depth+1), w.paramsIn(s, x.Y, depth+1)...)
	case *ast.Ident:
		if local, ok := s.locals[x.Name]; ok {
			return w.paramsIn(s, local, depth+1)
		}
		if s.fn.strings[x.Name] {
			return []string{x.Name}
		}
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && (pkg.Name == "fmt" || pkg.Name == "strings") {
				for _, arg := range x.Args {
					found = append(found, w.paramsIn(s, arg, depth+1)...)
				}
			}
		}
	}
	return found
}

// callee is the function of the walk a call names: a function of the caller's package, a method
// of it by name, or a function of another package by its last path element.
func (w *walker) callee(s *scope, call *ast.CallExpr) *function {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return w.functions[s.fn.pkg+"."+fun.Name]
	case *ast.SelectorExpr:
		if ident, ok := fun.X.(*ast.Ident); ok {
			if f, ok := w.funcShort[ident.Name+"."+fun.Sel.Name]; ok {
				return f
			}
		}
		if f, ok := w.functions[s.fn.pkg+"."+fun.Sel.Name]; ok && f.decl.Recv != nil {
			return f
		}
	}
	return nil
}

// sqlArgument is the argument of a send call that holds its statement: the second, after the
// context.
func sqlArgument(call *ast.CallExpr) (ast.Expr, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || !sendMethods[sel.Sel.Name] || len(call.Args) < 2 {
		return nil, false
	}
	return call.Args[1], true
}

// classify finds the fragment functions and the helpers, each by a fixpoint over the functions,
// since a helper can send through another.
func (w *walker) classify() {
	for changed := true; changed; {
		changed = false
		for _, f := range w.order {
			if f.decl.Body == nil {
				continue
			}
			s := w.scopeOf(f)
			if !f.fragment && w.returnsFragment(s) && !w.sends(s) {
				f.fragment, changed = true, true
			}
			params, template := w.helperOf(s)
			if len(params) > 0 && !slices.Equal(params, f.helperParams) {
				f.helperParams, f.template, changed = params, template, true
			}
		}
	}
}

func (w *walker) returnsFragment(s *scope) bool {
	found := false
	ast.Inspect(s.fn.decl.Body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if ret, ok := n.(*ast.ReturnStmt); ok && len(ret.Results) == 1 && w.fragmentful(s, ret.Results[0], 0) {
			found, s.fn.returned = true, ret.Results[0]
		}
		return true
	})
	return found
}

func (w *walker) sends(s *scope) bool {
	found := false
	ast.Inspect(s.fn.decl.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if _, ok := sqlArgument(call); ok {
				found = true
			}
		}
		return true
	})
	return found
}

// helperOf is the parameters whose text s's function sends, directly or through a helper, and
// the text it sends with each written {name}.
func (w *walker) helperOf(s *scope) ([]int, string) {
	var params []int
	var template string
	ast.Inspect(s.fn.decl.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		for _, arg := range w.sentArguments(s, call) {
			names := w.paramsIn(s, arg.expr, 0)
			for _, name := range names {
				if i := slices.Index(s.fn.params, name); i >= 0 && !slices.Contains(params, i) {
					params = append(params, i)
					template = w.text(s, arg.expr, 0, arg.through)
				}
			}
		}
		return true
	})
	slices.Sort(params)
	return params, template
}

// sent is an argument a call sends as a statement's text, and the helper it goes through, if any.
type sent struct {
	expr    ast.Expr
	through *function
}

// sentArguments is each argument of call that becomes a statement's text: a send's statement, or
// the argument a helper sends.
func (w *walker) sentArguments(s *scope, call *ast.CallExpr) []sent {
	if arg, ok := sqlArgument(call); ok {
		return []sent{{expr: arg}}
	}
	f := w.callee(s, call)
	if f == nil || len(f.helperParams) == 0 {
		return nil
	}
	var out []sent
	for _, i := range f.helperParams {
		if i < len(call.Args) {
			out = append(out, sent{expr: call.Args[i], through: f})
		}
	}
	return out
}

// text is e's text as far as the source gives it; through, where set, is the helper the text goes
// into, whose template it fills.
func (w *walker) text(s *scope, e ast.Expr, depth int, through *function) string {
	inner := w.textOf(s, e, depth)
	if through == nil {
		return inner
	}
	if through.template == "" {
		return through.name + "(" + inner + ")"
	}
	filled := through.template
	for _, i := range through.helperParams {
		filled = strings.ReplaceAll(filled, "{"+through.params[i]+"}", inner)
	}
	return filled
}

func (w *walker) textOf(s *scope, e ast.Expr, depth int) string {
	if depth > maxDepth || e == nil {
		return "{...}"
	}
	switch x := e.(type) {
	case *ast.BasicLit:
		if text, err := strconv.Unquote(x.Value); err == nil {
			return text
		}
		return x.Value
	case *ast.ParenExpr:
		return w.textOf(s, x.X, depth+1)
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			return w.textOf(s, x.X, depth+1) + w.textOf(s, x.Y, depth+1)
		}
	case *ast.Ident:
		if local, ok := s.locals[x.Name]; ok {
			return w.textOf(s, local, depth+1)
		}
		if slices.Contains(s.fn.params, x.Name) {
			if value, ok := s.env[x.Name]; ok {
				return value
			}
			return "{" + x.Name + "}"
		}
		if value, ok := w.constants[s.fn.pkg+"."+x.Name]; ok {
			return w.textOf(packageScope(s.fn.pkg), value, depth+1)
		}
		return "{" + x.Name + "}"
	case *ast.SelectorExpr:
		if pkg, ok := x.X.(*ast.Ident); ok {
			if value, ok := w.short[pkg.Name+"."+x.Sel.Name]; ok {
				return w.textOf(packageScope(w.constPkg[pkg.Name+"."+x.Sel.Name]), value, depth+1)
			}
		}
		return "{" + exprName(x) + "}"
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "fmt" && sel.Sel.Name == "Sprintf" && len(x.Args) > 0 {
				format := w.textOf(s, x.Args[0], depth+1)
				var values []any
				for _, arg := range x.Args[1:] {
					values = append(values, w.textOf(s, arg, depth+1))
				}
				return fmt.Sprintf(strings.NewReplacer("%d", "%s", "%v", "%s", "%q", "%s").Replace(format), values...)
			}
		}
		if f := w.callee(s, x); f != nil && f.fragment && f.returned != nil {
			inner := &scope{fn: f, locals: w.scopeOf(f).locals, env: map[string]string{}}
			for i, name := range f.params {
				if i < len(x.Args) {
					inner.env[name] = w.textOf(s, x.Args[i], depth+1)
				}
			}
			return w.textOf(inner, f.returned, depth+1)
		}
		return "{" + exprName(x.Fun) + "()}"
	}
	return "{" + exprName(e) + "}"
}

func exprName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return exprName(x.X) + "." + x.Sel.Name
	}
	return fmt.Sprintf("%T", e)
}

// result lists the statements of every function that is no helper, or that sends a fragment
// whose text holds none of its parameters, in source order, and the named calls and the methods.
func (w *walker) result() Result {
	var out Result
	for _, f := range w.order {
		if f.decl.Recv != nil {
			out.Declarations = append(out.Declarations, Declaration{Package: f.pkg, Receiver: strings.Split(f.name, ".")[0], Name: f.decl.Name.Name})
		}
		if f.decl.Body == nil {
			continue
		}
		s := w.scopeOf(f)
		order := 0
		ast.Inspect(f.decl.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && slices.Contains(w.methods, sel.Sel.Name) {
				position := w.files.Position(call.Pos())
				out.Calls = append(out.Calls, Call{Package: f.pkg, Function: f.name, Method: sel.Sel.Name, File: position.Filename, Line: position.Line})
			}
			for _, arg := range w.sentArguments(s, call) {
				if len(w.paramsIn(s, arg.expr, 0)) > 0 {
					continue // this function is a helper: its callers send the statement
				}
				if !w.fragmentful(s, arg.expr, 0) && (arg.through == nil || !w.fragmentfulTemplate(arg.through)) {
					continue
				}
				order++
				position := w.files.Position(call.Pos())
				out.Statements = append(out.Statements, Statement{
					Package: f.pkg, Function: f.name, Order: order,
					Text: flatten(w.text(s, arg.expr, 0, arg.through)),
					File: position.Filename, Line: position.Line,
				})
				break
			}
			return true
		})
	}
	sort.SliceStable(out.Statements, func(i, j int) bool {
		if out.Statements[i].Package != out.Statements[j].Package {
			return out.Statements[i].Package < out.Statements[j].Package
		}
		if out.Statements[i].Function != out.Statements[j].Function {
			return out.Statements[i].Function < out.Statements[j].Function
		}
		return out.Statements[i].Order < out.Statements[j].Order
	})
	return out
}

// fragmentfulTemplate reports whether helper f sends table text of its own, whatever it is handed.
func (w *walker) fragmentfulTemplate(f *function) bool {
	return w.relation.MatchString(f.template)
}

// flatten is a statement's text on one line: each `--` comment dropped to its line's end, so the
// line still runs as the statement it was, and every run of white space one space.
func flatten(text string) string {
	var kept []string
	for line := range strings.SplitSeq(text, "\n") {
		if comment := commentStart(line); comment >= 0 {
			line = line[:comment]
		}
		kept = append(kept, line)
	}
	return strings.Join(strings.Fields(strings.Join(kept, "\n")), " ")
}

// commentStart is where line's `--` comment begins outside a quoted literal, -1 where none does.
func commentStart(line string) int {
	quoted := false
	for i := range len(line) {
		switch {
		case line[i] == '\'':
			quoted = !quoted
		case !quoted && strings.HasPrefix(line[i:], "--"):
			return i
		}
	}
	return -1
}
