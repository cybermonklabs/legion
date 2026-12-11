package claimwalk

import (
	"slices"

	"golang.org/x/tools/go/ssa"
)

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
