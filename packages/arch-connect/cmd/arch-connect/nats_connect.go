package main

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"sync"

	"golang.org/x/tools/go/ssa"
)

const natsConnectName = "NATS connection"

func (w *world) natsConnectRows(call ssa.CallInstruction) []row {
	f, _ := callTarget(call.Common())
	api, servers, ok := natsConnectAPI(f)
	if !ok {
		return nil
	}
	at, ok := w.callSite(call)
	if !ok {
		return nil
	}
	how := api + " connects a client to the NATS server, at the servers " + servers
	if why := w.natsBusConnect(call.Parent()); why != "" {
		v := via{Medium: "nats", Role: "call", Name: natsConnectName, How: how, Open: why}
		return []row{{Kind: "nats", Name: natsConnectName, From: []end{at}, To: openEnd{why}, Join: join{"call", api}, Via: []via{v}}}
	}
	name, waits := natsConnectName, true
	if pos := natsRetriesFirstConnect(call.Parent()); pos.IsValid() {
		name, waits = natsConnectBackgroundName, false
		how += fmt.Sprintf("; the package sets RetryOnFailedConnect%s, so Connect may return before a server has answered", w.natsAt(pos))
	} else {
		how += "; Connect returns once a server has answered or every server has failed"
	}
	return []row{{Kind: "nats", Name: name, From: []end{at}, To: natsThingEnd{"nats"}, Join: join{"call", api},
		Via: []via{{Medium: "nats", Role: "call", Name: name, Waits: waits, How: how}}}}
}

func natsConnectAPI(f *types.Func) (api, servers string, ok bool) {
	if f == nil || packagePath(f) != natsPkg || f.Name() != "Connect" {
		return "", "", false
	}
	switch receiver(f) {
	case "":
		return f.FullName(), "its first argument names", true
	case "Options":
		return f.FullName(), "the Options' Servers or Url name", true
	}
	return "", "", false
}

var natsRetrySets = struct {
	sync.Mutex
	byProgram map[*ssa.Program]map[*ssa.Package]token.Pos
}{byProgram: map[*ssa.Program]map[*ssa.Package]token.Pos{}}

func natsRetriesFirstConnect(fn *ssa.Function) token.Pos {
	if fn == nil || fn.Pkg == nil {
		return token.NoPos
	}
	natsRetrySets.Lock()
	defer natsRetrySets.Unlock()
	sets, ok := natsRetrySets.byProgram[fn.Prog]
	if !ok {
		sets = map[*ssa.Package]token.Pos{}
		for _, g := range natsSortedFunctions(fn.Prog) {
			if g.Pkg == nil {
				continue
			}
			if _, seen := sets[g.Pkg]; seen {
				continue
			}
			if pos := natsSetsRetry(g); pos.IsValid() {
				sets[g.Pkg] = pos
			}
		}
		natsRetrySets.byProgram[fn.Prog] = sets
	}
	return sets[fn.Pkg]
}

func natsSetsRetry(fn *ssa.Function) token.Pos {
	for _, block := range fn.Blocks {
		for _, ins := range block.Instrs {
			switch v := ins.(type) {
			case *ssa.Store:
				addr, ok := v.Addr.(*ssa.FieldAddr)
				if ok && natsOptionsField(addr) == "RetryOnFailedConnect" && !natsFalse(v.Val) {
					return v.Pos()
				}
			case *ssa.Call:
				f, args := callTarget(&v.Call)
				if f != nil && packagePath(f) == natsPkg && f.Name() == "RetryOnFailedConnect" && receiver(f) == "" &&
					(len(args) == 0 || !natsFalse(args[0])) {
					return v.Pos()
				}
			}
		}
	}
	return token.NoPos
}

func natsOptionsField(addr *ssa.FieldAddr) string {
	ptr, ok := types.Unalias(addr.X.Type()).(*types.Pointer)
	if !ok {
		return ""
	}
	named, ok := types.Unalias(ptr.Elem()).(*types.Named)
	if !ok || named.Obj().Name() != "Options" || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != natsPkg {
		return ""
	}
	st, ok := named.Underlying().(*types.Struct)
	if !ok || addr.Field >= st.NumFields() {
		return ""
	}
	return st.Field(addr.Field).Name()
}

func natsFalse(v ssa.Value) bool {
	c, ok := v.(*ssa.Const)
	return ok && c.Value != nil && c.Value.Kind() == constant.Bool && !constant.BoolVal(c.Value)
}
