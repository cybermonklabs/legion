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
	// builtDirectories holds the directory of each package of root's module
	// that this target builds a Go file of, reached by a main package or not.
	builtDirectories map[string]bool
	// sizes sizes each type on the architecture of the load (GOARCH), so
	// int, uint and uintptr are as wide as the input's words.
	sizes types.Sizes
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
	built := map[string]bool{}
	var mains []*packages.Package
	for _, pkg := range listed {
		byID[pkg.ID] = pkg
		if pkg.Module == nil || filepath.Clean(pkg.Module.Dir) != root {
			continue
		}
		if len(pkg.GoFiles) > 0 {
			built[filepath.Clean(pkg.Dir)] = true
		}
		if pkg.Name == "main" {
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
	// go/packages keeps what a go list that failed in export mode printed, so
	// a go command that died partway gives some of paths and no error.
	if missing := missingPaths(paths, loaded); len(missing) > 0 || len(loaded) != len(paths) {
		return nil, fmt.Errorf("load %s: the go command gave %d packages for %d input paths, none for: %s", root, len(loaded), len(paths), strings.Join(missing, ", "))
	}
	for _, pkg := range loaded {
		if failed := loadFailure(pkg); failed != nil {
			return nil, fmt.Errorf("load %s: %s", failed.PkgPath, failed.Errors[0])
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
		instances: map[*ssa.Function][]*ssa.Function{}, unordered: map[*ssa.UnOp]string{}, builtDirectories: built, sizes: loaded[0].TypesSizes,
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

// loadFailure is the package whose error fails the load of pkg, a package of
// the input, or nil when pkg loaded whole. pkg fails when it holds an error,
// and when it is ill-typed because a package it imports, directly or not,
// holds one: go list records a build that failed, such as a compiler the host
// could not start, on the package it built, not on the input package that
// imports it. Of the packages ill-typed by an error of their own, loadFailure
// takes the first, dependencies first, so the error it names is the cause.
func loadFailure(pkg *packages.Package) *packages.Package {
	if len(pkg.Errors) == 0 && !pkg.IllTyped {
		return nil
	}
	for failed := range packages.Postorder([]*packages.Package{pkg}) {
		if len(failed.Errors) > 0 && (failed.IllTyped || failed == pkg) {
			return failed
		}
	}
	return nil
}

// missingPaths lists, in the order of paths, each path that no package of
// loaded has.
func missingPaths(paths []string, loaded []*packages.Package) []string {
	got := make(map[string]bool, len(loaded))
	for _, pkg := range loaded {
		got[pkg.PkgPath] = true
	}
	var missing []string
	for _, path := range paths {
		if !got[path] {
			missing = append(missing, path)
		}
	}
	return missing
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
// and bound methods. A refused call has its source site and a reason that
// starts with the callee's name.
type sourceSend struct {
	function *ssa.Function
	call     ssa.CallInstruction
	syntax   *ast.CallExpr
	argument ssa.Value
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
					send.reason = types.ExprString(send.syntax.Fun) + ": a dynamic SQL-shaped function call whose callee the walk cannot resolve: " + unresolved + "; its type matches " + p.entryOrigins[entry]
					sends = append(sends, send)
				} else {
					for _, method := range methods {
						index, refused := sqlParameter(method)
						if index < 0 && !refused {
							continue
						}
						send.reason, send.argument = "", nil
						if refused {
							send.reason = method.FullName() + ": a driver call taking a string outside the non-statement list with no recognized SQL parameter"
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

// driverWrite is a write the input makes of a field of the closed driver list
// (driverTextFields, driverQueueField), whose text pgx sends as SQL: a store
// to a field of driverTextFields, which the walk reads as value, or a write it
// refuses for reason: any other use of such a field's address, a write of
// pgx.Batch.QueuedQueries, a use of its value other than len, cap and the
// read of an element, and a conversion to a struct type with such a field from
// a type whose fields the input declares, whose writes are no write of a
// driver field.
type driverWrite struct {
	function    *ssa.Function
	instruction ssa.Instruction
	field       string
	// key is the entry of driverTextFields that a store writes, which
	// driverTextField gives; it is empty for a write refused for reason.
	key    string
	value  ssa.Value
	reason string
}

func (p *sourceProgram) driverWrites() []driverWrite {
	var writes []driverWrite
	for _, function := range p.functions {
		if len(p.instances[function]) > 0 {
			continue
		}
		for _, block := range function.Blocks {
			for _, instruction := range block.Instrs {
				switch instruction := instruction.(type) {
				case *ssa.FieldAddr:
					writes = append(writes, p.driverFieldWrites(function, instruction)...)
				case *ssa.ChangeType:
					if name := driverTextStruct(instruction.Type()); name != "" && driverTextStruct(instruction.X.Type()) == "" {
						writes = append(writes, driverWrite{function: function, instruction: instruction, field: name,
							reason: "a conversion to the driver struct " + name + ", whose fields pgx can send as SQL text, from a type whose fields are no driver's"})
					}
				}
			}
		}
	}
	return writes
}

// queryRewriterConversions refuses, at its line, a conversion in the input
// to an interface type, a MakeInterface or a ChangeInterface, of a value
// whose type is a pgx.QueryRewriter (queryRewriter): pgx sends the SQL that
// the rewriter's RewriteQuery gives, which the walk does not read.
func (p *sourceProgram) queryRewriterConversions() error {
	for _, function := range p.functions {
		if len(p.instances[function]) > 0 {
			continue
		}
		for _, block := range function.Blocks {
			for i, instruction := range block.Instrs {
				var operand ssa.Value
				switch conversion := instruction.(type) {
				case *ssa.MakeInterface:
					operand = conversion.X
				case *ssa.ChangeInterface:
					operand = conversion.X
				default:
					continue
				}
				if queryRewriter(operand.Type()) {
					return p.refusalAt(function, conversionPosition(block.Instrs[:i], instruction, operand),
						fmt.Sprintf("a conversion to %s of a %s, a pgx.QueryRewriter: pgx sends the SQL its RewriteQuery gives, which the walk does not read",
							instruction.(ssa.Value).Type(), operand.Type()))
				}
			}
		}
	}
	return nil
}

// queryRewriter says whether typ is a pgx.QueryRewriter: its method set holds
// a RewriteQuery whose second parameter points to pgx.Conn, and typ
// implements the QueryRewriter of that Conn's package. Where the type
// information of that package holds no QueryRewriter, the method is enough.
func queryRewriter(typ types.Type) bool {
	selection := types.NewMethodSet(typ).Lookup(nil, "RewriteQuery")
	if selection == nil {
		return false
	}
	parameters := selection.Obj().Type().(*types.Signature).Params()
	if parameters.Len() < 2 {
		return false
	}
	pointer, ok := types.Unalias(parameters.At(1).Type()).(*types.Pointer)
	if !ok {
		return false
	}
	conn, ok := types.Unalias(pointer.Elem()).(*types.Named)
	if !ok || conn.Obj().Pkg() == nil || conn.Obj().Pkg().Path() != "github.com/jackc/pgx/v5" || conn.Obj().Name() != "Conn" {
		return false
	}
	rewriter, ok := conn.Obj().Pkg().Scope().Lookup("QueryRewriter").(*types.TypeName)
	if !ok {
		return true
	}
	declared, ok := rewriter.Type().Underlying().(*types.Interface)
	return !ok || types.Implements(typ, declared)
}

// conversionPosition is the source position of conversion, an instruction
// that converts operand and follows preceding in its block: its own, which an
// explicit conversion has; else that of the expression it converts, which
// the last DebugRef of operand among preceding names; else operand's; else
// instructionPosition's.
func conversionPosition(preceding []ssa.Instruction, conversion ssa.Instruction, operand ssa.Value) token.Pos {
	if position := conversion.Pos(); position.IsValid() {
		return position
	}
	for i := len(preceding) - 1; i >= 0; i-- {
		if reference, ok := preceding[i].(*ssa.DebugRef); ok && reference.X == operand {
			return reference.Expr.Pos()
		}
	}
	if operand.Pos().IsValid() {
		return operand.Pos()
	}
	return instructionPosition(conversion)
}

// driverFieldWrites lists the writes through address, a field address, of a
// field of the closed driver list.
func (p *sourceProgram) driverFieldWrites(function *ssa.Function, address *ssa.FieldAddr) []driverWrite {
	structure := structOf(address.X.Type())
	field := structure.Field(address.Field)
	key, queue := driverTextField(address.X.Type(), address.Field)
	if key == "" && !queue {
		return nil
	}
	name := driverStructName(address.X.Type()) + "." + field.Name()
	var writes []driverWrite
	refuse := func(at ssa.Instruction, reason string) {
		writes = append(writes, driverWrite{function: function, instruction: at, field: name, reason: reason})
	}
	for _, use := range *address.Referrers() {
		switch use := use.(type) {
		case *ssa.DebugRef:
			continue
		case *ssa.Store:
			if use.Addr != address {
				break
			}
			if key != "" {
				writes = append(writes, driverWrite{function: function, instruction: use, field: name, key: key, value: use.Val})
			} else {
				refuse(use, "a write of "+name+", whose queries' SQL SendBatch sends")
			}
			continue
		case *ssa.UnOp:
			if use.Op != token.MUL {
				break
			}
			if queue {
				if at := p.writingQueueUse(use); at != nil {
					refuse(at, "a use of "+name+" that can write its queries, whose SQL SendBatch sends")
				}
			}
			continue
		}
		refuse(use, "a use of the address of the driver field "+name+", which can write it")
	}
	return writes
}

// writingQueueUse is a use of queue, a loaded pgx.Batch.QueuedQueries, other
// than len, cap and the read of an element, or nil.
func (p *sourceProgram) writingQueueUse(queue ssa.Value) ssa.Instruction {
	for _, use := range p.references(queue) {
		switch use := use.(type) {
		case *ssa.DebugRef:
			continue
		case *ssa.IndexAddr:
			if writing := p.writingUse(use, map[ssa.Value]bool{}); writing != nil {
				return writing
			}
			continue
		case *ssa.Call:
			if builtin, ok := use.Call.Value.(*ssa.Builtin); ok && (builtin.Name() == "len" || builtin.Name() == "cap") {
				continue
			}
		}
		return use
	}
	return nil
}

// driverTextFields is the closed list of the fields of struct types that a
// driver package declares whose text pgx v5.13.0 sends as SQL, each by
// package path, type and field; the package doc names where pgx sends each.
// pgx sends no other driver struct field as SQL text: a write of one is no
// send. A pgx update must recheck this list.
var driverTextFields = []string{
	"github.com/jackc/pgx/v5.QueuedQuery.SQL",
	"github.com/jackc/pgx/v5.TxOptions.IsoLevel",
	"github.com/jackc/pgx/v5.TxOptions.AccessMode",
	"github.com/jackc/pgx/v5.TxOptions.DeferrableMode",
	"github.com/jackc/pgx/v5.TxOptions.BeginQuery",
	"github.com/jackc/pgx/v5.TxOptions.CommitQuery",
	"github.com/jackc/pgx/v5/pgproto3.Query.String",
	"github.com/jackc/pgx/v5/pgproto3.Parse.Query",
}

// driverQueueField is pgx.Batch.QueuedQueries, whose queries' SQL
// Conn.SendBatch sends (driverTextFields).
const driverQueueField = "github.com/jackc/pgx/v5.Batch.QueuedQueries"

// driverTextField says which entry of driverTextFields the field at index of
// typ, a struct type or a pointer to one, is, or "" where it is none, and
// whether it is driverQueueField.
func driverTextField(typ types.Type, index int) (key string, queue bool) {
	structure := structOf(typ)
	if structure == nil || index >= structure.NumFields() {
		return "", false
	}
	field := structure.Field(index)
	if field.Pkg() == nil || !DriverPackage(field.Pkg().Path()) {
		return "", false
	}
	if listedDriverField(driverQueueField, field, structure) {
		return "", true
	}
	for _, listed := range driverTextFields {
		if listedDriverField(listed, field, structure) {
			return listed, false
		}
	}
	return "", false
}

// listedDriverField says whether key, a package path, type and field joined
// by dots, names field of structure: field has key's package and name, and
// structure is the underlying struct of the type key names, under whatever
// name the input gives it.
func listedDriverField(key string, field *types.Var, structure *types.Struct) bool {
	fieldDot := strings.LastIndexByte(key, '.')
	typeDot := strings.LastIndexByte(key[:fieldDot], '.')
	if key[:typeDot] != field.Pkg().Path() || key[fieldDot+1:] != field.Name() {
		return false
	}
	declared, ok := field.Pkg().Scope().Lookup(key[typeDot+1 : fieldDot]).(*types.TypeName)
	return ok && types.Identical(declared.Type().Underlying(), structure)
}

// driverTextStruct names typ, a struct type or a pointer to one, where a
// field of it is a driver text field (driverTextField), or is "".
func driverTextStruct(typ types.Type) string {
	structure := structOf(typ)
	if structure == nil {
		return ""
	}
	for i := range structure.NumFields() {
		if key, queue := driverTextField(typ, i); key != "" || queue {
			return driverStructName(typ)
		}
	}
	return ""
}

// driverStructName is typ, or the type typ points to, as its package name
// and type name.
func driverStructName(typ types.Type) string {
	if pointer, ok := typ.Underlying().(*types.Pointer); ok {
		typ = pointer.Elem()
	}
	if named, ok := types.Unalias(typ).(*types.Named); ok && named.Obj().Pkg() != nil {
		return named.Obj().Pkg().Name() + "." + named.Obj().Name()
	}
	return types.TypeString(typ, (*types.Package).Name)
}
