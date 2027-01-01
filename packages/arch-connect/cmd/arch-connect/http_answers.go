package main

import (
	"fmt"
	"go/constant"
	"go/types"
	"slices"
	"sort"
	"strings"

	"golang.org/x/tools/go/ssa"
)

const (
	httpUnwritten uint8 = 1 << iota
	httpWrote404
	httpWroteOther
)

type httpFlowKey struct {
	fn     *ssa.Function
	writer int
	codes  string
}

type httpFlow struct {
	exit  uint8
	sites []string
}

type httpAnswerCtx struct {
	w    *world
	memo map[httpFlowKey]httpFlow
}

func (w *world) httpNotFoundHow(fn *ssa.Function) string {
	writer := slices.IndexFunc(fn.Params, func(p *ssa.Parameter) bool { return httpIsResponseWriter(p.Type()) })
	if writer < 0 {
		return ""
	}
	a := &httpAnswerCtx{w: w, memo: map[httpFlowKey]httpFlow{}}
	flow := a.flow(fn, writer, map[int]int64{}, 0)
	if flow.exit != httpWrote404 || len(flow.sites) == 0 {
		return ""
	}
	return "; the handler answers 404 to every request: every path through " + fn.String() +
		" that returns first writes status 404 (" + strings.Join(flow.sites, "; ") + ") and none writes another status"
}

func httpIsResponseWriter(t types.Type) bool {
	named, ok := types.Unalias(t).(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "net/http" && named.Obj().Name() == "ResponseWriter"
}

func (a *httpAnswerCtx) flow(fn *ssa.Function, writer int, codes map[int]int64, depth int) httpFlow {
	if len(fn.Blocks) == 0 || depth > 8 || writer >= len(fn.Params) {
		return httpFlow{exit: httpWroteOther}
	}
	var bound []string
	for i, c := range codes {
		bound = append(bound, fmt.Sprintf("%d=%d", i, c))
	}
	sort.Strings(bound)
	key := httpFlowKey{fn, writer, strings.Join(bound, ",")}
	if f, ok := a.memo[key]; ok {
		return f
	}
	a.memo[key] = httpFlow{exit: httpWroteOther}
	writers := map[ssa.Value]bool{fn.Params[writer]: true}
	for grew := true; grew; {
		grew = false
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				var x ssa.Value
				switch v := ins.(type) {
				case *ssa.ChangeInterface:
					x = v.X
				case *ssa.MakeInterface:
					x = v.X
				case *ssa.ChangeType:
					x = v.X
				}
				if v, ok := ins.(ssa.Value); ok && x != nil && writers[x] && !writers[v] {
					writers[v], grew = true, true
				}
			}
		}
	}
	in := make([]uint8, len(fn.Blocks))
	in[0] = httpUnwritten
	var out httpFlow
	for changed := true; changed; {
		changed = false
		for _, b := range fn.Blocks {
			s := in[b.Index]
			if s == 0 {
				continue
			}
			for _, ins := range b.Instrs {
				if _, ok := ins.(*ssa.Return); ok {
					out.exit |= s
				}
				next, sites, touched := a.effect(ins, writers, codes, depth)
				if touched && s&httpUnwritten != 0 {
					s = s&^httpUnwritten | next
					if next&httpWrote404 != 0 {
						out.sites = httpJoinSteps(out.sites, sites)
					}
				}
			}
			for _, succ := range b.Succs {
				if in[succ.Index]|s != in[succ.Index] {
					in[succ.Index] |= s
					changed = true
				}
			}
		}
	}
	a.memo[key] = out
	return out
}

func (a *httpAnswerCtx) effect(ins ssa.Instruction, writers map[ssa.Value]bool, codes map[int]int64, depth int) (uint8, []string, bool) {
	touched := false
	for _, op := range ins.Operands(nil) {
		if op != nil && *op != nil && writers[*op] {
			touched = true
		}
	}
	if !touched {
		return 0, nil, false
	}
	if v, ok := ins.(ssa.Value); ok && writers[v] {
		return 0, nil, false
	}
	if _, ok := ins.(*ssa.DebugRef); ok {
		return 0, nil, false
	}
	call, ok := ins.(*ssa.Call)
	if !ok {
		return httpWroteOther, nil, true
	}
	at := a.w.httpWhere(call.Pos())
	c := call.Common()
	others := 0
	writerArg := -1
	for i, arg := range c.Args {
		if writers[arg] {
			others++
			writerArg = i
		}
	}
	if c.IsInvoke() && writers[c.Value] {
		if others > 0 {
			return httpWroteOther, nil, true
		}
		switch c.Method.Name() {
		case "Header":
			return httpUnwritten, nil, true
		case "WriteHeader":
			if code, ok := httpCode(c.Args[0], codes); ok && code == 404 {
				return httpWrote404, []string{"WriteHeader(404) at " + at}, true
			}
		}
		return httpWroteOther, nil, true
	}
	callee := c.StaticCallee()
	if callee == nil || others != 1 {
		return httpWroteOther, nil, true
	}
	if obj, ok := callee.Object().(*types.Func); ok && obj.Pkg() != nil && obj.Pkg().Path() == "net/http" && callee.Signature.Recv() == nil {
		switch obj.Name() {
		case "NotFound":
			return httpWrote404, []string{"http.NotFound at " + at}, true
		case "Error":
			if code, ok := httpCode(c.Args[2], codes); ok && code == 404 {
				return httpWrote404, []string{"http.Error(…, 404) at " + at}, true
			}
		case "SetCookie":
			return httpUnwritten, nil, true
		}
		return httpWroteOther, nil, true
	}
	if len(callee.Blocks) == 0 {
		return httpWroteOther, nil, true
	}
	passed := map[int]int64{}
	for i, arg := range c.Args {
		if code, ok := httpCode(arg, codes); ok {
			passed[i] = code
		}
	}
	sub := a.flow(callee, writerArg, passed, depth+1)
	var sites []string
	for _, s := range sub.sites {
		sites = append(sites, callee.Name()+" called at "+at+": "+s)
	}
	return sub.exit, sites, true
}

func httpCode(v ssa.Value, codes map[int]int64) (int64, bool) {
	switch x := v.(type) {
	case *ssa.Const:
		if x.Value != nil && x.Value.Kind() == constant.Int {
			return constant.Int64Val(x.Value)
		}
	case *ssa.Parameter:
		code, ok := codes[slices.Index(x.Parent().Params, x)]
		return code, ok
	}
	return 0, false
}
