package claimwalk

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"slices"

	"golang.org/x/tools/go/ssa"
)

// Execution is confined to SSA instructions of input functions. It never calls
// Go functions from the analyzed program. Heap maps are persistent across
// branches; stores copy the changed aggregate path before replacing its root.
type ssaRuntimeObject struct {
	typ types.Type
	// unread is set when the collection proof of the memory's root refuses it.
	// Execution still runs its writes, but every read of it is unread.
	unread *ssaData
}

type ssaRuntimeAddress struct {
	object *ssaRuntimeObject
	path   []int
}

type ssaRuntimeSlice struct {
	address          *ssaRuntimeAddress
	low, length, cap int
}

type ssaRuntimeValue struct {
	data     ssaData
	fields   []ssaRuntimeValue
	address  *ssaRuntimeAddress
	sequence *ssaRuntimeSlice
	function *ssa.Function
	captures []ssaRuntimeValue
}

type ssaDeferredCall struct {
	function ssaRuntimeValue
	args     []ssaRuntimeValue
}

type ssaExecution struct {
	frame       *ssaReadFrame
	block       *ssa.BasicBlock
	predecessor *ssa.BasicBlock
	instruction int
	registers   map[ssa.Value]ssaRuntimeValue
	heap        map[*ssaRuntimeObject]ssaRuntimeValue
	deferred    []ssaDeferredCall
	alternative ssaAlternative
}

type ssaExecutionResult struct {
	state  *ssaExecution
	values []ssaRuntimeValue
}

type ssaExecutionBudget struct {
	steps, depth, branches int
}

func (state *ssaExecution) fork() *ssaExecution {
	copy := *state
	copy.registers = maps.Clone(state.registers)
	copy.heap = maps.Clone(state.heap)
	copy.deferred = slices.Clone(state.deferred)
	return &copy
}

func (state *ssaExecution) fromData(data ssaData) ssaRuntimeValue {
	value := ssaRuntimeValue{data: data}
	if len(data.elements) > 0 {
		value.fields = make([]ssaRuntimeValue, len(data.elements))
		for i, element := range data.elements {
			value.fields[i] = state.fromData(element)
		}
		value.data.elements = nil
	}
	if data.typ != nil {
		if slice, ok := data.typ.Underlying().(*types.Slice); ok && data.reason == "" {
			object := &ssaRuntimeObject{typ: types.NewArray(slice.Elem(), int64(len(value.fields)))}
			state.heap[object] = ssaRuntimeValue{fields: value.fields}
			value.sequence = &ssaRuntimeSlice{address: &ssaRuntimeAddress{object: object}, length: len(value.fields), cap: len(value.fields)}
			value.fields = nil
		}
	}
	return value
}

func (state *ssaExecution) dataOf(value ssaRuntimeValue) ssaData {
	data := value.data
	if value.sequence != nil {
		sequence := value.sequence
		backing := state.load(sequence.address)
		data.elements = make([]ssaData, sequence.length)
		for i := range data.elements {
			data.elements[i] = state.dataOf(backing.fields[sequence.low+i])
		}
	} else if value.fields != nil {
		data.elements = make([]ssaData, len(value.fields))
		for i, field := range value.fields {
			data.elements[i] = state.dataOf(field)
		}
	}
	return data
}

func (state *ssaExecution) load(address *ssaRuntimeAddress) ssaRuntimeValue {
	if address == nil {
		return ssaRuntimeValue{data: ssaData{reason: "a nil or unread address"}}
	}
	value := state.heap[address.object]
	for _, index := range address.path {
		if index < 0 || index >= len(value.fields) {
			return ssaRuntimeValue{data: ssaData{reason: "an unread aggregate address"}}
		}
		value = value.fields[index]
	}
	if unread := address.object.unread; unread != nil {
		return unreadRuntimeValue(value, *unread)
	}
	return value
}

// unreadRuntimeValue keeps the shape of value, its field and element counts,
// and makes every part of it unread.
func unreadRuntimeValue(value ssaRuntimeValue, unread ssaData) ssaRuntimeValue {
	out := ssaRuntimeValue{data: ssaData{typ: value.data.typ, label: unread.label, reason: unread.reason}}
	if value.fields != nil {
		out.fields = make([]ssaRuntimeValue, len(value.fields))
		for i, field := range value.fields {
			out.fields[i] = unreadRuntimeValue(field, unread)
		}
	}
	return out
}

// unreadReachable makes unread, on this path, each memory cell that values
// reach through addresses, slices, aggregates and closure captures, and the
// memory those cells reach in turn: a call that execution does not run can
// write any of them. A later store writes over the unread value as over any.
func (state *ssaExecution) unreadReachable(values []ssaRuntimeValue, unread ssaData) {
	seen := map[*ssaRuntimeObject]bool{}
	var visit func(ssaRuntimeValue)
	visit = func(value ssaRuntimeValue) {
		var objects []*ssaRuntimeObject
		if value.address != nil {
			objects = append(objects, value.address.object)
		}
		if value.sequence != nil && value.sequence.address != nil {
			objects = append(objects, value.sequence.address.object)
		}
		for _, field := range value.fields {
			visit(field)
		}
		for _, capture := range value.captures {
			visit(capture)
		}
		for _, object := range objects {
			if seen[object] {
				continue
			}
			seen[object] = true
			contents := state.heap[object]
			visit(contents)
			state.heap[object] = unreadRuntimeValue(contents, unread)
		}
	}
	for _, value := range values {
		visit(value)
	}
}

// unrunCallSSA is the unread value of memory that call, named name, can
// write where execution does not run it.
func unrunCallSSA(call ssa.CallInstruction, name string) ssaData {
	reason := fmt.Sprintf("memory that a call finite execution does not run (%s) can write", name)
	if value := call.Value(); value != nil {
		return unknownSSAData(value, reason)
	}
	return ssaData{label: name + "()", reason: reason}
}

// markUnprovedMemory runs the collection proof of the root that created or
// appended to object. Execution does not stop where the proof refuses: memory
// that no text reads refuses nothing, and memory a text reads is unread there.
func (r *ssaValueReader) markUnprovedMemory(object *ssaRuntimeObject, root ssa.Value, state *ssaExecution) {
	if object.unread != nil {
		return
	}
	if err := r.checkLocalMemory(root, state.frame.init, true); err != nil {
		unread := unknownSSAData(root, err.Error())
		object.unread = &unread
	}
}

func replaceRuntimeField(root ssaRuntimeValue, path []int, value ssaRuntimeValue) (ssaRuntimeValue, error) {
	if len(path) == 0 {
		return value, nil
	}
	index := path[0]
	if index < 0 || index >= len(root.fields) {
		return ssaRuntimeValue{}, fmt.Errorf("a store outside a readable aggregate")
	}
	copy := root
	copy.fields = slices.Clone(root.fields)
	updated, err := replaceRuntimeField(root.fields[index], path[1:], value)
	if err != nil {
		return ssaRuntimeValue{}, err
	}
	copy.fields[index] = updated
	return copy, nil
}

func (state *ssaExecution) store(address *ssaRuntimeAddress, value ssaRuntimeValue) error {
	if address == nil {
		return fmt.Errorf("a store through an unread address")
	}
	updated, err := replaceRuntimeField(state.heap[address.object], address.path, value)
	if err == nil {
		state.heap[address.object] = updated
	}
	return err
}

func runtimeFieldAddress(base *ssaRuntimeAddress, index int) *ssaRuntimeAddress {
	if base == nil {
		return nil
	}
	path := make([]int, len(base.path)+1)
	copy(path, base.path)
	path[len(base.path)] = index
	return &ssaRuntimeAddress{base.object, path}
}

func (r *ssaValueReader) runtimeOperand(value ssa.Value, state *ssaExecution) (ssaRuntimeValue, error) {
	if known, ok := state.registers[value]; ok {
		return known, nil
	}
	switch value := value.(type) {
	case *ssa.Const:
		return state.fromData(sourceConstantSSA(value)), nil
	case *ssa.Function:
		return ssaRuntimeValue{function: value, data: ssaData{typ: value.Type()}}, nil
	case *ssa.Global:
		values, err := r.global(value, state.frame)
		if err != nil {
			return ssaRuntimeValue{}, err
		}
		if len(values) != 1 {
			return ssaRuntimeValue{}, fmt.Errorf("a global with several values inside finite execution")
		}
		object := &ssaRuntimeObject{typ: value.Type().Underlying().(*types.Pointer).Elem()}
		state.heap[object] = state.fromData(values[0].data)
		result := ssaRuntimeValue{address: &ssaRuntimeAddress{object: object}, data: ssaData{typ: value.Type()}}
		state.registers[value] = result
		return result, nil
	}
	return ssaRuntimeValue{data: unknownSSAData(value, "an SSA operand not produced on this path")}, nil
}

func (r *ssaValueReader) executeReturn(function *ssa.Function, frame *ssaReadFrame, index int) ([]ssaAlternative, error) {
	return r.executeValue(function, frame, index, nil, nil)
}

func (r *ssaValueReader) executeValue(function *ssa.Function, frame *ssaReadFrame, index int, target ssa.CallInstruction, argument ssa.Value) ([]ssaAlternative, error) {
	initial := &ssaExecution{frame: frame, registers: map[ssa.Value]ssaRuntimeValue{}, heap: map[*ssaRuntimeObject]ssaRuntimeValue{}}
	states := []*ssaExecution{initial}
	inputs := make([]ssa.Value, 0, len(function.Params)+len(function.FreeVars))
	for _, parameter := range function.Params {
		inputs = append(inputs, parameter)
	}
	for _, free := range function.FreeVars {
		inputs = append(inputs, free)
	}
	for _, parameter := range inputs {
		alternatives, err := r.read(parameter, frame)
		if err != nil {
			return nil, err
		}
		var next []*ssaExecution
		for _, state := range states {
			for _, alternative := range alternatives {
				copy := state.fork()
				copy.alternative = combineSSA(state.alternative, alternative)
				value := copy.fromData(alternative.data)
				if _, capture := parameter.(*ssa.FreeVar); capture {
					if pointer, ok := parameter.Type().Underlying().(*types.Pointer); ok {
						object := &ssaRuntimeObject{typ: pointer.Elem()}
						copy.heap[object] = value
						value = ssaRuntimeValue{address: &ssaRuntimeAddress{object: object}, data: ssaData{typ: parameter.Type()}}
					}
				}
				copy.registers[parameter] = value
				next = append(next, copy)
			}
		}
		states = next
	}
	var out []ssaAlternative
	budget := &ssaExecutionBudget{}
	for _, initial := range states {
		results, err := r.runSSAFunction(function, initial, budget, target, argument)
		if err != nil {
			return nil, err
		}
		for _, result := range results {
			if index >= len(result.values) {
				return nil, fmt.Errorf("a function without the requested result")
			}
			alternative := result.state.alternative
			alternative.data = result.state.dataOf(result.values[index])
			out = append(out, alternative)
		}
	}
	return boundedSSAAlternatives(out)
}

func (r *ssaValueReader) runSSAFunction(function *ssa.Function, initial *ssaExecution, budget *ssaExecutionBudget, target ssa.CallInstruction, argument ssa.Value) ([]ssaExecutionResult, error) {
	if budget.depth++; budget.depth > maxDepth {
		budget.depth--
		return nil, tooDeep
	}
	defer func() { budget.depth-- }()
	if len(function.Blocks) == 0 {
		return nil, fmt.Errorf("a function whose SSA body is outside the input")
	}
	initial.block = function.Blocks[0]
	initial.instruction = 0
	queue := []*ssaExecution{initial}
	var results []ssaExecutionResult
	for len(queue) > 0 {
		state := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		for state != nil {
			if budget.steps++; budget.steps > maxSteps {
				return nil, fmt.Errorf("finite SSA execution exceeds maxSteps (%d)", maxSteps)
			}
			if state.instruction >= len(state.block.Instrs) {
				return nil, fmt.Errorf("an SSA block without a terminator")
			}
			instruction := state.block.Instrs[state.instruction]
			if target != nil && instruction == target {
				value, err := r.runtimeOperand(argument, state)
				if err != nil {
					return nil, err
				}
				results = append(results, ssaExecutionResult{state.fork(), []ssaRuntimeValue{value}})
				if call := target.Value(); call != nil {
					result := ssaRuntimeValue{data: unknownSSAData(call, "a runtime result of the send")}
					if tuple, ok := call.Type().(*types.Tuple); ok {
						result.fields = make([]ssaRuntimeValue, tuple.Len())
						for i := range result.fields {
							result.fields[i].data = ssaData{typ: tuple.At(i).Type(), reason: "a runtime result of the send"}
						}
					}
					state.registers[call] = result
				}
				// Execution does not run the send, which can write memory
				// that its operands reach.
				var operands []ssaRuntimeValue
				for _, operand := range append([]ssa.Value{target.Common().Value}, target.Common().Args...) {
					if read, err := r.runtimeOperand(operand, state); err == nil {
						operands = append(operands, read)
					}
				}
				state.unreadReachable(operands, unrunCallSSA(target, "the send"))
				state.instruction++
				continue
			}
			state.instruction++
			switch instruction := instruction.(type) {
			case *ssa.DebugRef:
			case *ssa.Phi:
				index := slices.Index(state.block.Preds, state.predecessor)
				if index < 0 {
					return nil, fmt.Errorf("a phi with no selected predecessor")
				}
				start := state.instruction - 1
				var phis []*ssa.Phi
				var values []ssaRuntimeValue
				for i := start; i < len(state.block.Instrs); i++ {
					phi, ok := state.block.Instrs[i].(*ssa.Phi)
					if !ok {
						break
					}
					value, err := r.runtimeOperand(phi.Edges[index], state)
					if err != nil {
						return nil, err
					}
					phis, values = append(phis, phi), append(values, value)
				}
				for i, phi := range phis {
					state.registers[phi] = values[i]
				}
				state.instruction = start + len(phis)
			case *ssa.Jump:
				state.predecessor, state.block = state.block, state.block.Succs[0]
				state.instruction = 0
			case *ssa.If:
				condition, err := r.runtimeOperand(instruction.Cond, state)
				if err != nil {
					return nil, err
				}
				boolean, known := condition.data.boolean()
				if known {
					side := 1
					if boolean {
						side = 0
					}
					state.predecessor, state.block = state.block, state.block.Succs[side]
					state.instruction = 0
					continue
				}
				// An unread condition takes each branch, with no tie to
				// another condition.
				for _, successor := range state.block.Succs {
					copy := state.fork()
					copy.predecessor, copy.block, copy.instruction = state.block, successor, 0
					queue = append(queue, copy)
				}
				budget.branches++
				if budget.branches > maxBranches {
					return nil, fmt.Errorf("finite SSA execution exceeds its branch bound, maxBranches (%d)", maxBranches)
				}
				state = nil
			case *ssa.Return:
				if target != nil {
					state = nil
					continue
				}
				values := make([]ssaRuntimeValue, len(instruction.Results))
				for i, value := range instruction.Results {
					read, err := r.runtimeOperand(value, state)
					if err != nil {
						return nil, err
					}
					values[i] = read
				}
				results = append(results, ssaExecutionResult{state, values})
				state = nil
			case *ssa.Panic:
				state = nil
			case *ssa.Store:
				address, err := r.runtimeOperand(instruction.Addr, state)
				if err != nil {
					return nil, err
				}
				value, err := r.runtimeOperand(instruction.Val, state)
				if err != nil {
					return nil, err
				}
				if err := state.store(address.address, value); err != nil {
					return nil, fmt.Errorf("%s in %s: %s: %w", instruction, function, address.data.reason, err)
				}
			case *ssa.Call:
				outcomes, err := r.runtimeCall(instruction, state, budget)
				if err != nil {
					return nil, err
				}
				if appendCallSSA(instruction) {
					// The result is a root of its own: its memory may be new or the base's.
					for _, outcome := range outcomes {
						if result := outcome.values[0].sequence; result != nil && result.address != nil {
							r.markUnprovedMemory(result.address.object, instruction, state)
						}
					}
				}
				for _, outcome := range outcomes {
					copy := state.fork()
					copy.heap, copy.alternative = outcome.state.heap, outcome.state.alternative
					for i := range outcome.values {
						if typ := outcome.values[i].data.typ; typ != nil && isStringTypeSSA(typ) {
							outcome.values[i].data.origins = mergeSSAOrigins(outcome.values[i].data.origins, []ssa.Value{instruction})
						}
					}
					if instruction.Type() != nil {
						if len(outcome.values) == 1 {
							copy.registers[instruction] = outcome.values[0]
						} else {
							copy.registers[instruction] = ssaRuntimeValue{fields: outcome.values, data: ssaData{typ: instruction.Type()}}
						}
					}
					queue = append(queue, copy)
				}
				state = nil
			case *ssa.Defer:
				function, args, err := r.runtimeCallArguments(instruction.Common(), state)
				if err != nil {
					return nil, err
				}
				state.deferred = append(state.deferred, ssaDeferredCall{function, args})
			case *ssa.RunDefers:
				if len(state.deferred) > 0 {
					last := state.deferred[len(state.deferred)-1]
					state.deferred = state.deferred[:len(state.deferred)-1]
					if last.function.function == nil {
						return nil, fmt.Errorf("a deferred call whose function value is unread")
					}
					outcomes, err := r.runtimeInputCall(last.function, last.args, state, budget)
					if err != nil {
						return nil, err
					}
					for _, outcome := range outcomes {
						copy := state.fork()
						copy.heap, copy.alternative = outcome.state.heap, outcome.state.alternative
						copy.instruction--
						queue = append(queue, copy)
					}
					state = nil
				}
			case *ssa.Go:
				return nil, fmt.Errorf("a goroutine outside finite value execution")
			default:
				if value, ok := instruction.(ssa.Value); ok {
					read, err := r.runtimeInstruction(value, state)
					if err != nil {
						return nil, err
					}
					state.registers[value] = read
				} else {
					return nil, fmt.Errorf("an instruction outside finite SSA execution (%T)", instruction)
				}
			}
		}
	}
	return results, nil
}

func (r *ssaValueReader) runtimeInstruction(value ssa.Value, state *ssaExecution) (ssaRuntimeValue, error) {
	read := func(value ssa.Value) (ssaRuntimeValue, error) { return r.runtimeOperand(value, state) }
	unknown := func(reason string) (ssaRuntimeValue, error) {
		return ssaRuntimeValue{data: unknownSSAData(value, reason)}, nil
	}
	switch value := value.(type) {
	case *ssa.Alloc:
		typ := value.Type().Underlying().(*types.Pointer).Elem()
		zero := zeroSSAData(typ)
		if zero.reason != "" {
			return unknown(zero.reason)
		}
		object := &ssaRuntimeObject{typ: typ}
		if collectionTypeSSA(typ) {
			r.markUnprovedMemory(object, value, state)
		}
		state.heap[object] = state.fromData(zero)
		return ssaRuntimeValue{address: &ssaRuntimeAddress{object: object}, data: ssaData{typ: value.Type()}}, nil
	case *ssa.MakeSlice:
		length, err := read(value.Len)
		if err != nil {
			return ssaRuntimeValue{}, err
		}
		capacity, err := read(value.Cap)
		if err != nil {
			return ssaRuntimeValue{}, err
		}
		n, lengthKnown := length.data.integer()
		c, capKnown := capacity.data.integer()
		if !lengthKnown || !capKnown || n < 0 || c < n || c > maxSteps {
			return unknown("a slice with an unread or excessive length/capacity")
		}
		typ := value.Type().Underlying().(*types.Slice)
		object := &ssaRuntimeObject{typ: types.NewArray(typ.Elem(), c)}
		r.markUnprovedMemory(object, value, state)
		state.heap[object] = state.fromData(zeroSSAData(object.typ))
		return ssaRuntimeValue{sequence: &ssaRuntimeSlice{address: &ssaRuntimeAddress{object: object}, length: int(n), cap: int(c)}, data: ssaData{typ: value.Type()}}, nil
	case *ssa.MakeClosure:
		captures := make([]ssaRuntimeValue, len(value.Bindings))
		for i, binding := range value.Bindings {
			read, err := read(binding)
			if err != nil {
				return ssaRuntimeValue{}, err
			}
			captures[i] = read
		}
		return ssaRuntimeValue{function: value.Fn.(*ssa.Function), captures: captures, data: ssaData{typ: value.Type()}}, nil
	case *ssa.FieldAddr:
		base, err := read(value.X)
		if err != nil {
			return ssaRuntimeValue{}, err
		}
		if base.address == nil {
			return unknown("a field address of an unread receiver")
		}
		return ssaRuntimeValue{address: runtimeFieldAddress(base.address, value.Field), data: ssaData{typ: value.Type()}}, nil
	case *ssa.IndexAddr:
		base, err := read(value.X)
		if err != nil {
			return ssaRuntimeValue{}, err
		}
		index, err := read(value.Index)
		if err != nil {
			return ssaRuntimeValue{}, err
		}
		integer, known := index.data.integer()
		if !known || integer < 0 {
			return unknown("an element address with an unread index")
		}
		address := base.address
		if base.sequence != nil {
			if integer >= int64(base.sequence.length) {
				return unknown("an element index beyond the slice")
			}
			address = base.sequence.address
			integer += int64(base.sequence.low)
		}
		return ssaRuntimeValue{address: runtimeFieldAddress(address, int(integer)), data: ssaData{typ: value.Type()}}, nil
	case *ssa.UnOp:
		operand, err := read(value.X)
		if err != nil {
			return ssaRuntimeValue{}, err
		}
		switch value.Op {
		case token.MUL:
			if reason := r.program.unorderedRead(value); reason != "" {
				return unknown(reason)
			}
			if operand.address == nil {
				return unknown("a load through an unread address")
			}
			return state.load(operand.address), nil
		case token.NOT, token.SUB, token.XOR:
			return ssaRuntimeValue{data: unarySSAData(value, operand.data, r.program.sizes)}, nil
		}
		return unknown("an unread unary operand")
	case *ssa.BinOp:
		a, err := read(value.X)
		if err != nil {
			return ssaRuntimeValue{}, err
		}
		b, err := read(value.Y)
		if err != nil {
			return ssaRuntimeValue{}, err
		}
		return ssaRuntimeValue{data: binarySSAData(value, a.data, b.data, r.program.sizes)}, nil
	case *ssa.ChangeType:
		operand, err := read(value.X)
		// An interface keeps the dynamic type of the value it holds.
		if !types.IsInterface(value.Type()) {
			operand.data.typ = value.Type()
		}
		return operand, err
	case *ssa.Convert:
		operand, err := read(value.X)
		if err != nil {
			return ssaRuntimeValue{}, err
		}
		if isStringTypeSSA(value.Type()) && isStringTypeSSA(value.X.Type()) {
			operand.data.typ = value.Type()
			return operand, nil
		}
		to, toInteger := integerKindOf(value.Type(), r.program.sizes)
		_, fromInteger := integerKindOf(value.X.Type(), r.program.sizes)
		if toInteger && fromInteger && operand.data.constant != nil {
			if !to.holds(operand.data.constant) {
				out := unknownSSAData(value, unfitReason)
				out.origins = operand.data.origins
				return ssaRuntimeValue{data: out}, nil
			}
			operand.data.typ = value.Type()
			return operand, nil
		}
		return unknown("a conversion outside finite value execution")
	case *ssa.MakeInterface:
		// The interface holds a value of X's type; formatting reads that type.
		operand, err := read(value.X)
		operand.data.typ = value.X.Type()
		return operand, err
	case *ssa.TypeAssert:
		operand, err := read(value.X)
		if err != nil {
			return ssaRuntimeValue{}, err
		}
		holds, known := assertionHoldsSSA(operand.data, value.AssertedType)
		if !known || !value.CommaOk && !holds {
			// A failing assertion panics; this path then sends nothing,
			// and an unread value refuses any text that would read it.
			return unknown("a type assertion whose result the walk does not read")
		}
		result := operand
		if !holds {
			result = state.fromData(zeroSSAData(value.AssertedType))
			result.data.typ = value.AssertedType
		}
		if !value.CommaOk {
			return result, nil
		}
		ok := ssaRuntimeValue{data: constantSSAData(constant.MakeBool(holds), types.Typ[types.Bool])}
		return ssaRuntimeValue{fields: []ssaRuntimeValue{result, ok}, data: ssaData{typ: value.Type()}}, nil
	case *ssa.Field:
		base, err := read(value.X)
		if err != nil {
			return ssaRuntimeValue{}, err
		}
		if value.Field < len(base.fields) {
			return base.fields[value.Field], nil
		}
		return unknown("a field of an unread aggregate")
	case *ssa.Extract:
		base, err := read(value.Tuple)
		if err != nil {
			return ssaRuntimeValue{}, err
		}
		if value.Index < len(base.fields) {
			return base.fields[value.Index], nil
		}
		return unknown("an unread tuple result")
	case *ssa.Slice:
		base, err := read(value.X)
		if err != nil {
			return ssaRuntimeValue{}, err
		}
		bound := func(value ssa.Value, fallback int) (int, bool) {
			if value == nil {
				return fallback, true
			}
			result, err := read(value)
			integer, known := result.data.integer()
			return int(integer), known && err == nil
		}
		if base.data.migration != "" {
			low, lowKnown := bound(value.Low, 0)
			if value.High != nil || !lowKnown || low != 0 {
				return unknown(migrationOperationSSA("a slice"))
			}
			base.data.typ = value.Type()
			return base, nil
		}
		address, length, capacity := base.address, 0, 0
		lowBase := 0
		if base.sequence != nil {
			address, lowBase, length, capacity = base.sequence.address, base.sequence.low, base.sequence.length, base.sequence.cap
		} else if address != nil {
			length = len(state.load(address).fields)
			capacity = length
		} else {
			return unknown("a slice of an unread allocation")
		}
		low, lowKnown := bound(value.Low, 0)
		high, highKnown := bound(value.High, length)
		maximum, maxKnown := bound(value.Max, capacity)
		if !lowKnown || !highKnown || !maxKnown || low < 0 || high < low || maximum < high || maximum > capacity {
			return unknown("a slice with unread bounds")
		}
		return ssaRuntimeValue{sequence: &ssaRuntimeSlice{address, lowBase + low, high - low, maximum - low}, data: ssaData{typ: value.Type()}}, nil
	}
	return unknown(fmt.Sprintf("an instruction outside finite SSA execution (%T)", value))
}

func (r *ssaValueReader) runtimeCallArguments(common *ssa.CallCommon, state *ssaExecution) (ssaRuntimeValue, []ssaRuntimeValue, error) {
	function, err := r.runtimeOperand(common.Value, state)
	if err != nil {
		return ssaRuntimeValue{}, nil, err
	}
	args := make([]ssaRuntimeValue, len(common.Args))
	for i, argument := range common.Args {
		value, err := r.runtimeOperand(argument, state)
		if err != nil {
			return ssaRuntimeValue{}, nil, err
		}
		args[i] = value
	}
	return function, args, nil
}

func (r *ssaValueReader) runtimeInputCall(function ssaRuntimeValue, args []ssaRuntimeValue, parent *ssaExecution, budget *ssaExecutionBudget) ([]ssaExecutionResult, error) {
	if !r.program.flow.input[functionPackage(function.function)] {
		return nil, fmt.Errorf("finite execution cannot enter a dependency body")
	}
	frame := &ssaReadFrame{function: function.function, bindings: map[ssa.Value]ssaOperand{}, init: parent.frame.init}
	child := &ssaExecution{frame: frame, registers: map[ssa.Value]ssaRuntimeValue{}, heap: maps.Clone(parent.heap), alternative: parent.alternative}
	for i, parameter := range function.function.Params {
		if i >= len(args) {
			return nil, fmt.Errorf("an unread call argument in finite execution")
		}
		child.registers[parameter] = args[i]
	}
	for i, free := range function.function.FreeVars {
		if i >= len(function.captures) {
			return nil, fmt.Errorf("an unread closure capture in finite execution")
		}
		child.registers[free] = function.captures[i]
	}
	return r.runSSAFunction(function.function, child, budget, nil, nil)
}

// runtimeCall runs call where it is a builtin execution computes, a call of
// an input function or an outside reader; any other call it does not run,
// and the memory the call's operands reach is unread after it.
func (r *ssaValueReader) runtimeCall(call *ssa.Call, state *ssaExecution, budget *ssaExecutionBudget) ([]ssaExecutionResult, error) {
	common := call.Common()
	function, args, err := r.runtimeCallArguments(common, state)
	if err != nil {
		return nil, err
	}
	result := func(value ssaRuntimeValue) []ssaExecutionResult {
		return []ssaExecutionResult{{state, []ssaRuntimeValue{value}}}
	}
	if builtin, ok := common.Value.(*ssa.Builtin); ok {
		switch builtin.Name() {
		case "len", "cap", "append":
		default:
			state.unreadReachable(args, unrunCallSSA(call, builtin.Name()))
		}
		value, err := r.runtimeBuiltin(builtin.Name(), args, common.Signature().Results(), state)
		return result(value), err
	}
	if function.function != nil && r.program.flow.input[functionPackage(function.function)] {
		return r.runtimeInputCall(function, args, state, budget)
	}
	typ := common.Signature().Results()
	name := "an unresolved call"
	if function.function != nil {
		name = functionKeySSA(function.function)
	}
	if outsideReaders[name] {
		data := make([]ssaData, len(args))
		for i, argument := range args {
			data[i] = state.dataOf(argument)
		}
		value := computeOutsideSSA(name, data, typ.At(0).Type())
		if name == "fmt.Sprintf" && value.reason != "" {
			// Where the walk does not compute the text, fmt can run a
			// method of an argument it does not format.
			state.unreadReachable(args, unrunCallSSA(call, name))
		}
		return result(state.fromData(value)), nil
	}
	state.unreadReachable(append([]ssaRuntimeValue{function}, args...), unrunCallSSA(call, name))
	values := make([]ssaRuntimeValue, typ.Len())
	for i := range values {
		values[i].data = ssaData{typ: typ.At(i).Type(), label: name + "()", reason: "a call outside the input and outside the closed list: " + name}
	}
	return []ssaExecutionResult{{state, values}}, nil
}

func (r *ssaValueReader) runtimeBuiltin(name string, args []ssaRuntimeValue, results *types.Tuple, state *ssaExecution) (ssaRuntimeValue, error) {
	unknown := func(reason string) (ssaRuntimeValue, error) {
		var typ types.Type
		if results.Len() > 0 {
			typ = results.At(0).Type()
		}
		return ssaRuntimeValue{data: ssaData{typ: typ, label: name + "()", reason: reason}}, nil
	}
	switch name {
	case "len", "cap":
		length := 0
		argument := args[0]
		if argument.sequence != nil {
			length = argument.sequence.length
			if name == "cap" {
				length = argument.sequence.cap
			}
		} else if argument.data.migration != "" {
			return unknown(migrationOperationSSA(name))
		} else if argument.data.spanned() {
			return unknown(spanOperationSSA(name))
		} else if text, known := argument.data.string(); known {
			length = len(text)
		} else if argument.address != nil {
			length = len(state.load(argument.address).fields)
		} else if argument.data.reason != "" {
			return unknown(argument.data.reason)
		}
		return ssaRuntimeValue{data: constantSSAData(constant.MakeInt64(int64(length)), types.Typ[types.Int])}, nil
	case "append":
		base, more := args[0], state.dataOf(args[1])
		if base.data.reason != "" || more.reason != "" {
			return unknown("an append with unread elements")
		}
		if more.migration != "" {
			// append(b, migration.SQL...) spreads the field's bytes.
			return unknown(migrationOperationSSA(name))
		}
		var elements []ssaRuntimeValue
		length, capacity, low := 0, 0, 0
		var address *ssaRuntimeAddress
		if base.sequence != nil {
			length, capacity, low, address = base.sequence.length, base.sequence.cap, base.sequence.low, base.sequence.address
			elements = state.load(address).fields[low : low+length]
		}
		if length+len(more.elements) > maxSteps {
			return unknown("an append beyond the finite reading limit")
		}
		added := make([]ssaRuntimeValue, len(more.elements))
		for i, element := range more.elements {
			added[i] = state.fromData(element)
		}
		if address == nil || length+len(added) > capacity {
			capacity, low = length+len(added), 0
			typ := base.data.typ.Underlying().(*types.Slice)
			object := &ssaRuntimeObject{typ: types.NewArray(typ.Elem(), int64(capacity))}
			state.heap[object] = ssaRuntimeValue{fields: append(slices.Clone(elements), added...)}
			address = &ssaRuntimeAddress{object: object}
		} else {
			for i, element := range added {
				if err := state.store(runtimeFieldAddress(address, low+length+i), element); err != nil {
					return ssaRuntimeValue{}, err
				}
			}
		}
		base.sequence = &ssaRuntimeSlice{address, low, length + len(added), capacity}
		return base, nil
	}
	return unknown("a builtin outside finite SSA execution")
}
