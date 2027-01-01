package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/ssa"
)

const httpReverseProxyServe = "(*net/http/httputil.ReverseProxy).ServeHTTP"

type httpHostCmp struct {
	host  string
	what  string
	at    string
	fn    *ssa.Function
	value ssa.Value
	equal bool
	other ssa.Value
	via   string
	site  *ssa.Call
}

func (w *world) httpForwardRows() []row {
	var rows []row
	for _, call := range w.calls {
		f, _ := callTarget(call.Common())
		if f == nil || f.FullName() != httpReverseProxyServe || len(call.Common().Args) == 0 {
			continue
		}
		at, ok := w.callSite(call)
		if !ok {
			continue
		}
		t := w.httpForwardTargetOf(call.Common().Args[0])
		cmps := w.httpForwardCompares(call)
		r := w.httpForwardRow(call, at, t, cmps)
		rows = append(rows, r)
		rows = append(rows, w.httpBoundHostRows(call, t, cmps, r)...)
	}
	return rows
}

func (w *world) httpForwardRow(call ssa.CallInstruction, at end, t httpForwardTarget, cmps []httpHostCmp) row {
	fn := call.Parent()
	how := fmt.Sprintf("%s at %s forwards the request %s serves", httpReverseProxyServe, positionOf(w, call), httpShortName(fn))
	if len(t.says) > 0 {
		how += "; " + strings.Join(t.says, "; ")
	}
	if t.through != "" {
		how += "; its transport sends through " + t.through
	}
	if len(cmps) > 0 {
		how += "; before it forwards, the code checks the request's host against " + httpCmpText(cmps)
	}
	v := via{Medium: "http", Role: "call", Waits: true, How: how,
		Open: "a forward keeps the method and path of the request it serves, which the caller chooses at run time"}
	r := row{Kind: "http", Name: "forward", From: []end{at}, Join: join{"call", httpReverseProxyServe + " in " + fn.String()}}
	switch service := httpServiceOfHost(t.host); {
	case t.open != "":
		r.To = openEnd{t.open}
	case service == "GitHub":
		r.Name = service + " forward"
		v.Medium, v.Store = "github", t.host
		r.To = openEnd{"GitHub serves this request; no route of the loaded Go code does"}
	default:
		r.Name = service + " forward"
		r.To = httpThingEnd{"outside|" + service}
	}
	r.Via = []via{v}
	return r
}

func (w *world) httpForwardCompares(call ssa.CallInstruction) []httpHostCmp {
	fn := call.Parent()
	scope := httpNested(fn)
	var out []httpHostCmp
	for _, g := range scope {
		for _, c := range w.httpHostCmps(g) {
			if g == fn && !httpReachesWith(c, call) {
				continue
			}
			out = append(out, c)
		}
	}
	guards := httpGuards(call)
	seen := map[*ssa.Function]bool{}
	for _, g := range scope {
		for _, b := range g.Blocks {
			for _, ins := range b.Instrs {
				site, ok := ins.(*ssa.Call)
				if !ok {
					continue
				}
				callee := site.Common().StaticCallee()
				if callee == nil || seen[callee] || slices.Contains(scope, callee) || callee.Pkg != fn.Pkg || len(callee.Blocks) == 0 {
					continue
				}
				cmps := w.httpHostCmps(callee)
				if len(cmps) == 0 {
					continue
				}
				seen[callee] = true
				if g == fn && !httpBlockReaches(site.Block(), slices.Index(site.Block().Instrs, ssa.Instruction(site))+1, call, nil, nil) {
					continue
				}
				named := fmt.Sprintf("in %s, called at %s", httpShortName(callee), positionOf(w, site))
				if tested, ok := w.httpTestedCompares(site, guards); ok {
					cmps = tested
				} else if tested != nil || len(httpTestsOf(site, guards)) > 0 {
					continue
				}
				for _, c := range cmps {
					c.via, c.site = named, site
					out = append(out, c)
				}
			}
		}
	}
	return out
}

func httpTestsOf(site *ssa.Call, guards []httpGuard) []httpResultTest {
	var out []httpResultTest
	for _, g := range guards {
		if t, ok := httpResultTestOf(g.branch.Cond, g.taken); ok && t.call == site {
			out = append(out, t)
		}
	}
	return out
}

func (w *world) httpTestedCompares(site *ssa.Call, guards []httpGuard) ([]httpHostCmp, bool) {
	tests := httpTestsOf(site, guards)
	if len(tests) == 0 {
		return nil, false
	}
	var out []httpHostCmp
	for _, t := range tests {
		for j := range site.Common().Args {
			if cmps, ok := w.httpCheckedHosts(t, j); ok {
				out = append(out, cmps...)
			}
		}
	}
	return out, len(out) > 0
}

func httpNested(fn *ssa.Function) []*ssa.Function {
	out := []*ssa.Function{fn}
	for _, anon := range fn.AnonFuncs {
		out = append(out, httpNested(anon)...)
	}
	return out
}

func (w *world) httpHostCmps(fn *ssa.Function) []httpHostCmp {
	var out []httpHostCmp
	for _, b := range fn.Blocks {
		for _, ins := range b.Instrs {
			var x, y ssa.Value
			var ax, ay ast.Expr
			var value ssa.Value
			equal := true
			switch in := ins.(type) {
			case *ssa.BinOp:
				if (in.Op != token.EQL && in.Op != token.NEQ) || !httpIsString(in.X.Type()) {
					continue
				}
				x, y, value, equal = in.X, in.Y, in, in.Op == token.EQL
				if n, ok := w.nodes[in.Pos()].(*ast.BinaryExpr); ok {
					ax, ay = n.X, n.Y
				}
			case *ssa.Call:
				f, args := callTarget(in.Common())
				if packagePath(f) != "strings" || f.Name() != "EqualFold" || len(args) != 2 {
					continue
				}
				x, y, value = args[0], args[1], in
				if n, ok := w.nodes[in.Pos()].(*ast.CallExpr); ok && len(n.Args) == 2 {
					ax, ay = n.Args[0], n.Args[1]
				}
			default:
				continue
			}
			for _, side := range [...]struct {
				fixed, other ssa.Value
				expr         ast.Expr
			}{{y, x, ay}, {x, y, ax}} {
				if host, what, ok := w.httpHostValue(side.fixed, side.expr); ok {
					out = append(out, httpHostCmp{host: host, what: what, at: w.httpAt(ins.Pos()), fn: fn, value: value, equal: equal, other: side.other})
					break
				}
			}
		}
	}
	return out
}

func httpIsString(t types.Type) bool {
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsString != 0
}

func (w *world) httpHostValue(v ssa.Value, expr ast.Expr) (string, string, bool) {
	if k, ok := peel(v).(*ssa.Const); ok {
		s, ok := httpConstString(k)
		if !ok || !httpServiceHostName(s) {
			return "", "", false
		}
		what := strconv.Quote(s)
		if name := w.httpConstName(expr); name != "" {
			what += " (" + name + ")"
		}
		return s, what, true
	}
	return w.httpFieldHost(peel(v))
}

func httpConstString(k *ssa.Const) (string, bool) {
	if k.Value == nil || k.Value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(k.Value), true
}

func httpServiceHostName(s string) bool {
	if _, ok := httpServiceHosts[s]; ok {
		return true
	}
	labels := strings.Split(s, ".")
	if len(labels) < 2 || !httpOutsideHost(s) {
		return false
	}
	for _, l := range labels {
		if l == "" || strings.Trim(l, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
			return false
		}
	}
	tld := labels[len(labels)-1]
	return len(tld) >= 2 && strings.Trim(tld, "abcdefghijklmnopqrstuvwxyz") == ""
}

func (w *world) httpConstName(expr ast.Expr) string {
	if expr == nil {
		return ""
	}
	expr = ast.Unparen(expr)
	var id *ast.Ident
	prefix := ""
	switch e := expr.(type) {
	case *ast.Ident:
		id = e
	case *ast.SelectorExpr:
		id = e.Sel
		if x, ok := e.X.(*ast.Ident); ok {
			prefix = x.Name + "."
		}
	default:
		return ""
	}
	info := w.files[w.fset.File(id.Pos())].info
	if info == nil {
		return ""
	}
	if _, ok := info.Uses[id].(*types.Const); !ok {
		return ""
	}
	return prefix + id.Name
}

func (w *world) httpFieldHost(v ssa.Value) (string, string, bool) {
	key, name, ok := httpUnexportedFieldOf(v)
	if !ok {
		return "", "", false
	}
	stores := slices.Clone(w.fieldStoreSites()[key])
	if len(stores) == 0 || len(stores) > 8 {
		return "", "", false
	}
	slices.SortFunc(stores, func(a, b *ssa.Store) int { return w.httpPosCompare(a.Pos(), b.Pos()) })
	host := ""
	var fixed, emptied []string
	for _, s := range stores {
		if k, ok := s.Val.(*ssa.Const); ok {
			text, ok := httpConstString(k)
			if !ok || !httpServiceHostName(text) || (host != "" && text != host) {
				return "", "", false
			}
			host = text
			fixed = append(fixed, w.httpAt(s.Pos()))
			continue
		}
		d, ok := httpDefaultedBy(s)
		if !ok {
			return "", "", false
		}
		emptied = append(emptied, w.httpAt(d.Pos())+" replaces the value stored at "+w.httpAt(s.Pos())+" with it when that value is empty")
	}
	if host == "" {
		return "", "", false
	}
	what := fmt.Sprintf("%s (field %s, set to it at %s", strconv.Quote(host), name, strings.Join(fixed, ", "))
	if len(emptied) > 0 {
		what += "; " + strings.Join(emptied, "; ")
	}
	return host, what + ")", true
}

func httpUnexportedFieldOf(v ssa.Value) (fieldKey, string, bool) {
	var structType types.Type
	var index int
	switch x := v.(type) {
	case *ssa.UnOp:
		addr, ok := x.X.(*ssa.FieldAddr)
		if !ok || x.Op != token.MUL {
			return fieldKey{}, "", false
		}
		structType, index = addr.X.Type(), addr.Field
	case *ssa.Field:
		structType, index = types.NewPointer(x.X.Type()), x.Field
	default:
		return fieldKey{}, "", false
	}
	ptr, ok := structType.Underlying().(*types.Pointer)
	if !ok {
		return fieldKey{}, "", false
	}
	st, ok := ptr.Elem().Underlying().(*types.Struct)
	if !ok || index >= st.NumFields() || st.Field(index).Exported() {
		return fieldKey{}, "", false
	}
	return fieldKey{types.TypeString(structType, nil), index}, namedType(structType) + "." + st.Field(index).Name(), true
}

func httpDefaultedBy(s *ssa.Store) (*ssa.Store, bool) {
	addr, ok := s.Addr.(*ssa.FieldAddr)
	if !ok {
		return nil, false
	}
	for _, b := range s.Parent().Blocks {
		if len(b.Preds) != 1 {
			continue
		}
		pred := b.Preds[0]
		branch, ok := pred.Instrs[len(pred.Instrs)-1].(*ssa.If)
		if !ok || pred.Succs[0] != b {
			continue
		}
		cond, ok := branch.Cond.(*ssa.BinOp)
		if !ok || cond.Op != token.EQL || !httpBefore(s, cond) {
			continue
		}
		checked := false
		for _, sides := range [][2]ssa.Value{{cond.X, cond.Y}, {cond.Y, cond.X}} {
			k, isConst := sides[1].(*ssa.Const)
			if !isConst || k.Value == nil || k.Value.Kind() != constant.String || constant.StringVal(k.Value) != "" {
				continue
			}
			if sides[0] == s.Val || httpLoadsField(sides[0], addr) {
				checked = true
			}
		}
		if !checked {
			continue
		}
		for _, ins := range b.Instrs {
			d, ok := ins.(*ssa.Store)
			if !ok {
				continue
			}
			if da, ok := d.Addr.(*ssa.FieldAddr); ok && da.Field == addr.Field && httpSameBase(da.X, addr.X) {
				if _, ok := d.Val.(*ssa.Const); ok {
					return d, true
				}
			}
		}
	}
	return nil, false
}

func httpLoadsField(v ssa.Value, addr *ssa.FieldAddr) bool {
	load, ok := v.(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return false
	}
	fa, ok := load.X.(*ssa.FieldAddr)
	return ok && fa.Field == addr.Field && httpSameBase(fa.X, addr.X)
}

func httpSameBase(a, b ssa.Value) bool {
	if a == b {
		return true
	}
	ca, cb := capturedValue(a), capturedValue(b)
	return ca != nil && ca == cb
}

func httpBefore(a, b ssa.Instruction) bool {
	if a.Block() == b.Block() {
		return slices.Index(a.Block().Instrs, a) < slices.Index(b.Block().Instrs, b)
	}
	return a.Block().Dominates(b.Block())
}

type httpGuard struct {
	branch *ssa.If
	taken  bool
}

func httpGuards(instr ssa.Instruction) []httpGuard {
	var out []httpGuard
	for b := instr.Block(); b != nil; b = b.Idom() {
		if len(b.Preds) != 1 {
			continue
		}
		pred := b.Preds[0]
		if branch, ok := pred.Instrs[len(pred.Instrs)-1].(*ssa.If); ok {
			out = append(out, httpGuard{branch, pred.Succs[0] == b})
		}
	}
	return out
}

type httpResultTest struct {
	call  *ssa.Call
	index int
	value *ssa.Const
	want  bool
}

func httpResultTestOf(cond ssa.Value, taken bool) (httpResultTest, bool) {
	switch c := cond.(type) {
	case *ssa.UnOp:
		if c.Op == token.NOT {
			return httpResultTestOf(c.X, !taken)
		}
		return httpResultTest{}, false
	case *ssa.BinOp:
		if c.Op != token.EQL && c.Op != token.NEQ {
			return httpResultTest{}, false
		}
		for _, sides := range [][2]ssa.Value{{c.X, c.Y}, {c.Y, c.X}} {
			k, ok := sides[1].(*ssa.Const)
			if !ok {
				continue
			}
			if call, index, ok := httpResultOf(sides[0]); ok {
				return httpResultTest{call, index, k, (c.Op == token.EQL) == taken}, true
			}
		}
		return httpResultTest{}, false
	}
	if call, index, ok := httpResultOf(cond); ok {
		return httpResultTest{call: call, index: index, want: taken}, true
	}
	return httpResultTest{}, false
}

func httpResultOf(v ssa.Value) (*ssa.Call, int, bool) {
	switch x := v.(type) {
	case *ssa.Call:
		return x, 0, true
	case *ssa.Extract:
		if call, ok := x.Tuple.(*ssa.Call); ok {
			return call, x.Index, true
		}
	}
	return nil, 0, false
}

func (t httpResultTest) mayPass(v ssa.Value) bool {
	k, ok := v.(*ssa.Const)
	if !ok {
		return true
	}
	if t.value == nil {
		if k.Value == nil || k.Value.Kind() != constant.Bool {
			return true
		}
		return constant.BoolVal(k.Value) == t.want
	}
	switch {
	case k.Value == nil && t.value.Value == nil:
		return t.want
	case k.Value == nil || t.value.Value == nil:
		return !t.want
	case k.Value.Kind() != t.value.Value.Kind():
		return true
	}
	return constant.Compare(k.Value, token.EQL, t.value.Value) == t.want
}

func (w *world) httpCheckedHosts(t httpResultTest, arg int) ([]httpHostCmp, bool) {
	g := t.call.Common().StaticCallee()
	if g == nil || len(g.Blocks) == 0 || arg >= len(g.Params) {
		return nil, false
	}
	param := g.Params[arg]
	var cmps []httpHostCmp
	for _, c := range w.httpHostCmps(g) {
		if peel(c.other) == param {
			cmps = append(cmps, c)
		}
	}
	if len(cmps) == 0 {
		return nil, false
	}
	var proven []httpHostCmp
	passing := 0
	for _, b := range g.Blocks {
		ret, ok := b.Instrs[len(b.Instrs)-1].(*ssa.Return)
		if !ok || t.index >= len(ret.Results) || !t.mayPass(ret.Results[t.index]) {
			continue
		}
		passing++
		held := false
		for _, guard := range httpGuards(ret) {
			for _, c := range cmps {
				if says, ok := httpBranchSays(guard.branch.Cond, guard.taken, c); ok && says {
					held = true
					if !slices.ContainsFunc(proven, func(p httpHostCmp) bool { return p.value == c.value }) {
						proven = append(proven, c)
					}
				}
			}
		}
		if !held {
			return nil, false
		}
	}
	return proven, passing > 0
}

func httpBranchSays(cond ssa.Value, taken bool, c httpHostCmp) (bool, bool) {
	if u, ok := cond.(*ssa.UnOp); ok && u.Op == token.NOT {
		return httpBranchSays(u.X, !taken, c)
	}
	if cond != c.value {
		return false, false
	}
	return taken == c.equal, true
}

func httpReachesWith(c httpHostCmp, call ssa.CallInstruction) bool {
	ins, ok := c.value.(ssa.Instruction)
	if !ok {
		return false
	}
	cmps := httpCmpIndex(c.fn)
	cmps[c.value] = c
	b := ins.Block()
	return httpBlockReaches(b, slices.Index(b.Instrs, ins)+1, call, &c, cmps)
}

func httpCmpIndex(fn *ssa.Function) map[ssa.Value]httpHostCmp {
	out := map[ssa.Value]httpHostCmp{}
	for _, b := range fn.Blocks {
		for _, ins := range b.Instrs {
			v, ok := ins.(ssa.Value)
			if !ok {
				continue
			}
			if x, ok := v.(*ssa.BinOp); ok && (x.Op == token.EQL || x.Op == token.NEQ) {
				for _, sides := range [][2]ssa.Value{{x.X, x.Y}, {x.Y, x.X}} {
					if k, ok := peel(sides[1]).(*ssa.Const); ok {
						if s, ok := httpConstString(k); ok && httpServiceHostName(s) {
							out[v] = httpHostCmp{host: s, value: v, equal: x.Op == token.EQL, other: sides[0]}
						}
					}
				}
			}
			if x, ok := v.(*ssa.Call); ok {
				if f, args := callTarget(x.Common()); packagePath(f) == "strings" && f.Name() == "EqualFold" && len(args) == 2 {
					for _, sides := range [][2]ssa.Value{{args[0], args[1]}, {args[1], args[0]}} {
						if k, ok := peel(sides[1]).(*ssa.Const); ok {
							if s, ok := httpConstString(k); ok && httpServiceHostName(s) {
								out[v] = httpHostCmp{host: s, value: v, equal: true, other: sides[0]}
							}
						}
					}
				}
			}
		}
	}
	return out
}

func httpBlockReaches(from *ssa.BasicBlock, start int, call ssa.CallInstruction, fact *httpHostCmp, cmps map[ssa.Value]httpHostCmp) bool {
	return httpReachesUnder(from, start, call, fact, cmps, nil, nil)
}

func httpReachesUnder(from *ssa.BasicBlock, start int, call ssa.CallInstruction, fact *httpHostCmp, cmps map[ssa.Value]httpHostCmp, site *ssa.Call, results []ssa.Value) bool {
	if from == call.Block() && slices.Index(from.Instrs, ssa.Instruction(call)) >= start {
		return true
	}
	seen := map[*ssa.BasicBlock]bool{}
	var walk func(b *ssa.BasicBlock) bool
	next := func(b *ssa.BasicBlock) bool {
		for _, s := range httpEdgesUnder(b, fact, cmps, site, results) {
			if walk(s) {
				return true
			}
		}
		return false
	}
	walk = func(b *ssa.BasicBlock) bool {
		if b == call.Block() {
			return true
		}
		if seen[b] {
			return false
		}
		seen[b] = true
		return next(b)
	}
	seen[from] = true
	return next(from)
}

func httpEdgesUnder(b *ssa.BasicBlock, fact *httpHostCmp, cmps map[ssa.Value]httpHostCmp, site *ssa.Call, results []ssa.Value) []*ssa.BasicBlock {
	succs := b.Succs
	branch, ok := b.Instrs[len(b.Instrs)-1].(*ssa.If)
	if !ok || len(succs) != 2 {
		return succs
	}
	if fact != nil {
		if equal, ok := httpDecides(branch.Cond, *fact, cmps); ok {
			if equal {
				return succs[:1]
			}
			return succs[1:]
		}
	}
	if site == nil {
		return succs
	}
	var out []*ssa.BasicBlock
	for i, s := range succs {
		if t, ok := httpResultTestOf(branch.Cond, i == 0); ok && t.call == site && t.index < len(results) && !t.mayPass(results[t.index]) {
			continue
		}
		out = append(out, s)
	}
	return out
}

func httpReturnsWith(fn *ssa.Function, fact httpHostCmp) []*ssa.Return {
	cmps := httpCmpIndex(fn)
	if fact.value != nil {
		cmps[fact.value] = fact
	}
	var out []*ssa.Return
	seen := map[*ssa.BasicBlock]bool{}
	queue := []*ssa.BasicBlock{fn.Blocks[0]}
	for len(queue) > 0 {
		b := queue[0]
		queue = queue[1:]
		if seen[b] {
			continue
		}
		seen[b] = true
		if ret, ok := b.Instrs[len(b.Instrs)-1].(*ssa.Return); ok {
			out = append(out, ret)
		}
		queue = append(queue, httpEdgesUnder(b, &fact, cmps, nil, nil)...)
	}
	return out
}

func httpDecides(cond ssa.Value, fact httpHostCmp, cmps map[ssa.Value]httpHostCmp) (bool, bool) {
	if u, ok := cond.(*ssa.UnOp); ok && u.Op == token.NOT {
		v, ok := httpDecides(u.X, fact, cmps)
		return !v, ok
	}
	c, ok := cmps[cond]
	if !ok || !httpSameRead(c.other, fact.other) {
		return false, false
	}
	same := strings.EqualFold(c.host, fact.host)
	return same == c.equal, true
}

func httpSameRead(a, b ssa.Value) bool {
	a, b = peel(a), peel(b)
	if a == b {
		return true
	}
	la, ok1 := a.(*ssa.UnOp)
	lb, ok2 := b.(*ssa.UnOp)
	if !ok1 || !ok2 || la.Op != token.MUL || lb.Op != token.MUL {
		return false
	}
	fa, ok1 := la.X.(*ssa.FieldAddr)
	fb, ok2 := lb.X.(*ssa.FieldAddr)
	return ok1 && ok2 && fa.Field == fb.Field && (fa.X == fb.X || httpSameBase(fa.X, fb.X))
}

func httpSameValue(a, b ssa.Value) bool {
	a, b = peel(a), peel(b)
	if a == b {
		return true
	}
	la, ok1 := a.(*ssa.UnOp)
	lb, ok2 := b.(*ssa.UnOp)
	if !ok1 || !ok2 || la.Op != token.MUL || lb.Op != token.MUL {
		return false
	}
	fa, ok1 := la.X.(*ssa.FieldAddr)
	fb, ok2 := lb.X.(*ssa.FieldAddr)
	if !ok1 || !ok2 || fa.Field != fb.Field || fa.X != fb.X {
		return false
	}
	alloc, ok := fa.X.(*ssa.Alloc)
	if !ok {
		return false
	}
	var whole []*ssa.Store
	if !httpFieldKept(alloc, fa.Field, &whole, 0) || len(whole) > 1 {
		return false
	}
	return len(whole) == 0 || (httpBefore(whole[0], la) && httpBefore(whole[0], lb))
}

func httpFieldKept(addr ssa.Value, index int, whole *[]*ssa.Store, depth int) bool {
	if depth > 4 {
		return false
	}
	refs := addr.Referrers()
	if refs == nil {
		return true
	}
	for _, ref := range *refs {
		switch r := ref.(type) {
		case *ssa.Store:
			if r.Addr != addr || depth > 0 {
				return false
			}
			*whole = append(*whole, r)
		case *ssa.UnOp:
			if r.Op != token.MUL {
				return false
			}
		case *ssa.DebugRef:
		case *ssa.FieldAddr:
			if r.Field == index && !onlyLoaded(r) {
				return false
			}
		case *ssa.MakeClosure:
			fn, ok := r.Fn.(*ssa.Function)
			if !ok {
				return false
			}
			for i, b := range r.Bindings {
				if b == addr && !httpFieldKept(fn.FreeVars[i], index, whole, depth+1) {
					return false
				}
			}
		default:
			return false
		}
	}
	return true
}

func (w *world) httpRoundTripRows() []row {
	var rows []row
	for _, call := range w.calls {
		f, args := callTarget(call.Common())
		if f == nil || packagePath(f) != "net/http" || f.Name() != "RoundTrip" || len(args) != 1 ||
			(receiver(f) != "RoundTripper" && receiver(f) != "Transport") {
			continue
		}
		built, method, target, ok := httpBuiltRequest(args[0], call.Parent())
		if !ok {
			continue
		}
		at, ok := w.callSite(call)
		if !ok {
			continue
		}
		rows = append(rows, w.httpRoundTripRow(call, f, at, built, method, target))
	}
	return rows
}

func httpBuiltRequest(v ssa.Value, fn *ssa.Function) (*ssa.Call, ssa.Value, ssa.Value, bool) {
	ex, ok := peel(v).(*ssa.Extract)
	if !ok || ex.Index != 0 {
		return nil, nil, nil, false
	}
	call, ok := ex.Tuple.(*ssa.Call)
	if !ok || call.Parent() != fn {
		return nil, nil, nil, false
	}
	f, args := callTarget(call.Common())
	if packagePath(f) != "net/http" || receiver(f) != "" {
		return nil, nil, nil, false
	}
	switch {
	case f.Name() == "NewRequest" && len(args) == 3:
		return call, args[0], args[1], true
	case f.Name() == "NewRequestWithContext" && len(args) == 4:
		return call, args[1], args[2], true
	}
	return nil, nil, nil, false
}

type httpURLPiece struct {
	text  string
	value ssa.Value
}

func (w *world) httpURLPieces(v ssa.Value, depth int) []httpURLPiece {
	if b, ok := peel(v).(*ssa.BinOp); ok && b.Op == token.ADD && depth < 16 {
		return append(w.httpURLPieces(b.X, depth+1), w.httpURLPieces(b.Y, depth+1)...)
	}
	if s, ok := w.text(v); ok {
		return []httpURLPiece{{text: s}}
	}
	return []httpURLPiece{{value: v}}
}

func (w *world) httpRoundTripRow(call ssa.CallInstruction, f *types.Func, at end, built *ssa.Call, methodArg, target ssa.Value) row {
	fn := call.Parent()
	method := "*"
	how := []string{fmt.Sprintf("%s at %s sends the request %s builds at %s", f.FullName(), positionOf(w, call), httpCalleeFullName(built), positionOf(w, built))}
	if s, ok := w.text(methodArg); ok {
		method = strings.ToUpper(s)
	} else {
		how = append(how, "the method is "+httpDescribe(methodArg)+", known only at run time")
	}
	r := row{Kind: "http", From: []end{at}, Join: join{"call", f.FullName() + " in " + fn.String()}}
	v := via{Medium: "http", Role: "call", Waits: true}
	open := func(reason string) row {
		v.Open = reason
		v.How = strings.Join(how, "; ")
		if r.Name == "" {
			r.Name = method + " (runtime path)"
		}
		r.To = openEnd{"the host is not resolved: " + reason}
		r.Via = []via{v}
		return r
	}
	pieces := w.httpURLPieces(target, 0)
	var merged []httpURLPiece
	for _, p := range pieces {
		if n := len(merged); n > 0 && p.value == nil && merged[n-1].value == nil {
			merged[n-1].text += p.text
			continue
		}
		merged = append(merged, p)
	}
	if len(merged) == 0 || merged[0].value != nil {
		return open("the URL is " + httpDescribe(target) + ", known only at run time")
	}
	_, rest, ok := strings.Cut(merged[0].text, "://")
	if !ok {
		return open("the URL " + strconv.Quote(merged[0].text) + " names no scheme")
	}
	var hostText string
	var hostValue ssa.Value
	var tail []httpURLPiece
	switch i := strings.IndexAny(rest, "/?#"); {
	case rest == "" && len(merged) > 1:
		hostValue, tail = merged[1].value, merged[2:]
		if len(tail) > 0 && (tail[0].value != nil || !strings.HasPrefix(tail[0].text, "/") && !strings.HasPrefix(tail[0].text, "?")) {
			return open("the host is " + httpDescribe(hostValue) + " joined with more of the URL")
		}
	case i >= 0:
		hostText, tail = rest[:i], append([]httpURLPiece{{text: rest[i:]}}, merged[1:]...)
	case len(merged) == 1:
		hostText = rest
	default:
		return open("the host is " + strconv.Quote(rest) + " joined with " + httpDescribe(merged[1].value))
	}
	path, pattern := httpPathOf(tail)
	v.Name, v.Pattern = method+" "+path, pattern
	r.Name = v.Name
	var cmps []httpHostCmp
	switch {
	case hostValue == nil:
		if !httpServiceHostName(hostText) {
			return open("the URL names " + strconv.Quote(hostText) + ", not an outside service's host")
		}
		how = append(how, "the URL names the host "+hostText)
		cmps = []httpHostCmp{{host: hostText}}
	default:
		if host, what, ok := w.httpHostValue(hostValue, nil); ok {
			how = append(how, "the URL's host is "+what)
			cmps = []httpHostCmp{{host: host}}
			break
		}
		p, ok := peel(hostValue).(*ssa.Parameter)
		if !ok || p.Parent() != fn {
			return open("the URL's host is " + httpDescribe(hostValue) + ", known only at run time")
		}
		proven, notes, reason := w.httpParamHosts(p)
		if reason != "" {
			return open(reason)
		}
		how = append(how, notes...)
		cmps = proven
	}
	hosts := httpHostsOf(cmps)
	service := httpServiceOfHost(hosts[0])
	for _, h := range hosts[1:] {
		if httpServiceOfHost(h) != service {
			return open("the URL's host is one of " + strings.Join(hosts, ", ") + ", which name different services")
		}
	}
	v.How = strings.Join(how, "; ")
	if service == "GitHub" {
		v.Medium, v.Store = "github", strings.Join(hosts, ", ")
		r.To = openEnd{"GitHub serves this request; no route of the loaded Go code does"}
	} else {
		r.To = httpThingEnd{"outside|" + service}
	}
	r.Via = []via{v}
	return r
}

func httpPathOf(tail []httpURLPiece) (string, bool) {
	var b strings.Builder
	pattern := false
	for _, p := range tail {
		if p.value != nil {
			b.WriteString("{x}")
			pattern = true
			continue
		}
		if i := strings.IndexAny(p.text, "?#"); i >= 0 {
			b.WriteString(p.text[:i])
			break
		}
		b.WriteString(p.text)
	}
	if b.Len() == 0 {
		return "/", pattern
	}
	return b.String(), pattern
}

func (w *world) httpParamHosts(p *ssa.Parameter) ([]httpHostCmp, []string, string) {
	fn := p.Parent()
	index := slices.Index(fn.Params, p)
	described := "parameter " + p.Name() + " of " + httpShortName(fn)
	node := w.graph.Nodes[fn]
	if node == nil || len(node.In) == 0 {
		return nil, nil, "the URL's host is " + described + ", and no static call of it in the loaded code says what it holds"
	}
	edges := slices.Clone(node.In)
	slices.SortStableFunc(edges, func(a, b *callgraph.Edge) int { return w.httpPosCompare(a.Site.Pos(), b.Site.Pos()) })
	var all []httpHostCmp
	var notes []string
	for _, edge := range edges {
		site := edge.Site
		c := site.Common()
		if c.StaticCallee() != fn || index >= len(c.Args) {
			return nil, nil, "the URL's host is " + described + ", and its call at " + positionOf(w, site) + " is one this rule does not read"
		}
		arg := c.Args[index]
		var here []httpHostCmp
		checked := false
		for _, guard := range httpGuards(site) {
			t, ok := httpResultTestOf(guard.branch.Cond, guard.taken)
			if !ok {
				continue
			}
			g := t.call.Common().StaticCallee()
			if g == nil || g.Pkg != fn.Pkg {
				continue
			}
			for j, given := range t.call.Common().Args {
				if !httpSameValue(given, arg) {
					continue
				}
				cmps, ok := w.httpCheckedHosts(t, j)
				if !ok {
					continue
				}
				if checked {
					here = slices.DeleteFunc(here, func(h httpHostCmp) bool {
						return !slices.ContainsFunc(cmps, func(c httpHostCmp) bool { return c.host == h.host })
					})
				} else {
					here, checked = cmps, true
				}
				notes = append(notes, fmt.Sprintf("its call at %s runs only on a branch that tests result %d of %s, called at %s with the same host, which returns a result that takes that branch only where its parameter %s equals %s",
					positionOf(w, site), t.index, httpShortName(g), positionOf(w, t.call), g.Params[j].Name(), httpCmpJoin(cmps, " or ")))
			}
		}
		if !checked {
			return nil, nil, "the URL's host is " + described + ", and its call at " + positionOf(w, site) + " follows no check that holds it to fixed hosts"
		}
		if len(here) == 0 {
			return nil, nil, "the URL's host is " + described + ", and the checks before its call at " + positionOf(w, site) + " allow no one host"
		}
		all = append(all, here...)
	}
	notes = append(notes, "so the host is "+strings.Join(httpHostsOf(all), " or "))
	return all, append([]string{"the URL's host is " + described}, notes...), ""
}

func httpHostsOf(cmps []httpHostCmp) []string {
	var hosts []string
	for _, c := range cmps {
		if !slices.Contains(hosts, c.host) {
			hosts = append(hosts, c.host)
		}
	}
	slices.Sort(hosts)
	return hosts
}

func httpCmpText(cmps []httpHostCmp) string { return httpCmpJoin(cmps, "; ") }

func httpCmpJoin(cmps []httpHostCmp, sep string) string {
	sorted := slices.Clone(cmps)
	slices.SortStableFunc(sorted, func(a, b httpHostCmp) int { return strings.Compare(a.host, b.host) })
	var parts []string
	for i := 0; i < len(sorted); {
		j := i
		var at []string
		for ; j < len(sorted) && sorted[j].host == sorted[i].host && sorted[j].what == sorted[i].what && sorted[j].via == sorted[i].via; j++ {
			if !slices.Contains(at, sorted[j].at) {
				at = append(at, sorted[j].at)
			}
		}
		part := sorted[i].what + " at " + strings.Join(at, ", ")
		if sorted[i].via != "" {
			part += " " + sorted[i].via
		}
		parts = append(parts, part)
		i = j
	}
	return strings.Join(parts, sep)
}

func httpShortName(fn *ssa.Function) string {
	if fn.Pkg == nil {
		return fn.String()
	}
	return fn.RelString(fn.Pkg.Pkg)
}

func httpCalleeFullName(call *ssa.Call) string {
	if f, _ := callTarget(call.Common()); f != nil {
		return f.FullName()
	}
	return "a call"
}

func httpDescribe(v ssa.Value) string {
	if p, ok := peel(v).(*ssa.Parameter); ok {
		return "parameter " + p.Name() + " of " + httpShortName(p.Parent())
	}
	return (&urlEval{}).describe(v)
}

func (w *world) httpAt(pos token.Pos) string {
	if !pos.IsValid() {
		return "(no position)"
	}
	p := w.fset.PositionFor(pos, false)
	if f, ok := w.files[w.fset.File(pos)]; ok {
		return fmt.Sprintf("%s:%d", f.name, p.Line)
	}
	return fmt.Sprintf("%s:%d", filepath.Base(p.Filename), p.Line)
}
