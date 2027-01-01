package main

import (
	"slices"

	"golang.org/x/tools/go/ssa"
)

const natsOverwriteDepth = 2

func natsOverwrittenAt(chain []binding, field int) int {
	for k, at := range chain {
		if slot, ok := at.value.(*ssa.Alloc); ok && natsSlotOverwrites(slot, field) {
			return k
		}
	}
	return -1
}

func natsSlotOverwrites(slot *ssa.Alloc, field int) bool {
	whole := false
	for _, ref := range natsReferrers(slot) {
		store, ok := ref.(*ssa.Store)
		if !ok || store.Addr != ssa.Value(slot) {
			continue
		}
		whole = true
		if !natsOverwrittenAfter(store, slot, field) {
			return false
		}
	}
	return whole
}

func natsOverwrittenAfter(store *ssa.Store, slot ssa.Value, field int) bool {
	instrs := store.Block().Instrs
	at := slices.Index(instrs, ssa.Instruction(store))
	if at < 0 {
		return false
	}
	for _, ins := range instrs[at+1:] {
		if overwritten, used := natsWritesField(ins, slot, field, 0); overwritten || used {
			return overwritten
		}
	}
	return false
}

func natsWritesField(ins ssa.Instruction, slot ssa.Value, field, depth int) (overwritten, used bool) {
	switch v := ins.(type) {
	case *ssa.DebugRef:
		return false, false
	case *ssa.FieldAddr:
		if v.X == slot {
			return false, false
		}
	case *ssa.Store:
		if addr, ok := v.Addr.(*ssa.FieldAddr); ok && addr.X == slot && v.Val != slot {
			return addr.Field == field, false
		}
	case *ssa.Call:
		if k := slices.Index(v.Call.Args, slot); k >= 0 {
			return natsCalleeOverwrites(&v.Call, k, field, depth), true
		}
	}
	return false, natsUses(ins, slot)
}

func natsCalleeOverwrites(c *ssa.CallCommon, k, field, depth int) bool {
	fn := c.StaticCallee()
	if c.IsInvoke() || fn == nil || len(fn.Blocks) == 0 || k >= len(fn.Params) || len(fn.Params) != len(c.Args) || depth >= natsOverwriteDepth {
		return false
	}
	param := fn.Params[k]
	for _, ins := range fn.Blocks[0].Instrs {
		if overwritten, used := natsWritesField(ins, param, field, depth+1); overwritten || used {
			return overwritten
		}
	}
	return false
}

func natsUses(ins ssa.Instruction, v ssa.Value) bool {
	for _, op := range ins.Operands(nil) {
		if op != nil && *op == v {
			return true
		}
	}
	return false
}
