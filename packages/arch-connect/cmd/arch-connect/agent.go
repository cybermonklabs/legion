package main

import (
	"cmp"
	"encoding/json"
	"go/ast"
	"go/token"
	"go/types"
	"path"
	"slices"
	"sort"
	"strings"

	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

const (
	kindProcess    = "process"
	kindKubernetes = "kubernetes"
	kindStream     = "stream"
)

var agentKinds = map[string]string{
	kindProcess:    "Go SSA reads the program and leading words of each started command (exec, syscall, container commands in Kubernetes pod specs, commands handed to tmux, shell strings parsed with mvdan.cc/sh), following parameters to callers and interface methods to the concrete types bound; one row per started program, named by its program id, with where it runs (a child process, a tmux pane, a Kubernetes container or init container, found by following the container value to the pod spec field) and whether the starter waits (the command reaches Run, Output, CombinedOutput or Wait); each cobra command's run function, or main, is the receiving end.",
	kindKubernetes: "Go SSA reads typed client-go calls (kind from the result type), dynamic clients (GroupVersionResource, kind from a TypeMeta with the same group and version) and REST requests, with the namespace when the code fixes it.",
	kindStream:     "Go SSA traces each frame written with the frame codec's Writer or encoded with json.Marshal back to its concrete type, and each frame its Decode returns forward to the type switch case that handles it; each kind of JSON line read on a listened socket to the case that compares its kind field, the socket named by the environment variable that hands its path on; and each dial to the program that a start hands the dialed address, or a constant directory it is joined under.",
}

type agentIndex struct {
	w             *world
	funcs         []*ssa.Function
	fieldStores   map[*types.Var][]ssa.Value
	fieldStoreAt  map[*types.Var][]*ssa.Store
	closures      map[*ssa.Function][]*ssa.MakeClosure
	dynamic       map[*ssa.Function][]ssa.CallInstruction
	ready         bool
	binaries      map[*ssa.Function][]string
	reach         []map[*ssa.Function]bool
	globalField   map[*ssa.Global]map[int][]ssa.Value
	mains         []mainPackage
	entryArgs     map[*ssa.Parameter]string
	envSets       map[string][]agentEnvSet
	scripts       []string
	mapUpdates    map[string][]*ssa.MapUpdate
	fieldPointers map[*types.Var][]agentPointerUse
	guards        *agentGuards
}

type mainPackage struct {
	name string
	dir  string
	main *ssa.Function
	init *ssa.Function
}

var agentIndexes = map[*world]*agentIndex{}

func (w *world) agentIndex() *agentIndex {
	if ix, ok := agentIndexes[w]; ok {
		return ix
	}
	ix := &agentIndex{w: w, fieldStores: map[*types.Var][]ssa.Value{}, fieldStoreAt: map[*types.Var][]*ssa.Store{}, globalField: map[*ssa.Global]map[int][]ssa.Value{}, closures: map[*ssa.Function][]*ssa.MakeClosure{}, dynamic: map[*ssa.Function][]ssa.CallInstruction{}}
	agentIndexes[w] = ix
	var prog *ssa.Program
	for _, fn := range w.functions {
		prog = fn.Prog
		break
	}
	if prog == nil {
		ix.ready = true
		return ix
	}
	ix.funcs = agentSortedFunctions(prog)
	var dynamicCalls []ssa.CallInstruction
	for _, fn := range ix.funcs {
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				switch ins := ins.(type) {
				case *ssa.Store:
					if fa, ok := ins.Addr.(*ssa.FieldAddr); ok {
						if _, field := structField(fa.X.Type(), fa.Field, true); field != nil {
							ix.fieldStores[field] = append(ix.fieldStores[field], ins.Val)
							ix.fieldStoreAt[field] = append(ix.fieldStoreAt[field], ins)
						}
						if g, ok := fa.X.(*ssa.Global); ok {
							if ix.globalField[g] == nil {
								ix.globalField[g] = map[int][]ssa.Value{}
							}
							ix.globalField[g][fa.Field] = append(ix.globalField[g][fa.Field], ins.Val)
						}
					}
				case *ssa.MakeClosure:
					if callee, ok := ins.Fn.(*ssa.Function); ok {
						ix.closures[callee] = append(ix.closures[callee], ins)
					}
				}
				if call, ok := ins.(ssa.CallInstruction); ok && call.Common().StaticCallee() == nil && !call.Common().IsInvoke() {
					dynamicCalls = append(dynamicCalls, call)
				}
			}
		}
	}
	r := w.reader(nil)
	for _, call := range dynamicCalls {
		r.budget = 2000
		for _, target := range r.funcValues(vb{call.Common().Value, nil}, 3) {
			var fn *ssa.Function
			switch v := target.v.(type) {
			case *ssa.Function:
				fn = v
			case *ssa.MakeClosure:
				fn, _ = v.Fn.(*ssa.Function)
			}
			if fn != nil && !slices.Contains(ix.dynamic[fn], call) {
				ix.dynamic[fn] = append(ix.dynamic[fn], call)
			}
		}
	}
	ix.ready = true
	return ix
}

func agentSortedFunctions(prog *ssa.Program) []*ssa.Function {
	var fns []*ssa.Function
	for fn := range ssautil.AllFunctions(prog) {
		fns = append(fns, fn)
	}
	slices.SortFunc(fns, func(a, b *ssa.Function) int {
		return cmp.Or(strings.Compare(a.String(), b.String()), cmp.Compare(a.Pos(), b.Pos()))
	})
	return fns
}

func (ix *agentIndex) callers(fn *ssa.Function) []ssa.CallInstruction {
	var out []ssa.CallInstruction
	if node := ix.w.graph.Nodes[fn]; node != nil {
		for _, edge := range node.In {
			out = append(out, edge.Site)
		}
	}
	if ix.ready {
		out = append(out, ix.dynamic[fn]...)
	}
	return out
}

func (w *world) nodeSite(fn *ssa.Function, pos token.Pos, symbol string) (end, bool) {
	if w.nodes[pos] != nil {
		return w.functionSite(pos, symbol, fn)
	}
	syntax := fn.Syntax()
	if syntax == nil || !pos.IsValid() {
		return end{}, false
	}
	var start, stop token.Pos
	ast.Inspect(syntax, func(n ast.Node) bool {
		if start.IsValid() || n == nil {
			return false
		}
		switch n := n.(type) {
		case *ast.CaseClause:
			if n.Case == pos {
				start, stop = n.Case, n.Colon+1
			}
		case *ast.TypeAssertExpr:
			if n.Lparen == pos {
				start, stop = n.Pos(), n.End()
			}
		case *ast.CompositeLit:
			if n.Lbrace == pos {
				start, stop = n.Pos(), n.Lbrace+1
			}
		}
		return !start.IsValid()
	})
	if !start.IsValid() {
		return end{}, false
	}
	tf := w.fset.File(start)
	f, ok := w.files[tf]
	if !ok {
		return end{}, false
	}
	from, to := tf.Offset(start), tf.Offset(stop)
	if from >= to || to > len(f.text) {
		return end{}, false
	}
	at := w.fset.PositionFor(start, false)
	site := end{File: f.name, Line: at.Line, Col: at.Column, Symbol: symbol, Expr: string(f.text[from:to])}
	w.endFunctions[site] = functionKey(fn)
	return site, true
}

func (ix *agentIndex) findMains() []mainPackage {
	if ix.mains != nil {
		return ix.mains
	}
	ix.mains = []mainPackage{}
	for _, fn := range ix.funcs {
		if fn.Pkg == nil || fn.Pkg.Pkg.Name() != "main" || fn.Name() != "main" || fn.Signature.Recv() != nil || fn.Synthetic != "" || fn.Parent() != nil {
			continue
		}
		file := ix.w.fset.File(fn.Pos())
		f, ok := ix.w.files[file]
		if !ok {
			continue
		}
		dir := path.Dir(f.name)
		ix.mains = append(ix.mains, mainPackage{name: path.Base(dir), dir: dir, main: fn, init: fn.Pkg.Func("init")})
	}
	slices.SortFunc(ix.mains, func(a, b mainPackage) int { return strings.Compare(a.dir, b.dir) })
	return ix.mains
}

func (ix *agentIndex) reachBinaries(interest map[*ssa.Function]bool) {
	if ix.binaries == nil {
		ix.binaries = map[*ssa.Function][]string{}
	}
	mains := ix.findMains()
	if ix.reach == nil {
		ix.reach = make([]map[*ssa.Function]bool, len(mains))
		var rc *reachability
		for i, m := range mains {
			if rc == nil {
				rc = newReachability(m.main.Prog)
			}
			roots := []*ssa.Function{m.main}
			if m.init != nil {
				roots = append(roots, m.init)
			}
			ix.reach[i] = rc.reach(roots)
		}
	}
	for fn := range interest {
		if _, done := ix.binaries[fn]; done {
			continue
		}
		var in []string
		for i, m := range mains {
			if ix.reach[i][fn] || ix.reach[i][functionOrigin(fn)] {
				in = append(in, m.name)
			}
		}
		sort.Strings(in)
		ix.binaries[fn] = slices.Compact(in)
	}
}

func (ix *agentIndex) mainDir(name string) string {
	for _, m := range ix.findMains() {
		if m.name == name {
			return m.dir
		}
	}
	return ""
}

func runsIn(binaries []string) string {
	if len(binaries) == 0 {
		return "no main package in the loaded code reaches it"
	}
	return "runs in " + strings.Join(binaries, ", ")
}

func agentRows(worlds ...*world) []row {
	var rows []row
	procs, sites := agentProcess(worlds...)
	rows = append(rows, procs...)
	rows = append(rows, kubernetesRows(worlds...)...)
	rows = append(rows, streamRows(worlds...)...)
	rows = append(rows, agentSocketRows(worlds...)...)
	rows = append(rows, agentDialRows(procs, sites, worlds...)...)
	return agentMergeReadings(rows)
}

func agentMergeReadings(rows []row) []row {
	index := map[string]int{}
	hows := map[int][][]string{}
	var out []row
	for _, r := range rows {
		blank := slices.Clone(r.Via)
		for i := range blank {
			blank[i].How = ""
		}
		key, _ := json.Marshal(row{Kind: r.Kind, Name: r.Name, Call: r.Call, From: r.From, To: r.To, Join: r.Join, Via: blank})
		i, ok := index[string(key)]
		if !ok {
			i = len(out)
			index[string(key)] = i
			out = append(out, r)
			hows[i] = make([][]string, len(r.Via))
		}
		for v := range r.Via {
			if !slices.Contains(hows[i][v], r.Via[v].How) {
				hows[i][v] = append(hows[i][v], r.Via[v].How)
			}
		}
	}
	for i := range out {
		out[i].Via = slices.Clone(out[i].Via)
		for v := range out[i].Via {
			slices.Sort(hows[i][v])
			out[i].Via[v].How = strings.Join(hows[i][v], "; another reading: ")
		}
	}
	return out
}
