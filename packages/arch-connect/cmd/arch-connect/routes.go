package main

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/ssa"
)

func structs(fn *ssa.Function, typeName string) map[ssa.Value]map[string]ssa.Value {
	result := map[ssa.Value]map[string]ssa.Value{}
	for _, b := range fn.Blocks {
		for _, ins := range b.Instrs {
			store, ok := ins.(*ssa.Store)
			if !ok {
				continue
			}
			field, ok := store.Addr.(*ssa.FieldAddr)
			if !ok || namedType(field.X.Type()) != typeName {
				continue
			}
			st := field.X.Type().Underlying().(*types.Pointer).Elem().Underlying().(*types.Struct)
			name := st.Field(field.Field).Name()
			if result[field.X] == nil {
				result[field.X] = map[string]ssa.Value{}
			}
			if _, exists := result[field.X][name]; exists {
				result[field.X][name] = nil
			} else {
				result[field.X][name] = store.Val
			}
		}
	}
	return result
}

func returned(fn *ssa.Function) []ssa.Value {
	var out []ssa.Value
	for _, b := range fn.Blocks {
		if r, ok := b.Instrs[len(b.Instrs)-1].(*ssa.Return); ok && len(r.Results) == 1 {
			out = append(out, r.Results[0])
		}
	}
	return out
}

func unaddress(v ssa.Value) ssa.Value {
	if x, ok := v.(*ssa.UnOp); ok && x.Op == token.MUL {
		return x.X
	}
	return v
}

func (w *world) dispatchRoutes(call ssa.CallInstruction, args []ssa.Value) []route {
	at, ok := w.callSite(call)
	if !ok || len(args) != 1 {
		return nil
	}
	f, _ := callTarget(call.Common())
	var fields map[string]ssa.Value
	var versionNames []string
	switch f.Name() {
	case "declareRow":
		versionNames = []string{"apiV1", "apiV2"}
		if builder := function(args[0]); builder != nil {
			if values := returned(builder); len(values) == 1 {
				fields = structs(builder, "routeRow")[unaddress(values[0])]
			}
		}
		if v, ok := fields["Versions"].(*ssa.Const); ok {
			if only, ok := f.Pkg().Scope().Lookup("OnlyV2").(*types.Const); ok && constant.Compare(only.Val(), token.EQL, v.Value) {
				versionNames = []string{"apiV2"}
			}
		}
	case "declareRoute":
		versionNames = []string{""}
		fields = structs(call.Parent(), "routeDecl")[unaddress(args[0])]
	}
	method, _ := w.text(fields["Method"])
	path, pathOK := w.text(fields["Pattern"])
	if _, written := fields["Pattern"]; !written && method != "" {
		pathOK = true
	}
	h, factory := w.routeHandler(fields["Handler"])
	mount := w.tableMounts(dispatchAPI)
	if method == "" || !pathOK || path == "" && versionNames[0] == "" {
		return []route{{registration: at, detail: f.FullName(), mounts: mount, value: fields["Handler"]}}
	}
	paths := []string{path}
	detail := f.FullName() + " feeds the Dispatch route table"
	var hook types.Type
	if f.Name() == "declareRoute" && httpIsTrue(fields["TestHook"]) {
		hook = args[0].Type()
		detail += httpTestHookDetail
		if v2, ok := w.httpTestHookV2(f.Pkg(), path); ok && v2 != path {
			paths = append(paths, v2)
		}
	}
	var out []route
	for _, v := range versionNames {
		prefix := ""
		if v != "" {
			var ok bool
			prefix, ok = w.versionPrefix(f.Pkg(), v)
			if !ok {
				out = append(out, route{registration: at, detail: "Dispatch API route version could not be resolved", mounts: mount, value: fields["Handler"]})
				continue
			}
		}
		for _, p := range paths {
			out = append(out, route{method: method, path: prefix + p, registration: at, handler: h, factory: factory, detail: detail, group: prefix, mounts: mount, value: fields["Handler"], httpHook: hook})
		}
	}
	return out
}

func (w *world) versionPrefix(pkg *types.Package, name string) (string, bool) {
	obj, _ := pkg.Scope().Lookup("versionPrefix").(*types.Func)
	version, ok := pkg.Scope().Lookup(name).(*types.Const)
	fn := w.functions[obj]
	if !ok || fn == nil || len(fn.Params) != 1 {
		return "", false
	}
	block := fn.Blocks[0]
	for range len(fn.Blocks) {
		switch x := block.Instrs[len(block.Instrs)-1].(type) {
		case *ssa.Return:
			if len(x.Results) == 1 {
				return w.text(x.Results[0])
			}
		case *ssa.Jump:
			block = block.Succs[0]
			continue
		case *ssa.If:
			cmp, ok := x.Cond.(*ssa.BinOp)
			if !ok || cmp.X != fn.Params[0] || (cmp.Op != token.EQL && cmp.Op != token.NEQ) {
				return "", false
			}
			value, ok := cmp.Y.(*ssa.Const)
			if !ok || value.Value == nil {
				return "", false
			}
			matches := constant.Compare(version.Val(), cmp.Op, value.Value)
			if matches {
				block = block.Succs[0]
			} else {
				block = block.Succs[1]
			}
			continue
		}
		break
	}
	return "", false
}

func indexedSource(v ssa.Value) ssa.Value {
	return findIndexedSource(v, make(map[ssa.Value]bool))
}

func findIndexedSource(v ssa.Value, seen map[ssa.Value]bool) ssa.Value {
	if v == nil || seen[v] {
		return nil
	}
	seen[v] = true
	switch v := unaddress(peel(v)).(type) {
	case *ssa.Field:
		return findIndexedSource(v.X, seen)
	case *ssa.FieldAddr:
		return findIndexedSource(v.X, seen)
	case *ssa.IndexAddr:
		return v.X
	case *ssa.Index:
		return v.X
	case *ssa.Alloc:
		if values := directStores(v); len(values) == 1 {
			return findIndexedSource(values[0], seen)
		}
	case *ssa.Call:
		return findIndexedSource(v.Common().Value, seen)
	}
	return nil
}

func (w *world) muxTable(c ssa.CallInstruction, at end) []route {
	_, args := callTarget(c.Common())
	src := indexedSource(args[0])
	if src == nil {
		return nil
	}
	slice, ok := src.Type().Underlying().(*types.Slice)
	if !ok {
		return nil
	}
	var builders []*ssa.Function
	switch src := src.(type) {
	case *ssa.Call:
		if fn := src.Common().StaticCallee(); fn != nil {
			builders = append(builders, fn)
		}
	case *ssa.Parameter:
		node := w.graph.Nodes[c.Parent()]
		if node == nil {
			return nil
		}
		i := slices.Index(c.Parent().Params, src)
		if i < 0 {
			return nil
		}
		for _, edge := range node.In {
			args := edge.Site.Common().Args
			if len(args) <= i {
				return nil
			}
			call, ok := args[i].(*ssa.Call)
			if !ok {
				return nil
			}
			if fn := call.Common().StaticCallee(); fn != nil {
				builders = append(builders, fn)
			}
		}
	}
	read := w.httpTableRead(c, args[0])
	notes := w.httpReadNotes(c, read)
	var rows []route
	seen := map[*ssa.Function]bool{}
	for _, builder := range builders {
		if seen[builder] {
			continue
		}
		seen[builder] = true
		fieldsByAddress := structs(builder, namedType(slice.Elem()))
		members, why := read.members(w, builder)
		if why != "" {
			rows = append(rows, w.httpOpenRead(c, at, why))
			continue
		}
		for _, value := range members {
			addr := unaddress(value)
			fields := fieldsByAddress[addr]
			path, ok := w.text(fields["path"])
			if !ok {
				path, ok = w.text(fields["pattern"])
			}
			if !ok {
				continue
			}
			method, path := muxPattern(path)
			handler, factory := w.routeHandler(args[1])
			handlerValue := args[1]
			if indexedSource(args[1]) == src {
				handler, factory = w.routeHandler(fields["handler"])
				handlerValue = fields["handler"]
			}
			if fn := function(fields["handler"]); fn != nil && indexedSource(args[1]) == src {
				if values := returned(fn); len(values) == 1 {
					if h, f := w.routeHandler(values[0]); h != nil {
						handler, factory = h, f
					}
				}
			}
			p := w.fset.PositionFor(addr.Pos(), false)
			where := at.File
			if f, ok := w.files[w.fset.File(addr.Pos())]; ok {
				where = f.name
			}
			rows = append(rows, route{method: method, path: path, handler: handler, factory: factory, registration: at, detail: fmt.Sprintf("table entry in %s (%s:%d)", builder.Name(), where, p.Line), mounts: []*ssa.Function{c.Parent()}, value: handlerValue, httpNotes: notes, httpFields: fields})
		}
	}
	return rows
}

func directStores(value ssa.Value) []ssa.Value {
	var out []ssa.Value
	if refs := value.Referrers(); refs != nil {
		for _, ref := range *refs {
			if s, ok := ref.(*ssa.Store); ok && s.Addr == value {
				out = append(out, s.Val)
			}
		}
	}
	return out
}

func sliceMembers(values []ssa.Value) []ssa.Value {
	seen := map[ssa.Value]bool{}
	var members []ssa.Value
	for len(values) > 0 {
		value := values[0]
		values = values[1:]
		if seen[value] {
			continue
		}
		seen[value] = true
		switch value := value.(type) {
		case *ssa.Phi:
			values = append(values, value.Edges...)
		case *ssa.Call:
			if b, ok := value.Common().Value.(*ssa.Builtin); ok && b.Name() == "append" {
				values = append(values, value.Common().Args...)
			}
		case *ssa.Slice:
			if value.Low != nil || value.High != nil || value.Max != nil {
				continue
			}
			alloc, ok := value.X.(*ssa.Alloc)
			if !ok {
				continue
			}
			for _, ref := range *alloc.Referrers() {
				index, ok := ref.(*ssa.IndexAddr)
				if !ok {
					continue
				}
				if items := directStores(index); len(items) == 1 {
					members = append(members, items[0])
				} else if len(items) == 0 {
					members = append(members, index)
				}
			}
		}
	}
	return members
}
