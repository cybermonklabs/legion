package claimwalk

import (
	"fmt"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/types/typeutil"
)

type functionFlow struct {
	input      map[*types.Package]bool
	references map[ssa.Value][]ssa.Instruction
	fields     map[fieldKey][]ssa.Value
	fieldIssue map[fieldKey]string
	// fieldLoads are the reads of each field that can hold an interface
	// value (holdsInterface): an interface field, or a slice or an array
	// of interfaces. They are loads through the field's address and
	// selections of it from a struct value.
	fieldLoads map[fieldKey][]ssa.Value
	// structs holds one struct type of each set of types identical but for
	// their tags, by the names of their fields, and canonical the one of
	// each struct type the walk meets.
	structs   map[string][]*types.Struct
	canonical map[*types.Struct]*types.Struct
	closures  map[*ssa.Function][]*ssa.MakeClosure
	invokes   map[*ssa.Function][]ssa.CallInstruction
	invoked   map[ssa.CallInstruction][]*ssa.Function
	servers   *outsideServers
	// resolvingCallers guards recursive attempts to resolve the callee of
	// a call that takes a callback. Such a cycle proves no closed callee set.
	resolvingCallers map[ssa.CallInstruction]bool
	// outside holds, at each instruction where a value reaches code outside
	// the input, the input methods that code can call on it, and
	// outsideCalled, for each such method, the first such instruction.
	outside       map[ssa.Instruction][]*ssa.Function
	outsideCalled map[*ssa.Function]ssa.Instruction
	// exposures caches exposureOf by type.
	exposures typeutil.Map
	// atomic maps each closed-location candidate to its cell. Fields of
	// identical struct types share a cell, as function fields do.
	atomic map[ssa.Value]*atomicPointerCell
}

// fieldKey names a field by its position in a struct type. Struct types
// identical but for their tags convert to one another, so a field of one is
// that field of each: they share one key, the first of them the walk meets.
type fieldKey struct {
	structure *types.Struct
	index     int
}

type atomicPointerCell struct {
	addresses []ssa.Value
	stored    []ssa.Value
	depends   []*atomicPointerCell
	issue     string
}

func (p *sourceProgram) indexFunctionFlow() {
	p.flow = functionFlow{
		input: map[*types.Package]bool{}, references: map[ssa.Value][]ssa.Instruction{},
		fields: map[fieldKey][]ssa.Value{}, fieldIssue: map[fieldKey]string{},
		fieldLoads: map[fieldKey][]ssa.Value{}, structs: map[string][]*types.Struct{},
		canonical: map[*types.Struct]*types.Struct{}, closures: map[*ssa.Function][]*ssa.MakeClosure{},
	}
	p.flow.invokes = map[*ssa.Function][]ssa.CallInstruction{}
	p.flow.invoked = map[ssa.CallInstruction][]*ssa.Function{}
	p.flow.resolvingCallers = map[ssa.CallInstruction]bool{}
	for _, pkg := range p.packages {
		p.flow.input[pkg.Types] = true
	}
	var operands []*ssa.Value
	for _, fn := range p.functions {
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				operands = instruction.Operands(operands[:0])
				for _, operand := range operands {
					if operand == nil || *operand == nil {
						continue
					}
					switch (*operand).(type) {
					case *ssa.Global, *ssa.Function:
						p.flow.references[*operand] = append(p.flow.references[*operand], instruction)
					}
				}
				switch instruction := instruction.(type) {
				case *ssa.MakeClosure:
					function := instruction.Fn.(*ssa.Function)
					p.flow.closures[function] = append(p.flow.closures[function], instruction)
				case *ssa.Store:
					if address, ok := instruction.Addr.(*ssa.FieldAddr); ok {
						if key, field := p.fieldKeyOf(address.X.Type(), address.Field); field != nil {
							p.flow.fields[key] = append(p.flow.fields[key], instruction.Val)
						}
					}
				case *ssa.Field:
					if key, field := p.fieldKeyOf(instruction.X.Type(), instruction.Field); field != nil && holdsInterface(field.Type()) {
						p.flow.fieldLoads[key] = append(p.flow.fieldLoads[key], instruction)
					}
				case *ssa.ChangeType:
					p.indexStructConversion(instruction.X.Type(), instruction.Type())
				case *ssa.FieldAddr:
					key, field := p.fieldKeyOf(instruction.X.Type(), instruction.Field)
					if field == nil {
						continue
					}
					for _, use := range *instruction.Referrers() {
						switch use := use.(type) {
						case *ssa.UnOp:
							if use.Op == token.MUL {
								if holdsInterface(field.Type()) {
									p.flow.fieldLoads[key] = append(p.flow.fieldLoads[key], use)
								}
								continue
							}
						case *ssa.Store:
							if use.Addr == instruction {
								continue
							}
						case ssa.CallInstruction:
							if atomicPointerMethod(use) != "" && use.Common().Args[0] == instruction {
								continue
							}
						case *ssa.DebugRef:
							continue
						}
						p.flow.fieldIssue[key] = "the field's address escapes the load/store rule"
						if atomicPointerAddress(instruction.Type()) {
							p.flow.fieldIssue[key] += fmt.Sprintf(" through %T at %s", use, p.at(use))
						}
					}
				}
			}
		}
	}
	p.indexAtomicCells()
	p.indexInterfaceCallers()
	p.indexOutsideCalls()
}

// atomicPointerAddress identifies *sync/atomic.Pointer[T], including aliases,
// by the declared generic type, not by a receiver's method names.
func atomicPointerAddress(typ types.Type) bool {
	pointer, ok := types.Unalias(typ).(*types.Pointer)
	if !ok {
		return false
	}
	named, ok := types.Unalias(pointer.Elem()).(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "sync/atomic" && named.Obj().Name() == "Pointer" && named.TypeArgs().Len() == 1
}

// atomicPointerMethod names one of the four cell operations only for a static
// call of that method on sync/atomic.Pointer[T].
func atomicPointerMethod(call ssa.CallInstruction) string {
	common := call.Common()
	function := common.StaticCallee()
	if function == nil || common.IsInvoke() || function.Signature.Recv() == nil || !atomicPointerAddress(function.Signature.Recv().Type()) || len(common.Args) == 0 {
		return ""
	}
	object, ok := function.Object().(*types.Func)
	if !ok || object.Pkg() == nil || object.Pkg().Path() != "sync/atomic" {
		return ""
	}
	switch object.Name() {
	case "Load":
		if len(common.Args) == 1 {
			return "Load"
		}
	case "Store", "Swap":
		if len(common.Args) == 2 {
			return object.Name()
		}
	case "CompareAndSwap":
		if len(common.Args) == 3 {
			return "CompareAndSwap"
		}
	}
	return ""
}

func atomicPointerNewArgument(method string) int {
	switch method {
	case "Store", "Swap":
		return 1
	case "CompareAndSwap":
		return 2
	default:
		return -1
	}
}

// atomicPointerStoreCell gives the modeled cell to which call stores value.
// Using value as the receiver or as CompareAndSwap's old argument is not a
// store of it and does not satisfy the stored-pointer rule.
func (p *sourceProgram) atomicPointerStoreCell(call ssa.CallInstruction, value ssa.Value) *atomicPointerCell {
	index := atomicPointerNewArgument(atomicPointerMethod(call))
	if index < 0 || call.Common().Args[index] != value {
		return nil
	}
	for i, argument := range call.Common().Args {
		if i != index && argument == value {
			return nil
		}
	}
	return p.flow.atomic[call.Common().Args[0]]
}

// indexAtomicCells closes the uses before any callee or outside-caller proof
// reads a cell. Its contents include nil and every pointer an input Store,
// Swap or CompareAndSwap can write, without relying on execution order.
func (p *sourceProgram) indexAtomicCells() {
	p.flow.atomic = map[ssa.Value]*atomicPointerCell{}
	fields := map[fieldKey]*atomicPointerCell{}
	var cells []*atomicPointerCell
	add := func(address ssa.Value) {
		if !atomicPointerAddress(address.Type()) || p.flow.atomic[address] != nil {
			return
		}
		var cell *atomicPointerCell
		switch address := address.(type) {
		case *ssa.FieldAddr:
			key, field := p.fieldKeyOf(address.X.Type(), address.Field)
			if field == nil {
				return
			}
			cell = fields[key]
			if cell == nil {
				cell = &atomicPointerCell{issue: p.flow.fieldIssue[key]}
				if !p.flow.input[field.Pkg()] {
					cell.issue = "an atomic.Pointer field declared outside the input: " + field.Name()
				}
				if cell.issue == "" && (field.Exported() || field.Anonymous()) {
					cell.issue = fmt.Sprintf("an exported or anonymous atomic.Pointer field %s at %s can be written outside the input", field.Name(), p.program.Fset.Position(field.Pos()))
				}
				fields[key] = cell
			}
		case *ssa.Global:
			cell = &atomicPointerCell{}
			if !p.flow.input[address.Pkg.Pkg] {
				cell.issue = "an atomic.Pointer variable declared outside the input: " + address.String()
			}
			if cell.issue == "" && address.Object() != nil && address.Object().Exported() {
				cell.issue = fmt.Sprintf("an exported atomic.Pointer package variable %s at %s can be written outside the input", address.Name(), p.program.Fset.Position(address.Pos()))
			}
		case *ssa.Alloc:
			cell = &atomicPointerCell{}
		default:
			return
		}
		if len(cell.addresses) == 0 {
			cells = append(cells, cell)
		}
		cell.addresses = append(cell.addresses, address)
		p.flow.atomic[address] = cell
	}
	for value := range p.flow.references {
		if _, global := value.(*ssa.Global); global {
			add(value)
		}
	}
	for _, function := range p.functions {
		for _, block := range function.Blocks {
			for _, instruction := range block.Instrs {
				switch instruction := instruction.(type) {
				case *ssa.FieldAddr:
					add(instruction)
				case *ssa.Alloc:
					add(instruction)
				}
			}
		}
	}
	for _, cell := range cells {
		if cell.issue != "" {
			continue
		}
		storedSeen := map[ssa.Value]bool{}
		loadedSeen := map[ssa.Value]bool{}
		for _, address := range cell.addresses {
			for _, use := range p.references(address) {
				if _, debug := use.(*ssa.DebugRef); debug {
					continue
				}
				call, ok := use.(ssa.CallInstruction)
				method := ""
				if ok {
					method = atomicPointerMethod(call)
				}
				if method == "" || call.Common().Args[0] != address {
					cell.issue = p.atomicPointerUse("an atomic.Pointer cell's address", use)
					break
				}
				if index := atomicPointerNewArgument(method); index >= 0 {
					value := call.Common().Args[index]
					if constant, ok := value.(*ssa.Const); !ok || !constant.IsNil() {
						cell.stored = append(cell.stored, value)
						if reason := p.atomicStoredPointer(value, cell, storedSeen); reason != "" {
							cell.issue = fmt.Sprintf("atomic.Pointer.%s at %s stores %s", method, p.at(call), reason)
							break
						}
					}
				}
				if method == "Load" || method == "Swap" {
					if value := call.Value(); value != nil {
						if reason := p.atomicLoadedPointer(value, cell, loadedSeen); reason != "" {
							cell.issue = reason
							break
						}
					}
				}
			}
			if cell.issue != "" {
				break
			}
		}
	}
	// A shared stored pointer or a phi of loaded pointers connects cells:
	// an unclosed use at any of them invalidates every dependent cell.
	for changed := true; changed; {
		changed = false
		for _, cell := range cells {
			if cell.issue != "" {
				continue
			}
			for _, dependency := range cell.depends {
				if dependency.issue != "" {
					cell.issue = dependency.issue
					changed = true
					break
				}
			}
		}
	}
}

func (p *sourceProgram) atomicPointerUse(subject string, use ssa.Instruction) string {
	return fmt.Sprintf("%s escapes through %T (%s) at %s", subject, use, use, p.at(use))
}

// atomicStoredPointer proves an Alloc's address and each closure binding of
// it have only local stores, loads, bindings and writes into modeled cells.
// It follows bindings both ways so no uninspected allocation can enter one.
func (p *sourceProgram) atomicStoredPointer(value ssa.Value, cell *atomicPointerCell, seen map[ssa.Value]bool) string {
	if seen[value] {
		return ""
	}
	seen[value] = true
	switch value := value.(type) {
	case *ssa.Alloc:
	case *ssa.FreeVar:
		function := value.Parent()
		index := slices.Index(function.FreeVars, value)
		if len(p.flow.closures[function]) == 0 {
			return "an unbound pointer: " + value.String()
		}
		for _, closure := range p.flow.closures[function] {
			if reason := p.atomicStoredPointer(closure.Bindings[index], cell, seen); reason != "" {
				return reason
			}
		}
	default:
		return fmt.Sprintf("a pointer from %T (%s), not an Alloc or its closure binding", value, value)
	}
	for _, use := range p.references(value) {
		switch use := use.(type) {
		case *ssa.DebugRef:
			continue
		case *ssa.Store:
			if use.Addr == value {
				continue
			}
		case *ssa.UnOp:
			if use.Op == token.MUL {
				continue
			}
		case *ssa.MakeClosure:
			for i, binding := range use.Bindings {
				if binding == value {
					if reason := p.atomicStoredPointer(use.Fn.(*ssa.Function).FreeVars[i], cell, seen); reason != "" {
						return reason
					}
				}
			}
			continue
		case ssa.CallInstruction:
			if destination := p.atomicPointerStoreCell(use, value); destination != nil {
				if !slices.Contains(cell.depends, destination) {
					cell.depends = append(cell.depends, destination)
				}
				continue
			}
		}
		return p.atomicPointerUse("a pointer stored in an atomic.Pointer cell", use)
	}
	return ""
}

// atomicLoadedOrigins admits only Load and Swap results and phis of them.
// The dependency set lets the forward-use proof inspect every originating
// cell's stored pointers and every use of its other loads as well.
func (p *sourceProgram) atomicLoadedOrigins(value ssa.Value, cell *atomicPointerCell, seen map[ssa.Value]bool) string {
	if seen[value] {
		return ""
	}
	seen[value] = true
	switch value := value.(type) {
	case *ssa.Call:
		method := atomicPointerMethod(value)
		if method == "Load" || method == "Swap" {
			if origin := p.flow.atomic[value.Call.Args[0]]; origin != nil {
				if !slices.Contains(cell.depends, origin) {
					cell.depends = append(cell.depends, origin)
				}
				return ""
			}
		}
	case *ssa.Phi:
		for _, edge := range value.Edges {
			if reason := p.atomicLoadedOrigins(edge, cell, seen); reason != "" {
				return reason
			}
		}
		return ""
	}
	return fmt.Sprintf("an atomic.Pointer loaded-pointer phi receives %T (%s)", value, value)
}

func (p *sourceProgram) atomicLoadedPointer(value ssa.Value, cell *atomicPointerCell, seen map[ssa.Value]bool) string {
	if seen[value] {
		return ""
	}
	seen[value] = true
	for _, use := range p.references(value) {
		switch use := use.(type) {
		case *ssa.DebugRef:
			continue
		case *ssa.UnOp:
			if use.Op == token.MUL {
				continue
			}
		case *ssa.BinOp:
			other := use.X
			if other == value {
				other = use.Y
			}
			if constant, ok := other.(*ssa.Const); ok && constant.IsNil() && (use.Op == token.EQL || use.Op == token.NEQ) {
				continue
			}
		case *ssa.Phi:
			if reason := p.atomicLoadedOrigins(use, cell, map[ssa.Value]bool{}); reason != "" {
				return reason + " at " + p.at(use)
			}
			if reason := p.atomicLoadedPointer(use, cell, seen); reason != "" {
				return reason
			}
			continue
		}
		return p.atomicPointerUse("an atomic.Pointer loaded pointer", use)
	}
	return ""
}

// fieldKeyOf is the key of the field at index of typ, a struct type or a
// pointer to one, and the field's declaration; a type with no such field
// gives a nil field.
func (p *sourceProgram) fieldKeyOf(typ types.Type, index int) (fieldKey, *types.Var) {
	structure := structOf(typ)
	if structure == nil || index >= structure.NumFields() {
		return fieldKey{}, nil
	}
	return fieldKey{p.canonicalStruct(structure), index}, structure.Field(index).Origin()
}

// structOf is the struct type typ or the type typ points to has, or nil.
func structOf(typ types.Type) *types.Struct {
	if pointer, ok := typ.Underlying().(*types.Pointer); ok {
		typ = pointer.Elem()
	}
	structure, _ := typ.Underlying().(*types.Struct)
	return structure
}

func (p *sourceProgram) canonicalStruct(structure *types.Struct) *types.Struct {
	if canonical := p.flow.canonical[structure]; canonical != nil {
		return canonical
	}
	var names strings.Builder
	for i := range structure.NumFields() {
		names.WriteString(structure.Field(i).Name())
		names.WriteByte(' ')
	}
	canonical := structure
	known := p.flow.structs[names.String()]
	for _, other := range known {
		if types.IdenticalIgnoreTags(other, structure) {
			canonical = other
			break
		}
	}
	if canonical == structure {
		p.flow.structs[names.String()] = append(known, structure)
	}
	p.flow.canonical[structure] = canonical
	return canonical
}

// indexStructConversion marks each field of a conversion between a struct
// type whose fields the input declares and one whose fields it does not:
// code outside the input writes the fields of the latter, so the walk does
// not list what they hold.
func (p *sourceProgram) indexStructConversion(from, to types.Type) {
	declared := func(structure *types.Struct) bool {
		return structure.NumFields() > 0 && p.flow.input[structure.Field(0).Pkg()]
	}
	a, b := structOf(from), structOf(to)
	if a == nil || b == nil || a.NumFields() == 0 || declared(a) == declared(b) {
		return
	}
	for i := range a.NumFields() {
		key, _ := p.fieldKeyOf(a, i)
		p.flow.fieldIssue[key] = "a conversion between the struct type and one declared outside the input"
	}
}

func (p *sourceProgram) references(value ssa.Value) []ssa.Instruction {
	if references := value.Referrers(); references != nil {
		return *references
	}
	return p.flow.references[value]
}

const noStaticCallers = "the function has no static caller in the input"

// staticCallers lists the calls that can run function: the interface calls
// indexInterfaceCallers finds of it and the calls of its value in the input
// (valueCallers), and for a generic function those of each instance. A method
// that code outside the input can call has callers the walk does not read
// (indexOutsideCalls), and a function whose value escapes the calls
// valueCallers follows has callers the walk does not list.
func (p *sourceProgram) staticCallers(function *ssa.Function) ([]ssa.CallInstruction, string) {
	if at := p.outsideCaller(function); at != nil {
		reason := "code outside the input can call the method, through a value that reaches that code at " + p.at(at)
		if call, ok := at.(ssa.CallInstruction); ok && !call.Common().IsInvoke() && call.Common().StaticCallee() == nil && !p.flow.resolvingCallers[call] {
			p.flow.resolvingCallers[call] = true
			_, unresolved := p.resolveFunctionValue(call.Common().Value, map[ssa.Value]bool{})
			delete(p.flow.resolvingCallers, call)
			if unresolved != "" {
				reason += "; the callee is unresolved: " + unresolved
			}
		}
		return nil, reason
	}
	callers := slices.Clone(p.flow.invokes[function])
	if instances := p.instances[function]; len(instances) > 0 {
		for _, instance := range instances {
			incoming, reason := p.staticCallers(instance)
			if reason != "" {
				return nil, reason
			}
			callers = append(callers, incoming...)
		}
		return callers, ""
	}
	referenced, escape := p.valueCallers(function, map[ssa.Value]bool{})
	if escape != nil {
		return nil, fmt.Sprintf("the function value escapes a static call through %T at %s", escape, p.at(escape))
	}
	callers = append(callers, referenced...)
	if len(callers) == 0 {
		return nil, noStaticCallers
	}
	return callers, ""
}

// valueCallers lists the calls that run value, a function value of the input,
// from its uses: a call with value as its callee, and the calls callUseCallers
// follows where a call takes value as an argument. A closure of a function,
// a bound method's included, runs at the calls of the closure's value. A
// captured function, a phi and a load of a local function variable run where
// their own uses do. A DebugRef or a nil comparison computes no call. Any
// other use, a store outside a local function variable, a return or a
// conversion among them, lets value escape those calls: valueCallers then
// gives that use. visited holds the values already followed.
func (p *sourceProgram) valueCallers(value ssa.Value, visited map[ssa.Value]bool) ([]ssa.CallInstruction, ssa.Instruction) {
	var callers []ssa.CallInstruction
	for _, use := range p.references(value) {
		var incoming []ssa.CallInstruction
		var escape ssa.Instruction
		switch use := use.(type) {
		case *ssa.DebugRef:
			continue
		case *ssa.BinOp:
			other := use.X
			if other == value {
				other = use.Y
			}
			if constant, ok := other.(*ssa.Const); ok && constant.IsNil() && (use.Op == token.EQL || use.Op == token.NEQ) {
				continue
			}
			return nil, use
		case *ssa.MakeClosure:
			if use.Fn == value {
				incoming, escape = p.followedCallers(use, visited)
				break
			}
			for i, binding := range use.Bindings {
				if binding != value {
					continue
				}
				through, at := p.followedCallers(use.Fn.(*ssa.Function).FreeVars[i], visited)
				if at != nil {
					return nil, at
				}
				incoming = append(incoming, through...)
			}
		case *ssa.Phi:
			incoming, escape = p.followedCallers(use, visited)
		case *ssa.Store:
			if _, local := use.Addr.(*ssa.Alloc); !local || use.Val != value {
				return nil, use
			}
			incoming, escape = p.functionLoadCallers(use.Addr, visited)
		case ssa.CallInstruction:
			incoming, escape = p.callUseCallers(value, use, visited)
		default:
			return nil, use
		}
		if escape != nil {
			return nil, escape
		}
		callers = append(callers, incoming...)
	}
	return callers, nil
}

// followedCallers is valueCallers of value, a parameter or a phi that a
// function value reaches, or no call where visited already holds value.
func (p *sourceProgram) followedCallers(value ssa.Value, visited map[ssa.Value]bool) ([]ssa.CallInstruction, ssa.Instruction) {
	if visited[value] {
		return nil, nil
	}
	visited[value] = true
	return p.valueCallers(value, visited)
}

// functionLoadCallers follows the uses of a local function variable's
// address, including its captures. Loads contribute their calls; a use that
// can expose or replace the address outside these loads and stores refuses.
func (p *sourceProgram) functionLoadCallers(address ssa.Value, visited map[ssa.Value]bool) ([]ssa.CallInstruction, ssa.Instruction) {
	if visited[address] {
		return nil, nil
	}
	visited[address] = true
	var callers []ssa.CallInstruction
	for _, use := range p.references(address) {
		var incoming []ssa.CallInstruction
		var escape ssa.Instruction
		switch use := use.(type) {
		case *ssa.DebugRef:
			continue
		case *ssa.Store:
			if use.Addr != address {
				return nil, use
			}
		case *ssa.UnOp:
			if use.Op != token.MUL {
				return nil, use
			}
			incoming, escape = p.followedCallers(use, visited)
		case *ssa.MakeClosure:
			for i, binding := range use.Bindings {
				if binding != address {
					continue
				}
				through, at := p.functionLoadCallers(use.Fn.(*ssa.Function).FreeVars[i], visited)
				if at != nil {
					return nil, at
				}
				incoming = append(incoming, through...)
			}
		default:
			return nil, use
		}
		if escape != nil {
			return nil, escape
		}
		callers = append(callers, incoming...)
	}
	return callers, nil
}

// callUseCallers lists the calls that run value at call, a call, go or defer
// that uses it: call itself where value is its callee, and where value is an
// argument of a call whose callees all resolve to input functions, the calls
// made through the parameters that receive it, as valueCallers reads their
// uses. An instance of a generic function has a body of its own or a
// wrapper's that passes its parameters on to a static call of its origin,
// so the walk follows the parameter into either. A callee that resolves to
// no function, the value of a parameter whose function no code calls
// (emptyCallerSetProved) for one, runs no code: value gives no call there.
// An interface call, a call outside the input or an incompletely resolved
// callee lets value escape: callUseCallers then gives call.
func (p *sourceProgram) callUseCallers(value ssa.Value, call ssa.CallInstruction, visited map[ssa.Value]bool) ([]ssa.CallInstruction, ssa.Instruction) {
	common := call.Common()
	var callers []ssa.CallInstruction
	if common.Value == value {
		callers = append(callers, call)
	}
	var callees []*ssa.Function
	resolved := false
	for i, argument := range common.Args {
		if argument != value {
			continue
		}
		if !resolved {
			resolved = true
			if callee := common.StaticCallee(); callee != nil {
				callees = []*ssa.Function{callee}
			} else {
				if common.IsInvoke() || p.flow.resolvingCallers[call] {
					return nil, call
				}
				p.flow.resolvingCallers[call] = true
				functions, reason := p.resolveFunctionValue(common.Value, map[ssa.Value]bool{})
				delete(p.flow.resolvingCallers, call)
				if reason != "" {
					return nil, call
				}
				callees = functions
			}
		}
		for _, callee := range callees {
			if len(callee.Blocks) == 0 || !p.flow.input[functionPackage(callee)] || i >= len(callee.Params) {
				return nil, call
			}
			through, escape := p.followedCallers(callee.Params[i], visited)
			if escape != nil {
				return nil, escape
			}
			callers = append(callers, through...)
		}
	}
	return callers, nil
}

// at is the path:line of an instruction, or of its function where SSA gives
// the instruction no position.
func (p *sourceProgram) at(instruction ssa.Instruction) string {
	position := instruction.Pos()
	if !position.IsValid() {
		position = instruction.Parent().Pos()
	}
	return p.line(position)
}

func (p *sourceProgram) resolveFunctionValue(value ssa.Value, open map[ssa.Value]bool) ([]*ssa.Function, string) {
	if open[value] {
		// A cycle adds no new function to a finite callee set. Every incoming
		// non-cycle edge must still resolve, so an outside value is never lost.
		return nil, ""
	}
	open[value] = true
	defer delete(open, value)
	readAll := func(values []ssa.Value) ([]*ssa.Function, string) {
		var functions []*ssa.Function
		for _, value := range values {
			resolved, reason := p.resolveFunctionValue(value, open)
			if reason != "" {
				return nil, reason
			}
			for _, function := range resolved {
				if !slices.Contains(functions, function) {
					functions = append(functions, function)
				}
			}
		}
		return functions, ""
	}
	switch value := value.(type) {
	case *ssa.Function:
		return []*ssa.Function{value}, ""
	case *ssa.MakeClosure:
		return []*ssa.Function{value.Fn.(*ssa.Function)}, ""
	case *ssa.Const:
		if value.IsNil() {
			return nil, ""
		}
	case *ssa.ChangeType:
		return p.resolveFunctionValue(value.X, open)
	case *ssa.Phi:
		return readAll(value.Edges)
	case *ssa.Field:
		return p.resolveFunctionField(value.X.Type(), value.Field, open)
	case *ssa.UnOp:
		if value.Op == token.MUL {
			// A cell load gives a pointer to a function variable, not the
			// function itself. Its dereference uses the same variable reader.
			return p.resolveFunctionLoad(value.X, open)
		}
	case *ssa.Parameter:
		function := value.Parent()
		callers, reason := p.staticCallers(function)
		if reason == noStaticCallers && p.emptyCallerSetProved(function) {
			// No call gives the parameter a value, so it holds no function.
			return nil, ""
		}
		if reason != "" {
			return nil, fmt.Sprintf("%s: parameter %s of %s", reason, value.Name(), function)
		}
		index := slices.Index(function.Params, value)
		var arguments []ssa.Value
		for _, call := range callers {
			arguments = append(arguments, sourceCallArgument(call, function, index))
		}
		return readAll(arguments)
	case *ssa.FreeVar:
		var bindings []ssa.Value
		function := value.Parent()
		index := slices.Index(function.FreeVars, value)
		for _, closure := range p.flow.closures[function] {
			bindings = append(bindings, closure.Bindings[index])
		}
		return readAll(bindings)
	case *ssa.Call:
		return p.resolveFunctionReturn(value, 0, open)
	case *ssa.Extract:
		if call, ok := value.Tuple.(*ssa.Call); ok {
			return p.resolveFunctionReturn(call, value.Index, open)
		}
	case *ssa.MakeInterface:
		return p.resolveFunctionValue(value.X, open)
	case *ssa.TypeAssert:
		return p.resolveFunctionValue(value.X, open)
	}
	return nil, fmt.Sprintf("a function value from %T (%s)", value, value)
}

// resolveFunctionField resolves the field at index of typ to the functions
// the input stores in it, through any struct type identical to typ's. A field
// no input code stores is unresolved: it holds nil, or what code outside the
// input gives it.
func (p *sourceProgram) resolveFunctionField(typ types.Type, index int, open map[ssa.Value]bool) ([]*ssa.Function, string) {
	key, field := p.fieldKeyOf(typ, index)
	if field == nil || !p.flow.input[field.Pkg()] {
		return nil, fmt.Sprintf("a field declared outside the input (%v)", field)
	}
	if reason := p.flow.fieldIssue[key]; reason != "" {
		return nil, reason + ": " + field.Name()
	}
	stores := p.flow.fields[key]
	if len(stores) == 0 {
		return nil, "a function field no input code stores: " + field.Name()
	}
	var functions []*ssa.Function
	for _, value := range stores {
		resolved, reason := p.resolveFunctionValue(value, open)
		if reason != "" {
			return nil, field.Name() + " reads " + reason
		}
		for _, function := range resolved {
			if !slices.Contains(functions, function) {
				functions = append(functions, function)
			}
		}
	}
	return functions, ""
}

func (p *sourceProgram) resolveFunctionLoad(address ssa.Value, open map[ssa.Value]bool) ([]*ssa.Function, string) {
	if open[address] {
		return nil, ""
	}
	open[address] = true
	defer delete(open, address)
	var functions []*ssa.Function
	switch address := address.(type) {
	case *ssa.Call:
		method := atomicPointerMethod(address)
		if method != "Load" && method != "Swap" {
			return nil, fmt.Sprintf("a function address from %T (%s)", address, address)
		}
		cell := p.flow.atomic[address.Call.Args[0]]
		if cell == nil {
			return nil, fmt.Sprintf("an atomic.Pointer.%s receiver from %T (%s) at %s", method, address.Call.Args[0], address.Call.Args[0], p.at(address))
		}
		if cell.issue != "" {
			return nil, cell.issue
		}
		for _, stored := range cell.stored {
			resolved, reason := p.resolveFunctionLoad(stored, open)
			if reason != "" {
				return nil, reason
			}
			functions = append(functions, resolved...)
		}
		return functions, ""
	case *ssa.Phi:
		for _, edge := range address.Edges {
			resolved, reason := p.resolveFunctionLoad(edge, open)
			if reason != "" {
				return nil, reason
			}
			functions = append(functions, resolved...)
		}
		return functions, ""
	case *ssa.FieldAddr:
		return p.resolveFunctionField(address.X.Type(), address.Field, open)
	case *ssa.Global:
		if !p.flow.input[address.Pkg.Pkg] {
			return nil, "a global declared outside the input: " + address.String()
		}
	case *ssa.FreeVar:
		function := address.Parent()
		index := slices.Index(function.FreeVars, address)
		for _, closure := range p.flow.closures[function] {
			resolved, reason := p.resolveFunctionLoad(closure.Bindings[index], open)
			if reason != "" {
				return nil, reason
			}
			functions = append(functions, resolved...)
		}
	case *ssa.Alloc:
	default:
		return nil, fmt.Sprintf("a function address from %T (%s)", address, address)
	}
	for _, reference := range p.references(address) {
		switch reference := reference.(type) {
		case *ssa.Store:
			if reference.Addr != address {
				return nil, "a function variable's address is stored elsewhere"
			}
			resolved, reason := p.resolveFunctionValue(reference.Val, open)
			if reason != "" {
				return nil, reason
			}
			functions = append(functions, resolved...)
		case *ssa.UnOp:
			if reference.Op != token.MUL {
				return nil, "a function variable has a use other than a load or store"
			}
		case *ssa.MakeClosure:
			function := reference.Fn.(*ssa.Function)
			for i, binding := range reference.Bindings {
				if binding != address {
					continue
				}
				resolved, reason := p.resolveFunctionLoad(function.FreeVars[i], open)
				if reason != "" {
					return nil, reason
				}
				functions = append(functions, resolved...)
			}
		case *ssa.DebugRef:
		case ssa.CallInstruction:
			cell := p.atomicPointerStoreCell(reference, address)
			if cell == nil {
				return nil, fmt.Sprintf("a function variable's address escapes through %T at %s", reference, p.at(reference))
			}
			if cell.issue != "" {
				return nil, cell.issue
			}
		default:
			return nil, fmt.Sprintf("a function variable's address escapes through %T at %s", reference, p.at(reference))
		}
	}
	return functions, ""
}

func (p *sourceProgram) resolveFunctionReturn(call *ssa.Call, index int, open map[ssa.Value]bool) ([]*ssa.Function, string) {
	var callees []*ssa.Function
	if call.Call.IsInvoke() {
		if !p.implementedInInput(call.Call.Value.Type()) {
			return nil, "a function returned by an interface call code outside the input can serve: " + call.String()
		}
		for _, method := range p.flow.invoked[call] {
			callees = append(callees, method)
			callees = append(callees, p.instances[method]...)
		}
	} else {
		var reason string
		callees, reason = p.resolveFunctionValue(call.Call.Value, open)
		if reason != "" {
			return nil, reason
		}
	}
	var functions []*ssa.Function
	for _, function := range callees {
		if !p.flow.input[functionPackage(function)] {
			return nil, "a function returned by a call outside the input: " + call.String()
		}
		if len(function.Blocks) == 0 {
			return nil, "a function returned by a call with no input body: " + call.String()
		}
		for _, block := range function.Blocks {
			for _, instruction := range block.Instrs {
				if returned, ok := instruction.(*ssa.Return); ok && index < len(returned.Results) {
					resolved, reason := p.resolveFunctionValue(returned.Results[index], open)
					if reason != "" {
						return nil, reason
					}
					functions = append(functions, resolved...)
				}
			}
		}
	}
	return functions, ""
}

func sourceCallArgument(call ssa.CallInstruction, function *ssa.Function, index int) ssa.Value {
	common := call.Common()
	if common.IsInvoke() && function.Signature.Recv() != nil {
		if index == 0 {
			return common.Value
		}
		index--
	}
	return common.Args[index]
}

// Input receiver types supply the concrete callers of their interface methods.
// The method sets, not matching names alone, decide which methods can be called.
func (p *sourceProgram) indexInterfaceCallers() {
	var receivers []types.Type
	seen := map[types.Type]bool{}
	add := func(typ types.Type) {
		named, ok := types.Unalias(typ).(*types.Named)
		if !ok || !p.flow.input[named.Obj().Pkg()] || named.TypeParams().Len() != named.TypeArgs().Len() || seen[named] {
			return
		}
		seen[named] = true
		receivers = append(receivers, named, types.NewPointer(named))
	}
	for _, pkg := range p.packages {
		for _, name := range pkg.Types.Scope().Names() {
			if object, ok := pkg.Types.Scope().Lookup(name).(*types.TypeName); ok {
				add(object.Type())
			}
		}
		for _, instance := range pkg.TypesInfo.Instances {
			add(instance.Type)
		}
	}
	type invokedMethod struct {
		receiver types.Type
		method   *types.Func
	}
	cache := map[invokedMethod][]*ssa.Function{}
	for _, function := range p.functions {
		for _, block := range function.Blocks {
			for _, instruction := range block.Instrs {
				call, ok := instruction.(ssa.CallInstruction)
				if !ok || !call.Common().IsInvoke() {
					continue
				}
				common := call.Common()
				key := invokedMethod{common.Value.Type(), common.Method}
				targets, cached := cache[key]
				if !cached {
					iface := common.Value.Type().Underlying().(*types.Interface)
					for _, receiver := range receivers {
						method := p.program.MethodSets.MethodSet(receiver).Lookup(common.Method.Pkg(), common.Method.Name())
						if method == nil || !types.Implements(receiver, iface) {
							continue
						}
						object := method.Obj().(*types.Func).Origin()
						if target := p.program.FuncValue(object); target != nil && !slices.Contains(targets, target) {
							targets = append(targets, target)
						}
					}
					cache[key] = targets
				}
				for _, target := range targets {
					p.flow.invokes[target] = append(p.flow.invokes[target], call)
					p.flow.invoked[call] = append(p.flow.invoked[call], target)
				}
			}
		}
	}
}

// An empty caller set is complete where the function's value escapes none of
// the calls valueCallers follows and code outside the input cannot call the
// function: staticCallers gives noStaticCallers only then
// (indexOutsideCalls). Method values, expressions and closure wrappers are
// indexed as function references.
func (p *sourceProgram) emptyCallerSetProved(function *ssa.Function) bool {
	callers, reason := p.staticCallers(function)
	if len(callers) != 0 || reason != noStaticCallers {
		return false
	}
	for _, instance := range p.instances[function] {
		if !p.emptyCallerSetProved(instance) {
			return false
		}
	}
	return true
}
