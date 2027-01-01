package main

import (
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

const agentRelayDepth = 6

func (aw *agentWire) agentReachesStdio(r *reader, x ssa.Value) bool {
	stdio := false
	r.agentBack(vb{x, nil}, agentStdioDepth, map[vb]bool{}, func(b vb) bool {
		if agentStdio(b.v) || aw.agentCobraStdin(r, b.v) {
			stdio = true
			return false
		}
		return !stdio
	})
	return stdio
}

func (aw *agentWire) agentRelayStore(r *reader, x ssa.Value) (string, string, bool) {
	fa, ok := peel(x).(*ssa.FieldAddr)
	if !ok {
		return "", "", false
	}
	_, field := structField(fa.X.Type(), fa.Field, true)
	if field == nil {
		return "", "", false
	}
	var takers []string
	var writers []ssa.Value
	for _, use := range aw.ix.agentFieldPointers()[field] {
		call, ok := use.ins.(*ssa.Call)
		if !ok {
			continue
		}
		c := call.Common()
		callee := c.StaticCallee()
		if callee == nil || callee.Signature.Recv() == nil || len(c.Args) == 0 || c.Args[0] != use.fa || !agentIsBytes(call.Type()) {
			continue
		}
		if name := shortFunc(call.Parent()) + " takes them with " + callee.Name(); !slices.Contains(takers, name) {
			takers = append(takers, name)
		}
		writers = append(writers, aw.agentBytesWriters(call, agentRelayDepth, map[ssa.Value]bool{})...)
	}
	if len(takers) == 0 {
		return "", "", false
	}
	buffer := "the frames are written into " + structName(fa.X.Type(), true) + "." + field.Name() + " in memory, and " + strings.Join(takers, ", ")
	if len(writers) == 0 {
		return "", buffer + ", but those bytes reach no Write", true
	}
	for _, w := range writers {
		if !aw.agentReachesStdio(r, w) {
			return "", buffer + ", and writes them on a stream that is not a process's standard input or output (" + shortFunc(w.Parent()) + ")", true
		}
	}
	return agentStoreStdio, buffer + ", and writes them on a process's standard input or output", true
}

func (aw *agentWire) agentBytesWriters(v ssa.Value, depth int, seen map[ssa.Value]bool) []ssa.Value {
	if depth < 0 || seen[v] {
		return nil
	}
	seen[v] = true
	var out []ssa.Value
	for _, ref := range referrers(v) {
		switch u := ref.(type) {
		case *ssa.Call:
			c := u.Common()
			if c.IsInvoke() {
				if c.Method.Name() == "Write" && len(c.Args) == 1 && c.Args[0] == v {
					out = append(out, c.Value)
				}
				continue
			}
			callee := c.StaticCallee()
			if callee == nil {
				continue
			}
			if len(callee.Params) != len(c.Args) {
				continue
			}
			for i, a := range c.Args {
				if a == v {
					out = append(out, aw.agentBytesWriters(callee.Params[i], depth-1, seen)...)
				}
			}
		case *ssa.Store:
			fa, ok := u.Addr.(*ssa.FieldAddr)
			if !ok || u.Val != v {
				continue
			}
			if _, f := structField(fa.X.Type(), fa.Field, true); f != nil {
				for _, read := range agentFieldReads(aw.ix, f) {
					out = append(out, aw.agentBytesWriters(read, depth-1, seen)...)
				}
			}
		}
	}
	return out
}

func agentIsBytes(t types.Type) bool {
	s, ok := t.Underlying().(*types.Slice)
	if !ok {
		return false
	}
	b, ok := s.Elem().Underlying().(*types.Basic)
	return ok && b.Kind() == types.Byte
}
