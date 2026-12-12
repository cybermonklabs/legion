package claimwalk

import (
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/tools/go/ssa"
)

// A data value is either a constant, an aggregate, an unread value, or the
// unchanged SQL field of a migration. Unread integer and boolean values can
// be displayed by an approved formatter; unread strings cannot be part of
// SQL. A reason is retained until SQL consumes it. A migration's field holds
// no constant, no element and no reason, yet it is no empty value: the walk
// knows neither its characters nor its length, so a binary operation on it,
// its len and cap, an index of it, an append of its bytes, a slice that
// changes it (migrationSliceSSA) and an outside reader of it each give an
// unread value. Only the field unchanged keeps its Migrations entry.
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

// ssaReadFrame is the frame of a function the reader reads: a root, which
// reads parameters from their callers, or the frame of the call, call, whose
// arguments and closure bindings it binds.
type ssaReadFrame struct {
	function *ssa.Function
	bindings map[ssa.Value]ssaOperand
	init     *types.Package
	call     *ssa.Call
}

type ssaOperand struct {
	value ssa.Value
	frame *ssaReadFrame
}

// ssaAlternative is one value the reader reads. Values that the reader reads
// together, as the operands of one expression, combine freely: no alternative
// ties a choice to another.
type ssaAlternative struct {
	data ssaData
	// caller is the call in the source where the walk lists the text of a
	// helper's parameter: the outermost call that gives it.
	caller ssa.CallInstruction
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
	relation     *tableRelation
	observed     map[ssa.Value]bool
	provedMemory map[ssaMemoryKey]ssaMemoryProof
	// returning holds each function whose returns the reader is reading.
	returning map[*ssa.Function]bool
}

func newSSAValueReader(program *sourceProgram) *ssaValueReader {
	return &ssaValueReader{
		program: program, roots: map[*ssa.Function]*ssaReadFrame{},
		frames: map[ssaFrameKey]*ssaReadFrame{}, open: map[ssaOperand]bool{},
		directives: map[*types.Var]string{}, observed: map[ssa.Value]bool{},
		provedMemory: map[ssaMemoryKey]ssaMemoryProof{}, returning: map[*ssa.Function]bool{},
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
	inner := &ssaReadFrame{function: function, bindings: map[ssa.Value]ssaOperand{}, init: frame.init, call: call}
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

// sourceConstantSSA is the data of value, a constant of the input. A string
// that holds a mark (reservedMarks), or that is not UTF-8, so that it can
// join another string into one, is unread: only the walk writes a mark, so
// the source cannot write a span that a reading would replace.
func sourceConstantSSA(value *ssa.Const) ssaData {
	if value.Value != nil && value.Value.Kind() == constant.String {
		if text := constant.StringVal(value.Value); !utf8.ValidString(text) || strings.ContainsAny(text, reservedMarks) {
			return unknownSSAData(value, "a string constant that holds U+E000, U+E001 or U+E002, which the walk reserves for its marks, or bytes that are not UTF-8")
		}
	}
	return ssaData{constant: value.Value, typ: value.Type(), origins: []ssa.Value{value}}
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

// spanned says whether data is a text that holds a span the walk marked
// (markSpan). Its characters there are a label, not the value's, so the
// reader reads such a text only through operations that copy it whole:
// concatenation, a conversion between string types, %s and %v formatting,
// strings.Join, strings.ToLower, strings.ToUpper and strings.TrimSpace, a
// store, a pass and the send. Any other operation on it gives an unread
// value (spanOperationSSA).
func (data ssaData) spanned() bool {
	text, known := data.string()
	return known && holdsSpan(text)
}

// spanOperationSSA is the reason an operation on a text that holds a span
// (spanned) gives an unread value.
func spanOperationSSA(operation string) string {
	return operation + " of a text that holds a part the walk could not read, whose characters the walk does not know"
}

// migrationOperationSSA is the reason an operation on a migration's SQL
// field gives an unread value: the walk reads that field as a Migrations
// entry, not as a text, so it knows neither its characters nor its length.
func migrationOperationSSA(operation string) string {
	return operation + " of migration SQL, not its unchanged SQL field"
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

// combineSSA is the alternative of a value that reads a and b: the text is
// listed at the first caller either names, and both passed arguments count.
func combineSSA(a, b ssaAlternative) ssaAlternative {
	out := a
	if out.caller == nil {
		out.caller = b.caller
	}
	out.passed = mergePassedSSA(a.passed, b.passed)
	return out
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
		// A value the call binds holds, as memory, what the caller's memory
		// holds when the call runs.
		return r.contents(bound.value, bound.frame, frame.call)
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
		return oneSSAData(sourceConstantSSA(value)), nil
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
			// The closure runs after it is made, so its captured memory
			// holds what it holds there or later.
			read, err := r.contents(closure.Bindings[index], r.root(closure.Parent()), closure)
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
			alternatives, err := r.load(value.X, frame, value)
			relabelUnreadSSA(alternatives, value)
			return alternatives, err
		}
		if value.Op == token.NOT || value.Op == token.SUB || value.Op == token.XOR {
			alternatives, err := r.read(value.X, frame)
			for i := range alternatives {
				alternatives[i].data = unarySSAData(value, alternatives[i].data, r.program.sizes)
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
		// The load of this memory is not known here, so the allocation
		// itself stands for it: no store precedes it, and the zero value is
		// among the memory's values.
		return r.allocation(value, frame, value)
	case *ssa.Global:
		return r.global(value, frame)
	case *ssa.Slice:
		return r.slice(value, frame)
	case *ssa.Index:
		return r.index(value.X, value.Index, frame, value)
	case *ssa.Field:
		alternatives, err := r.field(value.X, value.Field, frame, value)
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
			combined := combineSSA(a, b)
			combined.data = binarySSAData(value, a.data, b.data, r.program.sizes)
			out = append(out, combined)
		}
	}
	return boundedSSAAlternatives(out)
}

// binarySSAData is the data of the binary operation value of the operands a
// and b. A known number is kept only where it is Go's exact value:
// integerOperation and integerShift give an integer result only where its
// type holds it, and any operation on a floating-point or complex operand,
// whose results Go rounds, is unread. Comparisons keep their exact value.
func binarySSAData(value *ssa.BinOp, a, b ssaData, sizes types.Sizes) (out ssaData) {
	defer func() {
		out.origins = mergeSSAOrigins(a.origins, b.origins)
	}()
	if a.migration != "" || b.migration != "" {
		return unknownSSAData(value, migrationOperationSSA("a transformation"))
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
	if inexactType(value.X.Type()) || inexactType(value.Y.Type()) || inexactType(value.Type()) {
		return unknownSSAData(value, inexactReason)
	}
	switch value.Op {
	case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
		if a.spanned() || b.spanned() {
			return unknownSSAData(value, spanOperationSSA("a comparison"))
		}
		return constantSSAData(constant.MakeBool(constant.Compare(a.constant, value.Op, b.constant)), value.Type())
	case token.ADD, token.SUB, token.MUL, token.QUO, token.REM:
		if kind, integer := integerKindOf(value.Type(), sizes); integer {
			result, reason := integerOperation(value.Op, a.constant, b.constant, kind)
			if reason != "" {
				return unknownSSAData(value, reason)
			}
			return constantSSAData(result, value.Type())
		}
		if value.Op == token.ADD && a.constant.Kind() == constant.String && b.constant.Kind() == constant.String {
			return constantSSAData(constant.BinaryOp(a.constant, value.Op, b.constant), value.Type())
		}
	case token.SHL, token.SHR:
		if kind, integer := integerKindOf(value.Type(), sizes); integer {
			result, reason := integerShift(value.Op, a.constant, b.constant, kind)
			if reason != "" {
				return unknownSSAData(value, reason)
			}
			return constantSSAData(result, value.Type())
		}
	case token.LAND, token.LOR:
		return constantSSAData(constant.BinaryOp(a.constant, value.Op, b.constant), value.Type())
	}
	return unknownSSAData(value, "an operator outside the closed set")
}

// unarySSAData keeps a unary operation's exact constant, or an unread value
// with the operand's source uses where the operation cannot keep its number.
// An unread operand instead gives a newly labelled value with no source uses.
func unarySSAData(value *ssa.UnOp, data ssaData, sizes types.Sizes) ssaData {
	if data.constant == nil {
		return unknownSSAData(value, "an unread unary operand")
	}
	known, reason := unaryConstant(value.Op, data.constant, value.Type(), sizes)
	if reason != "" {
		out := unknownSSAData(value, reason)
		out.origins = data.origins
		return out
	}
	data.constant = known
	return data
}

// migrationSliceSSA is the data of value, a slice of data, a migration's SQL
// field, where the caller reads value's low bound as low, known where
// lowKnown, and as a known 0 where value has none. Only a slice with no high
// bound and a known low bound of 0 leaves the field unchanged, so only its
// result keeps the Migrations entry, with the slice's type. Any other slice
// can cut the field, whose characters and length the walk does not know, and
// gives an unread value (migrationOperationSSA).
func migrationSliceSSA(value *ssa.Slice, data ssaData, low int, lowKnown bool) ssaData {
	if value.High != nil || !lowKnown || low != 0 {
		return unknownSSAData(value, migrationOperationSSA("a slice"))
	}
	data.typ = value.Type()
	return data
}

const (
	inexactReason = "a floating-point or complex operation, whose rounded result the walk does not compute"
	unfitReason   = "an integer that its type cannot hold, where Go wraps it and the walk does not model the wrap"
)

// inexactType says whether typ is a floating-point or complex type. A
// constant of such a type can be an integer (go/ssa gives the zero of one
// the integer 0, and keeps an integer's value across a conversion to one),
// so the walk judges an operation by the types of its operands and result,
// never by the kind of a constant.
func inexactType(typ types.Type) bool {
	basic, ok := typ.Underlying().(*types.Basic)
	return ok && basic.Info()&(types.IsFloat|types.IsComplex) != 0
}

// integerKind is the width in bits and the sign of a predeclared integer
// type, which holds the integers from -2^(bits-1) through 2^(bits-1)-1, or
// from 0 through 2^bits-1 where unsigned.
type integerKind struct {
	bits   uint
	signed bool
}

// integerKindOf is the integer type that typ is, or has as its underlying
// type, sized as sizes sizes it: int, uint and uintptr are as wide as on the
// input's architecture. It is false for any other type, an untyped integer
// type among them.
func integerKindOf(typ types.Type, sizes types.Sizes) (integerKind, bool) {
	basic, ok := typ.Underlying().(*types.Basic)
	if !ok || basic.Info()&types.IsInteger == 0 || basic.Info()&types.IsUntyped != 0 {
		return integerKind{}, false
	}
	return integerKind{bits: uint(sizes.Sizeof(basic)) * 8, signed: basic.Info()&types.IsUnsigned == 0}, true
}

// holds says whether value is an integer constant that kind's type holds. It
// compares the constant as a 64-bit integer, so it computes no big number to
// answer: a constant that no int64 or uint64 holds, a negative one for an
// unsigned type among them, is outside every type's bounds.
func (kind integerKind) holds(value constant.Value) bool {
	if value.Kind() != constant.Int {
		return false
	}
	if kind.signed {
		integer, exact := constant.Int64Val(value)
		return exact && integer >= int64(math.MinInt64)>>(64-kind.bits) && integer <= int64(math.MaxInt64)>>(64-kind.bits)
	}
	integer, exact := constant.Uint64Val(value)
	return exact && integer <= uint64(math.MaxUint64)>>(64-kind.bits)
}

// integerOperation is the constant that op, one of +, -, *, / and %, gives
// the integer constants a and b of the type kind, as Go computes it: / and %
// truncate toward zero. It is nil, with the reason, where Go would wrap the
// result, which the walk does not model, or the operation panics.
func integerOperation(op token.Token, a, b constant.Value, kind integerKind) (constant.Value, string) {
	if a.Kind() != constant.Int || b.Kind() != constant.Int {
		return nil, "an integer operation on operands that are no integer constants"
	}
	var result constant.Value
	switch {
	case op != token.QUO && op != token.REM:
		result = constant.BinaryOp(a, op, b)
	case constant.Sign(b) == 0:
		return nil, "an integer division by zero, which panics"
	case op == token.REM:
		result = constant.BinaryOp(a, token.REM, b)
	case isMinusOne(b):
		// The quotient of the type's least value by -1 is a number the type
		// cannot hold, whatever integer division the host does.
		result = constant.UnaryOp(token.SUB, a, 0)
	default:
		result = constant.BinaryOp(a, token.QUO_ASSIGN, b)
	}
	if !kind.holds(result) {
		return nil, unfitReason
	}
	return result, ""
}

// isMinusOne says whether value, an integer constant, is -1.
func isMinusOne(value constant.Value) bool {
	integer, exact := constant.Int64Val(value)
	return exact && integer == -1
}

// integerShift is the constant that op, << or >>, gives the integer constant
// x of the type kind shifted by the integer constant count: >> is
// arithmetic. It is nil, with the reason, where Go would wrap the result of
// <<, which the walk does not model, or the count is negative, which
// panics. A left shift is decided from the bit length of x and the count
// before any shift is computed, so an enormous count builds no number.
func integerShift(op token.Token, x, count constant.Value, kind integerKind) (constant.Value, string) {
	if x.Kind() != constant.Int || count.Kind() != constant.Int {
		return nil, "a shift of operands that are no integer constants"
	}
	if constant.Sign(count) < 0 {
		return nil, "a shift by a negative count, which panics"
	}
	shift, exact := constant.Uint64Val(count)
	if !exact {
		shift = math.MaxUint64
	}
	var result constant.Value
	switch {
	case op == token.SHR:
		// A count of the type's width or more leaves 0, or -1 for a
		// negative x, as does a count of the width.
		result = constant.Shift(x, op, uint(min(shift, uint64(kind.bits))))
	case constant.Sign(x) == 0:
		return x, ""
	case shift > uint64(kind.bits) || uint64(constant.BitLen(x))+shift > uint64(kind.bits):
		return nil, unfitReason
	default:
		result = constant.Shift(x, op, uint(shift))
	}
	if !kind.holds(result) {
		return nil, unfitReason
	}
	return result, ""
}

// unaryConstant is the constant that the unary operation op, !, - or ^,
// gives operand, of the type typ, as Go computes it, or nil with the reason
// where the operand's type is no typed integer type, or - or ^ would wrap
// the result: -x of an unsigned x other than 0, or of the least integer of
// a signed type. ^ of an unsigned x is taken within the type's width.
func unaryConstant(op token.Token, operand constant.Value, typ types.Type, sizes types.Sizes) (constant.Value, string) {
	if op == token.NOT {
		return constant.UnaryOp(op, operand, 0), ""
	}
	kind, integer := integerKindOf(typ, sizes)
	if !integer || operand.Kind() != constant.Int {
		return nil, "a unary operation outside the typed integers"
	}
	var precision uint
	if op == token.XOR && !kind.signed {
		precision = kind.bits
	}
	result := constant.UnaryOp(op, operand, precision)
	if !kind.holds(result) {
		return nil, unfitReason
	}
	return result, ""
}

// boundedSSAAlternatives refuses more than maxCombinations alternatives of
// one sending call. Over the limit, alternatives that read the same value at
// the same caller are one: free choices can reach one text by several paths.
func boundedSSAAlternatives(alternatives []ssaAlternative) ([]ssaAlternative, error) {
	if len(alternatives) <= maxCombinations {
		return alternatives, nil
	}
	alternatives = distinctSSAAlternatives(alternatives)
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

// distinctSSAAlternatives keeps one alternative of each value and caller,
// with the arguments and source uses of every alternative it stands for.
func distinctSSAAlternatives(alternatives []ssaAlternative) []ssaAlternative {
	type identity struct {
		caller ssa.CallInstruction
		value  string
	}
	at := map[identity]int{}
	var out []ssaAlternative
	for _, alternative := range alternatives {
		var value strings.Builder
		alternative.data.writeIdentity(&value)
		key := identity{alternative.caller, value.String()}
		if i, seen := at[key]; seen {
			out[i].passed = mergePassedSSA(out[i].passed, alternative.passed)
			out[i].data = out[i].data.withOrigins(dataOriginsSSA(alternative.data))
			continue
		}
		at[key] = len(out)
		out = append(out, alternative)
	}
	return out
}

// writeIdentity writes what distinguishes data from another value, every
// field but its source uses.
func (data ssaData) writeIdentity(out *strings.Builder) {
	if data.constant != nil {
		fmt.Fprintf(out, "%d:%s", data.constant.Kind(), data.constant.ExactString())
	}
	if data.typ != nil {
		out.WriteString("|" + types.TypeString(data.typ, nil))
	}
	fmt.Fprintf(out, "|%q|%q|%q|%d[", data.label, data.reason, data.migration, len(data.elements))
	for _, element := range data.elements {
		element.writeIdentity(out)
		out.WriteString(",")
	}
	fmt.Fprintf(out, "]%d[", len(data.keys))
	for _, key := range data.keys {
		key.writeIdentity(out)
		out.WriteString(",")
	}
	out.WriteString("]")
}

// withOrigins is data whose source uses include origins.
func (data ssaData) withOrigins(origins []ssa.Value) ssaData {
	data.origins = mergeSSAOrigins(data.origins, origins)
	return data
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
		// An unexported struct receiver's method reached through an exported interface: outside
		// code can call the method but cannot construct the struct (its fields are unexported and
		// only the input's constructors write them). The interface invocations are a sound caller
		// set for reading the struct's fields.
		if unexportedStructReceiver(parameter.Parent()) {
			callers = r.program.flow.invokes[parameter.Parent()]
			if len(callers) == 0 {
				return oneSSAData(unknownSSAData(parameter, reason)), nil
			}
		} else {
			return oneSSAData(unknownSSAData(parameter, reason)), nil
		}
	}
	index := slices.Index(parameter.Parent().Params, parameter)
	var out []ssaAlternative
	for _, caller := range callers {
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
		for _, chosen := range alternatives {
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

// phi reads each of its edges: any of them can give the value, whatever
// branch leads to the phi's block.
func (r *ssaValueReader) phi(phi *ssa.Phi, frame *ssaReadFrame) ([]ssaAlternative, error) {
	var out []ssaAlternative
	for _, edge := range phi.Edges {
		alternatives, err := r.read(edge, frame)
		if err != nil {
			return nil, err
		}
		out = append(out, alternatives...)
	}
	return boundedSSAAlternatives(out)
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
	if r.returning[function] {
		// The reader takes every return, so a recursive call has no end it
		// can read; finite execution runs the call to the end its arguments
		// select.
		return nil, fmt.Errorf("%w: a recursive call of %s", needSSAExecution, function)
	}
	r.returning[function] = true
	defer delete(r.returning, function)
	// The call gives each value any of its function's returns can give.
	for _, block := range function.Blocks {
		for _, instruction := range block.Instrs {
			returned, ok := instruction.(*ssa.Return)
			if !ok || index >= len(returned.Results) {
				continue
			}
			alternatives, err := r.read(returned.Results[index], inner)
			if err != nil {
				return nil, err
			}
			out = append(out, alternatives...)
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

// outsideReaders are the calls outside the input whose results the reader and
// finite execution both compute from the values of their arguments, by
// computeOutsideSSA. Any other call outside the input gives an unread result.
var outsideReaders = map[string]bool{
	"strconv.Itoa": true, "strconv.FormatInt": true, "strings.Join": true, "strings.ReplaceAll": true,
	"strings.ToLower": true, "strings.ToUpper": true, "strings.TrimSpace": true, "fmt.Sprintf": true,
}

// outsideCall reads a call outside the input as one result for each
// combination of its arguments' values, so it gives a value wherever each
// argument has one. An argument the walk refuses, such as a package variable
// a directive or the linker can set, refuses the call.
func (r *ssaValueReader) outsideCall(call *ssa.Call, function *ssa.Function, frame *ssaReadFrame) ([]ssaAlternative, error) {
	name := functionKeySSA(function)
	if !outsideReaders[name] {
		return oneSSAData(unknownSSAData(call, "a call outside the input and outside the closed list: "+name)), nil
	}
	combinations := []ssaAlternative{{}}
	for _, argument := range call.Call.Args {
		read, err := r.read(argument, frame)
		if err != nil {
			return nil, err
		}
		var next []ssaAlternative
		for _, before := range combinations {
			for _, after := range read {
				combined := combineSSA(before, after)
				combined.data = ssaData{elements: append(slices.Clone(before.data.elements), after.data)}
				next = append(next, combined)
			}
		}
		if combinations, err = boundedSSAAlternatives(next); err != nil {
			return nil, err
		}
	}
	for i := range combinations {
		combinations[i].data = computeOutsideSSA(name, combinations[i].data.elements, call.Type())
	}
	return distinctSSAAlternatives(combinations), nil
}

// computeOutsideSSA is the result of the outside reader name for the values
// args, or an unread value of type typ that says why the walk cannot compute
// it.
func computeOutsideSSA(name string, args []ssaData, typ types.Type) (out ssaData) {
	defer func() {
		for _, argument := range args {
			out.origins = mergeSSAOrigins(out.origins, dataOriginsSSA(argument))
		}
	}()
	unread := func(reason string) ssaData { return ssaData{typ: typ, label: name + "()", reason: reason} }
	switch name {
	case "strconv.Itoa", "strconv.FormatInt":
		// The digits of an integer in a base of 2 through 10, and its sign,
		// cannot spell a table, so the text keeps a span for them, one whose
		// value can start with '-'.
		if name == "strconv.FormatInt" {
			if base, known := args[1].integer(); !known || base < 2 || base > 10 {
				return unread("FormatInt with an unread base or a base outside 2 through 10")
			}
		}
		return stringSSAData(markSpan(name+"()", true))
	}
	// A migration's SQL field holds no constant and no reason, so the
	// reason it is unread is its own.
	unreadArgument := func(argument ssaData) ssaData {
		if argument.migration != "" {
			return unread(migrationOperationSSA(name))
		}
		return unread(argument.reason)
	}
	texts := make([]string, len(args))
	for i, argument := range args {
		if name == "strings.Join" && i == 0 || name == "fmt.Sprintf" && i == 1 {
			continue
		}
		text, known := argument.string()
		if !known {
			return unreadArgument(argument)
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
				return unreadArgument(element)
			}
			parts[i] = text
		}
		return stringSSAData(strings.Join(parts, texts[1]))
	case "strings.ReplaceAll":
		if slices.ContainsFunc(texts, holdsSpan) {
			return unread(spanOperationSSA("strings.ReplaceAll"))
		}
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
// placeholder stands for an unread integer or boolean, or for a text that
// holds a span (holdsSpan), which fmt copies whole, under a plain directive.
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
// its placeholder without fmt naming a type the host value does not have. A
// format that holds a span (holdsSpan) gives no text: fmt would read the
// span's label as format text.
func formatSSA(format string, args []ssaData) (string, string) {
	if holdsSpan(format) {
		return "", spanOperationSSA("a format")
	}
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
		if strings.ContainsAny(data.label, reservedMarks) {
			return formatArgumentSSA{reason: "a formatted value the walk does not read, whose label holds U+E000, U+E001 or U+E002, which the walk reserves for its marks"}
		}
		if data.label == "" || strings.ContainsAny(data.label, "{}") {
			return refuse("a formatted value the walk does not read and cannot name")
		}
		signed := basic.Info()&types.IsInteger != 0 && basic.Info()&types.IsUnsigned == 0
		return formatArgumentSSA{verbs: plain, placeholder: markSpan(data.label, signed)}
	}
	if text, known := data.string(); known && holdsSpan(text) {
		return formatArgumentSSA{verbs: "sv", placeholder: text}
	}
	if mark, known := data.integer(); known && mark >= 0 && mark <= utf8.MaxRune && strings.ContainsRune(reservedMarks, rune(mark)) {
		return refuse("a formatted integer that %c would write as U+E000, U+E001 or U+E002, which the walk reserves for its marks")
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
			if data.migration != "" {
				*data = unknownSSAData(call, migrationOperationSSA(name))
			} else if data.spanned() {
				*data = unknownSSAData(call, spanOperationSSA(name))
			} else if text, known := data.string(); known {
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
				combined := combineSSA(before, after)
				if before.data.reason != "" {
					combined.data = unknownSSAData(call, before.data.reason)
				} else if after.data.reason != "" {
					combined.data = unknownSSAData(call, after.data.reason)
				} else if after.data.migration != "" {
					// append(b, migration.SQL...) spreads the field's bytes.
					combined.data = unknownSSAData(call, migrationOperationSSA(name))
				} else {
					combined.data = ssaData{typ: call.Type(), elements: append(slices.Clone(before.data.elements), after.data.elements...)}
				}
				out = append(out, combined)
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

// load reads the memory at address as the load at at reads it.
func (r *ssaValueReader) load(address ssa.Value, frame *ssaReadFrame, at ssa.Instruction) ([]ssaAlternative, error) {
	if bound, ok := frame.bindings[address]; ok {
		return r.load(bound.value, bound.frame, frame.call)
	}
	switch address := address.(type) {
	case *ssa.Global:
		return r.global(address, frame)
	case *ssa.Alloc:
		return r.allocation(address, frame, at)
	case *ssa.IndexAddr:
		return r.index(address.X, address.Index, frame, at)
	case *ssa.FieldAddr:
		return r.field(address.X, address.Field, frame, at)
	case *ssa.FreeVar:
		index := slices.Index(address.Parent().FreeVars, address)
		var out []ssaAlternative
		for _, closure := range r.program.flow.closures[address.Parent()] {
			values, err := r.load(closure.Bindings[index], r.root(closure.Parent()), closure)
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
		// Every store of its initializer has run before any other code reads
		// it; the initialization proof orders a read during initialization.
		return r.memoryCell(typ, []ssa.Value{global}, r.root(global.Pkg.Func("init")), global.Pkg.Func("init"), nil)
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

// allocation reads a local allocation's memory as the load at at reads it.
func (r *ssaValueReader) allocation(allocation *ssa.Alloc, frame *ssaReadFrame, at ssa.Instruction) ([]ssaAlternative, error) {
	typ := allocation.Type().Underlying().(*types.Pointer).Elem()
	if collectionTypeSSA(typ) {
		if err := r.checkLocalMemory(allocation, frame.init, false); err != nil {
			return nil, err
		}
	}
	return r.memoryCell(typ, []ssa.Value{allocation}, frame, nil, at)
}

// contents reads value, and where value is a local allocation, the memory it
// holds as a load at at reads it.
func (r *ssaValueReader) contents(value ssa.Value, frame *ssaReadFrame, at ssa.Instruction) ([]ssaAlternative, error) {
	if allocation, ok := value.(*ssa.Alloc); ok {
		return r.allocation(allocation, frame, at)
	}
	return r.read(value, frame)
}

// ssaMemoryNode is one location of a variable, the variable or a field or
// element of it, with the stores the input makes to it and, as children, its
// fields and elements that the input addresses. unread is set where a use of
// the location's address can write it other than by such a store.
type ssaMemoryNode struct {
	stores   []*ssa.Store
	children map[int]*ssaMemoryNode
	unread   *ssaData
}

// memoryCell reads the variable of type typ at addresses as a load at at
// reads it: each value a store gives a location of the variable, and the zero
// value where no store to that location or one enclosing it precedes at on
// every path of at's function, since the load can then run before any store.
// A package variable's initializer is the function whose stores count; it
// ends before any other code reads the variable, so each of its stores
// precedes the load.
func (r *ssaValueReader) memoryCell(typ types.Type, addresses []ssa.Value, frame *ssaReadFrame, initializer *ssa.Function, at ssa.Instruction) ([]ssaAlternative, error) {
	base := zeroSSAData(typ)
	if base.reason != "" {
		return oneSSAData(base), nil
	}
	node, err := r.memoryNode(base, addresses, frame, initializer)
	if err != nil {
		return nil, err
	}
	return r.memoryValues(node, base, oneSSAData(base), false, frame, initializer, at)
}

// memoryNode lists the stores to the location at addresses, whose zero value
// is base, and to its addressed fields and elements.
func (r *ssaValueReader) memoryNode(base ssaData, addresses []ssa.Value, frame *ssaReadFrame, initializer *ssa.Function) (*ssaMemoryNode, error) {
	node := &ssaMemoryNode{}
	unread := func(address ssa.Value, reason string) (*ssaMemoryNode, error) {
		data := unknownSSAData(address, reason)
		return &ssaMemoryNode{unread: &data}, nil
	}
	children := map[int][]ssa.Value{}
	for _, address := range addresses {
		for _, reference := range r.program.references(address) {
			if initializer != nil && reference.Parent() != initializer {
				continue
			}
			switch reference := reference.(type) {
			case *ssa.Store:
				if reference.Addr != address {
					return unread(address, "a local allocation whose address is stored elsewhere at "+r.program.at(reference))
				}
				node.stores = append(node.stores, reference)
			case *ssa.IndexAddr:
				index, ok := reference.Index.(*ssa.Const)
				if !ok || index.Value == nil {
					return nil, fmt.Errorf("%w: non-constant element address %s in %s", needSSAExecution, reference, frame.function)
				}
				integer, known := constant.Int64Val(index.Value)
				if !known || integer < 0 || integer >= int64(len(base.elements)) {
					return nil, fmt.Errorf("%w: unread element index %s in %s", needSSAExecution, reference, frame.function)
				}
				children[int(integer)] = append(children[int(integer)], reference)
			case *ssa.FieldAddr:
				children[reference.Field] = append(children[reference.Field], reference)
			case *ssa.DebugRef:
				if unary, ok := reference.Expr.(*ast.UnaryExpr); ok && unary.Op == token.AND {
					if _, literal := unary.X.(*ast.CompositeLit); !literal {
						return unread(address, "a local whose address is taken at "+r.program.at(reference)+", which can write it")
					}
				}
			case *ssa.UnOp, *ssa.Slice:
			case *ssa.MakeClosure:
				for i, binding := range reference.Bindings {
					if binding == address && !r.readOnlyAddress(reference.Fn.(*ssa.Function).FreeVars[i], map[ssa.Value]bool{}) {
						return nil, fmt.Errorf("%w: a closure writes captured %s in %s", needSSAExecution, address, frame.function)
					}
				}
			default:
				return unread(address, "a local allocation whose address escapes at "+r.program.at(reference)+", which can write it")
			}
		}
	}
	for index, childAddresses := range children {
		child, err := r.memoryNode(base.elements[index], childAddresses, frame, initializer)
		if err != nil {
			return nil, err
		}
		if node.children == nil {
			node.children = map[int]*ssaMemoryNode{}
		}
		node.children[index] = child
	}
	return node, nil
}

// memoryValues are the values a load at at reads from node, a location whose
// zero value is base and whose value before its own stores is one of
// inherited: its zero value, or what a store to an enclosing location gives.
// Where an enclosing location has a store, that store can run after this
// location's, so its value stays among them.
func (r *ssaValueReader) memoryValues(node *ssaMemoryNode, base ssaData, inherited []ssaAlternative, enclosingStores bool, frame *ssaReadFrame, initializer *ssa.Function, at ssa.Instruction) ([]ssaAlternative, error) {
	if node.unread != nil {
		return oneSSAData(*node.unread), nil
	}
	var out []ssaAlternative
	covered := false
	for _, store := range node.stores {
		values, err := r.read(store.Val, frame)
		if err != nil {
			return nil, err
		}
		out = append(out, values...)
		covered = covered || initializer != nil || at != nil && store.Parent() == at.Parent() && precedesSSA(store, at)
	}
	if !covered || enclosingStores {
		out = append(out, inherited...)
	}
	stored := enclosingStores || len(node.stores) > 0
	for _, index := range slices.Sorted(maps.Keys(node.children)) {
		var next []ssaAlternative
		for _, whole := range out {
			whole.data = shapedSSAData(whole.data, base)
			part := whole
			part.data = whole.data.elements[index]
			parts, err := r.memoryValues(node.children[index], base.elements[index], []ssaAlternative{part}, stored, frame, initializer, at)
			if err != nil {
				return nil, err
			}
			for _, value := range parts {
				spliced := combineSSA(whole, value)
				spliced.data.elements = slices.Clone(whole.data.elements)
				spliced.data.elements[index] = value.data
				next = append(next, spliced)
			}
		}
		var err error
		if out, err = boundedSSAAlternatives(next); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// shapedSSAData is data as an aggregate of the shape of base, its zero value:
// a value with no parts and no reason is that zero value, and an unread
// value is unread in each part.
func shapedSSAData(data, base ssaData) ssaData {
	if len(data.elements) == len(base.elements) {
		return data
	}
	if data.reason == "" && data.constant == nil && len(data.elements) == 0 {
		return base.withOrigins(data.origins)
	}
	out := base
	out.elements = make([]ssaData, len(base.elements))
	for i, field := range base.elements {
		out.elements[i] = ssaData{typ: field.typ, label: data.label, reason: data.reason}
	}
	return out
}

// field reads a field of value, a load at at reading it where value is a
// local allocation.
func (r *ssaValueReader) field(value ssa.Value, field int, frame *ssaReadFrame, at ssa.Instruction) ([]ssaAlternative, error) {
	// A parameter of a function that cannot be called receives no value. For a private field
	// whose writes are indexed and whose address does not escape, that also proves this field
	// read has no values. Keep refusing untracked, exported or escaping fields.
	if parameter := spilledParameter(value); parameter != nil && parameter.Parent() == frame.function &&
		frame.bindings[parameter].value == nil && r.program.emptyCallerSetProved(parameter.Parent()) {
		receiver := parameter.Parent().Signature.Recv()
		key, member := r.program.fieldKeyOf(value.Type(), field)
		if (receiver == nil || parameter.Parent().Params[0] != parameter) &&
			member != nil && member.Pkg() != nil && r.program.flow.input[member.Pkg()] &&
			!member.Exported() && !member.Embedded() && r.program.flow.fieldIssue[key] == "" &&
			len(r.program.flow.fields[key]) != 0 {
			return nil, nil
		}
	}
	// A struct parameter whose callers include interface dispatch: follow each caller's
	// argument and read its field directly, as incomingParameter does for string parameters.
	if parameter, ok := value.(*ssa.Parameter); ok && frame.bindings[parameter].value == nil {
		if _, isStruct := parameter.Type().Underlying().(*types.Struct); isStruct {
			key, member := r.program.fieldKeyOf(parameter.Type(), field)
			if member != nil && member.Pkg() != nil && r.program.flow.input[member.Pkg()] &&
				!member.Exported() && !member.Embedded() && r.program.flow.fieldIssue[key] == "" {
				return r.parameterField(parameter, field, frame)
			}
		}
	}
	if spilled := spilledParameter(value); spilled != nil && spilled != value {
		if _, isStruct := spilled.Type().Underlying().(*types.Struct); isStruct {
			key, member := r.program.fieldKeyOf(spilled.Type(), field)
			if member != nil && member.Pkg() != nil && r.program.flow.input[member.Pkg()] &&
				!member.Exported() && !member.Embedded() && r.program.flow.fieldIssue[key] == "" {
				return r.parameterField(spilled, field, frame)
			}
		}
	}
	alternatives, err := r.contents(value, frame, at)
	for i := range alternatives {
		if field >= len(alternatives[i].data.elements) {
			alternatives[i].data = unknownSSAData(value, "a field of an unread aggregate")
		} else {
			alternatives[i].data = alternatives[i].data.elements[field]
		}
	}
	return alternatives, err
}

// parameterField reads field of parameter through each of parameter's callers: it reads the
// caller's argument as a struct value and extracts the field. This handles struct parameters
// reached through interface dispatch, where the parameter's whole-value read gives an unread
// aggregate.
func (r *ssaValueReader) parameterField(parameter *ssa.Parameter, field int, frame *ssaReadFrame) ([]ssaAlternative, error) {
	callers, reason := r.program.staticCallers(parameter.Parent())
	if reason == noStaticCallers && r.program.emptyCallerSetProved(parameter.Parent()) {
		receiver := parameter.Parent().Signature.Recv()
		if receiver == nil || parameter.Parent().Params[0] != parameter {
			return nil, nil
		}
	}
	// When staticCallers refuses because outside code can call the method (through an exported
	// interface), but the struct type is unexported and all its text-carrying fields are
	// unexported, outside code cannot construct a value with different text: it has no access
	// to the fields. In that case the interface invocations are a complete caller set for the
	// field read, because only constructors inside the input write the field (the
	// "only constructors write Statement.sql" test holds this). Fall back to invokes.
	if reason != "" {
		if !unexportedStructReceiver(parameter.Parent()) {
			return oneSSAData(unknownSSAData(parameter, reason)), nil
		}
		callers = r.program.flow.invokes[parameter.Parent()]
		if len(callers) == 0 {
			return oneSSAData(unknownSSAData(parameter, reason)), nil
		}
	}
	index := slices.Index(parameter.Parent().Params, parameter)
	var out []ssaAlternative
	for _, caller := range callers {
		argument := sourceCallArgument(caller, parameter.Parent(), index)
		incoming := r.root(caller.Parent())
		alternatives, err := r.read(argument, incoming)
		if err != nil {
			var refusal *ssaCallerRefusal
			if caller.Pos().IsValid() && caller.Parent().Syntax() != nil && !errors.As(err, &refusal) {
				err = &ssaCallerRefusal{call: caller, err: err}
			}
			return nil, err
		}
		for _, chosen := range alternatives {
			chosen.data = shapedSSAData(chosen.data, zeroSSAData(parameter.Type()))
			if field < len(chosen.data.elements) {
				chosen.data = chosen.data.elements[field]
			} else {
				chosen.data = unknownSSAData(parameter, "a field of an unread aggregate")
			}
			if chosen.caller == nil && caller.Pos().IsValid() && caller.Parent().Syntax() != nil {
				chosen.caller = caller
			}
			out = append(out, chosen)
		}
	}
	return boundedSSAAlternatives(out)
}

// spilledParameter recognizes a parameter copied unchanged into a local aggregate. Any other
// use or write leaves the aggregate to the ordinary memory proof.
func spilledParameter(value ssa.Value) *ssa.Parameter {
	if parameter, ok := value.(*ssa.Parameter); ok {
		return parameter
	}
	local, ok := value.(*ssa.Alloc)
	if !ok || local.Heap || local.Referrers() == nil {
		return nil
	}
	var parameter *ssa.Parameter
	for _, use := range *local.Referrers() {
		switch use := use.(type) {
		case *ssa.Store:
			incoming, ok := use.Val.(*ssa.Parameter)
			if !ok || use.Addr != local || parameter != nil {
				return nil
			}
			parameter = incoming
		case *ssa.FieldAddr:
			if use.Referrers() == nil {
				return nil
			}
			for _, fieldUse := range *use.Referrers() {
				switch fieldUse := fieldUse.(type) {
				case *ssa.UnOp:
					if fieldUse.Op != token.MUL {
						return nil
					}
				case *ssa.DebugRef:
				default:
					return nil
				}
			}
		case *ssa.DebugRef:
		default:
			return nil
		}
	}
	return parameter
}

// unexportedStructReceiver reports whether fn is a method on an unexported struct type.
func unexportedStructReceiver(fn *ssa.Function) bool {
	sig := fn.Signature
	if sig.Recv() == nil {
		return false
	}
	typ := sig.Recv().Type()
	if ptr, ok := typ.(*types.Pointer); ok {
		typ = ptr.Elem()
	}
	named, ok := types.Unalias(typ).(*types.Named)
	if !ok || named.Obj().Exported() {
		return false
	}
	_, isStruct := named.Underlying().(*types.Struct)
	return isStruct
}

// index reads the element of value that at selects, a load at load reading
// it where value is a local allocation. Each index value selects its
// element, out of range none, since the access panics; an unread index
// selects every element. A byte of a string is unread.
func (r *ssaValueReader) index(value, at ssa.Value, frame *ssaReadFrame, load ssa.Instruction) ([]ssaAlternative, error) {
	sequences, err := r.contents(value, frame, load)
	if err != nil {
		return nil, err
	}
	indexes, indexError := r.read(at, frame)
	every := indexError != nil || len(indexes) == 0
	selected := map[int64]bool{}
	for _, index := range indexes {
		if integer, known := index.data.integer(); known {
			selected[integer] = true
		} else {
			every = true
		}
	}
	var out []ssaAlternative
	for _, sequence := range sequences {
		if sequence.data.reason != "" {
			out = append(out, sequence)
			continue
		}
		if _, isText := sequence.data.string(); isText || sequence.data.migration != "" {
			chosen := sequence
			chosen.data = ssaData{typ: types.Typ[types.Byte], reason: "an index of a string, whose bytes the reader does not read"}
			out = append(out, chosen)
			continue
		}
		for i, element := range sequence.data.elements {
			if every || selected[int64(i)] {
				chosen := sequence
				chosen.data = element
				out = append(out, chosen)
			}
		}
	}
	return boundedSSAAlternatives(out)
}

// slice reads the part of a sequence or a string that value cuts. A
// sequence's elements are taken by the bounds; a string's bytes are, a nil
// low bound being 0 and a nil high bound the string's length, as Go cuts it.
// A bound that is unread or outside the string gives an unread value, and so
// does a string that holds a span (spanned), whose characters are a label's,
// and a cut that is not UTF-8: it splits a character, and bytes of two such
// cuts could join into U+E000, U+E001 or U+E002, which only the walk writes.
func (r *ssaValueReader) slice(value *ssa.Slice, frame *ssaReadFrame) ([]ssaAlternative, error) {
	sequences, err := r.contents(value.X, frame, value)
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
		if data.spanned() {
			*data = unknownSSAData(value, spanOperationSSA("a slice"))
			continue
		}
		low, lowKnown := bound(value.Low, 0)
		if data.migration != "" {
			*data = migrationSliceSSA(value, *data, low, lowKnown)
			continue
		}
		text, isText := data.string()
		var length int
		if isText {
			length = len(text)
		} else {
			length = len(data.elements)
		}
		high, highKnown := bound(value.High, length)
		if !lowKnown || !highKnown || low < 0 || high < low || high > length {
			*data = unknownSSAData(value, "a slice with unread bounds, or bounds outside it")
			continue
		}
		if isText {
			if !utf8.ValidString(text[low:high]) {
				*data = unknownSSAData(value, "a slice of a string that splits a character, so its bytes are not UTF-8 and could join another's into a mark")
				continue
			}
			data.constant = constant.MakeString(text[low:high])
		} else {
			data.elements = data.elements[low:high]
		}
		data.typ = value.Type()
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
		if use := p.writingReference(address, reference, seen); use != nil {
			return use
		}
	}
	return nil
}

// writingReference is reference, a use of the memory at address, or a use
// under it, where that use can write the memory (writingUse), or nil where
// reference only reads it.
func (p *sourceProgram) writingReference(address ssa.Value, reference ssa.Instruction, seen map[ssa.Value]bool) ssa.Instruction {
	switch reference := reference.(type) {
	case *ssa.UnOp:
		if reference.Op == token.MUL {
			return nil
		}
	case *ssa.DebugRef:
		return nil
	case *ssa.FieldAddr, *ssa.IndexAddr:
		return p.writingUse(reference.(ssa.Value), seen)
	case *ssa.MakeClosure:
		for i, binding := range reference.Bindings {
			if binding != address {
				continue
			}
			if use := p.writingUse(reference.Fn.(*ssa.Function).FreeVars[i], seen); use != nil {
				return use
			}
		}
		return nil
	}
	return reference
}

// storedOnce is the value of the one store to the memory of allocation where
// every other use of that memory only reads it (writingUse), or nil where it
// has no such store or another use can write it.
func (p *sourceProgram) storedOnce(allocation *ssa.Alloc) ssa.Value {
	var stored ssa.Value
	seen := map[ssa.Value]bool{allocation: true}
	for _, reference := range p.references(allocation) {
		if store, ok := reference.(*ssa.Store); ok && store.Addr == allocation && stored == nil {
			stored = store.Val
			continue
		}
		if p.writingReference(allocation, reference, seen) != nil {
			return nil
		}
	}
	return stored
}

// observeText marks value, which the reader read as alternatives, where a
// text of them names the table as a relation (tableRelation.namesRelation),
// for the unread-use audit of unconsumed calls' arguments.
func (r *ssaValueReader) observeText(value ssa.Value, alternatives []ssaAlternative) {
	if r.relation == nil || r.observed[value] {
		return
	}
	for _, alternative := range alternatives {
		if text, known := alternative.data.string(); known && r.relation.namesRelation(text) {
			r.observed[value] = true
			return
		}
	}
}
