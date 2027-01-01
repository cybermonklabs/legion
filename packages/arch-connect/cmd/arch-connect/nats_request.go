package main

import (
	"fmt"
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/ssa"
)

func (w *world) natsReplyWait(call ssa.CallInstruction, reply ssa.Value) (bool, string) {
	fn := call.Parent()
	if fn == nil || reply == nil {
		return false, ""
	}
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			sub, ok := instr.(ssa.CallInstruction)
			if !ok || sub == call {
				continue
			}
			f, args := callTarget(sub.Common())
			if f == nil || packagePath(f) != natsPkg || receiver(f) != "Conn" || len(args) == 0 || args[0] != reply {
				continue
			}
			var read ssa.Instruction
			switch f.Name() {
			case "ChanSubscribe", "ChanQueueSubscribe":
				read = natsReceiveAfter(call, args[len(args)-1])
			case "SubscribeSync", "QueueSubscribeSync":
				read = natsNextMsgAfter(call, sub)
			}
			if read != nil {
				return true, fmt.Sprintf("the caller waits for the reply: %s%s subscribes the reply subject, and the read%s runs after this call",
					f.Name(), w.natsAt(sub.Pos()), w.natsAt(natsReadPos(read)))
			}
		}
	}
	return false, "the caller does not wait here for the reply: no read of a subscription to the same reply subject follows this call in its function"
}

func natsReceiveAfter(call ssa.CallInstruction, ch ssa.Value) ssa.Instruction {
	for _, b := range call.Parent().Blocks {
		for _, instr := range b.Instrs {
			switch x := instr.(type) {
			case *ssa.UnOp:
				if x.Op == token.ARROW && x.X == ch && natsRunsAfter(call, x) {
					return x
				}
			case *ssa.Select:
				for _, s := range x.States {
					if s.Dir == types.RecvOnly && s.Chan == ch && natsRunsAfter(call, x) {
						return x
					}
				}
			}
		}
	}
	return nil
}

func natsNextMsgAfter(call, sub ssa.CallInstruction) ssa.Instruction {
	v := sub.Value()
	if v == nil {
		return nil
	}
	for _, ref := range *v.Referrers() {
		extract, ok := ref.(*ssa.Extract)
		if !ok || extract.Index != 0 {
			continue
		}
		for _, held := range natsHeldValues(extract) {
			for _, use := range *held.Referrers() {
				next, ok := use.(ssa.CallInstruction)
				if !ok || !natsRunsAfter(call, next) {
					continue
				}
				if natsIsNextMsg(next, held) {
					return next
				}
				if read := natsNextMsgInCallee(next, held, 2); read != nil {
					return read
				}
			}
		}
	}
	return nil
}

func natsIsNextMsg(next ssa.CallInstruction, sub ssa.Value) bool {
	f, _ := callTarget(next.Common())
	return f != nil && packagePath(f) == natsPkg && receiver(f) == "Subscription" &&
		(f.Name() == "NextMsg" || f.Name() == "NextMsgWithContext") && natsReceiver(next.Common()) == sub
}

func natsNextMsgInCallee(call ssa.CallInstruction, sub ssa.Value, depth int) ssa.Instruction {
	callee := call.Common().StaticCallee()
	if callee == nil || len(callee.Blocks) == 0 {
		return nil
	}
	for i, arg := range call.Common().Args {
		if arg != sub || i >= len(callee.Params) {
			continue
		}
		for _, held := range natsHeldValues(callee.Params[i]) {
			for _, use := range *held.Referrers() {
				next, ok := use.(ssa.CallInstruction)
				if !ok {
					continue
				}
				if natsIsNextMsg(next, held) {
					return next
				}
				if depth > 0 {
					if read := natsNextMsgInCallee(next, held, depth-1); read != nil {
						return read
					}
				}
			}
		}
	}
	return nil
}

func natsHeldValues(v ssa.Value) []ssa.Value {
	out := []ssa.Value{v}
	for _, ref := range *v.Referrers() {
		store, ok := ref.(*ssa.Store)
		if !ok || store.Val != v {
			continue
		}
		alloc, ok := store.Addr.(*ssa.Alloc)
		if !ok {
			continue
		}
		only, loads := true, []ssa.Value(nil)
		for _, use := range *alloc.Referrers() {
			switch use := use.(type) {
			case *ssa.Store:
				only = only && use.Val == v
			case *ssa.UnOp:
				if use.Op == token.MUL {
					loads = append(loads, use)
				}
			}
		}
		if only {
			out = append(out, loads...)
		}
	}
	return out
}

func natsRunsAfter(first, later ssa.Instruction) bool {
	from, to := first.Block(), later.Block()
	if from == nil || to == nil {
		return false
	}
	if from == to && slices.Index(from.Instrs, first) < slices.Index(from.Instrs, later) {
		return true
	}
	seen := map[*ssa.BasicBlock]bool{}
	queue := append([]*ssa.BasicBlock(nil), from.Succs...)
	for len(queue) > 0 {
		b := queue[0]
		queue = queue[1:]
		if seen[b] {
			continue
		}
		seen[b] = true
		if b == to {
			return true
		}
		queue = append(queue, b.Succs...)
	}
	return false
}

func natsReadPos(instr ssa.Instruction) token.Pos {
	switch x := instr.(type) {
	case *ssa.UnOp:
		return x.Pos()
	case *ssa.Select:
		return x.Pos()
	case ssa.CallInstruction:
		return x.Pos()
	}
	return token.NoPos
}
