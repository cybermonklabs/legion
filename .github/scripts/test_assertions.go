// The failure calls of each changed Go test file, at a base revision and at the head, held against
// each other, so that a change keeps every assertion its tests made (INFRA-7830, S9.3 of the
// db-cost plan, rows M5ab).
//
// Each file is read with go/parser. For each Test function of the file, and for each function of
// the file that takes a *testing.T or a testing.TB and reports a failure through it, every call
// that reports a failure is listed: Error, Errorf, Fatal, Fatalf, Fail and FailNow on a parameter
// of type *testing.T or testing.TB (a subtest's closure included); each call of a function or
// method of the package that takes that parameter and reports a failure through it, directly or
// through another; and each call of a closure of the function that reports one. A call is known
// by its function, its condition and its text: the condition is each if condition that encloses
// it (an else branch as "else of if" and the condition), each for condition and each switch and
// select case, outermost first, and the text is the call itself, all printed with go/printer.
// The cases that drive a call are the elements of each range that encloses it whose operand is a
// slice, array or map composite literal, or a variable of the function or the package whose value
// is one, so the rows of a table test reach each call its loop runs, a t.Run closure's included.
//
// It exits 1 naming each call of the base that the head does not hold with the same function,
// condition and text, and each case of the base that no longer drives that call at the head. A
// head may add calls and cases; it may not lose or change one, and a function the head renames or
// removes loses each of its calls.
//
// Usage:
//
//	GOWORK=off go run .github/scripts/test_assertions.go --base <rev> [<path>...]
//	GOWORK=off go run .github/scripts/test_assertions.go --pair <base file> <head file>
//
// With --base, each path, relative to the current directory, is read at <rev> through git and in
// the working tree; with no path, the paths are the _test.go files that git diff names between
// <rev> and the working tree, a renamed file read under its old path at <rev>. A path <rev> does
// not hold is new and holds nothing to keep. The other Go files of the path's directory that
// belong to its package, at <rev> and in the working tree, tell which of the package's functions
// report a failure. With --pair, the two files are read as they are, and alone.
//
// GOWORK=off, as the file belongs to no module: it imports the standard library alone. A path
// that ends in .go may follow the first argument, as go run takes for source files only the
// arguments ending in .go that come first.
//
// Exit status: 0 when the head holds every call and case, 1 naming each it lost, and 2 for a
// usage error or a file that cannot be read or parsed.
package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

const usage = `usage: test_assertions.go --base <rev> [<path>...]
       test_assertions.go --pair <base file> <head file>`

// failMethods are the methods of testing.T that report a failure.
var failMethods = map[string]bool{"Error": true, "Errorf": true, "Fatal": true, "Fatalf": true, "Fail": true, "FailNow": true}

// caseRef is one element of a range's composite literal: loop is the range clause, which names
// the loop, and value the element printed.
type caseRef struct {
	loop  string
	line  int
	value string
}

func (c caseRef) key() string { return c.loop + "\x00" + c.value }

// assertion is one call that reports a failure, with what drives it.
type assertion struct {
	fn    string
	line  int
	conds []string
	call  string
	cases []caseRef
}

func (a assertion) key() string {
	return a.fn + "\x00" + strings.Join(a.conds, "\x00") + "\x00" + a.call
}

// parsedFile is one Go file of a revision.
type parsedFile struct {
	fset    *token.FileSet
	file    *ast.File
	testing string          // the name the file imports "testing" as, or ""
	imports map[string]bool // the names the file imports packages as
}

// helper is a function or method of the package that takes a *testing.T or a testing.TB.
type helper struct {
	decl    *ast.FuncDecl
	pf      *parsedFile
	tParams []int // the indices of those parameters
	tNames  map[string]bool
	reports bool
}

// unit is a package as one revision holds it: its functions and methods that take a test's T,
// and its package variables whose value is a composite literal.
type unit struct {
	funcs   map[string]*helper
	methods map[string][]*helper
	vars    map[string]*ast.CompositeLit
}

func parseFile(name string, src []byte) (*parsedFile, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	pf := &parsedFile{fset: fset, file: file, imports: map[string]bool{}}
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		name := path.Base(importPath)
		if len(name) > 1 && name[0] == 'v' && strings.Trim(name[1:], "0123456789") == "" && strings.Contains(importPath, "/") {
			name = path.Base(path.Dir(importPath))
		}
		if spec.Name != nil {
			name = spec.Name.Name
		}
		pf.imports[name] = true
		if importPath == "testing" {
			pf.testing = name
		}
	}
	return pf, nil
}

// isT answers whether expr is the type *testing.T or testing.TB.
func isT(expr ast.Expr, testing string) bool {
	if testing == "" {
		return false
	}
	if star, ok := expr.(*ast.StarExpr); ok {
		sel, ok := star.X.(*ast.SelectorExpr)
		return ok && isIdent(sel.X, testing) && sel.Sel.Name == "T"
	}
	sel, ok := expr.(*ast.SelectorExpr)
	return ok && isIdent(sel.X, testing) && sel.Sel.Name == "TB"
}

func isIdent(expr ast.Expr, name string) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == name
}

// tParams answers the indices and names of the parameters of ft whose type is a test's T.
func tParams(ft *ast.FuncType, testing string) ([]int, map[string]bool) {
	var indices []int
	names := map[string]bool{}
	i := 0
	for _, field := range ft.Params.List {
		n := max(len(field.Names), 1)
		if isT(field.Type, testing) {
			for j := range n {
				indices = append(indices, i+j)
				if j < len(field.Names) && field.Names[j].Name != "_" {
					names[field.Names[j].Name] = true
				}
			}
		}
		i += n
	}
	return indices, names
}

// newUnit gathers the helpers and package variables of files and has each helper find whether
// it reports a failure, until no answer changes, since a helper may report through another.
func newUnit(files []*parsedFile) *unit {
	u := &unit{funcs: map[string]*helper{}, methods: map[string][]*helper{}, vars: map[string]*ast.CompositeLit{}}
	var all []*helper
	for _, pf := range files {
		for _, decl := range pf.file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				indices, names := tParams(decl.Type, pf.testing)
				if decl.Body == nil || len(indices) == 0 {
					continue
				}
				h := &helper{decl: decl, pf: pf, tParams: indices, tNames: names}
				all = append(all, h)
				if decl.Recv == nil {
					u.funcs[decl.Name.Name] = h
				} else {
					u.methods[decl.Name.Name] = append(u.methods[decl.Name.Name], h)
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok || decl.Tok != token.VAR || len(value.Values) != len(value.Names) {
						continue
					}
					for i, name := range value.Names {
						if lit, ok := ast.Unparen(value.Values[i]).(*ast.CompositeLit); ok {
							u.vars[name.Name] = lit
						}
					}
				}
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, h := range all {
			if !h.reports && len(u.assertions(h.pf, "", h.decl, h.tNames)) > 0 {
				h.reports, changed = true, true
			}
		}
	}
	return u
}

// scope is what encloses a node: its conditions, its cases and the names of the test's T there.
type scope struct {
	conds []string
	cases []caseRef
	t     map[string]bool
}

func (s scope) with(cond string) scope {
	s.conds = append(s.conds[:len(s.conds):len(s.conds)], cond)
	return s
}

func (s scope) withCases(cases []caseRef) scope {
	s.cases = append(s.cases[:len(s.cases):len(s.cases)], cases...)
	return s
}

// walker lists the failure calls of one function.
type walker struct {
	u        *unit
	pf       *parsedFile
	fn       string
	body     *ast.BlockStmt
	closures map[string]bool // the closures of the function that report a failure
	out      []assertion
}

// assertions lists the failure calls of decl, whose parameters of a test's T are tNames, under
// the name fn.
func (u *unit) assertions(pf *parsedFile, fn string, decl *ast.FuncDecl, tNames map[string]bool) []assertion {
	w := &walker{u: u, pf: pf, fn: fn, body: decl.Body, closures: map[string]bool{}}
	closures := map[string]*ast.FuncLit{}
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if len(n.Lhs) == len(n.Rhs) {
				for i, lhs := range n.Lhs {
					if id, ok := lhs.(*ast.Ident); ok {
						if lit, ok := n.Rhs[i].(*ast.FuncLit); ok {
							closures[id.Name] = lit
						}
					}
				}
			}
		case *ast.ValueSpec:
			if len(n.Names) == len(n.Values) {
				for i, id := range n.Names {
					if lit, ok := n.Values[i].(*ast.FuncLit); ok {
						closures[id.Name] = lit
					}
				}
			}
		}
		return true
	})
	for changed := true; changed; {
		changed = false
		for name, lit := range closures {
			if w.closures[name] {
				continue
			}
			probe := &walker{u: u, pf: pf, body: decl.Body, closures: w.closures}
			probe.walk(lit, scope{t: tNames})
			if len(probe.out) > 0 {
				w.closures[name], changed = true, true
			}
		}
	}
	w.walk(decl.Body, scope{t: tNames})
	return w.out
}

func (w *walker) walk(n ast.Node, s scope) {
	switch n := n.(type) {
	case nil:
	case *ast.IfStmt:
		w.walk(n.Init, s)
		w.walk(n.Cond, s)
		cond := w.print(n.Cond)
		w.walk(n.Body, s.with("if "+cond))
		w.walk(n.Else, s.with("else of if "+cond))
	case *ast.ForStmt:
		w.walk(n.Init, s)
		w.walk(n.Cond, s)
		w.walk(n.Post, s)
		if n.Cond != nil {
			s = s.with("for " + w.print(n.Cond))
		}
		w.walk(n.Body, s)
	case *ast.RangeStmt:
		w.walk(n.X, s)
		w.walk(n.Body, s.withCases(w.cases(n)))
	case *ast.SwitchStmt:
		w.walk(n.Init, s)
		w.walk(n.Tag, s)
		head := "switch"
		if n.Tag != nil {
			head += " " + w.print(n.Tag)
		}
		w.clauses(head, n.Body, s)
	case *ast.TypeSwitchStmt:
		w.walk(n.Init, s)
		w.walk(n.Assign, s)
		w.clauses("switch "+w.print(n.Assign), n.Body, s)
	case *ast.SelectStmt:
		w.clauses("select", n.Body, s)
	case *ast.FuncLit:
		_, names := tParams(n.Type, w.pf.testing)
		t := map[string]bool{}
		for name := range s.t {
			t[name] = true
		}
		for _, field := range n.Type.Params.List {
			for _, id := range field.Names {
				t[id.Name] = names[id.Name]
			}
		}
		s.t = t
		w.walk(n.Body, s)
	case *ast.CallExpr:
		if w.reports(n, s.t) {
			w.out = append(w.out, assertion{fn: w.fn, line: w.pf.fset.Position(n.Pos()).Line,
				conds: s.conds, call: w.print(n), cases: s.cases})
		}
		w.children(n, s)
	default:
		w.children(n, s)
	}
}

// children walks the nodes right below n.
func (w *walker) children(n ast.Node, s scope) {
	ast.Inspect(n, func(m ast.Node) bool {
		if m == n {
			return true
		}
		if m != nil {
			w.walk(m, s)
		}
		return false
	})
}

// clauses walks the case clauses of a switch or a select, each body under its case.
func (w *walker) clauses(head string, body *ast.BlockStmt, s scope) {
	for _, stmt := range body.List {
		switch clause := stmt.(type) {
		case *ast.CaseClause:
			cond := head + ": default"
			if clause.List != nil {
				exprs := make([]string, len(clause.List))
				for i, expr := range clause.List {
					w.walk(expr, s)
					exprs[i] = w.print(expr)
				}
				cond = head + ": case " + strings.Join(exprs, ", ")
			}
			for _, body := range clause.Body {
				w.walk(body, s.with(cond))
			}
		case *ast.CommClause:
			cond := head + ": default"
			if clause.Comm != nil {
				w.walk(clause.Comm, s)
				cond = head + ": case " + w.print(clause.Comm)
			}
			for _, body := range clause.Body {
				w.walk(body, s.with(cond))
			}
		}
	}
}

// reports answers whether call reports a failure through one of the names t.
func (w *walker) reports(call *ast.CallExpr, t map[string]bool) bool {
	fun := ast.Unparen(call.Fun)
	switch f := fun.(type) {
	case *ast.IndexExpr:
		fun = f.X
	case *ast.IndexListExpr:
		fun = f.X
	}
	switch f := fun.(type) {
	case *ast.SelectorExpr:
		if id, ok := f.X.(*ast.Ident); ok && (t[id.Name] || w.pf.imports[id.Name]) {
			return t[id.Name] && failMethods[f.Sel.Name]
		}
		for _, h := range w.u.methods[f.Sel.Name] {
			if h.reports && passes(call, h, t) {
				return true
			}
		}
	case *ast.Ident:
		if w.closures[f.Name] {
			return true
		}
		if h := w.u.funcs[f.Name]; h != nil && h.reports && passes(call, h, t) {
			return true
		}
	}
	return false
}

// passes answers whether call gives h one of the names t where h takes a test's T.
func passes(call *ast.CallExpr, h *helper, t map[string]bool) bool {
	for _, i := range h.tParams {
		if i < len(call.Args) {
			if id, ok := call.Args[i].(*ast.Ident); ok && t[id.Name] {
				return true
			}
		}
	}
	return false
}

// cases answers the elements of the composite literal r ranges over, each a case of the calls
// its body holds, or none where r ranges over anything else.
func (w *walker) cases(r *ast.RangeStmt) []caseRef {
	lit := w.literal(r.X, r.Pos())
	if lit == nil {
		return nil
	}
	loop := "for range"
	if r.Key != nil {
		loop = "for " + w.print(r.Key)
		if r.Value != nil {
			loop += ", " + w.print(r.Value)
		}
		loop += " " + r.Tok.String() + " range"
	}
	line := w.pf.fset.Position(r.Pos()).Line
	cases := make([]caseRef, len(lit.Elts))
	for i, elt := range lit.Elts {
		cases[i] = caseRef{loop: loop, line: line, value: w.print(elt)}
	}
	return cases
}

// literal answers the composite literal x is: x itself, or the value of the variable x names,
// the function's latest assignment to it before the range at pos, else the package's.
func (w *walker) literal(x ast.Expr, pos token.Pos) *ast.CompositeLit {
	switch x := ast.Unparen(x).(type) {
	case *ast.CompositeLit:
		return x
	case *ast.Ident:
		var latest ast.Expr
		found := token.NoPos
		assigned := func(at token.Pos, value ast.Expr) {
			if at < pos && at > found {
				latest, found = value, at
			}
		}
		ast.Inspect(w.body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				for i, lhs := range n.Lhs {
					if isIdent(lhs, x.Name) {
						var value ast.Expr
						if len(n.Rhs) == len(n.Lhs) {
							value = n.Rhs[i]
						}
						assigned(n.Pos(), value)
					}
				}
			case *ast.ValueSpec:
				for i, id := range n.Names {
					if id.Name == x.Name {
						var value ast.Expr
						if len(n.Values) == len(n.Names) {
							value = n.Values[i]
						}
						assigned(n.Pos(), value)
					}
				}
			}
			return true
		})
		if found != token.NoPos {
			lit, _ := ast.Unparen(latest).(*ast.CompositeLit)
			return lit
		}
		return w.u.vars[x.Name]
	}
	return nil
}

func (w *walker) print(n ast.Node) string {
	var b bytes.Buffer
	if err := printer.Fprint(&b, w.pf.fset, n); err != nil {
		return "<" + err.Error() + ">"
	}
	return b.String()
}

// funcName is decl's name as a finding shows it: a method's with its receiver's type.
func funcName(decl *ast.FuncDecl) string {
	if decl.Recv == nil || len(decl.Recv.List) == 0 {
		return decl.Name.Name
	}
	recv := ast.Unparen(decl.Recv.List[0].Type)
	if star, ok := recv.(*ast.StarExpr); ok {
		recv = star.X
	}
	switch r := recv.(type) {
	case *ast.IndexExpr:
		recv = r.X
	case *ast.IndexListExpr:
		recv = r.X
	}
	if id, ok := recv.(*ast.Ident); ok {
		return id.Name + "." + decl.Name.Name
	}
	return decl.Name.Name
}

// fileAssertions lists the failure calls of each Test function of pf and of each of its
// functions that takes a test's T and reports a failure, with u the package around it.
func fileAssertions(pf *parsedFile, u *unit) []assertion {
	var out []assertion
	for _, decl := range pf.file.Decls {
		decl, ok := decl.(*ast.FuncDecl)
		if !ok || decl.Body == nil {
			continue
		}
		_, names := tParams(decl.Type, pf.testing)
		if len(names) == 0 {
			continue
		}
		out = append(out, u.assertions(pf, funcName(decl), decl, names)...)
	}
	return out
}

// revision is one side of one file: its source, or none, and the sources of the other Go files
// of its directory.
type revision struct {
	src      []byte
	held     bool
	siblings map[string][]byte
}

// side parses one side of a file, and the siblings of its package, and lists its failure calls.
func side(name string, r revision) ([]assertion, error) {
	if !r.held {
		return nil, nil
	}
	pf, err := parseFile(name, r.src)
	if err != nil {
		return nil, err
	}
	files := []*parsedFile{pf}
	for sibling, src := range r.siblings {
		other, err := parseFile(sibling, src)
		if err == nil && other.file.Name.Name == pf.file.Name.Name {
			files = append(files, other)
		}
	}
	return fileAssertions(pf, newUnit(files)), nil
}

// compare names each call of base that head does not hold, and each case of base that no longer
// drives the call head holds.
func compare(shown string, base, head []assertion) []string {
	byKey := map[string][]int{}
	for i, a := range head {
		byKey[a.key()] = append(byKey[a.key()], i)
	}
	used := make([]bool, len(head))
	var findings []string
	for _, b := range base {
		best, bestMissing := -1, []caseRef(nil)
		for _, i := range byKey[b.key()] {
			if used[i] {
				continue
			}
			missing := missingCases(b.cases, head[i].cases)
			if best == -1 || len(missing) < len(bestMissing) {
				best, bestMissing = i, missing
			}
			if len(missing) == 0 {
				break
			}
		}
		where := ""
		if len(b.conds) > 0 {
			where = ", under " + oneLine(strings.Join(b.conds, ", "))
		}
		if best == -1 {
			findings = append(findings, fmt.Sprintf("%s: %s: the head lost the failure call %s%s, at base line %d",
				shown, b.fn, oneLine(b.call), where, b.line))
			continue
		}
		used[best] = true
		for _, c := range bestMissing {
			findings = append(findings, fmt.Sprintf("%s: %s: the head lost the case %s of the range at base line %d (%s), which drives the failure call %s%s, at base line %d",
				shown, b.fn, oneLine(c.value), c.line, c.loop, oneLine(b.call), where, b.line))
		}
	}
	return findings
}

func missingCases(base, head []caseRef) []caseRef {
	count := map[string]int{}
	for _, c := range head {
		count[c.key()]++
	}
	var missing []caseRef
	for _, c := range base {
		if count[c.key()] > 0 {
			count[c.key()]--
			continue
		}
		missing = append(missing, c)
	}
	return missing
}

// oneLine is s with each run of white space that holds a line break as one space, cut to 240
// characters, for a finding.
func oneLine(s string) string {
	var b strings.Builder
	for line := range strings.SplitSeq(s, "\n") {
		if b.Len() > 0 {
			b.WriteByte(' ')
			line = strings.TrimLeft(line, " \t")
		}
		b.WriteString(line)
	}
	out := b.String()
	if utf8.RuneCountInString(out) > 240 {
		out = string([]rune(out)[:240]) + "…"
	}
	return out
}

// pair is one file to hold: its path as the findings show it, and its two sides.
type pair struct {
	shown      string
	base, head revision
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	var pairs []pair
	var at string
	switch {
	case len(args) == 3 && args[0] == "--pair":
		at = "the base"
		for i, file := range args[1:] {
			src, err := os.ReadFile(file)
			if err != nil {
				fmt.Fprintf(stderr, "test_assertions: %v\n", err)
				return 2
			}
			r := revision{src: src, held: true}
			if i == 0 {
				pairs = append(pairs, pair{shown: args[2], base: r})
			} else {
				pairs[0].head = r
			}
		}
	case len(args) >= 2 && args[0] == "--base" && !strings.HasPrefix(args[1], "-"):
		at = args[1]
		var err error
		if pairs, err = fromGit(args[1], args[2:]); err != nil {
			fmt.Fprintf(stderr, "test_assertions: %v\n", err)
			return 2
		}
	default:
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if len(pairs) == 0 {
		fmt.Fprintf(stdout, "test_assertions: no Go test file changed since %s\n", at)
		return 0
	}
	var findings []string
	calls := 0
	for _, p := range pairs {
		base, err := side(p.shown, p.base)
		if err != nil {
			fmt.Fprintf(stderr, "test_assertions: %s at %s: %v\n", p.shown, at, err)
			return 2
		}
		head, err := side(p.shown, p.head)
		if err != nil {
			fmt.Fprintf(stderr, "test_assertions: %s at the head: %v\n", p.shown, err)
			return 2
		}
		calls += len(base)
		findings = append(findings, compare(p.shown, base, head)...)
	}
	for _, finding := range findings {
		fmt.Fprintln(stdout, finding)
	}
	if len(findings) > 0 {
		fmt.Fprintf(stdout, "test_assertions: the head lost %d of the failure calls and cases at %s\n", len(findings), at)
		return 1
	}
	fmt.Fprintf(stdout, "test_assertions: the head holds each of the %d failure calls of %d files at %s, with every case that drives it\n",
		calls, len(pairs), at)
	return 0
}

// fromGit reads each path at rev through git and in the working tree, or, with no path, each
// _test.go file git diff names between rev and the working tree.
func fromGit(rev string, paths []string) ([]pair, error) {
	top, err := git("", "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	root := strings.TrimSpace(string(top))
	if _, err := git(root, "rev-parse", "--verify", "--quiet", rev+"^{commit}"); err != nil {
		return nil, fmt.Errorf("%s names no commit", rev)
	}
	type names struct{ base, head string }
	var files []names
	if len(paths) == 0 {
		out, err := git(root, "diff", "--name-status", "-M", "-z", rev, "--", "*_test.go")
		if err != nil {
			return nil, err
		}
		fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
		for i := 0; i+1 < len(fields); {
			status := fields[i]
			if strings.HasPrefix(status, "R") || strings.HasPrefix(status, "C") {
				if i+2 >= len(fields) {
					break
				}
				files = append(files, names{fields[i+1], fields[i+2]})
				i += 3
				continue
			}
			files = append(files, names{fields[i+1], fields[i+1]})
			i += 2
		}
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, err
		}
		dir, err := filepath.EvalSymlinks(filepath.Dir(abs))
		if err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(realRoot, filepath.Join(dir, filepath.Base(abs)))
		if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
			return nil, fmt.Errorf("%s is outside the repository %s", p, root)
		}
		rel = filepath.ToSlash(rel)
		files = append(files, names{rel, rel})
	}
	var pairs []pair
	for _, f := range files {
		base, err := atRev(root, rev, f.base)
		if err != nil {
			return nil, err
		}
		head, err := inTree(root, f.head)
		if err != nil {
			return nil, err
		}
		pairs = append(pairs, pair{shown: f.head, base: base, head: head})
	}
	return pairs, nil
}

// atRev is file and the other Go files of its directory as rev holds them.
func atRev(root, rev, file string) (revision, error) {
	dir := path.Dir(file)
	listed, err := git(root, "ls-tree", "--name-only", rev, "--", dir+"/")
	if err != nil {
		return revision{}, err
	}
	var want []string
	for name := range strings.SplitSeq(strings.TrimSpace(string(listed)), "\n") {
		if strings.HasSuffix(name, ".go") {
			want = append(want, name)
		}
	}
	blobs, err := catFiles(root, rev, want)
	if err != nil {
		return revision{}, err
	}
	r := revision{siblings: map[string][]byte{}}
	for name, src := range blobs {
		if name == file {
			r.src, r.held = src, true
		} else {
			r.siblings[name] = src
		}
	}
	return r, nil
}

// inTree is file and the other Go files of its directory in the working tree; a file the tree
// no longer holds is none.
func inTree(root, file string) (revision, error) {
	r := revision{siblings: map[string][]byte{}}
	src, err := os.ReadFile(filepath.Join(root, file))
	switch {
	case err == nil:
		r.src, r.held = src, true
	case errors.Is(err, os.ErrNotExist):
		return r, nil
	default:
		return r, err
	}
	dir := path.Dir(file)
	entries, err := os.ReadDir(filepath.Join(root, dir))
	if err != nil {
		return r, err
	}
	for _, entry := range entries {
		name := path.Join(dir, entry.Name())
		if entry.Type().IsRegular() && strings.HasSuffix(name, ".go") && name != file {
			if src, err := os.ReadFile(filepath.Join(root, name)); err == nil {
				r.siblings[name] = src
			}
		}
	}
	return r, nil
}

// catFiles reads each of names at rev in one git cat-file --batch.
func catFiles(root, rev string, names []string) (map[string][]byte, error) {
	out := map[string][]byte{}
	if len(names) == 0 {
		return out, nil
	}
	var in bytes.Buffer
	for _, name := range names {
		fmt.Fprintf(&in, "%s:%s\n", rev, name)
	}
	cmd := exec.Command("git", "-C", root, "cat-file", "--batch")
	cmd.Stdin = &in
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git cat-file --batch at %s: %v: %s", rev, err, strings.TrimSpace(stderr.String()))
	}
	reader := bufio.NewReader(bytes.NewReader(raw))
	for _, name := range names {
		header, err := reader.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("git cat-file --batch at %s: no answer for %s", rev, name)
		}
		fields := strings.Fields(header)
		if len(fields) != 3 || fields[1] != "blob" {
			continue
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil {
			return nil, fmt.Errorf("git cat-file --batch at %s: %q for %s", rev, header, name)
		}
		blob := make([]byte, size+1)
		if _, err := io.ReadFull(reader, blob); err != nil {
			return nil, fmt.Errorf("git cat-file --batch at %s: %s cut short: %v", rev, name, err)
		}
		out[name] = blob[:size]
	}
	return out, nil
}

func git(dir string, args ...string) ([]byte, error) {
	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}
	cmd := exec.Command("git", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
