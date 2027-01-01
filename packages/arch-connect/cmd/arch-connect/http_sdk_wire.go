package main

import (
	"cmp"
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

var httpWasmRuntimes = []string{"github.com/extism/go-sdk", "github.com/tetratelabs/wazero"}

type httpSDKProgram struct {
	prog      *ssa.Program
	fset      *token.FileSet
	body      map[*types.Package]bool
	files     map[*token.File]string
	fields    map[fieldKey][]*ssa.Store
	globals   map[*ssa.Global][]*ssa.Store
	types     []*types.Named
	made      map[string]bool
	protocols map[string]httpSDKProtocol
	pathStyle map[string]string
	err       error
}

type httpSDKProtocol struct {
	version, service, at string
}

type httpSDKWire struct {
	method, path string
	template     string
	at           string
	runtime      string
	grpc         bool
	header       string
	aws          bool
	fn           *ssa.Function
}

func (x httpSDKWire) key() string { return x.method + " " + x.path + " " + x.runtime }

type httpSDKWireOf struct {
	name             string
	pattern          bool
	how              string
	open             string
	held             string
	method, template string
}

var httpSDKProgramCache sync.Map

func (w *world) httpSDKProgramFor(dir string, pkgs []string, ctors []*types.Func) *httpSDKProgram {
	if cached, ok := httpSDKProgramCache.Load(w); ok {
		return cached.(*httpSDKProgram)
	}
	p := httpLoadSDKProgram(dir, pkgs)
	if p.err == nil {
		p.made, p.protocols = map[string]bool{}, map[string]httpSDKProtocol{}
		for _, c := range ctors {
			if fn := p.function(c); fn != nil {
				p.collectMade(fn, 0, map[*ssa.Function]bool{})
			}
		}
	}
	httpSDKProgramCache.Store(w, p)
	return p
}

func httpLoadSDKProgram(dir string, pkgs []string) *httpSDKProgram {
	env := append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=readonly")
	graph, err := packages.Load(&packages.Config{Dir: dir, Env: env, Mode: packages.NeedName | packages.NeedImports | packages.NeedDeps | packages.NeedModule}, pkgs...)
	if err != nil {
		return &httpSDKProgram{err: err}
	}
	modules := map[string]bool{}
	for _, g := range graph {
		if g.Module != nil {
			modules[g.Module.Path] = true
		}
	}
	for _, g := range graph {
		if s, ok := httpSDKOf(g.PkgPath); ok {
			for _, m := range s.code {
				modules[m] = true
			}
		}
	}
	var selected []string
	packages.Visit(graph, nil, func(g *packages.Package) {
		if g.Module != nil && modules[g.Module.Path] {
			selected = append(selected, g.PkgPath)
		}
	})
	slices.Sort(selected)
	loaded, err := packages.Load(&packages.Config{Dir: dir, Env: env, Mode: packages.LoadSyntax | packages.NeedModule}, selected...)
	if err != nil {
		return &httpSDKProgram{err: err}
	}
	prog, roots := ssautil.Packages(loaded, 0)
	prog.Build()
	p := &httpSDKProgram{prog: prog, fset: prog.Fset, body: map[*types.Package]bool{}, files: map[*token.File]string{},
		fields: map[fieldKey][]*ssa.Store{}, globals: map[*ssa.Global][]*ssa.Store{}}
	for i, lp := range loaded {
		if roots[i] == nil || len(lp.Syntax) == 0 {
			continue
		}
		p.body[lp.Types] = true
		for _, f := range lp.Syntax {
			tf := prog.Fset.File(f.Pos())
			name := filepath.Base(tf.Name())
			if lp.Module != nil && lp.Module.Dir != "" {
				if rel, err := filepath.Rel(lp.Module.Dir, tf.Name()); err == nil {
					name = lp.Module.Path + "@" + lp.Module.Version + "/" + filepath.ToSlash(rel)
				}
			}
			p.files[tf] = name
		}
		scope := lp.Types.Scope()
		for _, n := range scope.Names() {
			if tn, ok := scope.Lookup(n).(*types.TypeName); ok {
				if named, ok := types.Unalias(tn.Type()).(*types.Named); ok && !tn.IsAlias() {
					p.types = append(p.types, named)
				}
			}
		}
	}
	fns := ssautil.AllFunctions(prog)
	ordered := make([]*ssa.Function, 0, len(fns))
	for fn := range fns {
		if fn.Pkg != nil && p.body[fn.Pkg.Pkg] {
			ordered = append(ordered, fn)
		}
	}
	slices.SortFunc(ordered, func(a, b *ssa.Function) int { return strings.Compare(a.String(), b.String()) })
	for _, fn := range ordered {
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				s, ok := ins.(*ssa.Store)
				if !ok {
					continue
				}
				switch a := s.Addr.(type) {
				case *ssa.FieldAddr:
					k := fieldKey{types.TypeString(a.X.Type(), nil), a.Field}
					p.fields[k] = append(p.fields[k], s)
				case *ssa.Global:
					p.globals[a] = append(p.globals[a], s)
				}
			}
		}
	}
	return p
}

func (p *httpSDKProgram) at(pos token.Pos) string {
	if !pos.IsValid() {
		return "(no position)"
	}
	tf := p.fset.File(pos)
	name, ok := p.files[tf]
	if !ok {
		name = filepath.Base(tf.Name())
	}
	return fmt.Sprintf("%s:%d", name, p.fset.PositionFor(pos, false).Line)
}

func (p *httpSDKProgram) function(f *types.Func) *ssa.Function {
	pkg := p.prog.ImportedPackage(f.Pkg().Path())
	if pkg == nil {
		return nil
	}
	sig := f.Type().(*types.Signature)
	if sig.Recv() == nil {
		return pkg.Func(f.Name())
	}
	named := p.named(pkg.Pkg, receiver(f))
	if named == nil {
		return nil
	}
	if _, iface := named.Underlying().(*types.Interface); iface {
		return nil
	}
	sel := p.prog.MethodSets.MethodSet(types.NewPointer(named)).Lookup(pkg.Pkg, f.Name())
	if sel == nil {
		return nil
	}
	return p.prog.MethodValue(sel)
}

func (p *httpSDKProgram) named(pkg *types.Package, name string) *types.Named {
	tn, ok := pkg.Scope().Lookup(name).(*types.TypeName)
	if !ok {
		return nil
	}
	named, _ := types.Unalias(tn.Type()).(*types.Named)
	return named
}

func (p *httpSDKProgram) interfaceMethod(f *types.Func) (*types.Interface, string, bool) {
	sig := f.Type().(*types.Signature)
	if sig.Recv() == nil {
		return nil, "", false
	}
	pkg := p.prog.ImportedPackage(f.Pkg().Path())
	if pkg == nil {
		return nil, "", false
	}
	named := p.named(pkg.Pkg, receiver(f))
	if named == nil {
		return nil, "", false
	}
	iface, ok := named.Underlying().(*types.Interface)
	return iface, f.Name(), ok
}

func (p *httpSDKProgram) collectMade(fn *ssa.Function, depth int, seen map[*ssa.Function]bool) {
	fn = p.bodyOf(fn)
	if fn == nil || seen[fn] || depth > 6 {
		return
	}
	seen[fn] = true
	for _, b := range fn.Blocks {
		for _, ins := range b.Instrs {
			switch x := ins.(type) {
			case *ssa.MakeInterface:
				if named := httpNamedOf(x.X.Type()); named != nil && named.Obj().Pkg() != nil && p.body[named.Obj().Pkg()] {
					p.made[types.TypeString(named, nil)] = true
				}
			case ssa.CallInstruction:
				if f, args := callTarget(x.Common()); f != nil && packagePath(f) == "github.com/aws/smithy-go/transport/http/protocol/awsjson" && (f.Name() == "New10" || f.Name() == "New11") && len(args) > 0 && fn.Pkg != nil {
					version := map[string]string{"New10": "1.0", "New11": "1.1"}[f.Name()]
					p.protocols[fn.Pkg.Pkg.Path()] = httpSDKProtocol{version: version, service: p.schemaName(args[0]), at: p.at(x.Pos())}
				}
				if callee := x.Common().StaticCallee(); callee != nil {
					p.collectMade(callee, depth+1, seen)
				}
			}
		}
	}
	for _, anon := range fn.AnonFuncs {
		p.collectMade(anon, depth+1, seen)
	}
}

func (p *httpSDKProgram) bodyOf(fn *ssa.Function) *ssa.Function {
	if fn == nil {
		return nil
	}
	if len(fn.Blocks) == 0 && fn.Origin() != nil {
		fn = fn.Origin()
	}
	if len(fn.Blocks) == 0 {
		return nil
	}
	if fn.Pkg == nil {
		return fn
	}
	if !p.body[fn.Pkg.Pkg] {
		return nil
	}
	return fn
}

func httpNamedOf(t types.Type) *types.Named {
	if ptr, ok := types.Unalias(t).(*types.Pointer); ok {
		t = ptr.Elem()
	}
	n, _ := types.Unalias(t).(*types.Named)
	return n
}

func (p *httpSDKProgram) implementations(iface *types.Interface, name string) ([]*ssa.Function, bool) {
	var all, made []*ssa.Function
	for _, n := range p.types {
		if types.IsInterface(n) {
			continue
		}
		var t types.Type = n
		if !types.Implements(t, iface) {
			t = types.NewPointer(n)
			if !types.Implements(t, iface) {
				continue
			}
		}
		sel := p.prog.MethodSets.MethodSet(t).Lookup(n.Obj().Pkg(), name)
		if sel == nil {
			if m, _, _ := types.LookupFieldOrMethod(t, true, nil, name); m != nil {
				sel = p.prog.MethodSets.MethodSet(t).Lookup(m.Pkg(), name)
			}
		}
		if sel == nil {
			continue
		}
		fn := p.prog.MethodValue(sel)
		all = append(all, fn)
		if p.made[types.TypeString(n, nil)] {
			made = append(made, fn)
		}
	}
	if len(made) > 0 {
		return made, true
	}
	return all, false
}

type httpSDKWalk struct {
	p       *httpSDKProgram
	seen    map[*ssa.Function]bool
	queue   []httpSDKStep
	wires   []httpSDKWire
	wasm    []string
	notes   []string
	guessed map[*ssa.Function]bool
	from    map[*ssa.Function]*ssa.Function
	cur     *ssa.Function
	guess   bool
}

type httpSDKStep struct {
	fn    *ssa.Function
	depth int
}

const httpSDKDepth = 12

func (ww *httpSDKWalk) walk(fn *ssa.Function, depth int) {
	fn = ww.p.bodyOf(fn)
	if fn == nil || ww.seen[fn] || depth > httpSDKDepth {
		return
	}
	ww.seen[fn] = true
	ww.from[fn] = ww.cur
	if ww.guess {
		ww.guessed[fn] = true
	}
	ww.queue = append(ww.queue, httpSDKStep{fn, depth})
}

func (ww *httpSDKWalk) run() {
	for len(ww.queue) > 0 {
		step := ww.queue[0]
		ww.queue = ww.queue[1:]
		ww.cur = step.fn
		for _, b := range step.fn.Blocks {
			for _, ins := range b.Instrs {
				switch x := ins.(type) {
				case *ssa.Go:
				case ssa.CallInstruction:
					ww.call(step.fn, x, step.depth)
				case *ssa.Store:
					ww.funcValue(x.Val, step.depth)
				}
			}
		}
		ww.serializer(step.fn)
	}
}

func (ww *httpSDKWalk) funcValue(v ssa.Value, depth int) {
	switch x := peel(v).(type) {
	case *ssa.Function:
		ww.walk(x, depth+1)
	case *ssa.MakeClosure:
		if g, ok := x.Fn.(*ssa.Function); ok {
			ww.walk(g, depth+1)
		}
	}
}

func httpArgValues(args []ssa.Value) []ssa.Value {
	var out []ssa.Value
	for _, a := range args {
		slice, ok := a.(*ssa.Slice)
		if !ok {
			out = append(out, a)
			continue
		}
		array, ok := slice.X.(*ssa.Alloc)
		if !ok {
			out = append(out, a)
			continue
		}
		for _, ref := range *array.Referrers() {
			ia, ok := ref.(*ssa.IndexAddr)
			if !ok {
				continue
			}
			for _, use := range *ia.Referrers() {
				if st, ok := use.(*ssa.Store); ok && st.Addr == ia {
					out = append(out, st.Val)
				}
			}
		}
	}
	return out
}

func (ww *httpSDKWalk) call(fn *ssa.Function, c ssa.CallInstruction, depth int) {
	common := c.Common()
	f, args := callTarget(common)
	if f != nil && f.Pkg() != nil && slices.ContainsFunc(httpWasmRuntimes, func(r string) bool { return f.Pkg().Path() == r || strings.HasPrefix(f.Pkg().Path(), r+"/") }) {
		ww.wasm = append(ww.wasm, fmt.Sprintf("%s at %s", f.FullName(), ww.p.at(c.Pos())))
		return
	}
	if ww.detect(c, f, args) {
		return
	}
	if common.IsInvoke() {
		iface, ok := common.Value.Type().Underlying().(*types.Interface)
		named := httpNamedOf(common.Value.Type())
		if ok && named != nil && named.Obj().Pkg() != nil && ww.p.body[named.Obj().Pkg()] {
			impls, decided := ww.p.implementations(iface, common.Method.Name())
			ww.guess = !decided && len(impls) > 1
			for _, impl := range impls {
				ww.walk(impl, depth+1)
			}
			ww.guess = false
		}
	} else if callee := common.StaticCallee(); callee != nil {
		ww.walk(callee, depth+1)
	}
	for _, a := range httpArgValues(common.Args) {
		ww.funcValue(a, depth)
		switch v := a.(type) {
		case *ssa.MakeInterface:
			named := httpNamedOf(v.X.Type())
			iface, ok := v.Type().Underlying().(*types.Interface)
			if named == nil || !ok || iface.NumMethods() == 0 || named.Obj().Pkg() == nil || !ww.p.body[named.Obj().Pkg()] {
				continue
			}
			mset := ww.p.prog.MethodSets.MethodSet(v.X.Type())
			for m := range iface.Methods() {
				if sel := mset.Lookup(m.Pkg(), m.Name()); sel != nil {
					ww.walk(ww.p.prog.MethodValue(sel), depth+1)
				}
			}
		}
	}
}

func (ww *httpSDKWalk) detect(c ssa.CallInstruction, f *types.Func, args []ssa.Value) bool {
	if f == nil {
		return false
	}
	at := ww.p.at(c.Pos())
	switch name := f.FullName(); {
	case name == "net/http.NewRequest" || name == "net/http.NewRequestWithContext":
		if name == "net/http.NewRequestWithContext" {
			args = args[1:]
		}
		method := httpConstText(args[0])
		p, template := ww.p.requestPath(args[1])
		ww.wires = append(ww.wires, httpSDKWire{method: method, path: p, template: template, at: at, fn: ww.cur})
		return true
	case strings.HasPrefix(name, "(google.golang.org/grpc.ClientConnInterface).") || strings.HasPrefix(name, "(*google.golang.org/grpc.ClientConn)."):
		i := map[string]int{"Invoke": 1, "NewStream": 2}[f.Name()]
		if i == 0 || i >= len(args) {
			return false
		}
		method := httpConstText(args[i])
		ww.wires = append(ww.wires, httpSDKWire{method: "POST", path: method, template: method, at: at, grpc: true, fn: ww.cur})
		return true
	case strings.HasPrefix(packagePath(f), "github.com/google/go-github/") && receiver(f) == "Client" && f.Name() == "NewRequest":
		if len(args) < 3 {
			return false
		}
		method := httpConstText(args[1])
		rel, template := ww.p.relativePath(args[2])
		base := ww.p.fieldBasePath(common(c).Args[0], "baseURL")
		ww.wires = append(ww.wires, httpSDKWire{method: method, path: httpJoinBase(base, rel), template: httpJoinBase(base, template), at: at, fn: ww.cur})
		return true
	case packagePath(f) == "github.com/aws/smithy-go" && f.Name() == "NewOperationSchema" && len(args) > 0:
		method, uri, where, ok := ww.p.schemaHTTP(args[0])
		if !ok {
			if ww.cur != nil && ww.cur.Pkg != nil {
				if proto, found := ww.p.protocols[ww.cur.Pkg.Pkg.Path()]; found && proto.service != "" {
					if op := ww.p.schemaName(args[0]); op != "" {
						header := fmt.Sprintf("X-Amz-Target: %s.%s, which the awsJson %s protocol the client makes at %s sets", proto.service, op, proto.version, proto.at)
						ww.wires = append(ww.wires, httpSDKWire{method: "POST", path: "/", template: "/", at: where, header: header, fn: ww.cur})
						return true
					}
				}
			}
			ww.notes = append(ww.notes, "the operation's schema "+where+" declares no HTTP method and path; the client's protocol writes the request at run time")
			return true
		}
		ww.wires = append(ww.wires, httpSDKWire{method: method, path: httpTemplatePath(uri), template: uri, at: where, aws: true, fn: ww.cur})
		return true
	}
	return false
}

func common(c ssa.CallInstruction) *ssa.CallCommon { return c.Common() }

func (ww *httpSDKWalk) serializer(fn *ssa.Function) {
	var split *ssa.Call
	method := ""
	runtime := ""
	for _, b := range fn.Blocks {
		for _, ins := range b.Instrs {
			switch x := ins.(type) {
			case *ssa.Call:
				f, args := callTarget(x.Common())
				switch {
				case f == nil:
				case packagePath(f) == "github.com/aws/smithy-go/encoding/httpbinding" && f.Name() == "SplitURI" && len(args) == 1:
					if _, ok := args[0].(*ssa.Const); ok {
						split = x
					}
				case packagePath(f) == "github.com/aws/smithy-go/transport/http" && f.Name() == "JoinPath" && len(args) == 2:
					if e, ok := args[1].(*ssa.Extract); ok && split != nil && e.Tuple == split {
						if k, ok := args[0].(*ssa.Const); !ok || httpConstText(k) != "" {
							runtime = "the serializer joins it onto the request URL's path at " + ww.p.at(x.Pos()) + ", which the endpoint the client resolves at run time sets"
						}
					}
				}
			case *ssa.Store:
				if fa, ok := x.Addr.(*ssa.FieldAddr); ok && httpFieldName(fa) == "net/http.Request.Method" {
					method = httpConstText(x.Val)
				}
			}
		}
	}
	if split == nil || method == "" {
		return
	}
	uri := httpConstText(split.Common().Args[0])
	pathPart, _, _ := strings.Cut(uri, "?")
	ww.wires = append(ww.wires, httpSDKWire{method: method, path: httpTemplatePath(pathPart), template: uri, at: ww.p.at(split.Pos()), runtime: runtime, aws: true, fn: fn})
}

func httpConstText(v ssa.Value) string {
	if k, ok := peel(v).(*ssa.Const); ok && k.Value != nil && k.Value.Kind() == constant.String {
		return constant.StringVal(k.Value)
	}
	return ""
}

func httpTemplatePath(t string) string {
	var b strings.Builder
	for {
		i := strings.IndexByte(t, '{')
		if i < 0 {
			b.WriteString(t)
			return b.String()
		}
		j := strings.IndexByte(t[i:], '}')
		if j < 0 {
			b.WriteString(t)
			return b.String()
		}
		b.WriteString(t[:i] + "{x}")
		t = t[i+j+1:]
	}
}

func httpJoinBase(base, rel string) string {
	if rel == "" || base == "" {
		return ""
	}
	if strings.HasPrefix(rel, "/") {
		return rel
	}
	if !strings.HasSuffix(base, "/") {
		base = path.Dir(base) + "/"
	}
	return base + rel
}

func (p *httpSDKProgram) requestPath(v ssa.Value) (string, string) {
	for {
		add, ok := v.(*ssa.BinOp)
		if !ok || add.Op != token.ADD {
			break
		}
		v = add.X
	}
	if s := httpConstText(v); s != "" {
		if u, err := url.Parse(s); err == nil {
			return httpTemplatePath(u.Path), u.Path
		}
	}
	call, ok := v.(*ssa.Call)
	if !ok {
		return "", ""
	}
	f, args := callTarget(call.Common())
	if f == nil || packagePath(f) != "google.golang.org/api/googleapi" || f.Name() != "ResolveRelative" || len(args) != 2 {
		return "", ""
	}
	rel := httpConstText(args[1])
	base := p.basePath(args[0])
	template := httpJoinBase(base, rel)
	return httpTemplatePath(template), template
}

func (p *httpSDKProgram) relativePath(v ssa.Value) (string, string) {
	for range 4 {
		if s := httpConstText(v); s != "" {
			return httpTemplatePath(s), s
		}
		var call *ssa.Call
		switch x := v.(type) {
		case *ssa.Call:
			call = x
		case *ssa.Extract:
			call, _ = x.Tuple.(*ssa.Call)
		}
		if call == nil {
			return "", ""
		}
		f, args := callTarget(call.Common())
		if f == nil || len(args) == 0 {
			return "", ""
		}
		if f.FullName() == "fmt.Sprintf" {
			format := httpConstText(args[0])
			if format == "" {
				return "", ""
			}
			return httpFormatPath(format), format
		}
		if f.Pkg() == nil || !p.body[f.Pkg()] {
			return "", ""
		}
		v = args[0]
	}
	return "", ""
}

func httpFormatPath(format string) string {
	var b strings.Builder
	for i := 0; i < len(format); i++ {
		if format[i] != '%' || i+1 >= len(format) {
			b.WriteByte(format[i])
			continue
		}
		if format[i+1] == '%' {
			b.WriteByte('%')
			i++
			continue
		}
		j := i + 1
		for j < len(format) && strings.IndexByte("+-# 0123456789.", format[j]) >= 0 {
			j++
		}
		b.WriteString("{x}")
		i = j
	}
	return b.String()
}

func (p *httpSDKProgram) basePath(v ssa.Value) string {
	load, ok := v.(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return ""
	}
	fa, ok := load.X.(*ssa.FieldAddr)
	if !ok {
		return ""
	}
	return p.storedPath(fieldKey{types.TypeString(fa.X.Type(), nil), fa.Field})
}

func (p *httpSDKProgram) fieldBasePath(recv ssa.Value, field string) string {
	ptr, ok := recv.Type().Underlying().(*types.Pointer)
	if !ok {
		return ""
	}
	st, ok := ptr.Elem().Underlying().(*types.Struct)
	if !ok {
		return ""
	}
	for i := range st.NumFields() {
		if st.Field(i).Name() == field {
			return p.storedPath(fieldKey{types.TypeString(recv.Type(), nil), i})
		}
	}
	return ""
}

func (p *httpSDKProgram) storedPath(k fieldKey) string {
	found := ""
	for _, s := range p.fields[k] {
		text := httpConstText(s.Val)
		if e, ok := s.Val.(*ssa.Extract); ok && e.Index == 0 {
			if call, ok := e.Tuple.(*ssa.Call); ok {
				if f, args := callTarget(call.Common()); f != nil && f.FullName() == "net/url.Parse" && len(args) == 1 {
					text = httpConstText(args[0])
				}
			}
		}
		if text == "" {
			continue
		}
		u, err := url.Parse(text)
		if err != nil {
			continue
		}
		pathOf := u.Path
		if pathOf == "" {
			pathOf = "/"
		}
		if found != "" && found != pathOf {
			return ""
		}
		found = pathOf
	}
	return found
}

func (p *httpSDKProgram) schemaHTTP(v ssa.Value) (string, string, string, bool) {
	load, ok := v.(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return "", "", "", false
	}
	g, ok := load.X.(*ssa.Global)
	if !ok {
		return "", "", "", false
	}
	where := g.Pkg.Pkg.Name() + "." + g.Name()
	for _, s := range p.globals[g] {
		call, ok := s.Val.(*ssa.Call)
		if !ok {
			continue
		}
		f, args := callTarget(call.Common())
		if f == nil || packagePath(f) != "github.com/aws/smithy-go" || f.Name() != "NewSchema" || len(args) == 0 {
			continue
		}
		where += " (" + p.at(s.Pos()) + ")"
		slice, ok := args[len(args)-1].(*ssa.Slice)
		if !ok {
			return "", "", where, false
		}
		array, ok := slice.X.(*ssa.Alloc)
		if !ok {
			return "", "", where, false
		}
		for _, ref := range *array.Referrers() {
			ia, ok := ref.(*ssa.IndexAddr)
			if !ok {
				continue
			}
			for _, use := range *ia.Referrers() {
				st, ok := use.(*ssa.Store)
				if !ok {
					continue
				}
				mi, ok := st.Val.(*ssa.MakeInterface)
				if !ok {
					continue
				}
				trait, ok := mi.X.(*ssa.Alloc)
				if !ok || !httpIsNamed(trait.Type(), "github.com/aws/smithy-go/traits.HTTP") {
					continue
				}
				fields := httpAllocStores(trait)
				var method, uri string
				for _, s := range fields["github.com/aws/smithy-go/traits.HTTP.Method"] {
					method = httpConstText(s.Val)
				}
				for _, s := range fields["github.com/aws/smithy-go/traits.HTTP.URI"] {
					uri = httpConstText(s.Val)
				}
				if method != "" && uri != "" {
					return method, uri, where, true
				}
			}
		}
		return "", "", where, false
	}
	return "", "", where, false
}

func (p *httpSDKProgram) wireOf(op *types.Func, service string) httpSDKWireOf {
	if p.err != nil {
		return httpSDKWireOf{open: "the SDK's source could not be loaded to read the request it sends: " + p.err.Error()}
	}
	ww := &httpSDKWalk{p: p, seen: map[*ssa.Function]bool{}, guessed: map[*ssa.Function]bool{}, from: map[*ssa.Function]*ssa.Function{}}
	if fn := p.function(op); fn != nil {
		ww.walk(fn, 0)
	} else if iface, name, ok := p.interfaceMethod(op); ok {
		impls, decided := p.implementations(iface, name)
		ww.guess = !decided && len(impls) > 1
		for _, impl := range impls {
			ww.walk(impl, 1)
		}
		ww.guess = false
	} else {
		return httpSDKWireOf{open: "the SDK's source holds no function for " + op.FullName()}
	}
	ww.run()
	byKey := map[string]httpSDKWire{}
	var keys []string
	for _, x := range ww.wires {
		if _, ok := byKey[x.key()]; !ok {
			keys = append(keys, x.key())
			byKey[x.key()] = x
		}
	}
	slices.Sort(keys)
	var texts []string
	for _, k := range keys {
		texts = append(texts, httpSDKWireText(byKey[k]))
	}
	switch {
	case len(keys) == 0 && len(ww.wasm) > 0:
		wasm := slices.Compact(slices.Sorted(slices.Values(ww.wasm)))
		reason := fmt.Sprintf("the %s SDK runs %s in an embedded WebAssembly core (%s); no HTTP request is visible in Go code, so this is not drawn as an HTTP call", service, op.Name(), strings.Join(wasm, "; "))
		return httpSDKWireOf{open: reason, held: reason}
	case len(keys) == 0:
		why := "the SDK code followed from " + op.FullName() + " builds no request whose method and path it fixes"
		if len(ww.notes) > 0 {
			why += ": " + strings.Join(slices.Compact(slices.Sorted(slices.Values(ww.notes))), "; ")
		}
		return httpSDKWireOf{open: why}
	case len(keys) > 1:
		return httpSDKWireOf{open: "the SDK sends one of several requests, chosen at run time: " + strings.Join(texts, "; ")}
	}
	x := byKey[keys[0]]
	how := "; the SDK builds the request " + texts[0]
	if ww.guessedPath(x.fn) {
		how += " (an interface call on the way is one whose implementations no constructor the code calls decides)"
	}
	switch {
	case x.method == "" || x.path == "":
		return httpSDKWireOf{open: "the SDK builds the request " + texts[0] + ", whose method or path it does not fix"}
	case x.runtime != "":
		if place := p.pathStyle[httpFuncPackage(x.fn)]; place != "" {
			name := x.method + " " + httpPathStyle(x.path)
			return httpSDKWireOf{name: name, pattern: true, method: x.method, template: httpAWSTemplate("/{Bucket}", x), how: how + "; " + x.runtime + ", and the code sets UsePathStyle at " + place +
				", so the endpoint puts the bucket first in that path (/{Bucket}, after the endpoint's own path)"}
		}
		return httpSDKWireOf{open: "the SDK builds the request " + texts[0] + "; " + x.runtime}
	}
	name := x.method + " " + x.path
	out := httpSDKWireOf{name: name, pattern: strings.Contains(name, "{x}"), how: how}
	if x.aws {
		out.method, out.template = x.method, httpAWSTemplate("", x)
	}
	return out
}

func (ww *httpSDKWalk) guessedPath(fn *ssa.Function) bool {
	for seen := map[*ssa.Function]bool{}; fn != nil && !seen[fn]; fn = ww.from[fn] {
		seen[fn] = true
		if ww.guessed[fn] {
			return true
		}
	}
	return false
}

func httpSDKWireText(x httpSDKWire) string {
	method, p := x.method, x.template
	if method == "" {
		method = "(a method set at run time)"
	}
	if p == "" {
		p = "(a path set at run time)"
	}
	text := method + " " + p
	if x.grpc {
		text = "gRPC " + text
	}
	if x.header != "" {
		text += " with header " + x.header
	}
	return text + " at " + x.at
}

func httpFuncPackage(fn *ssa.Function) string {
	if fn == nil || fn.Pkg == nil {
		return ""
	}
	return fn.Pkg.Pkg.Path()
}

func httpPathStyle(p string) string {
	if rest := strings.TrimPrefix(p, "/"); rest != "" {
		return "/{x}/" + rest
	}
	return "/{x}"
}

func (p *httpSDKProgram) schemaName(v ssa.Value) string {
	for range 3 {
		load, ok := v.(*ssa.UnOp)
		if !ok || load.Op != token.MUL {
			return ""
		}
		g, ok := load.X.(*ssa.Global)
		if !ok {
			return ""
		}
		var next ssa.Value
		for _, s := range p.globals[g] {
			call, ok := s.Val.(*ssa.Call)
			if !ok {
				continue
			}
			f, args := callTarget(call.Common())
			if f == nil || packagePath(f) != "github.com/aws/smithy-go" || len(args) == 0 {
				continue
			}
			switch f.Name() {
			case "NewServiceSchema":
				next = args[0]
			case "NewSchema":
				id, ok := args[0].(*ssa.UnOp)
				if !ok {
					return ""
				}
				alloc, ok := id.X.(*ssa.Alloc)
				if !ok {
					return ""
				}
				for _, st := range httpAllocStores(alloc)["github.com/aws/smithy-go.ShapeID.Name"] {
					return httpConstText(st.Val)
				}
				return ""
			}
		}
		if next == nil {
			return ""
		}
		v = next
	}
	return ""
}

func (w *world) httpUsePathStyle(f *types.Func, args []ssa.Value) (string, bool) {
	sig := f.Type().(*types.Signature)
	if !sig.Variadic() || sig.Params().Len() == 0 {
		return "", false
	}
	last, ok := sig.Params().At(sig.Params().Len() - 1).Type().(*types.Slice)
	if !ok {
		return "", false
	}
	option, ok := last.Elem().Underlying().(*types.Signature)
	if !ok || option.Params().Len() != 1 {
		return "", false
	}
	named := httpNamedOf(option.Params().At(0).Type())
	if named == nil || named.Obj().Pkg() != f.Pkg() || named.Obj().Name() != "Options" {
		return "", false
	}
	field := f.Pkg().Path() + ".Options.UsePathStyle"
	for _, v := range httpArgValues(args) {
		fn := function(v)
		if fn == nil {
			continue
		}
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				st, ok := ins.(*ssa.Store)
				if !ok {
					continue
				}
				fa, ok := st.Addr.(*ssa.FieldAddr)
				if !ok || httpFieldName(fa) != field {
					continue
				}
				if k, ok := st.Val.(*ssa.Const); ok && k.Value != nil && k.Value.Kind() == constant.Bool && constant.BoolVal(k.Value) {
					return httpPlace(w, st.Pos()), true
				}
			}
		}
	}
	return "", true
}

func httpAWSTemplate(prefix string, x httpSDKWire) string {
	p, _, _ := strings.Cut(x.template, "?")
	if prefix == "" {
		return p
	}
	if rest := strings.TrimPrefix(p, "/"); rest != "" {
		return prefix + "/" + rest
	}
	return prefix
}

func (w *world) httpAWSFill(call ssa.CallInstruction, template string) (string, string) {
	_, args := callTarget(call.Common())
	var stores map[string][]*ssa.Store
	for _, a := range args {
		if alloc, ok := a.(*ssa.Alloc); ok && strings.HasSuffix(namedType(alloc.Type()), "Input") {
			stores = httpAllocStores(alloc)
		}
	}
	var b strings.Builder
	var notes []string
	rest := template
	for {
		i := strings.IndexByte(rest, '{')
		j := strings.IndexByte(rest, '}')
		if i < 0 || j < i {
			b.WriteString(rest)
			break
		}
		b.WriteString(rest[:i])
		member := strings.Trim(rest[i+1:j], "+")
		piece := "{x}"
		for key, set := range stores {
			if len(set) != 1 || !strings.EqualFold(key[strings.LastIndexByte(key, '.')+1:], member) {
				continue
			}
			if text := w.httpAWSMemberText(set[0]); text != "" {
				piece = text
				notes = append(notes, fmt.Sprintf("the call sets %s to %s at %s", member, text, httpPlace(w, set[0].Pos())))
			}
		}
		b.WriteString(piece)
		rest = rest[j+1:]
	}
	if len(notes) == 0 {
		return "", ""
	}
	return b.String(), "; the SDK fills its path template " + template + " from the input: " + strings.Join(notes, "; ")
}

func (w *world) httpAWSMemberText(store *ssa.Store) string {
	v := store.Val
	if c, ok := v.(*ssa.Call); ok {
		if f, args := callTarget(c.Common()); f != nil && packagePath(f) == "github.com/aws/aws-sdk-go-v2/aws" && f.Name() == "String" && len(args) == 1 {
			v = args[0]
		}
	}
	var b strings.Builder
	text := false
	for _, p := range w.urlEval(store.Parent()).parts(v, nil, 0) {
		if p.hole {
			b.WriteString("{x}")
			continue
		}
		b.WriteString(p.text)
		text = text || p.text != ""
	}
	if !text {
		return ""
	}
	return b.String()
}

func (w *world) httpHandleSends(call ssa.CallInstruction, op *types.Func) ([]end, string) {
	value, ok := call.(*ssa.Call)
	if !ok {
		return nil, ""
	}
	results := op.Type().(*types.Signature).Results()
	if results.Len() == 0 {
		return nil, ""
	}
	named := httpNamedOf(results.At(0).Type())
	if named == nil {
		return nil, ""
	}
	methods := types.NewMethodSet(types.NewPointer(named))
	has := func(name string) bool { return methods.Lookup(named.Obj().Pkg(), name) != nil }
	var sending []string
	switch {
	case has("Next"):
		sending = []string{"Next"}
	case has("Write") && has("Close"):
		sending = []string{"Write", "Close"}
	default:
		return nil, ""
	}
	var handle ssa.Value = value
	if results.Len() > 1 {
		handle = nil
		for _, ref := range *value.Referrers() {
			if e, ok := ref.(*ssa.Extract); ok && e.Index == 0 {
				handle = e
			}
		}
		if handle == nil {
			return nil, ""
		}
	}
	var ends []end
	var places []string
	for _, use := range httpMethodCalls(handle, sending) {
		pos := use.call.Common().Pos()
		if at, ok := w.functionSite(pos, use.call.Parent().String(), use.call.Parent()); ok {
			ends = append(ends, at)
			places = append(places, use.what+" at "+httpPlace(w, pos))
		}
	}
	if len(ends) == 0 {
		return nil, ""
	}
	return ends, fmt.Sprintf("; %s only builds the %s at %s, which sends at %s", op.Name(), named.Obj().Name(), httpPlace(w, call.Pos()), strings.Join(places, ", "))
}

type httpHandleUse struct {
	call ssa.CallInstruction
	what string
}

func httpMethodCalls(v ssa.Value, names []string) []httpHandleUse {
	var out []httpHandleUse
	seen := map[ssa.Value]bool{}
	queue := []ssa.Value{v}
	for len(queue) > 0 {
		x := queue[0]
		queue = queue[1:]
		if seen[x] || x.Referrers() == nil {
			continue
		}
		seen[x] = true
		for _, ref := range *x.Referrers() {
			switch r := ref.(type) {
			case ssa.CallInstruction:
				common := r.Common()
				if common.IsInvoke() {
					if common.Value == x && slices.Contains(names, common.Method.Name()) {
						out = append(out, httpHandleUse{r, common.Method.Name()})
					}
					continue
				}
				callee := common.StaticCallee()
				if callee != nil && callee.Signature.Recv() != nil && slices.Contains(names, callee.Name()) && len(common.Args) > 0 && common.Args[0] == x {
					out = append(out, httpHandleUse{r, callee.Name()})
					continue
				}
				if _, ok := x.Type().Underlying().(*types.Interface); !ok || !slices.Contains(common.Args, x) {
					continue
				}
				var runs []string
				for _, name := range names {
					if m, _, _ := types.LookupFieldOrMethod(x.Type(), false, nil, name); m != nil {
						runs = append(runs, name)
					}
				}
				through := "a call"
				if f, _ := callTarget(common); f != nil {
					through = f.FullName()
				}
				if len(runs) > 0 {
					out = append(out, httpHandleUse{r, strings.Join(runs, " and ") + " through " + through})
				}
			case *ssa.MakeInterface:
				queue = append(queue, r)
			case *ssa.Store:
				alloc, ok := r.Addr.(*ssa.Alloc)
				if !ok || r.Val != x {
					continue
				}
				for _, use := range *alloc.Referrers() {
					switch u := use.(type) {
					case *ssa.UnOp:
						if u.Op == token.MUL {
							queue = append(queue, u)
						}
					case *ssa.MakeClosure:
						fn, ok := u.Fn.(*ssa.Function)
						if !ok {
							continue
						}
						for i, b := range u.Bindings {
							if b != alloc || i >= len(fn.FreeVars) || fn.FreeVars[i].Referrers() == nil {
								continue
							}
							for _, load := range *fn.FreeVars[i].Referrers() {
								if l, ok := load.(*ssa.UnOp); ok && l.Op == token.MUL {
									queue = append(queue, l)
								}
							}
						}
					}
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b httpHandleUse) int { return cmp.Compare(a.call.Common().Pos(), b.call.Common().Pos()) })
	return out
}
