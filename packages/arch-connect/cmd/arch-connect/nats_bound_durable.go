package main

import (
	"fmt"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

func (w *world) natsBoundDurable(site *natsSite, durable ssa.Value, stream string) bool {
	if site.call == nil || stream == "" {
		return false
	}
	fn := site.call.Parent()
	edges := []ssa.Value{peel(durable)}
	if phi, ok := edges[0].(*ssa.Phi); ok {
		edges = nil
		for _, edge := range phi.Edges {
			edges = append(edges, peel(edge))
		}
	}
	covered := make([]bool, len(edges))
	var defs []row
	for _, block := range fn.Blocks {
		for _, ins := range block.Instrs {
			call, ok := ins.(ssa.CallInstruction)
			if !ok || call == site.call {
				continue
			}
			callee := call.Common().StaticCallee()
			if callee == nil || len(callee.Blocks) == 0 {
				continue
			}
			if _, ok := w.natsSourceFile(callee.Pos()); !ok {
				continue
			}
			var mine []int
			for i, edge := range edges {
				if slices.ContainsFunc(call.Common().Args, func(a ssa.Value) bool { return peel(a) == edge }) || natsResultOf(edge, call) {
					mine = append(mine, i)
				}
			}
			if len(mine) == 0 {
				continue
			}
			found := w.natsConsumerDefinitions(callee, stream, 0, map[*ssa.Function]bool{})
			if len(found) == 0 {
				continue
			}
			defs = append(defs, found...)
			for _, i := range mine {
				covered[i] = true
			}
		}
	}
	if len(defs) == 0 || slices.Contains(covered, false) {
		return false
	}
	var names []string
	byName := map[string]natsRendered{}
	var open, places []string
	for i, def := range defs {
		var got []string
		for _, v := range def.Via {
			if v.Name == "" {
				if v.Open != "" {
					open = append(open, fmt.Sprintf("the consumer definition at %s:%d leaves a filter open: %s", def.From[0].File, def.From[0].Line, v.Open))
				}
				continue
			}
			got = append(got, v.Name)
			if _, ok := byName[v.Name]; !ok {
				byName[v.Name] = natsRendered{name: v.Name, group: v.Group, how: fmt.Sprintf("a filter of the consumer definition at %s:%d", def.From[0].File, def.From[0].Line)}
			}
		}
		slices.Sort(got)
		got = slices.Compact(got)
		if i > 0 && !slices.Equal(got, names) {
			return false
		}
		names = got
		places = append(places, fmt.Sprintf("%s:%d", def.From[0].File, def.From[0].Line))
	}
	if len(names) == 0 {
		return false
	}
	resolved := make([]natsRendered, len(names))
	for i, name := range names {
		resolved[i] = byName[name]
	}
	site.crossing.How += fmt.Sprintf(", the subject argument is empty, so the bind reads what its consumer's filters select; the consumer definitions this function makes for the durable before it (%s) give %d filters", strings.Join(natsUnique(places), ", "), len(names))
	site.natsApplyNames(resolved, natsUnique(open))
	return true
}

func natsResultOf(v ssa.Value, call ssa.CallInstruction) bool {
	if extract, ok := v.(*ssa.Extract); ok {
		v = extract.Tuple
	}
	made, ok := call.(ssa.Value)
	return ok && v == made
}

func (w *world) natsConsumerDefinitions(fn *ssa.Function, stream string, depth int, seen map[*ssa.Function]bool) []row {
	if seen[fn] {
		return nil
	}
	seen[fn] = true
	var out []row
	for _, block := range fn.Blocks {
		for _, ins := range block.Instrs {
			call, ok := ins.(ssa.CallInstruction)
			if !ok {
				continue
			}
			if f, _ := callTarget(call.Common()); f != nil {
				if kind, _ := natsResourceKind(f); kind == natsConsumerDefinition {
					for _, r := range w.natsResourceRows(call) {
						if slices.ContainsFunc(r.Via, func(v via) bool {
							return (v.Role == "create" || v.Role == "update") && v.Medium == "jetstream" && v.Store == stream
						}) {
							out = append(out, r)
						}
					}
				}
			}
			callee := call.Common().StaticCallee()
			if depth >= 2 || callee == nil || len(callee.Blocks) == 0 {
				continue
			}
			if _, ok := w.natsSourceFile(callee.Pos()); ok {
				out = append(out, w.natsConsumerDefinitions(callee, stream, depth+1, seen)...)
			}
		}
	}
	for _, anon := range fn.AnonFuncs {
		out = append(out, w.natsConsumerDefinitions(anon, stream, depth, seen)...)
	}
	return out
}
