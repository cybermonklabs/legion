package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/ssa"
)

type httpProxyServer struct {
	reader  *ssa.Function
	header  ssa.CallInstruction
	handler *ssa.Function
	path    string
	served  string
	how     string
}

type httpProxyUse struct {
	user string
	how  string
}

func (w *world) httpProxiedRows() []row {
	servers := w.httpProxyServers()
	if len(servers) == 0 {
		return nil
	}
	var rows []row
	for _, store := range w.httpFieldStores("*net/http.Transport", "Proxy") {
		use, ok := w.httpProxyOf(store)
		if !ok {
			continue
		}
		var matched []httpProxyServer
		for _, s := range servers {
			if at, ok := w.httpComparesWith(s.reader, use.user); ok {
				s.how = fmt.Sprintf("the server side reads that credential: %s reads the Proxy-Authorization header at %s and compares a user with %q at %s; %s runs it (%s) and is the Handler of the http.Server stored at %s",
					httpShortName(s.reader), positionOf(w, s.header), use.user, at, httpShortName(s.handler), s.path, s.served)
				matched = append(matched, s)
			}
		}
		if len(matched) == 0 {
			continue
		}
		builder := store.Parent()
		for builder.Parent() != nil {
			builder = builder.Parent()
		}
		node := w.graph.Nodes[builder]
		if node == nil {
			continue
		}
		edges := slices.Clone(node.In)
		slices.SortStableFunc(edges, func(a, b *callgraph.Edge) int { return w.httpPosCompare(a.Site.Pos(), b.Site.Pos()) })
		for _, edge := range edges {
			call, ok := edge.Site.(*ssa.Call)
			if !ok || call.Common().StaticCallee() != builder {
				continue
			}
			sends, escapes := w.httpClientSends(call, 0)
			sites := sends
			if escapes || len(sends) == 0 {
				sites = append([]ssa.CallInstruction{call}, sends...)
			}
			for _, site := range sites {
				if r, ok := w.httpProxiedRow(site, call, builder, store, use, matched); ok {
					rows = append(rows, r)
				}
			}
		}
	}
	return rows
}

func (w *world) httpProxiedRow(site ssa.CallInstruction, built *ssa.Call, builder *ssa.Function, store *ssa.Store, use httpProxyUse, servers []httpProxyServer) (row, bool) {
	at, ok := w.callSite(site)
	if !ok {
		return row{}, false
	}
	how := []string{}
	if site == ssa.CallInstruction(built) {
		how = append(how, fmt.Sprintf("%s at %s builds the http.Client this function goes on with", httpShortName(builder), positionOf(w, built)))
	} else {
		f, _ := callTarget(site.Common())
		how = append(how, fmt.Sprintf("%s at %s sends on the http.Client %s builds at %s", f.FullName(), positionOf(w, site), httpShortName(builder), positionOf(w, built)))
	}
	how = append(how, fmt.Sprintf("that client's transport takes its proxy from the Proxy set at %s: %s", w.httpAt(store.Pos()), use.how))
	var ends []end
	for _, s := range servers {
		how = append(how, s.how)
		if e, ok := w.httpFuncEnd(s.handler); ok && !slices.Contains(ends, e) {
			ends = append(ends, e)
		}
	}
	v := via{Medium: "http", Name: "proxy request", Role: "call", Waits: true, How: strings.Join(how, "; ")}
	r := row{Kind: "http", Name: "proxy request", From: []end{at}, Join: join{"call", "proxy user " + strconv.Quote(use.user)}}
	switch len(ends) {
	case 0:
		return row{}, false
	case 1:
		r.To = ends
	default:
		names := make([]string, len(ends))
		for i, e := range ends {
			names[i] = e.Symbol
		}
		r.To = openEnd{fmt.Sprintf("%d proxy servers read the user %q: %s", len(ends), use.user, strings.Join(names, ", "))}
		v.Open = "several proxy servers"
	}
	r.Via = []via{v}
	return r, true
}

func (w *world) httpFuncEnd(fn *ssa.Function) (end, bool) {
	if obj, ok := fn.Object().(*types.Func); ok {
		return w.functionSite(obj.Pos(), obj.FullName(), fn)
	}
	return w.functionSite(fn.Pos(), fn.String(), fn)
}

func (w *world) httpFieldStores(structType, field string) []*ssa.Store {
	var out []*ssa.Store
	for key, stores := range w.fieldStoreSites() {
		if key.structType != structType {
			continue
		}
		for _, s := range stores {
			fa := s.Addr.(*ssa.FieldAddr)
			if httpFieldName(fa) == strings.TrimPrefix(structType, "*")+"."+field {
				out = append(out, s)
			}
		}
	}
	slices.SortFunc(out, func(a, b *ssa.Store) int { return w.httpPosCompare(a.Pos(), b.Pos()) })
	return out
}

func (w *world) httpProxyOf(store *ssa.Store) (httpProxyUse, bool) {
	var urls []ssa.Value
	what := ""
	switch v := peel(store.Val).(type) {
	case *ssa.Call:
		f, args := callTarget(v.Common())
		if packagePath(f) != "net/http" || f.Name() != "ProxyURL" || len(args) != 1 {
			return httpProxyUse{}, false
		}
		urls, what = args, "http.ProxyURL of "
	default:
		fn := function(v)
		if fn == nil || len(fn.Blocks) == 0 {
			return httpProxyUse{}, false
		}
		for _, b := range fn.Blocks {
			ret, ok := b.Instrs[len(b.Instrs)-1].(*ssa.Return)
			if !ok || len(ret.Results) == 0 || isNilConst(ret.Results[0]) {
				continue
			}
			urls = append(urls, ret.Results[0])
		}
		what = fmt.Sprintf("the function at %s, which returns ", w.httpAt(fn.Pos()))
	}
	if len(urls) == 0 {
		return httpProxyUse{}, false
	}
	user, texts := "", []string{}
	for _, u := range urls {
		got, text, ok := w.httpProxyUser(u, 0)
		if !ok || (user != "" && got != user) {
			return httpProxyUse{}, false
		}
		user = got
		if !slices.Contains(texts, text) {
			texts = append(texts, text)
		}
	}
	return httpProxyUse{user: user, how: what + strings.Join(texts, ", or ")}, true
}

func (w *world) httpProxyUser(v ssa.Value, depth int) (string, string, bool) {
	if depth > 4 {
		return "", "", false
	}
	v = peel(v)
	if alloc, ok := v.(*ssa.Alloc); ok {
		return w.httpURLUser(alloc)
	}
	key, name, ok := httpUnexportedFieldOf(v)
	if !ok {
		return "", "", false
	}
	stores := slices.Clone(w.fieldStoreSites()[key])
	if len(stores) == 0 || len(stores) > 8 {
		return "", "", false
	}
	slices.SortFunc(stores, func(a, b *ssa.Store) int { return w.httpPosCompare(a.Pos(), b.Pos()) })
	user := ""
	var texts []string
	for _, s := range stores {
		got, text, ok := w.httpProxyUser(s.Val, depth+1)
		if !ok || (user != "" && got != user) {
			return "", "", false
		}
		user = got
		texts = append(texts, w.httpAt(s.Pos())+": "+text)
	}
	return user, fmt.Sprintf("field %s, which only these stores set: %s", name, strings.Join(texts, "; ")), true
}

func (w *world) httpURLUser(alloc *ssa.Alloc) (string, string, bool) {
	pointer, ok := alloc.Type().(*types.Pointer)
	if !ok || types.TypeString(pointer.Elem(), nil) != "net/url.URL" {
		return "", "", false
	}
	user, at, copied := "", "", ""
	for _, ref := range *alloc.Referrers() {
		switch r := ref.(type) {
		case *ssa.Store:
			if r.Addr == alloc {
				copied = ", a copy of " + w.httpOrigin(r.Val, 0) + ","
			}
		case *ssa.FieldAddr:
			if httpFieldName(r) != "net/url.URL.User" {
				continue
			}
			for _, use := range *r.Referrers() {
				s, ok := use.(*ssa.Store)
				if !ok || s.Addr != r {
					continue
				}
				call, ok := s.Val.(*ssa.Call)
				if !ok {
					return "", "", false
				}
				f, args := callTarget(call.Common())
				if packagePath(f) != "net/url" || (f.Name() != "UserPassword" && f.Name() != "User") || len(args) == 0 {
					return "", "", false
				}
				k, ok := args[0].(*ssa.Const)
				if !ok {
					return "", "", false
				}
				name, ok := httpConstString(k)
				if !ok || name == "" || (user != "" && name != user) {
					return "", "", false
				}
				user, at = name, "url."+f.Name()+" at "+positionOf(w, call)
				if n, ok := w.nodes[call.Pos()].(*ast.CallExpr); ok && len(n.Args) > 0 {
					if c := w.httpConstName(n.Args[0]); c != "" {
						at += " (" + c + ")"
					}
				}
			}
		}
	}
	if user == "" {
		return "", "", false
	}
	return user, fmt.Sprintf("the url.URL made at %s%s with its user set to %q by %s", w.httpAt(alloc.Pos()), copied, user, at), true
}

func (w *world) httpOrigin(v ssa.Value, depth int) string {
	v = peel(v)
	if depth > 3 {
		return httpDescribe(v)
	}
	if load, ok := v.(*ssa.UnOp); ok && load.Op == token.MUL {
		if fa, ok := load.X.(*ssa.FieldAddr); ok {
			return w.httpFieldOrigin(fa.X.Type(), fa.Field, depth)
		}
		return "what " + w.httpOrigin(load.X, depth+1) + " points to"
	}
	if f, ok := v.(*ssa.Field); ok {
		return w.httpFieldOrigin(types.NewPointer(f.X.Type()), f.Field, depth)
	}
	var call *ssa.Call
	switch x := v.(type) {
	case *ssa.Call:
		call = x
	case *ssa.Extract:
		call, _ = x.Tuple.(*ssa.Call)
	}
	if call != nil {
		f, args := callTarget(call.Common())
		if f == nil {
			return httpDescribe(v)
		}
		var shown []string
		for _, a := range args {
			if k, ok := a.(*ssa.Const); ok && k.Value != nil && k.Value.Kind() == constant.String {
				shown = append(shown, k.Value.ExactString())
			} else {
				shown = append(shown, w.httpOrigin(a, depth+1))
			}
		}
		return fmt.Sprintf("%s(%s) at %s", f.FullName(), strings.Join(shown, ", "), positionOf(w, call))
	}
	return httpDescribe(v)
}

func (w *world) httpFieldOrigin(structType types.Type, index, depth int) string {
	ptr, ok := structType.Underlying().(*types.Pointer)
	if !ok {
		return "a field"
	}
	st, ok := ptr.Elem().Underlying().(*types.Struct)
	if !ok || index >= st.NumFields() {
		return "a field"
	}
	name := namedType(structType) + "." + st.Field(index).Name()
	stores := slices.Clone(w.fieldStoreSites()[fieldKey{types.TypeString(structType, nil), index}])
	if len(stores) == 0 || len(stores) > 4 {
		return "field " + name
	}
	slices.SortFunc(stores, func(a, b *ssa.Store) int { return w.httpPosCompare(a.Pos(), b.Pos()) })
	var texts []string
	for _, s := range stores {
		texts = append(texts, w.httpAt(s.Pos())+" stores "+w.httpOrigin(s.Val, depth+1))
	}
	return fmt.Sprintf("field %s (%s)", name, strings.Join(texts, "; "))
}

func (w *world) httpClientSends(v ssa.Value, depth int) ([]ssa.CallInstruction, bool) {
	refs := v.Referrers()
	if refs == nil {
		return nil, false
	}
	var sends []ssa.CallInstruction
	escapes := false
	for _, ref := range *refs {
		call, ok := ref.(ssa.CallInstruction)
		if !ok {
			if _, debug := ref.(*ssa.DebugRef); !debug {
				escapes = true
			}
			continue
		}
		c := call.Common()
		f, _ := callTarget(c)
		if packagePath(f) == "net/http" && receiver(f) == "Client" && len(c.Args) > 0 && c.Args[0] == v {
			switch f.Name() {
			case "Do", "Get", "Head", "Post", "PostForm":
				sends = append(sends, call)
			}
			continue
		}
		g := c.StaticCallee()
		i := slices.Index(c.Args, v)
		node := w.graph.Nodes[g]
		if g == nil || i < 0 || i >= len(g.Params) || len(g.Blocks) == 0 || depth >= 2 || node == nil || len(node.In) != 1 {
			escapes = true
			continue
		}
		more, out := w.httpClientSends(g.Params[i], depth+1)
		sends = append(sends, more...)
		escapes = escapes || out
	}
	return sends, escapes
}

func (w *world) httpProxyServers() []httpProxyServer {
	var out []httpProxyServer
	handlers := w.httpFieldStores("*net/http.Server", "Handler")
	for _, call := range w.calls {
		f, args := callTarget(call.Common())
		if packagePath(f) != "net/http" || receiver(f) != "Header" || f.Name() != "Get" || len(args) != 1 {
			continue
		}
		if k, ok := args[0].(*ssa.Const); !ok || !httpIsHeaderName(k, "Proxy-Authorization") {
			continue
		}
		reader := call.Parent()
		for _, store := range handlers {
			for _, h := range w.httpHandlerFuncs(store.Val) {
				path, ok := w.httpCallPath(h, reader, 3)
				if !ok || slices.ContainsFunc(out, func(s httpProxyServer) bool { return s.handler == h && s.reader == reader }) {
					continue
				}
				out = append(out, httpProxyServer{reader: reader, header: call, handler: h, path: path, served: w.httpAt(store.Pos())})
			}
		}
	}
	return out
}

func httpIsHeaderName(k *ssa.Const, name string) bool {
	s, ok := httpConstString(k)
	return ok && strings.EqualFold(s, name)
}

func (w *world) httpComparesWith(fn *ssa.Function, user string) (string, bool) {
	seen := map[*ssa.Function]bool{}
	var visit func(g *ssa.Function, depth int) (string, bool)
	visit = func(g *ssa.Function, depth int) (string, bool) {
		if g == nil || seen[g] || depth > 3 || len(g.Blocks) == 0 {
			return "", false
		}
		seen[g] = true
		var callees []*ssa.Function
		for _, b := range g.Blocks {
			for _, ins := range b.Instrs {
				switch x := ins.(type) {
				case *ssa.BinOp:
					if (x.Op != token.EQL && x.Op != token.NEQ) || !httpIsString(x.X.Type()) {
						continue
					}
					for _, side := range []ssa.Value{x.X, x.Y} {
						if k, ok := side.(*ssa.Const); ok {
							if s, ok := httpConstString(k); ok && s == user {
								return fmt.Sprintf("%s in %s", w.httpAt(x.Pos()), httpShortName(g)), true
							}
						}
					}
				case ssa.CallInstruction:
					if callee := x.Common().StaticCallee(); callee != nil {
						callees = append(callees, callee)
					}
				}
			}
		}
		for _, callee := range callees {
			if at, ok := visit(callee, depth+1); ok {
				return at, true
			}
		}
		return "", false
	}
	return visit(fn, 0)
}

func (w *world) httpHandlerFuncs(v ssa.Value) []*ssa.Function {
	var out []*ssa.Function
	add := func(x ssa.Value) {
		if fn := function(peel(x)); fn != nil {
			if fn.Synthetic != "" {
				if obj, ok := fn.Object().(*types.Func); ok && w.functions[obj] != nil {
					fn = w.functions[obj]
				}
			}
			out = append(out, fn)
		}
	}
	add(v)
	if call, ok := peel(v).(*ssa.Call); ok {
		for _, a := range call.Common().Args {
			add(a)
		}
	}
	return out
}

func (w *world) httpCallPath(from, to *ssa.Function, depth int) (string, bool) {
	if from == to {
		return "itself", true
	}
	node := w.graph.Nodes[from]
	if node == nil || depth == 0 {
		return "", false
	}
	for _, edge := range node.Out {
		if path, ok := w.httpCallPath(edge.Callee.Func, to, depth-1); ok {
			step := "calls " + httpShortName(edge.Callee.Func) + " at " + positionOf(w, edge.Site)
			if path != "itself" {
				step += ", which " + path
			}
			return step, true
		}
	}
	return "", false
}
