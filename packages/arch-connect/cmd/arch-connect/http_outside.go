package main

import (
	"cmp"
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"net"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

var httpLocalSuffixes = []string{"localhost", "local", "internal", "test", "example", "invalid", "svc", "lan", "home", "arpa"}

func httpOutsideHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.Trim(host, "[]"), ".")
	if ip := net.ParseIP(host); ip != nil {
		return !ip.IsLoopback() && !ip.IsUnspecified()
	}
	dot := strings.LastIndexByte(host, '.')
	if dot < 0 {
		return false
	}
	if slices.Contains(httpLocalSuffixes, strings.ToLower(host[dot+1:])) {
		return false
	}
	for _, name := range []string{"example.com", "example.net", "example.org"} {
		if host == name || strings.HasSuffix(host, "."+name) {
			return false
		}
	}
	return true
}

func httpHostOf(raw string) string {
	_, after, _ := strings.Cut(raw, "://")
	host, _, _ := strings.Cut(after, "/")
	return host
}

func httpOutsideTo(host string, base *urlPart) (any, string) {
	service := httpServiceOfHost(host)
	thing := httpThingEnd{"outside|" + service}
	if base == nil {
		return thing, host + " is a server outside the loaded Go code: " + service
	}
	override := base.httpOverride
	if override == "" {
		override = "a configured URL"
	}
	if base.httpAlways {
		return thing, "by default the URL names " + host + ", a server outside the loaded Go code: " + service +
			"; the default always applies, since the value that would replace it is " + override
	}
	return openEnd{"the URL names " + host + " by default, a server outside the loaded Go code, but the code can replace the default: " +
		override + "; no route of the loaded Go code serves this request"}, ""
}

func (e *urlEval) httpDefaulted(merged []urlPart, alternatives [][]urlPart, values []ssa.Value, f *uframe, depth int) []urlPart {
	if len(merged) != 1 || !merged[0].hole || merged[0].fallback == "" || len(alternatives) != len(values) {
		return merged
	}
	p := merged[0]
	p.httpAlways = true
	var names []string
	for i, v := range values {
		if s, ok := partsText(alternatives[i]); ok && s == p.fallback {
			continue
		}
		unset, name := e.w.httpUnset(v, f, depth+1)
		if name == "" && !unset {
			name = holeText(alternatives[i])
		}
		p.httpAlways = p.httpAlways && unset
		if name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	p.httpOverride = strings.Join(names, ", or ")
	return []urlPart{p}
}

func (w *world) httpUnset(v ssa.Value, f *uframe, depth int) (bool, string) {
	return w.httpUnsetSeen(v, f, depth, map[*ssa.Phi]bool{})
}

func (w *world) httpUnsetSeen(v ssa.Value, f *uframe, depth int, seen map[*ssa.Phi]bool) (bool, string) {
	v, f = bind(v, f)
	if depth > evalDepth {
		return false, "a value too deep to follow"
	}
	switch x := v.(type) {
	case *ssa.Const:
		if x.Value == nil || (x.Value.Kind() == constant.String && constant.StringVal(x.Value) == "") {
			return true, ""
		}
	case *ssa.Phi:
		if seen[x] {
			return true, ""
		}
		seen[x] = true
		var names []string
		for _, edge := range x.Edges {
			unset, name := w.httpUnsetSeen(edge, f, depth+1, seen)
			if !unset {
				return false, name
			}
			if name != "" && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
		return true, strings.Join(names, ", ")
	case *ssa.UnOp, *ssa.Field:
		if key, name, exported, ok := httpFieldOf(x); ok {
			return w.httpFieldUnset(key, name, exported)
		}
	}
	return false, ""
}

func httpFieldOf(v ssa.Value) (fieldKey, string, bool, bool) {
	var structType types.Type
	var index int
	switch x := v.(type) {
	case *ssa.UnOp:
		addr, ok := x.X.(*ssa.FieldAddr)
		if !ok || x.Op != token.MUL {
			return fieldKey{}, "", false, false
		}
		structType, index = addr.X.Type(), addr.Field
	case *ssa.Field:
		structType, index = types.NewPointer(x.X.Type()), x.Field
	default:
		return fieldKey{}, "", false, false
	}
	ptr, ok := structType.Underlying().(*types.Pointer)
	if !ok {
		return fieldKey{}, "", false, false
	}
	st, ok := ptr.Elem().Underlying().(*types.Struct)
	if !ok || index >= st.NumFields() {
		return fieldKey{}, "", false, false
	}
	field := st.Field(index)
	return fieldKey{types.TypeString(structType, nil), index}, "field " + field.Name() + " of " + namedType(structType), field.Exported(), true
}

func (w *world) httpFieldUnset(key fieldKey, name string, exported bool) (bool, string) {
	if flags := w.httpFlagsOf(key); len(flags) > 0 {
		return false, name + ", set by the flag -" + flags[0].name
	}
	var writes []*ssa.Store
	for _, s := range w.fieldStoreSites()[key] {
		if c, ok := s.Val.(*ssa.Const); ok && (c.Value == nil || (c.Value.Kind() == constant.String && constant.StringVal(c.Value) == "")) {
			continue
		}
		writes = append(writes, s)
	}
	if len(writes) > 0 {
		first := slices.MinFunc(writes, func(a, b *ssa.Store) int { return w.httpPosCompare(a.Pos(), b.Pos()) })
		return false, name + ", which the code sets at " + w.httpPosText(first.Pos(), first.Parent())
	}
	if exported {
		return false, name + ", an exported field that another module or a decoder may set"
	}
	return true, name + ", which no code outside _test.go files writes"
}

func (w *world) httpPosText(pos token.Pos, fn *ssa.Function) string {
	if f, ok := w.files[w.fset.File(pos)]; ok && pos.IsValid() {
		return fmt.Sprintf("%s:%d", f.name, w.fset.PositionFor(pos, false).Line)
	}
	return fn.String()
}

func (w *world) httpPosCompare(a, b token.Pos) int {
	name := func(p token.Pos) string {
		if f, ok := w.files[w.fset.File(p)]; ok {
			return f.name
		}
		return ""
	}
	if c := strings.Compare(name(a), name(b)); c != 0 {
		return c
	}
	return cmp.Compare(w.fset.PositionFor(a, false).Offset, w.fset.PositionFor(b, false).Offset)
}

func (w *world) httpUnixDial(c clientCall) (string, bool) {
	args := c.site.Common().Args
	if len(args) == 0 {
		return "", false
	}
	return w.httpUnixDialOf(args[0], 0)
}

func (w *world) httpUnixDialOf(v ssa.Value, depth int) (string, bool) {
	if depth > 2 {
		return "", false
	}
	if load, ok := v.(*ssa.UnOp); ok {
		v = load.X
	}
	alloc, ok := v.(*ssa.Alloc)
	if !ok {
		return "", false
	}
	for _, ref := range *alloc.Referrers() {
		if store, ok := ref.(*ssa.Store); ok && store.Addr == alloc {
			if at, ok := w.httpUnixDialOf(store.Val, depth+1); ok {
				return at, true
			}
			continue
		}
		fa, ok := ref.(*ssa.FieldAddr)
		if !ok {
			continue
		}
		ptr, ok := fa.X.Type().Underlying().(*types.Pointer)
		if !ok {
			continue
		}
		st, ok := ptr.Elem().Underlying().(*types.Struct)
		if !ok {
			continue
		}
		name := st.Field(fa.Field).Name()
		for _, use := range *fa.Referrers() {
			store, ok := use.(*ssa.Store)
			if !ok || store.Addr != fa {
				continue
			}
			switch name {
			case "NetDial", "NetDialContext", "Dial", "DialContext":
				if at, ok := w.httpDialsUnix(store.Val); ok {
					return at, true
				}
			case "Transport":
				val := store.Val
				if mi, ok := val.(*ssa.MakeInterface); ok {
					val = mi.X
				}
				if at, ok := w.httpUnixDialOf(val, depth+1); ok {
					return at, true
				}
			}
		}
	}
	return "", false
}

func (w *world) httpDialsUnix(v ssa.Value) (string, bool) {
	var fn *ssa.Function
	switch x := v.(type) {
	case *ssa.MakeClosure:
		fn, _ = x.Fn.(*ssa.Function)
	case *ssa.Function:
		fn = x
	}
	if fn == nil {
		return "", false
	}
	for _, b := range fn.Blocks {
		for _, ins := range b.Instrs {
			call, ok := ins.(ssa.CallInstruction)
			if !ok {
				continue
			}
			callee := call.Common().StaticCallee()
			if callee == nil {
				continue
			}
			obj, _ := callee.Object().(*types.Func)
			if packagePath(obj) != "net" {
				continue
			}
			args := call.Common().Args
			network := -1
			switch {
			case receiver(obj) == "Dialer" && obj.Name() == "DialContext":
				network = 2
			case receiver(obj) == "Dialer" && obj.Name() == "Dial":
				network = 1
			case receiver(obj) == "" && (obj.Name() == "Dial" || obj.Name() == "DialTimeout"):
				network = 0
			}
			if network < 0 || network >= len(args) {
				continue
			}
			if k, ok := args[network].(*ssa.Const); ok && k.Value != nil && k.Value.Kind() == constant.String && constant.StringVal(k.Value) == "unix" {
				return positionOf(w, call), true
			}
		}
	}
	return "", false
}
