package main

import (
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

const cobraPkg = "github.com/spf13/cobra"

type entryPoint struct {
	name   string
	binary string
	prog   string
	from   end
	to     end
	how    string
	fn     *ssa.Function
	bare   bool
}

const agentLegionBinary = "legion"

func agentProgramOf(binary, dir, name string) string {
	if binary == agentLegionBinary {
		return name
	}
	return dir
}

type cobraCommand struct {
	alloc *ssa.Alloc
	use   string
	entry *ssa.Function
	how   string
}

type cobraEdge struct {
	parent, child *ssa.Alloc
	ctx           *ssa.Function
}

func isCobraCommand(t types.Type) bool {
	if p, ok := t.Underlying().(*types.Pointer); ok {
		t = p.Elem()
	}
	named, ok := types.Unalias(t).(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == cobraPkg && named.Obj().Name() == "Command"
}

func fieldIndex(t types.Type, name string) int {
	if p, ok := t.Underlying().(*types.Pointer); ok {
		t = p.Elem()
	}
	st, ok := t.Underlying().(*types.Struct)
	if !ok {
		return -1
	}
	for i := range st.NumFields() {
		if st.Field(i).Name() == name {
			return i
		}
	}
	return -1
}

func (w *world) receivers() []entryPoint {
	ix := w.agentIndex()
	commands := map[*ssa.Alloc]*cobraCommand{}
	var order []*ssa.Alloc
	var edges, roots []cobraEdge
	for _, fn := range ix.funcs {
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				if a, ok := ins.(*ssa.Alloc); ok && isCobraCommand(a.Type()) {
					commands[a] = w.readCommand(a)
					order = append(order, a)
				}
				call, ok := ins.(ssa.CallInstruction)
				if !ok {
					continue
				}
				f, _ := callTarget(call.Common())
				if packagePath(f) != cobraPkg || receiver(f) != "Command" {
					continue
				}
				switch f.Name() {
				case "AddCommand":
					edges = append(edges, w.cobraCalls(call, true)...)
				case "Execute", "ExecuteC", "ExecuteContext", "ExecuteContextC":
					roots = append(roots, w.cobraCalls(call, false)...)
				}
			}
		}
	}
	interest := map[*ssa.Function]bool{}
	for _, e := range append(slices.Clone(edges), roots...) {
		interest[e.ctx] = true
	}
	for _, m := range ix.findMains() {
		interest[m.main] = true
	}
	ix.reachBinaries(interest)
	var out []entryPoint
	for _, m := range ix.findMains() {
		in := func(fn *ssa.Function) bool { return slices.Contains(ix.binaries[fn], m.name) }
		children := map[*ssa.Alloc][]*ssa.Alloc{}
		for _, e := range edges {
			if in(e.ctx) && !slices.Contains(children[e.parent], e.child) {
				children[e.parent] = append(children[e.parent], e.child)
			}
		}
		var rootAllocs []*ssa.Alloc
		for _, e := range roots {
			if in(e.ctx) && !slices.Contains(rootAllocs, e.parent) {
				rootAllocs = append(rootAllocs, e.parent)
			}
		}
		if len(rootAllocs) == 0 {
			if site, ok := w.functionSite(m.main.Pos(), m.main.String(), m.main); ok {
				out = append(out, entryPoint{name: m.name, binary: m.name, prog: agentProgramOf(m.name, m.dir, m.name), from: site, to: site, fn: m.main, bare: true,
					how: "main of " + m.dir + ", which runs no cobra command"})
			}
			continue
		}
		var walk func(a *ssa.Alloc, words []string, seen []*ssa.Alloc)
		walk = func(a *ssa.Alloc, words []string, seen []*ssa.Alloc) {
			if slices.Contains(seen, a) {
				return
			}
			cmd := commands[a]
			if cmd == nil {
				return
			}
			if cmd.entry != nil {
				from, fok := w.nodeSite(a.Parent(), a.Pos(), a.Parent().String())
				to, tok := w.handler(cmd.entry)
				if fok && tok {
					name := strings.Join(append([]string{m.name}, words...), " ")
					prog := agentProgramOf(m.name, m.dir, name)
					out = append(out, entryPoint{name: name, binary: m.name, prog: prog, from: from, to: to, fn: cmd.entry,
						how: "cobra command " + strconvQuote(name) + " of " + m.dir + cmd.how})
					ix.noteEntryArgs(cmd.entry, prog)
				}
			}
			for _, child := range children[a] {
				c := commands[child]
				if c == nil || c.use == "" {
					continue
				}
				walk(child, append(slices.Clone(words), c.use), append(slices.Clone(seen), a))
			}
		}
		for _, root := range rootAllocs {
			walk(root, nil, nil)
		}
	}
	return out
}

func (ix *agentIndex) noteEntryArgs(fn *ssa.Function, prog string) {
	if ix.entryArgs == nil {
		ix.entryArgs = map[*ssa.Parameter]string{}
	}
	for k := len(fn.Params) - 1; k >= 0; k-- {
		p := fn.Params[k]
		s, ok := p.Type().Underlying().(*types.Slice)
		if !ok || !isString(s.Elem()) {
			continue
		}
		if was, seen := ix.entryArgs[p]; seen && was != prog {
			prog = ""
		}
		ix.entryArgs[p] = prog
		return
	}
}

func strconvQuote(s string) string { return "\"" + s + "\"" }

func (w *world) readCommand(a *ssa.Alloc) *cobraCommand {
	r := w.reader(nil)
	cmd := &cobraCommand{alloc: a}
	if i := fieldIndex(a.Type(), "Use"); i >= 0 {
		var uses []string
		for _, v := range localField(a, i) {
			for _, p := range r.str(vb{v, nil}) {
				if s, ok := p.constant(); ok && strings.TrimSpace(s) != "" {
					uses = append(uses, strings.Fields(s)[0])
				}
			}
		}
		slices.Sort(uses)
		if uses = slices.Compact(uses); len(uses) == 1 {
			cmd.use = uses[0]
		}
	}
	for _, field := range []string{"RunE", "Run"} {
		i := fieldIndex(a.Type(), field)
		if i < 0 {
			continue
		}
		for _, v := range localField(a, i) {
			if fn, how := r.entry(vb{v, nil}); fn != nil {
				cmd.entry, cmd.how = fn, how
				return cmd
			}
		}
	}
	return cmd
}

func (r *reader) entry(b vb) (*ssa.Function, string) {
	switch v := peel(b.v).(type) {
	case *ssa.Function:
		return v, ""
	case *ssa.MakeClosure:
		fn, _ := v.Fn.(*ssa.Function)
		return fn, ""
	case *ssa.Call:
		if callee := v.Common().StaticCallee(); callee != nil {
			for _, arg := range v.Common().Args {
				if _, ok := arg.Type().Underlying().(*types.Signature); !ok {
					continue
				}
				for _, target := range r.funcValues(vb{arg, b.e}, 2) {
					if fn, _ := r.entry(target); fn != nil {
						return fn, "; the run function is the one passed to " + shortFunc(callee)
					}
				}
			}
		}
	}
	for _, target := range r.funcValues(b, 3) {
		if fn, how := r.entry(target); fn != nil {
			return fn, how
		}
	}
	return nil, ""
}

func (w *world) cobraCalls(call ssa.CallInstruction, add bool) []cobraEdge {
	ix := w.agentIndex()
	args := call.Common().Args
	if len(args) == 0 {
		return nil
	}
	var out []cobraEdge
	var visit func(chain []ssa.CallInstruction)
	visit = func(chain []ssa.CallInstruction) {
		fn := call.Parent()
		root := fn
		if len(chain) > 0 {
			root = chain[len(chain)-1].Parent()
		}
		e := chainEnv(fn, chain)
		r := w.reader(root)
		parents, pdep := r.commandOrigins(vb{args[0], e}, root)
		var children []*ssa.Alloc
		var cdep bool
		if add && len(args) > 1 {
			for _, item := range r.elements(vb{args[1], e}) {
				found, dep := r.commandOrigins(item, root)
				children = append(children, found...)
				cdep = cdep || dep
			}
		}
		if (pdep || cdep) && len(chain) < 4 {
			sites := ix.callers(root)
			if len(sites) > 0 && len(sites) <= liftCallers {
				for _, site := range sites {
					if !slices.Contains(chain, site) {
						visit(append(slices.Clone(chain), site))
					}
				}
				return
			}
		}
		for _, p := range parents {
			if !add {
				out = append(out, cobraEdge{parent: p, ctx: root})
				continue
			}
			for _, c := range children {
				out = append(out, cobraEdge{parent: p, child: c, ctx: root})
			}
		}
	}
	visit(nil)
	return out
}

func (r *reader) commandOrigins(b vb, root *ssa.Function) ([]*ssa.Alloc, bool) {
	var out []*ssa.Alloc
	dep := false
	var visit func(b vb, depth int)
	visit = func(b vb, depth int) {
		v := peel(b.v)
		if x, ok := b.e.lookup(v); ok {
			visit(x, depth)
			return
		}
		if a, ok := v.(*ssa.Alloc); ok && isCobraCommand(a.Type()) {
			if !slices.Contains(out, a) {
				out = append(out, a)
			}
			return
		}
		if p, ok := v.(*ssa.Parameter); ok && p.Parent() == root {
			dep = true
			return
		}
		if depth == 0 {
			return
		}
		leave, ok := r.enter(vb{v, b.e})
		if !ok {
			return
		}
		defer leave()
		from, _, ok := r.flow(vb{v, b.e})
		if !ok {
			return
		}
		for _, f := range from {
			visit(f, depth-1)
		}
	}
	visit(b, 12)
	return out, dep
}

func (r *reader) elements(b vb) []vb {
	v := peel(b.v)
	if x, ok := b.e.lookup(v); ok {
		return r.elements(x)
	}
	leave, ok := r.enter(vb{v, b.e})
	if !ok {
		return nil
	}
	defer leave()
	switch v := v.(type) {
	case *ssa.Slice:
		if a, ok := v.X.(*ssa.Alloc); ok {
			var out []vb
			for _, ref := range referrers(a) {
				if addr, ok := ref.(*ssa.IndexAddr); ok {
					for _, use := range referrers(addr) {
						if st, ok := use.(*ssa.Store); ok && st.Addr == addr {
							out = append(out, vb{st.Val, b.e})
						}
					}
				}
			}
			return out
		}
		return r.elements(vb{v.X, b.e})
	case *ssa.Call:
		if builtin, ok := v.Common().Value.(*ssa.Builtin); ok && builtin.Name() == "append" && len(v.Common().Args) == 2 {
			return append(r.elements(vb{v.Common().Args[0], b.e}), r.elements(vb{v.Common().Args[1], b.e})...)
		}
	case *ssa.Parameter:
		if v.Parent() == r.root {
			return []vb{{v, b.e}}
		}
	}
	from, _, ok := r.flow(vb{v, b.e})
	if !ok {
		return nil
	}
	var out []vb
	for _, f := range from {
		out = append(out, r.elements(f)...)
	}
	return out
}
