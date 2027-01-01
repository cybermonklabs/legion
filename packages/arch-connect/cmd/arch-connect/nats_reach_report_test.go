package main

import (
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/callgraph/cha"
	"golang.org/x/tools/go/callgraph/vta"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

// TestNATSReachReport answers, for each target function and each production main of the envoy
// module, whether code that main may run reaches it. Edges: VTA calls over a CHA graph, function
// references (closures, method values, functions passed to libraries), and, for a value converted
// to an interface type, the methods of that interface (a library may call them). The analyzed code
// loads libraries without bodies, so reference and conversion edges stand for calls made inside a
// library. A library that asserts a converted value to another interface is not followed.
func TestNATSReachReport(t *testing.T) {
	root, targetsFile := os.Getenv("NATS_REACH_ROOT"), os.Getenv("NATS_REACH_TARGETS")
	if root == "" || targetsFile == "" {
		t.Skip("set NATS_REACH_ROOT and NATS_REACH_TARGETS")
	}
	data, err := os.ReadFile(targetsFile)
	if err != nil {
		t.Fatal(err)
	}
	w, err := load(root, filepath.Join(root, "packages/envoy"))
	if err != nil {
		t.Fatal(err)
	}
	var prog *ssa.Program
	for _, fn := range w.functions {
		prog = fn.Prog
		break
	}
	all := ssautil.AllFunctions(prog)
	byName := map[string]*ssa.Function{}
	for fn := range all {
		byName[fn.String()] = fn
	}
	cg := vta.CallGraph(all, cha.CallGraph(prog))
	interfaceMethods := func(mi *ssa.MakeInterface) []*ssa.Function {
		iface, ok := mi.Type().Underlying().(*types.Interface)
		if !ok || types.IsInterface(mi.X.Type()) {
			return nil
		}
		var out []*ssa.Function
		mset := prog.MethodSets.MethodSet(mi.X.Type())
		for i := 0; i < iface.NumMethods(); i++ {
			m := iface.Method(i)
			if sel := mset.Lookup(m.Pkg(), m.Name()); sel != nil {
				if fn := prog.MethodValue(sel); fn != nil {
					out = append(out, fn)
				}
			}
		}
		return out
	}
	succ := func(fn *ssa.Function) []*ssa.Function {
		var out []*ssa.Function
		if n := cg.Nodes[fn]; n != nil {
			for _, e := range n.Out {
				out = append(out, e.Callee.Func)
			}
		}
		out = append(out, fn.AnonFuncs...)
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				for _, op := range ins.Operands(nil) {
					if op == nil || *op == nil {
						continue
					}
					if f, ok := (*op).(*ssa.Function); ok {
						out = append(out, f)
					}
				}
				if mi, ok := ins.(*ssa.MakeInterface); ok {
					out = append(out, interfaceMethods(mi)...)
				}
			}
		}
		return out
	}
	mains := []string{"audit-reader", "cipher", "cipher-helper", "cipherd", "dispatch", "dispatch-grant", "envoy-probe", "event-jobs", "intake-receiver", "listener", "merge-bot-check", "merge-window"}
	targets := strings.Split(strings.TrimSpace(string(data)), "\n")
	reachedBy := map[string][]string{}
	pathFrom := map[string]string{}
	for _, m := range mains {
		parent := map[*ssa.Function]*ssa.Function{}
		var queue []*ssa.Function
		for _, name := range []string{"main", "init"} {
			fn := byName["github.com/sjawhar/envoy/cmd/"+m+"."+name]
			if fn == nil {
				t.Logf("root %s.%s: not found", m, name)
				continue
			}
			parent[fn] = nil
			queue = append(queue, fn)
		}
		for len(queue) > 0 {
			fn := queue[0]
			queue = queue[1:]
			for _, next := range succ(fn) {
				if next == nil {
					continue
				}
				if _, seen := parent[next]; !seen {
					parent[next] = fn
					queue = append(queue, next)
				}
			}
		}
		t.Logf("%s reaches %d of %d functions", m, len(parent), len(all))
		for _, target := range targets {
			fn := byName[target]
			if _, ok := parent[fn]; fn == nil || !ok {
				continue
			}
			reachedBy[target] = append(reachedBy[target], m)
			if _, ok := pathFrom[target]; !ok {
				var path []string
				for f := fn; f != nil; f = parent[f] {
					path = append(path, f.String())
				}
				slices.Reverse(path)
				pathFrom[target] = strings.Join(path, " -> ")
			}
		}
	}
	for _, target := range targets {
		switch {
		case byName[target] == nil:
			t.Logf("TARGET %s: NOT FOUND in the program", target)
		case len(reachedBy[target]) == 0:
			t.Logf("TARGET %s: NOT REACHED by any of the %d mains", target, len(mains))
		default:
			t.Logf("TARGET %s: REACHED by %s; a path from the first: %s", target, strings.Join(reachedBy[target], ","), pathFrom[target])
		}
	}
}
