package claimwalk

import (
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/types/typeutil"
)

// An interface value the input makes that reaches code outside the input
// lets that code call the methods of the value's dynamic type, and the walk
// reads no body outside the input. indexOutsideCalls lists, at each
// instruction where such a value reaches that code, the input methods the
// code can call there (exposureOf), and so it does at a call of a generic
// function outside the input for the methods each type argument gives its
// type parameter's constraint. A method listed there has callers the walk
// does not read: staticCallers gives it no complete caller set, and the
// initialization-order proof counts it as called where the value reaches that
// code.
//
// The value reaches that code (flowOfInterface) where it is an argument of a
// call outside the input, of an unresolved call, of an interface call that a
// type outside the input can serve (implementedInInput) or of a builtin other
// than print and println; where it is stored in memory other than a field of
// an input struct, a local, a package variable of the input or an element of a container;
// where it is returned by a function whose value escapes a static call or
// that code outside the input can call; and at any other use the walk does
// not follow. A call of a function of methodlessOutsideCalls is no such call
// where its result gives that code no way to the value's type
// (closedTypeResult). The walk follows it through interface conversions,
// phis, type assertions to an interface type, closure bindings, the
// parameters of the input functions a call runs, the results of the input
// calls of a function that returns it, the loads of the memory that holds it,
// and the containers that hold it. A container is an array, a pointer to one
// or a slice, an element of which holds the value: the array a store of the
// value into an element writes, where each array the store can write has
// allocations whose every alias the walk follows (arrayOrigins), and each
// value the closed uses of a container give (followContainerUse). A field of
// an input struct holds it, or a container of it, wherever the walk reads
// that field, and where code outside the input can read the field through
// reflection (exposureOf), the value reaches that code where the struct does.
//
// The functions a call of a function value runs resolve through the static
// callers of parameters, and a method that code outside the input can call
// has no complete set of them, so the index repeats its pass until no method
// gains such a caller.
type outsideEscape struct {
	made *ssa.MakeInterface
	at   ssa.Instruction
}

// outsideIndex is one pass of indexOutsideCalls.
type outsideIndex struct {
	program *sourceProgram
	// callees caches the resolution of each function value a call runs.
	callees map[ssa.Value]calleeSet
	// marked holds the methods this pass finds code outside the input calls.
	marked map[*ssa.Function]bool
}

// calleeSet is the resolution of a function value: the functions it can be,
// none for a value that holds no function, or, where it does not resolve,
// the reason.
type calleeSet struct {
	functions []*ssa.Function
	reason    string
}

// outsideServers are the types declared outside the input that can serve an
// interface call (implementedInInput): named holds each named type of a
// package outside the input that the walk's type information holds, other
// than interfaces, and instances, by generic type, each instance of one that
// the input writes or makes an interface value of. closed caches
// implementedInInput by interface type.
type outsideServers struct {
	named     []*types.Named
	instances map[*types.TypeName][]types.Type
	closed    typeutil.Map
}

// outsideCaller is where a value reaches code outside the input that can
// call function, or nil where no such code can.
func (p *sourceProgram) outsideCaller(function *ssa.Function) ssa.Instruction {
	if at := p.flow.outsideCalled[function]; at != nil {
		return at
	}
	if origin := function.Origin(); origin != nil {
		return p.flow.outsideCalled[origin]
	}
	return nil
}

func (p *sourceProgram) indexOutsideCalls() {
	p.flow.outside = map[ssa.Instruction][]*ssa.Function{}
	p.flow.outsideCalled = map[*ssa.Function]ssa.Instruction{}
	p.flow.servers = p.collectOutsideServers()
	for {
		known := len(p.flow.outsideCalled)
		index := &outsideIndex{program: p, callees: map[ssa.Value]calleeSet{}, marked: map[*ssa.Function]bool{}}
		index.pass()
		if len(p.flow.outsideCalled) == known {
			return
		}
	}
}

func (p *sourceProgram) collectOutsideServers() *outsideServers {
	servers := &outsideServers{instances: map[*types.TypeName][]types.Type{}}
	for _, pkg := range p.program.AllPackages() {
		if p.flow.input[pkg.Pkg] {
			continue
		}
		scope := pkg.Pkg.Scope()
		for _, name := range scope.Names() {
			object, ok := scope.Lookup(name).(*types.TypeName)
			if !ok || object.IsAlias() {
				continue
			}
			if named, ok := object.Type().(*types.Named); ok && !types.IsInterface(named) {
				servers.named = append(servers.named, named)
			}
		}
	}
	instance := func(typ types.Type) {
		if pointer, ok := typ.Underlying().(*types.Pointer); ok {
			typ = pointer.Elem()
		}
		if named, ok := types.Unalias(typ).(*types.Named); ok && named.TypeArgs().Len() > 0 && !p.flow.input[named.Obj().Pkg()] {
			origin := named.Origin().Obj()
			servers.instances[origin] = append(servers.instances[origin], named)
		}
	}
	for _, pkg := range p.packages {
		for _, written := range pkg.TypesInfo.Instances {
			instance(written.Type)
		}
	}
	for _, function := range p.functions {
		for _, block := range function.Blocks {
			for _, made := range block.Instrs {
				if made, ok := made.(*ssa.MakeInterface); ok {
					instance(made.X.Type())
				}
			}
		}
	}
	return servers
}

func (x *outsideIndex) pass() {
	p := x.program
	var made []*ssa.MakeInterface
	var generic []ssa.CallInstruction
	for _, function := range p.functions {
		for _, block := range function.Blocks {
			for _, instruction := range block.Instrs {
				switch instruction := instruction.(type) {
				case *ssa.MakeInterface:
					made = append(made, instruction)
				case ssa.CallInstruction:
					if callee := instruction.Common().StaticCallee(); callee != nil && len(callee.TypeArgs()) > 0 && !p.flow.input[functionPackage(callee)] {
						generic = append(generic, instruction)
					}
				}
			}
		}
	}
	contents := map[fieldKey][]*ssa.MakeInterface{}
	returns := map[*ssa.Function][]outsideEscape{}
	var queue []outsideEscape
	for _, instruction := range made {
		exposed := p.exposureOf(instruction.X.Type())
		if len(exposed.methods) == 0 && len(exposed.fields) == 0 {
			continue
		}
		flow := x.flowOfInterface(instruction)
		for _, at := range flow.escapes {
			queue = append(queue, outsideEscape{instruction, at})
		}
		for _, key := range flow.stored {
			contents[key] = append(contents[key], instruction)
		}
		for _, returned := range flow.returned {
			returns[returned.Parent()] = append(returns[returned.Parent()], outsideEscape{instruction, returned})
		}
	}
	// called records that code outside the input that at reaches can call
	// method; a value the method returns then reaches that code too.
	called := func(at ssa.Instruction, method *ssa.Function) {
		if !slices.Contains(p.flow.outside[at], method) {
			p.flow.outside[at] = append(p.flow.outside[at], method)
		}
		if p.flow.outsideCalled[method] == nil {
			p.flow.outsideCalled[method] = at
		}
		if x.marked[method] {
			return
		}
		x.marked[method] = true
		queue = append(queue, returns[method]...)
		for _, instance := range p.instances[method] {
			queue = append(queue, returns[instance]...)
		}
	}
	for _, call := range generic {
		callee := call.Common().StaticCallee()
		parameters, arguments := callee.TypeParams(), callee.TypeArgs()
		if parameters.Len() != len(arguments) {
			continue
		}
		for i, argument := range arguments {
			constraint, ok := parameters.At(i).Constraint().Underlying().(*types.Interface)
			if !ok {
				continue
			}
			methods := p.program.MethodSets.MethodSet(argument)
			for j := range constraint.NumMethods() {
				named := constraint.Method(j)
				if selection := methods.Lookup(named.Pkg(), named.Name()); selection != nil {
					if method := p.inputMethod(selection); method != nil {
						called(call, method)
					}
				}
			}
		}
	}
	seen := map[outsideEscape]bool{}
	for len(queue) > 0 {
		escape := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if seen[escape] {
			continue
		}
		seen[escape] = true
		exposed := p.exposureOf(escape.made.X.Type())
		for _, method := range exposed.methods {
			called(escape.at, method)
		}
		for _, key := range exposed.fields {
			for _, made := range contents[key] {
				queue = append(queue, outsideEscape{made, escape.at})
			}
		}
	}
}

// inputMethod is the input function a method selection calls, or nil for a
// method outside the input or of an interface.
func (p *sourceProgram) inputMethod(selection *types.Selection) *ssa.Function {
	object := selection.Obj().(*types.Func).Origin()
	function := p.program.FuncValue(object)
	if function == nil || !p.flow.input[functionPackage(function)] {
		return nil
	}
	return function
}

// exposure is what code outside the input can reach from a value it holds
// as an interface: the input methods it can call, and the fields of input
// structs that can hold an interface value (holdsInterface) and that it can
// read.
type exposure struct {
	methods []*ssa.Function
	fields  []fieldKey
}

// exposureOf is the exposure of a value of dynamic type typ. Code outside the
// input can call each exported method of typ, since it can assert the value
// to any interface, and through reflection each exported method of a type it
// reaches from typ through pointers, slices, arrays, maps, channels and the
// exported and embedded fields of structs, with the methods of its pointer
// where reflection can address the value. An unexported method has a name
// only its own package can write.
func (p *sourceProgram) exposureOf(typ types.Type) exposure {
	if cached, ok := p.flow.exposures.At(typ).(*exposure); ok {
		return *cached
	}
	out := &exposure{}
	var seen [2]typeutil.Map
	var visit func(types.Type, bool)
	visit = func(typ types.Type, addressable bool) {
		mode := 0
		if addressable {
			mode = 1
		}
		if seen[mode].At(typ) != nil {
			return
		}
		seen[mode].Set(typ, true)
		if _, parameter := types.Unalias(typ).(*types.TypeParam); parameter {
			return
		}
		receiver := typ
		if _, pointer := typ.Underlying().(*types.Pointer); addressable && !pointer && !types.IsInterface(typ) {
			receiver = types.NewPointer(typ)
		}
		methods := p.program.MethodSets.MethodSet(receiver)
		for i := range methods.Len() {
			if !methods.At(i).Obj().Exported() {
				continue
			}
			if method := p.inputMethod(methods.At(i)); method != nil && !slices.Contains(out.methods, method) {
				out.methods = append(out.methods, method)
			}
		}
		switch underlying := typ.Underlying().(type) {
		case *types.Pointer:
			visit(underlying.Elem(), true)
		case *types.Slice:
			visit(underlying.Elem(), true)
		case *types.Array:
			visit(underlying.Elem(), addressable)
		case *types.Map:
			visit(underlying.Key(), false)
			visit(underlying.Elem(), false)
		case *types.Chan:
			visit(underlying.Elem(), false)
		case *types.Struct:
			for i := range underlying.NumFields() {
				field := underlying.Field(i)
				if !field.Exported() && !field.Embedded() {
					continue
				}
				if holdsInterface(field.Type()) {
					if key, declared := p.fieldKeyOf(underlying, i); declared != nil && !slices.Contains(out.fields, key) {
						out.fields = append(out.fields, key)
					}
				}
				visit(field.Type(), addressable)
			}
		}
	}
	visit(typ, false)
	p.flow.exposures.Set(typ, out)
	return *out
}

// implementedInInput says whether only input methods serve an interface call
// of typ, an interface type: a method of typ is unexported and declared in the
// input, or no type outside the input can serve it. A named type of the
// outside servers, or its pointer, can serve it where it has typ's methods.
// A generic one can where it declares or promotes a method of each of typ's
// names (genericHasMethodNames): Go embeds no type parameter, so every
// instance has the method names of its generic type, and only their
// signatures vary. Where typ names a type the input declares, only an
// instance whose type arguments name it can match: then each such instance
// the input writes or makes an interface value of is checked.
func (p *sourceProgram) implementedInInput(typ types.Type) bool {
	if closed, ok := p.flow.servers.closed.At(typ).(bool); ok {
		return closed
	}
	closed := p.servedOnlyByInput(typ)
	p.flow.servers.closed.Set(typ, closed)
	return closed
}

func (p *sourceProgram) servedOnlyByInput(typ types.Type) bool {
	iface, ok := typ.Underlying().(*types.Interface)
	if !ok || iface.NumMethods() == 0 {
		return false
	}
	for i := range iface.NumMethods() {
		if method := iface.Method(i); !method.Exported() && p.flow.input[method.Pkg()] {
			return true
		}
	}
	names := p.namesInputType(iface, map[types.Type]bool{})
	implements := func(typ types.Type) bool {
		return types.Implements(typ, iface) || types.Implements(types.NewPointer(typ), iface)
	}
	first := iface.Method(0).Name()
	for _, named := range p.flow.servers.named {
		if !mayHaveMethod(named, first) {
			continue
		}
		if named.TypeParams().Len() == 0 {
			if implements(named) {
				return false
			}
			continue
		}
		if !names {
			if genericHasMethodNames(named, iface) {
				return false
			}
			continue
		}
		for _, instance := range p.flow.servers.instances[named.Obj()] {
			if implements(instance) {
				return false
			}
		}
	}
	return true
}

// genericHasMethodNames says whether named, a generic type, or its pointer,
// declares or promotes a method of each name of iface's methods.
func genericHasMethodNames(named *types.Named, iface *types.Interface) bool {
	for i := range iface.NumMethods() {
		method := iface.Method(i)
		object, _, _ := types.LookupFieldOrMethod(types.NewPointer(named), false, method.Pkg(), method.Name())
		if _, ok := object.(*types.Func); !ok {
			return false
		}
	}
	return true
}

// mayHaveMethod says whether named declares a method name or, through an
// embedded field of its struct, can promote one.
func mayHaveMethod(named *types.Named, name string) bool {
	for i := range named.NumMethods() {
		if named.Method(i).Name() == name {
			return true
		}
	}
	structure, ok := named.Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for i := range structure.NumFields() {
		if structure.Field(i).Embedded() {
			return true
		}
	}
	return false
}

// namesInputType says whether typ is, or is built from, a named type the input
// declares.
func (p *sourceProgram) namesInputType(typ types.Type, seen map[types.Type]bool) bool {
	if seen[typ] {
		return false
	}
	seen[typ] = true
	switch typ := types.Unalias(typ).(type) {
	case *types.Named:
		if typ.Obj().Pkg() != nil && p.flow.input[typ.Obj().Pkg()] {
			return true
		}
		for i := range typ.TypeArgs().Len() {
			if p.namesInputType(typ.TypeArgs().At(i), seen) {
				return true
			}
		}
	case *types.Pointer:
		return p.namesInputType(typ.Elem(), seen)
	case *types.Slice:
		return p.namesInputType(typ.Elem(), seen)
	case *types.Array:
		return p.namesInputType(typ.Elem(), seen)
	case *types.Chan:
		return p.namesInputType(typ.Elem(), seen)
	case *types.Map:
		return p.namesInputType(typ.Key(), seen) || p.namesInputType(typ.Elem(), seen)
	case *types.Signature:
		for _, tuple := range []*types.Tuple{typ.Params(), typ.Results()} {
			for i := range tuple.Len() {
				if p.namesInputType(tuple.At(i).Type(), seen) {
					return true
				}
			}
		}
	case *types.Struct:
		for i := range typ.NumFields() {
			if p.namesInputType(typ.Field(i).Type(), seen) {
				return true
			}
		}
	case *types.Interface:
		for i := range typ.NumMethods() {
			if p.namesInputType(typ.Method(i).Type(), seen) {
				return true
			}
		}
	}
	return false
}

// interfaceFlow is where the walk follows an interface value: escapes, the
// instructions where it reaches code outside the input; stored, the fields of
// input structs that hold it or a container of it; and returned, each return
// that gives it, or a container of it, to the input calls of its function.
type interfaceFlow struct {
	escapes  []ssa.Instruction
	stored   []fieldKey
	returned []*ssa.Return
}

// flowMode is what a value the walk follows holds of the interface value.
type flowMode uint8

const (
	// heldValue is the interface value itself.
	heldValue flowMode = iota
	// heldInMemory is the address of memory that holds it: a local, a
	// package variable, a closure's capture of a local or an element of a
	// container.
	heldInMemory
	// heldInContainer is a container: an array, a pointer to an array or a
	// slice, an element of which can hold it.
	heldInContainer
	// heldInContainerMemory is the address of memory that holds a
	// container: a local, a package variable of the input or a closure's
	// capture of a local.
	heldInContainerMemory
)

// flowValue is a value the walk follows and what it holds.
type flowValue struct {
	value ssa.Value
	mode  flowMode
}

func (x *outsideIndex) flowOfInterface(made *ssa.MakeInterface) interfaceFlow {
	p := x.program
	var flow interfaceFlow
	seen := map[flowValue]bool{}
	var queue []flowValue
	follow := func(value ssa.Value, mode flowMode) {
		held := flowValue{value, mode}
		if value != nil && !seen[held] {
			seen[held] = true
			queue = append(queue, held)
		}
	}
	follow(made, heldValue)
	for len(queue) > 0 {
		held := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if free, ok := held.value.(*ssa.FreeVar); ok && held.mode != heldValue {
			// A capture is the memory, or the container, that each closure
			// of its function binds.
			index := slices.Index(free.Parent().FreeVars, free)
			for _, closure := range p.flow.closures[free.Parent()] {
				follow(closure.Bindings[index], held.mode)
			}
		}
		for _, use := range p.references(held.value) {
			var followed bool
			switch held.mode {
			case heldValue:
				followed = x.followInterfaceUse(held.value, use, &flow, follow)
			case heldInContainer:
				followed = x.followContainerUse(held.value, use, &flow, follow)
			default:
				followed = followMemoryUse(held.value, held.mode, use, follow)
			}
			if !followed {
				flow.escapes = append(flow.escapes, use)
			}
		}
	}
	return flow
}

// followMemoryUse follows what the memory at address holds, the interface
// value or a container of it as mode says, through use, and reports whether
// the walk follows that use: a load gives what the memory holds, a store of
// another value and a DebugRef read nothing of it, and a closure's capture of
// the memory is that memory.
func followMemoryUse(address ssa.Value, mode flowMode, use ssa.Instruction, follow func(ssa.Value, flowMode)) bool {
	switch use := use.(type) {
	case *ssa.DebugRef:
		return true
	case *ssa.UnOp:
		if use.Op != token.MUL {
			return false
		}
		if mode == heldInContainerMemory {
			follow(use, heldInContainer)
		} else {
			follow(use, heldValue)
		}
		return true
	case *ssa.Store:
		return use.Addr == address
	case *ssa.MakeClosure:
		for i, binding := range use.Bindings {
			if binding == address {
				follow(use.Fn.(*ssa.Function).FreeVars[i], mode)
			}
		}
		return true
	}
	return false
}

// followInterfaceUse follows the interface value through use and reports
// whether the walk follows that use.
func (x *outsideIndex) followInterfaceUse(value ssa.Value, use ssa.Instruction, flow *interfaceFlow, follow func(ssa.Value, flowMode)) bool {
	p := x.program
	switch use := use.(type) {
	case *ssa.DebugRef, *ssa.BinOp:
		// A comparison of interface values calls no method.
		return true
	case *ssa.ChangeInterface:
		follow(use, heldValue)
		return true
	case *ssa.ChangeType:
		follow(use, heldValue)
		return true
	case *ssa.Phi:
		follow(use, heldValue)
		return true
	case *ssa.TypeAssert:
		if !types.IsInterface(use.AssertedType) {
			return true
		}
		if !use.CommaOk {
			follow(use, heldValue)
			return true
		}
		for _, extracted := range p.references(use) {
			if extracted, ok := extracted.(*ssa.Extract); ok && extracted.Index == 0 {
				follow(extracted, heldValue)
			}
		}
		return true
	case *ssa.MakeClosure:
		for i, binding := range use.Bindings {
			if binding == value {
				follow(use.Fn.(*ssa.Function).FreeVars[i], heldValue)
			}
		}
		return true
	case *ssa.Store:
		if use.Val != value {
			return false
		}
		switch address := use.Addr.(type) {
		case *ssa.FieldAddr:
			key, field := p.fieldKeyOf(address.X.Type(), address.Field)
			if field == nil || !p.flow.input[field.Pkg()] || p.flow.fieldIssue[key] != "" {
				return false
			}
			if !slices.Contains(flow.stored, key) {
				flow.stored = append(flow.stored, key)
			}
			for _, load := range p.flow.fieldLoads[key] {
				follow(load, heldValue)
			}
			return true
		case *ssa.Alloc, *ssa.FreeVar:
			follow(address, heldInMemory)
			return true
		case *ssa.Global:
			// Code outside the input reads its own package's variables.
			if !p.flow.input[address.Pkg.Pkg] {
				return false
			}
			follow(address, heldInMemory)
			return true
		case *ssa.IndexAddr:
			// The element of an array whose every alias the walk follows:
			// each value that allocates the array is a container.
			origins, owned := p.arrayOrigins(address.X, map[ssa.Value]bool{})
			if !owned {
				return false
			}
			for _, origin := range origins {
				follow(origin, heldInContainer)
			}
			return true
		}
		return false
	case *ssa.Return:
		return x.followReturn(value, heldValue, use, flow, follow)
	case ssa.CallInstruction:
		return x.followCallArgument(value, heldValue, use, follow)
	}
	return false
}

// followContainerUse follows the interface value that an element of
// container can hold through use, and reports whether the walk follows that
// use. The address of an element is memory that holds the value, and an
// Index of an array gives it. A slice of the container, a phi, a ChangeType
// and the load of an array through a pointer to it are containers. A store
// of other values into a pointer to an array writes nothing of it; a store of
// the container goes on in followStoredContainer. A closure's capture of the
// container, a return to the input calls of its function (followReturn), an
// argument of a call (followCallArgument), a builtin among them, and a
// DebugRef are followed; any other use is not.
func (x *outsideIndex) followContainerUse(container ssa.Value, use ssa.Instruction, flow *interfaceFlow, follow func(ssa.Value, flowMode)) bool {
	switch use := use.(type) {
	case *ssa.DebugRef:
		return true
	case *ssa.IndexAddr:
		follow(use, heldInMemory)
		return true
	case *ssa.Index:
		follow(use, heldValue)
		return true
	case *ssa.Slice:
		follow(use, heldInContainer)
		return true
	case *ssa.Phi:
		follow(use, heldInContainer)
		return true
	case *ssa.ChangeType:
		follow(use, heldInContainer)
		return true
	case *ssa.UnOp:
		if use.Op == token.MUL {
			follow(use, heldInContainer)
			return true
		}
	case *ssa.Store:
		if use.Addr == container {
			return true
		}
		return x.followStoredContainer(container, use.Addr, flow, follow)
	case *ssa.MakeClosure:
		for i, binding := range use.Bindings {
			if binding == container {
				follow(use.Fn.(*ssa.Function).FreeVars[i], heldInContainer)
			}
		}
		return true
	case *ssa.Return:
		return x.followReturn(container, heldInContainer, use, flow, follow)
	case ssa.CallInstruction:
		return x.followCallArgument(container, heldInContainer, use, follow)
	}
	return false
}

// followStoredContainer follows container, stored at address, into the
// memory there, and reports whether the walk follows that store: each read
// of a field of an input struct, of slice or array type, is a container, as
// each read of an interface field holds an interface value; and a local, a
// package variable of the input or a closure's capture of a local holds the
// container, or, where the container is an array, is a container itself.
func (x *outsideIndex) followStoredContainer(container, address ssa.Value, flow *interfaceFlow, follow func(ssa.Value, flowMode)) bool {
	p := x.program
	switch address := address.(type) {
	case *ssa.FieldAddr:
		key, field := p.fieldKeyOf(address.X.Type(), address.Field)
		if field == nil || !p.flow.input[field.Pkg()] || p.flow.fieldIssue[key] != "" || !holdsInterface(field.Type()) {
			return false
		}
		if !slices.Contains(flow.stored, key) {
			flow.stored = append(flow.stored, key)
		}
		for _, load := range p.flow.fieldLoads[key] {
			follow(load, heldInContainer)
		}
		return true
	case *ssa.Global:
		if !p.flow.input[address.Pkg.Pkg] {
			return false
		}
	case *ssa.Alloc, *ssa.FreeVar:
	default:
		return false
	}
	if _, array := container.Type().Underlying().(*types.Array); array {
		follow(address, heldInContainer)
	} else {
		follow(address, heldInContainerMemory)
	}
	return true
}

// followReturn follows value, which use returns and which holds the
// interface value as mode says, into the results of each input call of use's
// function, and reports whether those calls are all its callers.
func (x *outsideIndex) followReturn(value ssa.Value, mode flowMode, use *ssa.Return, flow *interfaceFlow, follow func(ssa.Value, flowMode)) bool {
	p := x.program
	callers, complete := p.listedCallers(use.Parent())
	if !complete {
		return false
	}
	if !slices.Contains(flow.returned, use) {
		flow.returned = append(flow.returned, use)
	}
	single := use.Parent().Signature.Results().Len() == 1
	for index, result := range use.Results {
		if result != value {
			continue
		}
		for _, caller := range callers {
			call := caller.Value()
			if call == nil {
				continue
			}
			if single {
				follow(call, mode)
				continue
			}
			for _, extracted := range p.references(call) {
				if extracted, ok := extracted.(*ssa.Extract); ok && extracted.Index == index {
					follow(extracted, mode)
				}
			}
		}
	}
	return true
}

// followCallArgument follows value, the interface value or a container of it
// as mode says, into the parameters of each input function call runs that
// takes it, and reports whether call runs only such functions or a function
// of methodlessOutsideCalls whose result stays closed (closedTypeResult). A
// slice spread into a variadic call is its last parameter. Where the value is
// only an interface call's receiver, the call runs the method of its dynamic
// type. A call of a function value that resolves to no function runs no
// code, so the value reaches nothing there, and one that does not resolve
// lets it escape. A container given to a builtin goes on in
// followContainerBuiltin.
func (x *outsideIndex) followCallArgument(value ssa.Value, mode flowMode, call ssa.CallInstruction, follow func(ssa.Value, flowMode)) bool {
	p := x.program
	common := call.Common()
	if !slices.Contains(common.Args, value) {
		return common.IsInvoke() && common.Value == value
	}
	if builtin, ok := common.Value.(*ssa.Builtin); ok {
		if mode == heldInContainer {
			return p.followContainerBuiltin(value, call, builtin.Name(), follow)
		}
		// print and println write an interface's type and address.
		return builtin.Name() == "print" || builtin.Name() == "println"
	}
	// offset is the position among a callee's parameters of the call's
	// first argument: an interface call's receiver is no argument.
	offset := 0
	var callees []*ssa.Function
	switch {
	case common.IsInvoke():
		if !p.implementedInInput(common.Value.Type()) {
			return false
		}
		offset = 1
		for _, method := range p.flow.invoked[call] {
			callees = append(callees, method)
			callees = append(callees, p.instances[method]...)
		}
	case common.StaticCallee() != nil:
		if object, ok := common.StaticCallee().Object().(*types.Func); ok && methodlessOutsideCalls[object.FullName()] != "" && p.closedTypeResult(call) {
			return true
		}
		callees = []*ssa.Function{common.StaticCallee()}
	default:
		resolved, cached := x.callees[common.Value]
		if !cached {
			resolved.functions, resolved.reason = p.resolveFunctionValue(common.Value, map[ssa.Value]bool{})
			x.callees[common.Value] = resolved
		}
		if resolved.reason != "" {
			return false
		}
		callees = resolved.functions
	}
	for _, callee := range callees {
		if len(callee.Blocks) == 0 || !p.flow.input[functionPackage(callee)] {
			return false
		}
		for i, argument := range common.Args {
			if argument == value && i+offset < len(callee.Params) {
				follow(callee.Params[i+offset], mode)
			}
		}
	}
	return true
}

// followContainerBuiltin follows the interface value that container can hold
// through a call of the builtin name, and reports whether the walk follows
// that call: len and cap read no element, the result of append is a
// container, and copy writes the elements of its source into its
// destination. Where append spreads the container into its base, or copy
// copies it, its elements go into the array the base or the destination
// shares, whose aliases the walk must all follow: each value that allocates
// that array (arrayOrigins) is a container.
func (p *sourceProgram) followContainerBuiltin(container ssa.Value, call ssa.CallInstruction, name string, follow func(ssa.Value, flowMode)) bool {
	arguments := call.Common().Args
	switch name {
	case "len", "cap":
		return true
	case "append", "copy":
		if len(arguments) == 2 && arguments[1] == container {
			origins, owned := p.arrayOrigins(arguments[0], map[ssa.Value]bool{})
			if !owned {
				return false
			}
			for _, origin := range origins {
				follow(origin, heldInContainer)
			}
		}
		if result := call.Value(); name == "append" && result != nil {
			follow(result, heldInContainer)
		}
		return true
	}
	return false
}

// arrayOrigins lists the values that allocate each array slice can share,
// where slice is a slice or a pointer to an array: a MakeSlice, an Alloc of
// an array, and an append, whose result can be a new array as well as its
// base's. It reads through slicing, phis, ChangeTypes, the base of an append
// and the loads of memory whose every store it reads (memoryStores); a nil
// slice shares none. owned is false where an array can come from any other
// value, a parameter, a field or the result of a call among them, whose other
// aliases the walk does not read. seen holds the values already read.
func (p *sourceProgram) arrayOrigins(slice ssa.Value, seen map[ssa.Value]bool) ([]ssa.Value, bool) {
	if seen[slice] {
		return nil, true
	}
	seen[slice] = true
	switch value := slice.(type) {
	case *ssa.Const:
		return nil, value.IsNil()
	case *ssa.MakeSlice:
		return []ssa.Value{value}, true
	case *ssa.Alloc:
		if pointer, ok := value.Type().Underlying().(*types.Pointer); ok {
			if _, array := pointer.Elem().Underlying().(*types.Array); array {
				return []ssa.Value{value}, true
			}
		}
	case *ssa.Slice:
		return p.arrayOrigins(value.X, seen)
	case *ssa.ChangeType:
		return p.arrayOrigins(value.X, seen)
	case *ssa.Phi:
		return p.originsOf(value.Edges, seen)
	case *ssa.Call:
		if builtin, ok := value.Call.Value.(*ssa.Builtin); ok && builtin.Name() == "append" {
			origins, owned := p.arrayOrigins(value.Call.Args[0], seen)
			return append(origins, value), owned
		}
	case *ssa.UnOp:
		if value.Op == token.MUL {
			stored, owned := p.memoryStores(value.X, seen)
			if !owned {
				return nil, false
			}
			return p.originsOf(stored, seen)
		}
	}
	return nil, false
}

// originsOf is arrayOrigins of each of values.
func (p *sourceProgram) originsOf(values []ssa.Value, seen map[ssa.Value]bool) ([]ssa.Value, bool) {
	var origins []ssa.Value
	for _, value := range values {
		more, owned := p.arrayOrigins(value, seen)
		if !owned {
			return nil, false
		}
		origins = append(origins, more...)
	}
	return origins, true
}

// memoryStores lists the values the input stores into the memory at
// address: a local, a closure's capture of a local or a package variable of
// the input. owned is false for any other memory, and where the address has
// a use other than a load, a store into it, a closure's capture and a
// DebugRef, through which other code can write the memory. seen holds the
// values already read.
func (p *sourceProgram) memoryStores(address ssa.Value, seen map[ssa.Value]bool) ([]ssa.Value, bool) {
	if seen[address] {
		return nil, true
	}
	seen[address] = true
	var stored []ssa.Value
	switch memory := address.(type) {
	case *ssa.Alloc:
	case *ssa.Global:
		if !p.flow.input[memory.Pkg.Pkg] {
			return nil, false
		}
	case *ssa.FreeVar:
		index := slices.Index(memory.Parent().FreeVars, memory)
		for _, closure := range p.flow.closures[memory.Parent()] {
			bound, owned := p.memoryStores(closure.Bindings[index], seen)
			if !owned {
				return nil, false
			}
			stored = append(stored, bound...)
		}
	default:
		return nil, false
	}
	for _, use := range p.references(address) {
		switch use := use.(type) {
		case *ssa.DebugRef:
			continue
		case *ssa.UnOp:
			if use.Op == token.MUL {
				continue
			}
		case *ssa.Store:
			if use.Addr == address {
				stored = append(stored, use.Val)
				continue
			}
		case *ssa.MakeClosure:
			for i, binding := range use.Bindings {
				if binding != address {
					continue
				}
				bound, owned := p.memoryStores(use.Fn.(*ssa.Function).FreeVars[i], seen)
				if !owned {
					return nil, false
				}
				stored = append(stored, bound...)
			}
			continue
		}
		return nil, false
	}
	return stored, true
}

// holdsInterface says whether a value of typ can hold an interface value the
// walk follows: typ is an interface type, or a slice or an array of one.
func holdsInterface(typ types.Type) bool {
	switch typ := typ.Underlying().(type) {
	case *types.Interface:
		return true
	case *types.Slice:
		return types.IsInterface(typ.Elem())
	case *types.Array:
		return types.IsInterface(typ.Elem())
	}
	return false
}

// methodlessOutsideCalls are the functions outside the input that call no
// method of a value they are given, by full name, each with what it does with
// the value.
var methodlessOutsideCalls = map[string]string{
	"reflect.TypeOf": "gives the value's dynamic type and keeps no reference to the value",
}

// closedTypeResult says whether the reflect.Type that call gives reaches no
// code that can make a value of that type or call a method of it, as
// reflect.New and a Method's Func can: each use of it is a comparison or the
// receiver of a call of a method whose results are all of basic type.
func (p *sourceProgram) closedTypeResult(call ssa.CallInstruction) bool {
	result := call.Value()
	if result == nil {
		return true
	}
	for _, use := range p.references(result) {
		switch use := use.(type) {
		case *ssa.DebugRef, *ssa.BinOp:
			continue
		case ssa.CallInstruction:
			common := use.Common()
			if common.IsInvoke() && common.Value == ssa.Value(result) && !slices.Contains(common.Args, ssa.Value(result)) && basicResults(common.Method) {
				continue
			}
		}
		return false
	}
	return true
}

// basicResults says whether each result of method is of basic type.
func basicResults(method *types.Func) bool {
	results := method.Type().(*types.Signature).Results()
	for i := range results.Len() {
		if _, basic := results.At(i).Type().Underlying().(*types.Basic); !basic {
			return false
		}
	}
	return true
}

// listedCallers lists the calls of function that the input makes: the calls
// of its value that valueCallers follows, a closure's and a callback
// parameter's included, and the interface calls indexInterfaceCallers finds
// of it. complete is false where its value escapes those calls. Code outside
// the input that calls a method is not listed here: indexOutsideCalls adds it.
func (p *sourceProgram) listedCallers(function *ssa.Function) ([]ssa.CallInstruction, bool) {
	callers := slices.Clone(p.flow.invokes[function])
	if origin := function.Origin(); origin != nil {
		callers = append(callers, p.flow.invokes[origin]...)
	}
	referenced, escape := p.valueCallers(function, map[ssa.Value]bool{})
	if escape != nil {
		return nil, false
	}
	return append(callers, referenced...), true
}
