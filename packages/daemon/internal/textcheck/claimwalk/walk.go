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
//
// A local holds every value its function gives it (scope), so one call can send several texts:
// the walk lists such a call as one Statement for each distinct text it can send, all with the
// call's name.
package claimwalk

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Statement is one text a statement the walk found can send: the package (its directory under the
// root), the function that sends it (Type.Method for a method), its order among that function's
// statements, and its text as far as the source gives it: each part the walk cannot read is
// written {name}. A call that can send several texts is one Statement for each, alike but for
// the text, so one Key names them all.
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
// A call that can send several texts is several Statements, one for each text, so a statement
// sent is held to the text of the form it was sent in.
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
// flattens a text, each part the walk could not read standing for any text. Of a call's several
// texts, each is its own statement: one matches the form sql was sent in, and another only where
// its unread parts can stand for the difference.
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

// Walk lists every statement of the non-test Go files under root that sends a fragment of table,
// every call of a method named in methods, and every method declaration. It fails where a send's
// texts combine past maxCombinations.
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
	return w.result()
}

type function struct {
	pkg, name, file string
	decl            *ast.FuncDecl
	params          []string
	strings         map[string]bool
	// helper: the parameters whose text the function sends, by position, and each send that sends
	// them (helperOf).
	helperParams []int
	sends        []helperSend
	// ownsFragment: a send of the helper holds table text of its own, whatever it is handed.
	ownsFragment bool
	// templates are the texts the helper sends its parameters in, each parameter written {name},
	// read when a statement goes through it (templatesOf) and kept from the first read that left
	// no send out; templating marks a read under way, templated a read kept.
	templates             []string
	templating, templated bool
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

// maxCombinations bounds the readings of one send's text: the combinations of a value for each
// local the text reads, a local read twice taking one value, and of a template for the helper it
// goes through (reading). A send past it fails the walk, naming the send and the count: its texts
// are more than a reader can hold each to an index, and their count grows with each value a
// function adds. The count stops at maxCombinations², so such a send cannot hold the walk.
const maxCombinations = 64

// packageScope is the scope a package-level constant's value is read in.
func packageScope(pkg string) *scope {
	return &scope{fn: &function{pkg: pkg, strings: map[string]bool{}}, locals: map[string][]*value{}}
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

// scope is one function's view of its locals. A local holds every value the function gives it,
// in source order: each `:=`, `=` and `var x = ...`, and for `x += y` the value `x + y`. Where a
// value names its own local (x = x + y, x += y), that name is each value the local was given
// before it, or, where it was given none, what the name is outside the locals (a parameter or a
// constant). The walk reads no control flow, so each value given anywhere in the function, in a
// closure or to a shadowing name alike, is a value the local can hold at a send. A fragment
// function's call is read in a scope of its own (id), its parameters' texts in env; self and
// before are, in a value, its local and how many values that local was given before it.
type scope struct {
	fn     *function
	locals map[string][]*value
	env    map[string]string
	id     int
	self   string
	before int
}

// value is one value a function gives a local: the expression, the local, and how many values the
// function gave the local before it, which a read of the local's own name in expr can take.
type value struct {
	expr   ast.Expr
	local  string
	before int
}

// valuesOf is the values name can hold where s reads it: in a value of name, those given before it.
func (s *scope) valuesOf(name string) []*value {
	values := s.locals[name]
	if name == s.self {
		values = values[:s.before]
	}
	return values
}

// in is s as v's expression reads it.
func (s *scope) in(v *value) *scope {
	view := *s
	view.self, view.before = v.local, v.before
	return &view
}

func (w *walker) scopeOf(f *function) *scope {
	if cached, ok := w.scopes[f]; ok {
		return cached
	}
	s := &scope{fn: f, locals: map[string][]*value{}}
	w.scopes[f] = s
	if f.decl.Body == nil {
		return s
	}
	give := func(local string, expr ast.Expr) {
		if local != "_" {
			s.locals[local] = append(s.locals[local], &value{expr: expr, local: local, before: len(s.locals[local])})
		}
	}
	ast.Inspect(f.decl.Body, func(n ast.Node) bool {
		switch a := n.(type) {
		case *ast.AssignStmt:
			if len(a.Lhs) != len(a.Rhs) {
				return true
			}
			for i, lhs := range a.Lhs {
				ident, ok := lhs.(*ast.Ident)
				if !ok {
					continue
				}
				switch a.Tok {
				case token.DEFINE, token.ASSIGN:
					give(ident.Name, a.Rhs[i])
				case token.ADD_ASSIGN:
					give(ident.Name, &ast.BinaryExpr{X: ident, OpPos: a.TokPos, Op: token.ADD, Y: a.Rhs[i]})
				}
			}
		case *ast.ValueSpec:
			for i, name := range a.Names {
				if i < len(a.Values) {
					give(name.Name, a.Values[i])
				}
			}
		}
		return true
	})
	return s
}

// fragmentful reports whether e holds table text in any value of each local it reads; read is the
// values read so far, each read once.
func (w *walker) fragmentful(s *scope, e ast.Expr, depth int, read map[*value]bool) bool {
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
		return w.fragmentful(s, x.X, depth+1, read)
	case *ast.BinaryExpr:
		return w.fragmentful(s, x.X, depth+1, read) || w.fragmentful(s, x.Y, depth+1, read)
	case *ast.Ident:
		if values := s.valuesOf(x.Name); len(values) > 0 {
			for _, v := range values {
				if !read[v] {
					read[v] = true
					if w.fragmentful(s.in(v), v.expr, depth+1, read) {
						return true
					}
				}
			}
			return false
		}
		if s.fn.strings[x.Name] || slices.Contains(s.fn.params, x.Name) {
			return false
		}
		if value, ok := w.constants[s.fn.pkg+"."+x.Name]; ok {
			return w.fragmentful(packageScope(s.fn.pkg), value, depth+1, read)
		}
		return false
	case *ast.SelectorExpr:
		if pkg, ok := x.X.(*ast.Ident); ok {
			if value, ok := w.short[pkg.Name+"."+x.Sel.Name]; ok {
				return w.fragmentful(packageScope(w.constPkg[pkg.Name+"."+x.Sel.Name]), value, depth+1, read)
			}
		}
		return false
	case *ast.CallExpr:
		if f := w.callee(s, x); f != nil && f.fragment {
			return true
		}
		for _, arg := range x.Args {
			if w.fragmentful(s, arg, depth+1, read) {
				return true
			}
		}
		return false
	}
	return false
}

// paramsIn is the string parameters of s's function that e's text holds in any value of each local
// it reads; read is the values read so far, each read once.
func (w *walker) paramsIn(s *scope, e ast.Expr, depth int, read map[*value]bool) []string {
	if depth > maxDepth || e == nil {
		return nil
	}
	var found []string
	switch x := e.(type) {
	case *ast.ParenExpr:
		return w.paramsIn(s, x.X, depth+1, read)
	case *ast.BinaryExpr:
		return append(w.paramsIn(s, x.X, depth+1, read), w.paramsIn(s, x.Y, depth+1, read)...)
	case *ast.Ident:
		if values := s.valuesOf(x.Name); len(values) > 0 {
			for _, v := range values {
				if !read[v] {
					read[v] = true
					found = append(found, w.paramsIn(s.in(v), v.expr, depth+1, read)...)
				}
			}
			return found
		}
		if s.fn.strings[x.Name] {
			return []string{x.Name}
		}
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && (pkg.Name == "fmt" || pkg.Name == "strings") {
				for _, arg := range x.Args {
					found = append(found, w.paramsIn(s, arg, depth+1, read)...)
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
// since a helper can send through another; then the helpers that send table text of their own,
// by a fixpoint of its own for the same reason.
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
			// A helper's sends only grow as its callees become helpers, so the fixpoint ends.
			params, sends := w.helperOf(s)
			if len(params) > 0 && (!slices.Equal(params, f.helperParams) || len(sends) != len(f.sends)) {
				f.helperParams, f.sends, changed = params, sends, true
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, f := range w.order {
			if f.ownsFragment {
				continue
			}
			for _, send := range f.sends {
				if w.fragmentful(w.scopeOf(f), send.arg.expr, 0, map[*value]bool{}) || (send.arg.through != nil && send.arg.through.ownsFragment) {
					f.ownsFragment, changed = true, true
					break
				}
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
		if ret, ok := n.(*ast.ReturnStmt); ok && len(ret.Results) == 1 && w.fragmentful(s, ret.Results[0], 0, map[*value]bool{}) {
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

// helperSend is one call a helper makes that sends text its parameters give.
type helperSend struct {
	call *ast.CallExpr
	arg  sent
}

// helperOf is the parameters whose text s's function sends, directly or through a helper, and
// each call that sends them.
func (w *walker) helperOf(s *scope) ([]int, []helperSend) {
	var params []int
	var sends []helperSend
	ast.Inspect(s.fn.decl.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		for _, arg := range w.sentArguments(s, call) {
			names := w.paramsIn(s, arg.expr, 0, map[*value]bool{})
			if len(names) == 0 {
				continue
			}
			for _, name := range names {
				if i := slices.Index(s.fn.params, name); i >= 0 && !slices.Contains(params, i) {
					params = append(params, i)
				}
			}
			sends = append(sends, helperSend{call: call, arg: arg})
		}
		return true
	})
	slices.Sort(params)
	return params, sends
}

// templatesOf is the texts helper f sends its parameters in, each parameter written {name}: each
// distinct text of each of its sends. A send through a helper whose texts are being read, as a
// helper that calls itself makes directly or through another, adds none, since its texts are the
// ones that helper's other sends give, and so does a send through a helper whose read gave none
// for that reason. cut is whether the read left such a send out: f keeps only a read that left
// none out, so a helper first read inside another helper's read is read again in full where a
// statement goes through it.
func (w *walker) templatesOf(f *function) ([]string, bool, error) {
	if f.templated {
		return f.templates, false, nil
	}
	if f.templating {
		return nil, true, nil
	}
	f.templating = true
	defer func() { f.templating = false }()
	var templates []string
	cut := false
	for _, send := range f.sends {
		var through []string
		if send.arg.through != nil {
			read, readCut, err := w.templatesOf(send.arg.through)
			if err != nil {
				return nil, false, err
			}
			cut = cut || readCut
			if len(read) == 0 {
				continue
			}
			through = read
		}
		texts, err := w.sentTexts(w.scopeOf(f), send.call, send.arg, through)
		if err != nil {
			return nil, false, err
		}
		templates = append(templates, texts...)
	}
	slices.Sort(templates)
	templates = slices.Compact(templates)
	if !cut {
		f.templates, f.templated = templates, true
	}
	return templates, cut, nil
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

// reading is one reading of a sent text: the value each local it reads takes, and the template of
// the helper it goes through. A local read twice takes one value both times, directly or through
// another local's value; each call of a fragment function reads that function's locals anew.
type reading struct {
	chosen map[choice]int
	order  []choice
	// scopes counts the fragment functions' calls read so far, each the id of its scope.
	scopes int
}

// choice is one read a reading takes a value for: the local name of the scope whose id is scope,
// which can take `of` values there, or, with scope -1, the helper name whose `of` templates the
// text fills.
type choice struct {
	scope int
	name  string
	of    int
}

// take is the value c takes in r: the one r took where it read c before, else the first.
func (r *reading) take(c choice) int {
	if at, ok := r.chosen[c]; ok {
		return at
	}
	r.chosen[c] = 0
	r.order = append(r.order, c)
	return 0
}

// next moves r to its next combination: the last choice it read that has a value after the one it
// took takes that value, and each choice read after it is dropped, since the new value can lead
// the reading to other reads. It is false once every combination was read.
func (r *reading) next() bool {
	for len(r.order) > 0 {
		last := r.order[len(r.order)-1]
		if r.chosen[last]+1 < last.of {
			r.chosen[last]++
			return true
		}
		delete(r.chosen, last)
		r.order = r.order[:len(r.order)-1]
	}
	return false
}

// sentTexts is each distinct text arg, which call in s's function sends, can be, sorted: at least
// one. templates are those of the helper arg goes through (templatesOf), where it goes through
// one. It fails naming the call where the readings number more than maxCombinations.
func (w *walker) sentTexts(s *scope, call *ast.CallExpr, arg sent, templates []string) ([]string, error) {
	r := &reading{chosen: map[choice]int{}}
	texts := map[string]bool{}
	count := 0
	for more := true; more && count < maxCombinations*maxCombinations; more = r.next() {
		count++
		r.scopes = 0
		texts[w.text(s, arg.expr, arg.through, templates, r)] = true
	}
	if count <= maxCombinations {
		return slices.Sorted(maps.Keys(texts)), nil
	}
	counted := strconv.Itoa(count)
	if count == maxCombinations*maxCombinations {
		counted = "at least " + counted
	}
	position := w.files.Position(call.Pos())
	return nil, fmt.Errorf("%s %s sends at %s:%d a text read in %s combinations of the values of the locals it reads and the templates of the helper it goes through, more than maxCombinations (%d)",
		s.fn.pkg, s.fn.name, position.Filename, position.Line, counted, maxCombinations)
}

// text is e's text in reading r; through, where set, is the helper the text goes into, of whose
// templates r takes one for the text to fill, or, where it has none, whose call the text is
// written as: name(text).
func (w *walker) text(s *scope, e ast.Expr, through *function, templates []string, r *reading) string {
	inner := w.textOf(s, e, 0, r)
	if through == nil {
		return inner
	}
	if len(templates) == 0 {
		return through.name + "(" + inner + ")"
	}
	filled := templates[r.take(choice{scope: -1, name: through.pkg + "." + through.name, of: len(templates)})]
	for _, i := range through.helperParams {
		filled = strings.ReplaceAll(filled, "{"+through.params[i]+"}", inner)
	}
	return filled
}

func (w *walker) textOf(s *scope, e ast.Expr, depth int, r *reading) string {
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
		return w.textOf(s, x.X, depth+1, r)
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			return w.textOf(s, x.X, depth+1, r) + w.textOf(s, x.Y, depth+1, r)
		}
	case *ast.Ident:
		if values := s.valuesOf(x.Name); len(values) > 0 {
			v := values[r.take(choice{scope: s.id, name: x.Name, of: len(values)})]
			return w.textOf(s.in(v), v.expr, depth+1, r)
		}
		if slices.Contains(s.fn.params, x.Name) {
			if value, ok := s.env[x.Name]; ok {
				return value
			}
			return "{" + x.Name + "}"
		}
		if value, ok := w.constants[s.fn.pkg+"."+x.Name]; ok {
			return w.textOf(packageScope(s.fn.pkg), value, depth+1, r)
		}
		return "{" + x.Name + "}"
	case *ast.SelectorExpr:
		if pkg, ok := x.X.(*ast.Ident); ok {
			if value, ok := w.short[pkg.Name+"."+x.Sel.Name]; ok {
				return w.textOf(packageScope(w.constPkg[pkg.Name+"."+x.Sel.Name]), value, depth+1, r)
			}
		}
		return "{" + exprName(x) + "}"
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "fmt" && sel.Sel.Name == "Sprintf" && len(x.Args) > 0 {
				format := w.textOf(s, x.Args[0], depth+1, r)
				var values []any
				for _, arg := range x.Args[1:] {
					values = append(values, w.textOf(s, arg, depth+1, r))
				}
				return fmt.Sprintf(strings.NewReplacer("%d", "%s", "%v", "%s", "%q", "%s").Replace(format), values...)
			}
		}
		if f := w.callee(s, x); f != nil && f.fragment && f.returned != nil {
			r.scopes++
			inner := &scope{fn: f, locals: w.scopeOf(f).locals, env: map[string]string{}, id: r.scopes}
			for i, name := range f.params {
				if i < len(x.Args) {
					inner.env[name] = w.textOf(s, x.Args[i], depth+1, r)
				}
			}
			return w.textOf(inner, f.returned, depth+1, r)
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
// whose text holds none of its parameters, in source order, each call once for each distinct text
// it can send, and the named calls and the methods.
func (w *walker) result() (Result, error) {
	var out Result
	var err error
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
			if !ok || err != nil {
				return err == nil
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && slices.Contains(w.methods, sel.Sel.Name) {
				position := w.files.Position(call.Pos())
				out.Calls = append(out.Calls, Call{Package: f.pkg, Function: f.name, Method: sel.Sel.Name, File: position.Filename, Line: position.Line})
			}
			for _, arg := range w.sentArguments(s, call) {
				if len(w.paramsIn(s, arg.expr, 0, map[*value]bool{})) > 0 {
					continue // this function is a helper: its callers send the statement
				}
				if !w.fragmentful(s, arg.expr, 0, map[*value]bool{}) && (arg.through == nil || !arg.through.ownsFragment) {
					continue
				}
				var templates []string
				if arg.through != nil {
					if templates, _, err = w.templatesOf(arg.through); err != nil {
						return false
					}
				}
				// sentTexts gives each send at least one text, so order counts only sends that
				// are statements.
				var texts []string
				if texts, err = w.sentTexts(s, call, arg, templates); err != nil {
					return false
				}
				for i, text := range texts {
					texts[i] = flatten(text)
				}
				slices.Sort(texts)
				order++
				position := w.files.Position(call.Pos())
				for _, text := range slices.Compact(texts) {
					out.Statements = append(out.Statements, Statement{
						Package: f.pkg, Function: f.name, Order: order, Text: text,
						File: position.Filename, Line: position.Line,
					})
				}
				break
			}
			return true
		})
		if err != nil {
			return Result{}, err
		}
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
	return out, nil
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
