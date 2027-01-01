package main

import (
	"fmt"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

func (w *world) natsChanReader(ch ssa.Value) ([]end, string, bool) {
	ix := w.natsIndex()
	var reads []ssa.Value
	why := "the channel's messages are received"
	switch x := peel(ch).(type) {
	case *ssa.UnOp:
		addr, ok := x.X.(*ssa.FieldAddr)
		if x.Op != token.MUL || !ok {
			return nil, "", false
		}
		key, ok := ix.fieldKey(addr.X.Type(), addr.Field)
		if !ok || len(ix.fields[key]) == 0 {
			return nil, "", false
		}
		for _, write := range ix.fields[key] {
			if _, made := peel(write.at.value).(*ssa.MakeChan); !made {
				return nil, "", false
			}
		}
		use := w.natsFieldUsesOf()[key]
		if use == nil || use.escapes {
			return nil, "", false
		}
		reads = use.reads
		why = fmt.Sprintf("the channel is field %s of %s, which only make(chan) writes, and its messages are received", natsStructField(addr), key.owner.Name())
	case *ssa.MakeChan:
		reads = []ssa.Value{x}
	default:
		return nil, "", false
	}
	var received []natsReceipt
	var through []string
	seen := map[ssa.Value]bool{}
	for len(reads) > 0 {
		read := reads[0]
		reads = reads[1:]
		if seen[read] {
			continue
		}
		seen[read] = true
		for _, ref := range natsReferrers(read) {
			switch r := ref.(type) {
			case *ssa.UnOp:
				if r.Op != token.ARROW {
					return nil, "", false
				}
				if !r.CommaOk {
					received = append(received, natsReceipt{r, r.Pos()})
					continue
				}
				for _, use := range natsReferrers(r) {
					if e, ok := use.(*ssa.Extract); ok && e.Index == 0 {
						received = append(received, natsReceipt{e, r.Pos()})
					}
				}
			case *ssa.Select:
				msgs, ok := natsSelectReceives(r, read)
				if !ok {
					return nil, "", false
				}
				received = append(received, msgs...)
			case *ssa.ChangeType:
				reads = append(reads, r)
			case *ssa.Return:
				results, how, ok := w.natsReturnedChannel(r, seen)
				if !ok {
					return nil, "", false
				}
				reads = append(reads, results...)
				through = append(through, how)
			case *ssa.Send, *ssa.DebugRef:
			case ssa.CallInstruction:
				c := r.Common()
				if _, builtin := c.Value.(*ssa.Builtin); builtin {
					continue
				}
				if f, _ := callTarget(c); packagePath(f) == natsPkg || packagePath(f) == jetstreamPkg {
					continue
				}
				return nil, "", false
			default:
				return nil, "", false
			}
		}
	}
	if len(received) == 0 {
		return nil, "", false
	}
	var readers []end
	var hows []string
	for _, got := range received {
		h, how, ok := w.natsPassedOn(got.msg)
		if !ok {
			parent := got.msg.(ssa.Instruction).Parent()
			h, ok = w.functionSite(got.at, parent.String(), parent)
			if !ok {
				h, ok = w.handler(parent)
			}
			how = fmt.Sprintf("in %s (%s)", parent.String(), w.subjectAt(got.at))
		}
		if !ok {
			return nil, "", false
		}
		if !slices.Contains(readers, h) {
			readers = append(readers, h)
			hows = append(hows, how)
		}
	}
	if len(through) > 0 {
		why += ", " + strings.Join(natsUnique(through), ", ") + ","
	}
	return readers, why + " " + strings.Join(hows, "; "), true
}

type natsReceipt struct {
	msg ssa.Value
	at  token.Pos
}

func natsSelectReceives(s *ssa.Select, ch ssa.Value) ([]natsReceipt, bool) {
	var out []natsReceipt
	index := 0
	for _, state := range s.States {
		if state.Dir != types.RecvOnly {
			if state.Chan == ch {
				return nil, false
			}
			continue
		}
		index++
		if state.Chan != ch {
			continue
		}
		for _, use := range natsReferrers(s) {
			if e, ok := use.(*ssa.Extract); ok && e.Index == 1+index {
				out = append(out, natsReceipt{e, state.Pos})
			}
		}
	}
	return out, true
}

func (w *world) natsReturnedChannel(ret *ssa.Return, seen map[ssa.Value]bool) ([]ssa.Value, string, bool) {
	fn := ret.Parent()
	obj, ok := fn.Object().(*types.Func)
	if !ok || obj.Exported() || len(ret.Results) != 1 || fn.Signature.Results().Len() != 1 {
		return nil, "", false
	}
	for _, b := range fn.Blocks {
		other, ok := b.Instrs[len(b.Instrs)-1].(*ssa.Return)
		if !ok {
			continue
		}
		if k, isConst := other.Results[0].(*ssa.Const); isConst && k.IsNil() {
			continue
		}
		if !seen[other.Results[0]] {
			return nil, "", false
		}
	}
	var results []ssa.Value
	for _, call := range w.calls {
		c := call.Common()
		if c.StaticCallee() != fn {
			continue
		}
		v := call.Value()
		if v == nil {
			return nil, "", false
		}
		results = append(results, v)
	}
	if len(results) == 0 || natsFunctionUsedAsValue(w, fn) {
		return nil, "", false
	}
	return results, fmt.Sprintf("returned by %s (%s)", fn.String(), w.subjectAt(ret.Pos())), true
}

func natsFunctionUsedAsValue(w *world, fn *ssa.Function) bool {
	prog := natsOwnProgram(w)
	if prog == nil {
		return true
	}
	for _, f := range natsSortedFunctions(prog) {
		for _, b := range f.Blocks {
			for _, ins := range b.Instrs {
				callee := false
				if call, ok := ins.(ssa.CallInstruction); ok && call.Common().Value == ssa.Value(fn) {
					if f.Synthetic != "" {
						return true
					}
					callee = true
				}
				for _, op := range ins.Operands(nil) {
					if *op != ssa.Value(fn) {
						continue
					}
					if callee {
						callee = false
						continue
					}
					return true
				}
			}
		}
	}
	return false
}

func (w *world) natsPassedOn(msg ssa.Value) (end, string, bool) {
	var call ssa.CallInstruction
	for _, ref := range natsReferrers(msg) {
		switch r := ref.(type) {
		case *ssa.DebugRef:
		case ssa.CallInstruction:
			if call != nil {
				return end{}, "", false
			}
			call = r
		default:
			return end{}, "", false
		}
	}
	if call == nil || call.Common().IsInvoke() {
		return end{}, "", false
	}
	load, ok := call.Common().Value.(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return end{}, "", false
	}
	addr, ok := load.X.(*ssa.FieldAddr)
	if !ok {
		return end{}, "", false
	}
	ix := w.natsIndex()
	key, ok := ix.fieldKey(addr.X.Type(), addr.Field)
	if !ok || len(ix.fields[key]) == 0 {
		return end{}, "", false
	}
	if use := w.natsFieldUsesOf()[key]; use == nil || use.escapes {
		return end{}, "", false
	}
	var known end
	for i, write := range ix.fields[key] {
		h, ok := w.callback(write.at.value, 12)
		if !ok || i > 0 && h != known {
			return end{}, "", false
		}
		known = h
	}
	return known, fmt.Sprintf("and handed to function field %s of %s (%s), whose every write is %s", natsStructField(addr), key.owner.Name(), w.subjectAt(call.Pos()), known.Symbol), true
}

func natsStructField(addr *ssa.FieldAddr) string {
	st, ok := subjectStruct(addr.X.Type())
	if !ok || addr.Field >= st.NumFields() {
		return fmt.Sprintf("#%d", addr.Field)
	}
	return st.Field(addr.Field).Name()
}
