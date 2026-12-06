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
// The walk reads a statement's text through each value its function gives a local (scope), a
// string parameter's incoming value among them, through every return of a fragment function, one
// that holds no table text, as "", among them, through each template of the helper the text goes
// through, and through package-level constants. So one call can send several texts: the walk lists
// such a call as one Statement for each distinct text it can send, all with the call's name. It
// reads no control flow, and one limit stays: a local read at two points of one text takes one
// value at both (reading), though the code can give it another between them. So
//
//	where := " where project = $1"
//	first := "select token from claims" + where
//	where = " where issue = $1"
//	tx.Query(ctx, first+" union select token from claims"+where)
//
// gives two texts the code never sends, project at both points and issue at both, and misses the
// one it sends, project then issue.
//
// Wherever the walk cannot read a use of table text into a statement, it fails, naming the place:
// the send whose text it cannot read (a read past maxDepth or through values that form a cycle,
// readings past maxCombinations, a helper that sends through itself), a fragment function's return
// it cannot read (a read past maxDepth, a bare return of a named result), a call two methods could
// answer, or each unread use of a literal, constant, variable or fragment function (UnreadUses).
// Reads are tracked per use: a readable use elsewhere hides no unread use of the same text.
// This includes parameters given table text, and locals that depend on them, through nested calls.
package claimwalk

import (
	"errors"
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

// Unread is a part of a statement's text the walk could not read, as Statement.Text writes it:
// {name}, never empty, so SQL's empty array literal '{}' is none.
var Unread = regexp.MustCompile(`\{[^{}]+\}`)

// Matcher is a Matcher of r's statements.
func (r Result) Matcher() *Matcher {
	m := &Matcher{statements: r.Statements}
	for _, statement := range r.Statements {
		var pattern strings.Builder
		pattern.WriteString("^")
		last := 0
		for _, at := range Unread.FindAllStringIndex(statement.Text, -1) {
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
// every call of a method named in methods, and every method declaration. It fails naming a send
// whose text it cannot read (unreadable, maxCombinations, templatesOf), a fragment function's
// return it cannot read (fragmentReturns), a call two methods could answer (callee), and each use
// of table text it cannot read into a statement (UnreadUses).
// Reads are tracked per use, so a readable use elsewhere hides none. On UnreadUses alone the
// Result is still whole: every statement, call and declaration the walk read. On any other error
// the Result is empty.
func Walk(root, table string, methods ...string) (Result, error) {
	w := &walker{
		relation:     regexp.MustCompile(`(?is)(?:\bfrom|\bjoin|\busing|\bupdate|\binto|,)\s+` + regexp.QuoteMeta(table) + `\b`),
		files:        token.NewFileSet(),
		constants:    map[string]ast.Expr{},
		short:        map[string]ast.Expr{},
		constPkg:     map[string]string{},
		functions:    map[string]*function{},
		funcShort:    map[string]*function{},
		methodsNamed: map[string][]*function{},
		scopes:       map[*function]*scope{},
		methods:      methods,
		read:         map[ast.Expr]bool{},
	}
	if err := w.parse(root); err != nil {
		return Result{}, err
	}
	if err := w.classify(); err != nil {
		return Result{}, err
	}
	result, err := w.result()
	if err != nil {
		return Result{}, err
	}
	if err := w.fragmentParameters(); err != nil {
		return Result{}, err
	}
	if unread, err := w.unreadUses(); err != nil {
		return Result{}, err
	} else if unread != nil {
		return result, unread
	}
	return result, nil
}

type function struct {
	pkg, name, file string
	// recv is the method's receiver type and recvName the receiver's name, both "" for a function
	// that is no method.
	recv, recvName string
	decl           *ast.FuncDecl
	params         []string
	strings        map[string]bool
	// helper: the parameters whose text the function sends, by position, and each send that sends
	// them (helperOf).
	helperParams []int
	sends        []helperSend
	// ownsFragment: a send of the helper holds table text of its own, whatever it is handed.
	ownsFragment bool
	// templates are the texts the helper sends its parameters in, each parameter written {name},
	// read when a statement first goes through it (templatesOf); templating marks a read under
	// way, templated a read kept.
	templates             []string
	templating, templated bool
	// fragment: the function returns table text and sends nothing; returned is each of its
	// returns, in source order, every one a text its call can take (fragmentReturns).
	fragment bool
	returned []ast.Expr
	// fragmentParams marks incoming parameters that can receive table text, propagated only
	// after the statements are read so helper templates do not become extra statements.
	fragmentParams map[string]bool
}

type sourceFile struct {
	pkg  string
	tree *ast.File
}

type walker struct {
	relation *regexp.Regexp
	files    *token.FileSet
	parsed   []sourceFile
	// constants keys each package-level constant and variable that has a value by package and
	// name; short and constPkg key them by the package's last path element, as another package
	// names them (record.X), and constPkg is the package a short key's value is of.
	constants map[string]ast.Expr
	short     map[string]ast.Expr
	constPkg  map[string]string
	// functions keys each function that is no method by package and name, and funcShort by its
	// package's last path element and name; methodsNamed is each method of a package by package
	// and name, whatever its receiver type (callee).
	functions    map[string]*function
	funcShort    map[string]*function
	methodsNamed map[string][]*function
	scopes       map[*function]*scope
	order        []*function
	methods      []string
	// read is each expression textOf visited while reading a Statement's text, per use rather
	// than per shared value, including uses inside constants, locals, fragments and helpers.
	read map[ast.Expr]bool
}

// maxDepth bounds the walk's descent into one expression and the values it reads. A descent past
// it fails the walk, naming the send (unreadable).
const maxDepth = 64

// maxCombinations bounds the readings of one send's text: the combinations of a value for each
// local the text reads, a local read twice taking one value, of a return for each call of a
// fragment function, and of a template for the helper it goes through (reading). A send past it
// fails the walk, naming the send and the count: its texts are more than a reader can hold each to
// an index, and their count grows with each value a function adds. The count stops at
// maxCombinations², so such a send cannot hold the walk.
const maxCombinations = 64

// unreadable is why the walk cannot read a text, as the send or return the text is of completes the
// sentence (atSend): its read descends past maxDepth, or a local's values form a cycle.
type unreadable string

func (u unreadable) Error() string { return string(u) }

var tooDeep = unreadable(fmt.Sprintf("whose read descends past maxDepth (%d) expressions and values", maxDepth))

// atSend is err as the walk reports it: an unreadable reason completes a sentence that names s's
// function and the send or return at `at` (verb), and any other error, which names its own site, is
// kept as it is.
func (w *walker) atSend(s *scope, at ast.Node, verb string, err error) error {
	var reason unreadable
	if !errors.As(err, &reason) {
		return err
	}
	position := w.files.Position(at.Pos())
	return fmt.Errorf("%s %s %s at %s:%d a text %s", s.fn.pkg, s.fn.name, verb, position.Filename, position.Line, reason)
}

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
		w.parsed = append(w.parsed, sourceFile{pkg: pkg, tree: file})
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
				f := &function{pkg: pkg, name: d.Name.Name, file: path, decl: d, strings: map[string]bool{}}
				f.recv, f.recvName = receiver(d)
				if f.recv != "" {
					f.name = f.recv + "." + d.Name.Name
				}
				for _, field := range d.Type.Params.List {
					for _, name := range field.Names {
						f.params = append(f.params, name.Name)
						f.strings[name.Name] = isString(field.Type)
					}
					if len(field.Names) == 0 {
						f.params = append(f.params, "_")
					}
				}
				if d.Recv == nil {
					w.functions[pkg+"."+d.Name.Name] = f
					w.funcShort[last+"."+d.Name.Name] = f
				} else {
					w.methodsNamed[pkg+"."+d.Name.Name] = append(w.methodsNamed[pkg+"."+d.Name.Name], f)
				}
				w.order = append(w.order, f)
			}
		}
		return nil
	})
}

// receiver is d's receiver type and the receiver's name, "" for each d lacks.
func receiver(d *ast.FuncDecl) (typ, name string) {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return "", ""
	}
	field := d.Recv.List[0]
	if len(field.Names) > 0 {
		name = field.Names[0].Name
	}
	t := field.Type
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	switch generic := t.(type) {
	case *ast.IndexExpr:
		t = generic.X
	case *ast.IndexListExpr:
		t = generic.X
	}
	if ident, ok := t.(*ast.Ident); ok {
		typ = ident.Name
	}
	return typ, name
}

// isString is whether t is the type string.
func isString(t ast.Expr) bool {
	ident, ok := t.(*ast.Ident)
	return ok && ident.Name == "string"
}

// sendMethods are the calls that send a statement.
var sendMethods = map[string]bool{"Query": true, "QueryRow": true, "Exec": true}

// scope is one function's view of its locals. A local holds every value the function gives it,
// in source order: a string parameter's incoming value first, then each `:=`, `=` and
// `var x = ...`, the value "" for `var x string` with none, and for `x += y` the value `x + y`.
// Where a value names its own local (x = x + y, x += y), that name is each value the local was
// given before it, or, where it was given none, what the name is outside the locals: a parameter's
// incoming value, which is how its first value reads, or a constant. The walk reads no control
// flow, so each value given anywhere in the function, in a closure or to a shadowing name alike, is
// a value the local can hold at a send. Beside a local's values, a sent text is read through every
// return of a fragment function, each template of the helper it goes through and package-level
// constants (reading), and a local it reads at two points takes one value at both. A fragment
// function's call is read in a scope of its own (id): caller is the calling scope and args the
// argument it gives each parameter, read the first time the call's text reads that parameter and
// kept in env. self and before are, in a value, its local and how many values that local was given
// before it.
type scope struct {
	fn     *function
	locals map[string][]*value
	caller *scope
	args   map[string]ast.Expr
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
	// A string parameter's incoming value is its own name, read with no value before it.
	for _, name := range f.params {
		if f.strings[name] {
			give(name, ast.NewIdent(name))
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
				switch {
				case i < len(a.Values):
					give(name.Name, a.Values[i])
				case len(a.Values) == 0 && isString(a.Type):
					give(name.Name, &ast.BasicLit{Kind: token.STRING, Value: `""`})
				}
			}
		}
		return true
	})
	return s
}

// fragmentful reports whether e holds table text in any value of each local it reads, including
// incoming parameters marked by fragmentParameters. read is the values read so far, each read
// once. It fails past maxDepth.
func (w *walker) fragmentful(s *scope, e ast.Expr, depth int, read map[*value]bool) (bool, error) {
	if depth > maxDepth {
		return false, tooDeep
	}
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return false, nil
		}
		text, err := strconv.Unquote(x.Value)
		return err == nil && w.relation.MatchString(text), nil
	case *ast.ParenExpr:
		return w.fragmentful(s, x.X, depth+1, read)
	case *ast.BinaryExpr:
		return w.anyFragmentful(s, depth, read, x.X, x.Y)
	case *ast.Ident:
		if values := s.valuesOf(x.Name); len(values) > 0 {
			for _, v := range values {
				if read[v] {
					continue
				}
				read[v] = true
				if found, err := w.fragmentful(s.in(v), v.expr, depth+1, read); found || err != nil {
					return found, err
				}
			}
			return false, nil
		}
		if s.fn.fragmentParams[x.Name] {
			return true, nil
		}
		if s.fn.strings[x.Name] || slices.Contains(s.fn.params, x.Name) {
			return false, nil
		}
		if value, ok := w.constants[s.fn.pkg+"."+x.Name]; ok {
			return w.fragmentful(packageScope(s.fn.pkg), value, depth+1, read)
		}
	case *ast.SelectorExpr:
		if pkg, ok := x.X.(*ast.Ident); ok {
			if value, ok := w.short[pkg.Name+"."+x.Sel.Name]; ok {
				return w.fragmentful(packageScope(w.constPkg[pkg.Name+"."+x.Sel.Name]), value, depth+1, read)
			}
		}
	case *ast.CallExpr:
		f, err := w.callee(s, x)
		if err != nil {
			return false, err
		}
		if f != nil && f.fragment {
			return true, nil
		}
		return w.anyFragmentful(s, depth, read, x.Args...)
	}
	return false, nil
}

// anyFragmentful reports whether any of exprs, read below depth, holds table text (fragmentful).
func (w *walker) anyFragmentful(s *scope, depth int, read map[*value]bool, exprs ...ast.Expr) (bool, error) {
	for _, e := range exprs {
		if found, err := w.fragmentful(s, e, depth+1, read); found || err != nil {
			return found, err
		}
	}
	return false, nil
}

// paramsIn is the string parameters of s's function that e's text holds in any value of each local
// it reads; read is the values read so far, each read once. It fails past maxDepth.
func (w *walker) paramsIn(s *scope, e ast.Expr, depth int, read map[*value]bool) ([]string, error) {
	if depth > maxDepth {
		return nil, tooDeep
	}
	switch x := e.(type) {
	case *ast.ParenExpr:
		return w.paramsIn(s, x.X, depth+1, read)
	case *ast.BinaryExpr:
		return w.paramsOfEach(s, depth, read, x.X, x.Y)
	case *ast.Ident:
		if values := s.valuesOf(x.Name); len(values) > 0 {
			var found []string
			for _, v := range values {
				if read[v] {
					continue
				}
				read[v] = true
				names, err := w.paramsIn(s.in(v), v.expr, depth+1, read)
				if err != nil {
					return nil, err
				}
				found = append(found, names...)
			}
			return found, nil
		}
		if s.fn.strings[x.Name] {
			return []string{x.Name}, nil
		}
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && (pkg.Name == "fmt" || pkg.Name == "strings") {
				return w.paramsOfEach(s, depth, read, x.Args...)
			}
		}
	}
	return nil, nil
}

// paramsOfEach is the string parameters each of exprs, read below depth, holds (paramsIn).
func (w *walker) paramsOfEach(s *scope, depth int, read map[*value]bool, exprs ...ast.Expr) ([]string, error) {
	var found []string
	for _, e := range exprs {
		names, err := w.paramsIn(s, e, depth+1, read)
		if err != nil {
			return nil, err
		}
		found = append(found, names...)
	}
	return found, nil
}

// callee is the function of the walk a call names: a function of the caller's package by its name,
// a function of another package by that package's last path element, or a method of the caller's
// package. A method called on the calling method's own receiver is its receiver type's method of
// that name, where that type declares one; any other is the one method of that name in the
// package that is a helper or a fragment function, and where two or more are, the call fails the
// walk, naming it.
func (w *walker) callee(s *scope, call *ast.CallExpr) (*function, error) {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return w.functions[s.fn.pkg+"."+fun.Name], nil
	case *ast.SelectorExpr:
		named := w.methodsNamed[s.fn.pkg+"."+fun.Sel.Name]
		if ident, ok := fun.X.(*ast.Ident); ok {
			if s.fn.recv != "" && ident.Name == s.fn.recvName {
				if at := slices.IndexFunc(named, func(m *function) bool { return m.recv == s.fn.recv }); at >= 0 {
					return named[at], nil
				}
			} else if f, ok := w.funcShort[ident.Name+"."+fun.Sel.Name]; ok {
				return f, nil
			}
		}
		var meant []string
		var only *function
		for _, m := range named {
			if m.fragment || len(m.helperParams) > 0 {
				meant, only = append(meant, m.name), m
			}
		}
		if len(meant) > 1 {
			position := w.files.Position(call.Pos())
			return nil, fmt.Errorf("%s %s calls %s at %s:%d, which can be any of the methods %s of its package that send or return table text: the walk cannot tell which one's text the call sends",
				s.fn.pkg, s.fn.name, exprName(call.Fun), position.Filename, position.Line, strings.Join(meant, ", "))
		}
		return only, nil
	}
	return nil, nil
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
// since a helper can send through another and a fragment function's return can hold another's
// call; then the helpers that send table text of their own, by a fixpoint of its own for the same
// reason.
func (w *walker) classify() error {
	for changed := true; changed; {
		changed = false
		for _, f := range w.order {
			if f.decl.Body == nil {
				continue
			}
			s := w.scopeOf(f)
			// A function's returns, every one once one holds table text, and a helper's sends only
			// grow as other functions become fragment functions and helpers, so the fixpoint ends.
			if !w.sends(s) {
				returned, err := w.fragmentReturns(s)
				if err != nil {
					return err
				}
				if len(returned) > len(f.returned) {
					f.fragment, f.returned, changed = true, returned, true
				}
			}
			params, sends, err := w.helperOf(s)
			if err != nil {
				return err
			}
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
				owns, err := w.fragmentful(w.scopeOf(f), send.arg.expr, 0, map[*value]bool{})
				if err != nil {
					return w.atSend(w.scopeOf(f), send.call, "sends", err)
				}
				if owns || (send.arg.through != nil && send.arg.through.ownsFragment) {
					f.ownsFragment, changed = true, true
					break
				}
			}
		}
	}
	return nil
}

// fragmentReturns is every return of s's function outside its closures, in source order, where one
// of them holds table text, and none where none does: each is a text a call of the function can
// take, one that holds no table text, as "", among them. Where one holds table text, a bare return
// of a named result, whose text the walk does not read, fails the walk, naming it. A helper's
// returned rows are not a SQL fragment.
func (w *walker) fragmentReturns(s *scope) ([]ast.Expr, error) {
	if results := s.fn.decl.Type.Results; results == nil || len(results.List) != 1 ||
		len(results.List[0].Names) > 1 || !isString(results.List[0].Type) {
		return nil, nil
	}
	var returned []ast.Expr
	var bare *ast.ReturnStmt
	holds := false
	var err error
	ast.Inspect(s.fn.decl.Body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok || err != nil {
			return false
		}
		ret, ok := n.(*ast.ReturnStmt)
		if !ok {
			return true
		}
		if len(ret.Results) != 1 {
			if bare == nil {
				bare = ret
			}
			return true
		}
		found, ferr := w.fragmentful(s, ret.Results[0], 0, map[*value]bool{})
		if ferr != nil {
			err = w.atSend(s, ret, "returns", ferr)
			return false
		}
		holds = holds || found
		returned = append(returned, ret.Results[0])
		return true
	})
	switch {
	case err != nil || !holds:
		return nil, err
	case bare != nil:
		return nil, w.atSend(s, bare, "returns", unreadable("that is its named result's value, which the walk does not read"))
	}
	return returned, nil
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
func (w *walker) helperOf(s *scope) ([]int, []helperSend, error) {
	var params []int
	var sends []helperSend
	var err error
	ast.Inspect(s.fn.decl.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || err != nil {
			return err == nil
		}
		var args []sent
		if args, err = w.sentArguments(s, call); err != nil {
			return false
		}
		for _, arg := range args {
			var names []string
			if names, err = w.paramsIn(s, arg.expr, 0, map[*value]bool{}); err != nil {
				err = w.atSend(s, call, "sends", err)
				return false
			}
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
	return params, sends, err
}

// templatesOf is the texts helper f sends its parameters in, each parameter written {name}: each
// distinct text of each of its sends, read once and kept. A helper reached while its own texts are
// being read, as a helper that sends through itself reaches itself, directly or through another
// helper, fails the walk, naming that helper and the call that reaches it: its texts are the texts
// of the calls through it, without end.
func (w *walker) templatesOf(f *function) ([]string, error) {
	if f.templated {
		return f.templates, nil
	}
	f.templating = true
	defer func() { f.templating = false }()
	var templates []string
	for _, send := range f.sends {
		var through []string
		if helper := send.arg.through; helper != nil {
			if helper.templating {
				position := w.files.Position(send.call.Pos())
				return nil, fmt.Errorf("%s %s calls the helper %s %s at %s:%d while the walk reads the texts that helper sends: a helper that sends through itself, directly or through another helper, sends texts without end",
					f.pkg, f.name, helper.pkg, helper.name, position.Filename, position.Line)
			}
			read, err := w.templatesOf(helper)
			if err != nil {
				return nil, err
			}
			through = read
		}
		texts, err := w.sentTexts(w.scopeOf(f), send.call, send.arg, through)
		if err != nil {
			return nil, err
		}
		templates = append(templates, texts...)
	}
	slices.Sort(templates)
	f.templates, f.templated = slices.Compact(templates), true
	return f.templates, nil
}

// sent is an argument a call sends as a statement's text, and the helper it goes through, if any.
type sent struct {
	expr    ast.Expr
	through *function
}

// sentArguments is each argument of call that becomes a statement's text: a send's statement, or
// the argument a helper sends.
func (w *walker) sentArguments(s *scope, call *ast.CallExpr) ([]sent, error) {
	if arg, ok := sqlArgument(call); ok {
		return []sent{{expr: arg}}, nil
	}
	f, err := w.callee(s, call)
	if err != nil || f == nil || len(f.helperParams) == 0 {
		return nil, err
	}
	var out []sent
	for _, i := range f.helperParams {
		if i < len(call.Args) {
			out = append(out, sent{expr: call.Args[i], through: f})
		}
	}
	return out, nil
}

// reading is one reading of a sent text: the value each local it reads takes, a string parameter's
// incoming value among them, the return each call of a fragment function takes, of all its
// returns, and the template of the helper it goes through; a package-level constant has its
// one value. Each call of a fragment function reads that function's locals anew. A local read
// twice takes one value both times, directly or through another local's value, though the code
// can give it another between the two reads: such a text is the one limit of the walk, which
// lists texts the code never sends and misses the one it sends (the package's doc).
type reading struct {
	chosen map[choice]int
	order  []choice
	// scopes counts the fragment functions' calls read so far, each the id of its scope.
	scopes int
	// open is each value the reading is inside, by its scope's id: a value read again inside
	// itself is a cycle, whose text has no end.
	open map[openValue]bool
}

// openValue is a value as one scope reads it.
type openValue struct {
	scope int
	value *value
}

// choice is one read a reading takes a value for: the local name of the scope whose id is scope,
// which can take `of` values there; with name "return", the call of a fragment function whose
// scope's id is scope, which can take `of` returns; or, with scope -1, the helper name whose `of`
// templates the text fills.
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
// one. It fails naming the call where a reading cannot end (unreadable), and where the readings
// number more than maxCombinations.
func (w *walker) sentTexts(s *scope, call *ast.CallExpr, arg sent, templates []string) ([]string, error) {
	r := &reading{chosen: map[choice]int{}, open: map[openValue]bool{}}
	texts := map[string]bool{}
	count := 0
	for more := true; more && count < maxCombinations*maxCombinations; more = r.next() {
		count++
		r.scopes = 0
		text, err := w.text(s, arg.expr, arg.through, templates, r)
		if err != nil {
			return nil, w.atSend(s, call, "sends", err)
		}
		texts[text] = true
	}
	if count <= maxCombinations {
		return slices.Sorted(maps.Keys(texts)), nil
	}
	counted := strconv.Itoa(count)
	if count == maxCombinations*maxCombinations {
		counted = "at least " + counted
	}
	position := w.files.Position(call.Pos())
	return nil, fmt.Errorf("%s %s sends at %s:%d a text read in %s combinations of the values of the locals it reads, the returns of the fragment functions it calls and the templates of the helper it goes through, more than maxCombinations (%d)",
		s.fn.pkg, s.fn.name, position.Filename, position.Line, counted, maxCombinations)
}

// text is e's text in reading r; through, where set, is the helper the text goes into, of whose
// templates r takes one for the text to fill.
func (w *walker) text(s *scope, e ast.Expr, through *function, templates []string, r *reading) (string, error) {
	inner, err := w.textOf(s, e, 0, r)
	if err != nil || through == nil {
		return inner, err
	}
	filled := templates[r.take(choice{scope: -1, name: through.pkg + "." + through.name, of: len(templates)})]
	for _, i := range through.helperParams {
		filled = strings.ReplaceAll(filled, "{"+through.params[i]+"}", inner)
	}
	return filled, nil
}

// textOf is e's text in reading r, each expression it visits marked read (unreadUses). It fails
// past maxDepth, and where a value is read again inside itself.
func (w *walker) textOf(s *scope, e ast.Expr, depth int, r *reading) (string, error) {
	if depth > maxDepth {
		return "", tooDeep
	}
	w.read[e] = true
	switch x := e.(type) {
	case *ast.BasicLit:
		if text, err := strconv.Unquote(x.Value); err == nil {
			return text, nil
		}
		return x.Value, nil
	case *ast.ParenExpr:
		return w.textOf(s, x.X, depth+1, r)
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			left, err := w.textOf(s, x.X, depth+1, r)
			if err != nil {
				return "", err
			}
			right, err := w.textOf(s, x.Y, depth+1, r)
			return left + right, err
		}
	case *ast.Ident:
		if values := s.valuesOf(x.Name); len(values) > 0 {
			v := values[r.take(choice{scope: s.id, name: x.Name, of: len(values)})]
			open := openValue{scope: s.id, value: v}
			if r.open[open] {
				return "", unreadable("that reads the local " + x.Name + " inside one of its own values: the values form a cycle, and the text has no end")
			}
			r.open[open] = true
			defer delete(r.open, open)
			return w.textOf(s.in(v), v.expr, depth+1, r)
		}
		if slices.Contains(s.fn.params, x.Name) {
			if text, ok := s.env[x.Name]; ok {
				return text, nil
			}
			if arg, ok := s.args[x.Name]; ok {
				text, err := w.textOf(s.caller, arg, depth+1, r)
				if err != nil {
					return "", err
				}
				s.env[x.Name] = text
				return text, nil
			}
			return "{" + x.Name + "}", nil
		}
		if value, ok := w.constants[s.fn.pkg+"."+x.Name]; ok {
			return w.textOf(packageScope(s.fn.pkg), value, depth+1, r)
		}
		return "{" + x.Name + "}", nil
	case *ast.SelectorExpr:
		if pkg, ok := x.X.(*ast.Ident); ok {
			if value, ok := w.short[pkg.Name+"."+x.Sel.Name]; ok {
				return w.textOf(packageScope(w.constPkg[pkg.Name+"."+x.Sel.Name]), value, depth+1, r)
			}
		}
		return "{" + exprName(x) + "}", nil
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "fmt" && sel.Sel.Name == "Sprintf" && len(x.Args) > 0 {
				format, err := w.textOf(s, x.Args[0], depth+1, r)
				if err != nil {
					return "", err
				}
				var values []any
				for _, arg := range x.Args[1:] {
					text, err := w.textOf(s, arg, depth+1, r)
					if err != nil {
						return "", err
					}
					values = append(values, text)
				}
				return fmt.Sprintf(strings.NewReplacer("%d", "%s", "%v", "%s", "%q", "%s").Replace(format), values...), nil
			}
		}
		f, err := w.callee(s, x)
		if err != nil {
			return "", err
		}
		if f != nil && f.fragment {
			r.scopes++
			inner := &scope{fn: f, locals: w.scopeOf(f).locals, caller: s, args: map[string]ast.Expr{}, env: map[string]string{}, id: r.scopes}
			for i, name := range f.params {
				if i < len(x.Args) {
					inner.args[name] = x.Args[i]
				}
			}
			returned := f.returned[r.take(choice{scope: inner.id, name: "return", of: len(f.returned)})]
			return w.textOf(inner, returned, depth+1, r)
		}
		return "{" + exprName(x.Fun) + "()}", nil
	}
	return "{" + exprName(e) + "}", nil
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
// it can send (sentTexts): through each value its function gives each local the text reads, a
// string parameter's incoming value among them, each return of each fragment function it calls,
// each template of the helper it goes through, and package-level constants, a local read at two
// points of one text taking one value at both. It lists the named calls and the methods too. It
// fails naming a send whose text it cannot read and a call two methods could answer.
func (w *walker) result() (Result, error) {
	var out Result
	for _, f := range w.order {
		if f.decl.Recv != nil {
			out.Declarations = append(out.Declarations, Declaration{Package: f.pkg, Receiver: f.recv, Name: f.decl.Name.Name})
		}
		if f.decl.Body == nil {
			continue
		}
		s := w.scopeOf(f)
		order := 0
		var err error
		ast.Inspect(f.decl.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || err != nil {
				return err == nil
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && slices.Contains(w.methods, sel.Sel.Name) {
				position := w.files.Position(call.Pos())
				out.Calls = append(out.Calls, Call{Package: f.pkg, Function: f.name, Method: sel.Sel.Name, File: position.Filename, Line: position.Line})
			}
			var texts []string
			if texts, err = w.statementTexts(s, call); err != nil || texts == nil {
				return err == nil
			}
			order++
			position := w.files.Position(call.Pos())
			for _, text := range texts {
				out.Statements = append(out.Statements, Statement{
					Package: f.pkg, Function: f.name, Order: order, Text: text,
					File: position.Filename, Line: position.Line,
				})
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

// statementTexts is each distinct flattened text call, in s's function, sends as a statement,
// sorted, and nil where the call sends no statement: where it sends no fragment, or sends a text
// its function's parameters give, which makes the function a helper whose callers send it.
func (w *walker) statementTexts(s *scope, call *ast.CallExpr) ([]string, error) {
	args, err := w.sentArguments(s, call)
	if err != nil {
		return nil, err
	}
	for _, arg := range args {
		params, err := w.paramsIn(s, arg.expr, 0, map[*value]bool{})
		if err != nil {
			return nil, w.atSend(s, call, "sends", err)
		}
		if len(params) > 0 {
			continue
		}
		found, err := w.fragmentful(s, arg.expr, 0, map[*value]bool{})
		if err != nil {
			return nil, w.atSend(s, call, "sends", err)
		}
		if !found && (arg.through == nil || !arg.through.ownsFragment) {
			continue
		}
		var templates []string
		if arg.through != nil {
			if templates, err = w.templatesOf(arg.through); err != nil {
				return nil, err
			}
		}
		texts, err := w.sentTexts(s, call, arg, templates)
		if err != nil {
			return nil, err
		}
		for i, text := range texts {
			texts[i] = flatten(text)
		}
		slices.Sort(texts)
		return slices.Compact(texts), nil
	}
	return nil, nil
}

// UnreadUses is Walk's failure at each use of table text it cannot read into a Statement's text
// (textOf): a relation literal, a name whose values can hold such text, or a fragment function's
// call. Names include parameters given table text through any chain of calls, and their dependent
// locals. Each entry names the function or package-level declaration, the use's file:line and its
// name or literal's start. Reads are tracked per use, so a readable use elsewhere hides none.
// Beside this error alone Walk's Result is whole, so a dump of another commit's tree still lists
// every statement the walk read.
type UnreadUses struct {
	Uses []string
}

func (u *UnreadUses) Error() string {
	return fmt.Sprintf("the walk cannot read %d uses of table text into any statement's text, so it cannot list the statements that send them:\n\t%s",
		len(u.Uses), strings.Join(u.Uses, "\n\t"))
}

// fragmentParameters propagates table text from arguments to string parameters, including
// through other calls, until no parameter changes. Only parameters actually given table text
// become fragmentful; an unrelated helper's string parameters remain unknown.
func (w *walker) fragmentParameters() error {
	for changed := true; changed; {
		changed = false
		err := w.eachScope(func(s *scope, root ast.Node) error {
			var err error
			ast.Inspect(root, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || err != nil {
					return err == nil
				}
				if _, send := sqlArgument(call); send {
					return true
				}
				var f *function
				f, err = w.callee(s, call)
				if err != nil || f == nil {
					return err == nil
				}
				for i, name := range f.params {
					if i >= len(call.Args) || !f.strings[name] || f.fragmentParams[name] {
						continue
					}
					var found bool
					found, err = w.fragmentful(s, call.Args[i], 0, map[*value]bool{})
					if err != nil {
						err = w.atSend(s, call, "passes", err)
						return false
					}
					if found {
						if f.fragmentParams == nil {
							f.fragmentParams = map[string]bool{}
						}
						f.fragmentParams[name], changed = true, true
					}
				}
				return true
			})
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// unreadUses finds each use of table text that textOf did not visit, including uses in closures
// and package-level values. Definition names are not uses, even where a local or constant of the
// same name holds table text.
func (w *walker) unreadUses() (*UnreadUses, error) {
	var uses []string
	scan := func(s *scope, root ast.Node) error {
		var err error
		excluded := map[ast.Node]bool{}
		ast.Inspect(root, func(n ast.Node) bool {
			if n == nil || excluded[n] || err != nil {
				return false
			}
			switch x := n.(type) {
			case *ast.FuncType, *ast.TypeSpec, *ast.StructType, *ast.InterfaceType:
				return false
			case *ast.AssignStmt:
				for _, target := range x.Lhs {
					excluded[target] = true
				}
			case *ast.RangeStmt:
				excluded[x.Key], excluded[x.Value] = true, true
			case *ast.ValueSpec:
				for _, name := range x.Names {
					excluded[name] = true
				}
				excluded[x.Type] = true
			case *ast.CompositeLit:
				excluded[x.Type] = true
				if _, isMap := x.Type.(*ast.MapType); !isMap {
					for _, element := range x.Elts {
						if keyed, ok := element.(*ast.KeyValueExpr); ok {
							if key, ok := keyed.Key.(*ast.Ident); ok {
								excluded[key] = true
							}
						}
					}
				}
			case *ast.SelectorExpr:
				excluded[x.Sel] = true
			case *ast.CallExpr:
				excluded[x.Fun] = true
			case *ast.BranchStmt:
				excluded[x.Label] = true
			case *ast.LabeledStmt:
				excluded[x.Label] = true
			}
			e, ok := n.(ast.Expr)
			if !ok || w.read[e] {
				return true
			}
			switch x := e.(type) {
			case *ast.BasicLit, *ast.Ident, *ast.SelectorExpr:
			case *ast.CallExpr:
				if _, send := sqlArgument(x); send {
					return true
				}
				var f *function
				f, err = w.callee(s, x)
				if err != nil || f == nil || !f.fragment {
					return err == nil
				}
			default:
				return true
			}
			var found bool
			found, err = w.fragmentful(s, e, 0, map[*value]bool{})
			if err != nil {
				err = w.atSend(s, e, "uses", err)
				return false
			}
			if found {
				name := exprName(e)
				switch x := e.(type) {
				case *ast.BasicLit:
					text, _ := strconv.Unquote(x.Value)
					start := []rune(flatten(text))
					if len(start) > 60 {
						start = append(start[:60], '…')
					}
					name = strconv.Quote(string(start))
				case *ast.CallExpr:
					name = exprName(x.Fun) + "()"
				}
				position := w.files.Position(e.Pos())
				uses = append(uses, fmt.Sprintf("%s %s %s:%d: %s",
					s.fn.pkg, s.fn.name, position.Filename, position.Line, name))
			}
			return true
		})
		return err
	}
	if err := w.eachScope(scan); err != nil {
		return nil, err
	}
	if len(uses) == 0 {
		return nil, nil
	}
	return &UnreadUses{Uses: uses}, nil
}

// eachScope visits function bodies, including their closures, and package-level values with the
// scope and declaration name that their expressions are read in.
func (w *walker) eachScope(visit func(*scope, ast.Node) error) error {
	for _, f := range w.order {
		if f.decl.Body != nil {
			if err := visit(w.scopeOf(f), f.decl.Body); err != nil {
				return err
			}
		}
	}
	for _, file := range w.parsed {
		for _, decl := range file.tree.Decls {
			d, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range d.Specs {
				v, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				s := packageScope(file.pkg)
				var names []string
				for _, name := range v.Names {
					names = append(names, name.Name)
				}
				s.fn.name = "declaration " + strings.Join(names, ", ")
				for _, expr := range v.Values {
					if err := visit(s, expr); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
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
