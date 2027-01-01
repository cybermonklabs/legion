package main

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

const httpSignatureDepth = 4

type httpSignature struct {
	how  string
	post bool
}

type httpFrame struct {
	fn     *ssa.Function
	known  map[ssa.Value]constant.Value
	site   *ssa.Call
	caller *httpFrame
	depth  int
}

func (w *world) httpSignatureCheck(r route) (httpSignature, bool) {
	root := r.factory
	if root == nil {
		return httpSignature{}, false
	}
	queue := []*httpFrame{{fn: root, known: w.httpElementConsts(r, root)}}
	for _, anon := range root.AnonFuncs {
		queue = append(queue, &httpFrame{fn: anon, known: map[ssa.Value]constant.Value{}})
	}
	seen := map[*ssa.Function]bool{}
	for len(queue) > 0 {
		f := queue[0]
		queue = queue[1:]
		if seen[f.fn] || len(f.fn.Blocks) == 0 {
			continue
		}
		seen[f.fn] = true
		for _, b := range httpTaken(f.fn, f.known) {
			for _, ins := range b.Instrs {
				call, ok := ins.(*ssa.Call)
				if !ok {
					continue
				}
				if verifier, ok := w.httpSignatureVerifier(call); ok {
					return w.httpSignatureAt(r, f, call, verifier), true
				}
				callee := call.Common().StaticCallee()
				if callee == nil || len(callee.Blocks) == 0 || f.depth >= httpSignatureDepth {
					continue
				}
				known := map[ssa.Value]constant.Value{}
				for i, arg := range call.Common().Args {
					if k, ok := httpConstOf(arg, f.known); ok && i < len(callee.Params) {
						known[callee.Params[i]] = k
					}
				}
				queue = append(queue, &httpFrame{fn: callee, known: known, site: call, caller: f, depth: f.depth + 1})
			}
		}
	}
	return httpSignature{}, false
}

func (w *world) httpSignatureAt(r route, f *httpFrame, call *ssa.Call, verifier string) httpSignature {
	how := fmt.Sprintf("the handler checks GitHub's signature: %s passes request header X-Hub-Signature-256 to %s at %s", f.fn.String(), verifier, httpPlace(w, call.Pos()))
	var fields []string
	for name, value := range r.httpFields {
		if k, ok := value.(*ssa.Const); ok && k.Value != nil {
			fields = append(fields, name+" = "+k.Value.ExactString())
		}
	}
	if len(fields) > 0 {
		slices.Sort(fields)
		how += ", on the route whose table element sets " + strings.Join(fields, ", ")
	}
	at := call.Block()
	for frame := f; frame != nil; frame = frame.caller {
		if place, ok := w.httpPostBranch(frame.fn, at); ok {
			return httpSignature{how: how + "; " + frame.fn.String() + " reaches it only when the request method is POST, tested at " + place, post: true}
		}
		if frame.site == nil {
			break
		}
		at = frame.site.Block()
	}
	return httpSignature{how: how}
}

func (w *world) httpSignatureVerifier(call *ssa.Call) (string, bool) {
	for _, arg := range call.Common().Args {
		if stored := capturedValue(arg); stored != nil {
			arg = stored
		}
		get, ok := arg.(*ssa.Call)
		if !ok {
			continue
		}
		f, args := callTarget(get.Common())
		if packagePath(f) != "net/http" || receiver(f) != "Header" || f.Name() != "Get" || len(args) != 1 {
			continue
		}
		if key, ok := w.text(args[0]); !ok || !strings.EqualFold(key, "X-Hub-Signature-256") {
			continue
		}
		if callee := call.Common().StaticCallee(); callee != nil {
			return callee.String(), true
		}
		if f, _ := callTarget(call.Common()); f != nil {
			return f.FullName(), true
		}
		return "a function value", true
	}
	return "", false
}

func (w *world) httpPostBranch(fn *ssa.Function, at *ssa.BasicBlock) (string, bool) {
	return w.httpMethodBranch(fn, at, true)
}

func (w *world) httpMethodBranch(fn *ssa.Function, at *ssa.BasicBlock, post bool) (string, bool) {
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
		if !(httpMethodOf(test.X) != nil && httpIsText(test.Y, "POST")) && !(httpMethodOf(test.Y) != nil && httpIsText(test.X, "POST")) {
			continue
		}
		taken := b.Succs[0]
		if (test.Op == token.NEQ) == post {
			taken = b.Succs[1]
		}
		if len(taken.Preds) == 1 && taken.Dominates(at) {
			return httpPlace(w, test.Pos()), true
		}
	}
	return "", false
}

func httpTaken(fn *ssa.Function, known map[ssa.Value]constant.Value) []*ssa.BasicBlock {
	var out []*ssa.BasicBlock
	seen := map[*ssa.BasicBlock]bool{}
	queue := []*ssa.BasicBlock{fn.Blocks[0]}
	for len(queue) > 0 {
		b := queue[0]
		queue = queue[1:]
		if seen[b] {
			continue
		}
		seen[b] = true
		out = append(out, b)
		succs := b.Succs
		if len(b.Instrs) > 0 && len(succs) == 2 {
			if branch, ok := b.Instrs[len(b.Instrs)-1].(*ssa.If); ok {
				if holds, ok := httpDecided(branch.Cond, known); ok && holds {
					succs = succs[:1]
				} else if ok {
					succs = succs[1:]
				}
			}
		}
		queue = append(queue, succs...)
	}
	slices.SortFunc(out, func(a, b *ssa.BasicBlock) int { return a.Index - b.Index })
	return out
}

func httpDecided(cond ssa.Value, known map[ssa.Value]constant.Value) (bool, bool) {
	test, ok := cond.(*ssa.BinOp)
	if !ok || (test.Op != token.EQL && test.Op != token.NEQ) {
		return false, false
	}
	x, okX := httpConstOf(test.X, known)
	y, okY := httpConstOf(test.Y, known)
	if !okX || !okY || x.Kind() != y.Kind() {
		return false, false
	}
	return constant.Compare(x, test.Op, y), true
}

func httpConstOf(v ssa.Value, known map[ssa.Value]constant.Value) (constant.Value, bool) {
	for range httpSignatureDepth {
		stored := capturedValue(v)
		if stored == nil {
			break
		}
		v = stored
	}
	if k, ok := v.(*ssa.Const); ok && k.Value != nil {
		return k.Value, true
	}
	k, ok := known[v]
	return k, ok
}

func (w *world) httpElementConsts(r route, fn *ssa.Function) map[ssa.Value]constant.Value {
	known := map[ssa.Value]constant.Value{}
	closure, ok := peel(r.value).(*ssa.MakeClosure)
	if !ok || closure.Fn != fn || len(r.httpFields) == 0 {
		return known
	}
	for _, b := range fn.Blocks {
		for _, ins := range b.Instrs {
			load, ok := ins.(*ssa.UnOp)
			if !ok || load.Op != token.MUL {
				continue
			}
			field, ok := load.X.(*ssa.FieldAddr)
			if !ok {
				continue
			}
			free, ok := field.X.(*ssa.FreeVar)
			if !ok {
				continue
			}
			i := slices.Index(fn.FreeVars, free)
			if i < 0 || i >= len(closure.Bindings) {
				continue
			}
			element := httpIndexing(closure.Bindings[i], map[ssa.Value]bool{})
			if element == nil || !types.Identical(free.Type(), element.Type()) {
				continue
			}
			st, ok := free.Type().Underlying().(*types.Pointer).Elem().Underlying().(*types.Struct)
			if !ok {
				continue
			}
			if k, ok := r.httpFields[st.Field(field.Field).Name()].(*ssa.Const); ok && k.Value != nil {
				known[load] = k.Value
			}
		}
	}
	return known
}

func (w *world) httpAnswerSite(r route) string {
	if r.factory == nil {
		return ""
	}
	queue := []*httpFrame{{fn: r.factory, known: w.httpElementConsts(r, r.factory)}}
	for _, anon := range r.factory.AnonFuncs {
		queue = append(queue, &httpFrame{fn: anon, known: map[ssa.Value]constant.Value{}})
	}
	seen := map[*ssa.Function]bool{}
	var sites []string
	for len(queue) > 0 {
		f := queue[0]
		queue = queue[1:]
		if seen[f.fn] || len(f.fn.Blocks) == 0 {
			continue
		}
		seen[f.fn] = true
		for _, b := range httpTaken(f.fn, f.known) {
			if _, other := w.httpMethodBranch(f.fn, b, false); other {
				continue
			}
			for _, ins := range b.Instrs {
				call, ok := ins.(*ssa.Call)
				if !ok {
					continue
				}
				common := call.Common()
				if common.IsInvoke() && common.Method.Name() == "WriteHeader" && namedType(common.Value.Type()) == "ResponseWriter" && len(common.Args) == 1 {
					if k, ok := httpConstOf(common.Args[0], f.known); ok && k.Kind() == constant.Int && k.ExactString() == "200" {
						if place := httpPlace(w, call.Pos()); !slices.Contains(sites, place) {
							sites = append(sites, place)
						}
					}
				}
				callee := common.StaticCallee()
				if callee == nil || len(callee.Blocks) == 0 || f.depth >= httpSignatureDepth {
					continue
				}
				known := map[ssa.Value]constant.Value{}
				for i, arg := range common.Args {
					if k, ok := httpConstOf(arg, f.known); ok && i < len(callee.Params) {
						known[callee.Params[i]] = k
					}
				}
				queue = append(queue, &httpFrame{fn: callee, known: known, caller: f, depth: f.depth + 1})
			}
		}
	}
	return strings.Join(sites, ", ")
}
