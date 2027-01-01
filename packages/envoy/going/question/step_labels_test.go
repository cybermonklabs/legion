package question

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// stepLabelSources are the packages, and the one file of the API server, whose code sends the
// label of a step of a run.
var stepLabelSources = []string{".", "../../internal/dispatch/goingagent", "../../internal/dispatch/changeplan",
	"../../internal/dispatch/api/core/going_new_issue.go"}

// stepLabelFields are the fields that carry a step's label into a frame, by the name of their type.
var stepLabelFields = map[string]string{"StepData": "Label", "heldRead": "label", "pageList": "label"}

// coveredLabels are the functions whose labels open with a word this walk cannot read from the
// code, each with the test that reads it.
var coveredLabels = map[string]string{
	"catalogueLabel": "the catalogue's label opens with the past of one of labelVerbs, or with Read (TestTheCatalogueLabelsOpenWithAStepVerb)",
	"RunningLabel":   "the running form of a label that the walk reads where the label is made",
	"endedLabel":     "the label a plan's read ends with, which a closure answers (changeplan's TestEachReadOfAPlanStartsBeforeItEnds)",
}

func TestEveryStepLabelTheCodeCanSendHasARunningForm(t *testing.T) {
	t.Parallel()
	walk := newLabelWalk(t, stepLabelSources)
	heads, dynamic := walk.heads()
	if len(heads) < 40 {
		t.Fatalf("the walk found %d labels of steps in %v, want at least 40, so it cannot see what it checks: %v", len(heads), stepLabelSources, heads)
	}
	for _, where := range dynamic {
		t.Errorf("a step label opens with words the walk cannot read: %s", where)
	}
	for _, head := range heads {
		if strings.HasPrefix(head.words, "Left out:") {
			continue
		}
		running, known := RunningLabel(head.words)
		if !known {
			t.Errorf("%s sends the label %q, whose first word has no running form", head.at, head.words)
			continue
		}
		if running == head.words {
			t.Errorf("%s sends the label %q, which reads the same while it runs", head.at, head.words)
		}
	}
	for _, want := range []string{"Read ", "Searched Dispatch for", "Counted ", "Checked ", "Wrote ", "Routed "} {
		if !slices.ContainsFunc(heads, func(head labelHead) bool { return strings.HasPrefix(head.words, want) }) {
			t.Errorf("control: the walk found no label that opens with %q, so it misses a place that sends one", want)
		}
	}
}

func TestTheCatalogueLabelsOpenWithAStepVerb(t *testing.T) {
	t.Parallel()
	for _, verb := range labelVerbs {
		said := strings.ToUpper(verb[:1]) + verb[1:] + " the issues of a project"
		label := catalogueLabel(said)
		if _, known := RunningLabel(label); !known {
			t.Errorf("an operation that says %q is labelled %q, which has no running form", said, label)
		}
	}
	for _, said := range []string{"Reads the stagings of one day", "Gets the issue"} {
		if label := catalogueLabel(said); !strings.HasPrefix(label, "Read ") {
			t.Errorf("an operation that says %q is labelled %q, want it read", said, label)
		}
	}
}

func TestAStepRunsInThePresentAndEndsInThePast(t *testing.T) {
	t.Parallel()
	for label, running := range map[string]string{
		"Read DEMO-15":                "Reading DEMO-15",
		"Searched Dispatch for “x”":   "Searching Dispatch for “x”",
		"Counted the issues of DEMO":  "Counting the issues of DEMO",
		"Listed an issue's comments":  "Listing an issue's comments",
		"Searched the web for “tide”": "Searching the web for “tide”",
	} {
		started := StartedStep(label, 2, 1)
		if started != (StepData{Label: running, Step: 2, Call: 1, State: StepRunning}) {
			t.Errorf("the read %q starts as %+v, want %q running", label, started, running)
		}
		if ended := EndedStep(label, 2, 1, Read{Status: 200}); ended.Label != label || ended.State != StepDone {
			t.Errorf("the read %q ends as %+v, want its own label done", label, ended)
		}
	}
	if ended := EndedStep("Read DEMO-15", 2, 1, Read{Unread: "Dispatch refused it"}); ended.Failed != "Could not read DEMO-15: Dispatch refused it" {
		t.Errorf("a read that did not answer ends with %q", ended.Failed)
	}
}

type labelHead struct{ at, words string }

type labelFunc struct {
	decl *ast.FuncDecl
	pkg  string
}

// labelWalk reads the Go files of stepLabelSources. It knows a function by its package, its name
// and its number of parameters, as pkg.name/count; a call takes the function of its own package,
// or, where its package has none, that of any package.
type labelWalk struct {
	t        *testing.T
	visiting map[string]bool
	funcs    map[string][]labelFunc
	sinks    map[string]map[int]bool
	values   map[string][]ast.Expr
	fset     *token.FileSet
	files    []*ast.File
	pkgs     map[*ast.File]string
}

func newLabelWalk(t *testing.T, sources []string) *labelWalk {
	t.Helper()
	w := &labelWalk{t: t, visiting: map[string]bool{}, funcs: map[string][]labelFunc{}, sinks: map[string]map[int]bool{}, values: map[string][]ast.Expr{},
		fset: token.NewFileSet(), pkgs: map[*ast.File]string{}}
	for _, source := range sources {
		paths := []string{source}
		if !strings.HasSuffix(source, ".go") {
			entries, err := os.ReadDir(source)
			if err != nil {
				t.Fatalf("read the sources in %s: %v", source, err)
			}
			paths = nil
			for _, entry := range entries {
				if name := entry.Name(); strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
					paths = append(paths, filepath.Join(source, name))
				}
			}
		}
		if len(paths) == 0 {
			t.Fatalf("no Go source in %s, so the walk reads nothing there", source)
		}
		for _, path := range paths {
			file, err := parser.ParseFile(w.fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("parse %s: %v", path, err)
			}
			w.files = append(w.files, file)
			w.pkgs[file] = filepath.Dir(path)
		}
	}
	for _, file := range w.files {
		pkg := w.pkgs[file]
		for _, decl := range file.Decls {
			group, isGroup := decl.(*ast.GenDecl)
			if !isGroup || group.Tok != token.CONST && group.Tok != token.VAR {
				continue
			}
			for _, spec := range group.Specs {
				value := spec.(*ast.ValueSpec)
				for at, name := range value.Names {
					if at < len(value.Values) {
						w.values[pkg+"."+name.Name] = append(w.values[pkg+"."+name.Name], value.Values[at])
					}
				}
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.FuncDecl:
				key := funcKey(pkg, node.Name.Name, paramCount(node.Type))
				w.funcs[key] = append(w.funcs[key], labelFunc{decl: node, pkg: pkg})
			case *ast.InterfaceType:
				for _, method := range node.Methods.List {
					kind, isFunc := method.Type.(*ast.FuncType)
					if !isFunc || len(method.Names) == 0 {
						continue
					}
					for at, name := range paramNames(kind) {
						if name == "label" || name == "labels" {
							w.sink(funcKey(pkg, method.Names[0].Name, paramCount(kind)), at)
						}
					}
				}
			}
			return true
		})
	}
	for w.spread() {
	}
	return w
}

func funcKey(pkg, name string, params int) string { return fmt.Sprintf("%s.%s/%d", pkg, name, params) }

// callees answers the keys of the functions that a call in pkg of name with params arguments may
// reach: the one of pkg, or where pkg has none, those of every package.
func (w *labelWalk) callees(pkg, name string, params int) []string {
	own := funcKey(pkg, name, params)
	if _, known := w.funcs[own]; known {
		return []string{own}
	}
	if _, known := w.sinks[own]; known {
		return []string{own}
	}
	var keys []string
	suffix := fmt.Sprintf(".%s/%d", name, params)
	for key := range w.funcs {
		if strings.HasSuffix(key, suffix) {
			keys = append(keys, key)
		}
	}
	for key := range w.sinks {
		if strings.HasSuffix(key, suffix) && !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

func paramNames(kind *ast.FuncType) []string {
	var names []string
	for _, field := range kind.Params.List {
		if len(field.Names) == 0 {
			names = append(names, "")
		}
		for _, name := range field.Names {
			names = append(names, name.Name)
		}
	}
	return names
}

func paramCount(kind *ast.FuncType) int { return len(paramNames(kind)) }

func calleeName(call *ast.CallExpr) string {
	fun := call.Fun
	for {
		switch inner := fun.(type) {
		case *ast.IndexExpr:
			fun = inner.X
			continue
		case *ast.IndexListExpr:
			fun = inner.X
			continue
		case *ast.ParenExpr:
			fun = inner.X
			continue
		}
		break
	}
	switch fun := fun.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		return fun.Sel.Name
	}
	return ""
}

func (w *labelWalk) sink(key string, at int) bool {
	if w.sinks[key] == nil {
		w.sinks[key] = map[int]bool{}
	}
	if w.sinks[key][at] {
		return false
	}
	w.sinks[key][at] = true
	return true
}

func typeName(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.Ident:
		return expr.Name
	case *ast.SelectorExpr:
		return expr.Sel.Name
	case *ast.IndexExpr:
		return typeName(expr.X)
	case *ast.IndexListExpr:
		return typeName(expr.X)
	}
	return ""
}

// sent calls each with every expression in body that a step's label is sent as.
func (w *labelWalk) sent(pkg string, body ast.Node, each func(ast.Expr)) {
	ast.Inspect(body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CallExpr:
			seen := map[int]bool{}
			for _, key := range w.callees(pkg, calleeName(node), len(node.Args)) {
				for at := range w.sinks[key] {
					if !seen[at] {
						seen[at] = true
						each(node.Args[at])
					}
				}
			}
		case *ast.CompositeLit:
			field, isStep := stepLabelFields[typeName(node.Type)]
			_, isMap := node.Type.(*ast.MapType)
			for _, element := range node.Elts {
				pair, isPair := element.(*ast.KeyValueExpr)
				if !isPair {
					continue
				}
				key, isIdent := pair.Key.(*ast.Ident)
				literal, isLiteral := pair.Key.(*ast.BasicLit)
				if isStep && isIdent && key.Name == field || isMap && isLiteral && literal.Value == `"label"` {
					each(pair.Value)
				}
			}
		}
		return true
	})
}

// spread makes a sink of each function that hands a parameter of its own to a sink, and says
// whether it made one.
func (w *labelWalk) spread() bool {
	grew := false
	for key, funcs := range w.funcs {
		for _, f := range funcs {
			if f.decl.Body == nil {
				continue
			}
			params := paramNames(f.decl.Type)
			w.sent(f.pkg, f.decl.Body, func(expr ast.Expr) {
				for _, root := range w.roots(f.decl, expr, 0) {
					if at := slices.Index(params, root); at >= 0 && w.sink(key, at) {
						grew = true
					}
				}
			})
		}
	}
	return grew
}

// roots answers the names that expr takes its first words from, following the assignments in decl.
func (w *labelWalk) roots(decl *ast.FuncDecl, expr ast.Expr, depth int) []string {
	if depth > 8 {
		return nil
	}
	switch expr := expr.(type) {
	case *ast.ParenExpr:
		return w.roots(decl, expr.X, depth+1)
	case *ast.BinaryExpr:
		return w.roots(decl, expr.X, depth+1)
	case *ast.IndexExpr:
		return w.roots(decl, expr.X, depth+1)
	case *ast.CompositeLit:
		var names []string
		for _, element := range expr.Elts {
			names = append(names, w.roots(decl, element, depth+1)...)
		}
		return names
	case *ast.SliceExpr:
		return w.roots(decl, expr.X, depth+1)
	case *ast.CallExpr:
		var names []string
		switch name := calleeName(expr); {
		case (name == "Sprintf" || name == "string") && len(expr.Args) > 0:
			return w.roots(decl, expr.Args[0], depth+1)
		case name == "append":
			for _, arg := range expr.Args {
				names = append(names, w.roots(decl, arg, depth+1)...)
			}
		}
		return names
	case *ast.Ident:
		names := []string{expr.Name}
		for _, value := range assigned(decl, expr.Name) {
			names = append(names, w.roots(decl, value.expr, depth+1)...)
		}
		return names
	}
	return nil
}

// valueAt is a value a local name is given: an expression, and which result of it where the
// expression is a call that answers several.
type valueAt struct {
	expr   ast.Expr
	result int
}

// assigned answers the values that decl gives the local name, in a definition or an assignment;
// an addition to it keeps its first words.
func assigned(decl *ast.FuncDecl, name string) []valueAt {
	var values []valueAt
	ast.Inspect(decl.Body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.AssignStmt:
			if node.Tok != token.DEFINE && node.Tok != token.ASSIGN {
				return true
			}
			for at, target := range node.Lhs {
				ident, isIdent := target.(*ast.Ident)
				switch {
				case !isIdent || ident.Name != name:
				case len(node.Rhs) == len(node.Lhs):
					values = append(values, valueAt{expr: node.Rhs[at]})
				case len(node.Rhs) == 1:
					values = append(values, valueAt{expr: node.Rhs[0], result: at})
				}
			}
		case *ast.ValueSpec:
			for at, ident := range node.Names {
				if ident.Name == name && at < len(node.Values) {
					values = append(values, valueAt{expr: node.Values[at]})
				}
			}
		}
		return true
	})
	return values
}

// heads answers the first words of every label that a sink is sent, and where the walk could not
// read the first words of one.
func (w *labelWalk) heads() ([]labelHead, []string) {
	var heads []labelHead
	var dynamic []string
	for _, funcs := range w.funcs {
		for _, f := range funcs {
			if f.decl.Body == nil {
				continue
			}
			params := paramNames(f.decl.Type)
			w.sent(f.pkg, f.decl.Body, func(expr ast.Expr) {
				at := w.fset.Position(expr.Pos()).String()
				for _, words := range w.words(f, params, valueAt{expr: expr}, nil, 0) {
					switch {
					case words == "":
					case strings.HasPrefix(words, "\x00"):
						if _, covered := coveredLabels[strings.TrimPrefix(words, "\x00")]; !covered {
							dynamic = append(dynamic, at+" ("+strings.TrimPrefix(words, "\x00")+")")
						}
					default:
						heads = append(heads, labelHead{at: at, words: words})
					}
				}
			})
		}
	}
	slices.SortFunc(heads, func(a, b labelHead) int { return strings.Compare(a.at, b.at) })
	return heads, dynamic
}

// words answers the first words expr can open with: a string it starts with, "" where its words
// come from a parameter that the callers' own labels cover, or NUL and a name where the walk
// cannot read them. bound gives the words of the parameters of decl where a call binds them.
func (w *labelWalk) words(f labelFunc, params []string, value valueAt, bound map[string][]string, depth int) []string {
	at := func(expr ast.Expr) valueAt { return valueAt{expr: expr} }
	expr, decl := value.expr, f.decl
	if depth > 12 {
		return []string{"\x00too deep in " + decl.Name.Name}
	}
	switch expr := expr.(type) {
	case *ast.BasicLit:
		if expr.Kind != token.STRING {
			return []string{"\x00a literal that is no string"}
		}
		text, err := strconv.Unquote(expr.Value)
		if err != nil {
			return []string{"\x00" + expr.Value}
		}
		return []string{text}
	case *ast.ParenExpr:
		return w.words(f, params, at(expr.X), bound, depth+1)
	case *ast.BinaryExpr:
		return w.words(f, params, at(expr.X), bound, depth+1)
	case *ast.CompositeLit:
		var all []string
		for _, element := range expr.Elts {
			all = append(all, w.words(f, params, at(element), bound, depth+1)...)
		}
		return all
	case *ast.IndexExpr:
		return w.words(f, params, at(expr.X), bound, depth+1)
	case *ast.SliceExpr:
		return w.words(f, params, at(expr.X), bound, depth+1)
	case *ast.SelectorExpr:
		if expr.Sel.Name == "label" || expr.Sel.Name == "Label" {
			return []string{""}
		}
	case *ast.Ident:
		if words, isBound := bound[expr.Name]; isBound {
			return words
		}
		name := fmt.Sprintf("%p.%s", decl, expr.Name)
		if w.visiting[name] {
			return nil
		}
		w.visiting[name] = true
		defer delete(w.visiting, name)
		values := assigned(decl, expr.Name)
		if slices.Contains(params, expr.Name) && len(values) == 0 {
			return []string{""}
		}
		if len(values) == 0 {
			for _, global := range w.values[f.pkg+"."+expr.Name] {
				values = append(values, valueAt{expr: global})
			}
		}
		var all []string
		for _, value := range values {
			all = append(all, w.words(f, params, value, bound, depth+1)...)
		}
		if len(all) == 0 {
			return []string{"\x00" + expr.Name + " in " + decl.Name.Name}
		}
		return all
	case *ast.CallExpr:
		name := calleeName(expr)
		if name == "Sprintf" && len(expr.Args) > 0 {
			first := w.words(f, params, at(expr.Args[0]), bound, depth+1)
			if len(first) == 1 && strings.HasPrefix(first[0], "%s") && len(expr.Args) > 1 {
				return w.words(f, params, at(expr.Args[1]), bound, depth+1)
			}
			return first
		}
		if (name == "string" || name == "") && len(expr.Args) == 1 {
			return w.words(f, params, at(expr.Args[0]), bound, depth+1)
		}
		if name == "append" {
			var all []string
			for _, arg := range expr.Args {
				all = append(all, w.words(f, params, at(arg), bound, depth+1)...)
			}
			return all
		}
		if _, covered := coveredLabels[name]; covered {
			return []string{"\x00" + name}
		}
		var all []string
		var callees []labelFunc
		for _, key := range w.callees(f.pkg, name, len(expr.Args)) {
			callees = append(callees, w.funcs[key]...)
		}
		for _, callee := range callees {
			if callee.decl.Body == nil || callee.decl.Type.Results == nil || w.visiting[fmt.Sprintf("%p", callee.decl)] {
				continue
			}
			w.visiting[fmt.Sprintf("%p", callee.decl)] = true
			calleeParams := paramNames(callee.decl.Type)
			binds := map[string][]string{}
			for at, param := range calleeParams {
				if at < len(expr.Args) {
					binds[param] = w.words(f, params, valueAt{expr: expr.Args[at]}, bound, depth+1)
				}
			}
			ast.Inspect(callee.decl.Body, func(node ast.Node) bool {
				if _, isFunc := node.(*ast.FuncLit); isFunc {
					return false
				}
				if ret, isReturn := node.(*ast.ReturnStmt); isReturn && value.result < len(ret.Results) {
					all = append(all, w.words(callee, calleeParams, valueAt{expr: ret.Results[value.result]}, binds, depth+1)...)
				}
				return true
			})
			delete(w.visiting, fmt.Sprintf("%p", callee.decl))
		}
		if len(all) != 0 {
			return all
		}
		return []string{"\x00a call of " + name + " in " + decl.Name.Name}
	}
	return []string{"\x00" + fmt.Sprintf("%T", expr) + " in " + decl.Name.Name}
}
