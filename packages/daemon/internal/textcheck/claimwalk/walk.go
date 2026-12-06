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
// The walk reads a statement's text by one rule for every string variable: a local, a parameter
// and a named result alike hold the set of every value their function gives them (scope). That is
// "" where one is declared with no value (`var x string`, a named result), the caller's argument
// for a parameter's incoming value, and each value of each `=`, `:=`, `var x = ...` and `+=`, of
// each multiple assignment, of each call of several results (`a, err := f()`, read through f's
// returns), of each assignment in a function literal, a deferred one among them, and of each return
// to a named result. A return in a function whose result is named, bare or not, reads that set; any
// other return reads its own value, and every return of a fragment function is one text of its
// call, one that holds no table text among them. Beside variables the walk reads each template of
// the helper the text goes through and package-level constants, and it writes each part it cannot
// read as text, a field, an element, a receive or a call of a function that holds no table text, as
// {part}. So one call can send several texts: the walk lists such a call as one Statement for each
// distinct text it can send, all with the call's name. It reads no control flow, and one limit
// stays: a local read at two points of one text takes one value at both (reading), though the code
// can give it another between them. So
//
//	where := " where project = $1"
//	first := "select token from claims" + where
//	where = " where issue = $1"
//	tx.Query(ctx, first+" union select token from claims"+where)
//
// gives two texts the code never sends, project at both points and issue at both, and misses the
// one it sends, project then issue.
//
// Some forms give a variable a value that is no expression the walk can read (unread): a range, a
// write through its address (&x, or a method called on it), a function literal's parameter, the
// zero value of a type that is no string type, an assignment by an operator other than +=, ++ and
// --, a comma-ok form's second value and an implicitly repeated constant. Such a value is the
// variable's alone, as Go's blocks resolve the name (resolve), while the values the walk reads of
// variables of one name in one function all count, which only adds texts. At a send whose text
// holds table text, the walk writes such a variable as the one part {name} only where every value
// it takes is of these forms and none can hold table text (writable, noTable): a range over texts
// the walk reads that hold none, as store's tellKeptDecisions ranges over its two tables, a zero
// value, a comma-ok form's second value. Where the variable also takes a value the walk reads, or
// a value of it can hold table text, a doubtful one (a write through its address, a function
// literal's parameter) among them, the walk fails at that send, naming the send and the place of
// the form; so it fails at a send that reads a package-level variable to which a function gives a
// value. A send whose text holds no table text fails where such a value is drawn from table text
// the walk can see (unreadHeld); any other table text that reaches such a value, through a slice,
// a pointer, a function literal's argument, a field or a package-level variable's assignment, is a
// use no statement reads (UnreadUses), so the walk fails there too.
//
// Wherever the walk cannot read a use of table text into a statement, it fails, naming the place:
// the send whose text it cannot read (a read past maxDepth or through values that form a cycle,
// readings past maxCombinations, a helper that sends through itself, a variable of the forms
// above), a fragment function's return it cannot read (a read past maxDepth), a call two methods
// could answer, or each unread use of a literal, constant, variable or fragment function
// (UnreadUses). Reads are tracked per use: a readable use elsewhere hides no unread use of the same
// text. This includes parameters given table text, and locals that depend on them, through nested
// calls.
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
// whose text it cannot read (unreadable, maxCombinations, templatesOf, writable, unreadHeld), a
// fragment function's return it cannot read (fragmentReturns), a call two methods could answer
// (callee), and each use of table text it cannot read into a statement (UnreadUses).
// Reads are tracked per use, so a readable use elsewhere hides none. On UnreadUses alone the
// Result is still whole: every statement, call and declaration the walk read. On any other error
// the Result is empty.
func Walk(root, table string, methods ...string) (Result, error) {
	w := &walker{
		relation:        regexp.MustCompile(`(?is)(?:\bfrom|\bjoin|\busing|\bupdate|\binto|,)\s+` + regexp.QuoteMeta(table) + `\b`),
		files:           token.NewFileSet(),
		constants:       map[string]ast.Expr{},
		short:           map[string]ast.Expr{},
		constPkg:        map[string]string{},
		packageVars:     map[string]bool{},
		packageVarShort: map[string]string{},
		written:         map[string][]packageWrite{},
		types:           map[string]ast.Expr{},
		typeShort:       map[string]string{},
		functions:       map[string]*function{},
		funcShort:       map[string]*function{},
		methodsNamed:    map[string][]*function{},
		scopes:          map[*function]*scope{},
		results:         map[funcResult][]ast.Expr{},
		resultOfs:       map[callResult]*resultOf{},
		methods:         methods,
		read:            map[ast.Expr]bool{},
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
	// fragment: the function returns table text and sends nothing; returned is each text its call
	// can take (fragmentReturns, resultsAt).
	fragment bool
	returned []ast.Expr
	// fragmentParams marks incoming parameters that can receive table text, propagated only
	// after the statements are read so helper templates do not become extra statements.
	fragmentParams map[string]bool
	// declOf is each identifier of a variable the function declares, where declared and where
	// used, by the identifier that declares it (resolve), made with its scope.
	declOf map[*ast.Ident]*ast.Ident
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
	// name, a string variable declared with none its "" among them; short and constPkg key them by
	// the package's last path element, as another package names them (record.X), and constPkg is
	// the package a short key's value is of.
	constants map[string]ast.Expr
	short     map[string]ast.Expr
	constPkg  map[string]string
	// packageVars is each package-level variable by package and name, packageVarShort the same key
	// by the package's last path element and name, and written each value a function gives one
	// (scopeOf), which the walk does not read as the variable's value.
	packageVars     map[string]bool
	packageVarShort map[string]string
	written         map[string][]packageWrite
	// types is each package-level type's declared type by package and name, and typeShort that key
	// by the package's last path element and name (isStringType).
	types     map[string]ast.Expr
	typeShort map[string]string
	// functions keys each function that is no method by package and name, and funcShort by its
	// package's last path element and name; methodsNamed is each method of a package by package
	// and name, whatever its receiver type (callee).
	functions    map[string]*function
	funcShort    map[string]*function
	methodsNamed map[string][]*function
	scopes       map[*function]*scope
	// results is each text a function gives each of its results (resultsAt), and resultOfs each
	// result of a call of several results as a value (resultOf), each made once.
	results   map[funcResult][]ast.Expr
	resultOfs map[callResult]*resultOf
	order     []*function
	methods   []string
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
					switch spec := spec.(type) {
					case *ast.TypeSpec:
						w.types[pkg+"."+spec.Name.Name] = spec.Type
						w.typeShort[last+"."+spec.Name.Name] = pkg + "." + spec.Name.Name
					case *ast.ValueSpec:
						given := w.givenBy(pkg, len(spec.Names), spec.Values)
						for i, name := range spec.Names {
							if d.Tok == token.VAR {
								w.packageVars[pkg+"."+name.Name] = true
								w.packageVarShort[last+"."+name.Name] = pkg + "." + name.Name
							}
							var value ast.Expr
							switch {
							case len(spec.Values) == 0 && d.Tok == token.VAR && isString(spec.Type):
								value = &ast.BasicLit{ValuePos: name.Pos(), Kind: token.STRING, Value: `""`}
							case len(given[i]) == 1:
								value = given[i][0]
							}
							if value != nil {
								w.constants[pkg+"."+name.Name] = value
								w.short[last+"."+name.Name] = value
								w.constPkg[last+"."+name.Name] = pkg
							}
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

// scope is one function's view of its variables (the package's doc): each local, parameter and
// named result, by name, holds every value the function gives it, in source order. A parameter's
// incoming value comes first, its own name, which a call whose returns a text reads takes as the
// caller's argument and any other read writes {name}; a receiver's likewise. A named result holds
// its zero value, "" for a string type, and each value a return gives it, a closure's where the
// closure is written. Then each `:=`, `=` and `var x = ...`, the zero value for `var x T` with none,
// `x + y` for `x += y`, result i of a call of several results for the i-th variable a multiple
// assignment gives from it (resultOf), for a comma-ok form the value its one-value form gives (and
// T's zero value for `v.(T)`), and for each form that gives no expression the walk reads an unread
// value (unread). A value given to a name the function does not declare that names a
// package-level variable is that variable's (written). Where a value names its own local
// (x = x + y, x += y), that name is each value the local was given before it, or, where it was given
// none, what the name is outside the locals: a parameter's incoming value, which is how its first
// value reads, or a constant. The walk reads no control flow, so each value given anywhere in the
// function, in a closure, a deferred one among them, in any branch or case, or to a shadowing name
// alike, is a value the local can hold at a send. Beside a local's values, a sent text is read
// through the returns of each call whose result it reads (resultsAt), each template of the helper
// it goes through and package-level constants (reading), and a local it reads at two points takes
// one value at both. A call whose returns the text reads is read in a scope of its own (id): caller
// is the calling scope and args the argument it gives each parameter, read the first time the
// call's text reads that parameter and kept in env. self and before are, in a value, its local and
// how many values that local was given before it.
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

// value is one value a function gives a local: the expression, the local, how many values the
// function gave the local before it, which a read of the local's own name in expr can take, and
// the identifier that declares the variable it is given to (resolve), nil where none does.
type value struct {
	expr   ast.Expr
	local  string
	before int
	decl   *ast.Ident
}

// valuesOf is the values name can hold where s reads it: in a value of name, those given before it.
func (s *scope) valuesOf(name string) []*value {
	values := s.locals[name]
	if name == s.self {
		values = values[:s.before]
	}
	return values
}

// valuesFor is the values s reads for x, a use of a local's name (valuesOf), and the name a
// reading's choice keys them by: each value of that name the walk reads, a shadowed variable's as
// well, since such a value only adds texts, and the unread values of the variable x denotes alone,
// since another variable's would fail a send that never reads it. Where it holds an unread value,
// the key names that variable too.
func (s *scope) valuesFor(x *ast.Ident) ([]*value, string) {
	values := s.valuesOf(x.Name)
	if !slices.ContainsFunc(values, func(v *value) bool { _, ok := v.expr.(*unread); return ok }) {
		return values, x.Name
	}
	decl := s.fn.declOf[x]
	var kept []*value
	for _, v := range values {
		if _, ok := v.expr.(*unread); !ok || v.decl == nil || decl == nil || v.decl == decl {
			kept = append(kept, v)
		}
	}
	return kept, fmt.Sprintf("%s@%p", x.Name, decl)
}

// in is s as v's expression reads it.
func (s *scope) in(v *value) *scope {
	view := *s
	view.self, view.before = v.local, v.before
	return &view
}

// unread is a value a form gives a variable that is no expression the walk reads (the package's
// doc): Expr is where the form gives it, form names the form, and from is each expression the value
// is drawn from. A doubtful value comes from code the walk does not read as giving it, a write
// through the variable's address or a function literal's call, so it can hold any text; a value
// with neither from nor doubt, a zero value or a comma-ok form's second value, holds no table text.
type unread struct {
	ast.Expr
	form  string
	from  []ast.Expr
	doubt bool
}

// resultOf is result index of call, a call of several results, as a multiple assignment from it
// (a, err := f()) or a call it gives all its arguments (g(f())) takes it.
type resultOf struct {
	*ast.CallExpr
	index int
}

// ofSend is whether r is a result of a send, rows, a command tag or an error, which is no text.
func (r *resultOf) ofSend() bool {
	_, send := sqlArgument(r.CallExpr)
	return send
}

// funcResult is result index of a function, callResult result index of a call.
type (
	funcResult struct {
		f     *function
		index int
	}
	callResult struct {
		call  *ast.CallExpr
		index int
	}
)

// packageWrite is a value function fn gives a package-level variable at `at`, nil for a write
// through its address or a method called on it.
type packageWrite struct {
	fn    *function
	at    ast.Node
	value ast.Expr
}

// visited is each value, call result and package-level variable a read went through, each read
// once.
type visited map[any]bool

func (w *walker) scopeOf(f *function) *scope {
	if cached, ok := w.scopes[f]; ok {
		return cached
	}
	s := &scope{fn: f, locals: map[string][]*value{}}
	w.scopes[f] = s
	if f.decl.Body == nil {
		return s
	}
	f.declOf = resolve(f.decl)
	// give gives the variable id names, where declared or used, the value expr.
	give := func(id *ast.Ident, expr ast.Expr) {
		if id.Name != "_" {
			s.locals[id.Name] = append(s.locals[id.Name], &value{expr: expr, local: id.Name, before: len(s.locals[id.Name]), decl: f.declOf[id]})
		}
	}
	// doubt gives the variable id names a doubtful value of form once, at the form's first place.
	type doubtKey struct {
		decl       *ast.Ident
		name, form string
	}
	doubted := map[doubtKey]bool{}
	doubt := func(id *ast.Ident, at ast.Expr, form string) {
		if key := (doubtKey{decl: f.declOf[id], name: id.Name, form: form}); !doubted[key] {
			doubted[key] = true
			give(id, &unread{Expr: at, form: form, doubt: true})
		}
	}
	// variable is the package-level variable e names, by package and name, "" where it names none:
	// a name no block of f declares, or another package's variable.
	variable := func(e ast.Expr) string {
		switch x := ast.Unparen(e).(type) {
		case *ast.Ident:
			if key := f.pkg + "." + x.Name; x.Name != "_" && f.declOf[x] == nil && w.packageVars[key] {
				return key
			}
		case *ast.SelectorExpr:
			if p, ok := x.X.(*ast.Ident); ok && f.declOf[p] == nil {
				return w.packageVarShort[p.Name+"."+x.Sel.Name]
			}
		}
		return ""
	}
	// assign gives the variable target names each of values; a field, element or pointer's target
	// is no variable of the function.
	assign := func(target ast.Expr, values ...ast.Expr) {
		if key := variable(target); key != "" {
			for _, v := range values {
				w.written[key] = append(w.written[key], packageWrite{fn: f, at: target, value: v})
			}
			return
		}
		if ident, ok := ast.Unparen(target).(*ast.Ident); ok {
			for _, v := range values {
				give(ident, v)
			}
		}
	}
	// A parameter's or receiver's incoming value is its own name, read with no value before it.
	for _, list := range []*ast.FieldList{f.decl.Recv, f.decl.Type.Params} {
		if list == nil {
			continue
		}
		for _, field := range list.List {
			for _, name := range field.Names {
				incoming := &ast.Ident{NamePos: name.Pos(), Name: name.Name}
				f.declOf[incoming] = name
				give(name, incoming)
			}
		}
	}
	w.giveZeros(f.pkg, f.decl.Type, give)
	// stack is each node the inspection is inside, for the function a return is of.
	var stack []ast.Node
	ast.Inspect(f.decl.Body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		switch a := n.(type) {
		case *ast.FuncLit:
			for _, field := range a.Type.Params.List {
				for _, name := range field.Names {
					doubt(name, name, "a parameter of a function literal, whose calls the walk does not read")
				}
			}
			w.giveZeros(f.pkg, a.Type, give)
		case *ast.ReturnStmt:
			t := f.decl.Type
			for i := len(stack) - 1; i >= 0; i-- {
				if lit, ok := stack[i].(*ast.FuncLit); ok {
					t = lit.Type
					break
				}
			}
			fields := resultFields(t)
			for i, field := range fields {
				if field.name == nil || len(a.Results) == 0 {
					continue
				}
				returned := w.returnedAt(f.pkg, a, fields, i)
				if ident, ok := returned.(*ast.Ident); returned == nil || (ok && f.declOf[ident] == field.name) {
					continue
				}
				give(field.name, returned)
			}
		case *ast.AssignStmt:
			given := w.givenBy(f.pkg, len(a.Lhs), a.Rhs)
			for i, lhs := range a.Lhs {
				switch a.Tok {
				case token.DEFINE, token.ASSIGN:
					assign(lhs, given[i]...)
				case token.ADD_ASSIGN:
					assign(lhs, &ast.BinaryExpr{X: lhs, OpPos: a.TokPos, Op: token.ADD, Y: a.Rhs[i]})
				default:
					assign(lhs, &unread{Expr: a.Rhs[i], form: "x " + a.Tok.String() + " y", from: []ast.Expr{lhs, a.Rhs[i]}})
				}
			}
		case *ast.IncDecStmt:
			assign(a.X, &unread{Expr: a.X, form: "x" + a.Tok.String(), from: []ast.Expr{a.X}})
		case *ast.ValueSpec:
			given := w.givenBy(f.pkg, len(a.Names), a.Values)
			for i, name := range a.Names {
				switch {
				case len(a.Values) > 0:
					for _, v := range given[i] {
						give(name, v)
					}
				case a.Type != nil:
					give(name, w.zeroOf(f.pkg, a.Type, name))
				default:
					give(name, &unread{Expr: name, form: "an implicitly repeated constant"})
				}
			}
		case *ast.RangeStmt:
			if a.Tok != token.ILLEGAL {
				for _, target := range []ast.Expr{a.Key, a.Value} {
					if target != nil {
						assign(target, &unread{Expr: a.X, form: "a range", from: []ast.Expr{a.X}})
					}
				}
			}
		case *ast.UnaryExpr:
			if a.Op != token.AND {
				break
			}
			if key := variable(a.X); key != "" {
				w.written[key] = append(w.written[key], packageWrite{fn: f, at: a})
			} else if ident, ok := ast.Unparen(a.X).(*ast.Ident); ok {
				doubt(ident, a, "a write through its address")
			}
		case *ast.SelectorExpr:
			if key := variable(a.X); key != "" {
				w.written[key] = append(w.written[key], packageWrite{fn: f, at: a})
			} else if ident, ok := a.X.(*ast.Ident); ok && f.declOf[ident] != nil {
				doubt(ident, a, "a method called on it, which can write it through its address")
			}
		}
		return true
	})
	return s
}

// resolve maps each identifier in d that names a variable d declares, where declared and where
// used, to the identifier that declares it, by Go's block scopes: d's receiver, parameters and
// named results and each function literal's, each `:=` name its block does not declare yet, each
// var and const, and a range's and a type switch's variables, each from where it is declared to
// its block's end. A name no block of d declares, a package-level one, maps to none.
func resolve(d *ast.FuncDecl) map[*ast.Ident]*ast.Ident {
	r := &resolver{of: map[*ast.Ident]*ast.Ident{}}
	r.open()
	r.fields(d.Recv)
	r.fields(d.Type.Params)
	r.fields(d.Type.Results)
	if d.Body != nil {
		r.stmts(d.Body.List)
	}
	return r.of
}

// resolver is resolve's state: the names each open block declares, innermost last, and each
// identifier resolved so far.
type resolver struct {
	blocks []map[string]*ast.Ident
	of     map[*ast.Ident]*ast.Ident
}

func (r *resolver) open() { r.blocks = append(r.blocks, map[string]*ast.Ident{}) }

func (r *resolver) close() { r.blocks = r.blocks[:len(r.blocks)-1] }

func (r *resolver) declare(id *ast.Ident) {
	if id.Name != "_" {
		r.blocks[len(r.blocks)-1][id.Name] = id
	}
	r.of[id] = id
}

func (r *resolver) fields(list *ast.FieldList) {
	if list == nil {
		return
	}
	for _, field := range list.List {
		for _, name := range field.Names {
			r.declare(name)
		}
	}
}

// expr resolves each name e uses, a selector's selected name aside, and opens a block for each
// function literal in it.
func (r *resolver) expr(e ast.Expr) {
	if e == nil {
		return
	}
	ast.Inspect(e, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			r.open()
			r.fields(x.Type.Params)
			r.fields(x.Type.Results)
			r.stmts(x.Body.List)
			r.close()
			return false
		case *ast.SelectorExpr:
			r.expr(x.X)
			return false
		case *ast.Ident:
			for i := len(r.blocks) - 1; i >= 0; i-- {
				if declared, ok := r.blocks[i][x.Name]; ok {
					r.of[x] = declared
					break
				}
			}
		}
		return true
	})
}

func (r *resolver) stmts(list []ast.Stmt) {
	for _, s := range list {
		r.stmt(s)
	}
}

func (r *resolver) stmt(s ast.Stmt) {
	switch x := s.(type) {
	case *ast.BlockStmt:
		r.open()
		r.stmts(x.List)
		r.close()
	case *ast.ExprStmt:
		r.expr(x.X)
	case *ast.SendStmt:
		r.expr(x.Chan)
		r.expr(x.Value)
	case *ast.IncDecStmt:
		r.expr(x.X)
	case *ast.GoStmt:
		r.expr(x.Call)
	case *ast.DeferStmt:
		r.expr(x.Call)
	case *ast.ReturnStmt:
		for _, e := range x.Results {
			r.expr(e)
		}
	case *ast.LabeledStmt:
		r.stmt(x.Stmt)
	case *ast.AssignStmt:
		for _, e := range x.Rhs {
			r.expr(e)
		}
		for _, lhs := range x.Lhs {
			id, ok := lhs.(*ast.Ident)
			switch {
			case x.Tok != token.DEFINE || !ok:
				r.expr(lhs)
			case r.blocks[len(r.blocks)-1][id.Name] != nil:
				r.of[id] = r.blocks[len(r.blocks)-1][id.Name]
			default:
				r.declare(id)
			}
		}
	case *ast.DeclStmt:
		if d, ok := x.Decl.(*ast.GenDecl); ok {
			for _, spec := range d.Specs {
				if v, ok := spec.(*ast.ValueSpec); ok {
					r.expr(v.Type)
					for _, e := range v.Values {
						r.expr(e)
					}
					for _, name := range v.Names {
						r.declare(name)
					}
				}
			}
		}
	case *ast.IfStmt:
		r.open()
		r.stmt(x.Init)
		r.expr(x.Cond)
		r.stmt(x.Body)
		r.stmt(x.Else)
		r.close()
	case *ast.ForStmt:
		r.open()
		r.stmt(x.Init)
		r.expr(x.Cond)
		r.stmt(x.Post)
		r.stmt(x.Body)
		r.close()
	case *ast.RangeStmt:
		r.expr(x.X)
		r.open()
		for _, e := range []ast.Expr{x.Key, x.Value} {
			if id, ok := e.(*ast.Ident); ok && x.Tok == token.DEFINE {
				r.declare(id)
			} else {
				r.expr(e)
			}
		}
		r.stmt(x.Body)
		r.close()
	case *ast.SwitchStmt:
		r.open()
		r.stmt(x.Init)
		r.expr(x.Tag)
		r.clauses(x.Body)
		r.close()
	case *ast.TypeSwitchStmt:
		r.open()
		r.stmt(x.Init)
		r.stmt(x.Assign)
		r.clauses(x.Body)
		r.close()
	case *ast.SelectStmt:
		r.clauses(x.Body)
	}
}

// clauses resolves each case or communication clause of body, each in a block of its own.
func (r *resolver) clauses(body *ast.BlockStmt) {
	for _, clause := range body.List {
		r.open()
		switch c := clause.(type) {
		case *ast.CaseClause:
			for _, e := range c.List {
				r.expr(e)
			}
			r.stmts(c.Body)
		case *ast.CommClause:
			r.stmt(c.Comm)
			r.stmts(c.Body)
		}
		r.close()
	}
}

// givenBy is each value an assignment or declaration of rhs gives each of its n variables: each
// expression its own where they pair, result i of a call of several results for the i-th, and for
// a comma-ok form, the value its one-value form gives (with T's zero value for `v.(T)`) for the
// first and an unread value for the second. A declaration with no value gives none.
func (w *walker) givenBy(pkg string, n int, rhs []ast.Expr) [][]ast.Expr {
	given := make([][]ast.Expr, n)
	if len(rhs) == n {
		for i := range given {
			given[i] = []ast.Expr{rhs[i]}
		}
		return given
	}
	if len(rhs) != 1 || n < 2 {
		return given
	}
	switch x := ast.Unparen(rhs[0]).(type) {
	case *ast.CallExpr:
		for i := range given {
			given[i] = []ast.Expr{w.resultOf(x, i)}
		}
		return given
	case *ast.TypeAssertExpr:
		given[0] = []ast.Expr{rhs[0], w.zeroOf(pkg, x.Type, rhs[0])}
	default:
		given[0] = []ast.Expr{rhs[0]}
	}
	for i := 1; i < n; i++ {
		given[i] = []ast.Expr{&unread{Expr: rhs[0], form: "a comma-ok form's second value"}}
	}
	return given
}

// resultOf is result i of call as a value, one for each call and i.
func (w *walker) resultOf(call *ast.CallExpr, i int) *resultOf {
	key := callResult{call: call, index: i}
	if r, ok := w.resultOfs[key]; ok {
		return r
	}
	r := &resultOf{CallExpr: call, index: i}
	w.resultOfs[key] = r
	return r
}

// resultField is one result of a function: its name, nil where it has none, and its type.
type resultField struct {
	name *ast.Ident
	typ  ast.Expr
}

func resultFields(t *ast.FuncType) []resultField {
	if t.Results == nil {
		return nil
	}
	var fields []resultField
	for _, field := range t.Results.List {
		if len(field.Names) == 0 {
			fields = append(fields, resultField{typ: field.Type})
		}
		for _, name := range field.Names {
			fields = append(fields, resultField{name: name, typ: field.Type})
		}
	}
	return fields
}

// giveZeros gives each named result of t its zero value, which it holds until a value is given.
func (w *walker) giveZeros(pkg string, t *ast.FuncType, give func(*ast.Ident, ast.Expr)) {
	for _, field := range resultFields(t) {
		if field.name != nil {
			give(field.name, w.zeroOf(pkg, field.typ, field.name))
		}
	}
}

// zeroOf is the zero value of type t in package pkg: "" for a string type, else an unread value,
// which holds no table text.
func (w *walker) zeroOf(pkg string, t ast.Expr, at ast.Expr) ast.Expr {
	if w.isStringType(pkg, t, 0) {
		return &ast.BasicLit{ValuePos: at.Pos(), Kind: token.STRING, Value: `""`}
	}
	return &unread{Expr: at, form: "the zero value of a type that is no string type"}
}

// isStringType is whether t, in package pkg, is string or a package-level type declared as one.
func (w *walker) isStringType(pkg string, t ast.Expr, depth int) bool {
	if depth > maxDepth {
		return false
	}
	switch x := ast.Unparen(t).(type) {
	case *ast.Ident:
		if x.Name == "string" {
			return true
		}
		if declared, ok := w.types[pkg+"."+x.Name]; ok {
			return w.isStringType(pkg, declared, depth+1)
		}
	case *ast.SelectorExpr:
		if p, ok := x.X.(*ast.Ident); ok {
			if key, ok := w.typeShort[p.Name+"."+x.Sel.Name]; ok {
				return w.isStringType(key[:strings.LastIndex(key, ".")], w.types[key], depth+1)
			}
		}
	}
	return false
}

// resultsAt is each text a call of f takes for f's result i (resultOf), nil where f is no function
// of the walk or has no such result: where the result is named, the name, whose values are each
// value the function gives it, every return's among them (scope); else, outside f's closures, in
// source order, each return's (returnedAt).
func (w *walker) resultsAt(f *function, i int) []ast.Expr {
	if f == nil || f.decl.Body == nil {
		return nil
	}
	key := funcResult{f: f, index: i}
	if cached, ok := w.results[key]; ok {
		return cached
	}
	var returned []ast.Expr
	if fields := resultFields(f.decl.Type); i < len(fields) {
		if name := fields[i].name; name != nil && name.Name != "_" {
			returned = []ast.Expr{name}
		} else {
			ast.Inspect(f.decl.Body, func(n ast.Node) bool {
				if _, ok := n.(*ast.FuncLit); ok {
					return false
				}
				if ret, ok := n.(*ast.ReturnStmt); ok {
					if e := w.returnedAt(f.pkg, ret, fields, i); e != nil {
						returned = append(returned, e)
					}
				}
				return true
			})
		}
	}
	w.results[key] = returned
	return returned
}

// returnedAt is the value ret gives result i of fields: its i-th value, result i of the one call of
// several results it returns, or, for a bare return of a result named _, its zero value.
func (w *walker) returnedAt(pkg string, ret *ast.ReturnStmt, fields []resultField, i int) ast.Expr {
	switch {
	case len(ret.Results) == len(fields):
		return ret.Results[i]
	case len(ret.Results) == 1:
		if call, ok := ast.Unparen(ret.Results[0]).(*ast.CallExpr); ok {
			return w.resultOf(call, i)
		}
	case len(ret.Results) == 0:
		return w.zeroOf(pkg, fields[i].typ, fields[i].typ)
	}
	return nil
}

// fragmentful reports whether e holds table text in any value of each local it reads, including
// incoming parameters marked by fragmentParameters and the returns of a call of several results
// it reads; an unread value holds none it can tell (unreadHeld). read is the values read so far,
// each read once. It fails past maxDepth.
func (w *walker) fragmentful(s *scope, e ast.Expr, depth int, read visited) (bool, error) {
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
	case *ast.TypeAssertExpr:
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
	case *resultOf:
		if read[x] || x.ofSend() {
			return false, nil
		}
		read[x] = true
		found := w.callees(s, x.CallExpr)
		if len(found) == 0 {
			return w.anyFragmentful(s, depth, read, x.Args...)
		}
		// The call fails as callee says only where a method it can name returns table text.
		for _, f := range found {
			if held, err := w.anyFragmentful(w.scopeOf(f), depth, read, w.resultsAt(f, x.index)...); !held || err != nil {
				if err != nil {
					return false, err
				}
				continue
			}
			if _, err := w.callee(s, x.CallExpr); err != nil {
				return false, err
			}
			return true, nil
		}
		return false, nil
	}
	return false, nil
}

// anyFragmentful reports whether any of exprs, read below depth, holds table text (fragmentful).
func (w *walker) anyFragmentful(s *scope, depth int, read visited, exprs ...ast.Expr) (bool, error) {
	for _, e := range exprs {
		if found, err := w.fragmentful(s, e, depth+1, read); found || err != nil {
			return found, err
		}
	}
	return false, nil
}

// paramsIn is the string parameters of s's function that e's text holds in any value of each local
// it reads; read is the values read so far, each read once. It fails past maxDepth.
func (w *walker) paramsIn(s *scope, e ast.Expr, depth int, read visited) ([]string, error) {
	if depth > maxDepth {
		return nil, tooDeep
	}
	switch x := e.(type) {
	case *ast.ParenExpr:
		return w.paramsIn(s, x.X, depth+1, read)
	case *ast.TypeAssertExpr:
		return w.paramsIn(s, x.X, depth+1, read)
	case *resultOf:
		return w.paramsIn(s, x.CallExpr, depth+1, read)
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
func (w *walker) paramsOfEach(s *scope, depth int, read visited, exprs ...ast.Expr) ([]string, error) {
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
	found := w.callees(s, call)
	switch len(found) {
	case 0:
		return nil, nil
	case 1:
		return found[0], nil
	}
	var meant []string
	for _, m := range found {
		meant = append(meant, m.name)
	}
	position := w.files.Position(call.Pos())
	return nil, fmt.Errorf("%s %s calls %s at %s:%d, which can be any of the methods %s of its package that send or return table text: the walk cannot tell which one's text the call sends",
		s.fn.pkg, s.fn.name, exprName(call.Fun), position.Filename, position.Line, strings.Join(meant, ", "))
}

// callees is each function of the walk call can name (callee): none, the one it names, or each
// method of its name in the package that is a helper or a fragment function.
func (w *walker) callees(s *scope, call *ast.CallExpr) []*function {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		if f := w.functions[s.fn.pkg+"."+fun.Name]; f != nil {
			return []*function{f}
		}
	case *ast.SelectorExpr:
		named := w.methodsNamed[s.fn.pkg+"."+fun.Sel.Name]
		if ident, ok := fun.X.(*ast.Ident); ok {
			if s.fn.recv != "" && ident.Name == s.fn.recvName {
				if at := slices.IndexFunc(named, func(m *function) bool { return m.recv == s.fn.recv }); at >= 0 {
					return named[at : at+1]
				}
			} else if f, ok := w.funcShort[ident.Name+"."+fun.Sel.Name]; ok {
				return []*function{f}
			}
		}
		var meant []*function
		for _, m := range named {
			if m.fragment || len(m.helperParams) > 0 {
				meant = append(meant, m)
			}
		}
		return meant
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
				owns, err := w.fragmentful(w.scopeOf(f), send.arg.expr, 0, visited{})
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

// fragmentReturns is each text a call of s's function takes (resultsAt) where one of them holds
// table text, and none where none does: a function of one string result whose result is named
// gives its name, whose values are every value the function gives it, each return's, bare or not,
// among them; any other gives each return outside its closures, in source order, one that holds no
// table text, as "", among them. A helper's returned rows are not a SQL fragment.
func (w *walker) fragmentReturns(s *scope) ([]ast.Expr, error) {
	if fields := resultFields(s.fn.decl.Type); len(fields) != 1 || !isString(fields[0].typ) {
		return nil, nil
	}
	returned := w.resultsAt(s.fn, 0)
	holds := false
	for _, e := range returned {
		found, err := w.fragmentful(s, e, 0, visited{})
		if err != nil {
			return nil, w.atSend(s, e, "returns", err)
		}
		holds = holds || found
	}
	if !holds {
		return nil, nil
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
			if names, err = w.paramsIn(s, arg.expr, 0, visited{}); err != nil {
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
// the argument a helper sends (argument).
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
		if arg := w.argument(s, call, i, len(f.params)); arg != nil {
			out = append(out, sent{expr: arg, through: f})
		}
	}
	return out, nil
}

// argument is the value call, in s's function, gives its callee's parameter i of n: its i-th
// argument, or, where its one argument is a call of several results that gives them all (f(g())),
// that call's result i (resultOf); nil where it gives none.
func (w *walker) argument(s *scope, call *ast.CallExpr, i, n int) ast.Expr {
	if len(call.Args) == 1 && n > 1 {
		if inner, ok := ast.Unparen(call.Args[0]).(*ast.CallExpr); ok {
			if f, err := w.callee(s, inner); err != nil || f == nil || len(resultFields(f.decl.Type)) > 1 {
				return w.resultOf(inner, i)
			}
		}
	}
	if i < len(call.Args) {
		return call.Args[i]
	}
	return nil
}

// reading is one reading of a sent text: the value each local it reads takes, a parameter's
// incoming value and a named result's zero value among them, the return each call whose result it
// reads takes, of all its returns (resultsAt), and the template of the helper it goes through; a
// package-level constant has its one value. Each such call reads its function's locals anew. A
// local read twice takes one value both times, directly or through another local's value, though
// the code can give it another between the two reads: such a text is the one limit of the walk,
// which lists texts the code never sends and misses the one it sends (the package's doc).
type reading struct {
	chosen map[choice]int
	order  []choice
	// scopes counts the calls whose returns the reading read so far, each the id of its scope.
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
// which can take `of` values there; with name "return", the call whose scope's id is scope, which
// can take `of` returns; or, with scope -1, the helper name whose `of` templates the text fills.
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
// past maxDepth, where a value is read again inside itself, where a local it reads takes a value
// of a form the walk does not read as an expression and cannot be written as one part
// (writable), and where a package-level variable it reads takes a value from a function
// (written).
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
	case *ast.TypeAssertExpr:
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
		if values, key := s.valuesFor(x); len(values) > 0 {
			v := values[r.take(choice{scope: s.id, name: key, of: len(values)})]
			if _, ok := v.expr.(*unread); ok {
				if err := w.writable(s, v); err != nil {
					return "", err
				}
				return "{" + x.Name + "}", nil
			}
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
		if writes := w.written[s.fn.pkg+"."+x.Name]; len(writes) > 0 {
			return "", w.writtenReason(x.Name, writes[0], "")
		}
		if value, ok := w.constants[s.fn.pkg+"."+x.Name]; ok {
			return w.textOf(packageScope(s.fn.pkg), value, depth+1, r)
		}
		return "{" + x.Name + "}", nil
	case *ast.SelectorExpr:
		if pkg, ok := x.X.(*ast.Ident); ok {
			if writes := w.written[w.packageVarShort[pkg.Name+"."+x.Sel.Name]]; len(writes) > 0 {
				return "", w.writtenReason(exprName(x), writes[0], "")
			}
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
			inner := w.callScope(s, f, x, r)
			returned := f.returned[r.take(choice{scope: inner.id, name: "return", of: len(f.returned)})]
			return w.textOf(inner, returned, depth+1, r)
		}
		return "{" + exprName(x.Fun) + "()}", nil
	case *resultOf:
		if x.ofSend() {
			return "{" + exprName(x.Fun) + "()}", nil
		}
		f, err := w.callee(s, x.CallExpr)
		if err != nil {
			return "", err
		}
		if returned := w.resultsAt(f, x.index); len(returned) > 0 {
			inner := w.callScope(s, f, x.CallExpr, r)
			return w.textOf(inner, returned[r.take(choice{scope: inner.id, name: "return", of: len(returned)})], depth+1, r)
		}
		return "{" + exprName(x.Fun) + "()}", nil
	}
	return "{" + exprName(e) + "}", nil
}

// callScope is the scope in which reading r reads the returns of call, in s's function, of f:
// a scope of its own, whose parameters take call's arguments (argument).
func (w *walker) callScope(s *scope, f *function, call *ast.CallExpr, r *reading) *scope {
	r.scopes++
	inner := &scope{fn: f, locals: w.scopeOf(f).locals, caller: s, args: map[string]ast.Expr{}, env: map[string]string{}, id: r.scopes}
	for i, name := range f.params {
		if arg := w.argument(s, call, i, len(f.params)); arg != nil {
			inner.args[name] = arg
		}
	}
	return inner
}

// writable is nil where the walk can write picked, a value of a form it does not read as an
// expression (unread), as the one part {name} of its local: where every value the variable picked is
// given to takes is of such a form and none can hold table text (cannotHold). Else it is why a
// send cannot read a text that reads the variable: it takes a value the walk reads beside picked,
// or a value that can hold table text.
func (w *walker) writable(s *scope, picked *value) error {
	for _, v := range s.locals[picked.local] {
		if v.decl != nil && picked.decl != nil && v.decl != picked.decl {
			continue
		}
		u, ok := v.expr.(*unread)
		if !ok {
			return w.unreadReason(picked.local, picked.expr.(*unread), "beside a value the walk reads")
		}
		if !w.cannotHold(s, u, 0, visited{}) {
			return w.unreadReason(picked.local, u, "and that value can hold table text")
		}
	}
	return nil
}

// unreadReason is why a send cannot read a text that reads the local name, which takes u.
func (w *walker) unreadReason(name string, u *unread, why string) error {
	position := w.files.Position(u.Pos())
	return unreadable(fmt.Sprintf("that reads the local %s, which takes a value the walk does not read (%s) at %s:%d, %s",
		name, u.form, position.Filename, position.Line, why))
}

// writtenReason is why a send cannot read a text that reads the package-level variable name, to
// which write gives a value.
func (w *walker) writtenReason(name string, write packageWrite, why string) error {
	position := w.files.Position(write.at.Pos())
	return unreadable(fmt.Sprintf("that reads the package-level variable %s, which %s %s gives a value the walk does not read at %s:%d%s",
		name, write.fn.pkg, write.fn.name, position.Filename, position.Line, why))
}

// cannotHold is whether the walk can tell that u, a value of a local of s's function, holds no
// table text: u is no doubtful value, and each expression it is drawn from holds none (noTable).
func (w *walker) cannotHold(s *scope, u *unread, depth int, seen visited) bool {
	if u.doubt {
		return false
	}
	for _, from := range u.from {
		if !w.noTable(s, from, depth+1, seen) {
			return false
		}
	}
	return true
}

// noTable is whether the walk can tell that e, in s's function, holds no table text: a literal
// that holds none, a sum, a composite literal or a type assertion of such texts, a call whose text
// comes from such arguments alone (fromArguments), a constant whose value holds none, and a local
// each of whose values holds none (cannotHold for an unread one). A parameter's incoming value, a
// package-level variable a function gives a value, and each other expression, any other call among
// them, can hold any text.
func (w *walker) noTable(s *scope, e ast.Expr, depth int, seen visited) bool {
	if depth > maxDepth {
		return false
	}
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return true
		}
		text, err := strconv.Unquote(x.Value)
		return err == nil && !w.relation.MatchString(text)
	case *ast.ParenExpr:
		return w.noTable(s, x.X, depth+1, seen)
	case *ast.TypeAssertExpr:
		return w.noTable(s, x.X, depth+1, seen)
	case *ast.BinaryExpr:
		return w.noTable(s, x.X, depth+1, seen) && w.noTable(s, x.Y, depth+1, seen)
	case *ast.CompositeLit:
		_, isMap := x.Type.(*ast.MapType)
		for _, element := range x.Elts {
			if keyed, ok := element.(*ast.KeyValueExpr); ok {
				if _, field := keyed.Key.(*ast.Ident); (isMap || !field) && !w.noTable(s, keyed.Key, depth+1, seen) {
					return false
				}
				element = keyed.Value
			}
			if !w.noTable(s, element, depth+1, seen) {
				return false
			}
		}
		return true
	case *ast.CallExpr:
		if !w.fromArguments(s, x) {
			return false
		}
		for _, arg := range x.Args {
			if !w.noTable(s, arg, depth+1, seen) {
				return false
			}
		}
		return true
	case *unread:
		return w.cannotHold(s, x, depth+1, seen)
	case *ast.Ident:
		if values, _ := s.valuesFor(x); len(values) > 0 {
			for _, v := range values {
				if seen[v] {
					continue
				}
				seen[v] = true
				if !w.noTable(s.in(v), v.expr, depth+1, seen) {
					return false
				}
			}
			return true
		}
		if slices.Contains(s.fn.params, x.Name) {
			return false
		}
		if x.Name == "true" || x.Name == "false" || x.Name == "nil" || x.Name == "iota" {
			return true
		}
		return w.constantHoldsNone(s.fn.pkg+"."+x.Name, depth, seen)
	case *ast.SelectorExpr:
		if p, ok := x.X.(*ast.Ident); ok {
			if pkg, ok := w.constPkg[p.Name+"."+x.Sel.Name]; ok {
				return w.constantHoldsNone(pkg+"."+x.Sel.Name, depth, seen)
			}
		}
	}
	return false
}

// constantHoldsNone is whether the package-level constant or variable key, by package and name,
// holds no table text: it has a value, which holds none, and no function gives it another.
func (w *walker) constantHoldsNone(key string, depth int, seen visited) bool {
	value, ok := w.constants[key]
	if !ok || len(w.written[key]) > 0 {
		return false
	}
	if seen[key] {
		return true
	}
	seen[key] = true
	return w.noTable(packageScope(key[:strings.LastIndex(key, ".")]), value, depth+1, seen)
}

// fromArguments is whether call, in s's function, makes its text from its arguments alone: a call
// of the builtin append, string, min or max, or of a function of the packages fmt, strings, strconv
// or slices, where no local and no function of the walk takes that name.
func (w *walker) fromArguments(s *scope, call *ast.CallExpr) bool {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		switch fun.Name {
		case "append", "string", "min", "max":
			return s.fn.declOf[fun] == nil && w.functions[s.fn.pkg+"."+fun.Name] == nil
		}
	case *ast.SelectorExpr:
		if p, ok := fun.X.(*ast.Ident); ok && s.fn.declOf[p] == nil {
			switch p.Name {
			case "fmt", "strings", "strconv", "slices":
				return true
			}
		}
	}
	return false
}

// unreadHeld is why a send cannot read a text that reads e, in s's function, nil where there is
// none: e reads, as textOf reads a text, a local that takes a value of a form the walk does not read
// as an expression which is drawn from table text the walk can see (sourceHolds), or a
// package-level variable to which a function gives such a value. The walk asks it at every send
// (statementTexts), so a send whose text holds no other table text fails too. Any other table text
// that reaches such a value, through a slice, a pointer, a function literal's argument or a field,
// is a use no statement reads (UnreadUses); a send whose text holds table text is held to more
// (writable).
func (w *walker) unreadHeld(s *scope, e ast.Expr, depth int, seen visited) error {
	if depth > maxDepth {
		return tooDeep
	}
	switch x := e.(type) {
	case *ast.ParenExpr:
		return w.unreadHeld(s, x.X, depth+1, seen)
	case *ast.TypeAssertExpr:
		return w.unreadHeld(s, x.X, depth+1, seen)
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return nil
		}
		if err := w.unreadHeld(s, x.X, depth+1, seen); err != nil {
			return err
		}
		return w.unreadHeld(s, x.Y, depth+1, seen)
	case *ast.Ident:
		if values, _ := s.valuesFor(x); len(values) > 0 {
			for _, v := range values {
				if seen[v] {
					continue
				}
				seen[v] = true
				if u, ok := v.expr.(*unread); ok {
					held, err := w.sourceHolds(s, u, 0, visited{})
					if err != nil {
						return err
					}
					if held {
						return w.unreadReason(x.Name, u, "and that value is drawn from table text")
					}
					continue
				}
				if err := w.unreadHeld(s.in(v), v.expr, depth+1, seen); err != nil {
					return err
				}
			}
			return nil
		}
		if !slices.Contains(s.fn.params, x.Name) {
			return w.packageHeld(s.fn.pkg+"."+x.Name, x.Name, depth, seen)
		}
	case *ast.SelectorExpr:
		if p, ok := x.X.(*ast.Ident); ok {
			if key, ok := w.packageVarShort[p.Name+"."+x.Sel.Name]; ok {
				return w.packageHeld(key, exprName(x), depth, seen)
			}
			if pkg, ok := w.constPkg[p.Name+"."+x.Sel.Name]; ok {
				return w.packageHeld(pkg+"."+x.Sel.Name, exprName(x), depth, seen)
			}
		}
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "fmt" && sel.Sel.Name == "Sprintf" {
				for _, arg := range x.Args {
					if err := w.unreadHeld(s, arg, depth+1, seen); err != nil {
						return err
					}
				}
			}
		}
	case *resultOf:
		if seen[x] || x.ofSend() {
			return nil
		}
		seen[x] = true
		for _, f := range w.callees(s, x.CallExpr) {
			for _, returned := range w.resultsAt(f, x.index) {
				if err := w.unreadHeld(w.scopeOf(f), returned, depth+1, seen); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// packageHeld is unreadHeld of the package-level constant or variable key, named name where read.
func (w *walker) packageHeld(key, name string, depth int, seen visited) error {
	if seen[key] {
		return nil
	}
	seen[key] = true
	for _, write := range w.written[key] {
		if write.value == nil {
			continue
		}
		held, err := w.sourceHolds(w.scopeOf(write.fn), write.value, 0, visited{})
		if err != nil {
			return err
		}
		if held {
			return w.writtenReason(name, write, ", and that value is drawn from table text")
		}
	}
	if value, ok := w.constants[key]; ok {
		return w.unreadHeld(packageScope(key[:strings.LastIndex(key, ".")]), value, depth+1, seen)
	}
	return nil
}

// sourceHolds is whether e, in s's function, an expression an unread value is drawn from, holds
// table text the walk can see: where fragmentful finds it, or in an element of a composite
// literal, an argument of a call that makes its text from its arguments (fromArguments), or an
// expression an unread value of a local it reads is drawn from.
func (w *walker) sourceHolds(s *scope, e ast.Expr, depth int, seen visited) (bool, error) {
	if depth > maxDepth {
		return false, tooDeep
	}
	var parts []ast.Expr
	switch x := e.(type) {
	case *ast.ParenExpr:
		parts = []ast.Expr{x.X}
	case *ast.CompositeLit:
		_, isMap := x.Type.(*ast.MapType)
		for _, element := range x.Elts {
			if keyed, ok := element.(*ast.KeyValueExpr); ok {
				if _, field := keyed.Key.(*ast.Ident); isMap || !field {
					parts = append(parts, keyed.Key)
				}
				element = keyed.Value
			}
			parts = append(parts, element)
		}
	case *ast.CallExpr:
		if !w.fromArguments(s, x) {
			return w.fragmentful(s, e, depth+1, seen)
		}
		parts = x.Args
	case *unread:
		parts = x.from
	case *ast.Ident:
		values, _ := s.valuesFor(x)
		if len(values) == 0 {
			return w.fragmentful(s, e, depth+1, seen)
		}
		for _, v := range values {
			if seen[v] {
				continue
			}
			seen[v] = true
			if found, err := w.sourceHolds(s.in(v), v.expr, depth+1, seen); found || err != nil {
				return found, err
			}
		}
		return false, nil
	default:
		return w.fragmentful(s, e, depth+1, seen)
	}
	for _, part := range parts {
		if found, err := w.sourceHolds(s, part, depth+1, seen); found || err != nil {
			return found, err
		}
	}
	return false, nil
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
// it can send (sentTexts): through each value its function gives each variable the text reads (the
// package's doc), each return of each call whose result it reads, each template of the helper it
// goes through, and package-level constants, a local read at two points of one text taking one
// value at both. It lists the named calls and the methods too. It fails naming a send whose text
// it cannot read and a call two methods could answer.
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
// its function's parameters give, which makes the function a helper whose callers send it. Every
// send, a statement or not, fails where its text can hold table text through a value the walk does
// not read (unreadHeld).
func (w *walker) statementTexts(s *scope, call *ast.CallExpr) ([]string, error) {
	args, err := w.sentArguments(s, call)
	if err != nil {
		return nil, err
	}
	for _, arg := range args {
		if err := w.unreadHeld(s, arg.expr, 0, visited{}); err != nil {
			return nil, w.atSend(s, call, "sends", err)
		}
		params, err := w.paramsIn(s, arg.expr, 0, visited{})
		if err != nil {
			return nil, w.atSend(s, call, "sends", err)
		}
		if len(params) > 0 {
			continue
		}
		found, err := w.fragmentful(s, arg.expr, 0, visited{})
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
					arg := w.argument(s, call, i, len(f.params))
					if arg == nil || !f.strings[name] || f.fragmentParams[name] {
						continue
					}
					var found bool
					found, err = w.fragmentful(s, arg, 0, visited{})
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
			found, err = w.fragmentful(s, e, 0, visited{})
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
