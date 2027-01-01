package main

import (
	"cmp"
	"fmt"
	"go/token"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

type reachWhy struct {
	fn     *ssa.Function
	block  *ssa.BasicBlock
	bound  reachConstants
	fields *reachFieldSets
}

func (w *reachWalk) settle() {
	closed := w.closed
	w.closed = nil
	slices.SortStableFunc(closed, func(a, b reachTask) int {
		return cmp.Or(cmp.Compare(a.fn.String(), b.fn.String()), cmp.Compare(a.bound.key(), b.bound.key()))
	})
	w.settling = true
	var operands []*ssa.Value
	for _, task := range closed {
		live := reachLive(task.fn, task.bound, w.fields)
		read := make([]bool, len(task.fn.Blocks))
		for _, b := range task.fn.Blocks {
			if !live[b.Index] {
				continue
			}
			shut, _, decided := reachDecided(task.fn, task.bound, w.fields, b)
			if !decided || live[shut.Index] || read[shut.Index] {
				continue
			}
			w.why = &reachWhy{task.fn, b, task.bound, w.fields}
			for stack := []*ssa.BasicBlock{shut}; len(stack) > 0; {
				d := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if live[d.Index] || read[d.Index] {
					continue
				}
				read[d.Index] = true
				w.noteDead(task.fn, d.Index)
				operands = w.read(task.fn, nil, d, operands)
				stack = append(stack, d.Succs...)
			}
			w.run()
		}
	}
	w.settling, w.why = false, nil
}

type reachFileLine struct {
	File string `json:"file"`
	Line int    `json:"line"`
}

type reachUnsettled struct {
	ProgramSettled bool           `json:"program_settled"`
	SettledWhy     string         `json:"settled_why"`
	Branch         reachFileLine  `json:"branch"`
	SetAt          *reachFileLine `json:"set_at,omitempty"`
	Lines          []int          `json:"lines,omitempty"`
}

func (r *reachResult) reachFileLineOf(fn *ssa.Function, pos token.Pos) reachFileLine {
	position := fn.Prog.Fset.Position(pos)
	for _, w := range r.worlds {
		if w.fset == fn.Prog.Fset {
			if f, ok := w.files[w.fset.File(pos)]; ok {
				return reachFileLine{f.name, position.Line}
			}
		}
	}
	return reachFileLine{position.Filename, position.Line}
}

func reachShortName(fn *ssa.Function) string {
	name := fn.String()
	if pkg := functionOrigin(fn).Pkg; pkg != nil {
		name = strings.ReplaceAll(name, pkg.Pkg.Path()+".", pkg.Pkg.Name()+".")
	}
	return name
}

func (r *reachResult) reachUnsettledOf(why *reachWhy) reachUnsettled {
	return r.reachMarkOf(why, func(branch reachFileLine, in string) string {
		return fmt.Sprintf("runs in this program only through a side of the if at %s:%d (in %s) that no path here takes", branch.File, branch.Line, in)
	}, "on every path here")
}

func (r *reachResult) reachMarkOf(why *reachWhy, side func(branch reachFileLine, in string) string, paths string) reachUnsettled {
	fn, b := why.fn, why.block
	cond := b.Instrs[len(b.Instrs)-1].(*ssa.If).Cond
	branch := r.reachFileLineOf(fn, reachBranchPos(fn, b))
	out := reachUnsettled{Branch: branch}
	words := side(branch, reachShortName(fn))
	if why.fields != nil {
		if _, read, ok := why.fields.decide(fn, why.bound, cond); ok {
			_, key, name, _ := r.graph.fieldRead(cond)
			values := why.fields.possible(key, read.Type())
			zero := values[0].value.ExactString()
			if len(values) == 1 {
				out.SettledWhy = fmt.Sprintf("%s: its condition reads %s, a field no code in this program sets, so it is always %s", words, name, zero)
				return out
			}
			set := make([]string, 0, len(values)-1)
			for _, value := range values[1:] {
				set = append(set, value.value.ExactString())
			}
			first := values[1]
			at := r.reachFileLineOf(first.in, first.at)
			out.SetAt = &at
			out.SettledWhy = fmt.Sprintf("%s: its condition reads %s, which is %s unless set, and this program sets it only to %s (%s, %s:%d)", words, name, zero, strings.Join(set, ", "), reachShortName(first.in), at.File, at.Line)
			return out
		}
	}
	name, leaf := reachReads(cond)
	if name == "" {
		value, _ := reachConstantOf(fn, why.bound, cond)
		out.SettledWhy = fmt.Sprintf("%s: its condition is the constant %s in this build", words, value.value.ExactString())
		return out
	}
	value, ok := reachConstantOf(fn, why.bound, leaf)
	if !ok {
		out.SettledWhy = fmt.Sprintf("%s: its condition reads %s, which a caller %s sets to a constant", words, name, paths)
		return out
	}
	out.SettledWhy = fmt.Sprintf("%s: its condition reads %s, which is %s %s", words, name, value.value.ExactString(), paths)
	if value.in != nil {
		at := r.reachFileLineOf(value.in, value.at)
		out.SetAt = &at
		out.SettledWhy += fmt.Sprintf(", as %s passes it (%s:%d)", reachShortName(value.in), at.File, at.Line)
	}
	return out
}
