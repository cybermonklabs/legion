package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ssa"
)

type urlPart struct {
	text         string
	hole         bool
	param        int
	what         string
	opaque       bool
	fallback     string
	httpOverride string
	httpAlways   bool
	choices      [][]urlPart
	origin       string
	httpMadeAt   [][]ssa.CallInstruction
	structParam  bool
	structIndex  int
}

func textPart(s string) urlPart { return urlPart{text: s, param: -1} }
func holePart(what string) urlPart {
	return urlPart{hole: true, param: -1, what: what}
}
func opaquePart(what string) urlPart {
	return urlPart{hole: true, param: -1, what: what, opaque: true}
}

const evalDepth = 32

type uframe struct {
	params map[ssa.Value]ubind
}

type ubind struct {
	value ssa.Value
	frame *uframe
}

type urlEval struct {
	w         *world
	root      *ssa.Function
	budget    int
	active    map[ubind]bool
	facts     []string
	fields    map[fieldKey]bool
	httpClimb *ssa.Function
}

func (w *world) urlEval(root *ssa.Function) *urlEval {
	return &urlEval{w: w, root: root, budget: 4000, active: map[ubind]bool{}, fields: map[fieldKey]bool{}}
}

func (e *urlEval) parts(v ssa.Value, f *uframe, depth int) []urlPart {
	if v == nil || e.budget <= 0 || depth > evalDepth {
		return []urlPart{opaquePart("a value too deep to follow")}
	}
	if f != nil {
		if bound, ok := f.params[v]; ok {
			return e.parts(bound.value, bound.frame, depth)
		}
	}
	key := ubind{v, f}
	if e.active[key] {
		return []urlPart{opaquePart("a value that depends on itself")}
	}
	e.budget--
	e.active[key] = true
	defer delete(e.active, key)
	if stored := capturedValue(peel(v)); stored != nil {
		return e.parts(stored, f, depth+1)
	}
	if stored, sf, ok := httpLoaded(peel(v), f); ok {
		return e.parts(stored, sf, depth+1)
	}
	if held, hf, ok := httpHeld(peel(v), f); ok {
		return e.parts(held, hf, depth+1)
	}
	if path, ok := e.httpGuardedRequestPath(peel(v)); ok {
		return []urlPart{textPart(path)}
	}
	if call, ok := peel(v).(*ssa.Call); ok {
		if or, ok := e.httpCmpOr(call.Common(), f, depth); ok {
			return or
		}
	}
	switch x := peel(v).(type) {
	case *ssa.Const:
		if x.Value == nil {
			if basic, ok := x.Type().Underlying().(*types.Basic); ok && basic.Info()&types.IsString != 0 {
				return []urlPart{textPart("")}
			}
			return []urlPart{holePart("a zero value")}
		}
		switch x.Value.Kind() {
		case constant.String:
			return []urlPart{textPart(constant.StringVal(x.Value))}
		case constant.Int:
			return []urlPart{textPart(x.Value.ExactString())}
		}
	case *ssa.BinOp:
		if x.Op == token.ADD {
			if n, ok := e.w.nodes[x.Pos()].(*ast.BinaryExpr); ok {
				e.noteConstants(n.X)
				e.noteConstants(n.Y)
			}
			return append(e.parts(x.X, f, depth+1), e.parts(x.Y, f, depth+1)...)
		}
	case *ssa.Phi:
		var alternatives [][]urlPart
		for _, edge := range x.Edges {
			alternatives = append(alternatives, beforeQuery(e.parts(edge, f, depth+1)))
		}
		merged := oneOf(alternatives, "one of several values that differ", fmt.Sprintf("%p/%p", x, f))
		return e.httpDefaulted(merged, alternatives, x.Edges, f, depth)
	case *ssa.Parameter:
		if guarded, ok := e.w.guardedPath(x); ok {
			return guarded
		}
		if x.Parent() == e.root {
			for i, p := range e.root.Params {
				if p == x {
					return []urlPart{{hole: true, param: i, what: "parameter " + x.Name() + " of " + e.root.String()}}
				}
			}
		}
		if p, ok := e.httpEnclosingParam(x, depth); ok {
			return p
		}
		return []urlPart{holePart("parameter " + x.Name() + " of " + x.Parent().String())}
	case *ssa.Convert:
		if basic, ok := x.Type().Underlying().(*types.Basic); ok && basic.Info()&types.IsString != 0 {
			return e.parts(x.X, f, depth+1)
		}
	case *ssa.Call:
		return e.callParts(x.Common(), 0, f, depth)
	case *ssa.Extract:
		if call, ok := x.Tuple.(*ssa.Call); ok {
			return e.callParts(call.Common(), x.Index, f, depth)
		}
	case *ssa.UnOp, *ssa.Global, *ssa.FieldAddr, *ssa.Field, *ssa.Alloc:
		if s, ok := e.w.text(x); ok {
			e.noteConstant(x)
			return []urlPart{textPart(s)}
		}
		if p, ok := e.elementField(x, f, depth); ok {
			return p
		}
		if p, ok := e.fieldValue(x); ok {
			return p
		}
	}
	return []urlPart{holePart(e.describe(v))}
}

func (e *urlEval) fieldValue(v ssa.Value) ([]urlPart, bool) {
	var structType types.Type
	var index int
	switch x := v.(type) {
	case *ssa.UnOp:
		addr, ok := x.X.(*ssa.FieldAddr)
		if !ok || x.Op != token.MUL {
			return nil, false
		}
		structType, index = addr.X.Type(), addr.Field
	case *ssa.Field:
		structType, index = types.NewPointer(x.X.Type()), x.Field
	default:
		return nil, false
	}
	ptr, ok := structType.Underlying().(*types.Pointer)
	if !ok {
		return nil, false
	}
	st, ok := ptr.Elem().Underlying().(*types.Struct)
	if !ok || index >= st.NumFields() || st.Field(index).Exported() {
		return nil, false
	}
	key := fieldKey{types.TypeString(structType, nil), index}
	stores := e.w.fieldStoreSites()[key]
	flags := e.w.httpFlagsOf(key)
	if e.fields[key] || len(stores)+len(flags) == 0 || len(stores) > 8 {
		return nil, false
	}
	e.fields[key] = true
	defer delete(e.fields, key)
	what := "field " + st.Field(index).Name() + " of " + namedType(structType)
	var alternatives [][]urlPart
	for _, s := range stores {
		sub := &urlEval{w: e.w, root: s.Parent(), budget: 500, active: map[ubind]bool{}, fields: e.fields}
		alternatives = append(alternatives, sub.parts(s.Val, nil, 0))
	}
	for _, fl := range flags {
		alternatives = append(alternatives, []urlPart{httpFlagPart(fl, what)})
	}
	if len(stores) == 0 && len(flags) == 1 {
		return alternatives[0], true
	}
	merged := oneOf(alternatives, what+" takes several values that differ", "")
	if s, ok := partsText(merged); ok {
		return []urlPart{textPart(s)}, true
	}
	if len(merged) == 1 && merged[0].hole && merged[0].fallback != "" {
		p := holePart(what + " (by default " + merged[0].fallback + ")")
		p.fallback = merged[0].fallback
		p.httpAlways, p.httpOverride = merged[0].httpAlways, merged[0].httpOverride
		if len(stores)+len(flags) > 1 {
			p.httpAlways, p.httpOverride = false, what+", which the code sets in more than one place"
		}
		return []urlPart{p}, true
	}
	if slices.ContainsFunc(merged, func(p urlPart) bool { return !p.hole }) && !anyOpaque(merged) {
		return detached(merged), true
	}
	if reason, ok := e.httpFieldFilled(v, stores, flags, alternatives); ok {
		return []urlPart{holePart(reason)}, true
	}
	return nil, false
}

func anyOpaque(parts []urlPart) bool {
	return slices.ContainsFunc(parts, func(p urlPart) bool {
		return p.opaque || slices.ContainsFunc(p.choices, anyOpaque)
	})
}

func detached(parts []urlPart) []urlPart {
	out := slices.Clone(parts)
	for i := range out {
		out[i].param = -1
		if len(out[i].choices) > 0 {
			choices := make([][]urlPart, len(out[i].choices))
			for k, c := range out[i].choices {
				choices[k] = detached(c)
			}
			out[i].choices = choices
		}
	}
	return out
}

func capturedValue(v ssa.Value) ssa.Value {
	load, ok := v.(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return nil
	}
	alloc, ok := load.X.(*ssa.Alloc)
	if !ok {
		return nil
	}
	return storedOnce(alloc)
}

func storedOnce(alloc *ssa.Alloc) ssa.Value {
	var stored ssa.Value
	for _, ref := range *alloc.Referrers() {
		switch r := ref.(type) {
		case *ssa.Store:
			if r.Addr != alloc || stored != nil {
				return nil
			}
			stored = r.Val
		case *ssa.UnOp, *ssa.DebugRef:
		case *ssa.FieldAddr, *ssa.IndexAddr:
			if !onlyLoaded(r.(ssa.Value)) {
				return nil
			}
		case *ssa.MakeClosure:
			fn, ok := r.Fn.(*ssa.Function)
			if !ok {
				return nil
			}
			for i, b := range r.Bindings {
				if b == alloc && !onlyRead(fn.FreeVars[i]) {
					return nil
				}
			}
		default:
			return nil
		}
	}
	return stored
}

func onlyLoaded(addr ssa.Value) bool {
	for _, ref := range *addr.Referrers() {
		switch r := ref.(type) {
		case *ssa.UnOp:
			if r.Op != token.MUL {
				return false
			}
		case *ssa.FieldAddr, *ssa.IndexAddr:
			if !onlyLoaded(r.(ssa.Value)) {
				return false
			}
		case *ssa.DebugRef:
		default:
			return false
		}
	}
	return true
}

func onlyRead(fv *ssa.FreeVar) bool {
	for _, ref := range *fv.Referrers() {
		switch r := ref.(type) {
		case *ssa.UnOp:
			if r.Op != token.MUL {
				return false
			}
		case *ssa.DebugRef:
		case *ssa.MakeClosure:
			if !httpOnlyReadInside(r, fv) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (e *urlEval) noteConstants(node ast.Expr) {
	tf := e.w.fset.File(node.Pos())
	info := e.w.files[tf].info
	if info == nil {
		return
	}
	ast.Inspect(node, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		c, ok := info.Uses[id].(*types.Const)
		if !ok || c.Pkg() == nil || c.Parent() != c.Pkg().Scope() || c.Val().Kind() != constant.String || !strings.Contains(constant.StringVal(c.Val()), "/") {
			return true
		}
		fact := "constant " + c.Pkg().Path() + "." + c.Name()
		if file, generated := e.w.generatedFile(c); generated {
			fact += " (generated file " + file + ")"
		} else if file != "" {
			fact += " (" + file + ")"
		}
		if !slices.Contains(e.facts, fact) {
			e.facts = append(e.facts, fact)
		}
		return true
	})
}

func (e *urlEval) noteConstant(v ssa.Value) {
	if g, ok := unaddress(v).(*ssa.Global); ok {
		e.facts = append(e.facts, g.Pkg.Pkg.Path()+"."+g.Name())
	}
}

func (e *urlEval) describe(v ssa.Value) string {
	switch x := unaddress(peel(v)).(type) {
	case *ssa.FieldAddr:
		if st, ok := x.X.Type().Underlying().(*types.Pointer); ok {
			if s, ok := st.Elem().Underlying().(*types.Struct); ok {
				return "field " + s.Field(x.Field).Name() + " of " + namedType(x.X.Type())
			}
		}
	case *ssa.Field:
		if s, ok := x.X.Type().Underlying().(*types.Struct); ok {
			return "field " + s.Field(x.Field).Name() + " of " + namedType(x.X.Type())
		}
	case *ssa.Global:
		return "variable " + x.Pkg.Pkg.Path() + "." + x.Name()
	case *ssa.Call:
		if f, _ := callTarget(x.Common()); f != nil {
			return "the result of " + f.FullName()
		}
		return "the result of a dynamic call"
	case *ssa.Extract:
		if call, ok := x.Tuple.(*ssa.Call); ok {
			if f, _ := callTarget(call.Common()); f != nil {
				return "the result of " + f.FullName()
			}
		}
	case *ssa.FreeVar:
		return "a variable a closure captured"
	}
	return "a runtime value"
}

func (e *urlEval) callParts(c *ssa.CallCommon, index int, f *uframe, depth int) []urlPart {
	fn, args := callTarget(c)
	if fn == nil {
		return []urlPart{holePart(e.describeCall(c))}
	}
	if n, ok := e.w.nodes[c.Pos()].(*ast.CallExpr); ok {
		for _, arg := range n.Args {
			e.noteConstants(arg)
		}
	}
	at := func(i int) ssa.Value {
		if i < len(args) {
			return args[i]
		}
		return nil
	}
	whole := func(p []urlPart) []urlPart {
		if index != 0 {
			return []urlPart{holePart("a second result")}
		}
		return p
	}
	switch pkg, name := packagePath(fn), fn.Name(); {
	case pkg == "fmt" && name == "Sprintf":
		return whole(e.sprintf(args, f, depth))
	case pkg == "net/url" && (name == "PathEscape" || name == "QueryEscape"):
		if s, ok := partsText(e.parts(at(0), f, depth+1)); ok {
			if name == "PathEscape" {
				return whole([]urlPart{textPart(url.PathEscape(s))})
			}
			return whole([]urlPart{textPart(url.QueryEscape(s))})
		}
		return whole([]urlPart{holePart("the value " + name + " escapes")})
	case pkg == "strconv" && (name == "Itoa" || name == "FormatInt" || name == "FormatUint" || name == "Quote"):
		if s, ok := partsText(e.parts(at(0), f, depth+1)); ok && name != "Quote" {
			return whole([]urlPart{textPart(s)})
		}
		return whole([]urlPart{holePart("the number strconv." + name + " formats")})
	case pkg == "strings" && (name == "TrimRight" || name == "TrimSuffix" || name == "TrimSpace" || name == "TrimPrefix" || name == "TrimLeft"):
		base := e.parts(at(0), f, depth+1)
		if s, ok := partsText(base); ok {
			cut := ""
			if name != "TrimSpace" {
				var ok bool
				if cut, ok = partsText(e.parts(at(1), f, depth+1)); !ok {
					return whole([]urlPart{holePart("a string trimmed by a runtime value")})
				}
			}
			switch name {
			case "TrimRight":
				s = strings.TrimRight(s, cut)
			case "TrimSuffix":
				s = strings.TrimSuffix(s, cut)
			case "TrimPrefix":
				s = strings.TrimPrefix(s, cut)
			case "TrimLeft":
				s = strings.TrimLeft(s, cut)
			default:
				s = strings.TrimSpace(s)
			}
			return whole([]urlPart{textPart(s)})
		}
		return whole(base)
	case pkg == "strings" && (name == "ReplaceAll" || name == "Replace"):
		return whole(e.replace(args, f, depth))
	case pkg == "net/url" && name == "JoinPath":
		var elems []ssa.Value
		if len(args) == 2 {
			elems = e.w.sliceItems(args[1])
		}
		if index != 0 || elems == nil && len(args) == 2 && !isNilSlice(args[1]) {
			return []urlPart{holePart("url.JoinPath with elements the code builds at run time")}
		}
		return joinParts(e.parts(args[0], f, depth+1), e.partsOf(elems, f, depth))
	case pkg == "path" && name == "Join":
		elems := e.w.sliceItems(at(0))
		if elems == nil {
			return whole([]urlPart{holePart("path.Join with elements the code builds at run time")})
		}
		items := e.partsOf(elems, f, depth)
		if len(items) == 0 {
			return whole([]urlPart{textPart("")})
		}
		return whole(joinParts(items[0], items[1:]))
	case pkg == "net/url" && receiver(fn) == "URL" && name == "String" && len(c.Args) == 1:
		return whole(e.urlValue(c.Args[0], f, depth+1))
	}
	return e.descend(c, index, f, depth)
}

func isNilSlice(v ssa.Value) bool {
	c, ok := v.(*ssa.Const)
	return ok && c.IsNil()
}

func (e *urlEval) partsOf(values []ssa.Value, f *uframe, depth int) [][]urlPart {
	var out [][]urlPart
	for _, v := range values {
		out = append(out, e.parts(v, f, depth+1))
	}
	return out
}

func (e *urlEval) urlValue(v ssa.Value, f *uframe, depth int) []urlPart {
	if v == nil || depth > evalDepth {
		return []urlPart{opaquePart("a URL value too deep to follow")}
	}
	if f != nil {
		if bound, ok := f.params[v]; ok {
			return e.urlValue(bound.value, bound.frame, depth)
		}
	}
	if stored, sf, ok := httpLoaded(peel(v), f); ok {
		return e.urlValue(stored, sf, depth+1)
	}
	if alloc, ok := peel(v).(*ssa.Alloc); ok {
		if parts, ok := e.httpLocalURL(alloc, f, depth); ok {
			return parts
		}
	}
	var call *ssa.CallCommon
	index := 0
	switch x := peel(v).(type) {
	case *ssa.Call:
		call = x.Common()
	case *ssa.Extract:
		if c, ok := x.Tuple.(*ssa.Call); ok {
			call, index = c.Common(), x.Index
		}
	}
	if call == nil || index != 0 {
		return []urlPart{holePart(e.describe(v))}
	}
	fn, args := callTarget(call)
	switch {
	case packagePath(fn) == "net/url" && fn.Name() == "Parse" && len(args) == 1:
		return e.parts(args[0], f, depth+1)
	case packagePath(fn) == "net/url" && receiver(fn) == "URL" && fn.Name() == "JoinPath" && len(call.Args) == 2:
		elems := e.w.sliceItems(call.Args[1])
		if elems == nil {
			return []urlPart{holePart("URL.JoinPath with elements the code builds at run time")}
		}
		return joinParts(e.urlValue(call.Args[0], f, depth+1), e.partsOf(elems, f, depth))
	}
	return []urlPart{holePart(e.describe(v))}
}

func (e *urlEval) descend(c *ssa.CallCommon, index int, f *uframe, depth int) []urlPart {
	fn := c.StaticCallee()
	if depth > evalDepth {
		return []urlPart{opaquePart(e.describeCall(c) + ", built too deep to follow")}
	}
	if fn == nil || len(fn.Blocks) == 0 || len(fn.Params) != len(c.Args) || len(fn.FreeVars) != 0 {
		return []urlPart{holePart(e.describeCall(c))}
	}
	if _, ok := e.w.files[e.w.fset.File(fn.Pos())]; !ok {
		return []urlPart{holePart(e.describeCall(c))}
	}
	local := &uframe{params: map[ssa.Value]ubind{}}
	for i, p := range fn.Params {
		local.params[p] = ubind{c.Args[i], f}
	}
	var alternatives [][]urlPart
	var values []ssa.Value
	for _, block := range fn.Blocks {
		ret, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return)
		if !ok || index >= len(ret.Results) {
			continue
		}
		alternatives = append(alternatives, e.parts(ret.Results[index], local, depth+1))
		values = append(values, ret.Results[index])
	}
	if len(alternatives) == 0 {
		return []urlPart{holePart(e.describeCall(c))}
	}
	merged := oneOf(alternatives, fn.String()+" returns several values that differ", fmt.Sprintf("%p/%p", c, f))
	return e.httpDefaulted(merged, alternatives, values, local, depth)
}

func oneOf(alternatives [][]urlPart, differ, origin string) []urlPart {
	first := alternatives[0]
	same := true
	for _, p := range alternatives[1:] {
		if !sameParts(beforeQuery(first), beforeQuery(p)) {
			same = false
			break
		}
	}
	if same {
		return first
	}
	var fixed []string
	for _, p := range alternatives {
		if !baseLike(p) {
			if origin == "" || len(alternatives) > maxChoices {
				return []urlPart{opaquePart(differ)}
			}
			return []urlPart{choicePart(origin, differ, alternatives)}
		}
		if s, ok := partsText(p); ok && hasScheme(s) && !slices.Contains(fixed, s) {
			fixed = append(fixed, s)
		}
	}
	base := holePart(strings.Replace(strings.TrimPrefix(differ, "one of "), "several values that differ", "one of several base URLs", 1))
	if len(fixed) == 1 {
		base.fallback = fixed[0]
		base.what += " (by default " + fixed[0] + ")"
	}
	return []urlPart{base}
}

func baseLike(parts []urlPart) bool {
	for _, p := range parts {
		if p.hole {
			if p.opaque {
				return false
			}
			continue
		}
		text := p.text
		if _, after, ok := strings.Cut(text, "://"); ok {
			text = after
		}
		if strings.Contains(text, "/") {
			return false
		}
	}
	return true
}

func (e *urlEval) describeCall(c *ssa.CallCommon) string {
	if f, _ := callTarget(c); f != nil {
		return "the result of " + f.FullName()
	}
	return "the result of a dynamic call"
}

func (e *urlEval) sprintf(args []ssa.Value, f *uframe, depth int) []urlPart {
	if len(args) != 2 {
		return []urlPart{holePart("fmt.Sprintf with an unusual signature")}
	}
	format, ok := partsText(e.parts(args[0], f, depth+1))
	if !ok {
		return []urlPart{holePart("fmt.Sprintf with a runtime format")}
	}
	items := e.w.sliceItems(args[1])
	var out []urlPart
	next := 0
	text := strings.Builder{}
	flush := func() {
		if text.Len() > 0 {
			out = append(out, textPart(text.String()))
			text.Reset()
		}
	}
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			text.WriteByte(format[i])
			continue
		}
		j := i + 1
		for j < len(format) && strings.IndexByte("+-# 0123456789.", format[j]) >= 0 {
			j++
		}
		if j < len(format) && format[j] == '[' {
			end := strings.IndexByte(format[j:], ']')
			if end < 0 {
				return []urlPart{holePart("fmt.Sprintf with a malformed format")}
			}
			n, err := strconv.Atoi(format[j+1 : j+end])
			if err != nil {
				return []urlPart{holePart("fmt.Sprintf with a malformed format")}
			}
			next = n - 1
			j += end + 1
		}
		if j >= len(format) {
			return []urlPart{holePart("fmt.Sprintf with a malformed format")}
		}
		verb := format[j]
		i = j
		if verb == '%' {
			text.WriteByte('%')
			continue
		}
		flush()
		if items == nil || next >= len(items) {
			out = append(out, holePart("an argument of fmt.Sprintf"))
			next++
			continue
		}
		item := e.parts(items[next], f, depth+1)
		next++
		switch verb {
		case 's', 'v', 'd':
			out = append(out, item...)
		default:
			out = append(out, holePart(fmt.Sprintf("an argument fmt.Sprintf formats with %%%c", verb)))
		}
	}
	flush()
	return out
}

func (e *urlEval) replace(args []ssa.Value, f *uframe, depth int) []urlPart {
	if len(args) < 3 {
		return []urlPart{holePart("strings.Replace with an unusual signature")}
	}
	s := e.parts(args[0], f, depth+1)
	old, ok := partsText(e.parts(args[1], f, depth+1))
	if !ok || old == "" {
		return []urlPart{holePart("a string replaced at run time")}
	}
	if len(args) == 4 {
		if n, ok := args[3].(*ssa.Const); !ok || n.Value == nil || constant.Sign(n.Value) >= 0 {
			return []urlPart{holePart("strings.Replace with a count")}
		}
	}
	with := e.parts(args[2], f, depth+1)
	var out []urlPart
	for _, p := range s {
		if p.hole {
			out = append(out, p)
			continue
		}
		pieces := strings.Split(p.text, old)
		for i, piece := range pieces {
			if i > 0 {
				out = append(out, with...)
			}
			out = append(out, textPart(piece))
		}
	}
	return out
}

func (w *world) sliceItems(v ssa.Value) []ssa.Value {
	s, ok := v.(*ssa.Slice)
	if !ok || s.Low != nil || s.High != nil || s.Max != nil {
		return nil
	}
	a, ok := s.X.(*ssa.Alloc)
	if !ok {
		return nil
	}
	return arrayItems(a)
}

func arrayItems(a *ssa.Alloc) []ssa.Value {
	array, ok := a.Type().Underlying().(*types.Pointer).Elem().Underlying().(*types.Array)
	if !ok || array.Len() > 64 {
		return nil
	}
	items := make([]ssa.Value, array.Len())
	for _, ref := range *a.Referrers() {
		addr, ok := ref.(*ssa.IndexAddr)
		if !ok {
			continue
		}
		index, ok := addr.Index.(*ssa.Const)
		if !ok {
			return nil
		}
		i, ok := constant.Int64Val(index.Value)
		if !ok || i < 0 || i >= array.Len() {
			return nil
		}
		stores := directStores(addr)
		if len(stores) != 1 || items[i] != nil {
			return nil
		}
		items[i] = stores[0]
	}
	for _, item := range items {
		if item == nil {
			return nil
		}
	}
	return items
}

func joinParts(base []urlPart, elems [][]urlPart) []urlPart {
	out := append([]urlPart{}, base...)
	for _, elem := range elems {
		if len(elem) == 0 {
			continue
		}
		out = append(out, textPart("/"))
		out = append(out, elem...)
	}
	return cleanSlashes(out)
}

func cleanSlashes(parts []urlPart) []urlPart {
	var out []urlPart
	lastSlash := false
	for _, p := range parts {
		if p.hole {
			out = append(out, p)
			lastSlash = false
			continue
		}
		var b strings.Builder
		for i := range len(p.text) {
			c := p.text[i]
			if c == '/' && lastSlash && !strings.HasSuffix(b.String(), ":/") && !(b.Len() == 0 && len(out) > 0 && strings.HasSuffix(out[len(out)-1].text, ":/")) {
				continue
			}
			lastSlash = c == '/'
			b.WriteByte(c)
		}
		out = append(out, textPart(b.String()))
	}
	return out
}

func partsText(parts []urlPart) (string, bool) {
	var b strings.Builder
	for _, p := range parts {
		if p.hole {
			return "", false
		}
		b.WriteString(p.text)
	}
	return b.String(), true
}

func sameParts(a, b []urlPart) bool {
	return renderKey(a) == renderKey(b)
}

func renderKey(parts []urlPart) string {
	var b strings.Builder
	for _, p := range parts {
		if p.hole {
			b.WriteString("\x00")
			b.WriteString(strconv.Itoa(p.param))
			if p.structParam {
				b.WriteString("\x03" + p.what)
			}
			for _, c := range p.choices {
				b.WriteString("\x01" + renderKey(c) + "\x02")
			}
			b.WriteString("\x00")
		} else {
			b.WriteString(p.text)
		}
	}
	return b.String()
}

func beforeQuery(parts []urlPart) []urlPart {
	for i, p := range parts {
		if p.hole {
			continue
		}
		if cut := strings.IndexAny(p.text, "?#"); cut >= 0 {
			out := append([]urlPart{}, parts[:i]...)
			return append(out, textPart(p.text[:cut]))
		}
	}
	return parts
}

func joinText(parts []urlPart) []urlPart {
	var out []urlPart
	for _, p := range parts {
		if n := len(out); n > 0 && !p.hole && !out[n-1].hole {
			out[n-1].text += p.text
			continue
		}
		out = append(out, p)
	}
	return out
}

type clientURL struct {
	scheme, host string
	fallback     string
	segments     []string
	base         []urlPart
	path         []urlPart
	open         string
	httpSocket   string
}

func httpFirstSlash(parts []urlPart) int {
	return slices.IndexFunc(parts, func(p urlPart) bool { return !p.hole && strings.Contains(p.text, "/") })
}

func renderURL(parts []urlPart) clientURL {
	parts = beforeQuery(joinText(parts))
	var u clientURL
	var rest []urlPart
	switch {
	case len(parts) == 0:
		u.open = "the URL is empty"
		return u
	case !parts[0].hole && hasScheme(parts[0].text):
		scheme, after, _ := strings.Cut(parts[0].text, "://")
		u.scheme = scheme
		host, tail, slash := strings.Cut(after, "/")
		if !slash && len(parts) > 1 {
			j := httpFirstSlash(parts[1:])
			if j < 0 || anyOpaque(parts[1:j+1]) {
				u.open = "the host is built at run time"
				u.base = parts
				return u
			}
			j++
			head, tail, _ := strings.Cut(parts[j].text, "/")
			u.base = append(append([]urlPart{}, parts[:j]...), textPart(head))
			rest = append([]urlPart{textPart("/" + tail)}, parts[j+1:]...)
			break
		}
		u.host = host
		rest = append([]urlPart{textPart("/" + tail)}, parts[1:]...)
		if !slash {
			rest = []urlPart{textPart("/")}
		}
	default:
		i := 0
		for i < len(parts) && (parts[i].hole || !strings.Contains(parts[i].text, "/")) {
			i++
		}
		if i == len(parts) {
			u.base = parts
			u.open = "the path is a runtime value"
			return u
		}
		for _, p := range parts[:i] {
			if p.opaque {
				u.base = parts[:i]
				u.open = "part of the path may be " + p.what
				return u
			}
		}
		if i == 1 && parts[0].fallback != "" {
			u.fallback = parts[0].fallback
		}
		head, tail, _ := strings.Cut(parts[i].text, "/")
		if i == 0 && head != "" {
			u.open = "the URL starts with " + strconv.Quote(head) + ", not a path or a scheme"
			return u
		}
		if head != "" {
			u.base = append(append([]urlPart{}, parts[:i]...), textPart(head))
		} else {
			u.base = parts[:i]
		}
		rest = append([]urlPart{textPart("/" + tail)}, parts[i+1:]...)
	}
	u.path = rest
	var seg strings.Builder
	variable := false
	flush := func() {
		if variable {
			u.segments = append(u.segments, "{x}")
		} else {
			u.segments = append(u.segments, seg.String())
		}
		seg.Reset()
		variable = false
	}
	started := false
	for _, p := range rest {
		if p.hole {
			variable = true
			continue
		}
		for i := range len(p.text) {
			if p.text[i] == '/' {
				if started {
					flush()
				}
				started = true
				continue
			}
			seg.WriteByte(p.text[i])
		}
	}
	flush()
	return u
}

func hasScheme(s string) bool {
	for _, scheme := range []string{"http://", "https://", "ws://", "wss://"} {
		if strings.HasPrefix(s, scheme) {
			return true
		}
	}
	return false
}

func (u clientURL) pathText() string {
	return "/" + strings.Join(u.segments, "/")
}

func (u clientURL) pattern() bool {
	for _, s := range u.segments {
		if s == "{x}" {
			return true
		}
	}
	return false
}

func paramHoles(parts []urlPart) []int {
	var out []int
	for _, p := range parts {
		if p.hole && p.param >= 0 {
			out = append(out, p.param)
		}
		for _, c := range p.choices {
			out = append(out, paramHoles(c)...)
		}
	}
	return out
}

func (w *world) generatedFile(obj types.Object) (string, bool) {
	f, ok := w.files[w.fset.File(obj.Pos())]
	if !ok {
		return "", false
	}
	file, err := parser.ParseFile(token.NewFileSet(), f.name, f.text, parser.PackageClauseOnly|parser.ParseComments)
	return f.name, err == nil && ast.IsGenerated(file)
}
