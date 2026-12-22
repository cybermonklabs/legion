package textcheck

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// testwaitPath is the import path of the daemon's testwait, and daemonModule the prefix of every
// package of the module whose constants a span may name.
const (
	testwaitPath = "github.com/sjawhar/legion/daemon/internal/testwait"
	daemonModule = "github.com/sjawhar/legion/daemon/"
)

// backstopMarker begins the comment, on the line before a testwait.Bounded call, that says the call
// keeps the test binary's deadline only behind a wait the span bounds, whose end ends the call's
// wait: the marker names that wait.
const backstopMarker = "// deadline backstop behind "

// boundedSite is one testwait.Bounded call of a table below: its file under packages/daemon, the
// function it is in, the span it is given as written where the span is no constant, and why.
type boundedSite struct {
	file, function, span, why string
}

// keptDeadlineBounds are the testwait.Bounded calls whose constant span outlasts every test's
// timeout on purpose: none is a wait a test's verdict waits on.
var keptDeadlineBounds = []boundedSite{
	{file: "cmd/legion/gh_proxy_fixture_test.go", function: "startCaptureProxy",
		why: "a test server's ReadHeaderTimeout, which is no wait of a test"},
	{file: "cmd/legion/main_test.go", function: "healthzOn",
		why: "a test server's ReadHeaderTimeout, which is no wait of a test"},
	{file: "internal/claudebridge/bridge_test.go", function: "gateWait",
		why: "the fake Claude Code's gate, taken once as the rig starts, which must outlast every later wait of the rig"},
}

// unconstantSpans are the testwait.Bounded calls whose span is no constant, with what ends it
// before the test binary's deadline.
var unconstantSpans = []boundedSite{
	{file: "internal/daemon/claim_index_build_test.go", function: "claimBuildRig.ready",
		span: "max(time.Until(began.Add(30 * time.Second)), 0)",
		why:  "what is left of 30 s from the moment its caller began"},
	{file: "internal/daemon/delivery_rank_live_test.go", function: "rankProject.waitWithin",
		span: "bound",
		why:  "its callers' constant bounds, 75 s at the most"},
	{file: "internal/daemon/gateway_class_booted_test.go", function: "TestTheGatewayClassFollowsEachPriorityChangeBooted",
		span: "time.Until(bound)",
		why:  "what is left of markRestartBound, two minutes, from the restart's first /readyz 200"},
}

// No testwait.Bounded call of the daemon's Go code waits until the test binary's deadline alone: a
// constant span longer than the longest timeout the tree gives a test (.bazelrc's --test_timeout)
// is such a wait, so one wait that hangs would spend the whole -timeout of the tests beside it.
// Each such call fails unless the line before it carries backstopMarker, naming the span-bounded
// wait whose end ends it, or it is one of keptDeadlineBounds by file and function. A span that is
// no constant must be one of unconstantSpans by file, function and expression. The census reads
// every Go file under packages/daemon that imports testwait, test-support files that are not
// _test.go among them, and fails when it reads none, or when an entry of a table names no call it
// would fail.
func TestNoTestwaitBoundedWaitEndsOnlyAtTheDeadline(t *testing.T) {
	t.Parallel()
	longest := longestTestTimeout(t, filepath.Join("..", "..", "..", "..", ".bazelrc"))
	root := filepath.Join("..", "..")
	census := newSpanCensus(root)
	read := 0
	kept := map[boundedSite]bool{}
	unconstant := map[boundedSite]bool{}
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
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		imported, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		name, imports := testwaitName(imported)
		if !imports {
			return nil
		}
		file, err := census.file(path)
		if err != nil {
			return err
		}
		read++
		relative := filepath.ToSlash(relativePath(root, path))
		for _, call := range boundedCalls(file.syntax, name) {
			line := census.fileSet.Position(call.expr.Pos()).Line
			at := fmt.Sprintf("%s:%d (%s)", relative, line, call.function)
			span, isConstant := census.value(file, call.scope, call.expr.Args[1], 0)
			if !isConstant {
				site := boundedSite{file: relative, function: call.function, span: types.ExprString(call.expr.Args[1])}
				if listed(unconstantSpans, site) {
					unconstant[site] = true
					continue
				}
				t.Errorf("%s: testwait.Bounded's span %s is no constant and unconstantSpans does not list it: list it there with what ends it before the deadline", at, site.span)
				continue
			}
			if span <= longest {
				continue
			}
			if marker, ok := strings.CutPrefix(strings.TrimSpace(file.line(line-1)), backstopMarker); ok && strings.TrimSpace(marker) != "" {
				continue
			}
			site := boundedSite{file: relative, function: call.function}
			if listed(keptDeadlineBounds, site) {
				kept[site] = true
				continue
			}
			t.Errorf("%s: testwait.Bounded's span %s outlasts the longest test timeout %s, so the wait ends only at the test binary's deadline: bound it by testwait's span, or put %q and the span-bounded wait whose end ends it on the line before", at, span, longest, backstopMarker)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read the daemon's Go files: %v", err)
	}
	if read == 0 {
		t.Fatalf("read no Go file under %s that imports %s, so it cannot say no wait ends only at the deadline", root, testwaitPath)
	}
	for _, site := range keptDeadlineBounds {
		if !kept[boundedSite{file: site.file, function: site.function}] {
			t.Errorf("keptDeadlineBounds names %s (%s), where no testwait.Bounded call outlasts the longest test timeout: remove it", site.file, site.function)
		}
	}
	for _, site := range unconstantSpans {
		if !unconstant[boundedSite{file: site.file, function: site.function, span: site.span}] {
			t.Errorf("unconstantSpans names %s (%s) with span %s, which no testwait.Bounded call there has: remove it", site.file, site.function, site.span)
		}
	}
}

// listed reports whether table holds site by its file, function and span.
func listed(table []boundedSite, site boundedSite) bool {
	return slices.ContainsFunc(table, func(entry boundedSite) bool {
		return entry.file == site.file && entry.function == site.function && entry.span == site.span
	})
}

// longestTestTimeout is the longest of the timeouts that path's --test_timeout lines give a test.
func longestTestTimeout(t *testing.T, path string) time.Duration {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the test timeouts the tree gives: %v", err)
	}
	var longest time.Duration
	scanner := bufio.NewScanner(strings.NewReader(string(body)))
	for scanner.Scan() {
		for _, field := range strings.Fields(scanner.Text()) {
			values, ok := strings.CutPrefix(field, "--test_timeout=")
			if !ok {
				continue
			}
			for _, value := range strings.Split(values, ",") {
				seconds, err := strconv.Atoi(value)
				if err != nil {
					t.Fatalf("%s: --test_timeout=%s holds %q, not a number of seconds", path, values, value)
				}
				longest = max(longest, time.Duration(seconds)*time.Second)
			}
		}
	}
	if longest == 0 {
		t.Fatalf("%s gives no --test_timeout, so no span can be read against the longest test timeout", path)
	}
	return longest
}

// testwaitName is the name file calls testwait's functions by: "testwait", the import's own name,
// or "." for a dot import; and false where file does not import it.
func testwaitName(file *ast.File) (string, bool) {
	for _, spec := range file.Imports {
		if path, _ := strconv.Unquote(spec.Path.Value); path != testwaitPath {
			continue
		}
		if spec.Name != nil {
			return spec.Name.Name, spec.Name.Name != "_"
		}
		return "testwait", true
	}
	return "", false
}

// boundedCall is one call of testwait.Bounded: the call, the function declaration it is in (nil
// outside one), and that function's name as the tables name it.
type boundedCall struct {
	expr     *ast.CallExpr
	scope    *ast.FuncDecl
	function string
}

// boundedCalls are file's calls of testwait.Bounded, which file calls by name.
func boundedCalls(file *ast.File, name string) []boundedCall {
	var calls []boundedCall
	for _, decl := range file.Decls {
		declared, _ := decl.(*ast.FuncDecl)
		ast.Inspect(decl, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) != 3 || !callsBounded(call.Fun, name) {
				return true
			}
			calls = append(calls, boundedCall{expr: call, scope: declared, function: functionName(declared)})
			return true
		})
	}
	return calls
}

// callsBounded reports whether fun is testwait.Bounded where testwait's functions are called by
// name.
func callsBounded(fun ast.Expr, name string) bool {
	if name == "." {
		ident, ok := fun.(*ast.Ident)
		return ok && ident.Name == "Bounded"
	}
	selector, ok := fun.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "Bounded" {
		return false
	}
	pkg, ok := selector.X.(*ast.Ident)
	return ok && pkg.Name == name
}

// functionName is declared's name, a method's as Receiver.method; "" outside a function.
func functionName(declared *ast.FuncDecl) string {
	if declared == nil {
		return ""
	}
	if declared.Recv == nil || len(declared.Recv.List) == 0 {
		return declared.Name.Name
	}
	receiver := declared.Recv.List[0].Type
	if star, ok := receiver.(*ast.StarExpr); ok {
		receiver = star.X
	}
	switch generic := receiver.(type) {
	case *ast.IndexExpr:
		receiver = generic.X
	case *ast.IndexListExpr:
		receiver = generic.X
	}
	return types.ExprString(receiver) + "." + declared.Name.Name
}

// spanCensus parses the daemon's Go files once each and reads constant spans through them.
type spanCensus struct {
	root     string
	fileSet  *token.FileSet
	files    map[string]*censusFile
	packages map[string]map[string][]constantDecl
}

// censusFile is one parsed Go file and its lines.
type censusFile struct {
	path   string
	syntax *ast.File
	lines  []string
}

// line is the text of the file's line number n, "" past either end.
func (f *censusFile) line(n int) string {
	if n < 1 || n > len(f.lines) {
		return ""
	}
	return f.lines[n-1]
}

// constantDecl is one declaration of a package-level name: its value where it is a constant with
// one, and the file it is in, whose imports its value names.
type constantDecl struct {
	value ast.Expr
	file  *censusFile
}

func newSpanCensus(root string) *spanCensus {
	return &spanCensus{root: root, fileSet: token.NewFileSet(), files: map[string]*censusFile{}, packages: map[string]map[string][]constantDecl{}}
}

// file is path parsed, once.
func (c *spanCensus) file(path string) (*censusFile, error) {
	if parsed, ok := c.files[path]; ok {
		return parsed, nil
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	syntax, err := parser.ParseFile(c.fileSet, path, body, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	parsed := &censusFile{path: path, syntax: syntax, lines: strings.Split(string(body), "\n")}
	c.files[path] = parsed
	return parsed, nil
}

// declarations are the package-level declarations, by name, of the package that the files of dir
// named pkg make up. A name that is no constant, or a constant whose value is implicit (iota's
// repeats), has a declaration with no value.
func (c *spanCensus) declarations(dir, pkg string) map[string][]constantDecl {
	key := dir + "\x00" + pkg
	if declared, ok := c.packages[key]; ok {
		return declared
	}
	declared := map[string][]constantDecl{}
	c.packages[key] = declared
	paths, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	for _, path := range paths {
		file, err := c.file(path)
		if err != nil || file.syntax.Name.Name != pkg {
			continue
		}
		for _, decl := range file.syntax.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Recv == nil {
					declared[decl.Name.Name] = append(declared[decl.Name.Name], constantDecl{file: file})
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					switch spec := spec.(type) {
					case *ast.ValueSpec:
						for i, name := range spec.Names {
							entry := constantDecl{file: file}
							if decl.Tok == token.CONST && len(spec.Values) == len(spec.Names) {
								entry.value = spec.Values[i]
							}
							declared[name.Name] = append(declared[name.Name], entry)
						}
					case *ast.TypeSpec:
						declared[spec.Name.Name] = append(declared[spec.Name.Name], constantDecl{file: file})
					}
				}
			}
		}
	}
	return declared
}

// timeUnits are the time package's constants a span names.
var timeUnits = map[string]time.Duration{
	"Nanosecond": time.Nanosecond, "Microsecond": time.Microsecond, "Millisecond": time.Millisecond,
	"Second": time.Second, "Minute": time.Minute, "Hour": time.Hour,
}

// value is expr's value as a span in file, inside scope (nil at package level), and false where
// expr is no constant this census can read. A name is read from its declaration: one in scope's
// function, else the package's; a name declared more than once, or as anything but a constant,
// is no constant here.
func (c *spanCensus) value(file *censusFile, scope *ast.FuncDecl, expr ast.Expr, depth int) (time.Duration, bool) {
	read, ok := c.constant(file, scope, expr, depth)
	if !ok {
		return 0, false
	}
	nanoseconds, exact := constant.Int64Val(constant.ToInt(read))
	return time.Duration(nanoseconds), exact
}

// constant is expr's constant value in file, inside scope; see value.
func (c *spanCensus) constant(file *censusFile, scope *ast.FuncDecl, expr ast.Expr, depth int) (constant.Value, bool) {
	if depth > 32 {
		return nil, false
	}
	switch expr := expr.(type) {
	case *ast.BasicLit:
		read := constant.MakeFromLiteral(expr.Value, expr.Kind, 0)
		return read, read.Kind() == constant.Int || read.Kind() == constant.Float
	case *ast.ParenExpr:
		return c.constant(file, scope, expr.X, depth+1)
	case *ast.UnaryExpr:
		x, ok := c.constant(file, scope, expr.X, depth+1)
		if !ok || (expr.Op != token.ADD && expr.Op != token.SUB) {
			return nil, false
		}
		return constant.UnaryOp(expr.Op, x, 0), true
	case *ast.BinaryExpr:
		x, ok := c.constant(file, scope, expr.X, depth+1)
		if !ok {
			return nil, false
		}
		y, ok := c.constant(file, scope, expr.Y, depth+1)
		if !ok {
			return nil, false
		}
		switch expr.Op {
		case token.ADD, token.SUB, token.MUL, token.REM:
			return constant.BinaryOp(x, expr.Op, y), true
		case token.QUO:
			if constant.Sign(y) == 0 {
				return nil, false
			}
			if x.Kind() == constant.Int && y.Kind() == constant.Int {
				return constant.BinaryOp(x, token.QUO_ASSIGN, y), true
			}
			return constant.BinaryOp(x, token.QUO, y), true
		case token.SHL, token.SHR:
			shift, exact := constant.Uint64Val(constant.ToInt(y))
			if !exact || shift > 512 {
				return nil, false
			}
			return constant.Shift(x, expr.Op, uint(shift)), true
		}
		return nil, false
	case *ast.CallExpr:
		return c.call(file, scope, expr, depth)
	case *ast.SelectorExpr:
		return c.selected(file, expr, depth)
	case *ast.Ident:
		return c.named(file, scope, expr.Name, depth)
	}
	return nil, false
}

// call is the value of a conversion to a number or a duration, or of min or max, of constants.
func (c *spanCensus) call(file *censusFile, scope *ast.FuncDecl, call *ast.CallExpr, depth int) (constant.Value, bool) {
	var callee string
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		if declaredIn(scope, fun.Name) || len(c.packageDeclarations(file)[fun.Name]) != 0 {
			return nil, false
		}
		callee = fun.Name
	case *ast.SelectorExpr:
		if pkg, ok := fun.X.(*ast.Ident); !ok || importPath(file.syntax, pkg.Name) != "time" || fun.Sel.Name != "Duration" {
			return nil, false
		}
		callee = "time.Duration"
	default:
		return nil, false
	}
	args := make([]constant.Value, len(call.Args))
	for i, arg := range call.Args {
		read, ok := c.constant(file, scope, arg, depth+1)
		if !ok {
			return nil, false
		}
		args[i] = read
	}
	switch callee {
	case "time.Duration", "int", "int64", "uint64", "float64":
		if len(args) != 1 {
			return nil, false
		}
		return args[0], true
	case "min", "max":
		if len(args) == 0 {
			return nil, false
		}
		chosen := args[0]
		for _, arg := range args[1:] {
			if (callee == "min" && constant.Compare(arg, token.LSS, chosen)) || (callee == "max" && constant.Compare(arg, token.GTR, chosen)) {
				chosen = arg
			}
		}
		return chosen, true
	}
	return nil, false
}

// selected is the value of a constant another package declares: the time package's units, or a
// constant of a package of the daemon's module.
func (c *spanCensus) selected(file *censusFile, selector *ast.SelectorExpr, depth int) (constant.Value, bool) {
	pkg, ok := selector.X.(*ast.Ident)
	if !ok {
		return nil, false
	}
	path := importPath(file.syntax, pkg.Name)
	if path == "time" {
		unit, ok := timeUnits[selector.Sel.Name]
		return constant.MakeInt64(int64(unit)), ok
	}
	relative, ok := strings.CutPrefix(path, daemonModule)
	if !ok {
		return nil, false
	}
	dir := filepath.Join(c.root, filepath.FromSlash(relative))
	return c.declared(c.declarations(dir, filepath.Base(relative)), selector.Sel.Name, depth)
}

// named is the value of the constant name in file, inside scope.
func (c *spanCensus) named(file *censusFile, scope *ast.FuncDecl, name string, depth int) (constant.Value, bool) {
	if local, ok := localDeclaration(scope, name); ok {
		if local == nil {
			return nil, false
		}
		return c.constant(file, scope, local, depth+1)
	}
	return c.declared(c.packageDeclarations(file), name, depth)
}

// declared is the value of the one constant declarations hold for name.
func (c *spanCensus) declared(declarations map[string][]constantDecl, name string, depth int) (constant.Value, bool) {
	found := declarations[name]
	if len(found) != 1 || found[0].value == nil {
		return nil, false
	}
	return c.constant(found[0].file, nil, found[0].value, depth+1)
}

// packageDeclarations are the package-level declarations of file's package.
func (c *spanCensus) packageDeclarations(file *censusFile) map[string][]constantDecl {
	return c.declarations(filepath.Dir(file.path), file.syntax.Name.Name)
}

// importPath is the path file imports as name, "" where it imports none so.
func importPath(file *ast.File, name string) string {
	for _, spec := range file.Imports {
		path, _ := strconv.Unquote(spec.Path.Value)
		local := path[strings.LastIndex(path, "/")+1:]
		if spec.Name != nil {
			local = spec.Name.Name
		}
		if local == name {
			return path
		}
	}
	return ""
}

// localDeclaration is the value of the one constant named name that scope declares, and true where
// scope declares name at all; the value is nil where it declares it more than once or as no
// constant with a value.
func localDeclaration(scope *ast.FuncDecl, name string) (ast.Expr, bool) {
	if scope == nil {
		return nil, false
	}
	var values []ast.Expr
	declares := 0
	fields := func(list *ast.FieldList) {
		if list == nil {
			return
		}
		for _, field := range list.List {
			for _, ident := range field.Names {
				if ident.Name == name {
					declares++
				}
			}
		}
	}
	fields(scope.Recv)
	ast.Inspect(scope, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncType:
			fields(node.TypeParams)
			fields(node.Params)
			fields(node.Results)
		case *ast.AssignStmt:
			if node.Tok == token.DEFINE {
				for _, lhs := range node.Lhs {
					if ident, ok := lhs.(*ast.Ident); ok && ident.Name == name {
						declares++
					}
				}
			}
		case *ast.RangeStmt:
			if node.Tok == token.DEFINE {
				for _, bound := range []ast.Expr{node.Key, node.Value} {
					if ident, ok := bound.(*ast.Ident); ok && ident.Name == name {
						declares++
					}
				}
			}
		case *ast.GenDecl:
			for _, spec := range node.Specs {
				switch spec := spec.(type) {
				case *ast.ValueSpec:
					for i, ident := range spec.Names {
						if ident.Name != name {
							continue
						}
						declares++
						if node.Tok == token.CONST && len(spec.Values) == len(spec.Names) {
							values = append(values, spec.Values[i])
						}
					}
				case *ast.TypeSpec:
					if spec.Name.Name == name {
						declares++
					}
				}
			}
		}
		return true
	})
	if declares == 0 {
		return nil, false
	}
	if declares != 1 || len(values) != 1 {
		return nil, true
	}
	return values[0], true
}

// declaredIn reports whether scope declares name.
func declaredIn(scope *ast.FuncDecl, name string) bool {
	_, declared := localDeclaration(scope, name)
	return declared
}
