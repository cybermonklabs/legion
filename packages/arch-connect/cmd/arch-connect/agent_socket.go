package main

import (
	"go/ast"
	"go/token"
	"go/types"
	"reflect"
	"strings"

	"golang.org/x/tools/go/ssa"
)

func agentSocketRows(worlds ...*world) []row {
	var rows []row
	for _, w := range worlds {
		rows = append(rows, w.agentInboxRows()...)
	}
	return rows
}

func (w *world) agentInboxRows() []row {
	listens := map[*ssa.Call]bool{}
	for _, c := range w.calls {
		if call, ok := c.(*ssa.Call); ok && agentCalls(call, "net.Listen") {
			listens[call] = true
		}
	}
	if len(listens) == 0 {
		return nil
	}
	ix := w.agentIndex()
	var rows []row
	for _, c := range w.calls {
		call, ok := c.(*ssa.Call)
		if !ok || !agentCalls(call, "encoding/json.Unmarshal") {
			continue
		}
		r := w.reader(nil)
		_, args := callTarget(call.Common())
		listen := w.agentLineListen(r, args[0], listens)
		if listen == nil {
			continue
		}
		into, ok := peel(args[1]).(*ssa.Alloc)
		if !ok {
			continue
		}
		st, ok := into.Type().Underlying().(*types.Pointer).Elem().Underlying().(*types.Struct)
		if !ok {
			continue
		}
		fn := call.Parent()
		ix.reachBinaries(map[*ssa.Function]bool{fn: true})
		entries := w.agentEnvNames(listen.Common().Args[1], map[ssa.Value]bool{})
		stores, handed := []string{""}, "the socket's path is handed to no environment entry the reading finds"
		if len(entries) > 0 {
			stores = nil
			var where []string
			for _, e := range entries {
				stores = append(stores, e.name)
				where = append(where, e.name+" ("+r.agentWhere(e.fn, e.pos)+")")
			}
			handed = "the socket's path is handed to the child as " + strings.Join(where, " and as ")
		}
		listenAt := r.agentWhere(listen.Parent(), listen.Pos())
		for _, k := range agentKindCases(fn, into, st) {
			at, ok := w.nodeSite(fn, k.clause.Case, fn.String())
			if !ok {
				continue
			}
			to, ok := w.functionSite(fn.Pos(), fn.String(), fn)
			if !ok {
				to = at
			}
			how := "a case whose whole condition compares the " + st.Field(k.field).Name() + " field of a JSON line that " + shortFunc(fn) +
				" reads from a connection accepted on the socket that " + shortFunc(listen.Parent()) + " listens on (" + listenAt + ") takes the line; " + handed + "; " + runsIn(ix.binaries[fn])
			for _, store := range stores {
				rows = append(rows, row{Kind: kindStream, Name: k.name, From: []end{at}, To: []end{to},
					Join: join{"call", "the case's function handles the line"},
					Via:  []via{{Medium: "stream", Store: store, Name: k.name, Role: "receive", How: how}}})
			}
		}
	}
	return rows
}

func agentCalls(call *ssa.Call, name string) bool {
	f, _ := callTarget(call.Common())
	return f != nil && f.FullName() == name
}

func (w *world) agentLineListen(r *reader, line ssa.Value, listens map[*ssa.Call]bool) *ssa.Call {
	step := func(from ssa.Value, take func(*ssa.Call) (ssa.Value, bool)) ssa.Value {
		var next ssa.Value
		r.agentBack(vb{from, nil}, agentBackDepth, map[vb]bool{}, func(b vb) bool {
			if next != nil {
				return false
			}
			call, ok := b.v.(*ssa.Call)
			if x, isExtract := b.v.(*ssa.Extract); isExtract {
				call, ok = x.Tuple.(*ssa.Call)
			}
			if !ok {
				return true
			}
			if v, ok := take(call); ok {
				next = v
				return false
			}
			return true
		})
		return next
	}
	from := line
	for _, take := range []func(*ssa.Call) (ssa.Value, bool){
		func(c *ssa.Call) (ssa.Value, bool) { return agentFirstArg(c, agentBufioRead(c.Common())) },
		func(c *ssa.Call) (ssa.Value, bool) { return agentFirstArg(c, agentBufioReader(c.Common())) },
		func(c *ssa.Call) (ssa.Value, bool) {
			return c.Common().Value, c.Common().IsInvoke() && c.Common().Method.Name() == "Accept"
		},
		func(c *ssa.Call) (ssa.Value, bool) { return c, listens[c] },
	} {
		if from = step(from, take); from == nil {
			return nil
		}
	}
	return from.(*ssa.Call)
}

func agentFirstArg(c *ssa.Call, sought bool) (ssa.Value, bool) {
	if !sought {
		return nil, false
	}
	return c.Common().Args[0], true
}

type agentKindCase struct {
	clause *ast.CaseClause
	field  int
	name   string
}

func agentKindCases(fn *ssa.Function, into *ssa.Alloc, st *types.Struct) []agentKindCase {
	syntax := fn.Syntax()
	if syntax == nil {
		return nil
	}
	whole := map[token.Pos]*ast.CaseClause{}
	ast.Inspect(syntax, func(n ast.Node) bool {
		if cc, ok := n.(*ast.CaseClause); ok {
			for _, e := range cc.List {
				if be, ok := ast.Unparen(e).(*ast.BinaryExpr); ok {
					whole[be.OpPos] = cc
				}
			}
		}
		return true
	})
	var out []agentKindCase
	for _, b := range fn.Blocks {
		for _, ins := range b.Instrs {
			cmp, ok := ins.(*ssa.BinOp)
			if !ok || cmp.Op != token.EQL || whole[cmp.Pos()] == nil {
				continue
			}
			load, ok := cmp.X.(*ssa.UnOp)
			if !ok {
				continue
			}
			fa, ok := load.X.(*ssa.FieldAddr)
			if !ok || fa.X != into {
				continue
			}
			name, ok := agentConstString(cmp.Y)
			if !ok {
				continue
			}
			if name == "" {
				name = "(no " + reflect.StructTag(st.Tag(fa.Field)).Get("json") + ")"
			}
			out = append(out, agentKindCase{whole[cmp.Pos()], fa.Field, name})
		}
	}
	return out
}

type agentHandedEnv struct {
	name string
	fn   *ssa.Function
	pos  token.Pos
}

func (w *world) agentEnvNames(v ssa.Value, seen map[ssa.Value]bool) []agentHandedEnv {
	if seen[v] {
		return nil
	}
	seen[v] = true
	var out []agentHandedEnv
	for _, ref := range referrers(v) {
		switch u := ref.(type) {
		case *ssa.BinOp:
			if prefix, ok := agentConstString(u.X); ok && strings.HasSuffix(prefix, "=") {
				out = append(out, agentHandedEnv{strings.TrimSuffix(prefix, "="), u.Parent(), u.Pos()})
			}
		case *ssa.Store:
			fa, ok := u.Addr.(*ssa.FieldAddr)
			if !ok {
				continue
			}
			if _, f := structField(fa.X.Type(), fa.Field, true); f != nil {
				for _, read := range agentFieldReads(w.agentIndex(), f) {
					out = append(out, w.agentEnvNames(read, seen)...)
				}
			}
		}
	}
	return out
}
