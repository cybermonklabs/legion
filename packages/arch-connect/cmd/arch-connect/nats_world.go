package main

import (
	"cmp"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"
	"sync"

	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

var natsFileSet = token.NewFileSet()

var (
	natsFilesMu sync.Mutex
	natsFiles   = map[*token.File]sourceFile{}
)

func (w *world) natsSourceFile(pos token.Pos) (sourceFile, bool) {
	tf := w.fset.File(pos)
	if f, ok := w.files[tf]; ok {
		return f, true
	}
	natsFilesMu.Lock()
	defer natsFilesMu.Unlock()
	f, ok := natsFiles[tf]
	return f, ok
}

func natsSortedFunctions(prog *ssa.Program) []*ssa.Function {
	type keyed struct {
		fn        *ssa.Function
		file      string
		line, col int
		name      string
	}
	all := ssautil.AllFunctions(prog)
	list := make([]keyed, 0, len(all))
	for fn := range all {
		at := prog.Fset.Position(fn.Pos())
		list = append(list, keyed{fn, at.Filename, at.Line, at.Column, fn.String() + "\x00" + fn.Synthetic})
	}
	slices.SortFunc(list, func(a, b keyed) int {
		return cmp.Or(strings.Compare(a.file, b.file), cmp.Compare(a.line, b.line), cmp.Compare(a.col, b.col), strings.Compare(a.name, b.name))
	})
	fns := make([]*ssa.Function, len(list))
	for i, k := range list {
		fns[i] = k.fn
	}
	return fns
}

func natsOwnProgram(w *world) *ssa.Program {
	for obj, fn := range w.functions {
		if fn.Object() == obj {
			return fn.Prog
		}
	}
	return nil
}

func natsCompilationWorlds(worlds []*world) []*world {
	natsFilesMu.Lock()
	for _, w := range worlds {
		maps.Copy(natsFiles, w.files)
	}
	natsFilesMu.Unlock()
	boxing := natsBoxingOf(worlds)
	if len(worlds) < 2 {
		natsBoxingMu.Lock()
		for _, w := range worlds {
			natsBoxings[w] = boxing
		}
		natsBoxingMu.Unlock()
		return worlds
	}
	bodies := map[string]*ssa.Function{}
	globals := map[ssa.Value][]*ssa.Store{}
	for _, w := range worlds {
		maps.Copy(globals, w.globals)
		for obj, fn := range w.functions {
			if len(fn.Blocks) > 0 && strings.HasPrefix(packagePath(obj), "github.com/sjawhar/envoy/") {
				bodies[obj.FullName()] = fn
			}
		}
	}
	linked := make([]*world, 0, len(worlds))
	for _, w := range worlds {
		local := *w
		local.functions = maps.Clone(w.functions)
		local.globals = globals
		for fn := range w.graph.Nodes {
			if fn == nil || len(fn.Blocks) != 0 {
				continue
			}
			if obj, ok := fn.Object().(*types.Func); ok {
				if body := bodies[obj.FullName()]; body != nil {
					local.functions[obj] = body
				}
			}
		}
		linked = append(linked, &local)
	}
	natsBoxingMu.Lock()
	for _, w := range linked {
		natsBoxings[w] = boxing
	}
	natsBoxingMu.Unlock()
	return linked
}

type natsBoxing struct {
	callable map[string]bool
}

var (
	natsBoxingMu sync.Mutex
	natsBoxings  = map[*world]*natsBoxing{}
)

func (w *world) natsBoxing() *natsBoxing {
	natsBoxingMu.Lock()
	defer natsBoxingMu.Unlock()
	return natsBoxings[w]
}

func natsBoxingOf(worlds []*world) *natsBoxing {
	b := &natsBoxing{callable: map[string]bool{}}
	type natsWorldBoxes struct {
		prog    *ssa.Program
		boxed   []types.Type
		outside []types.Type
	}
	keys := map[[2]string]bool{}
	var all []natsWorldBoxes
	for _, w := range worlds {
		var box natsWorldBoxes
		repo := map[*types.Package]bool{}
		box.prog = natsOwnProgram(w)
		for _, fn := range w.functions {
			if _, ok := w.files[w.fset.File(fn.Pos())]; ok && fn.Pkg != nil {
				repo[fn.Pkg.Pkg] = true
			}
		}
		if box.prog == nil {
			continue
		}
		seen := map[types.Type]bool{}
		for _, fn := range natsSortedFunctions(box.prog) {
			for _, block := range fn.Blocks {
				for _, ins := range block.Instrs {
					made, ok := ins.(*ssa.MakeInterface)
					if !ok {
						continue
					}
					if named, ok := types.Unalias(made.Type()).(*types.Named); ok && named.Obj().Pkg() != nil && !repo[named.Obj().Pkg()] && !seen[named] {
						if _, ok := named.Underlying().(*types.Interface); ok {
							seen[named] = true
							box.outside = append(box.outside, named)
							if named.TypeParams().Len() == 0 {
								keys[[2]string{named.Obj().Pkg().Path(), named.Obj().Name()}] = true
							}
						}
					}
					if concrete := made.X.Type(); !seen[concrete] {
						seen[concrete] = true
						box.boxed = append(box.boxed, concrete)
					}
				}
			}
		}
		all = append(all, box)
	}
	for _, box := range all {
		outside := slices.Clone(box.outside)
		for key := range keys {
			if pkg := box.prog.ImportedPackage(key[0]); pkg != nil {
				if name, ok := pkg.Pkg.Scope().Lookup(key[1]).(*types.TypeName); ok && !slices.ContainsFunc(outside, func(t types.Type) bool { return types.Identical(t, name.Type()) }) {
					outside = append(outside, name.Type())
				}
			}
		}
		for _, t := range outside {
			iface, ok := t.Underlying().(*types.Interface)
			if !ok {
				continue
			}
			for _, concrete := range box.boxed {
				if !types.Implements(concrete, iface) {
					continue
				}
				set := types.NewMethodSet(concrete)
				for i := range iface.NumMethods() {
					m := iface.Method(i)
					if sel := set.Lookup(m.Pkg(), m.Name()); sel != nil {
						if f, ok := sel.Obj().(*types.Func); ok {
							b.callable[f.Origin().FullName()] = true
						}
					}
				}
			}
		}
	}
	return b
}
