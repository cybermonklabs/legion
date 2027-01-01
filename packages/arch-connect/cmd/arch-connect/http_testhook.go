package main

import (
	"go/constant"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/ssa"
)

const httpTestHookDetail = "; a test hook (TestHook: true), which (*server).routes mounts only when deps.TestHooksEnabled is set"

func httpIsTrue(v ssa.Value) bool {
	c, ok := v.(*ssa.Const)
	return ok && c.Value != nil && c.Value.Kind() == constant.Bool && constant.BoolVal(c.Value)
}

func (w *world) httpTestHookV2(pkg *types.Package, pattern string) (string, bool) {
	obj, _ := pkg.Scope().Lookup("testHookV2Pattern").(*types.Func)
	fn := w.functions[obj]
	if fn == nil || len(fn.Params) != 1 {
		return "", false
	}
	results := returned(fn)
	if len(results) != 1 {
		return "", false
	}
	return httpFoldString(results[0], map[ssa.Value]string{fn.Params[0]: pattern}, 0)
}

func httpFoldString(v ssa.Value, bound map[ssa.Value]string, depth int) (string, bool) {
	if depth > 16 {
		return "", false
	}
	switch x := v.(type) {
	case *ssa.Const:
		if x.Value != nil && x.Value.Kind() == constant.String {
			return constant.StringVal(x.Value), true
		}
	case *ssa.Parameter:
		s, ok := bound[x]
		return s, ok
	case *ssa.BinOp:
		if x.Op != token.ADD {
			return "", false
		}
		a, ok := httpFoldString(x.X, bound, depth+1)
		if !ok {
			return "", false
		}
		b, ok := httpFoldString(x.Y, bound, depth+1)
		return a + b, ok
	case *ssa.Call:
		callee := x.Common().StaticCallee()
		if callee == nil || callee.Pkg == nil || callee.Pkg.Pkg.Path() != "strings" {
			return "", false
		}
		call := x.Common()
		count := -1
		strs := call.Args
		if callee.Name() == "Replace" && len(call.Args) == 4 {
			k, ok := call.Args[3].(*ssa.Const)
			if !ok || k.Value == nil || k.Value.Kind() != constant.Int {
				return "", false
			}
			n, _ := constant.Int64Val(k.Value)
			count, strs = int(n), call.Args[:3]
		}
		var args []string
		for _, a := range strs {
			s, ok := httpFoldString(a, bound, depth+1)
			if !ok {
				return "", false
			}
			args = append(args, s)
		}
		switch {
		case callee.Name() == "TrimPrefix" && len(args) == 2:
			return strings.TrimPrefix(args[0], args[1]), true
		case callee.Name() == "TrimSuffix" && len(args) == 2:
			return strings.TrimSuffix(args[0], args[1]), true
		case callee.Name() == "ReplaceAll" && len(args) == 3:
			return strings.ReplaceAll(args[0], args[1], args[2]), true
		case callee.Name() == "Replace" && len(call.Args) == 4:
			return strings.Replace(args[0], args[1], args[2], count), true
		}
	}
	return "", false
}
