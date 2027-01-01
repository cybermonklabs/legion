package main

import (
	"go/token"
	"go/types"
	"slices"
	"strings"
	"sync"

	"golang.org/x/tools/go/ssa"
)

const inProcessPrefix = "in-process:"

func (w *world) listTexts(v ssa.Value) ([]string, bool) {
	load, ok := peel(v).(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return nil, false
	}
	ia, ok := load.X.(*ssa.IndexAddr)
	if !ok {
		return nil, false
	}
	items := w.listItems(ia.X)
	if items == nil {
		return nil, false
	}
	if k, isConst := intConst(ia.Index); isConst {
		if k < 0 || k >= int64(len(items)) {
			return nil, false
		}
		items = items[k : k+1]
	}
	var out []string
	for _, item := range items {
		s, ok := w.text(item)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

func (w *world) listItems(x ssa.Value) []ssa.Value {
	var g *ssa.Global
	switch t := x.(type) {
	case *ssa.UnOp:
		if t.Op == token.MUL {
			g, _ = t.X.(*ssa.Global)
		}
	case *ssa.Global:
		g = t
	}
	if g == nil {
		return nil
	}
	stores := w.globalStores()[g]
	if len(stores) != 1 {
		return nil
	}
	switch val := stores[0].Val.(type) {
	case *ssa.Slice:
		return w.sliceItems(val)
	case *ssa.UnOp:
		if a, ok := val.X.(*ssa.Alloc); ok && val.Op == token.MUL {
			return arrayItems(a)
		}
	}
	return nil
}

func (w *world) inProcessMux(call ssa.CallInstruction) string {
	c := call.Common()
	if c.IsInvoke() || len(c.Args) == 0 {
		return ""
	}
	origins := w.muxOrigins(c.Args[0], 0)
	if len(origins) == 0 {
		return ""
	}
	var servers []string
	seen := map[ssa.Value]bool{}
	for _, made := range origins {
		if !w.staysInProcess(made, 0, seen, &servers) {
			return ""
		}
	}
	if len(servers) == 0 {
		return ""
	}
	slices.Sort(servers)
	return inProcessPrefix + strings.Join(slices.Compact(servers), " or ")
}

func (w *world) muxOrigins(v ssa.Value, depth int) []*ssa.Call {
	if v == nil || depth > 8 {
		return nil
	}
	v = peel(v)
	if stored := capturedValue(v); stored != nil {
		v = peel(stored)
	}
	switch x := v.(type) {
	case *ssa.Call:
		if f, _ := callTarget(x.Common()); f != nil && packagePath(f) == "net/http" && f.Name() == "NewServeMux" {
			return []*ssa.Call{x}
		}
		g := x.Common().StaticCallee()
		if g == nil || len(g.Blocks) == 0 {
			return nil
		}
		var out []*ssa.Call
		for _, value := range returned(g) {
			origins := w.muxOrigins(value, depth+1)
			if origins == nil {
				return nil
			}
			out = append(out, origins...)
		}
		return out
	case *ssa.Parameter:
		node := w.graph.Nodes[x.Parent()]
		i := slices.Index(x.Parent().Params, x)
		if node == nil || len(node.In) == 0 || i < 0 {
			return nil
		}
		var out []*ssa.Call
		for _, edge := range node.In {
			c := edge.Site.Common()
			if c.IsInvoke() || i >= len(c.Args) {
				return nil
			}
			origins := w.muxOrigins(c.Args[i], depth+1)
			if origins == nil {
				return nil
			}
			out = append(out, origins...)
		}
		return out
	}
	return nil
}

func (w *world) staysInProcess(v ssa.Value, depth int, seen map[ssa.Value]bool, servers *[]string) bool {
	if depth > 8 {
		return false
	}
	if seen[v] {
		return true
	}
	seen[v] = true
	refs := v.Referrers()
	if refs == nil {
		return false
	}
	for _, ref := range *refs {
		switch r := ref.(type) {
		case *ssa.DebugRef:
		case *ssa.BinOp:
			if r.Op != token.EQL && r.Op != token.NEQ {
				return false
			}
		case *ssa.Return:
			node := w.graph.Nodes[r.Parent()]
			if node == nil || len(r.Results) != 1 {
				return false
			}
			for _, edge := range node.In {
				result := edge.Site.Value()
				if result == nil || !w.staysInProcess(result, depth+1, seen, servers) {
					return false
				}
			}
		case *ssa.Store:
			fa, ok := r.Addr.(*ssa.FieldAddr)
			if !ok || r.Val != v {
				return false
			}
			for _, load := range w.fieldLoads()[fieldKey{types.TypeString(fa.X.Type(), nil), fa.Field}] {
				if !w.staysInProcess(load, depth+1, seen, servers) {
					return false
				}
			}
		case *ssa.MakeInterface:
			if !w.staysInProcess(r, depth+1, seen, servers) {
				return false
			}
		case ssa.CallInstruction:
			c := r.Common()
			if c.IsInvoke() {
				if c.Value != v || c.Method.Name() != "ServeHTTP" || slices.Contains(c.Args, v) {
					return false
				}
				*servers = append(*servers, r.Parent().String())
				continue
			}
			g := c.StaticCallee()
			if g == nil {
				return false
			}
			for j, arg := range c.Args {
				if arg != v {
					continue
				}
				if j == 0 && g.Signature.Recv() != nil && receiver(funcObject(g)) == "ServeMux" {
					switch g.Name() {
					case "ServeHTTP":
						*servers = append(*servers, r.Parent().String())
					case "Handle", "HandleFunc", "Handler":
					default:
						return false
					}
					continue
				}
				if len(g.Blocks) == 0 || j >= len(g.Params) || !w.staysInProcess(g.Params[j], depth+1, seen, servers) {
					return false
				}
			}
		default:
			return false
		}
	}
	return true
}

func funcObject(fn *ssa.Function) *types.Func {
	f, _ := fn.Object().(*types.Func)
	return f
}

var fieldLoadCache sync.Map

func (w *world) fieldLoads() map[fieldKey][]ssa.Value {
	if cached, ok := fieldLoadCache.Load(w); ok {
		return cached.(map[fieldKey][]ssa.Value)
	}
	index := map[fieldKey][]ssa.Value{}
	for _, fn := range w.httpOrderedFunctions() {
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				load, ok := ins.(*ssa.UnOp)
				if !ok || load.Op != token.MUL {
					continue
				}
				if fa, ok := load.X.(*ssa.FieldAddr); ok {
					key := fieldKey{types.TypeString(fa.X.Type(), nil), fa.Field}
					index[key] = append(index[key], load)
				}
			}
		}
	}
	fieldLoadCache.Store(w, index)
	return index
}

func (w *world) looksUpByName(fn *ssa.Function, pattern ssa.Value) bool {
	for _, b := range fn.Blocks {
		for _, ins := range b.Instrs {
			lookup, ok := ins.(*ssa.Lookup)
			if !ok || lookup.Index != pattern {
				continue
			}
			if m, ok := lookup.X.(*ssa.MakeMap); ok && keyedByRoute(m) {
				return true
			}
		}
	}
	return false
}

func keyedByRoute(m *ssa.MakeMap) bool {
	updated := false
	for _, ref := range *m.Referrers() {
		switch r := ref.(type) {
		case *ssa.MapUpdate:
			fields := keyFields(r.Key)
			if r.Map != m || !slices.Contains(fields, "Method") || !slices.Contains(fields, "Pattern") {
				return false
			}
			updated = true
		case *ssa.Lookup, *ssa.DebugRef:
		default:
			return false
		}
	}
	return updated
}

func keyFields(v ssa.Value) []string {
	switch x := v.(type) {
	case *ssa.BinOp:
		if x.Op == token.ADD {
			return append(keyFields(x.X), keyFields(x.Y)...)
		}
	case *ssa.Field:
		if st, ok := x.X.Type().Underlying().(*types.Struct); ok {
			return []string{st.Field(x.Field).Name()}
		}
	case *ssa.UnOp:
		if fa, ok := x.X.(*ssa.FieldAddr); ok && x.Op == token.MUL {
			if st, ok := fa.X.Type().Underlying().(*types.Pointer).Elem().Underlying().(*types.Struct); ok {
				return []string{st.Field(fa.Field).Name()}
			}
		}
	}
	return nil
}

func tableHandler(routes []route, r route) *end {
	shape, ok := shapeOf(r.method, r.path)
	if !ok {
		return nil
	}
	var found *end
	for _, other := range routes {
		if other.inProcess != "" || other.handler == nil || other.path == "" {
			continue
		}
		if s, ok := shapeOf(other.method, other.path); !ok || s.name() != shape.name() {
			continue
		}
		if found != nil && (found.File != other.handler.File || found.Line != other.handler.Line || found.Symbol != other.handler.Symbol) {
			return nil
		}
		found = other.handler
	}
	return found
}
