package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

type reachBlocks struct {
	live map[*ssa.Function][]bool
	why  map[*ssa.Function]map[int][]*reachWhy
}

func (b reachBlocks) clone() reachBlocks {
	out := reachBlocks{live: make(map[*ssa.Function][]bool, len(b.live)), why: make(map[*ssa.Function]map[int][]*reachWhy, len(b.why))}
	for fn, live := range b.live {
		out.live[fn] = slices.Clone(live)
	}
	for fn, whys := range b.why {
		out.why[fn] = make(map[int][]*reachWhy, len(whys))
		for block, list := range whys {
			out.why[fn][block] = slices.Clone(list)
		}
	}
	return out
}

func (w *reachWalk) noteLive(fn *ssa.Function, live []bool) {
	joined := w.blocks.live[fn]
	if joined == nil {
		w.blocks.live[fn] = slices.Clone(live)
		return
	}
	for i, on := range live {
		joined[i] = joined[i] || on
	}
}

func (w *reachWalk) noteDead(fn *ssa.Function, block int) {
	if w.blocks.why[fn] == nil {
		w.blocks.why[fn] = map[int][]*reachWhy{}
	}
	list := w.blocks.why[fn][block]
	if !slices.ContainsFunc(list, func(why *reachWhy) bool { return why.fn == w.why.fn && why.block == w.why.block }) {
		w.blocks.why[fn][block] = append(list, w.why)
	}
}

type reachSiteBlock struct {
	site  end
	fn    *ssa.Function
	block int
}

func (r *reachResult) reachSiteBlocks() []reachSiteBlock {
	var out []reachSiteBlock
	holders := map[string]bool{}
	for _, w := range r.worlds {
		for _, key := range w.endFunctions {
			holders[key] = true
		}
		for _, call := range w.calls {
			site, ok := w.site(call.Pos(), call.Parent().String())
			if !ok {
				continue
			}
			if _, isEnd := w.endFunctions[site]; !isEnd {
				continue
			}
			out = append(out, reachSiteBlock{site, call.Parent(), call.Block().Index})
		}
	}
	for _, w := range r.worlds {
		for fn, node := range w.graph.Nodes {
			if fn == nil || !holders[functionKey(fn)] {
				continue
			}
			for _, edge := range node.In {
				if c, ok := w.directCaller(fn, edge); ok {
					site := end{File: c.File, Line: c.Line, Col: c.Col, Symbol: c.Symbol}
					out = append(out, reachSiteBlock{site, edge.Caller.Func, edge.Site.Block().Index})
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b reachSiteBlock) int {
		return cmp.Or(cmp.Compare(a.site.File, b.site.File), cmp.Compare(a.site.Line, b.site.Line), cmp.Compare(a.site.Col, b.site.Col),
			cmp.Compare(a.site.Symbol, b.site.Symbol), cmp.Compare(a.site.Expr, b.site.Expr), cmp.Compare(a.block, b.block))
	})
	return slices.CompactFunc(out, func(a, b reachSiteBlock) bool { return a.site == b.site && a.fn == b.fn && a.block == b.block })
}

type reachDeadSite struct {
	fn   *ssa.Function
	line int
	whys []*reachWhy
}

func (r *reachResult) deadSites(p *reachProgramOf, sites []reachSiteBlock) map[string][]reachDeadSite {
	out := map[string][]reachDeadSite{}
	type line struct {
		fn   *ssa.Function
		line int
	}
	runs := map[line]bool{}
	for i := 0; i < len(sites); {
		j := i
		for j < len(sites) && sites[j].site == sites[i].site {
			j++
		}
		group := sites[i:j]
		i = j
		fn := group[0].fn
		var whys []*reachWhy
		dead := p.runs(fn)
		for _, s := range group {
			live := p.blocks.live[s.fn]
			closed := p.blocks.why[s.fn][s.block]
			if !dead || s.fn != fn || live == nil || live[s.block] || len(closed) == 0 {
				dead = false
				break
			}
			for _, why := range closed {
				if !slices.Contains(whys, why) {
					whys = append(whys, why)
				}
			}
		}
		if !dead {
			runs[line{fn, group[0].site.Line}] = true
			continue
		}
		for _, symbol := range r.reachSymbols(fn) {
			out[symbol] = append(out[symbol], reachDeadSite{fn, group[0].site.Line, whys})
		}
	}
	for symbol, list := range out {
		list = slices.DeleteFunc(list, func(d reachDeadSite) bool { return runs[line{d.fn, d.line}] })
		if len(list) == 0 {
			delete(out, symbol)
		} else {
			out[symbol] = list
		}
	}
	return out
}

func (r *reachResult) reachSiteMark(dead []reachDeadSite) reachUnsettled {
	slices.SortStableFunc(dead, func(a, b reachDeadSite) int { return cmp.Compare(a.line, b.line) })
	out := reachUnsettled{ProgramSettled: true}
	var order []string
	lines := map[string][]string{}
	closing := map[string][]*reachWhy{}
	for _, site := range dead {
		if slices.Contains(out.Lines, site.line) {
			continue
		}
		out.Lines = append(out.Lines, site.line)
		var key []string
		for _, why := range site.whys {
			key = append(key, fmt.Sprintf("%p", why))
		}
		k := strings.Join(key, " ")
		if lines[k] == nil {
			order = append(order, k)
			closing[k] = site.whys
		}
		lines[k] = append(lines[k], fmt.Sprint(site.line))
	}
	name := reachShortName(dead[0].fn)
	parts := make([]string, 0, len(order))
	for i, k := range order {
		whys := closing[k]
		at := strings.Join(lines[k], ", ")
		if len(whys) == 1 {
			mark := r.reachMarkOf(whys[0], func(branch reachFileLine, in string) string {
				return fmt.Sprintf("this program runs %s, but not its line %s, which is only in a side of the if at %s:%d (in %s) that no path here takes", name, at, branch.File, branch.Line, in)
			}, "on every path here")
			if i == 0 {
				out.Branch, out.SetAt = mark.Branch, mark.SetAt
			}
			parts = append(parts, mark.SettledWhy)
			continue
		}
		ifs := make([]string, 0, len(whys))
		for j, why := range whys {
			mark := r.reachMarkOf(why, func(branch reachFileLine, in string) string {
				return fmt.Sprintf("the if at %s:%d (in %s)", branch.File, branch.Line, in)
			}, "on some paths here")
			if i == 0 && j == 0 {
				out.Branch, out.SetAt = mark.Branch, mark.SetAt
			}
			ifs = append(ifs, mark.SettledWhy)
		}
		parts = append(parts, fmt.Sprintf("this program runs %s, but not its line %s: on each path here one of these ifs closes the side it is in: %s", name, at, strings.Join(ifs, "; ")))
	}
	out.SettledWhy = strings.Join(parts, "; ")
	return out
}

func (p *reachProgramOf) stepDead(s reachStep) bool {
	var blocks []int
	for _, b := range s.fn.Blocks {
		for _, ins := range b.Instrs {
			if pos := ins.Pos(); pos >= s.from && pos < s.to {
				blocks = append(blocks, b.Index)
				break
			}
		}
	}
	if len(blocks) == 0 {
		return false
	}
	if !p.runs(s.fn) {
		return true
	}
	live := p.blocks.live[s.fn]
	if live == nil {
		return false
	}
	return !slices.ContainsFunc(blocks, func(b int) bool { return live[b] })
}

func reachStartRuns(programs []*reachProgramOf, production map[string]bool, holder *ssa.Function, steps []reachStep) bool {
	for _, p := range programs {
		if production[p.entry.Name] && p.runs(holder) && !slices.ContainsFunc(steps, p.stepDead) {
			return true
		}
	}
	return false
}
