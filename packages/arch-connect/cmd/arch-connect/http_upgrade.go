package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/ssa"
)

type httpUpgrade struct {
	how  string
	call ssa.CallInstruction
	hops []httpHop
}

type httpHop struct {
	fn   *ssa.Function
	next ssa.CallInstruction
}

func (w *world) httpUpgradeOf(start []*ssa.Function) (httpUpgrade, bool) {
	type item struct {
		fn    *ssa.Function
		depth int
	}
	type from struct {
		fn   *ssa.Function
		call ssa.CallInstruction
	}
	seen := map[*ssa.Function]bool{}
	parents := map[*ssa.Function]from{}
	var queue []item
	push := func(fn *ssa.Function, depth int, by from) {
		if fn != nil && !seen[fn] && depth <= 6 {
			seen[fn] = true
			parents[fn] = by
			queue = append(queue, item{fn, depth})
		}
	}
	for _, fn := range start {
		push(fn, 0, from{})
	}
	for len(queue) > 0 {
		it := queue[0]
		queue = queue[1:]
		for _, b := range it.fn.Blocks {
			for _, ins := range b.Instrs {
				if call, ok := ins.(ssa.CallInstruction); ok {
					f, _ := callTarget(call.Common())
					if isUpgrade(f) {
						hops := []httpHop{{it.fn, call}}
						for p := parents[it.fn]; p.call != nil; p = parents[p.fn] {
							hops = append([]httpHop{{p.fn, p.call}}, hops...)
						}
						return httpUpgrade{how: f.FullName() + " in " + it.fn.String(), call: call, hops: hops}, true
					}
					if callee := call.Common().StaticCallee(); callee != nil {
						if _, local := w.files[w.fset.File(callee.Pos())]; local || callee.Synthetic != "" {
							push(callee, it.depth+1, from{it.fn, call})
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
						push(v, it.depth+1, from{})
					case *ssa.MakeClosure:
						if fn, ok := v.Fn.(*ssa.Function); ok {
							push(fn, it.depth+1, from{})
						}
					}
				}
			}
		}
	}
	return httpUpgrade{}, false
}

var httpUpgradeRefusals = map[string]map[string]string{
	"(*github.com/gorilla/websocket.Upgrader).Upgrade": {
		"v1.5.3":                               "server.go:136",
		"v1.5.4-0.20240701034025-d67f41855da4": "server.go:137",
		"v1.5.4-0.20250319132907-e064f32e3674": "server.go:136",
	},
	"github.com/coder/websocket.Accept": {
		"v1.8.15": "accept.go:201",
		"v1.8.17": "accept.go:202",
	},
}

func (w *world) httpUpgradeMethod(u httpUpgrade) (get, any string) {
	for i, h := range u.hops {
		if how, ok := w.httpMethodCheck(h.fn, h.next); ok {
			return how, ""
		}
		if i < len(u.hops)-1 && !w.httpForwards(h) {
			break
		}
	}
	refusal, ok := w.httpLibraryRefusal(u.call)
	if !ok {
		f, _ := callTarget(u.call.Common())
		return "", "the pattern names no method, and the code shows no GET check: no comparison of the request method with GET in " +
			httpHopNames(u.hops) + " guards the upgrade, and " + f.FullName() + " is not a WebSocket upgrade whose own refusal of other methods was read at this version"
	}
	for i, h := range u.hops {
		if i < len(u.hops)-1 && !w.httpForwards(h) {
			return "", "the pattern names no method; " + refusal + ", but " + h.fn.String() + " goes on after its call at " + httpPlace(w, h.next.Pos()) +
				", so a request of another method may be served there"
		}
		if ret := httpServesBesides(h.fn, h.next.Block()); ret != nil {
			return "", "the pattern names no method; " + refusal + ", but " + h.fn.String() + " returns at " + httpReturnPlace(w, ret) +
				" without reaching the upgrade or answering a refusal, so a request of another method may be served there"
		}
	}
	return refusal + ", and " + httpHopNames(u.hops) + " answers only refusals on the ways out that do not reach the upgrade", ""
}

func httpReturnPlace(w *world, ret *ssa.Return) string {
	pos := ret.Pos()
	if !pos.IsValid() {
		switch body := ret.Parent().Syntax().(type) {
		case *ast.FuncDecl:
			pos = body.Body.Rbrace
		case *ast.FuncLit:
			pos = body.Body.Rbrace
		}
	}
	return httpPlace(w, pos)
}

func (w *world) httpMethodCheck(fn *ssa.Function, next ssa.CallInstruction) (string, bool) {
	for _, b := range fn.Blocks {
		if len(b.Instrs) == 0 || len(b.Succs) != 2 {
			continue
		}
		branch, ok := b.Instrs[len(b.Instrs)-1].(*ssa.If)
		if !ok {
			continue
		}
		test, ok := branch.Cond.(*ssa.BinOp)
		if !ok || (test.Op != token.EQL && test.Op != token.NEQ) {
			continue
		}
		request := httpMethodOf(test.X)
		if request == nil || !httpIsText(test.Y, "GET") {
			request = httpMethodOf(test.Y)
			if request == nil || !httpIsText(test.X, "GET") {
				continue
			}
		}
		param, ok := request.(*ssa.Parameter)
		if !ok || param.Parent() != fn || !httpPasses(next, param) {
			continue
		}
		get, other := b.Succs[0], b.Succs[1]
		if test.Op == token.NEQ {
			get, other = other, get
		}
		if len(get.Preds) != 1 || !get.Dominates(next.Block()) || httpServesBesides(fn, get) != nil {
			continue
		}
		how := fn.String() + " compares the request method with GET at " + httpPlace(w, test.Pos()) + " before the upgrade"
		if refusal := httpFirstRefusal(other, get); refusal != nil {
			how += ", and every other method is refused at " + httpPlace(w, refusal.Pos())
		}
		return how, true
	}
	return "", false
}

func (w *world) httpForwards(h httpHop) bool {
	b := h.next.Block()
	if _, ok := b.Instrs[len(b.Instrs)-1].(*ssa.Return); !ok {
		return false
	}
	after := false
	for _, ins := range b.Instrs {
		if ins == h.next {
			after = true
			continue
		}
		if _, ok := ins.(ssa.CallInstruction); ok && after {
			return false
		}
	}
	return httpServesBesides(h.fn, b) == nil
}

func httpServesBesides(fn *ssa.Function, pass *ssa.BasicBlock) *ssa.Return {
	if len(fn.Blocks) == 0 {
		return nil
	}
	seen := map[*ssa.BasicBlock]bool{}
	queue := []*ssa.BasicBlock{fn.Blocks[0]}
	for len(queue) > 0 {
		b := queue[0]
		queue = queue[1:]
		if seen[b] || b == pass || httpRefuses(b) {
			continue
		}
		seen[b] = true
		if ret, ok := b.Instrs[len(b.Instrs)-1].(*ssa.Return); ok {
			return ret
		}
		queue = append(queue, b.Succs...)
	}
	return nil
}

func httpFirstRefusal(start, pass *ssa.BasicBlock) ssa.CallInstruction {
	seen := map[*ssa.BasicBlock]bool{}
	queue := []*ssa.BasicBlock{start}
	for len(queue) > 0 {
		b := queue[0]
		queue = queue[1:]
		if seen[b] || b == pass {
			continue
		}
		seen[b] = true
		for _, ins := range b.Instrs {
			if call, ok := ins.(ssa.CallInstruction); ok && httpRefusal(call) {
				return call
			}
		}
		queue = append(queue, b.Succs...)
	}
	return nil
}

func httpRefuses(b *ssa.BasicBlock) bool {
	for _, ins := range b.Instrs {
		if call, ok := ins.(ssa.CallInstruction); ok && httpRefusal(call) {
			return true
		}
	}
	return false
}

func httpRefusal(call ssa.CallInstruction) bool {
	c := call.Common()
	if f, _ := callTarget(c); packagePath(f) == "net/http" && receiver(f) == "" && (f.Name() == "Error" || f.Name() == "NotFound") {
		return true
	}
	writer := c.IsInvoke() && httpIsWriter(c.Value.Type())
	status := false
	for _, arg := range c.Args {
		if httpIsWriter(arg.Type()) {
			writer = true
		}
		if k, ok := arg.(*ssa.Const); ok && k.Value != nil && k.Value.Kind() == constant.Int {
			if n, exact := constant.Int64Val(k.Value); exact && n >= 400 && n <= 599 {
				status = true
			}
		}
	}
	return writer && status
}

func httpIsWriter(t types.Type) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "net/http" && n.Obj().Name() == "ResponseWriter"
}

func httpMethodOf(v ssa.Value) ssa.Value {
	switch f := unaddress(v).(type) {
	case *ssa.FieldAddr:
		if isHTTPRequest(f.X.Type()) && f.X.Type().Underlying().(*types.Pointer).Elem().Underlying().(*types.Struct).Field(f.Field).Name() == "Method" {
			return f.X
		}
	case *ssa.Field:
		if isHTTPRequest(f.X.Type()) && f.X.Type().Underlying().(*types.Struct).Field(f.Field).Name() == "Method" {
			return f.X
		}
	}
	return nil
}

func httpIsText(v ssa.Value, text string) bool {
	k, ok := v.(*ssa.Const)
	return ok && k.Value != nil && k.Value.Kind() == constant.String && constant.StringVal(k.Value) == text
}

func httpPasses(call ssa.CallInstruction, v ssa.Value) bool {
	for _, arg := range call.Common().Args {
		if peel(arg) == v {
			return true
		}
	}
	return false
}

func httpMuxMethod(r route) string {
	if r.httpGet != "" {
		return "*"
	}
	return r.method
}

func httpRefusedMethod(best []candidate, method string) (string, bool) {
	if len(best) == 0 || (len(best) > 1 && !httpOneHandler(best)) {
		return "", false
	}
	c := best[0]
	if c.r.httpGet == "" || method == "*" || method == "GET" {
		return "", false
	}
	return "the route that takes this path is " + c.describe() + ", whose pattern names no method, so the mux sends it " + method +
		" too, but only GET is served: " + c.r.httpGet, true
}

func (w *world) httpLibraryRefusal(call ssa.CallInstruction) (string, bool) {
	f, _ := callTarget(call.Common())
	versions, ok := httpUpgradeRefusals[f.FullName()]
	if !ok {
		return "", false
	}
	file := filepath.ToSlash(w.fset.PositionFor(f.Pos(), false).Filename)
	module := packagePath(f) + "@"
	i := strings.LastIndex(file, module)
	if i < 0 {
		return "", false
	}
	version, _, _ := strings.Cut(file[i+len(module):], "/")
	at, ok := versions[version]
	if !ok {
		return "", false
	}
	return fmt.Sprintf("%s answers 405 to every method but GET before it upgrades (%s%s %s)", f.FullName(), module, version, at), true
}

func httpHopNames(hops []httpHop) string {
	var names []string
	for _, h := range hops {
		if h.fn.Synthetic == "" {
			names = append(names, h.fn.String())
		}
	}
	if len(names) == 0 {
		return "the handler"
	}
	return strings.Join(names, " -> ")
}

func httpPlace(w *world, pos token.Pos) string {
	p := w.fset.PositionFor(pos, false)
	if f, ok := w.files[w.fset.File(pos)]; ok {
		return fmt.Sprintf("%s:%d", f.name, p.Line)
	}
	return fmt.Sprintf("%s:%d", p.Filename, p.Line)
}
