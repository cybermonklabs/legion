package main

import (
	"fmt"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/tools/go/ssa"
)

const (
	httpOAuthPkg      = "golang.org/x/oauth2"
	httpOAuthExternal = "golang.org/x/oauth2/google/externalaccount"
	httpOAuthClient   = "golang.org/x/oauth2/clientcredentials"
	httpOAuthGoogle   = "golang.org/x/oauth2/google"
)

var httpOAuthEndpoints = map[string]map[string]string{
	"golang.org/x/oauth2/google.Endpoint": {
		"TokenURL":      "https://oauth2.googleapis.com/token",
		"DeviceAuthURL": "https://oauth2.googleapis.com/device/code",
	},
}

type httpOAuthSend struct {
	call   ssa.CallInstruction
	api    string
	source ssa.Value
	config ssa.Value
	kind   string
	field  string
}

type httpOAuthSource struct {
	what string
	urls []httpOAuthURL
	open string
}

type httpOAuthURL struct {
	field    string
	optional bool
	vals     []httpOAuthVal
	open     string
}

type httpOAuthVal struct {
	value ssa.Value
	frame *uframe
	fn    *ssa.Function
	text  string
	fact  string
}

func (w *world) httpOAuthRows(routes []route) []row {
	var rows []row
	seen := map[string]bool{}
	for _, s := range w.httpOAuthSends() {
		at, ok := w.callSite(s.call)
		if !ok {
			continue
		}
		var sources []httpOAuthSource
		if s.config != nil {
			path, name := []string{"Endpoint", s.field}, "oauth2.Config"
			if s.kind == httpOAuthClient {
				path, name = []string{s.field}, "clientcredentials.Config"
			}
			sources = []httpOAuthSource{{what: "the " + name + " the call is made on", urls: []httpOAuthURL{w.httpOAuthField(s.config, nil, path)}}}
		} else {
			sources = w.httpOAuthSources(s.source, nil, 0, map[ssa.Value]bool{})
		}
		var done []string
		for _, src := range sources {
			if slices.Contains(done, src.what) {
				continue
			}
			done = append(done, src.what)
			for _, r := range w.httpOAuthSourceRows(s, at, src, routes) {
				if key := clientRowKey(r); !seen[key] {
					seen[key] = true
					rows = append(rows, r)
				}
			}
		}
	}
	return rows
}

func (w *world) httpOAuthSends() []httpOAuthSend {
	var out []httpOAuthSend
	for _, call := range w.calls {
		c := call.Common()
		f, args := callTarget(c)
		if f == nil {
			continue
		}
		s := httpOAuthSend{call: call, api: f.FullName(), field: "TokenURL"}
		pkg, recv, name := packagePath(f), receiver(f), f.Name()
		switch {
		case c.IsInvoke() && pkg == httpOAuthPkg && recv == "TokenSource" && name == "Token":
			s.source = c.Value
		case !c.IsInvoke() && pkg == httpOAuthPkg && recv == "" && name == "NewClient" && len(args) == 2:
			s.source = args[1]
		case !c.IsInvoke() && pkg == httpOAuthPkg && recv == "Config" && len(c.Args) > 0 &&
			slices.Contains([]string{"Exchange", "PasswordCredentialsToken", "DeviceAccessToken", "DeviceAuth", "Client"}, name):
			s.config, s.kind = c.Args[0], httpOAuthPkg
			if name == "DeviceAuth" {
				s.field = "DeviceAuthURL"
			}
		case !c.IsInvoke() && pkg == httpOAuthClient && recv == "Config" && len(c.Args) > 0 && (name == "Token" || name == "Client"):
			s.config, s.kind = c.Args[0], httpOAuthClient
		default:
			continue
		}
		out = append(out, s)
	}
	return out
}

func (w *world) httpOAuthSources(v ssa.Value, f *uframe, depth int, seen map[ssa.Value]bool) []httpOAuthSource {
	v, f = bind(v, f)
	if v == nil || depth > evalDepth || seen[v] {
		return nil
	}
	seen[v] = true
	switch x := v.(type) {
	case *ssa.Phi:
		var out []httpOAuthSource
		for _, edge := range x.Edges {
			out = append(out, w.httpOAuthSources(edge, f, depth+1, seen)...)
		}
		return out
	case *ssa.Call:
		return w.httpOAuthBuilt(x, 0, f, depth, seen)
	case *ssa.Extract:
		switch t := x.Tuple.(type) {
		case *ssa.Call:
			return w.httpOAuthBuilt(t, x.Index, f, depth, seen)
		case *ssa.Lookup:
			if x.Index == 0 {
				return w.httpOAuthMapped(t.X, depth, seen)
			}
		}
	case *ssa.Lookup:
		return w.httpOAuthMapped(x.X, depth, seen)
	case *ssa.UnOp:
		if x.Op != token.MUL {
			break
		}
		var stored []ssa.Value
		switch addr := x.X.(type) {
		case *ssa.FieldAddr:
			for _, s := range w.httpSortedStores(fieldKey{types.TypeString(addr.X.Type(), nil), addr.Field}) {
				stored = append(stored, s.Val)
			}
			f = nil
		case *ssa.Alloc:
			for _, ref := range *addr.Referrers() {
				if s, ok := ref.(*ssa.Store); ok && s.Addr == addr {
					stored = append(stored, s.Val)
				}
			}
		}
		var out []httpOAuthSource
		for _, s := range stored {
			out = append(out, w.httpOAuthSources(s, f, depth+1, seen)...)
		}
		return out
	}
	return nil
}

func (w *world) httpOAuthBuilt(call *ssa.Call, index int, f *uframe, depth int, seen map[ssa.Value]bool) []httpOAuthSource {
	c := call.Common()
	fn := c.StaticCallee()
	if fn == nil {
		return nil
	}
	if obj, ok := fn.Object().(*types.Func); ok && obj.Pkg() != nil {
		pkg, recv, name := obj.Pkg().Path(), receiver(obj), obj.Name()
		what := obj.FullName() + " at " + positionOf(w, call)
		switch {
		case pkg == httpOAuthPkg && (name == "ReuseTokenSource" || name == "ReuseTokenSourceWithExpiry") && len(c.Args) >= 2:
			return w.httpOAuthSources(c.Args[1], f, depth+1, seen)
		case pkg == httpOAuthExternal && name == "NewTokenSource" && index == 0 && len(c.Args) == 2:
			token := w.httpOAuthField(c.Args[1], f, []string{"TokenURL"})
			impersonation := w.httpOAuthField(c.Args[1], f, []string{"ServiceAccountImpersonationURL"})
			impersonation.optional = true
			return []httpOAuthSource{{what: what, urls: []httpOAuthURL{token, impersonation}}}
		case pkg == httpOAuthPkg && recv == "Config" && name == "TokenSource" && len(c.Args) > 0:
			return []httpOAuthSource{{what: what, urls: []httpOAuthURL{w.httpOAuthField(c.Args[0], f, []string{"Endpoint", "TokenURL"})}}}
		case pkg == httpOAuthClient && recv == "Config" && name == "TokenSource" && len(c.Args) > 0:
			return []httpOAuthSource{{what: what, urls: []httpOAuthURL{w.httpOAuthField(c.Args[0], f, []string{"TokenURL"})}}}
		case pkg == httpOAuthGoogle && (name == "DefaultTokenSource" || name == "ComputeTokenSource") && index == 0:
			return []httpOAuthSource{{what: what, open: obj.FullName() + " finds the credential at run time (Application Default Credentials or the metadata server), which chooses the token URL"}}
		case strings.HasPrefix(pkg, httpOAuthPkg+"/") || pkg == httpOAuthPkg:
			return nil
		}
	}
	if len(fn.Blocks) == 0 || len(fn.Params) != len(c.Args) {
		return nil
	}
	if _, ok := w.files[w.fset.File(fn.Pos())]; !ok {
		return nil
	}
	local := &uframe{params: map[ssa.Value]ubind{}}
	for i, p := range fn.Params {
		local.params[p] = ubind{c.Args[i], f}
	}
	var out []httpOAuthSource
	for _, block := range fn.Blocks {
		if ret, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return); ok && index < len(ret.Results) {
			out = append(out, w.httpOAuthSources(ret.Results[index], local, depth+1, seen)...)
		}
	}
	return out
}

func (w *world) httpOAuthMapped(m ssa.Value, depth int, seen map[ssa.Value]bool) []httpOAuthSource {
	load, ok := peel(m).(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return nil
	}
	addr, ok := load.X.(*ssa.FieldAddr)
	if !ok {
		return nil
	}
	key := fieldKey{types.TypeString(addr.X.Type(), nil), addr.Field}
	var values []ssa.Value
	for _, u := range w.httpMapUpdates()[key] {
		values = append(values, u.Value)
	}
	for _, s := range w.httpSortedStores(key) {
		if made, ok := s.Val.(*ssa.MakeMap); ok {
			for _, ref := range *made.Referrers() {
				if u, ok := ref.(*ssa.MapUpdate); ok && u.Map == made {
					values = append(values, u.Value)
				}
			}
		}
	}
	var out []httpOAuthSource
	for _, v := range values {
		out = append(out, w.httpOAuthSources(v, nil, depth+1, seen)...)
	}
	return out
}

var httpMapUpdateCache sync.Map

func (w *world) httpMapUpdates() map[fieldKey][]*ssa.MapUpdate {
	if cached, ok := httpMapUpdateCache.Load(w); ok {
		return cached.(map[fieldKey][]*ssa.MapUpdate)
	}
	index := map[fieldKey][]*ssa.MapUpdate{}
	for _, fn := range w.httpOrderedFunctions() {
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				u, ok := ins.(*ssa.MapUpdate)
				if !ok {
					continue
				}
				load, ok := peel(u.Map).(*ssa.UnOp)
				if !ok || load.Op != token.MUL {
					continue
				}
				if addr, ok := load.X.(*ssa.FieldAddr); ok {
					key := fieldKey{types.TypeString(addr.X.Type(), nil), addr.Field}
					index[key] = append(index[key], u)
				}
			}
		}
	}
	for _, updates := range index {
		slices.SortStableFunc(updates, func(a, b *ssa.MapUpdate) int { return w.httpPosCompare(a.Pos(), b.Pos()) })
	}
	httpMapUpdateCache.Store(w, index)
	return index
}

func (w *world) httpSortedStores(key fieldKey) []*ssa.Store {
	stores := slices.Clone(w.fieldStoreSites()[key])
	slices.SortStableFunc(stores, func(a, b *ssa.Store) int {
		if c := w.httpPosCompare(a.Pos(), b.Pos()); c != 0 {
			return c
		}
		return strings.Compare(a.Parent().String(), b.Parent().String())
	})
	return stores
}

func (w *world) httpOAuthField(v ssa.Value, f *uframe, path []string) httpOAuthURL {
	vals, open := w.httpOAuthFieldVals(v, f, path, 0)
	return httpOAuthURL{field: strings.Join(path, "."), vals: vals, open: open}
}

func (w *world) httpOAuthFieldVals(v ssa.Value, f *uframe, path []string, depth int) ([]httpOAuthVal, string) {
	v, f = bind(v, f)
	if depth > evalDepth {
		return nil, "the config is built too deep to follow"
	}
	switch x := v.(type) {
	case *ssa.UnOp:
		if x.Op != token.MUL {
			break
		}
		if addr, ok := x.X.(*ssa.FieldAddr); ok {
			return w.httpOAuthStored(addr, path, depth)
		}
		return w.httpOAuthFieldVals(x.X, f, path, depth+1)
	case *ssa.FieldAddr:
		return w.httpOAuthStored(x, path, depth)
	case *ssa.Alloc:
		return w.httpOAuthAt(x, f, path, depth)
	case *ssa.Global:
		name := x.Pkg.Pkg.Path() + "." + x.Name()
		if fields, ok := httpOAuthEndpoints[name]; ok && len(path) == 1 {
			if text, ok := fields[path[0]]; ok {
				return []httpOAuthVal{{text: text, fact: "variable " + name + " (its " + path[0] + " in the oauth2 module's source)"}}, ""
			}
		}
		return w.httpOAuthAt(x, f, path, depth)
	case *ssa.Phi:
		var vals []httpOAuthVal
		for _, edge := range x.Edges {
			sub, open := w.httpOAuthFieldVals(edge, f, path, depth+1)
			if open != "" {
				return nil, open
			}
			vals = append(vals, sub...)
		}
		return vals, ""
	case *ssa.Call, *ssa.Extract:
		call, index := httpCallOf(x)
		if call == nil {
			break
		}
		fn := call.Common().StaticCallee()
		if fn == nil || len(fn.Blocks) == 0 || len(fn.Params) != len(call.Common().Args) {
			break
		}
		if _, ok := w.files[w.fset.File(fn.Pos())]; !ok {
			break
		}
		local := &uframe{params: map[ssa.Value]ubind{}}
		for i, p := range fn.Params {
			local.params[p] = ubind{call.Common().Args[i], f}
		}
		var vals []httpOAuthVal
		for _, block := range fn.Blocks {
			ret, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return)
			if !ok || index >= len(ret.Results) {
				continue
			}
			if c, ok := ret.Results[index].(*ssa.Const); ok && c.IsNil() {
				continue
			}
			sub, open := w.httpOAuthFieldVals(ret.Results[index], local, path, depth+1)
			if open != "" {
				return nil, open
			}
			vals = append(vals, sub...)
		}
		return vals, ""
	}
	return nil, "the config is " + w.urlEval(nil).describe(v) + ", which the code builds where its fields cannot be read"
}

func httpCallOf(v ssa.Value) (*ssa.Call, int) {
	switch x := v.(type) {
	case *ssa.Call:
		return x, 0
	case *ssa.Extract:
		if call, ok := x.Tuple.(*ssa.Call); ok {
			return call, x.Index
		}
	}
	return nil, 0
}

func (w *world) httpOAuthStored(addr *ssa.FieldAddr, path []string, depth int) ([]httpOAuthVal, string) {
	key := fieldKey{types.TypeString(addr.X.Type(), nil), addr.Field}
	stores := w.httpSortedStores(key)
	if len(stores) == 0 {
		return nil, "the config is " + w.urlEval(nil).describe(addr) + ", which no loaded code stores whole"
	}
	var vals []httpOAuthVal
	for _, s := range stores {
		sub, open := w.httpOAuthFieldVals(s.Val, nil, path, depth+1)
		if open != "" {
			return nil, open
		}
		vals = append(vals, sub...)
	}
	return vals, ""
}

func (w *world) httpOAuthAt(addr ssa.Value, f *uframe, path []string, depth int) ([]httpOAuthVal, string) {
	ptr, ok := addr.Type().Underlying().(*types.Pointer)
	if !ok || addr.Referrers() == nil {
		return nil, "the config is " + w.urlEval(nil).describe(addr)
	}
	st, ok := ptr.Elem().Underlying().(*types.Struct)
	if !ok {
		return nil, "the config is " + w.urlEval(nil).describe(addr)
	}
	index := -1
	for i := range st.NumFields() {
		if st.Field(i).Name() == path[0] {
			index = i
		}
	}
	if index < 0 {
		return nil, "the config has no field " + path[0]
	}
	var vals []httpOAuthVal
	for _, ref := range *addr.Referrers() {
		switch r := ref.(type) {
		case *ssa.FieldAddr:
			if r.Field != index {
				continue
			}
			if len(path) > 1 {
				sub, open := w.httpOAuthAt(r, f, path[1:], depth+1)
				if open != "" {
					return nil, open
				}
				vals = append(vals, sub...)
				continue
			}
			for _, use := range *r.Referrers() {
				if s, ok := use.(*ssa.Store); ok && s.Addr == r {
					vals = append(vals, httpOAuthVal{value: s.Val, frame: f, fn: s.Parent()})
				}
			}
		case *ssa.Store:
			if r.Addr != addr {
				continue
			}
			sub, open := w.httpOAuthFieldVals(r.Val, f, path, depth+1)
			if open != "" {
				return nil, open
			}
			vals = append(vals, sub...)
		case ssa.CallInstruction:
			callee, _ := callTarget(r.Common())
			if p := packagePath(callee); p != httpOAuthPkg && !strings.HasPrefix(p, httpOAuthPkg+"/") {
				name := "a dynamic call"
				if callee != nil {
					name = callee.FullName()
				}
				return nil, "the config is passed to " + name + " at " + positionOf(w, r) + ", which may change it"
			}
		}
	}
	return vals, ""
}

func (w *world) httpOAuthParts(v httpOAuthVal) ([]urlPart, []string, string) {
	if v.value == nil {
		return []urlPart{textPart(v.text)}, []string{v.fact}, ""
	}
	value, f := bind(v.value, v.frame)
	if key, name, exported, ok := httpFieldOf(value); ok && !exported && len(w.httpFlagsOf(key)) == 0 {
		if stores := w.httpSortedStores(key); len(stores) > 0 && len(stores) <= maxChoices {
			var alternatives [][]urlPart
			var facts, at []string
			for _, s := range stores {
				sub := w.urlEval(s.Parent())
				alternatives = append(alternatives, detached(sub.parts(s.Val, nil, 0)))
				for _, fact := range sub.facts {
					if !slices.Contains(facts, fact) {
						facts = append(facts, fact)
					}
				}
				at = append(at, w.httpPosText(s.Pos(), s.Parent()))
			}
			parts := alternatives[0]
			if len(alternatives) > 1 {
				parts = []urlPart{choicePart(fmt.Sprintf("field %s %d", key.structType, key.field), name+" takes one of several values", alternatives)}
			}
			return parts, facts, name + ", stored at " + strings.Join(at, ", ")
		}
	}
	root := v.fn
	if ins, ok := value.(ssa.Instruction); ok && ins.Parent() != nil {
		root = ins.Parent()
	}
	e := w.urlEval(root)
	parts := e.parts(value, f, 0)
	return parts, e.facts, ""
}

func (w *world) httpOAuthSourceRows(s httpOAuthSend, at end, src httpOAuthSource, routes []route) []row {
	detail := s.api + " of " + src.what
	lead := s.api + " at " + positionOf(w, s.call) + " has the oauth2 library send the token request of " + src.what
	open := func(reason string) row {
		v := via{Medium: "http", Role: "call", Waits: true, Open: reason, How: lead}
		return row{Kind: "http", Name: "POST (runtime path)", From: []end{at}, To: openEnd{"the token URL is not resolved: " + reason}, Join: join{"call", detail}, Via: []via{v}}
	}
	if src.open != "" {
		return []row{open(src.open)}
	}
	var rows []row
	for _, u := range src.urls {
		switch {
		case u.open != "":
			rows = append(rows, open("its "+u.field+" could not be read: "+u.open))
			continue
		case len(u.vals) == 0 && !u.optional:
			rows = append(rows, open("the config sets no "+u.field+", so the library chooses the URL at run time"))
			continue
		}
		for _, val := range u.vals {
			parts, facts, stored := w.httpOAuthParts(val)
			variants, ok := expand(parts)
			if !ok {
				rows = append(rows, open(fmt.Sprintf("its %s is one of more than %d values", u.field, maxChoices)))
				continue
			}
			empty := false
			var some []row
			for _, variant := range variants {
				if text, ok := partsText(variant); ok && text == "" {
					empty = true
					continue
				}
				some = append(some, w.httpOAuthRow(lead, detail, at, u.field, variant, facts, stored, routes))
			}
			if empty {
				for i := range some {
					some[i].Via[0].How += "; on other paths the " + u.field + " is empty, and the source sends no request to it"
				}
			}
			rows = append(rows, some...)
		}
	}
	return rows
}

func (w *world) httpOAuthRow(lead, detail string, at end, field string, variant []urlPart, facts []string, stored string, routes []route) row {
	r := row{Kind: "http", From: []end{at}, Join: join{"call", detail}}
	v := via{Medium: "http", Role: "call", Waits: true}
	how := []string{lead, "its " + field + " is " + httpPartsText(variant)}
	if stored != "" {
		how = append(how, "that value is "+stored)
	}
	parts := joinText(variant)
	var hole *urlPart
	if len(parts) == 1 && parts[0].hole && hasScheme(parts[0].fallback) {
		hole = &parts[0]
		parts = []urlPart{textPart(parts[0].fallback)}
	}
	u := renderURL(parts)
	if u.open != "" {
		v.Open = u.open + ": " + holeText(variant)
		r.Name = "POST (runtime path)"
		r.To = openEnd{"the token URL is not resolved: " + v.Open}
	} else {
		v.Name, v.Pattern = "POST "+u.pathText(), u.pattern()
		r.Name = v.Name
		outside := ""
		var base *urlPart
		switch {
		case u.host != "":
			if isGitHubHost(u.host) {
				v.Medium, v.Store = "github", u.host
			} else if httpOutsideHost(u.host) {
				outside, base = u.host, hole
			}
		case u.fallback != "":
			if host := httpHostOf(u.fallback); isGitHubHost(host) {
				v.Medium, v.Store = "github", host
			} else if httpOutsideHost(host) {
				outside, base = host, &u.base[0]
			}
		case len(u.base) > 0:
			how = append(how, "the base URL is "+holeText(u.base)+", known only at run time")
		}
		if outside != "" {
			var note string
			r.To, note = httpOutsideTo(outside, base)
			if note != "" {
				how = append(how, note)
			}
		} else {
			r.To, r.Join, v.Group = matchRoute(routes, "POST", u, v)
			if r.Join.By == "" {
				r.Join = join{"call", detail}
			}
		}
	}
	if len(facts) > 0 {
		how = append(how, "the URL uses "+strings.Join(facts, ", "))
	}
	v.How = strings.Join(how, "; ")
	r.Via = []via{v}
	return r
}

func httpPartsText(parts []urlPart) string {
	var pieces []string
	for _, p := range joinText(parts) {
		if p.hole {
			pieces = append(pieces, p.what)
		} else {
			pieces = append(pieces, strconv.Quote(p.text))
		}
	}
	return strings.Join(pieces, " + ")
}
