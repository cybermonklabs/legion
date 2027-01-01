package main

import (
	"fmt"
	"go/token"
	"slices"

	"golang.org/x/tools/go/ssa"
)

func (s *subjectEval) natsRangeUnrolled(v *ssa.Phi, b binding, fields []int) (subjectShape, bool) {
	header := v.Block()
	if len(fields) != 0 || len(v.Edges) != 2 || header.Comment != "rangeindex.loop" || len(header.Instrs) == 0 {
		return subjectShape{}, false
	}
	entry, back := -1, -1
	for i, pred := range header.Preds {
		if header.Dominates(pred) {
			back = i
		} else {
			entry = i
		}
	}
	cond, ok := header.Instrs[len(header.Instrs)-1].(*ssa.If)
	if entry < 0 || back < 0 || !ok {
		return subjectShape{}, false
	}
	less, ok := cond.Cond.(*ssa.BinOp)
	if !ok || less.Op != token.LSS {
		return subjectShape{}, false
	}
	length, ok := less.Y.(*ssa.Call)
	if !ok || len(length.Call.Args) != 1 {
		return subjectShape{}, false
	}
	if builtin, ok := length.Call.Value.(*ssa.Builtin); !ok || builtin.Name() != "len" {
		return subjectShape{}, false
	}
	slice, index := length.Call.Args[0], less.X
	items, at, ok := s.natsFixedItems(binding{slice, b.frame})
	if !ok && natsNilSlice(binding{slice, b.frame}) {
		items, at, ok = nil, "a variadic call that passes none", true
	}
	if !ok {
		return subjectShape{}, false
	}
	var loads []ssa.Value
	for _, block := range header.Parent().Blocks {
		if block == header || !header.Dominates(block) {
			continue
		}
		for _, ins := range block.Instrs {
			if load, ok := ins.(*ssa.UnOp); ok && load.Op == token.MUL {
				if addr, ok := load.X.(*ssa.IndexAddr); ok && addr.X == slice && addr.Index == index {
					loads = append(loads, load)
				}
			}
		}
	}
	value, ok := s.shape(binding{v.Edges[entry], b.frame}, nil)
	if !ok {
		return value, false
	}
	for _, item := range items {
		f := natsFrameCopy(b.frame)
		for _, load := range loads {
			f.params[load] = item
		}
		if s.natsLoopValues == nil {
			s.natsLoopValues = map[*frame]map[ssa.Value]subjectShape{}
		}
		s.natsLoopValues[f] = map[ssa.Value]subjectShape{v: value}
		if value, ok = s.shape(binding{v.Edges[back], f}, nil); !ok {
			return value, false
		}
	}
	value.facts = append(slices.Clone(value.facts), fmt.Sprintf("the loop at %s runs once for each of the %d items of the list made at %s", s.w.subjectAt(header.Instrs[0].Pos()), len(items), at))
	return value, true
}

func natsFrameCopy(f *frame) *frame {
	out := &frame{params: map[ssa.Value]binding{}}
	if f == nil {
		return out
	}
	for k, v := range f.params {
		out.params[k] = v
	}
	out.predecessor, out.nonEmpty, out.natsToken, out.natsSite = f.predecessor, f.nonEmpty, f.natsToken, f.natsSite
	return out
}

func natsNilSlice(b binding) bool {
	for range 8 {
		if b.frame == nil {
			break
		}
		bound, ok := b.frame.params[b.value]
		if !ok {
			break
		}
		b = bound
	}
	c, ok := peel(b.value).(*ssa.Const)
	return ok && c.IsNil()
}
