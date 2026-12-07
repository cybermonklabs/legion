package claimwalk

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

// sourceProgram holds SSA bodies only for packages of root's module that a main
// package reaches. Imported packages outside that input have export types alone.
type sourceProgram struct {
	root     string
	module   string
	packages []*packages.Package
	program  *ssa.Program
	// files holds each input file's syntax and type information.
	files     map[*token.File]sourceFile
	functions []*ssa.Function
	// calls maps the position of each call instruction to its call syntax:
	// a call's left parenthesis, and the go or defer keyword of a go or
	// defer statement, whose call the instruction makes.
	calls           map[token.Pos]*ast.CallExpr
	entrySignatures []*types.Signature
	entryOrigins    []string
	flow            functionFlow
	instances       map[*ssa.Function][]*ssa.Function
	// unordered caches unorderedRead.
	unordered map[*ssa.UnOp]string
}

func loadSourceProgram(root, target string) (*sourceProgram, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		return nil, fmt.Errorf("read the module of %s: %w", root, err)
	}
	// The caller owns the build's resources: go list and the compilers it starts
	// inherit its GOMAXPROCS and GOGC, and go's -p defaults to that GOMAXPROCS.
	config := &packages.Config{
		Dir:  root,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedImports | packages.NeedModule,
		Env:  append(os.Environ(), "GOWORK=off", "GOOS="+target, "CGO_ENABLED=0"),
	}
	listed, err := packages.Load(config, "./...")
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", root, err)
	}
	byID := make(map[string]*packages.Package, len(listed))
	var mains []*packages.Package
	for _, pkg := range listed {
		byID[pkg.ID] = pkg
		if pkg.Name == "main" && pkg.Module != nil && filepath.Clean(pkg.Module.Dir) == root {
			mains = append(mains, pkg)
		}
	}
	if len(mains) == 0 {
		return nil, fmt.Errorf("%s holds no main package: the walk would read no source", root)
	}
	input := map[string]bool{}
	var visit func(*packages.Package)
	visit = func(pkg *packages.Package) {
		if pkg == nil || input[pkg.PkgPath] || pkg.Module == nil || filepath.Clean(pkg.Module.Dir) != root {
			return
		}
		input[pkg.PkgPath] = true
		for _, imported := range pkg.Imports {
			visit(byID[imported.ID])
		}
	}
	for _, main := range mains {
		visit(main)
	}
	paths := make([]string, 0, len(input))
	for path := range input {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	config.Mode = packages.LoadSyntax | packages.NeedModule
	loaded, err := packages.Load(config, paths...)
	if err != nil {
		return nil, fmt.Errorf("load %s: %w", root, err)
	}
	for _, pkg := range loaded {
		if len(pkg.Errors) > 0 {
			return nil, fmt.Errorf("load %s: %s", pkg.PkgPath, pkg.Errors[0])
		}
	}
	program, bodies := ssautil.Packages(loaded, ssa.BuildSerially|ssa.InstantiateGenerics|ssa.GlobalDebug)
	for _, body := range bodies {
		if body == nil {
			return nil, fmt.Errorf("cannot build SSA for an input package of %s", root)
		}
		body.Build()
	}
	out := &sourceProgram{
		root: root, module: mains[0].Module.Path, packages: loaded, program: program,
		files: map[*token.File]sourceFile{}, calls: map[token.Pos]*ast.CallExpr{},
		instances: map[*ssa.Function][]*ssa.Function{}, unordered: map[*ssa.UnOp]string{},
	}
	seen := map[*ssa.Function]bool{}
	var add func(*ssa.Function)
	add = func(fn *ssa.Function) {
		if fn == nil || seen[fn] {
			return
		}
		seen[fn] = true
		pkg := functionPackage(fn)
		inputFunction := pkg != nil && input[pkg.Path()]
		generatedMethod := fn.Pkg == nil && fn.Syntax() == nil && len(fn.Blocks) > 0
		if generatedMethod {
			object, method := fn.Object().(*types.Func)
			generatedMethod = method && object.Type().(*types.Signature).Recv() != nil
		}
		if !inputFunction && !generatedMethod {
			return
		}
		out.functions = append(out.functions, fn)
		for _, nested := range fn.AnonFuncs {
			add(nested)
		}
		var operands []*ssa.Value
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				if call, ok := instruction.(ssa.CallInstruction); ok {
					add(call.Common().StaticCallee())
				}
				operands = instruction.Operands(operands[:0])
				for _, operand := range operands {
					if operand != nil {
						if function, ok := (*operand).(*ssa.Function); ok {
							add(function)
						}
					}
				}
			}
		}
	}
	for i, pkg := range loaded {
		for _, member := range bodies[i].Members {
			if fn, ok := member.(*ssa.Function); ok {
				add(fn)
			}
		}
		for _, object := range pkg.TypesInfo.Defs {
			if fn, ok := object.(*types.Func); ok {
				add(program.FuncValue(fn))
			}
		}
		for _, file := range pkg.Syntax {
			out.files[program.Fset.File(file.FileStart)] = sourceFile{file, pkg.TypesInfo}
			ast.Inspect(file, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.CallExpr:
					out.calls[node.Lparen] = node
				case *ast.GoStmt:
					out.calls[node.Go] = node.Call
				case *ast.DeferStmt:
					out.calls[node.Defer] = node.Call
				}
				return true
			})
		}
	}
	slices.SortFunc(out.functions, func(a, b *ssa.Function) int {
		return strings.Compare(a.String(), b.String())
	})
	for _, function := range out.functions {
		if origin := function.Origin(); origin != nil {
			out.instances[origin] = append(out.instances[origin], function)
		}
	}
	out.collectEntrySignatures()
	out.indexFunctionFlow()
	return out, nil
}

func functionPackage(function *ssa.Function) *types.Package {
	if function.Pkg != nil {
		return function.Pkg.Pkg
	}
	if origin := function.Origin(); origin != nil {
		return functionPackage(origin)
	}
	if parent := function.Parent(); parent != nil {
		return functionPackage(parent)
	}
	if object := function.Object(); object != nil {
		return object.Pkg()
	}
	return nil
}

// sourceSend records the SQL value at a typed call, including interface invokes
// and bound methods. A refused call still has its source site and callee name.
type sourceSend struct {
	function *ssa.Function
	call     ssa.CallInstruction
	syntax   *ast.CallExpr
	argument ssa.Value
	name     string
	reason   string
}

func isSQLString(typ types.Type) bool {
	return types.Identical(typ, types.Typ[types.String])
}

func stringParameter(signature *types.Signature, index int) bool {
	return index < signature.Params().Len() && isSQLString(signature.Params().At(index).Type())
}

// potentialDynamicSend compares underlying function signatures, including
// results and the variadic flag, with method values and method expressions.
func (p *sourceProgram) potentialDynamicSend(signature *types.Signature) bool {
	return p.matchingEntrySignature(signature) >= 0
}

func (p *sourceProgram) matchingEntrySignature(signature *types.Signature) int {
	for i, entry := range p.entrySignatures {
		if types.Identical(signature, entry) {
			return i
		}
	}
	return -1
}

func (p *sourceProgram) collectEntrySignatures() {
	addSignature := func(signature *types.Signature, method *types.Func) {
		if !p.potentialDynamicSend(signature) {
			p.entrySignatures = append(p.entrySignatures, signature)
			p.entryOrigins = append(p.entryOrigins, method.FullName())
		}
	}
	add := func(method *types.Func) {
		index, refused := sqlParameter(method)
		if index < 0 && !refused {
			return
		}
		signature := method.Type().(*types.Signature)
		addSignature(types.NewSignatureType(nil, nil, nil, signature.Params(), signature.Results(), signature.Variadic()), method)
		if receiver := signature.Recv(); receiver != nil {
			withReceiver := func(typ types.Type) {
				params := make([]*types.Var, 0, signature.Params().Len()+1)
				params = append(params, types.NewVar(receiver.Pos(), receiver.Pkg(), "", typ))
				for i := range signature.Params().Len() {
					params = append(params, signature.Params().At(i))
				}
				addSignature(types.NewSignatureType(nil, nil, nil, types.NewTuple(params...), signature.Results(), signature.Variadic()), method)
			}
			withReceiver(receiver.Type())
			if _, pointer := receiver.Type().Underlying().(*types.Pointer); !pointer && !types.IsInterface(receiver.Type()) {
				withReceiver(types.NewPointer(receiver.Type()))
			}
		}
	}
	methods := func(typ types.Type) {
		if named, ok := types.Unalias(typ).(*types.Named); ok {
			for i := range named.NumMethods() {
				add(named.Method(i))
			}
		}
		if iface, ok := typ.Underlying().(*types.Interface); ok {
			for i := range iface.NumMethods() {
				add(iface.Method(i))
			}
		}
	}
	for _, pkg := range p.program.AllPackages() {
		if !DriverPackage(pkg.Pkg.Path()) {
			continue
		}
		for _, name := range pkg.Pkg.Scope().Names() {
			object := pkg.Pkg.Scope().Lookup(name)
			switch object := object.(type) {
			case *types.Func:
				add(object)
			case *types.TypeName:
				methods(object.Type())
			}
		}
	}
	for _, pkg := range p.packages {
		for expression, value := range pkg.TypesInfo.Types {
			if _, ok := expression.(*ast.InterfaceType); ok {
				methods(value.Type)
			}
		}
	}
}

func sqlParameter(method *types.Func) (index int, refused bool) {
	signature := method.Type().(*types.Signature)
	driver := method.Pkg() != nil && DriverPackage(method.Pkg().Path())
	if driver {
		key := method.Pkg().Path() + "." + method.Name()
		if signature.Recv() != nil {
			declared, _ := DeclaringType(method, nil)
			key = declared + "." + method.Name()
		}
		if slices.Contains(AllowedDriverMethods, key) ||
			slices.Contains(DriverConstructors, key) || nonStatementDriverCalls[key] != "" {
			return -1, false
		}
		hasString := false
		for i := range signature.Params().Len() {
			hasString = hasString || isSQLString(signature.Params().At(i).Type())
		}
		if !hasString {
			return -1, false
		}
		switch method.Name() {
		case "Exec", "ExecContext", "Query", "QueryContext", "QueryRow", "QueryRowContext", "Queue", "Prepare", "PrepareContext":
			for i := range signature.Params().Len() {
				parameter := signature.Params().At(i)
				if (parameter.Name() == "sql" || parameter.Name() == "query") && isSQLString(parameter.Type()) {
					return i, false
				}
			}
		}
		return -1, true
	}
	if signature.Recv() != nil {
		switch method.Name() {
		case "Exec", "Query", "QueryRow":
			if stringParameter(signature, 1) {
				return 1, false
			}
		case "Queue":
			if stringParameter(signature, 0) {
				return 0, false
			}
		}
	}
	return -1, false
}

func (p *sourceProgram) sends() []sourceSend {
	var sends []sourceSend
	for _, fn := range p.functions {
		if len(p.instances[fn]) > 0 {
			continue
		}
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				call, ok := instruction.(ssa.CallInstruction)
				if !ok || p.calls[call.Pos()] == nil {
					continue
				}
				common := call.Common()
				if _, builtin := common.Value.(*ssa.Builtin); builtin {
					continue
				}
				var methods []*types.Func
				unresolved := ""
				if common.IsInvoke() {
					methods = append(methods, common.Method)
				} else {
					functions, reason := p.resolveFunctionValue(common.Value, map[ssa.Value]bool{})
					unresolved = reason
					for _, function := range functions {
						if method, ok := function.Object().(*types.Func); ok {
							methods = append(methods, method)
						}
					}
				}
				send := sourceSend{function: fn, call: call, syntax: p.calls[call.Pos()]}
				if unresolved != "" {
					entry := p.matchingEntrySignature(common.Signature())
					if entry < 0 {
						continue
					}
					send.name = types.ExprString(send.syntax.Fun)
					send.reason = "a dynamic SQL-shaped function call whose callee the walk cannot resolve: " + unresolved + "; its type matches " + p.entryOrigins[entry]
					sends = append(sends, send)
				} else {
					for _, method := range methods {
						index, refused := sqlParameter(method)
						if index < 0 && !refused {
							continue
						}
						send.reason, send.argument = "", nil
						send.name = method.FullName()
						if refused {
							send.reason = "a driver call taking a string outside the non-statement list with no recognized SQL parameter"
						} else {
							offset := len(common.Args) - method.Type().(*types.Signature).Params().Len()
							send.argument = common.Args[index+offset]
						}
						sends = append(sends, send)
					}
				}
			}
		}
	}
	slices.SortFunc(sends, func(a, b sourceSend) int { return int(a.syntax.Pos() - b.syntax.Pos()) })
	return sends
}
