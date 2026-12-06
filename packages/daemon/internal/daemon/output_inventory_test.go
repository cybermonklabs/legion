package daemon

//ci:reads packages/daemon/**/*.go TestEveryDaemonLogCallHasAConstantMessage parses every non-test Go source file under the daemon module, including files outside the current build

import (
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// The output gate can retain a message only when content has an attribute key.
// Resolve the called function, not the spelling of its receiver: http.Error,
// JetStream.Info and application methods named Log are not slog calls.
func TestEveryDaemonLogCallHasAConstantMessage(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := packages.Load(&packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
		Dir:  root,
	}, "./...")
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) == 0 {
		t.Fatal("the daemon log inventory loaded no packages")
	}
	seen := make(map[string]bool)
	calls := 0
	for _, pkg := range loaded {
		if len(pkg.Errors) != 0 {
			for _, err := range pkg.Errors {
				t.Error(err)
			}
			continue
		}
		if pkg.TypesInfo == nil || len(pkg.Syntax) == 0 {
			t.Errorf("the daemon log inventory has no typed syntax for %s", pkg.PkgPath)
			continue
		}
		for _, file := range pkg.Syntax {
			path := pkg.Fset.Position(file.Pos()).Filename
			seen[filepath.Clean(path)] = true
			calls += inspectDaemonLogMessages(file, pkg.TypesInfo, func(node ast.Node, problem string) {
				position := pkg.Fset.Position(node.Pos())
				relative, err := filepath.Rel(root, position.Filename)
				if err != nil {
					t.Fatal(err)
				}
				t.Errorf("%s:%d: %s", filepath.ToSlash(relative), position.Line, problem)
			})
		}
	}
	if calls == 0 {
		t.Error("the daemon log inventory found no slog calls")
	}

	// packages.Load observes build constraints. Parse every other source as well,
	// so an inactive platform file cannot silently introduce a logging call.
	// Files containing a possible logging reference must join the typed load;
	// their messages are never guessed from an Info/Warn/Error method name.
	forwarderNames := make(map[string]bool, len(daemonConstantLogForwarders))
	for name := range daemonConstantLogForwarders {
		forwarderNames[name[strings.LastIndexByte(name, '.')+1:]] = true
	}
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != root && (strings.HasPrefix(entry.Name(), ".") || entry.Name() == "node_modules" || entry.Name() == "vendor") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || seen[filepath.Clean(path)] {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(node ast.Node) bool {
			name, ok := node.(*ast.Ident)
			if ok && (daemonLogMessageIndex(name.Name) >= 0 || forwarderNames[name.Name]) {
				t.Errorf("%s: the daemon log inventory cannot resolve a possible %s reference outside the current build; include this file in a typed inventory build", fset.Position(name.Pos()), name.Name)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

type daemonLogForwarder struct {
	parameter string
	evidence  string
}

// Every use of these forwarding sites is checked like a slog call. Their
// message parameters may neither be reassigned nor have their address taken.
var daemonConstantLogForwarders = map[string]daemonLogForwarder{
	"github.com/sjawhar/legion/daemon/internal/admit.Admission.logOnCommit": {
		parameter: "msg",
		evidence:  "internal/admit/admit.go: every logOnCommit caller passes a literal or the named P0StartLine/P0BoundRefusalLine constants",
	},
	"github.com/sjawhar/legion/daemon/internal/api.server.logFailure": {
		parameter: "msg",
		evidence:  "internal/api: route failures pass fixed literals or named status-write constants; logRequestFailure forwards its checked msg",
	},
	"github.com/sjawhar/legion/daemon/internal/api.server.logRequestFailure": {
		parameter: "msg",
		evidence:  "internal/api: each route passes a literal or a named status-write constant",
	},
	"github.com/sjawhar/legion/daemon/internal/daemon.outbox.publishToRole": {
		parameter: "noHolder",
		evidence:  "internal/daemon/outbox.go: updateAsk passes the fixed no-live-session diagnostic to publishToRole",
	},
	"github.com/sjawhar/legion/daemon/internal/store/storetext.LogWhole": {
		parameter: "msg",
		evidence:  "internal/daemon, internal/intake and internal/supervise: LogWhole callers pass named constant full-error messages; error text is a separate argument",
	},
	"github.com/sjawhar/legion/daemon/internal/supervise.Machine.logTurn": {
		parameter: "line",
		evidence:  "internal/supervise/machine.go: startTurn and endTurn pass turnStartedLine and turnEndedLine; internal/supervise/table.go: busyTurnBegun passes a literal",
	},
	"github.com/sjawhar/legion/daemon/internal/privacy.OutputGate.Diagnostic": {
		parameter: "message",
		evidence:  "internal/privacy/output.go and cmd/legion/output.go: state-protocol diagnostics pass fixed literals and identifiers",
	},
}

// inspectDaemonLogMessages also rejects escaping slog functions and method values.
// Otherwise assigning logger.Info to a callback could hide a computed message
// from a call-only walk. Use Logger.Log with a variable level instead.
func inspectDaemonLogMessages(file *ast.File, info *types.Info, report func(ast.Node, string)) int {
	calls := make(map[ast.Expr]*ast.CallExpr)
	selected := make(map[*ast.Ident]bool)
	parameters := make(map[*types.Var]bool)
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok {
			continue
		}
		object, _ := info.Defs[function.Name].(*types.Func)
		if index := daemonForwardedMessageIndex(object); index >= 0 {
			parameters[object.Type().(*types.Signature).Params().At(index)] = true
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CallExpr:
			calls[ast.Unparen(node.Fun)] = node
		case *ast.SelectorExpr:
			selected[node.Sel] = true
		case *ast.AssignStmt:
			for _, left := range node.Lhs {
				if name, ok := ast.Unparen(left).(*ast.Ident); ok {
					if parameter, _ := info.Uses[name].(*types.Var); parameters[parameter] {
						report(left, "a constant-message forwarding parameter is reassigned")
					}
				}
			}
		case *ast.RangeStmt:
			for _, left := range []ast.Expr{node.Key, node.Value} {
				if left == nil {
					continue
				}
				if name, ok := ast.Unparen(left).(*ast.Ident); ok {
					if parameter, _ := info.Uses[name].(*types.Var); parameters[parameter] {
						report(left, "a constant-message forwarding parameter is reassigned by a range")
					}
				}
			}
		case *ast.UnaryExpr:
			if node.Op == token.AND {
				if name, ok := ast.Unparen(node.X).(*ast.Ident); ok {
					if parameter, _ := info.Uses[name].(*types.Var); parameters[parameter] {
						report(node, "a constant-message forwarding parameter has its address taken")
					}
				}
			}
		}
		return true
	})
	count := 0
	ast.Inspect(file, func(node ast.Node) bool {
		var expression ast.Expr
		var function *types.Func
		switch node := node.(type) {
		case *ast.SelectorExpr:
			expression = node
			function, _ = info.Uses[node.Sel].(*types.Func)
		case *ast.Ident:
			if selected[node] {
				return true
			}
			expression = node
			function, _ = info.Uses[node].(*types.Func)
		default:
			return true
		}
		if function == nil || function.Pkg() == nil {
			return true
		}
		index := daemonForwardedMessageIndex(function)
		if function.Pkg().Path() == "log/slog" {
			index = daemonLogMessageIndex(function.Name())
		}
		if index < 0 {
			return true
		}
		call := calls[expression]
		if call == nil {
			report(node, "a logging function escapes the constant-message inventory; call it directly or use Logger.Log with a variable level")
			return true
		}
		if selector, ok := expression.(*ast.SelectorExpr); ok {
			if selection := info.Selections[selector]; selection != nil && selection.Kind() == types.MethodExpr {
				index++ // (*slog.Logger).Info(logger, message, ...)
			}
		}
		count++
		if index >= len(call.Args) {
			report(call, "a logging call has no message argument")
			return true
		}
		message := call.Args[index]
		if value := info.Types[message].Value; value != nil && value.Kind() == constant.String {
			return true
		}
		if name, ok := ast.Unparen(message).(*ast.Ident); ok {
			if parameter, _ := info.Uses[name].(*types.Var); parameters[parameter] {
				return true
			}
		}
		report(message, "a slog message is not a string constant; put its content in attributes")
		return true
	})
	return count
}

func daemonForwardedMessageIndex(function *types.Func) int {
	if function == nil || function.Pkg() == nil {
		return -1
	}
	signature := function.Type().(*types.Signature)
	receiver := ""
	if signature.Recv() != nil {
		typ := signature.Recv().Type()
		if pointer, ok := typ.(*types.Pointer); ok {
			typ = pointer.Elem()
		}
		named, ok := types.Unalias(typ).(*types.Named)
		if !ok {
			return -1
		}
		receiver = named.Obj().Name() + "."
	}
	forwarder, ok := daemonConstantLogForwarders[function.Pkg().Path()+"."+receiver+function.Name()]
	if !ok || forwarder.evidence == "" {
		return -1
	}
	for index := range signature.Params().Len() {
		if signature.Params().At(index).Name() == forwarder.parameter {
			return index
		}
	}
	return -1
}

func daemonLogMessageIndex(name string) int {
	switch name {
	case "Debug", "Info", "Warn", "Error":
		return 0
	case "DebugContext", "InfoContext", "WarnContext", "ErrorContext":
		return 1
	case "Log", "LogAttrs", "NewRecord":
		return 2
	default:
		return -1
	}
}

type daemonLogInventoryImports struct{ slog *types.Package }

func (imports daemonLogInventoryImports) Import(path string) (*types.Package, error) {
	if path != "log/slog" {
		panic("unexpected inventory fixture import " + path)
	}
	return imports.slog, nil
}

func TestTheDaemonLogInventoryResolvesCallsAndConstants(t *testing.T) {
	t.Parallel()
	// A small slog-shaped package keeps this test independent of the host's
	// export-data cache. Call identity still comes from resolved types.
	fset := token.NewFileSet()
	stub, err := parser.ParseFile(fset, "slog.go", `package slog
type Logger struct{}
const Message = "imported constant"
func (*Logger) Info(msg string, args ...any) {}
func (*Logger) Warn(msg string, args ...any) {}
func (*Logger) Error(msg string, args ...any) {}
func (*Logger) Debug(msg string, args ...any) {}
func (*Logger) InfoContext(ctx any, msg string, args ...any) {}
func (*Logger) Log(ctx any, level int, msg string, args ...any) {}
func (*Logger) LogAttrs(ctx any, level int, msg string, args ...any) {}
func (*Logger) With(args ...any) *Logger { return nil }
func Info(msg string, args ...any) {}
func Warn(msg string, args ...any) {}
func NewRecord(at any, level int, msg string, pc uintptr) any { return nil }
`, 0)
	if err != nil {
		t.Fatal(err)
	}
	slog, err := new(types.Config).Check("log/slog", fset, []*ast.File{stub}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, code         string
		path, declarations string
		dot                bool
		calls, problems    int
	}{
		{name: "literal", code: `logger.Info("fixed")`, calls: 1},
		{name: "named constant", code: `const message = "fixed"; logger.Warn(message)`, calls: 1},
		{name: "constant expression", code: `const message = "fixed"; logger.Info("prefix: " + message)`, calls: 1},
		{name: "imported constant", code: `logger.Info(logging.Message)`, calls: 1},
		{name: "local variable", code: `message := "fixed"; logger.Info(message)`, calls: 1, problems: 1},
		{name: "computed content", code: `logger.Info("prefix: " + content)`, calls: 1, problems: 1},
		{name: "package call", code: `logging.Info(content)`, calls: 1, problems: 1},
		{name: "dot import", dot: true, code: `Info(content)`, calls: 1, problems: 1},
		{name: "context message position", code: `logger.InfoContext(nil, content)`, calls: 1, problems: 1},
		{name: "level message position", code: `logger.Log(nil, 0, content)`, calls: 1, problems: 1},
		{name: "attrs message position", code: `logger.LogAttrs(nil, 0, content)`, calls: 1, problems: 1},
		{name: "record constructor", code: `_ = logging.NewRecord(nil, 0, "fixed", 0)`, calls: 1},
		{name: "record constructor content", code: `_ = logging.NewRecord(nil, 0, content, 0)`, calls: 1, problems: 1},
		{name: "method expression", code: `(*logging.Logger).Info(logger, content)`, calls: 1, problems: 1},
		{name: "parenthesized call", code: `(logger.Info)(content)`, calls: 1, problems: 1},
		{name: "derived logger", code: `logger.With("issue", "LEGION-1").Error(content)`, calls: 1, problems: 1},
		{name: "other Info method", code: `other{}.Info(content)`},
		{name: "shadowed package name", code: `logging := other{}; logging.Info(content)`},
		{name: "method value escapes", code: `write := logger.Info; write(content)`, problems: 1},
		{name: "package function escapes", code: `write := logging.Info; write(content)`, problems: 1},
		{name: "dot imported function escapes", dot: true, code: `write := Info; write(content)`, problems: 1},
		{name: "constant forwarder", path: "github.com/sjawhar/legion/daemon/internal/supervise",
			declarations: `type Machine struct{}; var machine Machine; func (*Machine) logTurn(line, delivery string) { logger.Info(line) }`,
			code:         `machine.logTurn("fixed", "")`, calls: 2},
		{name: "forwarder checks its caller", path: "github.com/sjawhar/legion/daemon/internal/supervise",
			declarations: `type Machine struct{}; var machine Machine; func (*Machine) logTurn(line, delivery string) { logger.Info(line) }`,
			code:         `machine.logTurn(content, "")`, calls: 2, problems: 1},
		{name: "forwarder parameter reassigned", path: "github.com/sjawhar/legion/daemon/internal/supervise",
			declarations: `type Machine struct{}; var machine Machine; func (*Machine) logTurn(line, delivery string) { line = content; logger.Info(line) }`,
			code:         `machine.logTurn("fixed", "")`, calls: 2, problems: 1},
		{name: "forwarder parameter address taken", path: "github.com/sjawhar/legion/daemon/internal/supervise",
			declarations: `type Machine struct{}; var machine Machine; func (*Machine) logTurn(line, delivery string) { text := &line; *text = content; logger.Info(line) }`,
			code:         `machine.logTurn("fixed", "")`, calls: 2, problems: 1},
		{name: "forwarder method expression", path: "github.com/sjawhar/legion/daemon/internal/supervise",
			declarations: `type Machine struct{}; var machine Machine; func (*Machine) logTurn(line, delivery string) { logger.Info(line) }`,
			code:         `(*Machine).logTurn(&machine, "fixed", "")`, calls: 2},
		{name: "forwarder escapes", path: "github.com/sjawhar/legion/daemon/internal/supervise",
			declarations: `type Machine struct{}; var machine Machine; func (*Machine) logTurn(line, delivery string) { logger.Info(line) }`,
			code:         `write := machine.logTurn; write("fixed", "")`, calls: 1, problems: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			name, loggerType := "logging", "logging.Logger"
			if row.dot {
				name, loggerType = ".", "Logger"
			}
			source := "package example\nimport " + name + " \"log/slog\"\nvar logger *" + loggerType + "\nvar content string\n" +
				"type other struct{}\nfunc (other) Info(string, ...any) {}\n" + row.declarations + "\nfunc run() {\n" + row.code + "\n}\n"
			files := token.NewFileSet()
			file, err := parser.ParseFile(files, "example.go", source, 0)
			if err != nil {
				t.Fatal(err)
			}
			info := &types.Info{
				Types:      make(map[ast.Expr]types.TypeAndValue),
				Defs:       make(map[*ast.Ident]types.Object),
				Uses:       make(map[*ast.Ident]types.Object),
				Selections: make(map[*ast.SelectorExpr]*types.Selection),
			}
			config := types.Config{Importer: daemonLogInventoryImports{slog: slog}}
			path := row.path
			if path == "" {
				path = "example"
			}
			if _, err := config.Check(path, files, []*ast.File{file}, info); err != nil {
				t.Fatal(err)
			}
			var problems []string
			calls := inspectDaemonLogMessages(file, info, func(_ ast.Node, problem string) { problems = append(problems, problem) })
			if calls != row.calls || len(problems) != row.problems {
				t.Errorf("inventory = %d calls, %v; want %d calls and %d problems", calls, problems, row.calls, row.problems)
			}
		})
	}
}
