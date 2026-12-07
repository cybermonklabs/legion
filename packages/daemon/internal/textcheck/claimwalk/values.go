package claimwalk

import (
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/tools/go/ssa"
)

// A data value is either a constant, an aggregate, or an unread value. Unread
// integer and boolean values can be displayed by an approved formatter; unread
// strings cannot be part of SQL. A reason is retained until SQL consumes it.
type ssaData struct {
	constant  constant.Value
	elements  []ssaData
	keys      []ssaData
	typ       types.Type
	label     string
	reason    string
	migration string
	origins   []ssa.Value
}

type ssaReadFrame struct {
	function *ssa.Function
	bindings map[ssa.Value]ssaOperand
	init     *types.Package
}

type ssaOperand struct {
	value ssa.Value
	frame *ssaReadFrame
}

type ssaChoice struct {
	value ssa.Value
	block *ssa.BasicBlock
	frame *ssaReadFrame
	path  string
}

type ssaAlternative struct {
	data    ssaData
	choices map[ssaChoice]int
	caller  ssa.CallInstruction
	// passed is each call argument this alternative's value flowed through
	// into an input function's parameter: the unread-use audit counts those
	// arguments as reaching the statement the alternative becomes.
	passed []ssaPassedArgument
}

// ssaPassedArgument is the argument at index of call.Common().Args.
type ssaPassedArgument struct {
	call  ssa.CallInstruction
	index int
}

func mergePassedSSA(a, b []ssaPassedArgument) []ssaPassedArgument {
	if len(b) == 0 {
		return a
	}
	out := slices.Clone(a)
	for _, argument := range b {
		if !slices.Contains(out, argument) {
			out = append(out, argument)
		}
	}
	return out
}

type ssaFrameKey struct {
	call   *ssa.Call
	parent *ssaReadFrame
}

type ssaValueReader struct {
	program      *sourceProgram
	roots        map[*ssa.Function]*ssaReadFrame
	frames       map[ssaFrameKey]*ssaReadFrame
	open         map[ssaOperand]bool
	directives   map[*types.Var]string
	depth        int
	relation     *regexp.Regexp
	observed     map[ssa.Value]bool
	provedMemory map[ssaMemoryKey]ssaMemoryProof
}

func newSSAValueReader(program *sourceProgram) *ssaValueReader {
	return &ssaValueReader{
		program: program, roots: map[*ssa.Function]*ssaReadFrame{},
		frames: map[ssaFrameKey]*ssaReadFrame{}, open: map[ssaOperand]bool{},
		directives: map[*types.Var]string{}, observed: map[ssa.Value]bool{},
		provedMemory: map[ssaMemoryKey]ssaMemoryProof{},
	}
}

func (r *ssaValueReader) root(function *ssa.Function) *ssaReadFrame {
	if frame := r.roots[function]; frame != nil {
		return frame
	}
	frame := &ssaReadFrame{function: function, bindings: map[ssa.Value]ssaOperand{}}
	if function.Name() == "init" {
		frame.init = functionPackage(function)
	}
	r.roots[function] = frame
	return frame
}

func (r *ssaValueReader) callFrame(frame *ssaReadFrame, call *ssa.Call, function *ssa.Function) *ssaReadFrame {
	key := ssaFrameKey{call, frame}
	if cached := r.frames[key]; cached != nil {
		return cached
	}
	inner := &ssaReadFrame{function: function, bindings: map[ssa.Value]ssaOperand{}, init: frame.init}
	for i, parameter := range function.Params {
		inner.bindings[parameter] = ssaOperand{call.Call.Args[i], frame}
	}
	if closure, ok := call.Call.Value.(*ssa.MakeClosure); ok {
		for i, free := range function.FreeVars {
			inner.bindings[free] = ssaOperand{closure.Bindings[i], frame}
		}
	}
	r.frames[key] = inner
	return inner
}

func oneSSAData(data ssaData) []ssaAlternative { return []ssaAlternative{{data: data}} }

func constantSSAData(value constant.Value, typ types.Type) ssaData {
	return ssaData{constant: value, typ: typ}
}

func stringSSAData(text string) ssaData {
	return constantSSAData(constant.MakeString(text), types.Typ[types.String])
}

// unknownSSAData is an unread value labelled by the source expression SSA
// records for it, a call as its callee with "()", as an unread part is written.
func unknownSSAData(value ssa.Value, reason string) ssaData {
	label := value.Name()
	if references := value.Referrers(); references != nil {
		for _, reference := range *references {
			if debug, ok := reference.(*ssa.DebugRef); ok {
				label = types.ExprString(debug.Expr)
				if call, ok := ast.Unparen(debug.Expr).(*ast.CallExpr); ok {
					label = types.ExprString(call.Fun) + "()"
				}
				break
			}
		}
	}
	return ssaData{typ: value.Type(), label: label, reason: reason}
}

// relabelUnreadSSA names each unread alternative by value, the expression a
// text reads, keeping the reason it is unread.
func relabelUnreadSSA(alternatives []ssaAlternative, value ssa.Value) {
	label := unknownSSAData(value, "").label
	for i := range alternatives {
		if data := &alternatives[i].data; data.reason != "" && data.constant == nil {
			data.label = label
		}
	}
}

func (data ssaData) string() (string, bool) {
	if data.constant != nil && data.constant.Kind() == constant.String {
		return constant.StringVal(data.constant), true
	}
	return "", false
}

func (data ssaData) integer() (int64, bool) {
	if data.constant != nil && data.constant.Kind() == constant.Int {
		return constant.Int64Val(data.constant)
	}
	return 0, false
}

func (data ssaData) boolean() (bool, bool) {
	if data.constant != nil && data.constant.Kind() == constant.Bool {
		return constant.BoolVal(data.constant), true
	}
	return false, false
}

// combineSSA keeps only compatible choices. Phi values of the same block, and
// conditions supplied through the same caller, therefore cannot vary alone.
func combineSSA(a, b ssaAlternative) (ssaAlternative, bool) {
	out := a
	if out.caller == nil {
		out.caller = b.caller
	} else if b.caller != nil && b.caller != out.caller {
		return ssaAlternative{}, false
	}
	out.passed = mergePassedSSA(a.passed, b.passed)
	if len(b.choices) == 0 {
		return out, true
	}
	if len(a.choices) == 0 {
		out.choices = b.choices
		return out, true
	}
	for key, value := range b.choices {
		if previous, ok := a.choices[key]; ok && previous != value {
			return ssaAlternative{}, false
		}
	}
	out.choices = make(map[ssaChoice]int, len(a.choices)+len(b.choices))
	for key, value := range a.choices {
		out.choices[key] = value
	}
	for key, value := range b.choices {
		out.choices[key] = value
	}
	return out, true
}

func chooseSSA(alternative ssaAlternative, choice ssaChoice, value int) (ssaAlternative, bool) {
	return combineSSA(alternative, ssaAlternative{choices: map[ssaChoice]int{choice: value}})
}

var needSSAExecution = errors.New("the SSA value needs finite control-flow execution")

// ssaCallerRefusal is a refusal of a text a helper reads from its caller: the
// walk names that caller's call as the refused send, as it lists the texts
// the call gives as that call's statement.
type ssaCallerRefusal struct {
	call ssa.CallInstruction
	err  error
}

func (e *ssaCallerRefusal) Error() string { return e.err.Error() }

func (e *ssaCallerRefusal) Unwrap() error { return e.err }

func (r *ssaValueReader) read(value ssa.Value, frame *ssaReadFrame) (out []ssaAlternative, err error) {
	defer func() {
		// A text read from memory a collection proof refuses is an unread
		// part, named where the text reads it.
		var refusal *ssaMemoryRefusal
		if errors.As(err, &refusal) && isStringTypeSSA(value.Type()) {
			out, err = oneSSAData(unknownSSAData(value, refusal.message)), nil
		}
		if call, ok := value.(*ssa.Call); ok && err == nil {
			for i := range out {
				if out[i].data.typ != nil && isStringTypeSSA(out[i].data.typ) {
					out[i].data.origins = mergeSSAOrigins(out[i].data.origins, []ssa.Value{call})
				}
			}
		}
		if err == nil {
			r.observeText(value, out)
		}
	}()
	if r.depth++; r.depth > maxDepth {
		r.depth--
		return nil, tooDeep
	}
	defer func() { r.depth-- }()
	operand := ssaOperand{value, frame}
	if bound, ok := frame.bindings[value]; ok {
		return r.read(bound.value, bound.frame)
	}
	if name, ok := r.migration(value, map[ssa.Value]bool{}); ok {
		return oneSSAData(ssaData{typ: types.Typ[types.String], migration: name}), nil
	}
	if r.open[operand] {
		return nil, fmt.Errorf("%w: cyclic read of %s in %s", needSSAExecution, value, frame.function)
	}
	r.open[operand] = true
	defer delete(r.open, operand)
	switch value := value.(type) {
	case *ssa.Const:
		if value.Value == nil {
			return oneSSAData(ssaData{typ: value.Type()}), nil
		}
		data := constantSSAData(value.Value, value.Type())
		data.origins = []ssa.Value{value}
		return oneSSAData(data), nil
	case *ssa.ChangeType:
		return r.read(value.X, frame)
	case *ssa.Convert:
		if isStringTypeSSA(value.Type()) && isStringTypeSSA(value.X.Type()) {
			return r.read(value.X, frame)
		}
		return oneSSAData(unknownSSAData(value, "a conversion other than between string types")), nil
	case *ssa.MakeInterface:
		// The interface holds a value of X's type; formatting reads that type.
		alternatives, err := r.read(value.X, frame)
		for i := range alternatives {
			alternatives[i].data.typ = value.X.Type()
		}
		return alternatives, err
	case *ssa.TypeAssert:
		return r.typeAssert(value, 0, frame)
	case *ssa.BinOp:
		return r.binary(value, frame)
	case *ssa.Phi:
		return r.phi(value, frame)
	case *ssa.Parameter:
		return r.parameter(value, frame)
	case *ssa.FreeVar:
		var alternatives []ssaAlternative
		index := slices.Index(value.Parent().FreeVars, value)
		for _, closure := range r.program.flow.closures[value.Parent()] {
			read, err := r.read(closure.Bindings[index], r.root(closure.Parent()))
			if err != nil {
				return nil, err
			}
			alternatives = append(alternatives, read...)
		}
		if len(alternatives) == 0 {
			return oneSSAData(unknownSSAData(value, "an unbound closure capture")), nil
		}
		return alternatives, nil
	case *ssa.UnOp:
		if value.Op == token.MUL {
			if reason := r.program.unorderedRead(value); reason != "" {
				return oneSSAData(unknownSSAData(value, reason)), nil
			}
			alternatives, err := r.load(value.X, frame)
			relabelUnreadSSA(alternatives, value)
			return alternatives, err
		}
		if value.Op == token.NOT || value.Op == token.SUB {
			alternatives, err := r.read(value.X, frame)
			for i := range alternatives {
				data := &alternatives[i].data
				if data.constant != nil {
					data.constant = constant.UnaryOp(value.Op, data.constant, 0)
				} else {
					*data = unknownSSAData(value, "an unread unary operand")
				}
			}
			return alternatives, err
		}
		if value.Op == token.ARROW {
			return oneSSAData(unknownSSAData(value, "a receive from a channel")), nil
		}
	case *ssa.MakeSlice:
		return nil, fmt.Errorf("%w: slice creation %s in %s", needSSAExecution, value, frame.function)
	case *ssa.MakeMap:
		return r.mapValue(value, frame)
	case *ssa.Lookup:
		return r.lookup(value, 0, frame)
	case *ssa.Alloc:
		return r.allocation(value, frame)
	case *ssa.Global:
		return r.global(value, frame)
	case *ssa.Slice:
		return r.slice(value, frame)
	case *ssa.Index:
		return r.index(value.X, value.Index, frame)
	case *ssa.Field:
		alternatives, err := r.field(value.X, value.Field, frame)
		relabelUnreadSSA(alternatives, value)
		return alternatives, err
	case *ssa.Call:
		return r.call(value, 0, frame)
	case *ssa.Extract:
		if call, ok := value.Tuple.(*ssa.Call); ok {
			return r.call(call, value.Index, frame)
		}
		var alternatives []ssaAlternative
		var err error
		handled := true
		switch tuple := value.Tuple.(type) {
		case *ssa.Lookup:
			alternatives, err = r.lookup(tuple, value.Index, frame)
		case *ssa.Next:
			alternatives, err = r.mapNext(tuple, value.Index, frame)
		case *ssa.TypeAssert:
			alternatives, err = r.typeAssert(tuple, value.Index, frame)
		case *ssa.UnOp:
			if tuple.Op != token.ARROW {
				handled = false
				break
			}
			alternatives = oneSSAData(unknownSSAData(value, "a receive from a channel"))
			if value.Index != 0 {
				alternatives = oneSSAData(unknownSSAData(value, "a receive's comma-ok result"))
			}
		default:
			handled = false
		}
		if handled {
			for i := range alternatives {
				if alternatives[i].data.reason != "" {
					alternatives[i].data = unknownSSAData(value, alternatives[i].data.reason)
				}
			}
			return alternatives, err
		}
	}
	return oneSSAData(unknownSSAData(value, fmt.Sprintf("an SSA value outside the closed set (%T)", value))), nil
}

// typeAssert reads x.(T) by the dynamic type of each value x can hold. A
// failing assertion panics, so it leaves no value; a failing comma-ok
// assertion gives T's zero value and false. Where the dynamic type is not
// read, so is neither result.
func (r *ssaValueReader) typeAssert(assertion *ssa.TypeAssert, index int, frame *ssaReadFrame) ([]ssaAlternative, error) {
	values, err := r.read(assertion.X, frame)
	if err != nil {
		return nil, err
	}
	var out []ssaAlternative
	for _, alternative := range values {
		holds, known := assertionHoldsSSA(alternative.data, assertion.AssertedType)
		switch {
		case !known:
			alternative.data = unknownSSAData(assertion, "a type assertion of a value whose dynamic type the walk does not read")
		case !assertion.CommaOk && !holds:
			continue
		case assertion.CommaOk && index == 1:
			alternative.data = constantSSAData(constant.MakeBool(holds), types.Typ[types.Bool])
		case !holds:
			alternative.data = zeroSSAData(assertion.AssertedType)
			alternative.data.typ = assertion.AssertedType
		}
		out = append(out, alternative)
	}
	return out, nil
}

// assertionHoldsSSA is whether a value of data's dynamic type satisfies the
// asserted type. A read value of an interface type is the nil interface,
// which satisfies no assertion.
func assertionHoldsSSA(data ssaData, asserted types.Type) (holds, known bool) {
	if data.reason != "" || data.typ == nil {
		return false, false
	}
	if types.IsInterface(data.typ) {
		return false, true
	}
	if iface, ok := asserted.Underlying().(*types.Interface); ok {
		return types.Implements(data.typ, iface), true
	}
	return types.Identical(data.typ, asserted), true
}

func isStringTypeSSA(typ types.Type) bool {
	basic, ok := typ.Underlying().(*types.Basic)
	return ok && basic.Kind() == types.String
}

func (r *ssaValueReader) binary(value *ssa.BinOp, frame *ssaReadFrame) ([]ssaAlternative, error) {
	left, err := r.read(value.X, frame)
	if err != nil {
		return nil, err
	}
	right, err := r.read(value.Y, frame)
	if err != nil {
		return nil, err
	}
	var out []ssaAlternative
	for _, a := range left {
		for _, b := range right {
			combined, ok := combineSSA(a, b)
			if !ok {
				continue
			}
			combined.data = binarySSAData(value, a.data, b.data)
			out = append(out, combined)
		}
	}
	return boundedSSAAlternatives(out)
}

func binarySSAData(value *ssa.BinOp, a, b ssaData) (out ssaData) {
	defer func() {
		out.origins = mergeSSAOrigins(a.origins, b.origins)
	}()
	if a.migration != "" || b.migration != "" {
		return unknownSSAData(value, "a transformation of migration SQL, not its unchanged SQL field")
	}
	if a.constant == nil || b.constant == nil {
		// The unread part keeps its own name: it, not the concatenation,
		// is what the text cannot read.
		unread := a
		if a.constant != nil {
			unread = b
		}
		out = unknownSSAData(value, unread.reason)
		if unread.label != "" {
			out.label = unread.label
		}
		return out
	}
	switch value.Op {
	case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
		return constantSSAData(constant.MakeBool(constant.Compare(a.constant, value.Op, b.constant)), value.Type())
	case token.ADD, token.SUB, token.MUL, token.QUO, token.REM, token.LAND, token.LOR:
		return constantSSAData(constant.BinaryOp(a.constant, value.Op, b.constant), value.Type())
	}
	return unknownSSAData(value, "an operator outside the closed set")
}

func boundedSSAAlternatives(alternatives []ssaAlternative) ([]ssaAlternative, error) {
	if len(alternatives) <= maxCombinations {
		return alternatives, nil
	}
	// A forwarding method can receive arbitrarily many distinct source sends.
	// The limit bounds alternatives of one sending call, not its caller count.
	counts := map[ssa.CallInstruction]int{}
	for _, alternative := range alternatives {
		counts[alternative.caller]++
	}
	for _, alternative := range alternatives {
		if count := counts[alternative.caller]; count > maxCombinations {
			return nil, fmt.Errorf("a text with %d combinations, more than maxCombinations (%d)", count, maxCombinations)
		}
	}
	return alternatives, nil
}

func (r *ssaValueReader) parameter(parameter *ssa.Parameter, frame *ssaReadFrame) ([]ssaAlternative, error) {
	return r.incomingParameter(parameter, frame, map[ssaOperand]bool{})
}

// Direct parameter-to-parameter edges form a finite data-flow graph. Its
// identity cycles add no input text. A cycle through an expression still goes
// through read and is refused instead of truncating a transforming recurrence.
func (r *ssaValueReader) incomingParameter(parameter *ssa.Parameter, frame *ssaReadFrame, open map[ssaOperand]bool) ([]ssaAlternative, error) {
	key := ssaOperand{parameter, frame}
	if open[key] {
		return nil, nil
	}
	if len(open) >= maxDepth {
		return nil, tooDeep
	}
	open[key] = true
	defer delete(open, key)
	callers, reason := r.program.staticCallers(parameter.Parent())
	if reason == noStaticCallers && isStringTypeSSA(parameter.Type()) && r.program.emptyCallerSetProved(parameter.Parent()) {
		receiver := parameter.Parent().Signature.Recv()
		if receiver == nil || parameter.Parent().Params[0] != parameter {
			return nil, nil
		}
	}
	if reason != "" {
		return oneSSAData(unknownSSAData(parameter, reason)), nil
	}
	index := slices.Index(parameter.Parent().Params, parameter)
	var out []ssaAlternative
	for i, caller := range callers {
		argument := sourceCallArgument(caller, parameter.Parent(), index)
		incoming := r.root(caller.Parent())
		var alternatives []ssaAlternative
		var err error
		if forwarded, ok := argument.(*ssa.Parameter); ok {
			alternatives, err = r.incomingParameter(forwarded, incoming, open)
		} else {
			alternatives, err = r.read(argument, incoming)
		}
		if err != nil {
			var refusal *ssaCallerRefusal
			if (isStringTypeSSA(parameter.Type()) || collectionTypeSSA(parameter.Type())) && caller.Pos().IsValid() && caller.Parent().Syntax() != nil && !errors.As(err, &refusal) {
				// A text a helper reads from a caller is that caller's
				// statement, so is its refusal.
				err = &ssaCallerRefusal{call: caller, err: err}
			}
			return nil, err
		}
		if caller.Parent().Syntax() == nil {
			// A wrapper SSA makes names its parameters after no source;
			// the unread part is this parameter.
			relabelUnreadSSA(alternatives, parameter)
		}
		position := index
		if caller.Common().IsInvoke() && parameter.Parent().Signature.Recv() != nil {
			position--
		}
		var passed []ssaPassedArgument
		if position >= 0 {
			passed = []ssaPassedArgument{{caller, position}}
		}
		for _, alternative := range alternatives {
			chosen, ok := chooseSSA(alternative, ssaChoice{frame: frame}, i)
			if !ok {
				continue
			}
			chosen.passed = mergePassedSSA(chosen.passed, passed)
			if isStringTypeSSA(parameter.Type()) || collectionTypeSSA(parameter.Type()) {
				if chosen.caller == nil && caller.Pos().IsValid() && caller.Parent().Syntax() != nil {
					chosen.caller = caller
				}
			}
			out = append(out, chosen)
		}
	}
	r.observeText(parameter, out)
	return boundedSSAAlternatives(out)
}

func collectionTypeSSA(typ types.Type) bool {
	switch typ.Underlying().(type) {
	case *types.Slice, *types.Array, *types.Map, *types.Struct:
		return true
	}
	return false
}

func (r *ssaValueReader) condition(value ssa.Value, frame *ssaReadFrame, truth bool) ([]ssaAlternative, error) {
	if bound, ok := frame.bindings[value]; ok {
		return r.condition(bound.value, bound.frame, truth)
	}
	if not, ok := value.(*ssa.UnOp); ok && not.Op == token.NOT {
		return r.condition(not.X, frame, !truth)
	}
	alternatives, err := r.read(value, frame)
	var refusal *ssaMemoryRefusal
	if errors.Is(err, needSSAExecution) || errors.As(err, &refusal) || err == nil && len(alternatives) == 0 {
		// An unread condition selects both phi choices. It contributes no SQL
		// characters; a data read of the same value still must be readable.
		// Memory a collection proof refuses is unread, and so is a condition
		// with no incoming value, as a parameter of a function no code calls.
		alternatives = oneSSAData(unknownSSAData(value, "an unknown control-flow condition"))
	} else if err != nil {
		return nil, err
	}
	var out []ssaAlternative
	for _, alternative := range alternatives {
		alternative.caller, alternative.passed = nil, nil
		if boolean, known := alternative.data.boolean(); known {
			if boolean == truth {
				out = append(out, alternative)
			}
			continue
		}
		chosen := 0
		if truth {
			chosen = 1
		}
		if constrained, ok := chooseSSA(alternative, r.conditionChoice(value, frame), chosen); ok {
			out = append(out, constrained)
		}
	}
	return out, nil
}

// Repeated projections of one immutable SSA aggregate read the same field,
// even though the builder emits a separate Field instruction for each use.
func (r *ssaValueReader) conditionChoice(value ssa.Value, frame *ssaReadFrame) ssaChoice {
	choice := ssaChoice{frame: frame}
	for {
		switch field := value.(type) {
		case *ssa.Field:
			choice.path = fmt.Sprintf(".%d%s", field.Field, choice.path)
			value = field.X
		case *ssa.UnOp:
			if field.Op != token.MUL {
				choice.value = value
				return choice
			}
			address := field.X
			path := choice.path
			for {
				projection, ok := address.(*ssa.FieldAddr)
				if !ok {
					break
				}
				path = fmt.Sprintf(".%d%s", projection.Field, path)
				address = projection.X
			}
			if allocation, ok := address.(*ssa.Alloc); ok {
				if initial := r.immutableAggregate(allocation, field); initial != nil {
					value, choice.path = initial, path
					continue
				}
			}
			choice.value = value
			return choice
		default:
			choice.value = value
			return choice
		}
	}
}

func (r *ssaValueReader) immutableAggregate(allocation *ssa.Alloc, read ssa.Instruction) ssa.Value {
	var initial *ssa.Store
	for _, reference := range r.program.references(allocation) {
		switch reference := reference.(type) {
		case *ssa.Store:
			if reference.Addr != allocation || initial != nil {
				return nil
			}
			initial = reference
		case *ssa.FieldAddr:
			if !r.readOnlyAddress(reference, map[ssa.Value]bool{}) {
				return nil
			}
		case *ssa.UnOp, *ssa.DebugRef:
		default:
			return nil
		}
	}
	if initial == nil || !initial.Block().Dominates(read.Block()) {
		return nil
	}
	if initial.Block() == read.Block() && slices.Index(initial.Block().Instrs, ssa.Instruction(initial)) >= slices.Index(read.Block().Instrs, read) {
		return nil
	}
	return initial.Val
}

func (r *ssaValueReader) phi(phi *ssa.Phi, frame *ssaReadFrame) ([]ssaAlternative, error) {
	var out []ssaAlternative
	for i, edge := range phi.Edges {
		alternatives, err := r.read(edge, frame)
		if err != nil {
			return nil, err
		}
		conditions := []ssaAlternative{{}}
		parent := phi.Block().Idom()
		if parent != nil && len(parent.Instrs) > 0 {
			if branch, ok := parent.Instrs[len(parent.Instrs)-1].(*ssa.If); ok {
				predecessor := phi.Block().Preds[i]
				for side, successor := range parent.Succs {
					if successor.Dominates(predecessor) || predecessor == parent && successor == phi.Block() {
						conditions, err = r.condition(branch.Cond, frame, side == 0)
						if err != nil {
							return nil, err
						}
						break
					}
				}
			}
		}
		for _, alternative := range alternatives {
			selected, ok := chooseSSA(alternative, ssaChoice{block: phi.Block(), frame: frame}, i)
			if !ok {
				continue
			}
			for _, condition := range conditions {
				if combined, ok := combineSSA(selected, condition); ok {
					out = append(out, combined)
				}
			}
		}
	}
	return boundedSSAAlternatives(out)
}

func (r *ssaValueReader) returnConditions(block *ssa.BasicBlock, frame *ssaReadFrame) ([]ssaAlternative, error) {
	out := []ssaAlternative{{}}
	for current := block; current.Idom() != nil; current = current.Idom() {
		parent := current.Idom()
		if len(parent.Instrs) == 0 {
			continue
		}
		branch, ok := parent.Instrs[len(parent.Instrs)-1].(*ssa.If)
		if !ok {
			continue
		}
		for side, successor := range parent.Succs {
			// Reaching a successor proves its edge was taken only where the
			// branch is its one predecessor: an if with no else falls
			// through to its join block on both sides.
			if len(successor.Preds) != 1 || !successor.Dominates(current) {
				continue
			}
			conditions, err := r.condition(branch.Cond, frame, side == 0)
			if err != nil {
				return nil, err
			}
			var next []ssaAlternative
			for _, previous := range out {
				for _, condition := range conditions {
					if combined, ok := combineSSA(previous, condition); ok {
						next = append(next, combined)
					}
				}
			}
			out = next
		}
	}
	return out, nil
}

func (r *ssaValueReader) call(call *ssa.Call, index int, frame *ssaReadFrame) (out []ssaAlternative, err error) {
	if builtin, ok := call.Call.Value.(*ssa.Builtin); ok {
		return r.builtin(call, builtin.Name(), frame)
	}
	function := call.Call.StaticCallee()
	if function == nil {
		return oneSSAData(unknownSSAData(call, "a call whose callee does not resolve statically")), nil
	}
	if !r.program.flow.input[functionPackage(function)] {
		return r.outsideCall(call, function, frame)
	}
	inner := r.callFrame(frame, call, function)
	defer func() {
		if errors.Is(err, needSSAExecution) {
			out, err = r.executeReturn(function, inner, index)
		}
		// An unread return is the call's unread part where the text reads it.
		relabelUnreadSSA(out, call)
	}()
	for _, block := range function.Blocks {
		for _, instruction := range block.Instrs {
			returned, ok := instruction.(*ssa.Return)
			if !ok || index >= len(returned.Results) {
				continue
			}
			conditions, err := r.returnConditions(block, inner)
			if err != nil {
				return nil, err
			}
			if len(conditions) == 0 {
				continue
			}
			alternatives, err := r.read(returned.Results[index], inner)
			if err != nil {
				return nil, err
			}
			for _, alternative := range alternatives {
				for _, condition := range conditions {
					if combined, ok := combineSSA(alternative, condition); ok {
						out = append(out, combined)
					}
				}
			}
		}
	}
	if len(out) == 0 {
		return oneSSAData(unknownSSAData(call, "a function with no readable return")), nil
	}
	return boundedSSAAlternatives(out)
}

// functionKeySSA names a function by its package path and name, a method by
// its receiver type and name.
func functionKeySSA(function *ssa.Function) string {
	if object, ok := function.Object().(*types.Func); ok && object.Pkg() != nil {
		if object.Type().(*types.Signature).Recv() != nil {
			return object.FullName()
		}
		return object.Pkg().Path() + "." + object.Name()
	}
	return function.String()
}

func (r *ssaValueReader) outsideCall(call *ssa.Call, function *ssa.Function, frame *ssaReadFrame) ([]ssaAlternative, error) {
	name := functionKeySSA(function)
	if name == "strconv.Itoa" || name == "strconv.FormatInt" {
		// The digits cannot spell a table, so the text keeps a placeholder,
		// but the argument is still read: a value the walk refuses, as a
		// package variable a directive or the linker can set, refuses here too.
		if _, err := r.read(call.Call.Args[0], frame); err != nil {
			return nil, err
		}
		if name == "strconv.FormatInt" {
			base, err := r.read(call.Call.Args[1], frame)
			if err != nil || len(base) != 1 {
				return nil, err
			}
			integer, known := base[0].data.integer()
			if !known || integer < 2 || integer > 10 {
				return oneSSAData(unknownSSAData(call, "FormatInt with an unread base or a base greater than ten")), nil
			}
		}
		return oneSSAData(stringSSAData("{" + name + "()}")), nil
	}
	switch name {
	case "strings.Join", "strings.ReplaceAll", "strings.ToLower", "strings.ToUpper", "strings.TrimSpace", "fmt.Sprintf":
	default:
		return oneSSAData(unknownSSAData(call, "a call outside the input and outside the closed list: "+name)), nil
	}
	arguments := [][]ssaAlternative{nil}
	arguments[0] = []ssaAlternative{{data: ssaData{}}}
	for _, argument := range call.Call.Args {
		read, err := r.read(argument, frame)
		if err != nil {
			return nil, err
		}
		previous := arguments[len(arguments)-1]
		var next []ssaAlternative
		for _, before := range previous {
			for _, after := range read {
				if combined, ok := combineSSA(before, after); ok {
					combined.data = ssaData{elements: append(slices.Clone(before.data.elements), after.data)}
					next = append(next, combined)
				}
			}
		}
		if _, err := boundedSSAAlternatives(next); err != nil {
			return nil, err
		}
		arguments = append(arguments, next)
	}
	out := arguments[len(arguments)-1]
	for i := range out {
		out[i].data = computeOutsideSSA(name, out[i].data.elements, call.Type())
	}
	return out, nil
}

func computeOutsideSSA(name string, args []ssaData, typ types.Type) (out ssaData) {
	defer func() {
		for _, argument := range args {
			out.origins = mergeSSAOrigins(out.origins, dataOriginsSSA(argument))
		}
	}()
	unread := func(reason string) ssaData { return ssaData{typ: typ, label: name + "()", reason: reason} }
	texts := make([]string, len(args))
	for i, argument := range args {
		if name == "strings.Join" && i == 0 || name == "fmt.Sprintf" && i == 1 {
			continue
		}
		text, known := argument.string()
		if !known {
			return unread(argument.reason)
		}
		texts[i] = text
	}
	switch name {
	case "strings.Join":
		if args[0].reason != "" {
			return unread(args[0].reason)
		}
		parts := make([]string, len(args[0].elements))
		for i, element := range args[0].elements {
			text, known := element.string()
			if !known {
				return unread(element.reason)
			}
			parts[i] = text
		}
		return stringSSAData(strings.Join(parts, texts[1]))
	case "strings.ReplaceAll":
		return stringSSAData(strings.ReplaceAll(texts[0], texts[1], texts[2]))
	case "strings.ToLower":
		return stringSSAData(strings.ToLower(texts[0]))
	case "strings.ToUpper":
		return stringSSAData(strings.ToUpper(texts[0]))
	case "strings.TrimSpace":
		return stringSSAData(strings.TrimSpace(texts[0]))
	case "fmt.Sprintf":
		if args[1].reason != "" {
			return unread(args[1].reason)
		}
		text, reason := formatSSA(texts[0], args[1].elements)
		if reason != "" {
			out = unread(reason)
			// An unread argument names itself, as it would in the text.
			for _, argument := range args[1].elements {
				if argument.reason != "" && argument.label != "" {
					out.label = argument.label
					break
				}
			}
			return out
		}
		return stringSSAData(text)
	}
	return unread("an outside call not on the closed list")
}

// A formatted argument is the value its interface holds. value prints as the
// program's argument does under verbs, or under every verb when verbs is empty;
// placeholder stands for an unread integer or boolean under a plain directive.
type formatArgumentSSA struct {
	value       any
	verbs       string
	placeholder string
	reason      string
}

// formatSSA computes fmt.Sprintf(format, args...) or says why it cannot. When
// every argument is a readable value of a predeclared string, integer or
// boolean type, the host's fmt formats the same values of the same types.
// Otherwise each directive must consume one argument in order, so that a
// defined type is checked against its verb and an unread value is replaced by
// its placeholder without fmt naming a type the host value does not have.
func formatSSA(format string, args []ssaData) (string, string) {
	arguments := make([]formatArgumentSSA, len(args))
	values := make([]any, len(args))
	exact := true
	for i, data := range args {
		arguments[i] = formatArgumentOf(data)
		if arguments[i].reason != "" {
			return "", arguments[i].reason
		}
		values[i] = arguments[i].value
		exact = exact && arguments[i].verbs == ""
	}
	if exact {
		return fmt.Sprintf(format, values...), ""
	}
	directives, ok := formatDirectivesSSA(format)
	if !ok || len(directives) != len(arguments) {
		return "", "a format whose directives do not take its arguments one at a time in order, beside a value of a defined type or an unread value"
	}
	var rewritten strings.Builder
	kept := values[:0]
	last := 0
	for i, directive := range directives {
		argument, text := arguments[i], format[directive.start:directive.end]
		if argument.verbs != "" && !strings.ContainsRune(argument.verbs, directive.verb) || argument.placeholder != "" && len(text) != 2 {
			return "", fmt.Sprintf("the directive %s of a value of type %s, whose formatted text the walk does not read", text, args[i].typ)
		}
		if argument.placeholder == "" {
			kept = append(kept, argument.value)
			continue
		}
		rewritten.WriteString(format[last:directive.start])
		rewritten.WriteString(strings.ReplaceAll(argument.placeholder, "%", "%%"))
		last = directive.end
	}
	rewritten.WriteString(format[last:])
	return fmt.Sprintf(rewritten.String(), kept...), ""
}

// formatArgumentOf reads one argument by its dynamic type. A type with methods
// can format itself through String, Error, Format or GoString, so it refuses
// even when its value is read. A defined type without methods prints as its
// kind except where fmt names the type: %T, %p and verbs outside its kind.
func formatArgumentOf(data ssaData) formatArgumentSSA {
	refuse := func(reason string) formatArgumentSSA {
		if data.reason != "" {
			reason = data.reason
		}
		return formatArgumentSSA{reason: reason}
	}
	if data.typ == nil {
		return refuse("a formatted value of an unread type")
	}
	typ := types.Unalias(data.typ)
	basic, ok := typ.Underlying().(*types.Basic)
	if !ok || basic.Info()&types.IsUntyped != 0 || basic.Info()&(types.IsString|types.IsInteger|types.IsBoolean) == 0 {
		return refuse(fmt.Sprintf("a formatted value of type %s, which is no string, integer or boolean type", typ))
	}
	named, defined := typ.(*types.Named)
	if defined && named.NumMethods() > 0 {
		return refuse(fmt.Sprintf("a formatted value of type %s, whose methods can supply its text through String, Error, Format or GoString", typ))
	}
	verbs, plain := "qsvxX", ""
	switch {
	case basic.Info()&types.IsBoolean != 0:
		verbs, plain = "tv", "tv"
	case basic.Info()&types.IsInteger != 0:
		verbs, plain = "bcdoOqvxXU", "dv"
	}
	if !defined {
		verbs = ""
	}
	if data.constant == nil {
		if plain == "" {
			return refuse("a formatted string the walk does not read")
		}
		if data.label == "" || strings.ContainsAny(data.label, "{}") {
			return refuse("a formatted value the walk does not read and cannot name")
		}
		return formatArgumentSSA{verbs: plain, placeholder: "{" + data.label + "}"}
	}
	value, ok := hostValueSSA(data.constant, basic.Kind())
	if !ok {
		return refuse(fmt.Sprintf("a formatted constant %s that type %s cannot hold", data.constant, typ))
	}
	return formatArgumentSSA{value: value, verbs: verbs}
}

// hostValueSSA is the host value of the predeclared kind. A constant the kind
// cannot hold refuses rather than wrapping into a value the program never has.
func hostValueSSA(value constant.Value, kind types.BasicKind) (any, bool) {
	switch value.Kind() {
	case constant.Bool:
		return constant.BoolVal(value), kind == types.Bool
	case constant.String:
		return constant.StringVal(value), kind == types.String
	case constant.Int:
		if signed, exact := constant.Int64Val(value); exact {
			switch kind {
			case types.Int:
				return fitSSA[int](signed)
			case types.Int8:
				return fitSSA[int8](signed)
			case types.Int16:
				return fitSSA[int16](signed)
			case types.Int32:
				return fitSSA[int32](signed)
			case types.Int64:
				return signed, true
			}
		}
		if unsigned, exact := constant.Uint64Val(value); exact {
			switch kind {
			case types.Uint:
				return fitSSA[uint](unsigned)
			case types.Uint8:
				return fitSSA[uint8](unsigned)
			case types.Uint16:
				return fitSSA[uint16](unsigned)
			case types.Uint32:
				return fitSSA[uint32](unsigned)
			case types.Uint64:
				return unsigned, true
			case types.Uintptr:
				return fitSSA[uintptr](unsigned)
			}
		}
	}
	return nil, false
}

func fitSSA[T int | int8 | int16 | int32 | uint | uint8 | uint16 | uint32 | uintptr, V int64 | uint64](value V) (any, bool) {
	converted := T(value)
	return converted, V(converted) == value
}

type formatDirectiveSSA struct {
	start, end int
	verb       rune
}

// formatDirectivesSSA lists the directives that take an argument, parsed as
// fmt's doPrintf parses them. It refuses an explicit argument index, a '*'
// width or precision, a number fmt would treat as overflowing and a missing
// verb: around those the directive-to-argument pairing is not read here.
func formatDirectivesSSA(format string) ([]formatDirectiveSSA, bool) {
	var directives []formatDirectiveSSA
	number := func(i int) (int, bool) {
		start := i
		for i < len(format) && '0' <= format[i] && format[i] <= '9' {
			i++
		}
		return i, i-start <= 6
	}
	for i := 0; i < len(format); {
		if format[i] != '%' {
			i++
			continue
		}
		start := i
		i++
		for i < len(format) && strings.IndexByte("#0+- ", format[i]) >= 0 {
			i++
		}
		var ok bool
		i, ok = number(i)
		if ok && i+1 < len(format) && format[i] == '.' {
			i, ok = number(i + 1)
		}
		if !ok || i >= len(format) || format[i] == '[' || format[i] == '*' {
			return nil, false
		}
		verb, size := utf8.DecodeRuneInString(format[i:])
		i += size
		if verb != '%' {
			directives = append(directives, formatDirectiveSSA{start, i, verb})
		}
	}
	return directives, true
}

func (r *ssaValueReader) builtin(call *ssa.Call, name string, frame *ssaReadFrame) ([]ssaAlternative, error) {
	switch name {
	case "len", "cap":
		values, err := r.read(call.Call.Args[0], frame)
		for i := range values {
			data := &values[i].data
			if text, known := data.string(); known {
				*data = constantSSAData(constant.MakeInt64(int64(len(text))), call.Type())
			} else if data.reason == "" {
				*data = constantSSAData(constant.MakeInt64(int64(len(data.elements))), call.Type())
			} else {
				*data = unknownSSAData(call, data.reason)
			}
		}
		return values, err
	case "append":
		// The result is a root of its own: its memory may be new or the base's.
		if err := r.checkLocalMemory(call, frame.init, false); err != nil {
			return nil, err
		}
		base, err := r.read(call.Call.Args[0], frame)
		if err != nil {
			return nil, err
		}
		more, err := r.read(call.Call.Args[1], frame)
		if err != nil {
			return nil, err
		}
		var out []ssaAlternative
		for _, before := range base {
			for _, after := range more {
				if combined, ok := combineSSA(before, after); ok {
					if before.data.reason != "" {
						combined.data = unknownSSAData(call, before.data.reason)
					} else if after.data.reason != "" {
						combined.data = unknownSSAData(call, after.data.reason)
					} else {
						combined.data = ssaData{typ: call.Type(), elements: append(slices.Clone(before.data.elements), after.data.elements...)}
					}
					out = append(out, combined)
				}
			}
		}
		return boundedSSAAlternatives(out)
	}
	return oneSSAData(unknownSSAData(call, "a builtin outside the closed set: "+name)), nil
}

func zeroSSAData(typ types.Type) ssaData {
	switch typ := typ.Underlying().(type) {
	case *types.Basic:
		switch {
		case typ.Info()&types.IsString != 0:
			return stringSSAData("")
		case typ.Info()&types.IsBoolean != 0:
			return constantSSAData(constant.MakeBool(false), typ)
		case typ.Info()&types.IsNumeric != 0:
			return constantSSAData(constant.MakeInt64(0), typ)
		}
	case *types.Array:
		if typ.Len() > maxSteps {
			return ssaData{typ: typ, reason: "an array larger than the finite reading limit"}
		}
		out := ssaData{typ: typ, elements: make([]ssaData, int(typ.Len()))}
		for i := range out.elements {
			out.elements[i] = zeroSSAData(typ.Elem())
		}
		return out
	case *types.Struct:
		out := ssaData{typ: typ, elements: make([]ssaData, typ.NumFields())}
		for i := range out.elements {
			out.elements[i] = zeroSSAData(typ.Field(i).Type())
		}
		return out
	}
	return ssaData{typ: typ}
}

func (r *ssaValueReader) load(address ssa.Value, frame *ssaReadFrame) ([]ssaAlternative, error) {
	if bound, ok := frame.bindings[address]; ok {
		return r.load(bound.value, bound.frame)
	}
	switch address := address.(type) {
	case *ssa.Global:
		return r.global(address, frame)
	case *ssa.Alloc:
		return r.allocation(address, frame)
	case *ssa.IndexAddr:
		return r.index(address.X, address.Index, frame)
	case *ssa.FieldAddr:
		return r.field(address.X, address.Field, frame)
	case *ssa.FreeVar:
		index := slices.Index(address.Parent().FreeVars, address)
		var out []ssaAlternative
		for _, closure := range r.program.flow.closures[address.Parent()] {
			if allocation, ok := closure.Bindings[index].(*ssa.Alloc); ok {
				values, applicable, err := r.capturedSnapshot(allocation, closure, r.root(closure.Parent()))
				if applicable {
					if err != nil {
						return nil, err
					}
					out = append(out, values...)
					continue
				}
			}
			values, err := r.load(closure.Bindings[index], r.root(closure.Parent()))
			if err != nil {
				return nil, err
			}
			out = append(out, values...)
		}
		return out, nil
	}
	return oneSSAData(unknownSSAData(address, "a load whose memory is not a closed input allocation")), nil
}

func (r *ssaValueReader) global(global *ssa.Global, frame *ssaReadFrame) ([]ssaAlternative, error) {
	object, ok := global.Object().(*types.Var)
	if !ok || !r.program.flow.input[global.Pkg.Pkg] {
		return oneSSAData(unknownSSAData(global, "a package variable outside the input")), nil
	}
	at := r.program.program.Fset.Position(object.Pos())
	refuse := func(format string, arguments ...any) error {
		pkg := strings.TrimPrefix(object.Pkg().Path(), r.program.module+"/")
		return fmt.Errorf("reads the package-level variable %s.%s declared at %s:%d, %s", pkg, object.Name(), at.Filename, at.Line, fmt.Sprintf(format, arguments...))
	}
	if reason := r.directives[object]; reason != "" {
		return nil, refuse("%s", reason)
	}
	typ := object.Type()
	if collectionTypeSSA(typ) {
		if err := r.checkCollection(global, frame); err != nil {
			return nil, err
		}
		values, _, err := r.memoryCell(typ, []ssa.Value{global}, r.root(global.Pkg.Func("init")), global.Pkg.Func("init"))
		return values, err
	}
	// A write names the code that changes the variable, whatever its type.
	var stores []*ssa.Store
	for _, reference := range r.program.references(global) {
		switch reference := reference.(type) {
		case *ssa.Store:
			if reference.Addr != global {
				return nil, refuse("whose address %s stores at %s", reference.Parent(), r.program.at(reference))
			}
			if reference.Parent() != global.Pkg.Func("init") {
				return nil, refuse("which %s writes at %s, outside its package initializer", reference.Parent(), r.program.at(reference))
			}
			stores = append(stores, reference)
		case *ssa.UnOp:
			if reference.Op != token.MUL {
				return nil, refuse("which %s reads at %s other than by a load", reference.Parent(), r.program.at(reference))
			}
		case *ssa.DebugRef:
		default:
			return nil, refuse("whose address %s takes at %s, which can write it", reference.Parent(), r.program.at(reference))
		}
	}
	named, defined := typ.(*types.Named)
	if !defined || !r.program.flow.input[named.Obj().Pkg()] || !isStringTypeSSA(named) {
		return nil, refuse("whose type is not a defined string type declared in the input")
	}
	if len(stores) == 0 {
		// Nothing writes it and no flag sets a defined type, so it holds
		// its type's zero value.
		data := zeroSSAData(typ)
		data.typ = typ
		return oneSSAData(data), nil
	}
	if len(stores) != 1 {
		return nil, refuse("with more than one initializer store")
	}
	return r.read(stores[0].Val, r.root(stores[0].Parent()))
}

func (r *ssaValueReader) allocation(allocation *ssa.Alloc, frame *ssaReadFrame) ([]ssaAlternative, error) {
	typ := allocation.Type().Underlying().(*types.Pointer).Elem()
	if collectionTypeSSA(typ) {
		if err := r.checkLocalMemory(allocation, frame.init, false); err != nil {
			return nil, err
		}
	}
	values, _, err := r.memoryCell(typ, []ssa.Value{allocation}, frame, nil)
	return values, err
}

func (r *ssaValueReader) memoryCell(typ types.Type, addresses []ssa.Value, frame *ssaReadFrame, initializer *ssa.Function) ([]ssaAlternative, bool, error) {
	base := zeroSSAData(typ)
	values := oneSSAData(base)
	if base.reason != "" {
		return values, false, nil
	}
	var store *ssa.Store
	children := map[int][]ssa.Value{}
	for _, address := range addresses {
		for _, reference := range r.program.references(address) {
			if initializer != nil && reference.Parent() != initializer {
				continue
			}
			switch reference := reference.(type) {
			case *ssa.Store:
				if reference.Addr != address {
					return oneSSAData(unknownSSAData(address, "a local allocation whose address is stored elsewhere at "+r.program.at(reference))), false, nil
				}
				if store != nil && store != reference {
					return nil, false, fmt.Errorf("%w: multiple stores through %s in %s", needSSAExecution, address, frame.function)
				}
				store = reference
			case *ssa.IndexAddr:
				index, ok := reference.Index.(*ssa.Const)
				if !ok || index.Value == nil {
					return nil, false, fmt.Errorf("%w: non-constant element address %s in %s", needSSAExecution, reference, frame.function)
				}
				integer, known := constant.Int64Val(index.Value)
				if !known || integer < 0 || integer >= int64(len(base.elements)) {
					return nil, false, fmt.Errorf("%w: unread element index %s in %s", needSSAExecution, reference, frame.function)
				}
				children[int(integer)] = append(children[int(integer)], reference)
			case *ssa.FieldAddr:
				children[reference.Field] = append(children[reference.Field], reference)
			case *ssa.DebugRef:
				if unary, ok := reference.Expr.(*ast.UnaryExpr); ok && unary.Op == token.AND {
					if _, literal := unary.X.(*ast.CompositeLit); !literal {
						return oneSSAData(unknownSSAData(address, "a local whose address is taken at "+r.program.at(reference)+", which can write it")), false, nil
					}
				}
			case *ssa.UnOp, *ssa.Slice:
			case *ssa.MakeClosure:
				for i, binding := range reference.Bindings {
					if binding == address && !r.readOnlyAddress(reference.Fn.(*ssa.Function).FreeVars[i], map[ssa.Value]bool{}) {
						return nil, false, fmt.Errorf("%w: a closure writes captured %s in %s", needSSAExecution, address, frame.function)
					}
				}
			default:
				return oneSSAData(unknownSSAData(address, "a local allocation whose address escapes at "+r.program.at(reference)+", which can write it")), false, nil
			}
		}
	}
	written := store != nil
	if store != nil {
		var err error
		values, err = r.read(store.Val, frame)
		if err != nil {
			return nil, false, err
		}
	}
	for index, childAddresses := range children {
		childType := childAddresses[0].Type().Underlying().(*types.Pointer).Elem()
		childValues, childWritten, err := r.memoryCell(childType, childAddresses, frame, initializer)
		if err != nil {
			return nil, false, err
		}
		if !childWritten {
			continue
		}
		written = true
		var next []ssaAlternative
		for _, before := range values {
			for _, after := range childValues {
				combined, ok := combineSSA(before, after)
				if !ok {
					continue
				}
				combined.data = before.data
				combined.data.elements = slices.Clone(before.data.elements)
				if len(combined.data.elements) != len(base.elements) {
					combined.data = base
					combined.data.elements = slices.Clone(base.elements)
					for i, field := range base.elements {
						combined.data.elements[i] = ssaData{typ: field.typ, label: before.data.label, reason: before.data.reason}
					}
				}
				combined.data.elements[index] = after.data
				next = append(next, combined)
			}
		}
		values, err = boundedSSAAlternatives(next)
		if err != nil {
			return nil, false, err
		}
	}
	return values, written, nil
}

func (r *ssaValueReader) field(value ssa.Value, field int, frame *ssaReadFrame) ([]ssaAlternative, error) {
	alternatives, err := r.read(value, frame)
	for i := range alternatives {
		if field >= len(alternatives[i].data.elements) {
			alternatives[i].data = unknownSSAData(value, "a field of an unread aggregate")
		} else {
			alternatives[i].data = alternatives[i].data.elements[field]
		}
	}
	return alternatives, err
}

func (r *ssaValueReader) index(value, at ssa.Value, frame *ssaReadFrame) ([]ssaAlternative, error) {
	sequences, err := r.read(value, frame)
	if err != nil {
		return nil, err
	}
	indexes, indexError := r.read(at, frame)
	var out []ssaAlternative
	for _, sequence := range sequences {
		if sequence.data.reason != "" {
			out = append(out, sequence)
			continue
		}
		if indexError == nil && len(indexes) == 1 {
			if index, known := indexes[0].data.integer(); known {
				if index < 0 || index >= int64(len(sequence.data.elements)) {
					continue
				}
				sequence.data = sequence.data.elements[index]
				out = append(out, sequence)
				continue
			}
		}
		for i, element := range sequence.data.elements {
			if chosen, ok := chooseSSA(sequence, ssaChoice{value: at, frame: frame}, i); ok {
				chosen.data = element
				out = append(out, chosen)
			}
		}
	}
	return boundedSSAAlternatives(out)
}

func (r *ssaValueReader) slice(value *ssa.Slice, frame *ssaReadFrame) ([]ssaAlternative, error) {
	sequences, err := r.read(value.X, frame)
	if err != nil {
		return nil, err
	}
	bound := func(value ssa.Value, fallback int) (int, bool) {
		if value == nil {
			return fallback, true
		}
		read, err := r.read(value, frame)
		if err != nil || len(read) != 1 {
			return 0, false
		}
		integer, known := read[0].data.integer()
		return int(integer), known
	}
	for i := range sequences {
		data := &sequences[i].data
		low, lowKnown := bound(value.Low, 0)
		high, highKnown := bound(value.High, len(data.elements))
		if !lowKnown || !highKnown || low < 0 || high < low || high > len(data.elements) {
			*data = unknownSSAData(value, "a slice with unread bounds")
		} else {
			data.elements = data.elements[low:high]
			data.typ = value.Type()
		}
	}
	return sequences, nil
}

func (r *ssaValueReader) readOnlyAddress(address ssa.Value, seen map[ssa.Value]bool) bool {
	return r.program.writingUse(address, seen) == nil
}

// writingUse is a use of the memory at address other than a load, a debug
// reference, a field or element address whose uses only read, and a closure
// binding whose closure only reads it: the first use that can write the
// memory, or nil where every use reads it.
func (p *sourceProgram) writingUse(address ssa.Value, seen map[ssa.Value]bool) ssa.Instruction {
	if seen[address] {
		return nil
	}
	seen[address] = true
	for _, reference := range p.references(address) {
		switch reference := reference.(type) {
		case *ssa.UnOp:
			if reference.Op == token.MUL {
				continue
			}
		case *ssa.DebugRef:
			continue
		case *ssa.FieldAddr, *ssa.IndexAddr:
			if use := p.writingUse(reference.(ssa.Value), seen); use != nil {
				return use
			}
			continue
		case *ssa.MakeClosure:
			for i, binding := range reference.Bindings {
				if binding != address {
					continue
				}
				if use := p.writingUse(reference.Fn.(*ssa.Function).FreeVars[i], seen); use != nil {
					return use
				}
			}
			continue
		}
		return reference
	}
	return nil
}

func (r *ssaValueReader) observeText(value ssa.Value, alternatives []ssaAlternative) {
	if r.relation == nil || r.observed[value] {
		return
	}
	for _, alternative := range alternatives {
		if text, known := alternative.data.string(); known && r.relation.MatchString(text) {
			r.observed[value] = true
			return
		}
	}
}
