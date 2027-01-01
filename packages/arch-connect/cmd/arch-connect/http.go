package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

const dispatchAPI = "github.com/sjawhar/envoy/internal/dispatch/api"
const routingPkg = "github.com/sjawhar/envoy/internal/dispatch/platform/routing"
const gorillaWebsocket = "github.com/gorilla/websocket"

type route struct {
	method, path, detail     string
	registration             end
	handler                  *end
	factory                  *ssa.Function
	group                    string
	mounts                   []*ssa.Function
	value                    ssa.Value
	stores                   []string
	upgrade                  string
	httpGet, httpAny         string
	inProcess                string
	byName                   bool
	handlerOpen, patternOpen string
	httpNotes                []string
	httpHook                 types.Type
	httpSite                 ssa.CallInstruction
	httpGates                map[string]httpGate
	httpNotFound             string
	httpFields               map[string]ssa.Value
}

func (r route) name() string {
	if r.path == "" {
		return "unresolved route"
	}
	return r.method + " " + r.path
}

func muxPattern(pattern string) (string, string) {
	method, path, ok := strings.Cut(pattern, " ")
	if !ok {
		return "*", pattern
	}
	return method, strings.TrimSpace(path)
}

func (w *world) routes() []route {
	var out []route
	for _, call := range w.calls {
		f, args := callTarget(call.Common())
		start := len(out)
		registered := func() {
			for j := start; j < len(out); j++ {
				out[j].httpSite = call
			}
		}
		switch {
		case isMux(f):
			at, ok := w.callSite(call)
			if !ok || len(args) != 2 {
				continue
			}
			if read := w.httpTableRead(call, args[0]); read.open != "" {
				out = append(out, w.httpOpenRead(call, at, read.open))
				continue
			}
			if table := w.muxTable(call, at); len(table) > 0 {
				out = append(out, table...)
				registered()
				continue
			}
			if table, ok := w.httpEntryTable(call, at); ok {
				out = append(out, table...)
				registered()
				continue
			}
			patterns := []string{""}
			if pattern, ok := w.text(args[0]); ok {
				patterns[0] = pattern
			} else if listed, ok := w.listTexts(args[0]); ok {
				patterns = listed
			}
			inProcess := w.inProcessMux(call)
			byName := w.looksUpByName(call.Parent(), args[0])
			patternOpen := ""
			if patterns[0] == "" {
				patternOpen = patternFromParam(call.Parent(), args[0])
			}
			for _, pattern := range patterns {
				method, path := muxPattern(pattern)
				r := route{method: method, path: path, registration: at, detail: f.FullName(), mounts: []*ssa.Function{call.Parent()}, value: args[1], inProcess: inProcess, byName: byName, patternOpen: patternOpen}
				r.handler, r.factory = w.routeHandler(args[1])
				out = append(out, r)
			}
			registered()
		case packagePath(f) == dispatchAPI && (f.Name() == "declareRow" || f.Name() == "declareRoute"):
			out = append(out, w.dispatchRoutes(call, args)...)
		case packagePath(f) == routingPkg && receiver(f) == "Path" && (f.Name() == "Handle" || f.Name() == "HandleFunc"):
			if mounted, ok := w.routingPath(call, args); ok {
				out = append(out, mounted)
				registered()
			}
		}
	}
	for i := range out {
		r := &out[i]
		r.stores = w.servedBy(r.mounts)
		if r.handler == nil && r.value != nil && r.handlerOpen == "" {
			call, _ := peel(r.value).(*ssa.Call)
			if fns := w.handlerFuncs(r.value, 0); len(fns) == 1 && (call == nil || call.Common().StaticCallee() != fns[0]) {
				if h, ok := w.handler(fns[0]); ok {
					r.handler = &h
				}
			}
		}
		if u, ok := w.httpUpgradeOf(w.handlerFuncs(r.value, 0)); ok {
			r.upgrade = u.how
			if r.method == "*" && r.path != "" {
				if r.httpGet, r.httpAny = w.httpUpgradeMethod(u); r.httpGet != "" {
					r.method = "GET"
				}
			}
		}
	}
	for i := range out {
		r := &out[i]
		if r.handler == nil && r.byName && r.path != "" {
			r.handler = tableHandler(out, *r)
		}
		if r.handler == nil && r.handlerOpen == "" {
			r.handlerOpen = w.handlerOpenReason(r.value)
		}
		if gone := w.httpGoneNote(*r); gone != "" {
			r.httpNotes = append(r.httpNotes, gone)
		}
	}
	w.httpServeMarks(out)
	return out
}

func isMux(f *types.Func) bool {
	switch packagePath(f) {
	case "net/http":
		return receiver(f) == "ServeMux" && (f.Name() == "Handle" || f.Name() == "HandleFunc")
	case routingPkg:
		return receiver(f) == "Mux" && (f.Name() == "Handle" || f.Name() == "HandleFunc")
	}
	return false
}

func (w *world) routingPath(call ssa.CallInstruction, args []ssa.Value) (route, bool) {
	at, ok := w.callSite(call)
	if !ok || len(args) != 2 || len(call.Common().Args) != 3 {
		return route{}, false
	}
	result := route{registration: at, detail: "routing.Path registers the typed route on its mux", mounts: []*ssa.Function{call.Parent()}, value: args[1]}
	result.handler, result.factory = w.routeHandler(args[1])
	decl := unaddress(call.Common().Args[0])
	if _, ok := decl.(*ssa.Global); ok {
		stores := w.globals[decl]
		if len(stores) != 1 || stores[0].Parent().Name() != "init" {
			return result, true
		}
		decl = stores[0].Val
	}
	if constructor, ok := decl.(*ssa.Call); ok {
		f, values := callTarget(constructor.Common())
		if packagePath(f) == routingPkg && f.Name() == "Mount" && len(values) == 5 {
			result.method, _ = w.text(values[2])
			if result.method == "" {
				result.method = "*"
			}
			result.path, _ = w.text(values[3])
		}
	}
	return result, true
}

func (w *world) http(routes []route) []row {
	return slices.Concat(routeRows(routes), w.httpCallRows(routes))
}

func (w *world) httpCallRows(routes []route) []row {
	return slices.Concat(w.httpClients(routes), w.httpSDKRows(), w.httpOAuthRows(routes),
		w.httpForwardRows(), w.httpProxiedRows(), w.httpRoundTripRows())
}

func routeRows(routes []route) []row {
	var rows []row
	for _, r := range routes {
		output := row{
			Kind: "http", Name: r.name(), From: []end{r.registration},
			To: openEnd{cmp.Or(r.handlerOpen, "handler value could not be resolved to a Go function")}, Join: join{"router-table", r.detail},
		}
		if r.handler != nil {
			output.To = []end{*r.handler}
		}
		if r.path == "" {
			output.To = openEnd{cmp.Or(r.patternOpen, "the route pattern could not be resolved from SSA")}
		}
		output.Via = r.vias()
		rows = append(rows, output)
	}
	return rows
}

func (r route) vias() []via {
	v := via{Medium: "http", Role: "serve", Group: r.group}
	where := fmt.Sprintf("%s:%d", r.registration.File, r.registration.Line)
	v.How = r.detail + " at " + where
	for _, note := range r.httpNotes {
		v.How += "; " + note
	}
	shape, ok := shapeOf(r.method, r.path)
	switch {
	case r.path == "":
		v.Open = cmp.Or(r.patternOpen, "the route pattern could not be resolved from SSA")
	case !ok:
		v.Open = "the route pattern " + r.path + " has no path"
	default:
		v.Name, v.Pattern = shape.name(), shape.pattern()
	}
	if r.upgrade != "" {
		v.Medium = "websocket"
		v.How += "; the handler upgrades the connection to a WebSocket (" + r.upgrade + ")"
		if r.httpGet != "" {
			v.How += "; the pattern names no method, but only GET is served: " + r.httpGet
		} else if r.httpAny != "" {
			v.How += "; " + r.httpAny
		}
	}
	if r.group != "" {
		v.How += "; the route table prefixes the version path " + r.group
	}
	if r.byName {
		v.How += "; the handler is the route of the table the code looks up by the pattern it registers"
	}
	if r.httpNotFound != "" {
		v.Answers = "not found"
		v.How += r.httpNotFound
	}
	if r.inProcess != "" {
		v.Store = r.inProcess
		v.How += "; in-process mux: no listener serves it; " + strings.TrimPrefix(r.inProcess, inProcessPrefix) + " calls its ServeHTTP"
		return []via{r.httpGates[""].mark(v)}
	}
	mount := "the registration"
	if len(r.mounts) > 0 {
		var names []string
		for _, fn := range r.mounts {
			names = append(names, fn.String())
		}
		mount = strings.Join(names, " or ")
	}
	if len(r.stores) == 0 {
		v.How += "; no main package of the module reaches " + mount + " (static calls, function values and the methods of types converted to interfaces, from each main and init)"
		return []via{r.httpGates[""].mark(v)}
	}
	var out []via
	for _, store := range r.stores {
		served := v
		served.Store = store
		served.How += "; served by the main package in " + store + ": its main reaches " + mount + " through static calls, function values and the methods of types converted to interfaces"
		out = append(out, r.httpGates[store].mark(served))
	}
	return out
}

type clientKind int

const (
	clientDo clientKind = iota
	clientGet
	clientDial
)

type clientCall struct {
	site   ssa.CallInstruction
	api    string
	kind   clientKind
	method string
	value  ssa.Value
}

func (w *world) clientCalls() []clientCall {
	var out []clientCall
	for _, call := range w.calls {
		f, args := callTarget(call.Common())
		if f == nil {
			continue
		}
		c := clientCall{site: call, api: f.FullName()}
		switch pkg := packagePath(f); {
		case pkg == "net/http" && f.Name() == "Do" && receiver(f) == "Client" && len(args) == 1:
			c.kind, c.value = clientDo, args[0]
		case pkg == "net/http" && (receiver(f) == "Client" || receiver(f) == "") && len(args) > 0:
			switch f.Name() {
			case "Get", "Head", "Post", "PostForm":
			default:
				continue
			}
			c.kind, c.value, c.method = clientGet, args[0], strings.ToUpper(strings.TrimSuffix(f.Name(), "Form"))
		case pkg == gorillaWebsocket && receiver(f) == "Dialer" && (f.Name() == "Dial" || f.Name() == "DialContext"):
			i := 0
			if f.Name() == "DialContext" {
				i = 1
			}
			if len(args) <= i {
				continue
			}
			c.kind, c.value, c.method = clientDial, args[i], "GET"
		default:
			continue
		}
		out = append(out, c)
	}
	return out
}

func (w *world) httpClients(routes []route) []row {
	var rows []row
	seen := map[string]int{}
	sites := map[string]int{}
	for _, c := range w.clientCalls() {
		for _, r := range w.clientRows(c, routes, nil, nil, c.site) {
			key := clientRowKey(r)
			if i, ok := seen[key]; ok {
				rows[i].From[0].MadeAt = httpJoinMadeAt(rows[i].From[0].MadeAt, r.From[0].MadeAt)
				continue
			}
			if site, ok := httpSiteKey(r); ok {
				if i, ok := sites[site]; ok {
					seen[key] = i
					also := "the same request also goes through " + r.Join.Detail
					if !strings.Contains(rows[i].Via[0].How, also) {
						rows[i].Via[0].How += "; " + also
					}
					rows[i].From[0].MadeAt = httpJoinMadeAt(rows[i].From[0].MadeAt, r.From[0].MadeAt)
					continue
				}
				sites[site] = len(rows)
			}
			seen[key] = len(rows)
			rows = append(rows, r)
		}
	}
	return rows
}

func httpSiteKey(r row) (string, bool) {
	if r.Join.By != "call" || len(r.From) == 0 || len(r.Via) != 1 {
		return "", false
	}
	to, err := json.Marshal(r.To)
	if err != nil {
		return "", false
	}
	v := r.Via[0]
	return fmt.Sprintf("%s:%d:%d|%s|%s|%s|%s %s %s|%s", r.From[0].File, r.From[0].Line, r.From[0].Col, r.Kind, r.Name, to, v.Medium, v.Store, v.Role, v.Open), true
}

func clientRowKey(r row) string {
	key := fmt.Sprintf("%s:%d:%d|%s|%s|%s", r.From[0].File, r.From[0].Line, r.From[0].Col, r.Name, r.Join.By, r.Join.Detail)
	switch to := r.To.(type) {
	case openEnd:
		key += "|open " + to.Reason
	case []end:
		for _, e := range to {
			key += fmt.Sprintf("|%s:%d %s", e.File, e.Line, e.Symbol)
		}
	}
	for _, v := range r.Via {
		key += "|" + v.Medium + " " + v.Store + " " + v.Name + " " + v.How + " " + v.Open
	}
	return key
}

func (w *world) clientRows(c clientCall, routes []route, sites []ssa.CallInstruction, chain []*ssa.Function, site ssa.CallInstruction) []row {
	leaf := c.site.Parent()
	root := leaf
	if len(sites) > 0 {
		root = sites[len(sites)-1].Parent()
	}
	frame := frameFor(leaf, sites)
	e := w.urlEval(root)
	method, target, why := e.request(c, frame)
	var variants []variant
	if why == "" {
		joined := append(append(slices.Clone(method), textPart(methodEnd)), target...)
		all, made, ok := httpExpandMade(joined)
		if !ok {
			why = fmt.Sprintf("the request is one of more than %d that differ", maxChoices)
		}
		for k, parts := range all {
			i := slices.IndexFunc(parts, func(p urlPart) bool { return !p.hole && p.text == methodEnd })
			variants = append(variants, variant{parts[:i], renderURL(parts[i+1:]), made[k]})
		}
	}
	if why != "" {
		variants = []variant{{method: method}}
	}
	variants = sendable(variants)
	var wrapperParams []int
	for _, v := range variants {
		wrapperParams = append(wrapperParams, paramHoles(v.method)...)
		if why == "" {
			wrapperParams = append(wrapperParams, paramHoles(v.u.path)...)
			if len(v.u.path) == 0 {
				wrapperParams = append(wrapperParams, paramHoles(v.u.base)...)
			}
			if v.u.open == "" {
				wrapperParams = append(wrapperParams, httpFieldParams(v.u.base)...)
			}
		}
	}
	if strings.HasPrefix(why, "param:") {
		wrapperParams = append(wrapperParams, -2)
	}
	if len(wrapperParams) > 0 && len(sites) < 8 {
		climbRoot, climbChain := root, append(slices.Clip(chain), root)
		if e.httpClimb != nil {
			climbRoot, climbChain = e.httpClimb, append(climbChain, e.httpClimb)
		}
		var rows []row
		seen := map[ssa.CallInstruction]bool{}
		for _, caller := range w.httpCallersOf(climbRoot) {
			if seen[caller] || slices.Contains(sites, caller) || slices.Contains(climbChain, caller.Parent()) {
				continue
			}
			seen[caller] = true
			rows = append(rows, w.clientRows(c, routes, append(slices.Clip(sites), caller), slices.Clip(climbChain), caller)...)
		}
		if len(rows) > 0 {
			return rows
		}
	}
	at, ok := w.callSite(site)
	if !ok {
		return nil
	}
	detail := c.api
	for _, fn := range chain {
		detail += " in " + fn.String()
	}
	var rows []row
	var servers [][]string
	for _, v := range variants {
		r := w.clientRow(c, routes, chain, at, e, detail, v.method, v.u, why)
		r.From[0].MadeAt = w.httpMadeAtOf(v.made)
		if notes := httpValueCallNotes(w, leaf, sites); len(notes) > 0 {
			r.Via[0].How += "; " + strings.Join(notes, "; ")
		}
		if i := slices.IndexFunc(rows, func(o row) bool { return o.Name == r.Name }); i >= 0 {
			made := httpJoinMadeAt(rows[i].From[0].MadeAt, r.From[0].MadeAt)
			rows[i], servers[i] = httpMergeServers(rows[i], servers[i], r, httpServerOf(r, v.u))
			rows[i].From[0].MadeAt = made
			continue
		}
		rows = append(rows, r)
		servers = append(servers, []string{httpServerOf(r, v.u)})
	}
	return rows
}

const methodEnd = "\x00method\x00"

type variant struct {
	method []urlPart
	u      clientURL
	made   []ssa.CallInstruction
}

func sendable(variants []variant) []variant {
	bare := func(v variant) bool {
		return v.u.open == "" && v.u.host == "" && len(v.u.base) == 0 && len(v.u.path) > 0
	}
	if !slices.ContainsFunc(variants, func(v variant) bool { return !bare(v) && (v.u.host != "" || len(v.u.base) > 0) }) {
		return variants
	}
	return slices.DeleteFunc(slices.Clone(variants), bare)
}

func (w *world) clientRow(c clientCall, routes []route, chain []*ssa.Function, at end, e *urlEval, detail string, method []urlPart, u clientURL, why string) row {
	r := row{Kind: "http", From: []end{at}, Join: join{"call", detail}}
	v := via{Medium: "http", Role: "call", Waits: true}
	if c.kind == clientDial {
		v.Medium, v.Waits = "websocket", false
	}
	m := "*"
	if s, ok := partsText(method); ok {
		m = strings.ToUpper(s)
		if m == "" {
			m = "GET"
		}
	}
	how := []string{c.api + " at " + positionOf(w, c.site)}
	if c.kind == clientDial {
		how = append(how, "the dial waits only for the upgrade handshake and returns the connection; what the caller reads later comes over the socket in a separate exchange")
	}
	if len(chain) > 0 {
		how = append(how, "the request is built at "+at.File+fmt.Sprintf(":%d", at.Line)+" and passed down through "+chainText(chain))
	}
	if m == "*" {
		how = append(how, "the method is "+holeText(method))
	}
	switch {
	case why != "":
		v.Open = strings.TrimPrefix(why, "param:")
		r.Name = m + " (runtime path)"
		r.To = openEnd{"the request is not resolved: " + v.Open}
	case u.open != "":
		v.Open = u.open
		if len(u.base) > 0 {
			v.Open += ": " + holeText(u.base)
		}
		r.Name = m + " (runtime path)"
		r.To = openEnd{"the URL is not resolved: " + v.Open}
	default:
		v.Name, v.Pattern = m+" "+u.pathText(), u.pattern()
		r.Name = v.Name
		outside := ""
		var base *urlPart
		switch {
		case u.host != "":
			how = append(how, "the URL names the host "+u.host)
			if isGitHubHost(u.host) {
				v.Medium, v.Store = "github", u.host
			} else if httpOutsideHost(u.host) {
				outside = u.host
			}
		case u.fallback != "":
			how = append(how, "the base URL is "+holeText(u.base))
			if host := httpHostOf(u.fallback); isGitHubHost(host) {
				v.Medium, v.Store = "github", host
			} else if httpOutsideHost(host) {
				outside, base = host, &u.base[0]
			}
		case len(u.base) > 0:
			how = append(how, "the base URL is "+holeText(u.base)+", known only at run time")
		}
		if shaped, ok := httpGitHubRepository(v.Medium, u.segments); ok {
			u.segments = shaped
			v.Name, v.Pattern = m+" "+u.pathText(), u.pattern()
			r.Name = v.Name
			how = append(how, httpGitHubRepositoryHow)
		}
		if len(e.facts) > 0 {
			how = append(how, "the path uses "+strings.Join(e.facts, ", "))
		}
		if at, ok := w.httpUnixDial(c); ok {
			u.httpSocket = at
			how = append(how, "the client's own dial function opens a Unix socket at "+at+", not the URL's host")
		}
		if outside != "" && u.httpSocket == "" {
			var note string
			r.To, note = httpOutsideTo(outside, base)
			if note != "" {
				how = append(how, note)
			}
		} else {
			r.To, r.Join, v.Group = matchRoute(routes, m, u, v)
		}
		if r.Join.By == "" {
			r.Join = join{"call", detail}
		}
	}
	v.How = strings.Join(how, "; ")
	r.Via = []via{v}
	return r
}

func positionOf(w *world, c ssa.CallInstruction) string {
	p := w.fset.PositionFor(c.Pos(), false)
	if f, ok := w.files[w.fset.File(c.Pos())]; ok {
		return fmt.Sprintf("%s:%d", f.name, p.Line)
	}
	return fmt.Sprintf("%s:%d", p.Filename, p.Line)
}

func chainText(chain []*ssa.Function) string {
	var names []string
	for i := len(chain) - 1; i >= 0; i-- {
		names = append(names, chain[i].String())
	}
	return strings.Join(names, " -> ")
}

func holeText(parts []urlPart) string {
	var whats []string
	for _, p := range parts {
		if p.hole && !slices.Contains(whats, p.what) {
			whats = append(whats, p.what)
		}
	}
	if len(whats) == 0 {
		return "fixed"
	}
	return strings.Join(whats, " + ")
}

func isGitHubHost(host string) bool {
	return host == "github.com" || strings.HasSuffix(host, ".github.com")
}

func frameFor(leaf *ssa.Function, sites []ssa.CallInstruction) *uframe {
	var frame *uframe
	for i := len(sites) - 1; i >= 0; i-- {
		callee := leaf
		if i > 0 {
			callee = sites[i-1].Parent()
		}
		if outer := sites[i].Common().StaticCallee(); outer != nil && outer != callee && httpEncloses(outer, callee) {
			callee = outer
		}
		args := sites[i].Common().Args
		next := &uframe{params: map[ssa.Value]ubind{}}
		for j, p := range callee.Params {
			if j < len(args) {
				next.params[p] = ubind{args[j], frame}
			}
		}
		frame = next
	}
	return frame
}

func (e *urlEval) request(c clientCall, f *uframe) ([]urlPart, []urlPart, string) {
	switch c.kind {
	case clientGet, clientDial:
		return []urlPart{textPart(c.method)}, e.parts(c.value, f, 0), ""
	}
	return e.requestValue(c.value, f, 0)
}

func (e *urlEval) requestValue(v ssa.Value, f *uframe, depth int) ([]urlPart, []urlPart, string) {
	if depth > evalDepth || v == nil {
		return nil, nil, "the request is built too deep to follow"
	}
	if f != nil {
		if bound, ok := f.params[v]; ok {
			return e.requestValue(bound.value, bound.frame, depth)
		}
	}
	if stored, sf, ok := httpLoaded(peel(v), f); ok {
		return e.requestValue(stored, sf, depth+1)
	}
	if held, hf, ok := httpHeld(peel(v), f); ok {
		return e.requestValue(held, hf, depth+1)
	}
	key := ubind{v, f}
	if e.active[key] {
		return nil, nil, "the request depends on itself"
	}
	e.active[key] = true
	defer delete(e.active, key)
	index := 0
	var call *ssa.CallCommon
	switch x := peel(v).(type) {
	case *ssa.Extract:
		if c, ok := x.Tuple.(*ssa.Call); ok {
			call, index = c.Common(), x.Index
		}
	case *ssa.Call:
		call = x.Common()
	case *ssa.Parameter:
		if httpEncloses(x.Parent(), e.root) && httpCalledWithin(e.root, x.Parent()) {
			if x.Parent() != e.root {
				e.httpClimb = x.Parent()
			}
			return nil, nil, "param:the request is parameter " + x.Name() + " of " + x.Parent().String()
		}
		return nil, nil, "the request is parameter " + x.Name() + " of " + x.Parent().String()
	case *ssa.Phi:
		var method, target []urlPart
		for i, edge := range x.Edges {
			m, u, why := e.requestValue(edge, f, depth+1)
			if why != "" {
				return nil, nil, why
			}
			if i == 0 {
				method, target = m, u
			} else if !sameParts(m, method) || !sameParts(beforeQuery(u), beforeQuery(target)) {
				return nil, nil, "the request is one of several that differ"
			}
		}
		return method, target, ""
	}
	if call == nil || index != 0 {
		return nil, nil, "the request is " + e.describe(v)
	}
	fn, args := callTarget(call)
	switch {
	case packagePath(fn) == "net/http" && (fn.Name() == "NewRequest" || fn.Name() == "NewRequestWithContext"):
		i := 0
		if fn.Name() == "NewRequestWithContext" {
			i = 1
		}
		if len(args) < i+2 {
			return nil, nil, "net/http." + fn.Name() + " with an unusual signature"
		}
		if n, ok := e.w.nodes[call.Pos()].(*ast.CallExpr); ok && len(n.Args) > i+1 {
			e.noteConstants(n.Args[i+1])
		}
		return e.parts(args[i], f, depth+1), e.parts(args[i+1], f, depth+1), ""
	case packagePath(fn) == "net/http" && receiver(fn) == "Request" && (fn.Name() == "WithContext" || fn.Name() == "Clone") && len(call.Args) > 0:
		return e.requestValue(call.Args[0], f, depth+1)
	}
	callee, free, climb := e.httpCallee(call, f)
	if climb != "" {
		return nil, nil, climb
	}
	if callee == nil || len(callee.Blocks) == 0 || len(callee.Params) != len(call.Args) {
		return nil, nil, "the request is " + e.describe(v)
	}
	if _, local := e.w.files[e.w.fset.File(callee.Pos())]; !local {
		return nil, nil, "the request is " + e.describe(v)
	}
	local := &uframe{params: map[ssa.Value]ubind{}}
	for i, p := range callee.Params {
		local.params[p] = ubind{call.Args[i], f}
	}
	for i, b := range free {
		if i < len(callee.FreeVars) {
			local.params[callee.FreeVars[i]] = b
		}
	}
	var method, target []urlPart
	found := false
	for _, block := range callee.Blocks {
		ret, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return)
		if !ok || len(ret.Results) == 0 {
			continue
		}
		if c, ok := ret.Results[0].(*ssa.Const); ok && c.IsNil() {
			continue
		}
		m, u, why := e.requestValue(ret.Results[0], local, depth+1)
		if why != "" {
			return nil, nil, why
		}
		if !found {
			method, target, found = m, u, true
		} else if !sameParts(m, method) || !sameParts(beforeQuery(u), beforeQuery(target)) {
			return nil, nil, callee.String() + " returns requests that differ"
		}
	}
	if !found {
		return nil, nil, "the request is " + e.describe(v)
	}
	return method, target, ""
}

func matchRoute(routes []route, method string, u clientURL, v via) (any, join, string) {
	if v.Medium == "github" {
		return openEnd{"GitHub serves this request; no route of the loaded Go code does"}, join{}, ""
	}
	var found []candidate
	for _, r := range routes {
		if r.path == "" || r.inProcess != "" {
			continue
		}
		shape, ok := shapeOf(httpMuxMethod(r), r.path)
		if !ok || !shape.serves(method, u.segments) {
			continue
		}
		found = append(found, candidate{r, shape})
	}
	if len(found) == 0 {
		return openEnd{"no route registered in the loaded Go code serves " + method + " " + u.pathText()}, join{}, ""
	}
	var named, fallback []candidate
	for _, c := range found {
		if !c.shape.fallbackFor(u.segments) || httpSubtreeServer(c) {
			named = append(named, c)
		} else {
			fallback = append(fallback, c)
		}
	}
	if len(named) == 0 {
		if u.httpSocket != "" {
			return openEnd{"the request goes over the Unix socket the client's own dial function opens at " + u.httpSocket +
				"; no route names " + method + " " + u.pathText() + ", so the program that listens on that socket serves it, " +
				"not a prefix route of a TCP server"}, join{}, ""
		}
		return openEnd{"no route names " + method + " " + u.pathText() + "; only prefix routes accept it below the part they name: " + candidateList(fallback)}, join{}, ""
	}
	found = named
	var best, passed []candidate
	for i, c := range found {
		beaten := false
		for j, o := range found {
			if i != j && o.shape.moreSpecific(c.shape) {
				beaten = true
				break
			}
		}
		if beaten {
			passed = append(passed, c)
		} else {
			best = append(best, c)
		}
	}
	best, unserved := httpServedFirst(best)
	note := httpSubtreeNote(best) + httpUnservedNote(unserved)
	if reason, refused := httpRefusedMethod(best, method); refused {
		return openEnd{reason}, join{}, ""
	}
	if len(best) > 1 && httpOneHandler(best) {
		passed = append(passed, fallback...)
		detail := fmt.Sprintf("method and path match %d registrations of one handler in the same programs: %s", len(best), candidateList(best)) + note
		if len(passed) > 0 {
			detail += fmt.Sprintf(", more specific than the %d other routes that accept the request: %s", len(passed), candidateList(passed))
		}
		return []end{*best[0].r.handler}, join{"route", detail}, best[0].r.group
	}
	if len(best) > 1 {
		reason := fmt.Sprintf("%d routes serve this request: %s", len(best), candidateList(best)) + note
		if n := len(passed) + len(fallback); n > 0 {
			reason += fmt.Sprintf("; %d less specific routes also accept it", n)
		}
		return openEnd{reason}, join{}, ""
	}
	passed = append(passed, fallback...)
	c := best[0]
	detail := "method and path match " + c.describe() + note
	if len(passed) > 0 {
		detail += fmt.Sprintf(", more specific than the %d other routes that accept the request: %s", len(passed), candidateList(passed))
	}
	if c.r.handler == nil {
		if c.r.handlerOpen != "" {
			return openEnd{"the one route that serves this request is " + c.describe() + "; " + c.r.handlerOpen}, join{"route", detail}, c.r.group
		}
		return openEnd{"the one route that serves this request, " + c.describe() + ", has a handler that could not be resolved to a Go function"}, join{"route", detail}, c.r.group
	}
	return []end{*c.r.handler}, join{"route", detail}, c.r.group
}

type candidate struct {
	r     route
	shape routeShape
}

func (c candidate) describe() string {
	where := "no main"
	if len(c.r.stores) > 0 {
		where = strings.Join(c.r.stores, ", ")
	}
	name := c.shape.name()
	if served, ok := shapeOf(c.r.method, c.r.path); ok {
		name = served.name()
	}
	return fmt.Sprintf("%s at %s:%d (%s)", name, c.r.registration.File, c.r.registration.Line, where)
}

func candidateList(cs []candidate) string {
	var names []string
	for i, c := range cs {
		if i == 6 {
			names = append(names, fmt.Sprintf("and %d more", len(cs)-6))
			break
		}
		names = append(names, c.describe())
	}
	return strings.Join(names, "; ")
}

func sharesStore(a, b route) bool {
	for _, s := range a.stores {
		if slices.Contains(b.stores, s) {
			return true
		}
	}
	return false
}

func function(v ssa.Value) *ssa.Function {
	switch v := peel(v).(type) {
	case *ssa.Function:
		return v
	case *ssa.MakeClosure:
		fn, _ := v.Fn.(*ssa.Function)
		return fn
	}
	return nil
}

func (w *world) routeHandler(v ssa.Value) (*end, *ssa.Function) {
	return w.routeHandlerAt(v, 0)
}

func (w *world) routeHandlerAt(v ssa.Value, depth int) (*end, *ssa.Function) {
	if v == nil || depth > middlewareDepth {
		return nil, nil
	}
	if h, ok := w.handler(v); ok {
		return &h, function(v)
	}
	switch x := peel(v).(type) {
	case *ssa.MakeClosure:
		if closure, ok := x.Fn.(*ssa.Function); ok && serveHTTPValue(closure) {
			return w.routeHandlerAt(x.Bindings[0], depth+1)
		}
		return nil, nil
	case *ssa.UnOp:
		if stored := capturedValue(x); stored != nil {
			return w.routeHandlerAt(stored, depth+1)
		}
	case *ssa.Call:
		c := x.Common()
		if k := w.calleesForward(c); k >= 0 && k < len(c.Args) {
			return w.routeHandlerAt(c.Args[k], depth+1)
		}
		if h, f := w.factoryHandler(c, depth); h != nil {
			return h, f
		}
	}
	return w.serveHTTPOf(peel(v)), nil
}

func (w *world) serveHTTPOf(v ssa.Value) *end {
	t := v.Type()
	if types.IsInterface(t) {
		return nil
	}
	obj, _, _ := types.LookupFieldOrMethod(t, true, nil, "ServeHTTP")
	method, ok := obj.(*types.Func)
	if !ok {
		return nil
	}
	fn := w.functions[method]
	if fn == nil {
		return nil
	}
	if at, ok := w.functionSite(method.Pos(), method.FullName(), fn); ok {
		return &at
	}
	return nil
}

func (w *world) factoryHandler(c *ssa.CallCommon, depth int) (*end, *ssa.Function) {
	fn := c.StaticCallee()
	if fn == nil || len(fn.Blocks) == 0 {
		return nil, nil
	}
	type found struct {
		at          *end
		fn, factory *ssa.Function
	}
	var all []found
	for _, value := range returned(fn) {
		if k := w.forwarded(fn, value, 0); k >= 0 && k < len(c.Args) {
			if h, f := w.routeHandlerAt(c.Args[k], depth+1); h != nil {
				all = append(all, found{h, function(c.Args[k]), f})
				continue
			}
		}
		if pos, f := w.routeHandlerAt(value, depth+1); pos != nil {
			all = append(all, found{pos, function(value), cmp.Or(f, fn)})
			continue
		}
		return nil, nil
	}
	if len(all) > 1 {
		all = slices.DeleteFunc(all, func(h found) bool { return h.fn != nil && !readsRequest(h.fn) })
	}
	if len(all) != 1 {
		return nil, nil
	}
	return all[0].at, all[0].factory
}

func readsRequest(fn *ssa.Function) bool {
	if fn == nil || len(fn.Params) == 0 {
		return false
	}
	if fn.Synthetic != "" {
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				if call, ok := ins.(ssa.CallInstruction); ok {
					if callee := call.Common().StaticCallee(); callee != nil && callee != fn {
						return readsRequest(callee)
					}
				}
			}
		}
	}
	request := fn.Params[len(fn.Params)-1]
	return slices.ContainsFunc(*request.Referrers(), func(i ssa.Instruction) bool {
		_, debug := i.(*ssa.DebugRef)
		return !debug
	})
}

func handlerType(t types.Type) bool {
	if obj, _, _ := types.LookupFieldOrMethod(t, true, nil, "ServeHTTP"); obj != nil {
		if _, ok := obj.(*types.Func); ok {
			return true
		}
	}
	sig, ok := t.Underlying().(*types.Signature)
	if !ok || sig.Params().Len() != 2 {
		return false
	}
	return types.TypeString(sig.Params().At(0).Type(), nil) == "net/http.ResponseWriter" &&
		types.TypeString(sig.Params().At(1).Type(), nil) == "*net/http.Request"
}
