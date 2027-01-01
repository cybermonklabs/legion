package main

import (
	"go/token"
	"go/types"
	"path"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"

	"golang.org/x/tools/go/ssa"
)

type program struct {
	dir       string
	reachable map[*ssa.Function]bool
}

func (w *world) programs() []program {
	if cached, ok := programCache.Load(w); ok {
		return cached.([]program)
	}
	var roots [][]*ssa.Function
	var dirs []string
	seen := map[*ssa.Package]bool{}
	for _, fn := range w.httpOrderedFunctions() {
		pkg := fn.Pkg
		if pkg == nil || seen[pkg] || pkg.Pkg.Name() != "main" {
			continue
		}
		seen[pkg] = true
		main := pkg.Func("main")
		if main == nil {
			continue
		}
		f, ok := w.files[w.fset.File(main.Pos())]
		if !ok {
			continue
		}
		set := []*ssa.Function{main}
		if init := pkg.Func("init"); init != nil {
			set = append(set, init)
		}
		roots = append(roots, set)
		dirs = append(dirs, path.Dir(f.name))
	}
	out := make([]program, len(roots))
	var wg sync.WaitGroup
	limit := make(chan struct{}, max(1, runtime.GOMAXPROCS(0)/2))
	for i := range roots {
		wg.Add(1)
		go func() {
			defer wg.Done()
			limit <- struct{}{}
			defer func() { <-limit }()
			out[i] = program{dir: dirs[i], reachable: reachFrom(roots[i])}
		}()
	}
	wg.Wait()
	sort.Slice(out, func(a, b int) bool { return out[a].dir < out[b].dir })
	programCache.Store(w, out)
	return out
}

func reachFrom(roots []*ssa.Function) map[*ssa.Function]bool {
	reach := map[*ssa.Function]bool{}
	converted := map[string]bool{}
	var queue []*ssa.Function
	push := func(fn *ssa.Function) {
		if fn != nil && !reach[fn] {
			reach[fn] = true
			queue = append(queue, fn)
		}
	}
	for _, fn := range roots {
		push(fn)
	}
	for len(queue) > 0 {
		fn := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				if call, ok := ins.(ssa.CallInstruction); ok {
					push(call.Common().StaticCallee())
				}
				if mi, ok := ins.(*ssa.MakeInterface); ok {
					t := mi.X.Type()
					key := typesString(t)
					if !converted[key] {
						converted[key] = true
						for _, m := range methodsOf(fn.Prog, t) {
							push(m)
						}
					}
				}
				var ops [8]*ssa.Value
				for _, op := range ins.Operands(ops[:0]) {
					if op == nil || *op == nil {
						continue
					}
					switch v := (*op).(type) {
					case *ssa.Function:
						push(v)
					case *ssa.MakeClosure:
						if f, ok := v.Fn.(*ssa.Function); ok {
							push(f)
						}
					}
				}
			}
		}
	}
	return reach
}

func methodsOf(prog *ssa.Program, t types.Type) []*ssa.Function {
	var out []*ssa.Function
	mset := prog.MethodSets.MethodSet(t)
	for i := range mset.Len() {
		sel := mset.At(i)
		if sel.Obj().(*types.Func).Type().(*types.Signature).TypeParams().Len() > 0 {
			continue
		}
		if fn := prog.MethodValue(sel); fn != nil {
			out = append(out, fn)
		}
	}
	return out
}

func typesString(t types.Type) string { return types.TypeString(t, nil) }

var programCache sync.Map

func (w *world) functionSet() map[*ssa.Function]bool {
	set := map[*ssa.Function]bool{}
	var add func(*ssa.Function)
	add = func(fn *ssa.Function) {
		if fn == nil || set[fn] {
			return
		}
		set[fn] = true
		for _, anon := range fn.AnonFuncs {
			add(anon)
		}
	}
	for _, fn := range w.functions {
		add(fn)
		if fn != nil && fn.Pkg != nil {
			add(fn.Pkg.Func("init"))
		}
	}
	for _, c := range w.calls {
		add(c.Parent())
	}
	return set
}

func (w *world) servedBy(fns []*ssa.Function) []string {
	var dirs []string
	for _, p := range w.programs() {
		for _, fn := range fns {
			if p.reachable[fn] && !slices.Contains(dirs, p.dir) {
				dirs = append(dirs, p.dir)
			}
		}
	}
	return dirs
}

var tableMountCache sync.Map

func (w *world) tableMounts(pkg string) []*ssa.Function {
	key := struct {
		w   *world
		pkg string
	}{w, pkg}
	if cached, ok := tableMountCache.Load(key); ok {
		return cached.([]*ssa.Function)
	}
	var out []*ssa.Function
	for _, call := range w.calls {
		f, args := callTarget(call.Common())
		if f == nil || (f.Name() != "Handle" && f.Name() != "HandleFunc") || len(args) != 2 || call.Parent().Pkg == nil || call.Parent().Pkg.Pkg.Path() != pkg {
			continue
		}
		if readsField(args[0], "Pattern", 4) && !slices.Contains(out, call.Parent()) {
			out = append(out, call.Parent())
		}
	}
	tableMountCache.Store(key, out)
	return out
}

func readsField(v ssa.Value, name string, depth int) bool {
	if depth == 0 || v == nil {
		return false
	}
	switch x := unaddress(peel(v)).(type) {
	case *ssa.BinOp:
		return readsField(x.X, name, depth-1) || readsField(x.Y, name, depth-1)
	case *ssa.FieldAddr:
		if st, ok := x.X.Type().Underlying().(*types.Pointer); ok {
			if s, ok := st.Elem().Underlying().(*types.Struct); ok {
				return s.Field(x.Field).Name() == name
			}
		}
	case *ssa.Field:
		if s, ok := x.X.Type().Underlying().(*types.Struct); ok {
			return s.Field(x.Field).Name() == name
		}
	}
	return false
}

func isUpgrade(f *types.Func) bool {
	pkg := packagePath(f)
	switch {
	case pkg == "github.com/gorilla/websocket":
		return receiver(f) == "Upgrader" && f.Name() == "Upgrade"
	case strings.HasSuffix(pkg, "/websocket"):
		return receiver(f) == "" && f.Name() == "Accept"
	}
	return false
}

func (w *world) handlerFuncs(v ssa.Value, depth int) []*ssa.Function {
	if v == nil || depth > 3 {
		return nil
	}
	if fn := function(v); fn != nil {
		return []*ssa.Function{fn}
	}
	switch x := peel(v).(type) {
	case *ssa.Call:
		var out []*ssa.Function
		if fn := x.Common().StaticCallee(); fn != nil {
			out = append(out, fn)
		}
		for _, arg := range x.Common().Args {
			out = append(out, w.handlerFuncs(arg, depth+1)...)
		}
		return out
	case *ssa.UnOp:
		return w.storedHandlers(x)
	}
	return nil
}

type fieldKey struct {
	structType string
	field      int
}

var fieldStoreCache sync.Map

func (w *world) fieldStores() map[fieldKey][]ssa.Value {
	if cached, ok := fieldStoreCache.Load(w); ok {
		return cached.(map[fieldKey][]ssa.Value)
	}
	index := map[fieldKey][]ssa.Value{}
	for _, fn := range w.httpOrderedFunctions() {
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				store, ok := ins.(*ssa.Store)
				if !ok {
					continue
				}
				if addr, ok := store.Addr.(*ssa.FieldAddr); ok {
					key := fieldKey{types.TypeString(addr.X.Type(), nil), addr.Field}
					index[key] = append(index[key], store.Val)
				}
			}
		}
	}
	fieldStoreCache.Store(w, index)
	return index
}

var fieldStoreSiteCache sync.Map

func (w *world) fieldStoreSites() map[fieldKey][]*ssa.Store {
	if cached, ok := fieldStoreSiteCache.Load(w); ok {
		return cached.(map[fieldKey][]*ssa.Store)
	}
	index := map[fieldKey][]*ssa.Store{}
	for _, fn := range w.httpOrderedFunctions() {
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				if store, ok := ins.(*ssa.Store); ok {
					if addr, ok := store.Addr.(*ssa.FieldAddr); ok {
						key := fieldKey{types.TypeString(addr.X.Type(), nil), addr.Field}
						index[key] = append(index[key], store)
					}
				}
			}
		}
	}
	fieldStoreSiteCache.Store(w, index)
	return index
}

func concreteValues(stored []ssa.Value) []ssa.Value {
	var out []ssa.Value
	seen := map[ssa.Value]bool{}
	var visit func(v ssa.Value)
	visit = func(v ssa.Value) {
		if seen[v] {
			return
		}
		seen[v] = true
		switch x := v.(type) {
		case *ssa.Phi:
			for _, edge := range x.Edges {
				visit(edge)
			}
		case *ssa.Const:
			if !x.IsNil() {
				out = append(out, x)
			}
		default:
			out = append(out, x)
		}
	}
	for _, v := range stored {
		visit(v)
	}
	return out
}

func (w *world) storedHandlers(load *ssa.UnOp) []*ssa.Function {
	addr, ok := load.X.(*ssa.FieldAddr)
	if !ok || load.Op != token.MUL {
		return nil
	}
	var out []*ssa.Function
	for _, v := range concreteValues(w.fieldStores()[fieldKey{types.TypeString(addr.X.Type(), nil), addr.Field}]) {
		mi, ok := v.(*ssa.MakeInterface)
		if !ok {
			continue
		}
		if fn := function(mi.X); fn != nil {
			out = append(out, fn)
			continue
		}
		prog := load.Parent().Prog
		sel := prog.MethodSets.MethodSet(mi.X.Type()).Lookup(nil, "ServeHTTP")
		if sel == nil {
			continue
		}
		if fn := prog.MethodValue(sel); fn != nil && !slices.Contains(out, fn) {
			out = append(out, fn)
		}
	}
	return out
}
