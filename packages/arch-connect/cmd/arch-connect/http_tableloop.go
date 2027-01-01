package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/ssa"
)

const httpStatusGone = 410

type httpRead struct {
	ia    *ssa.IndexAddr
	every bool
	index int64
	open  string
}

func (w *world) httpTableRead(c ssa.CallInstruction, element ssa.Value) httpRead {
	ia := httpIndexing(element, map[ssa.Value]bool{})
	if ia == nil || ia.Parent() != c.Parent() {
		return httpRead{every: true}
	}
	if httpRangeCounter(ia) {
		return httpRead{ia: ia, every: true}
	}
	if k, ok := ia.Index.(*ssa.Const); ok && k.Value != nil && k.Value.Kind() == constant.Int {
		if n, exact := constant.Int64Val(k.Value); exact {
			return httpRead{ia: ia, index: n}
		}
	}
	index := "the index"
	if text, ok := w.httpIndexText(c, ia); ok {
		index = "the index " + text
	}
	return httpRead{ia: ia, open: fmt.Sprintf("the registration reads one element of %s, and %s is known only at run time", w.httpSliceName(ia), index)}
}

func (read httpRead) members(w *world, builder *ssa.Function) ([]ssa.Value, string) {
	values := returned(builder)
	if read.every {
		return sliceMembers(values), ""
	}
	name := fmt.Sprintf("element [%d] of %s", read.index, w.httpSliceName(read.ia))
	if len(values) != 1 {
		return nil, "the registration reads " + name + ", and " + builder.Name() + " returns more than one slice value"
	}
	lit, ok := values[0].(*ssa.Slice)
	var array *types.Array
	if ok && lit.Low == nil && lit.High == nil && lit.Max == nil {
		if alloc, isAlloc := lit.X.(*ssa.Alloc); isAlloc {
			array, _ = alloc.Type().(*types.Pointer).Elem().Underlying().(*types.Array)
		}
	}
	if array == nil {
		return nil, "the registration reads " + name + ", and " + builder.Name() + " does not return one slice literal"
	}
	if read.index < 0 || read.index >= array.Len() {
		return nil, fmt.Sprintf("the registration reads %s, and the slice literal %s returns has %d elements", name, builder.Name(), array.Len())
	}
	for _, ref := range *lit.X.Referrers() {
		index, ok := ref.(*ssa.IndexAddr)
		if !ok || !httpIntConst(index.Index, read.index) {
			continue
		}
		switch items := directStores(index); len(items) {
		case 0:
			return []ssa.Value{index}, ""
		case 1:
			return items, ""
		}
	}
	return nil, "the registration reads " + name + ", and the slice literal " + builder.Name() + " returns sets it more than once or not at all"
}

func (w *world) httpOpenRead(c ssa.CallInstruction, at end, why string) route {
	f, args := callTarget(c.Common())
	r := route{registration: at, detail: f.FullName(), mounts: []*ssa.Function{c.Parent()}, patternOpen: why, handlerOpen: why, inProcess: w.inProcessMux(c)}
	if len(args) == 2 {
		r.value = args[1]
	}
	return r
}

func (w *world) httpReadNotes(c ssa.CallInstruction, read httpRead) []string {
	if read.ia == nil || read.open != "" {
		return nil
	}
	slice := w.httpSliceName(read.ia)
	if !read.every {
		place, ok := w.httpPlace(read.ia.Pos())
		if !ok {
			return nil
		}
		return []string{fmt.Sprintf("the registration reads only element [%d] of %s, at %s", read.index, slice, place)}
	}
	if read.ia.Block() != c.Block() {
		return nil
	}
	loop := w.httpRangeStmt(c, read.ia)
	if loop == nil {
		return nil
	}
	place, ok := w.httpPlace(loop.For)
	if !ok {
		return nil
	}
	return []string{fmt.Sprintf("the for-range at %s runs the registration once for each element of %s", place, slice)}
}

func (w *world) httpSliceName(ia *ssa.IndexAddr) string {
	switch x := ia.X.(type) {
	case *ssa.Call:
		if callee := x.Common().StaticCallee(); callee != nil {
			return "the slice " + callee.Name() + " returns"
		}
	case *ssa.Parameter:
		return "the slice in parameter " + x.Name()
	}
	return "the table slice"
}

func (w *world) httpIndexText(c ssa.CallInstruction, ia *ssa.IndexAddr) (string, bool) {
	syntax := c.Parent().Syntax()
	tf := w.fset.File(ia.Pos())
	file, ok := w.files[tf]
	if syntax == nil || !ok {
		return "", false
	}
	var found ast.Expr
	ast.Inspect(syntax, func(n ast.Node) bool {
		if x, ok := n.(*ast.IndexExpr); ok && x.Lbrack == ia.Pos() {
			found = x.Index
		}
		return found == nil
	})
	if found == nil {
		return "", false
	}
	start, stop := tf.Offset(found.Pos()), tf.Offset(found.End())
	if start >= stop || stop > len(file.text) {
		return "", false
	}
	return string(file.text[start:stop]), true
}

func httpIndexing(v ssa.Value, seen map[ssa.Value]bool) *ssa.IndexAddr {
	if v == nil || seen[v] {
		return nil
	}
	seen[v] = true
	switch x := unaddress(peel(v)).(type) {
	case *ssa.Field:
		return httpIndexing(x.X, seen)
	case *ssa.FieldAddr:
		return httpIndexing(x.X, seen)
	case *ssa.IndexAddr:
		return x
	case *ssa.Alloc:
		if values := directStores(x); len(values) == 1 {
			return httpIndexing(values[0], seen)
		}
	case *ssa.Call:
		return httpIndexing(x.Common().Value, seen)
	}
	return nil
}

func httpRangeCounter(ia *ssa.IndexAddr) bool {
	incr, ok := ia.Index.(*ssa.BinOp)
	if !ok || incr.Op != token.ADD || !httpIntConst(incr.Y, 1) {
		return false
	}
	phi, ok := incr.X.(*ssa.Phi)
	if !ok {
		return false
	}
	start := false
	for _, e := range phi.Edges {
		switch {
		case e == incr:
		case httpIntConst(e, -1):
			start = true
		default:
			return false
		}
	}
	block := incr.Block()
	if !start || block == nil || len(block.Instrs) == 0 || len(block.Succs) != 2 {
		return false
	}
	branch, ok := block.Instrs[len(block.Instrs)-1].(*ssa.If)
	if !ok {
		return false
	}
	cond, ok := branch.Cond.(*ssa.BinOp)
	if !ok || cond.Op != token.LSS || cond.X != incr {
		return false
	}
	if ptr, isPtr := ia.X.Type().Underlying().(*types.Pointer); isPtr {
		if array, isArray := ptr.Elem().Underlying().(*types.Array); isArray {
			return httpIntConst(cond.Y, array.Len()) && ia.Block() == block.Succs[0]
		}
	}
	length, ok := cond.Y.(*ssa.Call)
	if !ok {
		return false
	}
	builtin, ok := length.Common().Value.(*ssa.Builtin)
	if !ok || builtin.Name() != "len" || len(length.Common().Args) != 1 || length.Common().Args[0] != ia.X {
		return false
	}
	return ia.Block() == block.Succs[0]
}

func httpIntConst(v ssa.Value, n int64) bool {
	c, ok := v.(*ssa.Const)
	return ok && c.Value != nil && c.Value.Kind() == constant.Int && constant.Compare(c.Value, token.EQL, constant.MakeInt64(n))
}

func (w *world) httpRangeStmt(c ssa.CallInstruction, ia *ssa.IndexAddr) *ast.RangeStmt {
	syntax := c.Parent().Syntax()
	if syntax == nil {
		return nil
	}
	var found *ast.RangeStmt
	ast.Inspect(syntax, func(n ast.Node) bool {
		loop, ok := n.(*ast.RangeStmt)
		if !ok || loop.Body == nil || c.Pos() < loop.Body.Pos() || c.Pos() >= loop.Body.End() {
			return true
		}
		if ia.Pos() >= loop.X.Pos() && ia.Pos() < loop.X.End() {
			found = loop
		}
		return true
	})
	return found
}

func (w *world) httpPlace(p token.Pos) (string, bool) {
	f, ok := w.files[w.fset.File(p)]
	if !ok {
		return "", false
	}
	return fmt.Sprintf("%s:%d", f.name, w.fset.PositionFor(p, false).Line), true
}

func (w *world) httpGoneNote(r route) string {
	if r.handler == nil {
		return ""
	}
	fn := function(r.value)
	if fn != nil && fn.Synthetic != "" {
		fn = httpWrapped(fn)
	}
	if fn == nil || len(fn.Blocks) != 1 {
		return ""
	}
	if h, ok := w.handler(fn); !ok || h.File != r.handler.File || h.Line != r.handler.Line || h.Symbol != r.handler.Symbol {
		return ""
	}
	for _, b := range fn.Blocks {
		for _, ins := range b.Instrs {
			call, ok := ins.(ssa.CallInstruction)
			if !ok {
				continue
			}
			for k, arg := range call.Common().Args {
				if !httpIntConst(arg, httpStatusGone) {
					continue
				}
				sink := httpStatusWrite(call, k, 0)
				if sink == nil {
					continue
				}
				at, ok := w.httpPlace(call.Pos())
				if !ok {
					continue
				}
				note := "the handler answers 410 (Gone) on its only path: it passes 410 to " + httpCalleeName(call) + " at " + at
				if sink != call {
					where, ok := w.httpPlace(sink.Pos())
					if !ok {
						continue
					}
					note += ", and that status reaches " + httpCalleeName(sink) + " at " + where
				}
				return note
			}
		}
	}
	return ""
}

func httpWrapped(fn *ssa.Function) *ssa.Function {
	var found *ssa.Function
	for _, b := range fn.Blocks {
		for _, ins := range b.Instrs {
			call, ok := ins.(ssa.CallInstruction)
			if !ok {
				continue
			}
			callee := call.Common().StaticCallee()
			if callee == nil || found != nil && found != callee {
				return nil
			}
			found = callee
		}
	}
	return found
}

func httpStatusWrite(call ssa.CallInstruction, k, depth int) ssa.CallInstruction {
	common := call.Common()
	if common.IsInvoke() {
		m := common.Method
		if packagePath(m) == "net/http" && receiver(m) == "ResponseWriter" && m.Name() == "WriteHeader" && k == 0 {
			return call
		}
		return nil
	}
	g := common.StaticCallee()
	if g == nil {
		return nil
	}
	if obj, ok := g.Object().(*types.Func); ok && packagePath(obj) == "net/http" && receiver(obj) == "" && obj.Name() == "Error" && k == 2 {
		return call
	}
	if depth >= 4 || len(g.Blocks) == 0 || len(g.Params) != len(common.Args) || k >= len(g.Params) {
		return nil
	}
	p := g.Params[k]
	for _, ref := range *p.Referrers() {
		next, ok := ref.(ssa.CallInstruction)
		if !ok {
			continue
		}
		for j, arg := range next.Common().Args {
			if arg != p {
				continue
			}
			if sink := httpStatusWrite(next, j, depth+1); sink != nil {
				return sink
			}
		}
	}
	return nil
}

func httpCalleeName(call ssa.CallInstruction) string {
	common := call.Common()
	if common.IsInvoke() {
		return "(" + types.TypeString(common.Value.Type(), nil) + ")." + common.Method.Name()
	}
	g := common.StaticCallee()
	if g == nil {
		return common.String()
	}
	if from := call.Parent().Pkg; from != nil {
		return g.RelString(from.Pkg)
	}
	return g.String()
}
