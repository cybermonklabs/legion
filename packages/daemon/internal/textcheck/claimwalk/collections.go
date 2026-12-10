package claimwalk

import (
	"fmt"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

// A collection proof follows every value that may hold the memory of its
// roots. In local mode the root is one allocation, MakeSlice, MakeMap or append
// result; in package mode it is a package variable and the allocations its
// initializer stores in it. The proof follows index and range reads, len and
// cap, slicing, phis, conversions, appends, and parameter and return edges of
// statically called input functions. Every other use is an effect, retained by
// its instruction so the initialization-order predicate can use the package
// and function that make it.
type ssaCollectionProof struct {
	reader        *ssaValueReader
	global        *ssa.Global
	root          ssa.Value
	initializer   *ssa.Function
	seen          map[ssa.Value]bool
	effects       []ssa.Instruction
	reasons       map[ssa.Instruction]string
	initialWrites map[string]int
	// appends are the append calls on followed values. Each result is a new
	// root that may share the backing array of its base.
	appends []*ssa.Call
	// crosses records a followed parameter or return edge.
	crosses bool
	// written are writes in the root's function that are not part of the
	// root's construction. Finite execution runs them in order; the static
	// memory reading reads only construction.
	written []ssa.Instruction
	// stores are the stores on the root's own addresses, and handouts the
	// other uses of those addresses; together they say which stores construct.
	stores   []ssaMemoryAccess
	handouts []ssaMemoryAccess
}

type ssaMemoryAccess struct {
	instruction ssa.Instruction
	path        []string
}

// A proved root is cached once for every reading context, or, when only the
// initialization-order tolerance of a package proof admits it, for reads in
// the initializer of the package that declares it.
type ssaMemoryKey struct {
	root ssa.Value
	init *types.Package
}

type ssaMemoryProof struct {
	refusal error
	written bool
}

func (r *ssaValueReader) newCollectionProof(initializer *ssa.Function, global *ssa.Global) *ssaCollectionProof {
	return &ssaCollectionProof{
		reader: r, global: global, initializer: initializer, seen: map[ssa.Value]bool{},
		reasons: map[ssa.Instruction]string{}, initialWrites: map[string]int{},
	}
}

// checkLocalMemory proves the memory root creates. executing says that finite
// execution runs root's function, so the function's own writes after
// construction are read in order; the static reading needs that execution.
func (r *ssaValueReader) checkLocalMemory(root ssa.Value, init *types.Package, executing bool) error {
	proved, known := r.provedMemory[ssaMemoryKey{root, init}]
	if !known && init != nil {
		proved, known = r.provedMemory[ssaMemoryKey{root, nil}]
	}
	if !known {
		proved = r.proveLocalMemory(root)
		r.provedMemory[ssaMemoryKey{root, nil}] = proved
	}
	if proved.refusal != nil {
		return proved.refusal
	}
	if proved.written && !executing {
		return fmt.Errorf("%w: local collection memory %s is written after its construction", needSSAExecution, root)
	}
	return nil
}

func (r *ssaValueReader) proveLocalMemory(root ssa.Value) ssaMemoryProof {
	proof := r.newCollectionProof(root.Parent(), nil)
	proof.root = root
	switch root := root.(type) {
	case *ssa.Alloc:
		proof.address(root, []string{allocationKeySSA(root)}, true)
	case *ssa.Call:
		proof.appended(root)
	default:
		proof.value(root)
	}
	proof.finish()
	if len(proof.effects) == 0 {
		return ssaMemoryProof{written: len(proof.written) > 0}
	}
	effect := proof.effects[0]
	at := r.program.program.Fset.Position(proof.position(effect))
	return ssaMemoryProof{refusal: memoryRefusalSSA("local collection memory %s %s at %s:%d", root, proof.reasons[effect], at.Filename, at.Line)}
}

func (r *ssaValueReader) checkCollection(global *ssa.Global, frame *ssaReadFrame) error {
	proof := r.newCollectionProof(global.Pkg.Func("init"), global)
	proof.address(global, []string{global.String()}, true)
	open := map[ssa.Value]bool{}
	for _, reference := range r.program.references(global) {
		if store, ok := reference.(*ssa.Store); ok && store.Addr == global && store.Parent() == proof.initializer {
			proof.backing(store.Val, open)
			proof.value(store.Val)
		}
	}
	proof.finish()
	for _, count := range proof.initialWrites {
		if count > 1 {
			return memoryRefusalSSA("a package collection whose initializer writes the same memory more than once: %s", global)
		}
	}
	if len(proof.effects) == 0 {
		r.rememberPackageMemory(proof, nil)
		return nil
	}
	effect := proof.effects[0]
	reason := proof.reasons[effect]
	if frame.init != nil {
		var order string
		effect, order = r.initializationReadRefusal(frame.init, global.Pkg.Pkg, proof.effects)
		if effect == nil {
			// memoryCell reads the stored value in the declaring package's
			// initializer frame, right after this proof admits it.
			r.rememberPackageMemory(proof, global.Pkg.Pkg)
			return nil
		}
		reason = proof.reasons[effect] + "; " + order
	}
	at := r.program.program.Fset.Position(proof.position(effect))
	return memoryRefusalSSA("a package collection with a write or escaping alias in %s at %s:%d: %s %s", effect.Parent(), at.Filename, at.Line, global, reason)
}

// ssaMemoryRefusal is a collection proof's refusal. The memory it names is
// unread: a text that reads it refuses at its send, and a condition that reads
// it is an unknown condition.
type ssaMemoryRefusal struct{ message string }

func (refusal *ssaMemoryRefusal) Error() string { return refusal.message }

func memoryRefusalSSA(format string, args ...any) error {
	return &ssaMemoryRefusal{fmt.Sprintf(format, args...)}
}

func (r *ssaValueReader) rememberPackageMemory(proof *ssaCollectionProof, init *types.Package) {
	for value := range proof.seen {
		if memoryRootSSA(value) {
			r.provedMemory[ssaMemoryKey{value, init}] = ssaMemoryProof{}
		}
	}
}

func memoryRootSSA(value ssa.Value) bool {
	switch value := value.(type) {
	case *ssa.Alloc, *ssa.MakeSlice, *ssa.MakeMap:
		return true
	case *ssa.Call:
		return appendCallSSA(value)
	}
	return false
}

func appendCallSSA(call *ssa.Call) bool {
	builtin, ok := call.Call.Value.(*ssa.Builtin)
	return ok && builtin.Name() == "append"
}

func allocationKeySSA(allocation *ssa.Alloc) string {
	return allocation.Parent().String() + "." + allocation.Name()
}

// backing proves, as package memory, each root that the stored initializer
// value can hold within the initializer: through slices, conversions, phis and
// append bases, and each append result itself. It follows no call: memory a
// call creates belongs to another function, whose roots would then be cached
// under this initialization's tolerance.
func (p *ssaCollectionProof) backing(value ssa.Value, open map[ssa.Value]bool) {
	if open[value] {
		return
	}
	open[value] = true
	switch value := value.(type) {
	case *ssa.Alloc:
		p.address(value, []string{allocationKeySSA(value)}, true)
	case *ssa.MakeSlice, *ssa.MakeMap:
		p.value(value)
	case *ssa.Slice:
		p.backing(value.X, open)
	case *ssa.ChangeType:
		p.backing(value.X, open)
	case *ssa.Phi:
		for _, edge := range value.Edges {
			p.backing(edge, open)
		}
	case *ssa.Call:
		if appendCallSSA(value) {
			p.appended(value)
			p.backing(value.Call.Args[0], open)
		}
	}
}

func (p *ssaCollectionProof) effect(instruction ssa.Instruction, reason string) {
	if !slices.Contains(p.effects, instruction) {
		p.effects = append(p.effects, instruction)
		p.reasons[instruction] = reason
	}
}

// position is the effect's source position, or its function's where the SSA
// builder gave the instruction none.
func (p *ssaCollectionProof) position(instruction ssa.Instruction) token.Pos {
	if position := instruction.Pos(); position.IsValid() {
		return position
	}
	if p.root != nil && p.root.Pos().IsValid() {
		return p.root.Pos()
	}
	return instruction.Parent().Pos()
}

// address follows a pointer to the memory. onRoot says that the pointer is the
// root allocation or one of its element or field addresses, whose stores may
// construct the memory; a store through any other pointer is a write.
func (p *ssaCollectionProof) address(address ssa.Value, path []string, onRoot bool) {
	if p.seen[address] {
		return
	}
	p.seen[address] = true
	for _, reference := range p.reader.program.references(address) {
		switch reference := reference.(type) {
		case *ssa.Store:
			switch {
			case reference.Addr != address:
				p.effect(reference, "has its address stored")
			case p.global != nil:
				if !onRoot || reference.Parent() != p.initializer {
					p.effect(reference, "is written outside its initialization")
				} else {
					p.initialWrites[strings.Join(path, "")]++
				}
			case onRoot:
				p.stores = append(p.stores, ssaMemoryAccess{reference, path})
			case reference.Parent() == p.initializer:
				p.written = append(p.written, reference)
			default:
				p.effect(reference, "is written by another function")
			}
		case *ssa.UnOp:
			if reference.Op != token.MUL {
				p.effect(reference, "has its address used by "+reference.Op.String())
				continue
			}
			if onRoot {
				p.handouts = append(p.handouts, ssaMemoryAccess{reference, path})
			}
			// A load of a package variable gives the slice or map its
			// initializer stored, whose memory is the collection's. A local
			// load copies the memory's value: the memory that copy points to
			// is another root, with a proof of its own.
			if p.global != nil {
				p.value(reference)
			}
		case *ssa.IndexAddr:
			segment := "[index]"
			if index, ok := reference.Index.(*ssa.Const); ok {
				segment = "[" + index.String() + "]"
			}
			p.address(reference, append(slices.Clip(path), segment), onRoot)
		case *ssa.FieldAddr:
			p.address(reference, append(slices.Clip(path), fmt.Sprintf(".%d", reference.Field)), onRoot)
		case *ssa.Slice:
			if onRoot {
				p.handouts = append(p.handouts, ssaMemoryAccess{reference, path})
			}
			p.value(reference)
		case *ssa.DebugRef:
		default:
			p.effect(reference, fmt.Sprintf("has its address used by an operation outside the closed set (%T)", reference))
		}
	}
}

func (p *ssaCollectionProof) value(value ssa.Value) {
	if !aliasesMemorySSA(value.Type()) || p.seen[value] {
		return
	}
	p.seen[value] = true
	for _, reference := range p.reader.program.references(value) {
		if value == p.root && p.global == nil {
			// A local map's other uses decide which of its updates construct it.
			if update, ok := reference.(*ssa.MapUpdate); !ok || update.Map != value {
				if _, debug := reference.(*ssa.DebugRef); !debug {
					p.handouts = append(p.handouts, ssaMemoryAccess{instruction: reference})
				}
			}
		}
		switch reference := reference.(type) {
		case *ssa.DebugRef, *ssa.Range:
		case *ssa.Lookup, *ssa.Extract, *ssa.Field, *ssa.Index, *ssa.Slice, *ssa.ChangeType, *ssa.Phi:
			p.value(reference.(ssa.Value))
		case *ssa.IndexAddr:
			p.address(reference, []string{value.String(), "[element]"}, false)
		case *ssa.FieldAddr:
			p.address(reference, []string{value.String(), fmt.Sprintf(".%d", reference.Field)}, false)
		case *ssa.MapUpdate:
			p.mapUpdate(reference, value)
		case *ssa.Return:
			p.returned(reference, value)
		case *ssa.Store:
			switch {
			case reference.Val == value && reference.Addr == p.global && reference.Parent() == p.initializer:
			case reference.Addr == value && reference.Val != value && p.global == nil && reference.Parent() == p.initializer:
				p.written = append(p.written, reference)
			default:
				p.effect(reference, "is stored where the proof does not follow it")
			}
		case ssa.CallInstruction:
			p.call(reference, value)
		default:
			p.effect(reference, fmt.Sprintf("is used by an operation outside the closed set (%T)", reference))
		}
	}
}

func (p *ssaCollectionProof) mapUpdate(update *ssa.MapUpdate, value ssa.Value) {
	key, constantKey := update.Key.(*ssa.Const)
	switch {
	case update.Map != value:
		p.effect(update, "is stored in a map")
	case !constantKey || update.Parent() != p.initializer:
		p.effect(update, "is written by a map update outside its construction")
	case p.global != nil:
		p.initialWrites[value.String()+"["+key.String()+"]"]++
	case value == p.root:
		p.stores = append(p.stores, ssaMemoryAccess{instruction: update})
	default:
		p.effect(update, "is written by a map update through another value")
	}
}

func (p *ssaCollectionProof) returned(ret *ssa.Return, value ssa.Value) {
	callers, reason := p.reader.program.aliasStaticCallers(ret.Parent())
	if reason != "" {
		p.effect(ret, "is returned by "+reason)
		return
	}
	p.crosses = true
	for index, returned := range ret.Results {
		if returned != value {
			continue
		}
		for _, caller := range callers {
			result := caller.Value()
			if result == nil {
				continue
			}
			if ret.Parent().Signature.Results().Len() == 1 {
				p.value(result)
				continue
			}
			for _, use := range p.reader.program.references(result) {
				if extracted, ok := use.(*ssa.Extract); ok && extracted.Index == index {
					p.value(extracted)
				}
			}
		}
	}
}

// Calls outside the input that read a collection argument and retain nothing
// of it. strings.Join, slices.Contains, slices.Index and slices.Equal read
// their arguments. slices.Clone reads its argument; its result is new memory,
// not an alias of the argument. fmt.Sprintf reads its argument slice; the
// formatter computes only basic-typed arguments, so no method of an argument
// runs there.
func readsWithoutRetainingSSA(function *ssa.Function) bool {
	switch functionKeySSA(function) {
	case "strings.Join", "slices.Contains", "slices.Index", "slices.Equal", "slices.Clone", "fmt.Sprintf":
		return true
	}
	return false
}

func (p *ssaCollectionProof) call(call ssa.CallInstruction, value ssa.Value) {
	common := call.Common()
	if _, ordinary := call.(*ssa.Call); !ordinary && p.global == nil {
		// The callee's uses run after the statement, not at it.
		p.effect(call, "is passed to a go or defer statement")
		return
	}
	if builtin, ok := common.Value.(*ssa.Builtin); ok {
		switch builtin.Name() {
		case "len", "cap":
		case "append":
			if common.Args[0] != value {
				// The spread argument's elements are copied out.
				return
			}
			if appended, ok := call.(*ssa.Call); ok && (p.global == nil || call.Parent() == p.initializer) {
				p.appended(appended)
				return
			}
			p.effect(call, "is appended to outside its package initialization")
		default:
			p.effect(call, "is passed to the builtin "+builtin.Name())
		}
		return
	}
	function := common.StaticCallee()
	switch {
	case function == nil:
		p.effect(call, "is passed to a call whose callee does not resolve statically")
	case readsWithoutRetainingSSA(function):
	case !p.reader.program.flow.input[functionPackage(function)]:
		p.effect(call, "is passed to "+functionKeySSA(function)+", outside the input and the closed readers")
	default:
		if _, reason := p.reader.program.aliasStaticCallers(function); reason != "" {
			p.effect(call, "is passed to "+function.String()+", which has "+reason)
			return
		}
		for i, argument := range common.Args {
			if argument != value {
				continue
			}
			if i >= len(function.Params) {
				p.effect(call, "is passed to an argument without a parameter")
				continue
			}
			p.crosses = true
			p.value(function.Params[i])
		}
	}
}

func (p *ssaCollectionProof) appended(call *ssa.Call) {
	if !slices.Contains(p.appends, call) {
		p.appends = append(p.appends, call)
	}
	p.value(call)
}

func (p *ssaCollectionProof) finish() {
	if p.global == nil {
		p.constructionWrites()
	}
	for _, call := range p.appends {
		if use, reason := p.staleUse(call); use != nil {
			p.effect(use, reason)
		}
	}
	if p.global == nil && p.crosses {
		for _, write := range p.written {
			p.effect(write, "is written after its construction while it crosses functions")
		}
	}
}

// constructionWrites moves to written each store on the root's own addresses
// that is not construction. A construction store dominates every use that can
// observe its memory, and no such use can run before it. Only then does every
// read of the memory see every construction store, as the static reading
// assumes.
func (p *ssaCollectionProof) constructionWrites() {
	late := map[ssa.Instruction]bool{}
	var stop *ssa.BasicBlock
	if instruction, ok := p.root.(ssa.Instruction); ok {
		stop = instruction.Block()
	}
	for _, handout := range p.handouts {
		later := laterPointsSSA(handout.instruction, stop)
		for _, store := range p.stores {
			if late[store.instruction] || !overlappingPathsSSA(store.path, handout.path) {
				continue
			}
			block, index := store.instruction.Block(), slices.Index(store.instruction.Block().Instrs, store.instruction)
			if !precedesSSA(store.instruction, handout.instruction) || later.runs(block, index) {
				late[store.instruction] = true
			}
		}
	}
	for _, store := range p.stores {
		if !late[store.instruction] {
			continue
		}
		if _, update := store.instruction.(*ssa.MapUpdate); update {
			// Finite execution does not run map updates.
			p.effect(store.instruction, "is written by a map update after its construction")
		} else {
			p.written = append(p.written, store.instruction)
		}
	}
}

func overlappingPathsSSA(a, b []string) bool {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] && a[i] != "[index]" && b[i] != "[index]" {
			return false
		}
	}
	return true
}

// precedesSSA says whether a runs before b on every path to b.
func precedesSSA(a, b ssa.Instruction) bool {
	if a.Block() == b.Block() {
		return slices.Index(a.Block().Instrs, a) < slices.Index(b.Block().Instrs, b)
	}
	return a.Block().Dominates(b.Block())
}

// staleUse returns a use that can run after the append call of a value that
// held the base's backing array before it, or the call itself when the proof
// cannot list those values. The result may share that array, so another
// holder could read the appended elements or overwrite them.
func (p *ssaCollectionProof) staleUse(call *ssa.Call) (ssa.Instruction, string) {
	program := p.reader.program
	var old []ssa.Value
	listed := map[ssa.Value]bool{}
	queue := []ssa.Value{call.Call.Args[0]}
	for len(queue) > 0 {
		value := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if value == ssa.Value(call) || listed[value] || !aliasesMemorySSA(value.Type()) {
			continue
		}
		listed[value] = true
		old = append(old, value)
		switch value := value.(type) {
		case *ssa.Const, *ssa.Alloc, *ssa.MakeSlice, *ssa.MakeMap, *ssa.IndexAddr, *ssa.FieldAddr:
		case *ssa.Slice:
			queue = append(queue, value.X)
		case *ssa.ChangeType:
			queue = append(queue, value.X)
		case *ssa.Phi:
			queue = append(queue, value.Edges...)
		case *ssa.Call, *ssa.Extract:
			produced, reason := program.producedMemory(value)
			if reason != "" {
				return call, "is appended to, but " + reason
			}
			queue = append(queue, produced...)
		case *ssa.Parameter, *ssa.FreeVar:
			return call, "is appended to, but its caller also holds it"
		default:
			return call, fmt.Sprintf("is appended to, but the proof cannot list the other holders of %s", value)
		}
		for _, use := range program.references(value) {
			switch use := use.(type) {
			case *ssa.Slice, *ssa.ChangeType, *ssa.Phi, *ssa.IndexAddr, *ssa.FieldAddr:
				queue = append(queue, use.(ssa.Value))
			case *ssa.Call:
				queue = append(queue, program.resultsHolding(use, value)...)
			}
		}
	}
	for _, value := range old {
		var stop *ssa.BasicBlock
		if instruction, ok := value.(ssa.Instruction); ok {
			// Entering the defining block again gives the value a new instance.
			stop = instruction.Block()
		}
		later := laterPointsSSA(call, stop)
		for _, use := range program.references(value) {
			if _, debug := use.(*ssa.DebugRef); debug || use == ssa.Instruction(call) {
				continue
			}
			for _, point := range usePointsSSA(use, value) {
				if later.runs(point.block, point.index) {
					return use, fmt.Sprintf("is used after an append at %s that may overwrite its backing array", program.program.Fset.Position(call.Pos()))
				}
			}
		}
	}
	return nil, ""
}

// producedMemory lists the values whose memory a call result may hold, other
// than memory the call itself creates: an append's base, and the arguments an
// input function returns.
func (p *sourceProgram) producedMemory(value ssa.Value) ([]ssa.Value, string) {
	index := 0
	if extracted, ok := value.(*ssa.Extract); ok {
		index = extracted.Index
		value = extracted.Tuple
	}
	call, ok := value.(*ssa.Call)
	if !ok {
		return nil, fmt.Sprintf("the proof cannot list the other holders of %s", value)
	}
	if appendCallSSA(call) {
		return call.Call.Args[:1], ""
	}
	function := call.Call.StaticCallee()
	switch {
	case function == nil:
		return nil, "a call whose callee does not resolve statically gives it"
	case functionKeySSA(function) == "slices.Clone":
		return nil, ""
	case !p.flow.input[functionPackage(function)]:
		return nil, functionKeySSA(function) + ", outside the input, gives it"
	}
	parameters, reason := p.returnedParameters(function, index, map[*ssa.Function]bool{})
	if reason != "" {
		return nil, reason
	}
	var produced []ssa.Value
	for _, parameter := range parameters {
		produced = append(produced, call.Call.Args[parameter])
	}
	return produced, ""
}

// resultsHolding lists the results of call that may hold the memory of its
// argument value.
func (p *sourceProgram) resultsHolding(call *ssa.Call, value ssa.Value) []ssa.Value {
	if appendCallSSA(call) {
		if call.Call.Args[0] == value {
			return []ssa.Value{call}
		}
		return nil
	}
	function := call.Call.StaticCallee()
	if function == nil || !p.flow.input[functionPackage(function)] {
		// Calls outside the input either read without retaining or are
		// effects of the collection's own proof.
		return nil
	}
	results := function.Signature.Results().Len()
	var holding []ssa.Value
	for index := range results {
		parameters, reason := p.returnedParameters(function, index, map[*ssa.Function]bool{})
		returns := reason != ""
		for _, parameter := range parameters {
			returns = returns || call.Call.Args[parameter] == value
		}
		if !returns {
			continue
		}
		if results == 1 {
			holding = append(holding, call)
			continue
		}
		for _, use := range p.references(call) {
			if extracted, ok := use.(*ssa.Extract); ok && extracted.Index == index {
				holding = append(holding, extracted)
			}
		}
	}
	return holding
}

// returnedParameters lists the parameters whose memory function's result index
// may hold. Each other value that result can hold is memory one call of the
// function creates, which the call's caller alone receives.
func (p *sourceProgram) returnedParameters(function *ssa.Function, index int, open map[*ssa.Function]bool) ([]int, string) {
	if open[function] {
		return nil, "a recursive call gives it"
	}
	open[function] = true
	defer delete(open, function)
	var queue []ssa.Value
	for _, block := range function.Blocks {
		for _, instruction := range block.Instrs {
			if returned, ok := instruction.(*ssa.Return); ok && index < len(returned.Results) {
				queue = append(queue, returned.Results[index])
			}
		}
	}
	var parameters []int
	seen := map[ssa.Value]bool{}
	for len(queue) > 0 {
		value := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if seen[value] || !aliasesMemorySSA(value.Type()) {
			continue
		}
		seen[value] = true
		switch value := value.(type) {
		case *ssa.Const, *ssa.Alloc, *ssa.MakeSlice, *ssa.MakeMap:
		case *ssa.Slice:
			queue = append(queue, value.X)
		case *ssa.ChangeType:
			queue = append(queue, value.X)
		case *ssa.Phi:
			queue = append(queue, value.Edges...)
		case *ssa.Parameter:
			parameters = append(parameters, slices.Index(function.Params, value))
		case *ssa.Call, *ssa.Extract:
			inner := value
			innerIndex := 0
			if extracted, ok := value.(*ssa.Extract); ok {
				inner, innerIndex = extracted.Tuple, extracted.Index
			}
			call, ok := inner.(*ssa.Call)
			if !ok {
				return nil, fmt.Sprintf("%s returns memory the proof cannot follow (%s)", function, value)
			}
			if appendCallSSA(call) {
				queue = append(queue, call.Call.Args[0])
				continue
			}
			callee := call.Call.StaticCallee()
			if callee != nil && functionKeySSA(callee) == "slices.Clone" {
				continue
			}
			if callee == nil || !p.flow.input[functionPackage(callee)] {
				return nil, fmt.Sprintf("%s returns memory a call outside the input gives", function)
			}
			nested, reason := p.returnedParameters(callee, innerIndex, open)
			if reason != "" {
				return nil, reason
			}
			for _, parameter := range nested {
				queue = append(queue, call.Call.Args[parameter])
			}
		default:
			return nil, fmt.Sprintf("%s returns memory the proof cannot follow (%s)", function, value)
		}
	}
	return parameters, ""
}

// initializationReadRefusal is the single initialization-order exception to
// runtime collection immutability. Dependencies initialize before their users;
// code in an importing package cannot have run before the reader's init.
func (r *ssaValueReader) initializationReadRefusal(reader, declaring *types.Package, effects []ssa.Instruction) (ssa.Instruction, string) {
	reachable := r.initializationReachable(reader, declaring)
	for _, effect := range effects {
		pkg := functionPackage(effect.Parent())
		if packageImportsSSA(pkg, reader, map[*types.Package]bool{}) {
			continue
		}
		if pkg != reader && pkg != declaring && !packageImportsSSA(reader, pkg, map[*types.Package]bool{}) {
			return effect, "the effect's package is not ordered after the reading initializer"
		}
		if _, reached := reachable[effect.Parent()]; reached {
			var path []string
			for function := effect.Parent(); function != nil; {
				path = append(path, function.String())
				at := reachable[function]
				if at == nil {
					break
				}
				function = at.Parent()
			}
			return effect, fmt.Sprintf("reachable during %s initialization through %v", reader.Path(), path)
		}
	}
	return nil, ""
}

func packageImportsSSA(pkg, on *types.Package, seen map[*types.Package]bool) bool {
	if pkg == nil || seen[pkg] {
		return false
	}
	seen[pkg] = true
	for _, imported := range pkg.Imports() {
		if imported == on || packageImportsSSA(imported, on, seen) {
			return true
		}
	}
	return false
}

// initializationReachable maps each function that can run during the
// initialization of reader or declaring to the instruction that reaches it
// first: a call, or an instruction where a value reaches code outside the
// input that can call it (indexOutsideCalls); an init function maps to nil.
func (r *ssaValueReader) initializationReachable(reader, declaring *types.Package) map[*ssa.Function]ssa.Instruction {
	packages := map[*types.Package]bool{}
	var roots func(*types.Package)
	var queue []*ssa.Function
	incoming := map[*ssa.Function]ssa.Instruction{}
	enqueue := func(function *ssa.Function, at ssa.Instruction) {
		if function == nil {
			return
		}
		if _, known := incoming[function]; !known {
			incoming[function] = at
			queue = append(queue, function)
		}
	}
	roots = func(pkg *types.Package) {
		if pkg == nil || packages[pkg] {
			return
		}
		packages[pkg] = true
		if source := r.program.program.Package(pkg); source != nil {
			if init := source.Func("init"); init != nil {
				enqueue(init, nil)
			}
		}
		for _, imported := range pkg.Imports() {
			roots(imported)
		}
	}
	roots(reader)
	roots(declaring)
	for len(queue) > 0 {
		function := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		for _, block := range function.Blocks {
			for _, instruction := range block.Instrs {
				for _, method := range r.program.flow.outside[instruction] {
					enqueue(method, instruction)
				}
				call, ok := instruction.(ssa.CallInstruction)
				if !ok {
					continue
				}
				if target := call.Common().StaticCallee(); target != nil {
					enqueue(target, call)
				} else if !call.Common().IsInvoke() {
					targets, _ := r.program.resolveFunctionValue(call.Common().Value, map[ssa.Value]bool{})
					for _, target := range targets {
						enqueue(target, call)
					}
				}
				for target, calls := range r.program.flow.invokes {
					if slices.Contains(calls, call) {
						enqueue(target, call)
					}
				}
				// Input bodies supply the actual callback call edges. Passing a
				// handler to an input registration function does not invoke it.
				if callee := call.Common().StaticCallee(); callee != nil && r.program.flow.input[functionPackage(callee)] {
					continue
				}
				for _, argument := range call.Common().Args {
					if _, callable := argument.Type().Underlying().(*types.Signature); callable {
						targets, _ := r.program.resolveFunctionValue(argument, map[ssa.Value]bool{})
						for _, target := range targets {
							enqueue(target, call)
						}
					}
				}
			}
		}
	}
	return incoming
}

func aliasesMemorySSA(typ types.Type) bool {
	switch typ := typ.Underlying().(type) {
	case *types.Pointer, *types.Slice, *types.Map, *types.Interface:
		return true
	case *types.Array:
		return aliasesMemorySSA(typ.Elem())
	case *types.Struct:
		for i := range typ.NumFields() {
			if aliasesMemorySSA(typ.Field(i).Type()) {
				return true
			}
		}
	}
	return false
}

// aliasStaticCallers lists the calls of function, which a collection crosses:
// each input call with function as its callee, and where an input call gives
// function's value to a call whose callees all resolve to input bodies, the
// calls made through the receiving parameters and their followed uses
// (callUseCallers). An interface call of function, a method that code outside
// the input can call, a closure of function itself and any other use refuse;
// the reason names the use.
func (p *sourceProgram) aliasStaticCallers(function *ssa.Function) ([]ssa.CallInstruction, string) {
	if len(p.flow.invokes[function]) > 0 {
		return nil, "an interface call of a collection-carrying function"
	}
	if at := p.outsideCaller(function); at != nil {
		return nil, "a collection-carrying method that code outside the input can call, through a value that reaches that code at " + p.at(at)
	}
	nonStatic := func(use ssa.Instruction) string {
		return fmt.Sprintf("a non-static use of a collection-carrying function, through %T at %s", use, p.at(use))
	}
	var callers []ssa.CallInstruction
	visited := map[ssa.Value]bool{}
	for _, reference := range p.references(function) {
		if _, debug := reference.(*ssa.DebugRef); debug {
			continue
		}
		call, ok := reference.(ssa.CallInstruction)
		if !ok || !p.flow.input[functionPackage(call.Parent())] {
			return nil, nonStatic(reference)
		}
		incoming, escape := p.callUseCallers(function, call, visited)
		if escape != nil {
			return nil, nonStatic(escape)
		}
		callers = append(callers, incoming...)
	}
	return callers, ""
}
