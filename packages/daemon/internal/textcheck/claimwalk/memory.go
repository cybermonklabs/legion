package claimwalk

import (
	"fmt"
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/ssa"
)

// A read-only closure may take the memory value at its creation when its
// enclosing function can make no later store to that cell. This constructs the
// memory phi choices that SSA cannot lift while the address is captured.
func (r *ssaValueReader) capturedSnapshot(allocation *ssa.Alloc, closure *ssa.MakeClosure, frame *ssaReadFrame) ([]ssaAlternative, bool, error) {
	typ := allocation.Type().Underlying().(*types.Pointer).Elem()
	if !isStringTypeSSA(typ) {
		return nil, false, nil
	}
	stores := map[*ssa.Store]bool{}
	for _, reference := range r.program.references(allocation) {
		switch reference := reference.(type) {
		case *ssa.Store:
			if reference.Addr != allocation || reference.Parent() != closure.Parent() {
				return nil, false, nil
			}
			stores[reference] = true
		case *ssa.UnOp:
			if reference.Op != token.MUL {
				return nil, false, nil
			}
		case *ssa.DebugRef:
		case *ssa.MakeClosure:
			for i, binding := range reference.Bindings {
				if binding == allocation && !r.readOnlyAddress(reference.Fn.(*ssa.Function).FreeVars[i], map[ssa.Value]bool{}) {
					return nil, false, nil
				}
			}
		default:
			return nil, false, nil
		}
	}
	at := slices.Index(closure.Block().Instrs, ssa.Instruction(closure))
	if at < 0 {
		return nil, false, nil
	}
	later := laterPointsSSA(closure, nil)
	for store := range stores {
		if later.runs(store.Block(), slices.Index(store.Block().Instrs, ssa.Instruction(store))) {
			return nil, false, nil
		}
	}
	open := map[*ssa.BasicBlock]bool{}
	var before func(*ssa.BasicBlock, int) ([]ssaAlternative, error)
	before = func(block *ssa.BasicBlock, end int) ([]ssaAlternative, error) {
		for i := end - 1; i >= 0; i-- {
			if store, ok := block.Instrs[i].(*ssa.Store); ok && stores[store] {
				return r.read(store.Val, frame)
			}
		}
		if len(block.Preds) == 0 {
			return oneSSAData(zeroSSAData(typ)), nil
		}
		if open[block] {
			return nil, fmt.Errorf("%w: a captured memory value crosses a loop", needSSAExecution)
		}
		open[block] = true
		defer delete(open, block)
		var out []ssaAlternative
		for i, predecessor := range block.Preds {
			values, err := before(predecessor, len(predecessor.Instrs))
			if err != nil {
				return nil, err
			}
			for _, value := range values {
				if len(block.Preds) > 1 {
					chosen, ok := chooseSSA(value, ssaChoice{block: block, frame: frame}, i)
					if !ok {
						continue
					}
					value = chosen
				}
				out = append(out, value)
			}
		}
		return boundedSSAAlternatives(out)
	}
	values, err := before(closure.Block(), at)
	return values, true, err
}

// ssaLaterPoints are the program points that can run after one instruction in
// the same activation of its function, before the block stop runs again. stop
// is the block that defines a value; entering it again gives the value a new
// instance, so later points of the old instance end there.
type ssaLaterPoints struct {
	block  *ssa.BasicBlock
	index  int
	blocks map[*ssa.BasicBlock]bool
}

func laterPointsSSA(at ssa.Instruction, stop *ssa.BasicBlock) ssaLaterPoints {
	later := ssaLaterPoints{block: at.Block(), index: slices.Index(at.Block().Instrs, at), blocks: map[*ssa.BasicBlock]bool{}}
	queue := slices.Clone(at.Block().Succs)
	for len(queue) > 0 {
		block := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if block == stop || later.blocks[block] {
			continue
		}
		later.blocks[block] = true
		queue = append(queue, block.Succs...)
	}
	return later
}

// runs says whether the point at index of block can run after the
// instruction. A loop that enters the instruction's block again runs the whole
// block again.
func (later ssaLaterPoints) runs(block *ssa.BasicBlock, index int) bool {
	return later.blocks[block] || block == later.block && index > later.index
}

type ssaPoint struct {
	block *ssa.BasicBlock
	index int
}

// usePointsSSA lists where instruction uses value. A phi uses an edge at the
// end of that edge's predecessor, after its last instruction.
func usePointsSSA(instruction ssa.Instruction, value ssa.Value) []ssaPoint {
	phi, ok := instruction.(*ssa.Phi)
	if !ok {
		return []ssaPoint{{instruction.Block(), slices.Index(instruction.Block().Instrs, instruction)}}
	}
	var points []ssaPoint
	for i, edge := range phi.Edges {
		if edge == value {
			predecessor := phi.Block().Preds[i]
			points = append(points, ssaPoint{predecessor, len(predecessor.Instrs)})
		}
	}
	return points
}
