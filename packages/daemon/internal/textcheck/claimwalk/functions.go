package claimwalk

import (
	"fmt"
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/ssa"
)

type functionFlow struct {
	input      map[*types.Package]bool
	references map[ssa.Value][]ssa.Instruction
	fields     map[*types.Var][]ssa.Value
	fieldIssue map[*types.Var]string
	closures   map[*ssa.Function][]*ssa.MakeClosure
	invokes    map[*ssa.Function][]ssa.CallInstruction
}

func (p *sourceProgram) indexFunctionFlow() {
	p.flow = functionFlow{
		input: map[*types.Package]bool{}, references: map[ssa.Value][]ssa.Instruction{},
		fields: map[*types.Var][]ssa.Value{}, fieldIssue: map[*types.Var]string{},
		closures: map[*ssa.Function][]*ssa.MakeClosure{},
	}
	p.flow.invokes = map[*ssa.Function][]ssa.CallInstruction{}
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
						if field := fieldObject(address.X.Type(), address.Field); field != nil {
							p.flow.fields[field] = append(p.flow.fields[field], instruction.Val)
						}
					}
				case *ssa.FieldAddr:
					field := fieldObject(instruction.X.Type(), instruction.Field)
					if field == nil {
						continue
					}
					for _, use := range *instruction.Referrers() {
						switch use := use.(type) {
						case *ssa.UnOp:
							if use.Op == token.MUL {
								continue
							}
						case *ssa.Store:
							if use.Addr == instruction {
								continue
							}
						case *ssa.DebugRef:
							continue
						}
						p.flow.fieldIssue[field] = "the field's address escapes the load/store rule"
					}
				}
			}
		}
	}
	p.indexInterfaceCallers()
}

func fieldObject(typ types.Type, index int) *types.Var {
	if pointer, ok := typ.Underlying().(*types.Pointer); ok {
		typ = pointer.Elem()
	}
	structure, ok := typ.Underlying().(*types.Struct)
	if !ok || index >= structure.NumFields() {
		return nil
	}
	return structure.Field(index).Origin()
}

func (p *sourceProgram) references(value ssa.Value) []ssa.Instruction {
	if references := value.Referrers(); references != nil {
		return *references
	}
	return p.flow.references[value]
}

const noStaticCallers = "the function has no static caller in the input"

// staticCallers requires every reference to be a direct call. A closure's
// captures are allowed, but storing or returning its function value is not.
func (p *sourceProgram) staticCallers(function *ssa.Function) ([]ssa.CallInstruction, string) {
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
	for _, reference := range p.references(function) {
		switch reference := reference.(type) {
		case ssa.CallInstruction:
			if reference.Common().Value == function {
				callers = append(callers, reference)
				continue
			}
		case *ssa.MakeClosure:
			if reference.Fn != function {
				break
			}
			for _, use := range p.references(reference) {
				if call, ok := use.(ssa.CallInstruction); ok && call.Common().Value == reference {
					callers = append(callers, call)
				} else if _, debug := use.(*ssa.DebugRef); !debug {
					return nil, "the function value escapes a static call at " + p.at(use)
				}
			}
			continue
		case *ssa.DebugRef:
			continue
		}
		return nil, "the function value escapes a static call at " + p.at(reference)
	}
	if len(callers) == 0 {
		return nil, noStaticCallers
	}
	return callers, ""
}

// at is the path:line of an instruction, or of its function where SSA gives
// the instruction no position.
func (p *sourceProgram) at(instruction ssa.Instruction) string {
	position := instruction.Pos()
	if !position.IsValid() {
		position = instruction.Parent().Pos()
	}
	at := p.program.Fset.Position(position)
	return fmt.Sprintf("%s:%d", at.Filename, at.Line)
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
		return p.resolveFunctionField(fieldObject(value.X.Type(), value.Field), open)
	case *ssa.UnOp:
		if value.Op == token.MUL {
			return p.resolveFunctionLoad(value.X, open)
		}
	case *ssa.Parameter:
		function := value.Parent()
		callers, reason := p.staticCallers(function)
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

func (p *sourceProgram) resolveFunctionField(field *types.Var, open map[ssa.Value]bool) ([]*ssa.Function, string) {
	if field == nil || !p.flow.input[field.Pkg()] {
		return nil, fmt.Sprintf("a field declared outside the input (%v)", field)
	}
	if reason := p.flow.fieldIssue[field]; reason != "" {
		return nil, reason + ": " + field.Name()
	}
	var functions []*ssa.Function
	for _, value := range p.flow.fields[field] {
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
	case *ssa.FieldAddr:
		return p.resolveFunctionField(fieldObject(address.X.Type(), address.Field), open)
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
		default:
			return nil, fmt.Sprintf("a function variable's address escapes through %T at %s", reference, p.at(reference))
		}
	}
	return functions, ""
}

func (p *sourceProgram) resolveFunctionReturn(call *ssa.Call, index int, open map[ssa.Value]bool) ([]*ssa.Function, string) {
	callees, reason := p.resolveFunctionValue(call.Call.Value, open)
	if reason != "" {
		return nil, reason
	}
	var functions []*ssa.Function
	for _, function := range callees {
		if !p.flow.input[functionPackage(function)] {
			return nil, "a function returned by a call outside the input: " + call.String()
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
				}
			}
		}
	}
}

// No references is a complete empty caller set only if a dependency cannot
// receive the receiver through an interface that exposes this method. Method
// values, expressions and closure wrappers are indexed as function references.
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
	receiver := function.Signature.Recv()
	object, method := function.Object().(*types.Func)
	if receiver == nil || !method {
		return true
	}
	receivers := []types.Type{receiver.Type()}
	if _, pointer := receiver.Type().Underlying().(*types.Pointer); !pointer && !types.IsInterface(receiver.Type()) {
		receivers = append(receivers, types.NewPointer(receiver.Type()))
	}
	exposes := func(typ types.Type) bool {
		iface, ok := typ.Underlying().(*types.Interface)
		if !ok {
			return false
		}
		for i := range iface.NumMethods() {
			if iface.Method(i).Name() != object.Name() {
				continue
			}
			for _, receiver := range receivers {
				if types.Implements(receiver, iface) {
					return true
				}
			}
		}
		return false
	}
	for _, caller := range p.functions {
		for _, block := range caller.Blocks {
			for _, instruction := range block.Instrs {
				call, ok := instruction.(ssa.CallInstruction)
				if !ok {
					continue
				}
				callee := call.Common().StaticCallee()
				if callee == nil || p.flow.input[functionPackage(callee)] {
					continue
				}
				for i := range call.Common().Signature().Params().Len() {
					if exposes(call.Common().Signature().Params().At(i).Type()) {
						return false
					}
				}
				origin := callee
				if generic := callee.Origin(); generic != nil {
					origin = generic
				}
				for i := range origin.TypeParams().Len() {
					if exposes(origin.TypeParams().At(i).Constraint()) {
						return false
					}
				}
			}
		}
	}
	return true
}
