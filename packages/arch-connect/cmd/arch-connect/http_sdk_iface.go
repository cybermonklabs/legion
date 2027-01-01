package main

import (
	"go/types"
	"strings"
	"sync"

	"golang.org/x/tools/go/ssa"
)

var httpInterfacePutCache sync.Map

func (w *world) httpInterfacePuts() map[string][]ssa.Instruction {
	if cached, ok := httpInterfacePutCache.Load(w); ok {
		return cached.(map[string][]ssa.Instruction)
	}
	index := map[string][]ssa.Instruction{}
	for _, fn := range w.httpOrderedFunctions() {
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				switch x := ins.(type) {
				case *ssa.MakeInterface:
					key := types.TypeString(x.Type(), nil)
					index[key] = append(index[key], x)
				case *ssa.ChangeInterface:
					key := types.TypeString(x.Type(), nil)
					index[key] = append(index[key], x)
				case *ssa.TypeAssert:
					if types.IsInterface(x.AssertedType) {
						key := types.TypeString(x.AssertedType, nil)
						index[key] = append(index[key], x)
					}
				}
			}
		}
	}
	httpInterfacePutCache.Store(w, index)
	return index
}

func (w *world) httpInterfaceSDK(call ssa.CallInstruction) (httpSDK, string, *types.Func, string, bool) {
	c := call.Common()
	if !c.IsInvoke() {
		return httpSDK{}, "", nil, "", false
	}
	named, ok := types.Unalias(c.Value.Type()).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || named.Obj().Exported() {
		return httpSDK{}, "", nil, "", false
	}
	if _, sdk := httpSDKOf(named.Obj().Pkg().Path()); sdk {
		return httpSDK{}, "", nil, "", false
	}
	puts := w.httpInterfacePuts()[types.TypeString(named, nil)]
	if len(puts) == 0 {
		return httpSDK{}, "", nil, "", false
	}
	var found httpSDK
	var op string
	var method *types.Func
	var values, at []string
	for _, put := range puts {
		mi, ok := put.(*ssa.MakeInterface)
		if !ok {
			return httpSDK{}, "", nil, "", false
		}
		obj, _, _ := types.LookupFieldOrMethod(mi.X.Type(), true, nil, c.Method.Name())
		f, ok := obj.(*types.Func)
		if !ok {
			return httpSDK{}, "", nil, "", false
		}
		s, o, ok := httpSDKOperation(f)
		if !ok || (op != "" && (s.service != found.service || o != op)) {
			return httpSDK{}, "", nil, "", false
		}
		if op == "" {
			found, op, method = s, o, f
		}
		if v := types.TypeString(mi.X.Type(), nil); !strings.Contains(strings.Join(values, "\x00"), v) {
			values = append(values, v)
		}
		pos := mi.Pos()
		if !pos.IsValid() {
			pos = mi.Parent().Pos()
		}
		at = append(at, w.httpAt(pos))
	}
	if method == nil {
		return httpSDK{}, "", nil, "", false
	}
	note := named.Obj().Name() + " is an interface of package " + named.Obj().Pkg().Name() + " whose only values in the loaded code are " +
		strings.Join(values, ", ") + " (put into it at " + strings.Join(at, ", ") + ")"
	return found, op, method, note, true
}
