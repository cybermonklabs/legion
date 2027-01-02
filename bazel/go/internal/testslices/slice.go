package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"hash/fnv"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type source struct {
	name string
	text []byte
}

type request struct {
	tags     []string
	skip     []string
	families []family
	slice    int
	seed     string
	only     []string
	tagged   string
}

type family struct {
	slices int
	needs  []string
}

type declaration struct {
	file       *parsedFile
	start, end int
	names      []string
	receiver   string
	isType     bool
	test       string
	always     bool
	idents     map[string]bool
	selectors  map[string]bool
	qualified  map[string]bool
	started    []string
	needs      []*declaration
}

type parsedFile struct {
	source
	syntax   *ast.File
	tokens   *token.File
	compiled bool
	tagged   bool
	decls    []*declaration
}

type span struct {
	start, end int
	helper     string
}

type testPackage struct {
	files    []*parsedFile
	decls    []*declaration
	byName   map[string][]*declaration
	methods  map[string][]*declaration
	selected map[string][]*declaration
	tests    map[string]*declaration
	left     map[string]bool
}

var startedTest = regexp.MustCompile(`\^((?:Test|Fuzz|Example)\w*)\$`)

func sliceSources(sources []source, want request) ([]source, error) {
	pkg, err := parsePackage(sources, want)
	if err != nil {
		return nil, err
	}
	held, err := pkg.held(want)
	if err != nil {
		return nil, err
	}
	roots := pkg.always()
	for name := range held {
		roots = append(roots, pkg.tests[name])
	}
	kept := pkg.closure(roots)
	for decl := range kept {
		if len(want.families) > 0 && decl.test != "" && !held[decl.test] {
			return nil, fmt.Errorf("%s: slice %d needs the test %s, which another target runs", decl.file.name, want.slice, decl.test)
		}
	}
	var out []source
	for _, file := range pkg.files {
		text, err := file.cut(kept)
		if err != nil {
			return nil, err
		}
		out = append(out, source{name: file.name, text: text})
	}
	return out, nil
}

func (p *testPackage) held(want request) (map[string]bool, error) {
	held := map[string]bool{}
	if len(want.families) > 0 {
		for _, name := range want.skip {
			delete(p.tests, name)
		}
		for name, slice := range p.place(want.families, want.seed) {
			if slice == want.slice {
				held[name] = true
			}
		}
		return held, nil
	}
	for name, test := range p.tests {
		if want.tagged != "" && test.file.tagged {
			held[name] = true
		}
	}
	for _, name := range want.only {
		switch {
		case p.tests[name] != nil:
			held[name] = true
		case !p.left[name]:
			return nil, fmt.Errorf("no test file declares %s", name)
		}
	}
	return held, nil
}

func parsePackage(sources []source, want request) (*testPackage, error) {
	pkg := &testPackage{
		byName:   map[string][]*declaration{},
		methods:  map[string][]*declaration{},
		selected: map[string][]*declaration{},
		tests:    map[string]*declaration{},
		left:     map[string]bool{},
	}
	types := map[string]bool{}
	for _, src := range slices.SortedFunc(slices.Values(sources), func(a, b source) int { return strings.Compare(a.name, b.name) }) {
		file, err := parseFile(src, want)
		if err != nil {
			return nil, err
		}
		pkg.files = append(pkg.files, file)
		if name := pkg.files[0].syntax.Name.Name; file.syntax.Name.Name != name {
			return nil, fmt.Errorf("%s is of package %s, and %s of package %s: slices take the tests of one package", pkg.files[0].name, name, src.name, file.syntax.Name.Name)
		}
		if !file.compiled {
			for _, decl := range file.decls {
				pkg.left[decl.test] = true
			}
			continue
		}
		for _, decl := range file.decls {
			pkg.decls = append(pkg.decls, decl)
			if decl.receiver != "" {
				continue
			}
			if decl.test != "" {
				if earlier := pkg.tests[decl.test]; earlier != nil {
					return nil, fmt.Errorf("%s and %s both declare %s", earlier.file.name, src.name, decl.test)
				}
				pkg.tests[decl.test] = decl
			}
			for _, name := range decl.names {
				pkg.byName[name] = append(pkg.byName[name], decl)
				types[name] = types[name] || decl.isType
			}
		}
	}
	for _, decl := range pkg.decls {
		switch {
		case decl.receiver == "":
		case types[decl.receiver]:
			pkg.methods[decl.receiver] = append(pkg.methods[decl.receiver], decl)
		default:
			pkg.selected[decl.names[0]] = append(pkg.selected[decl.names[0]], decl)
		}
	}
	return pkg, nil
}

func parseFile(src source, want request) (*parsedFile, error) {
	fset := token.NewFileSet()
	syntax, err := parser.ParseFile(fset, src.name, src.text, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	file := &parsedFile{source: src, syntax: syntax, tokens: fset.File(syntax.FileStart)}
	plain, err := mayCompile(syntax, want.tags)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", src.name, err)
	}
	file.compiled = plain
	if want.tagged != "" {
		if file.compiled, err = mayCompile(syntax, append(slices.Clone(want.tags), want.tagged)); err != nil {
			return nil, fmt.Errorf("%s: %w", src.name, err)
		}
		file.tagged = file.compiled && !plain
	}
	outer := map[*ast.Ident]bool{}
	for _, ident := range syntax.Unresolved {
		outer[ident] = true
	}
	for _, decl := range syntax.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			file.decls = append(file.decls, file.function(decl, outer))
		case *ast.GenDecl:
			if decl.Tok != token.IMPORT {
				file.decls = append(file.decls, file.general(decl, outer)...)
			}
		}
	}
	return file, nil
}

func (f *parsedFile) function(decl *ast.FuncDecl, outer map[*ast.Ident]bool) *declaration {
	found := f.declare(decl, docStart(decl.Doc, decl.Pos()), decl.End(), outer, decl.Name.Name)
	switch {
	case decl.Recv != nil:
		found.receiver = receiverType(decl.Recv)
	case decl.Name.Name == "init" || decl.Name.Name == "TestMain":
		found.always = true
	case isTest(decl.Name.Name):
		found.test = decl.Name.Name
	}
	return found
}

func (f *parsedFile) general(decl *ast.GenDecl, outer map[*ast.Ident]bool) []*declaration {
	if !decl.Lparen.IsValid() || decl.Tok == token.CONST && repeats(decl) {
		var names []string
		isType := false
		for _, spec := range decl.Specs {
			names = append(names, specNames(spec)...)
			isType = isType || decl.Tok == token.TYPE
		}
		found := f.declare(decl, docStart(decl.Doc, decl.Pos()), decl.End(), outer, names...)
		found.isType = isType
		found.always = decl.Tok == token.VAR && runsForItself(decl.Specs[0])
		return []*declaration{found}
	}
	var all []*declaration
	for _, spec := range decl.Specs {
		found := f.declare(spec, docStart(specDoc(spec), spec.Pos()), spec.End(), outer, specNames(spec)...)
		found.isType = decl.Tok == token.TYPE
		found.always = decl.Tok == token.VAR && runsForItself(spec)
		all = append(all, found)
	}
	return all
}

func (f *parsedFile) declare(node ast.Node, start, end token.Pos, outer map[*ast.Ident]bool, names ...string) *declaration {
	found := &declaration{
		file:      f,
		start:     f.tokens.Offset(start),
		end:       f.tokens.Offset(end),
		names:     names,
		idents:    map[string]bool{},
		selectors: map[string]bool{},
		qualified: map[string]bool{},
	}
	ast.Inspect(node, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.SelectorExpr:
			found.selectors[node.Sel.Name] = true
			if base, ok := node.X.(*ast.Ident); ok && outer[base] {
				found.qualified[base.Name+"."+node.Sel.Name] = true
			}
		case *ast.BasicLit:
			if node.Kind == token.STRING {
				for _, match := range startedTest.FindAllStringSubmatch(node.Value, -1) {
					found.started = append(found.started, match[1])
				}
			}
		case *ast.KeyValueExpr:
			if key, ok := node.Key.(*ast.Ident); ok && key.Obj == nil {
				found.idents[key.Name] = true
			}
		case *ast.Ident:
			if outer[node] || node.Obj != nil && f.packageLevel(node.Obj) {
				found.idents[node.Name] = true
			}
		}
		return true
	})
	return found
}

func (f *parsedFile) packageLevel(object *ast.Object) bool {
	return f.syntax.Scope.Lookup(object.Name) == object
}

func (p *testPackage) always() []*declaration {
	var roots []*declaration
	for _, decl := range p.decls {
		if decl.always {
			roots = append(roots, decl)
		}
	}
	return roots
}

func (p *testPackage) closure(roots []*declaration) map[*declaration]bool {
	kept := map[*declaration]bool{}
	queue := slices.Clone(roots)
	for _, root := range roots {
		kept[root] = true
	}
	for len(queue) > 0 {
		decl := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		for _, need := range p.needs(decl) {
			if !kept[need] {
				kept[need] = true
				queue = append(queue, need)
			}
		}
	}
	return kept
}

func (p *testPackage) needs(decl *declaration) []*declaration {
	if decl.needs != nil {
		return decl.needs
	}
	needs := []*declaration{}
	for name := range decl.idents {
		needs = append(needs, p.byName[name]...)
	}
	for name := range decl.selectors {
		needs = append(needs, p.selected[name]...)
	}
	if decl.isType {
		for _, name := range decl.names {
			needs = append(needs, p.methods[name]...)
		}
	}
	for _, name := range decl.started {
		if test := p.tests[name]; test != nil {
			needs = append(needs, test)
		}
	}
	decl.needs = needs
	return needs
}

func (p *testPackage) place(families []family, seed string) map[string]int {
	parent := map[string]string{}
	var root func(string) string
	root = func(file string) string {
		if up, ok := parent[file]; ok && up != file {
			parent[file] = root(up)
			return parent[file]
		}
		return file
	}
	reached := map[string]map[*declaration]bool{}
	for name, test := range p.tests {
		reached[name] = p.closure([]*declaration{test})
		for decl := range reached[name] {
			if decl.test == "" || decl == test {
				continue
			}
			a, b := root(test.file.name), root(decl.file.name)
			parent[max(a, b)] = min(a, b)
		}
	}
	tied := map[string]bool{}
	for file := range parent {
		tied[root(file)] = true
	}
	wanted := map[string]int{}
	shared := map[string]int{}
	for name, test := range p.tests {
		wanted[name] = familyOf(reached[name], families)
		if key := root(test.file.name); tied[key] {
			shared[key] = max(shared[key], wanted[name])
		}
	}
	place := map[string]int{}
	for name, test := range p.tests {
		key := root(test.file.name)
		index := wanted[name]
		if tied[key] {
			index = shared[key]
		}
		first := 0
		for _, earlier := range families[:index] {
			first += earlier.slices
		}
		sum := fnv.New64a()
		sum.Write([]byte(seed + key))
		place[name] = first + int(sum.Sum64()%uint64(families[index].slices))
	}
	return place
}

func familyOf(reached map[*declaration]bool, families []family) int {
	found := 0
	for index, family := range families {
		for _, need := range family.needs {
			for decl := range reached {
				if decl.qualified[need] {
					found = max(found, index)
				}
			}
		}
	}
	return found
}

func (f *parsedFile) cut(kept map[*declaration]bool) ([]byte, error) {
	empty := []byte("package " + f.syntax.Name.Name + "\n")
	if !f.compiled {
		return empty, nil
	}
	var spans []span
	used := map[string]bool{}
	hasTest := false
	for _, decl := range f.decls {
		if kept[decl] {
			spans = append(spans, span{start: decl.start, end: decl.end, helper: decl.title()})
			hasTest = hasTest || decl.test != ""
			for name := range decl.qualified {
				used[name[:strings.IndexByte(name, '.')]] = true
			}
		}
	}
	imports, blank, err := f.imports(used)
	if err != nil {
		return nil, err
	}
	if len(spans) == 0 && !blank {
		return empty, nil
	}
	spans = append(spans, imports...)
	spans = append(spans, f.span(f.syntax.Package, f.syntax.Name.End()))
	for _, group := range f.syntax.Comments {
		for _, comment := range group.List {
			if comment.Pos() < f.syntax.Package && constraint.IsGoBuild(comment.Text) {
				spans = append(spans, f.span(comment.Pos(), comment.End()))
			}
		}
	}
	for _, decl := range f.syntax.Decls {
		if group, ok := decl.(*ast.GenDecl); ok && group.Lparen.IsValid() && f.holds(group, spans) {
			spans = append(spans, f.span(group.Pos(), group.Lparen+1), f.span(group.Rparen, group.Rparen+1))
		}
	}
	slices.SortFunc(spans, func(a, b span) int { return a.start - b.start })
	var out bytes.Buffer
	at := 0
	for _, span := range spans {
		switch {
		case hasTest && span.start == at:
		case hasTest:
			fill(&out, f.text[at:span.start])
		case span.helper != "":
			fmt.Fprintf(&out, "\n//line %s@%s:1\n", span.helper, f.name)
		default:
			out.WriteString("\n\n")
		}
		out.Write(f.text[span.start:span.end])
		at = span.end
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

func (d *declaration) title() string {
	if d.receiver != "" {
		return d.receiver + "." + d.names[0]
	}
	return d.names[0]
}

func (f *parsedFile) span(start, end token.Pos) span {
	return span{start: f.tokens.Offset(start), end: f.tokens.Offset(end)}
}

func (f *parsedFile) holds(group *ast.GenDecl, spans []span) bool {
	inside := f.span(group.Lparen, group.Rparen)
	return slices.ContainsFunc(spans, func(span span) bool { return span.start > inside.start && span.end <= inside.end })
}

func fill(out *bytes.Buffer, removed []byte) {
	lines := bytes.Count(removed, []byte("\n"))
	if lines == 0 {
		out.WriteByte(' ')
		return
	}
	for range lines {
		out.WriteByte('\n')
	}
	last := removed[bytes.LastIndexByte(removed, '\n')+1:]
	for _, char := range last {
		if char != '\t' && char != ' ' {
			return
		}
	}
	out.Write(last)
}

func (f *parsedFile) imports(used map[string]bool) ([]span, bool, error) {
	mentioned := map[string]bool{}
	for _, ident := range f.syntax.Unresolved {
		mentioned[ident.Name] = true
	}
	var spans []span
	blank := false
	for _, spec := range f.syntax.Imports {
		name := ""
		if spec.Name != nil {
			name = spec.Name.Name
		} else {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return nil, false, fmt.Errorf("%s: %w", f.name, err)
			}
			for _, candidate := range packageNames(importPath) {
				if mentioned[candidate] {
					name = candidate
					break
				}
			}
			if name == "" {
				return nil, false, fmt.Errorf("%s: the import of %q gives no name that the file uses: write the package's name before the path", f.name, importPath)
			}
		}
		if name == "." {
			return nil, false, fmt.Errorf("%s: a dot import of %s hides which names it gives", f.name, spec.Path.Value)
		}
		if name == "_" || used[name] {
			spans = append(spans, f.importSpan(spec))
		}
		blank = blank || name == "_"
	}
	return spans, blank, nil
}

func (f *parsedFile) importSpan(spec *ast.ImportSpec) span {
	start, end := spec.Pos(), spec.End()
	for _, decl := range f.syntax.Decls {
		if group, ok := decl.(*ast.GenDecl); ok && !group.Lparen.IsValid() && slices.Contains(group.Specs, ast.Spec(spec)) {
			start = group.Pos()
		}
	}
	return f.span(start, end)
}

var majorVersion = regexp.MustCompile(`^v[0-9]+$`)

func packageNames(importPath string) []string {
	base := path.Base(importPath)
	names := []string{base}
	if majorVersion.MatchString(base) {
		base = path.Base(path.Dir(importPath))
		names = append(names, base)
	}
	if before, version, ok := strings.Cut(base, ".v"); ok && majorVersion.MatchString("v"+version) {
		base = before
		names = append(names, base)
	}
	trimmed := strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(base, "go-"), ".go"), "-go")
	return append(names, trimmed, strings.ReplaceAll(trimmed, "-", ""), strings.ReplaceAll(trimmed, "-", "_"))
}

func mayCompile(syntax *ast.File, tags []string) (bool, error) {
	for _, group := range syntax.Comments {
		for _, comment := range group.List {
			if comment.Pos() > syntax.Package || !constraint.IsGoBuild(comment.Text) {
				continue
			}
			expr, err := constraint.Parse(comment.Text)
			if err != nil {
				return false, err
			}
			may, _ := outcomes(expr, tags)
			return may, nil
		}
	}
	return true, nil
}

func outcomes(expr constraint.Expr, tags []string) (mayHold, mayFail bool) {
	switch expr := expr.(type) {
	case *constraint.NotExpr:
		holds, fails := outcomes(expr.X, tags)
		return fails, holds
	case *constraint.AndExpr:
		xHolds, xFails := outcomes(expr.X, tags)
		yHolds, yFails := outcomes(expr.Y, tags)
		return xHolds && yHolds, xFails || yFails
	case *constraint.OrExpr:
		xHolds, xFails := outcomes(expr.X, tags)
		yHolds, yFails := outcomes(expr.Y, tags)
		return xHolds || yHolds, xFails && yFails
	case *constraint.TagExpr:
		if slices.Contains(tags, expr.Tag) {
			return true, false
		}
		return toolchainTag(expr.Tag), true
	}
	return true, true
}

var toolchainTags = strings.Fields(`
	aix android darwin dragonfly freebsd illumos ios js linux netbsd openbsd plan9 solaris wasip1 windows unix
	386 amd64 arm arm64 loong64 mips mips64 mips64le mipsle ppc64 ppc64le riscv64 s390x wasm
	asan cgo gc gccgo msan race`)

func toolchainTag(tag string) bool {
	return slices.Contains(toolchainTags, tag) || strings.HasPrefix(tag, "go1.")
}

func repeats(decl *ast.GenDecl) bool {
	for _, spec := range decl.Specs {
		if len(spec.(*ast.ValueSpec).Values) == 0 {
			return true
		}
	}
	found := false
	ast.Inspect(decl, func(node ast.Node) bool {
		ident, ok := node.(*ast.Ident)
		found = found || ok && ident.Name == "iota"
		return !found
	})
	return found
}

func runsForItself(spec ast.Spec) bool {
	value := spec.(*ast.ValueSpec)
	return value.Type == nil && slices.Contains(specNames(spec), "_")
}

func specNames(spec ast.Spec) []string {
	switch spec := spec.(type) {
	case *ast.TypeSpec:
		return []string{spec.Name.Name}
	case *ast.ValueSpec:
		var names []string
		for _, name := range spec.Names {
			names = append(names, name.Name)
		}
		return names
	}
	return nil
}

func specDoc(spec ast.Spec) *ast.CommentGroup {
	switch spec := spec.(type) {
	case *ast.TypeSpec:
		return spec.Doc
	case *ast.ValueSpec:
		return spec.Doc
	}
	return nil
}

func docStart(doc *ast.CommentGroup, start token.Pos) token.Pos {
	if doc != nil {
		return doc.Pos()
	}
	return start
}

func receiverType(receiver *ast.FieldList) string {
	expr := receiver.List[0].Type
	for {
		switch at := expr.(type) {
		case *ast.StarExpr:
			expr = at.X
		case *ast.ParenExpr:
			expr = at.X
		case *ast.IndexExpr:
			expr = at.X
		case *ast.IndexListExpr:
			expr = at.X
		case *ast.Ident:
			return at.Name
		default:
			return ""
		}
	}
}

func isTest(name string) bool {
	for _, prefix := range []string{"Test", "Fuzz", "Example"} {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			first, _ := utf8.DecodeRuneInString(rest)
			return rest == "" || !unicode.IsLower(first)
		}
	}
	return false
}
