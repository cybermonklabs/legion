package main

import (
	"cmp"
	"fmt"
	"sort"
	"strings"

	"golang.org/x/tools/go/ssa"
)

func agentDialRows(starts []row, sites []startSite, worlds ...*world) []row {
	byFrom := map[string][]row{}
	for _, s := range starts {
		byFrom[agentEndKey(s.From[0])] = append(byFrom[agentEndKey(s.From[0])], s)
	}
	handed := make([]agentHanded, len(sites))
	for i, s := range sites {
		handed[i] = agentHandedWords(s.w.reader(nil), s.words)
	}
	var rows []row
	for _, w := range worlds {
		ix := w.agentIndex()
		for _, c := range w.calls {
			call, ok := c.(*ssa.Call)
			if !ok || !agentCalls(call, "(*net.Dialer).DialContext") {
				continue
			}
			at, ok := w.callSite(call)
			if !ok {
				continue
			}
			_, args := callTarget(call.Common())
			values, consts := w.reader(nil).agentAddress(args[2])
			fn := call.Parent()
			ix.reachBinaries(map[*ssa.Function]bool{fn: true})
			for i, s := range sites {
				why := handed[i].hands(values, consts)
				if why == "" {
					continue
				}
				for _, p := range byFrom[agentEndKey(s.at)] {
					program := cmp.Or(p.Via[0].Name, fmt.Sprintf("the program the start at %s:%d runs", s.at.File, s.at.Line))
					how := fmt.Sprintf("the address that %s dials %s that the start at %s:%d hands %s; %s", shortFunc(fn), why, s.at.File, s.at.Line, program, runsIn(ix.binaries[fn]))
					rows = append(rows, row{Kind: kindStream, Name: p.Via[0].Name, From: []end{at}, To: p.To,
						Join: join{"start", how},
						Via:  []via{{Medium: "stream", Store: "socket of " + program, Name: p.Via[0].Name, Role: "call", How: how}}})
				}
			}
		}
	}
	return rows
}

func agentEndKey(e end) string { return fmt.Sprintf("%s:%d:%d", e.File, e.Line, e.Col) }

type agentHanded struct {
	values map[ssa.Value]bool
	words  map[string]bool
}

func agentHandedWords(r *reader, lists []ssa.Value) agentHanded {
	h := agentHanded{values: map[ssa.Value]bool{}, words: map[string]bool{}}
	var word func(v ssa.Value)
	word = func(v ssa.Value) {
		h.values[v] = true
		if s, ok := agentConstString(v); ok {
			h.words[s] = true
		}
		if cat, ok := v.(*ssa.BinOp); ok {
			word(cat.X)
			word(cat.Y)
		}
	}
	seen := map[vb]bool{}
	var list func(v ssa.Value)
	list = func(v ssa.Value) {
		r.agentBack(vb{v, nil}, agentBackDepth, seen, func(b vb) bool {
			if call, ok := b.v.(*ssa.Call); ok {
				if bi, isBuiltin := call.Common().Value.(*ssa.Builtin); isBuiltin && bi.Name() == "append" {
					list(call.Common().Args[0])
					list(call.Common().Args[1])
					return false
				}
			}
			if elems, ok := agentElements(b.v); ok {
				for _, e := range elems {
					word(e)
				}
				return false
			}
			return true
		})
	}
	for _, l := range lists {
		list(l)
	}
	return h
}

func (h agentHanded) hands(values map[ssa.Value]bool, consts map[string]bool) string {
	for v := range values {
		if h.values[v] {
			return "is a value"
		}
	}
	var under []string
	for s := range consts {
		if h.words[s] {
			under = append(under, s)
		}
	}
	if len(under) == 0 {
		return ""
	}
	sort.Strings(under)
	return "is, or is joined under, the constant path " + strings.Join(under, " and ") + ","
}

func (r *reader) agentAddress(address ssa.Value) (map[ssa.Value]bool, map[string]bool) {
	values, consts := map[ssa.Value]bool{}, map[string]bool{}
	seen := map[vb]bool{}
	var walk func(v ssa.Value)
	walk = func(v ssa.Value) {
		r.agentBack(vb{v, nil}, agentBackDepth, seen, func(b vb) bool {
			values[b.v] = true
			if s, ok := agentConstString(b.v); ok {
				consts[s] = true
			}
			call, ok := b.v.(*ssa.Call)
			if !ok {
				return true
			}
			elems, _ := agentElements(agentArg0(call))
			switch {
			case agentCalls(call, "path/filepath.Join") && len(elems) > 0:
				walk(elems[0])
				return false
			case agentCalls(call, "cmp.Or"):
				for _, e := range elems {
					walk(e)
				}
				return false
			}
			return true
		})
	}
	walk(address)
	return values, consts
}

func agentArg0(call *ssa.Call) ssa.Value {
	if args := call.Common().Args; len(args) > 0 {
		return args[0]
	}
	return nil
}

func agentElements(v ssa.Value) ([]ssa.Value, bool) {
	cut, ok := v.(*ssa.Slice)
	if !ok {
		return nil, false
	}
	array, ok := cut.X.(*ssa.Alloc)
	if !ok {
		return nil, false
	}
	var out []ssa.Value
	for _, ref := range referrers(array) {
		ia, ok := ref.(*ssa.IndexAddr)
		if !ok {
			continue
		}
		for _, use := range referrers(ia) {
			if st, ok := use.(*ssa.Store); ok {
				out = append(out, st.Val)
			}
		}
	}
	return out, true
}
