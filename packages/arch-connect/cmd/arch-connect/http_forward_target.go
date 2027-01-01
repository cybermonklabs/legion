package main

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

type httpForwardTarget struct {
	host    string
	says    []string
	open    string
	through string
	runtime []ssa.Value
}

type httpHostFinding struct {
	host  string
	what  string
	fixed bool
	value ssa.Value
}

const (
	httpNewSingleHost  = "net/http/httputil.NewSingleHostReverseProxy"
	httpProxySetURL    = "(*net/http/httputil.ProxyRequest).SetURL"
	httpReverseProxyTy = "net/http/httputil.ReverseProxy"
)

func (w *world) httpForwardTargetOf(v ssa.Value) httpForwardTarget {
	proxies, why := w.httpReverseProxies(v, 0, map[ssa.Value]bool{})
	if why != "" || len(proxies) == 0 {
		if why == "" {
			why = "a value no rule here follows: " + httpDescribe(v)
		}
		return httpForwardTarget{open: "the reverse proxy is " + why + ", so its target is not known before run time"}
	}
	var found []httpHostFinding
	var throughs []string
	for _, p := range proxies {
		fs, through := w.httpProxyTarget(p)
		found = append(found, fs...)
		if through != "" && !slices.Contains(throughs, through) {
			throughs = append(throughs, through)
		}
	}
	t := httpForwardTarget{through: strings.Join(throughs, "; ")}
	var runtime []string
	var values []ssa.Value
	shown := true
	for _, f := range found {
		t.says = append(t.says, f.what)
		switch {
		case !f.fixed:
			runtime = append(runtime, f.what)
			values = append(values, f.value)
			shown = shown && f.value != nil
		case t.host == "":
			t.host = f.host
		case t.host != f.host:
			runtime = append(runtime, "the proxies set different hosts ("+t.host+", "+f.host+")")
			shown = false
		}
	}
	if shown {
		t.runtime = values
	}
	switch {
	case len(runtime) > 0:
		t.host, t.open = "", "the proxy's target host is set at run time: "+strings.Join(runtime, "; ")
	case t.host == "":
		t.open = "the proxy's Rewrite or Director sets no target host the code shows"
	case !httpServiceHostName(t.host):
		t.open = "the proxy's target host " + t.host + " is not an outside service's, and no rule here ties it to a server of the loaded code"
	case t.through != "":
		t.open = "the request goes first to the proxy its transport names (" + t.through + "), which chooses where it goes on"
	}
	if t.open != "" {
		t.host = ""
	}
	return t
}

func (w *world) httpReverseProxies(v ssa.Value, depth int, seen map[ssa.Value]bool) ([]ssa.Value, string) {
	v = peel(v)
	if seen[v] {
		return nil, ""
	}
	seen[v] = true
	if depth > 6 {
		return nil, httpDescribe(v) + ", followed too far"
	}
	var from []ssa.Value
	switch x := v.(type) {
	case *ssa.Alloc:
		if httpIsNamed(x.Type(), httpReverseProxyTy) {
			return []ssa.Value{x}, ""
		}
	case *ssa.Call:
		callee := x.Common().StaticCallee()
		if callee == nil {
			break
		}
		if callee.String() == httpNewSingleHost {
			return []ssa.Value{x}, ""
		}
		from = httpReturned(callee, 0)
	case *ssa.Extract:
		if call, ok := x.Tuple.(*ssa.Call); ok {
			if callee := call.Common().StaticCallee(); callee != nil {
				from = httpReturned(callee, x.Index)
			}
		}
	case *ssa.FreeVar:
		from = httpBindings(x)
	case *ssa.Phi:
		from = x.Edges
	case *ssa.UnOp:
		if x.Op != token.MUL {
			break
		}
		switch a := x.X.(type) {
		case *ssa.FieldAddr:
			for _, s := range w.fieldStoreSites()[fieldKey{types.TypeString(a.X.Type(), nil), a.Field}] {
				from = append(from, s.Val)
			}
		case *ssa.FreeVar, *ssa.Alloc:
			from = httpCellStores(a, 0)
		}
	case *ssa.Parameter:
		return nil, "parameter " + x.Name() + " of " + httpShortName(x.Parent())
	}
	if len(from) == 0 {
		return nil, httpDescribe(v)
	}
	var out []ssa.Value
	for _, f := range from {
		got, why := w.httpReverseProxies(f, depth+1, seen)
		if why != "" {
			return nil, why
		}
		for _, g := range got {
			if !slices.Contains(out, g) {
				out = append(out, g)
			}
		}
	}
	return out, ""
}

func httpReturned(fn *ssa.Function, i int) []ssa.Value {
	var out []ssa.Value
	for _, b := range fn.Blocks {
		if len(b.Instrs) == 0 {
			continue
		}
		if ret, ok := b.Instrs[len(b.Instrs)-1].(*ssa.Return); ok && i < len(ret.Results) {
			out = append(out, ret.Results[i])
		}
	}
	return out
}

func httpBindings(fv *ssa.FreeVar) []ssa.Value {
	fn := fv.Parent()
	i := slices.Index(fn.FreeVars, fv)
	if i < 0 || fn.Parent() == nil {
		return nil
	}
	var out []ssa.Value
	for _, b := range fn.Parent().Blocks {
		for _, ins := range b.Instrs {
			if mc, ok := ins.(*ssa.MakeClosure); ok && mc.Fn == fn && i < len(mc.Bindings) {
				out = append(out, mc.Bindings[i])
			}
		}
	}
	return out
}

func httpCellStores(cell ssa.Value, depth int) []ssa.Value {
	if depth > 4 {
		return nil
	}
	switch c := cell.(type) {
	case *ssa.FreeVar:
		var out []ssa.Value
		for _, b := range httpBindings(c) {
			out = append(out, httpCellStores(b, depth+1)...)
		}
		return out
	case *ssa.Alloc:
		var out []ssa.Value
		for _, ref := range *c.Referrers() {
			if s, ok := ref.(*ssa.Store); ok && s.Addr == c {
				out = append(out, s.Val)
			}
		}
		return out
	}
	return nil
}

func httpIsNamed(t types.Type, name string) bool {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path()+"."+n.Obj().Name() == name
}

func httpAllocStores(alloc ssa.Value) map[string][]*ssa.Store {
	out := map[string][]*ssa.Store{}
	for _, ref := range *alloc.Referrers() {
		fa, ok := ref.(*ssa.FieldAddr)
		if !ok {
			continue
		}
		for _, use := range *fa.Referrers() {
			if s, ok := use.(*ssa.Store); ok && s.Addr == fa {
				out[httpFieldName(fa)] = append(out[httpFieldName(fa)], s)
			}
		}
	}
	return out
}

func (w *world) httpProxyTarget(p ssa.Value) ([]httpHostFinding, string) {
	if call, ok := p.(*ssa.Call); ok {
		target := call.Common().Args[0]
		f := w.httpURLHost(target)
		f.what = fmt.Sprintf("%s at %s makes the proxy; its target's host is %s", httpNewSingleHost, positionOf(w, call), f.what)
		return []httpHostFinding{f}, ""
	}
	stores := httpAllocStores(p)
	var out []httpHostFinding
	for _, field := range []string{"Rewrite", "Director"} {
		for _, s := range stores[httpReverseProxyTy+"."+field] {
			fn := httpWrittenFunc(s.Val)
			if fn == nil {
				out = append(out, httpHostFinding{what: fmt.Sprintf("the %s stored at %s is %s", field, w.httpAt(s.Pos()), httpDescribe(s.Val))})
				continue
			}
			found := w.httpRewriteHosts(fn, field == "Director")
			if len(found) == 0 {
				out = append(out, httpHostFinding{what: fmt.Sprintf("the %s at %s sets no host on the outgoing request's URL", field, w.httpAt(fn.Pos()))})
			}
			for _, f := range found {
				f.what = fmt.Sprintf("the %s at %s %s", field, w.httpAt(fn.Pos()), f.what)
				out = append(out, f)
			}
		}
	}
	if len(stores[httpReverseProxyTy+".Rewrite"])+len(stores[httpReverseProxyTy+".Director"]) == 0 {
		out = append(out, httpHostFinding{what: "the reverse proxy made at " + w.httpAt(p.Pos()) + " sets neither Rewrite nor Director"})
	}
	through := ""
	for _, s := range stores[httpReverseProxyTy+".Transport"] {
		if proxy := w.httpTransportProxy(s.Val); proxy != "" {
			through = proxy
		}
	}
	return out, through
}

func httpWrittenFunc(v ssa.Value) *ssa.Function {
	switch x := peel(v).(type) {
	case *ssa.Function:
		return x
	case *ssa.MakeClosure:
		if fn, ok := x.Fn.(*ssa.Function); ok {
			return fn
		}
	}
	return nil
}

func (w *world) httpRewriteHosts(fn *ssa.Function, director bool) []httpHostFinding {
	if len(fn.Params) != 1 {
		return nil
	}
	param := fn.Params[0]
	var out []httpHostFinding
	for _, b := range fn.Blocks {
		for _, ins := range b.Instrs {
			switch x := ins.(type) {
			case *ssa.Store:
				fa, ok := x.Addr.(*ssa.FieldAddr)
				if !ok {
					continue
				}
				switch {
				case httpFieldName(fa) == "net/url.URL.Host" && httpOutURL(fa.X, param, director):
					f := w.httpHostValueOf(x.Val, param, director)
					f.what = "sets the URL's host at " + w.httpAt(x.Pos()) + " to " + f.what
					out = append(out, f)
				case httpFieldName(fa) == "net/http.Request.URL" && httpOutRequest(fa.X, param, director):
					f := w.httpURLHost(x.Val)
					f.what = "sets the URL at " + w.httpAt(x.Pos()) + " to one whose host is " + f.what
					out = append(out, f)
				}
			case *ssa.Call:
				callee := x.Common().StaticCallee()
				if callee == nil || callee.String() != httpProxySetURL || len(x.Common().Args) != 2 || x.Common().Args[0] != param {
					continue
				}
				f := w.httpURLHost(x.Common().Args[1])
				f.what = "calls SetURL at " + w.httpAt(x.Pos()) + " with a URL whose host is " + f.what
				out = append(out, f)
			}
		}
	}
	return out
}

func httpOutRequest(v ssa.Value, param *ssa.Parameter, director bool) bool {
	if director {
		return v == param
	}
	return httpLoadsFieldOf(v, param, "net/http/httputil.ProxyRequest.Out")
}

func httpOutURL(v ssa.Value, param *ssa.Parameter, director bool) bool {
	load, ok := v.(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return false
	}
	fa, ok := load.X.(*ssa.FieldAddr)
	return ok && httpFieldName(fa) == "net/http.Request.URL" && httpOutRequest(fa.X, param, director)
}

func httpLoadsFieldOf(v, x ssa.Value, name string) bool {
	load, ok := v.(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return false
	}
	fa, ok := load.X.(*ssa.FieldAddr)
	return ok && fa.X == x && httpFieldName(fa) == name
}

func (w *world) httpHostValueOf(v ssa.Value, param *ssa.Parameter, director bool) httpHostFinding {
	if k, ok := peel(v).(*ssa.Const); ok {
		if s, ok := httpConstString(k); ok {
			return httpHostFinding{host: s, what: fmt.Sprintf("%q", s), fixed: s != ""}
		}
	}
	if load, ok := v.(*ssa.UnOp); ok && load.Op == token.MUL {
		if fa, ok := load.X.(*ssa.FieldAddr); ok && httpFieldName(fa) == "net/http.Request.Host" {
			in := director && fa.X == param
			if !director {
				in = httpLoadsFieldOf(fa.X, param, "net/http/httputil.ProxyRequest.In")
			}
			if in {
				return httpHostFinding{what: "the Host of the request it serves, which the caller chooses"}
			}
		}
	}
	return httpHostFinding{what: w.httpRuntimeText(v), value: v}
}

func (w *world) httpURLHost(v ssa.Value) httpHostFinding {
	v = peel(v)
	if alloc, ok := v.(*ssa.Alloc); ok && httpIsNamed(alloc.Type(), "net/url.URL") {
		stores := httpAllocStores(alloc)["net/url.URL.Host"]
		if len(stores) == 1 {
			return w.httpHostValueOf(stores[0].Val, nil, false)
		}
		if len(stores) == 0 {
			return httpHostFinding{what: "empty (the url.URL made at " + w.httpAt(alloc.Pos()) + " sets no Host)"}
		}
	}
	var call *ssa.Call
	switch x := v.(type) {
	case *ssa.Call:
		call = x
	case *ssa.Extract:
		call, _ = x.Tuple.(*ssa.Call)
	}
	if call != nil {
		if callee := call.Common().StaticCallee(); callee != nil && callee.String() == "net/url.Parse" {
			if k, ok := call.Common().Args[0].(*ssa.Const); ok && k.Value != nil && k.Value.Kind() == constant.String {
				if u, err := url.Parse(constant.StringVal(k.Value)); err == nil && u.Host != "" {
					return httpHostFinding{host: u.Host, fixed: true, what: fmt.Sprintf("%q (net/url.Parse of %s at %s)", u.Host, k.Value.ExactString(), positionOf(w, call))}
				}
			}
		}
	}
	return httpHostFinding{what: "that of " + w.httpRuntimeText(v)}
}

func (w *world) httpRuntimeText(v ssa.Value) string {
	if fv, ok := peel(v).(*ssa.FreeVar); ok && fv.Parent().Parent() != nil {
		return fmt.Sprintf("%s, a variable of %s set at run time", fv.Name(), httpShortName(fv.Parent().Parent()))
	}
	if load, ok := v.(*ssa.UnOp); ok && load.Op == token.MUL {
		if fv, ok := load.X.(*ssa.FreeVar); ok && fv.Parent().Parent() != nil {
			return fmt.Sprintf("%s, a variable of %s set at run time", fv.Name(), httpShortName(fv.Parent().Parent()))
		}
	}
	return w.httpOrigin(v, 0) + ", set at run time"
}

func (w *world) httpTransportProxy(v ssa.Value) string {
	alloc, ok := peel(v).(*ssa.Alloc)
	if !ok || !httpIsNamed(alloc.Type(), "net/http.Transport") {
		return ""
	}
	for _, s := range httpAllocStores(alloc)["net/http.Transport.Proxy"] {
		if k, ok := s.Val.(*ssa.Const); ok && k.IsNil() {
			continue
		}
		return "the Proxy set at " + w.httpAt(s.Pos())
	}
	return ""
}

func (w *world) httpBoundHostRows(call ssa.CallInstruction, t httpForwardTarget, cmps []httpHostCmp, base row) []row {
	if _, open := base.To.(openEnd); !open || len(t.runtime) == 0 || len(cmps) == 0 || len(base.Via) != 1 {
		return nil
	}
	fn := call.Parent()
	type targetRead struct {
		base ssa.Value
		host int
		what string
	}
	var reads []targetRead
	var others []string
	for _, v := range t.runtime {
		for _, s := range httpHostStores(v) {
			b, _, isRead := httpFieldRead(s)
			if host, what, ok := w.httpJoinedHostField(s); isRead && ok {
				reads = append(reads, targetRead{b, host, what})
				continue
			}
			others = append(others, w.httpRuntimeText(s))
		}
	}
	if len(reads) == 0 {
		return nil
	}
	sites := map[string][]string{}
	var hosts []string
	proofs := map[string]string{}
	for _, c := range cmps {
		if c.site != nil && (c.site.Parent() != fn || !httpCalleeReaches(c, call)) {
			continue
		}
		b, index, ok := httpFieldRead(httpCmpSubject(c))
		if !ok {
			continue
		}
		for _, rd := range reads {
			if index != rd.host || !httpSameBase(b, rd.base) {
				continue
			}
			if _, seen := sites[c.host]; !seen {
				hosts = append(hosts, c.host)
				proofs[c.host] = rd.what
			}
			at := c.at
			if c.via != "" {
				at += " " + c.via
			}
			if !slices.Contains(sites[c.host], at) {
				sites[c.host] = append(sites[c.host], at)
			}
			break
		}
	}
	slices.Sort(hosts)
	var rows []row
	for _, h := range hosts {
		service := httpServiceOfHost(h)
		v := base.Via[0]
		v.How += fmt.Sprintf("; the Rewrite's host is %s, and the code compares the host of the same struct with %q at %s: a request on a connection whose host is %s goes to %s",
			proofs[h], h, strings.Join(sites[h], ", "), h, h)
		if len(others) > 0 {
			v.How += ", unless the Rewrite's host is instead " + strings.Join(others, " or ")
		}
		r := row{Kind: base.Kind, Name: service + " forward", From: base.From, Join: base.Join}
		if service == "GitHub" {
			v.Medium, v.Store = "github", h
			r.To = openEnd{"GitHub serves this request; no route of the loaded Go code does"}
		} else {
			r.To = httpThingEnd{"outside|" + service}
		}
		r.Via = []via{v}
		rows = append(rows, r)
	}
	return rows
}

func httpHostStores(v ssa.Value) []ssa.Value {
	if load, ok := v.(*ssa.UnOp); ok && load.Op == token.MUL {
		switch load.X.(type) {
		case *ssa.FreeVar, *ssa.Alloc:
			if stored := httpCellStores(load.X, 0); len(stored) > 0 {
				return stored
			}
		}
	}
	return []ssa.Value{v}
}

func httpFieldRead(v ssa.Value) (ssa.Value, int, bool) {
	switch x := v.(type) {
	case *ssa.UnOp:
		if fa, ok := x.X.(*ssa.FieldAddr); ok && x.Op == token.MUL {
			return fa.X, fa.Field, true
		}
	case *ssa.Field:
		return x.X, x.Field, true
	}
	return nil, 0, false
}

func httpCalleeReaches(c httpHostCmp, call ssa.CallInstruction) bool {
	callee := c.site.Common().StaticCallee()
	arg := httpCmpSubject(c)
	if callee == nil || len(callee.Blocks) == 0 || arg == nil {
		return false
	}
	fact := httpHostCmp{host: c.host, other: arg}
	cmps := httpCmpIndex(call.Parent())
	after := slices.Index(c.site.Block().Instrs, ssa.Instruction(c.site)) + 1
	for _, ret := range httpReturnsWith(callee, c) {
		if httpReachesUnder(c.site.Block(), after, call, &fact, cmps, c.site, ret.Results) {
			return true
		}
	}
	return false
}

func httpCmpSubject(c httpHostCmp) ssa.Value {
	if c.site == nil {
		return c.other
	}
	p, ok := c.other.(*ssa.Parameter)
	callee := c.site.Common().StaticCallee()
	if !ok || callee == nil || p.Parent() != callee {
		return nil
	}
	i := slices.Index(callee.Params, p)
	if i < 0 || i >= len(c.site.Common().Args) {
		return nil
	}
	return c.site.Common().Args[i]
}

func (w *world) httpJoinedHostField(v ssa.Value) (int, string, bool) {
	key, name, ok := httpUnexportedFieldOf(v)
	if !ok {
		return 0, "", false
	}
	stores := slices.Clone(w.fieldStoreSites()[key])
	if len(stores) == 0 || len(stores) > 8 {
		return 0, "", false
	}
	slices.SortFunc(stores, func(a, b *ssa.Store) int { return w.httpPosCompare(a.Pos(), b.Pos()) })
	host, hostName := -1, ""
	var at []string
	for _, s := range stores {
		fa, ok := s.Addr.(*ssa.FieldAddr)
		if !ok || fa.X.Referrers() == nil {
			return 0, "", false
		}
		found := -1
		for _, ref := range *fa.X.Referrers() {
			sib, ok := ref.(*ssa.FieldAddr)
			if !ok || sib.Field == fa.Field || sib.Referrers() == nil {
				continue
			}
			for _, use := range *sib.Referrers() {
				if st, ok := use.(*ssa.Store); ok && st.Addr == sib && w.httpJoinsHost(s.Val, st.Val, 0) {
					found = sib.Field
				}
			}
		}
		if found < 0 || (host >= 0 && found != host) {
			return 0, "", false
		}
		host = found
		if st, ok := httpStructOf(fa.X.Type()); ok {
			hostName = st.Field(found).Name()
		}
		at = append(at, w.httpAt(s.Pos()))
	}
	return host, fmt.Sprintf("field %s, which every store into it (%s) makes net.JoinHostPort of the struct's field %s and a port", name, strings.Join(at, ", "), hostName), true
}

func httpStructOf(t types.Type) (*types.Struct, bool) {
	ptr, ok := t.Underlying().(*types.Pointer)
	if !ok {
		return nil, false
	}
	st, ok := ptr.Elem().Underlying().(*types.Struct)
	return st, ok
}

func (w *world) httpJoinsHost(joined, host ssa.Value, depth int) bool {
	if depth > 3 {
		return false
	}
	if v := capturedValue(joined); v != nil {
		joined = v
	}
	if v := capturedValue(host); v != nil {
		host = v
	}
	switch x := joined.(type) {
	case *ssa.Call:
		callee := x.Common().StaticCallee()
		return callee != nil && callee.String() == "net.JoinHostPort" && len(x.Common().Args) == 2 && httpSameHostValue(x.Common().Args[0], host)
	case *ssa.Parameter:
		hp, ok := host.(*ssa.Parameter)
		fn := x.Parent()
		if !ok || hp.Parent() != fn {
			return false
		}
		i, j := slices.Index(fn.Params, x), slices.Index(fn.Params, hp)
		node := w.graph.Nodes[fn]
		if i < 0 || j < 0 || node == nil || len(node.In) == 0 {
			return false
		}
		for _, edge := range node.In {
			common := edge.Site.Common()
			if common.StaticCallee() != fn || len(common.Args) != len(fn.Params) || !w.httpJoinsHost(common.Args[i], common.Args[j], depth+1) {
				return false
			}
		}
		return true
	}
	return false
}

func httpSameHostValue(a, b ssa.Value) bool {
	if a == b {
		return true
	}
	ca := capturedValue(a)
	return ca != nil && ca == capturedValue(b)
}
