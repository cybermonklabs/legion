// Command identifier-read-census writes testdata/identifier-refusals/mixed-build-reads.json, the
// reads of B's code that mixed-build's prior-state check holds its two databases to
// (famMiscReadCensus). Run it at the root of packages/envoy in a checkout of the tested main:
//
//	go run ./cmd/dispatch/testdata/identifier-read-census -out <file> [-review <file>]
//
// It loads the module's internal packages from source, dependencies by their declarations alone,
// builds SSA and walks from each route's handler, and from the route layers every handler runs in:
// static calls, functions referenced as values, and calls on interfaces the module declares, to every
// module type that implements them, never entering another route's handler. Each string expression
// of a reached function whose text reads as SQL is rendered from its source, every part it cannot
// read as a parameter, and parsed with Postgres's parser. Each table the statement reads (FROM,
// JOIN, the rows an UPDATE or DELETE changes, the conflict an INSERT meets) is a site: keyed by the
// columns, or JSON members, the top-level AND chain of its WHERE or join condition sets equal to a
// parameter or to another table's column, with the constants it sets others to; matched by those
// constants alone; for an ON CONFLICT with no target, a conflict site naming each inserted value,
// which the harness meets on every unique index the catalog names; and otherwise a whole-table
// read. A statement that does not parse names each table it mentions as a whole-table read it
// could not classify. A route's sites are its handler's and the layers'.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	pgquery "github.com/wasilibs/go-pgquery"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"google.golang.org/protobuf/encoding/protojson"
)

const modulePath = "github.com/sjawhar/envoy"

var (
	sqlVerb      = regexp.MustCompile(`(?i)\b(select|insert|update|delete)\b`)
	sqlClause    = regexp.MustCompile(`(?i)\b(from|into|set|join)\b`)
	verbRE       = regexp.MustCompile(`%[-+# 0-9.*]*[a-zA-Z%]`)
	placeholder  = regexp.MustCompile(`⟨[^⟩]*⟩`)
	mentionedRE  = regexp.MustCompile(`(?i)\b(?:from|join|update|into)\s+(?:only\s+)?(?:public\.)?([a-z_][a-z0-9_]*)`)
	migrationsAt = filepath.Join("internal", "dispatch", "store", "migrations")
)

// site is one table one statement reads: its rule, keyed (by Keys, with Match), matched (by Match),
// conflict (by Inserted) or a whole-table read.
type site struct {
	Table    string                   `json:"table"`
	Pos      string                   `json:"pos"`
	Rule     string                   `json:"rule"`
	Keys     []string                 `json:"keys,omitempty"`
	Match    map[string][]string      `json:"match,omitempty"`
	Inserted map[string]insertedValue `json:"inserted,omitempty"`
}

// insertedValue is what an INSERT puts into one column: a bound value (a parameter or another
// table's column), constants, or a value of any other kind.
type insertedValue struct {
	Bound   bool     `json:"bound,omitempty"`
	Const   []string `json:"const,omitempty"`
	Unknown bool     `json:"unknown,omitempty"`
}

type census struct {
	BaseCommit string           `json:"base_commit"`
	Sites      []site           `json:"sites"`
	Routes     map[string][]int `json:"routes"`
}

type review struct {
	site
	SQL string `json:"sql"`
}

type route struct {
	method, pattern, versions string
	roots                     []*ssa.Function
}

type statement struct {
	pos  string
	text string
}

func main() {
	out := flag.String("out", "", "the census file to write")
	reviewOut := flag.String("review", "", "a JSON-lines file of every site with its statement, for review")
	flag.Parse()
	if *out == "" {
		fail(errors.New("-out is required"))
	}
	head, err := exec.Command("git", "rev-parse", "HEAD").Output()
	fail(err)
	moduleDir, err := filepath.Abs(".")
	fail(err)
	columns, err := schemaColumns(filepath.Join(moduleDir, migrationsAt))
	fail(err)

	fset := token.NewFileSet()
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports |
			packages.NeedDeps | packages.NeedTypes | packages.NeedTypesSizes | packages.NeedSyntax | packages.NeedTypesInfo,
		Fset: fset,
		ParseFile: func(fset *token.FileSet, filename string, src []byte) (*ast.File, error) {
			f, err := parser.ParseFile(fset, filename, src, parser.ParseComments|parser.SkipObjectResolution)
			if err != nil || strings.HasPrefix(filename, moduleDir+string(filepath.Separator)) {
				return f, err
			}
			for _, decl := range f.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok {
					fn.Body = nil
				}
			}
			return f, nil
		},
	}
	pkgs, err := packages.Load(cfg, "./internal/...")
	fail(err)
	// Dependencies keep their declarations alone, so ssautil would count every module package
	// ill-typed through them and build none: each module package is built from its own syntax, and
	// every other package from its types.
	prog := ssa.NewProgram(fset, ssa.InstantiateGenerics)
	infos := map[*types.Package]*types.Info{}
	var modulePkgs []*packages.Package
	var apiPkg *packages.Package
	packages.Visit(pkgs, nil, func(p *packages.Package) {
		if p.Types == nil {
			return
		}
		if strings.HasPrefix(p.PkgPath, modulePath) && p.TypesInfo != nil {
			for _, e := range p.Errors {
				fmt.Fprintf(os.Stderr, "load %s: %v\n", p.PkgPath, e)
			}
			prog.CreatePackage(p.Types, p.Syntax, p.TypesInfo, true)
			infos[p.Types] = p.TypesInfo
			modulePkgs = append(modulePkgs, p)
			if p.PkgPath == modulePath+"/internal/dispatch/api" {
				apiPkg = p
			}
			return
		}
		prog.CreatePackage(p.Types, nil, nil, true)
	})
	prog.Build()
	if apiPkg == nil {
		fail(errors.New("package internal/dispatch/api not loaded"))
	}
	moduleTypes := collectModuleTypes(prog)
	globals := renderGlobals(modulePkgs)
	routes := collectRoutes(prog, apiPkg)
	handlers := map[*ssa.Function]bool{}
	for _, r := range routes {
		for _, f := range r.roots {
			handlers[f] = true
		}
	}
	rel := func(pos token.Pos) string {
		p := prog.Fset.Position(pos)
		name, err := filepath.Rel(moduleDir, p.Filename)
		if err != nil {
			name = p.Filename
		}
		return name + ":" + strconv.Itoa(p.Line)
	}
	statementsFrom := func(roots []*ssa.Function) []statement {
		seen := map[*ssa.Function]bool{}
		var order []*ssa.Function
		for _, r := range roots {
			if !seen[r] {
				seen[r] = true
				order = append(order, r)
			}
		}
		for i := 0; i < len(order); i++ {
			for _, next := range successors(prog, order[i], moduleTypes) {
				if seen[next] || handlers[next] && !slices.Contains(roots, next) || !walkable(next) {
					continue
				}
				seen[next] = true
				order = append(order, next)
			}
		}
		var stmts []statement
		done := map[statement]bool{}
		for _, fn := range order {
			for _, s := range renderedStatements(fn, infos, globals, rel) {
				if !done[s] {
					done[s] = true
					stmts = append(stmts, s)
				}
			}
		}
		return stmts
	}

	var layerRoots []*ssa.Function
	for _, name := range []string{"routeLayers", "routeHandler", "ServeHTTP"} {
		if f := serverMethod(prog, apiPkg, name); f != nil {
			layerRoots = append(layerRoots, f)
		}
	}
	layers := statementsFrom(layerRoots)

	c := census{BaseCommit: strings.TrimSpace(string(head)), Routes: map[string][]int{}}
	index := map[string]int{}
	id := siteID
	classified := map[statement][]site{}
	var reviews []review
	siteIDs := func(stmts []statement) []int {
		var ids []int
		for _, s := range stmts {
			sites, ok := classified[s]
			if !ok {
				sites = classify(s, columns)
				classified[s] = sites
				for _, st := range sites {
					if _, held := index[id(st)]; !held {
						index[id(st)] = len(c.Sites)
						c.Sites = append(c.Sites, st)
						reviews = append(reviews, review{st, s.text})
					}
				}
			}
			for _, st := range sites {
				ids = append(ids, index[id(st)])
			}
		}
		return ids
	}
	layerIDs := siteIDs(layers)
	for _, r := range routes {
		ids := append(siteIDs(statementsFrom(r.roots)), layerIDs...)
		slices.Sort(ids)
		ids = slices.Compact(ids)
		for _, p := range fullPatterns(r) {
			c.Routes[r.method+" "+p] = ids
		}
	}
	raw, err := json.MarshalIndent(c, "", " ")
	fail(err)
	fail(os.WriteFile(*out, append(raw, '\n'), 0o644))
	if *reviewOut != "" {
		f, err := os.Create(*reviewOut)
		fail(err)
		w := bufio.NewWriter(f)
		enc := json.NewEncoder(w)
		for _, r := range reviews {
			fail(enc.Encode(r))
		}
		fail(w.Flush())
		fail(f.Close())
	}
	fmt.Fprintf(os.Stderr, "routes %d, sites %d, base %s\n", len(c.Routes), len(c.Sites), c.BaseCommit)
}

func fullPatterns(r route) []string {
	switch {
	case strings.HasPrefix(r.pattern, "/api/"):
		return []string{r.pattern}
	case r.versions == "onlyV2":
		return []string{"/api/v2" + r.pattern}
	}
	return []string{"/api/v1" + r.pattern, "/api/v2" + r.pattern}
}

func walkable(fn *ssa.Function) bool {
	if fn.Synthetic != "" {
		return true
	}
	p := fn.Pkg
	if p == nil && fn.Origin() != nil {
		p = fn.Origin().Pkg
	}
	return p != nil && strings.HasPrefix(p.Pkg.Path(), modulePath)
}

func successors(prog *ssa.Program, fn *ssa.Function, moduleTypes []types.Type) []*ssa.Function {
	var next []*ssa.Function
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			if call, ok := instr.(ssa.CallInstruction); ok {
				c := call.Common()
				if callee := c.StaticCallee(); callee != nil {
					next = append(next, callee)
				} else if c.IsInvoke() {
					next = append(next, implementations(prog, c, moduleTypes)...)
				}
			}
			for _, op := range instr.Operands(nil) {
				if op == nil || *op == nil {
					continue
				}
				if f, ok := (*op).(*ssa.Function); ok {
					next = append(next, f)
				}
			}
		}
	}
	return append(next, fn.AnonFuncs...)
}

func implementations(prog *ssa.Program, c *ssa.CallCommon, moduleTypes []types.Type) []*ssa.Function {
	named, ok := types.Unalias(c.Value.Type()).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || !strings.HasPrefix(named.Obj().Pkg().Path(), modulePath) {
		return nil
	}
	iface, ok := named.Underlying().(*types.Interface)
	if !ok {
		return nil
	}
	var out []*ssa.Function
	for _, t := range moduleTypes {
		if !types.Implements(t, iface) {
			continue
		}
		if sel := prog.MethodSets.MethodSet(t).Lookup(c.Method.Pkg(), c.Method.Name()); sel != nil {
			if f := prog.MethodValue(sel); f != nil {
				out = append(out, f)
			}
		}
	}
	return out
}

func collectModuleTypes(prog *ssa.Program) []types.Type {
	var out []types.Type
	for _, p := range prog.AllPackages() {
		if !strings.HasPrefix(p.Pkg.Path(), modulePath) {
			continue
		}
		for _, m := range p.Members {
			t, ok := m.(*ssa.Type)
			if !ok {
				continue
			}
			named, ok := t.Type().(*types.Named)
			if !ok || named.TypeParams().Len() > 0 {
				continue
			}
			if _, isIface := named.Underlying().(*types.Interface); isIface {
				continue
			}
			out = append(out, named, types.NewPointer(named))
		}
	}
	return out
}

func serverMethod(prog *ssa.Program, apiPkg *packages.Package, name string) *ssa.Function {
	obj := apiPkg.Types.Scope().Lookup("server")
	if obj == nil {
		return nil
	}
	if sel := prog.MethodSets.MethodSet(types.NewPointer(obj.Type())).Lookup(apiPkg.Types, name); sel != nil {
		return prog.MethodValue(sel)
	}
	return nil
}

func collectRoutes(prog *ssa.Program, apiPkg *packages.Package) []route {
	var out []route
	info := apiPkg.TypesInfo
	for i, f := range apiPkg.Syntax {
		if !strings.HasPrefix(filepath.Base(apiPkg.CompiledGoFiles[i]), "route_") {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			named, ok := types.Unalias(info.TypeOf(lit)).(*types.Named)
			if !ok || named.Obj().Name() != "routeDecl" && named.Obj().Name() != "routeRow" {
				return true
			}
			var r route
			for _, elt := range lit.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, ok := kv.Key.(*ast.Ident)
				if !ok {
					continue
				}
				switch key.Name {
				case "Method":
					r.method = constString(info, kv.Value)
				case "Pattern":
					r.pattern = constString(info, kv.Value)
				case "Versions":
					if id, ok := kv.Value.(*ast.Ident); ok {
						r.versions = id.Name
					}
				case "Handler":
					r.roots = handlerRoots(prog, info, kv.Value)
				}
			}
			if r.method != "" && r.pattern != "" && len(r.roots) > 0 {
				out = append(out, r)
			}
			return true
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].method+out[i].pattern < out[j].method+out[j].pattern })
	return out
}

func constString(info *types.Info, e ast.Expr) string {
	if tv, ok := info.Types[e]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
		return constant.StringVal(tv.Value)
	}
	return ""
}

func handlerRoots(prog *ssa.Program, info *types.Info, e ast.Expr) []*ssa.Function {
	var obj types.Object
	switch v := e.(type) {
	case *ast.ParenExpr:
		return handlerRoots(prog, info, v.X)
	case *ast.CallExpr:
		return handlerRoots(prog, info, v.Fun)
	case *ast.SelectorExpr:
		if sel, ok := info.Selections[v]; ok {
			obj = sel.Obj()
		} else {
			obj = info.Uses[v.Sel]
		}
	case *ast.Ident:
		obj = info.Uses[v]
	}
	if fn, ok := obj.(*types.Func); ok {
		if f := prog.FuncValue(fn); f != nil {
			return []*ssa.Function{f}
		}
	}
	return nil
}

func renderGlobals(pkgs []*packages.Package) map[types.Object]string {
	out := map[types.Object]string{}
	for _, p := range pkgs {
		for _, f := range p.Syntax {
			for _, decl := range f.Decls {
				gen, ok := decl.(*ast.GenDecl)
				if !ok || gen.Tok != token.VAR && gen.Tok != token.CONST {
					continue
				}
				for _, spec := range gen.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, name := range vs.Names {
						if obj := p.TypesInfo.Defs[name]; obj != nil && i < len(vs.Values) && isString(obj.Type()) {
							out[obj] = render(p.TypesInfo, vs.Values[i], out)
						}
					}
				}
			}
		}
	}
	return out
}

func looksSQL(s string) bool {
	return len(s) >= 12 && sqlVerb.MatchString(s) && sqlClause.MatchString(s)
}

func isString(t types.Type) bool {
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsString != 0
}

// render is the text of a string expression: constants, concatenations, fmt.Sprintf and
// strings.Join of a literal list read through, a module global as renderGlobals rendered it, and
// every other part as ⟨its source⟩.
func render(info *types.Info, e ast.Expr, globals map[types.Object]string) string {
	if tv, ok := info.Types[e]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
		return constant.StringVal(tv.Value)
	}
	switch v := e.(type) {
	case *ast.ParenExpr:
		return render(info, v.X, globals)
	case *ast.BinaryExpr:
		if v.Op == token.ADD {
			return render(info, v.X, globals) + render(info, v.Y, globals)
		}
	case *ast.Ident:
		if s, ok := globals[info.Uses[v]]; ok {
			return s
		}
	case *ast.SelectorExpr:
		if s, ok := globals[info.Uses[v.Sel]]; ok {
			return s
		}
	case *ast.CallExpr:
		var callee *types.Func
		switch fun := v.Fun.(type) {
		case *ast.SelectorExpr:
			callee, _ = info.Uses[fun.Sel].(*types.Func)
		case *ast.Ident:
			callee, _ = info.Uses[fun].(*types.Func)
		}
		if callee != nil && callee.Pkg() != nil {
			switch callee.Pkg().Path() + "." + callee.Name() {
			case "fmt.Sprintf":
				if len(v.Args) > 0 {
					format, args, i := render(info, v.Args[0], globals), v.Args[1:], 0
					return verbRE.ReplaceAllStringFunc(format, func(m string) string {
						if m == "%%" {
							return "%"
						}
						if i < len(args) {
							i++
							return render(info, args[i-1], globals)
						}
						return m
					})
				}
			case "strings.Join":
				if lit, ok := v.Args[0].(*ast.CompositeLit); ok && len(v.Args) == 2 {
					parts := make([]string, len(lit.Elts))
					for i, elt := range lit.Elts {
						parts[i] = render(info, elt, globals)
					}
					return strings.Join(parts, render(info, v.Args[1], globals))
				}
			}
		}
	}
	return "⟨" + types.ExprString(e) + "⟩"
}

// renderedStatements is each outermost string expression of fn's own body whose text reads as
// SQL; fn's closures are functions of their own.
func renderedStatements(fn *ssa.Function, infos map[*types.Package]*types.Info, globals map[types.Object]string, rel func(token.Pos) string) []statement {
	src := fn
	if src.Syntax() == nil && fn.Origin() != nil {
		src = fn.Origin()
	}
	if src.Pkg == nil || infos[src.Pkg.Pkg] == nil {
		return nil
	}
	info := infos[src.Pkg.Pkg]
	var body *ast.BlockStmt
	switch s := src.Syntax().(type) {
	case *ast.FuncDecl:
		body = s.Body
	case *ast.FuncLit:
		body = s.Body
	}
	if body == nil {
		return nil
	}
	var out []statement
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		e, ok := n.(ast.Expr)
		if !ok {
			return true
		}
		if tv, ok := info.Types[e]; !ok || tv.Type == nil || !isString(tv.Type) {
			return true
		}
		if text := render(info, e, globals); looksSQL(text) {
			out = append(out, statement{rel(e.Pos()), text})
			return false
		}
		return true
	})
	return out
}

// tableRef is one table a statement reads, under one alias, and the columns or JSON members
// (column.member) its constraints set equal to a parameter or another table's column.
type tableRef struct {
	table    string
	keys     map[string]bool
	match    map[string][]string
	inserted map[string]insertedValue
}

type scope struct {
	aliases map[string]*tableRef
	refs    []*tableRef
	ctes    map[string]bool
	parent  *scope
}

func (s *scope) cte(name string) bool {
	for ; s != nil; s = s.parent {
		if s.ctes[name] {
			return true
		}
	}
	return false
}

// classifier holds the tables one statement reads (refs) and, by the address of each SELECT's
// parse node, the scope it reads in (scopes).
type classifier struct {
	columns map[string]map[string]bool
	refs    []*tableRef
	scopes  map[uintptr]*scope
}

// classify is the sites of statement s: each table it reads, keyed or whole, or, where its text
// does not parse even as the body of a SELECT, each table it mentions as unclassified.
func classify(s statement, columns map[string]map[string]bool) []site {
	n := 900
	text := placeholder.ReplaceAllStringFunc(s.text, func(string) string {
		n++
		return "$" + strconv.Itoa(n)
	})
	var tree any
	for _, candidate := range []string{text, "SELECT " + text, "SELECT 1 WHERE " + text} {
		if t, err := parseJSON(candidate); err == nil {
			tree = t
			break
		}
	}
	if tree == nil {
		var out []site
		seen := map[string]bool{}
		for _, m := range mentionedRE.FindAllStringSubmatch(strings.ToLower(s.text), -1) {
			if t := m[1]; columns[t] != nil && !seen[t] {
				seen[t] = true
				out = append(out, site{Table: t, Pos: s.pos, Rule: "whole-unclassified"})
			}
		}
		return out
	}
	c := &classifier{columns: columns}
	c.walk(tree, nil)
	var out []site
	seen := map[string]bool{}
	for _, ref := range c.refs {
		if c.columns[ref.table] == nil {
			continue
		}
		real := func(k string) bool {
			col, _, _ := strings.Cut(k, ".")
			return c.columns[ref.table][col]
		}
		var keys []string
		for k := range ref.keys {
			if real(k) {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		var match map[string][]string
		for k, consts := range ref.match {
			if real(k) {
				if match == nil {
					match = map[string][]string{}
				}
				match[k] = consts
			}
		}
		st := site{Table: ref.table, Pos: s.pos, Rule: "whole"}
		switch {
		case len(keys) > 0:
			st.Rule, st.Keys, st.Match = "keyed", keys, match
		case match != nil:
			st.Rule, st.Match = "matched", match
		case ref.inserted != nil && !slices.ContainsFunc(slices.Collect(maps.Keys(ref.inserted)), func(k string) bool { return !real(k) }):
			st.Rule, st.Inserted = "conflict", ref.inserted
		}
		id := siteID(st)
		if !seen[id] {
			seen[id] = true
			out = append(out, st)
		}
	}
	return out
}

func parseJSON(sql string) (tree any, err error) {
	defer func() {
		if r := recover(); r != nil {
			fail(fmt.Errorf("the parser panicked on %q: %v", sql, r))
		}
	}()
	parsed, err := pgquery.Parse(sql)
	if err != nil {
		return nil, err
	}
	raw, err := protojson.Marshal(parsed)
	if err != nil {
		return nil, err
	}
	err = json.Unmarshal(raw, &tree)
	return tree, err
}

func node(v any) (string, map[string]any, bool) {
	m, ok := v.(map[string]any)
	if !ok || len(m) != 1 {
		return "", nil, false
	}
	for k, body := range m {
		if b, ok := body.(map[string]any); ok {
			return k, b, true
		}
	}
	return "", nil, false
}

func list(v any) []any {
	l, _ := v.([]any)
	return l
}

func (c *classifier) walk(v any, sc *scope) {
	if kind, body, ok := node(v); ok {
		switch kind {
		case "SelectStmt":
			c.selectStmt(body, sc)
			return
		case "UpdateStmt", "DeleteStmt":
			inner := &scope{aliases: map[string]*tableRef{}, parent: sc}
			c.withClause(body, inner)
			c.from(body["relation"], inner)
			var quals []qual
			for _, f := range list(body["fromClause"]) {
				quals = append(quals, c.from(f, inner)...)
			}
			for _, f := range list(body["usingClause"]) {
				quals = append(quals, c.from(f, inner)...)
			}
			quals = append(quals, qual{expr: body["whereClause"]})
			for _, q := range quals {
				c.walk(q.expr, inner)
				c.filter(q.expr, inner, q.keyable)
			}
			for _, k := range []string{"targetList", "returningList"} {
				c.walk(body[k], inner)
			}
			return
		case "InsertStmt":
			c.insert(body, sc)
			return
		case "SubLink":
			c.selectOf(body["subselect"], sc)
			c.walk(body["testexpr"], sc)
			return
		}
		for _, x := range v.(map[string]any) {
			c.walk(x, sc)
		}
		return
	}
	switch tv := v.(type) {
	case map[string]any:
		for _, x := range tv {
			c.walk(x, sc)
		}
	case []any:
		for _, x := range tv {
			c.walk(x, sc)
		}
	}
}

// qual is a filter a statement applies, its WHERE or a join's condition, and keyable, the tables
// whose rows it filters (nil for every table of its own scope): an outer join's condition filters
// only the rows of its nullable side.
type qual struct {
	expr    any
	keyable map[*tableRef]bool
}

// filter keys the tables keyable allows, by default those sc itself reads, never an outer query's,
// by the equalities expr, a filter, requires: each conjunct of its top-level AND chain that sets a
// column equal to a parameter or another table's column (equality), or an IN subquery whose single
// column a bound value meets. An equality under OR, NOT, CASE or any other expression does not
// restrict which rows are read, so it keys nothing.
func (c *classifier) filter(expr any, sc *scope, keyable map[*tableRef]bool) {
	kind, body, ok := node(expr)
	if !ok {
		return
	}
	if keyable == nil {
		keyable = refSet(sc.refs)
	}
	switch kind {
	case "BoolExpr":
		if op, _ := body["boolop"].(string); op == "AND_EXPR" {
			for _, arg := range list(body["args"]) {
				c.filter(arg, sc, keyable)
			}
		}
	case "A_Expr":
		c.equality(body, sc, keyable)
	case "SubLink":
		if t, _ := body["subLinkType"].(string); t != "ANY_SUBLINK" {
			return
		}
		if inner := c.subselectScope(body["subselect"], sc); inner != nil {
			if target := c.singleTarget(body["subselect"], inner); target != nil && c.bound(body["testexpr"], sc, target) {
				target.ref.keys[target.key] = true
			}
		}
	}
}

// insert adds the sites of an INSERT: its source's, and the rows its ON CONFLICT can meet. With a
// conflict target, the target's columns key the read where the value inserted into each is bound
// (a parameter or another table's column), and a constant inserted into one matches that constant;
// with no target, the read is a conflict site that names the value inserted into each column, and
// the check meets it on every unique index the catalog names (famMiscReadSite). A value of any other
// kind leaves a whole-table read. A plain INSERT reads no row.
func (c *classifier) insert(body map[string]any, sc *scope) {
	inner := &scope{aliases: map[string]*tableRef{}, parent: sc}
	c.withClause(body, inner)
	source := c.selectOf(body["selectStmt"], inner)
	if conflict, ok := body["onConflictClause"].(map[string]any); ok {
		rel, _ := body["relation"].(map[string]any)
		if table, _ := rel["relname"].(string); table != "" {
			ref := &tableRef{table: table, keys: map[string]bool{}}
			values := c.insertedValues(body, source, ref)
			infer, inferred := conflict["infer"].(map[string]any)
			switch {
			case !inferred:
				ref.inserted = values
			case values != nil:
				c.conflictTarget(ref, infer, values)
			}
			c.refs = append(c.refs, ref)
			c.walk(conflict["whereClause"], inner)
			c.walk(conflict["targetList"], inner)
		}
	}
	c.walk(body["returningList"], inner)
}

// conflictTarget keys ref by the columns of infer, an ON CONFLICT target, each bound in values, and
// matches each a constant was inserted into; a target column with any other value, or an index
// expression, leaves ref a whole-table read.
func (c *classifier) conflictTarget(ref *tableRef, infer map[string]any, values map[string]insertedValue) {
	keys, match := map[string]bool{}, map[string][]string{}
	for _, e := range list(infer["indexElems"]) {
		_, elem, ok := node(e)
		name, _ := elem["name"].(string)
		v, held := values[name]
		switch {
		case !ok || name == "" || !held || v.Unknown || v.Bound && len(v.Const) > 0:
			return
		case v.Bound:
			keys[name] = true
		default:
			match[name] = v.Const
		}
	}
	ref.keys = keys
	if len(match) > 0 {
		ref.match = match
	}
}

// insertedValues is, by column, the values an INSERT (body) puts into it across its VALUES rows or
// its SELECT's targets: bound (a parameter or a column of a table its source, the scope of its
// SELECT, reads), constants, or unknown; nil where its columns or rows cannot be read.
func (c *classifier) insertedValues(body map[string]any, source *scope, ref *tableRef) map[string]insertedValue {
	at := map[string]int{}
	for i, col := range list(body["cols"]) {
		if _, target, ok := node(col); ok {
			if name, _ := target["name"].(string); name != "" {
				at[name] = i
			}
		}
	}
	_, sel, ok := node(body["selectStmt"])
	if !ok || source == nil || len(at) == 0 {
		return nil
	}
	var rows [][]any
	if values := list(sel["valuesLists"]); len(values) > 0 {
		for _, v := range values {
			_, l, ok := node(v)
			if !ok {
				return nil
			}
			rows = append(rows, list(l["items"]))
		}
	} else {
		var row []any
		for _, t := range list(sel["targetList"]) {
			_, rt, ok := node(t)
			if !ok {
				return nil
			}
			row = append(row, rt["val"])
		}
		rows = append(rows, row)
	}
	self := &colRef{ref: ref}
	out := make(map[string]insertedValue, len(at))
	for col, i := range at {
		var v insertedValue
		for _, row := range rows {
			if i >= len(row) {
				v.Unknown = true
			} else if k, ok := sqlConst(row[i]); ok {
				if !slices.Contains(v.Const, k) {
					v.Const = append(v.Const, k)
				}
			} else if c.bound(row[i], source, self) {
				v.Bound = true
			} else {
				v.Unknown = true
			}
		}
		out[col] = v
	}
	return out
}

// sqlConst is the text of v, a constant (A_Const, through any cast): a string as itself, a number
// as its digits and a boolean as true or false, as a row's JSON scalar reads; NULL is none.
func sqlConst(v any) (string, bool) {
	kind, body, ok := node(unwrap(v))
	if !ok || kind != "A_Const" {
		return "", false
	}
	if isNull, _ := body["isnull"].(bool); isNull {
		return "", false
	}
	for k, inner := range body {
		m, ok := inner.(map[string]any)
		if !ok {
			continue
		}
		switch k {
		case "sval":
			s, _ := m["sval"].(string)
			return s, true
		case "ival":
			n, _ := m["ival"].(float64)
			return strconv.FormatInt(int64(n), 10), true
		case "fval":
			s, _ := m["fval"].(string)
			return s, true
		case "boolval":
			b, _ := m["boolval"].(bool)
			return strconv.FormatBool(b), true
		}
	}
	return "", false
}

func (c *classifier) withClause(body map[string]any, sc *scope) {
	with, ok := body["withClause"].(map[string]any)
	if !ok {
		return
	}
	for _, cte := range list(with["ctes"]) {
		if _, b, ok := node(cte); ok {
			if name, _ := b["ctename"].(string); name != "" {
				if sc.ctes == nil {
					sc.ctes = map[string]bool{}
				}
				sc.ctes[name] = true
			}
			c.walk(b["ctequery"], sc)
		}
	}
}

func (c *classifier) selectOf(v any, sc *scope) *scope {
	if kind, body, ok := node(v); ok && kind == "SelectStmt" {
		return c.selectStmt(body, sc)
	}
	c.walk(v, sc)
	return nil
}

// subselectScope is the scope of v, a subquery selectStmt has walked already, so a filter can
// resolve the subquery's single column.
func (c *classifier) subselectScope(v any, sc *scope) *scope {
	kind, body, ok := node(v)
	if !ok || kind != "SelectStmt" {
		return nil
	}
	return c.scopes[reflect.ValueOf(body).Pointer()]
}

func (c *classifier) selectStmt(body map[string]any, sc *scope) *scope {
	inner := &scope{aliases: map[string]*tableRef{}, parent: sc}
	if c.scopes == nil {
		c.scopes = map[uintptr]*scope{}
	}
	c.scopes[reflect.ValueOf(body).Pointer()] = inner
	c.withClause(body, inner)
	if _, ok := body["larg"]; ok {
		c.walk(body["larg"], inner)
		c.walk(body["rarg"], inner)
	}
	var quals []qual
	for _, f := range list(body["fromClause"]) {
		quals = append(quals, c.from(f, inner)...)
	}
	quals = append(quals, qual{expr: body["whereClause"]})
	for _, q := range quals {
		c.walk(q.expr, inner)
		c.filter(q.expr, inner, q.keyable)
	}
	for _, k := range []string{"targetList", "groupClause", "havingClause", "sortClause", "valuesLists", "distinctClause"} {
		c.walk(body[k], inner)
	}
	return inner
}

// from adds a from-list item to sc and answers the join conditions it holds, which are applied
// once every item is in scope, each with the tables its join lets it filter.
func (c *classifier) from(v any, sc *scope) []qual {
	kind, body, ok := node(v)
	if !ok {
		if m, isMap := v.(map[string]any); isMap && m["relname"] != nil {
			kind, body, ok = "RangeVar", m, true
		}
	}
	if !ok {
		return nil
	}
	switch kind {
	case "RangeVar":
		table, _ := body["relname"].(string)
		alias := table
		if a, ok := body["alias"].(map[string]any); ok {
			if name, _ := a["aliasname"].(string); name != "" {
				alias = name
			}
		}
		if sc.cte(table) {
			sc.aliases[alias] = nil
			return nil
		}
		ref := &tableRef{table: table, keys: map[string]bool{}}
		sc.aliases[alias] = ref
		sc.refs = append(sc.refs, ref)
		c.refs = append(c.refs, ref)
	case "JoinExpr":
		before := len(sc.refs)
		quals := c.from(body["larg"], sc)
		middle := len(sc.refs)
		quals = append(quals, c.from(body["rarg"], sc)...)
		var keyable map[*tableRef]bool
		switch body["jointype"] {
		case "JOIN_LEFT":
			keyable = refSet(sc.refs[middle:])
		case "JOIN_RIGHT":
			keyable = refSet(sc.refs[before:middle])
		case "JOIN_FULL":
			keyable = map[*tableRef]bool{}
		}
		return append(quals, qual{expr: body["quals"], keyable: keyable})
	case "RangeSubselect":
		c.walk(body["subquery"], sc)
		if a, ok := body["alias"].(map[string]any); ok {
			if name, _ := a["aliasname"].(string); name != "" {
				sc.aliases[name] = nil
			}
		}
	default:
		c.walk(v, sc)
	}
	return nil
}

func refSet(refs []*tableRef) map[*tableRef]bool {
	out := make(map[*tableRef]bool, len(refs))
	for _, r := range refs {
		out[r] = true
	}
	return out
}

// colRef is a column, or a member of a JSON column, of a table one scope reads.
type colRef struct {
	ref *tableRef
	key string
}

func unwrap(v any) any {
	for {
		kind, body, ok := node(v)
		if !ok || kind != "TypeCast" {
			return v
		}
		v = body["arg"]
	}
}

// svals is the text of each String node of fields, and * for any other node.
func svals(fields []any) []string {
	var out []string
	for _, f := range fields {
		if _, b, ok := node(f); ok {
			if s, ok := b["sval"].(string); ok {
				out = append(out, s)
				continue
			}
		}
		out = append(out, "*")
	}
	return out
}

// column resolves v, a ColumnRef or a JSON member of one, to the tables in scope it can name.
func (c *classifier) column(v any, sc *scope) []colRef {
	v = unwrap(v)
	kind, body, ok := node(v)
	if !ok {
		return nil
	}
	member := ""
	if kind == "A_Expr" {
		op := svals(list(body["name"]))
		if len(op) != 1 || op[0] != "->>" && op[0] != "->" {
			return nil
		}
		if _, k, ok := node(unwrap(body["rexpr"])); ok {
			if sv, ok := k["sval"].(map[string]any); ok {
				member, _ = sv["sval"].(string)
			}
		}
		if member == "" {
			return nil
		}
		kind, body, ok = node(unwrap(body["lexpr"]))
		if !ok {
			return nil
		}
	}
	if kind != "ColumnRef" {
		return nil
	}
	fields := svals(list(body["fields"]))
	if len(fields) == 0 || fields[len(fields)-1] == "*" {
		return nil
	}
	col := fields[len(fields)-1]
	key := col
	if member != "" {
		key = col + "." + member
	}
	if len(fields) >= 2 {
		alias := fields[len(fields)-2]
		for s := sc; s != nil; s = s.parent {
			if ref, held := s.aliases[alias]; held {
				if ref == nil {
					return nil
				}
				return []colRef{{ref, key}}
			}
		}
		return nil
	}
	for s := sc; s != nil; s = s.parent {
		var out []colRef
		for _, ref := range s.refs {
			if c.columns[ref.table][col] {
				out = append(out, colRef{ref, key})
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

func isParam(v any) bool {
	kind, _, ok := node(unwrap(v))
	return ok && kind == "ParamRef"
}

// bound reports whether v, the other side of an equality with target, is a parameter, a column of
// a table other than target's, or a COALESCE of such values, whose result is one of them.
func (c *classifier) bound(v any, sc *scope, target *colRef) bool {
	if isParam(v) {
		return true
	}
	if kind, body, ok := node(unwrap(v)); ok && kind == "CoalesceExpr" {
		args := list(body["args"])
		for _, arg := range args {
			if !c.bound(arg, sc, target) {
				return false
			}
		}
		return len(args) > 0
	}
	for _, other := range c.column(v, sc) {
		if other.ref != target.ref {
			return true
		}
	}
	return false
}

func (c *classifier) singleTarget(v any, sc *scope) *colRef {
	_, body, ok := node(v)
	if !ok {
		return nil
	}
	targets := list(body["targetList"])
	if len(targets) != 1 {
		return nil
	}
	_, rt, ok := node(targets[0])
	if !ok {
		return nil
	}
	cols := c.column(rt["val"], sc)
	if len(cols) != 1 {
		return nil
	}
	return &cols[0]
}

// equality keys each column of a table keyable holds that an = (or IN, or = ANY) of body sets equal
// to a bound value, and matches each one an = or IN sets equal to constants alone to those
// constants; a row expression on both sides pairs its members in order.
func (c *classifier) equality(body map[string]any, sc *scope, keyable map[*tableRef]bool) {
	kind, _ := body["kind"].(string)
	op := svals(list(body["name"]))
	if len(op) != 1 || op[0] != "=" {
		return
	}
	pairs := [][2]any{{body["lexpr"], body["rexpr"]}}
	if _, l, ok := node(unwrap(body["lexpr"])); ok && kind == "AEXPR_OP" {
		if _, r, ok := node(unwrap(body["rexpr"])); ok {
			la, ra := list(l["args"]), list(r["args"])
			if len(la) > 0 && len(la) == len(ra) {
				pairs = pairs[:0]
				for i := range la {
					pairs = append(pairs, [2]any{la[i], ra[i]})
				}
			}
		}
	}
	match := func(col colRef, consts []string) {
		if col.ref.match == nil {
			col.ref.match = map[string][]string{}
		}
		for _, k := range consts {
			if !slices.Contains(col.ref.match[col.key], k) {
				col.ref.match[col.key] = append(col.ref.match[col.key], k)
			}
		}
	}
	for _, p := range pairs {
		switch kind {
		case "AEXPR_OP", "AEXPR_OP_ANY":
			for _, side := range [2][2]any{{p[0], p[1]}, {p[1], p[0]}} {
				for _, col := range c.column(side[0], sc) {
					if !keyable[col.ref] {
						continue
					}
					if c.bound(side[1], sc, &col) {
						col.ref.keys[col.key] = true
					} else if k, ok := sqlConst(side[1]); ok && kind == "AEXPR_OP" {
						match(col, []string{k})
					}
				}
			}
		case "AEXPR_IN":
			items := list(p[1])
			if _, l, ok := node(p[1]); ok {
				items = list(l["items"])
			}
			for _, col := range c.column(p[0], sc) {
				if !keyable[col.ref] || len(items) == 0 {
					continue
				}
				bound, consts := true, []string{}
				for _, item := range items {
					bound = bound && c.bound(item, sc, &col)
					if k, ok := sqlConst(item); ok {
						consts = append(consts, k)
					}
				}
				switch {
				case bound:
					col.ref.keys[col.key] = true
				case len(consts) == len(items):
					match(col, consts)
				}
			}
		}
	}
}

// siteID is st's identity among the census's sites: its whole JSON.
func siteID(st site) string {
	raw, err := json.Marshal(st)
	fail(err)
	return string(raw)
}

// schemaColumns is each table's columns as the migrations leave them, read in file order: created,
// added, renamed and dropped, and tables renamed and dropped.
func schemaColumns(dir string) (map[string]map[string]bool, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.up.sql"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	tables := map[string]map[string]bool{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		tree, err := parseJSON(string(raw))
		if err != nil {
			fmt.Fprintf(os.Stderr, "migration %s does not parse: %v\n", filepath.Base(f), err)
			continue
		}
		root, _ := tree.(map[string]any)
		for _, st := range list(root["stmts"]) {
			raw, _ := st.(map[string]any)
			kind, body, ok := node(raw["stmt"])
			if !ok {
				continue
			}
			relname := func() string {
				rel, _ := body["relation"].(map[string]any)
				name, _ := rel["relname"].(string)
				return name
			}
			switch kind {
			case "CreateStmt":
				cols := map[string]bool{}
				for _, e := range list(body["tableElts"]) {
					if k, def, ok := node(e); ok && k == "ColumnDef" {
						if name, _ := def["colname"].(string); name != "" {
							cols[name] = true
						}
					}
				}
				tables[relname()] = cols
			case "AlterTableStmt":
				table := relname()
				for _, cmd := range list(body["cmds"]) {
					_, b, ok := node(cmd)
					if !ok || tables[table] == nil {
						continue
					}
					switch b["subtype"] {
					case "AT_AddColumn":
						if _, def, ok := node(b["def"]); ok {
							if name, _ := def["colname"].(string); name != "" {
								tables[table][name] = true
							}
						}
					case "AT_DropColumn":
						if name, _ := b["name"].(string); name != "" {
							delete(tables[table], name)
						}
					}
				}
			case "RenameStmt":
				table := relname()
				switch body["renameType"] {
				case "OBJECT_TABLE":
					if newName, _ := body["newname"].(string); newName != "" && tables[table] != nil {
						tables[newName] = tables[table]
						delete(tables, table)
					}
				case "OBJECT_COLUMN":
					oldName, _ := body["subname"].(string)
					newName, _ := body["newname"].(string)
					if tables[table] != nil && oldName != "" && newName != "" {
						delete(tables[table], oldName)
						tables[table][newName] = true
					}
				}
			case "DropStmt":
				if body["removeType"] != "OBJECT_TABLE" {
					continue
				}
				for _, obj := range list(body["objects"]) {
					if _, l, ok := node(obj); ok {
						names := svals(list(l["items"]))
						if len(names) > 0 {
							delete(tables, names[len(names)-1])
						}
					}
				}
			}
		}
	}
	return tables, nil
}

func fail(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
