package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/pmezard/go-difflib/difflib"
)

// pairKind names a pair of commits: the old head and the new head, or the old tested main and the
// new one.
type pairKind string

const (
	headPair pairKind = "head"
	mainPair pairKind = "main"
)

// finding is one changed declaration, or one changed file the tool judges whole, and the shards it
// reaches: in the pair's diff, on the old or the new side, at File's Line, with Reason saying why
// it reaches Shards, or none.
type finding struct {
	Pair        pairKind `json:"pair"`
	Side        string   `json:"side"`
	File        string   `json:"file"`
	Line        int      `json:"line,omitempty"`
	Declaration string   `json:"declaration"`
	Reason      string   `json:"reason"`
	Shards      []string `json:"shards"`
	shards      shardSet
}

// changedLines is, for two versions of a file (nil where it is absent), each line of the old one
// that the new one deletes or replaces and each line of the new one that it inserts or replaces,
// numbered from 1.
func changedLines(old, new []byte) (oldLines, newLines []int) {
	a, b := splitLines(old), splitLines(new)
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}
	m := difflib.NewMatcher(a[prefix:len(a)-suffix], b[prefix:len(b)-suffix])
	for _, op := range m.GetOpCodes() {
		if op.Tag == 'e' {
			continue
		}
		for i := op.I1; i < op.I2; i++ {
			oldLines = append(oldLines, prefix+i+1)
		}
		for j := op.J1; j < op.J2; j++ {
			newLines = append(newLines, prefix+j+1)
		}
	}
	return oldLines, newLines
}

func splitLines(src []byte) []string {
	if src == nil {
		return nil
	}
	return strings.SplitAfter(string(src), "\n")
}

// span is a top-level declaration of a Go file: the lines it holds, its doc comment's among them.
type span struct {
	from, to int
	decl     ast.Decl
}

// classifyGo is a finding for each declaration of the Go file rel that lines, its changed lines on
// side, touch, judged by what the side's programs run (a). A function is judged by the shards whose
// closure holds it; anything else at package level (a variable, a constant, a type, an init
// function, a blank import, the package clause, a build directive) by the shards whose closure
// holds a function of its package, as a change there can reach any of them. A comment or an import
// outside every declaration changes no program. A test file of the harness's binary is judged by
// the harness's own rules (sideAnalysis.testDecls).
func (a *sideAnalysis) classifyGo(rel, side string, src []byte, lines []int) []finding {
	all := a.model.all()
	base := finding{Pair: a.kind, Side: side, File: rel}
	pkg := a.compiled[rel]
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, rel, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		base.Declaration, base.Reason, base.shards = "file", "a Go file the tool cannot parse: "+err.Error(), all
		return []finding{base}
	}
	line := func(p token.Pos) int { return fset.Position(p).Line }
	var spans []span
	for _, d := range f.Decls {
		s := span{from: line(d.Pos()), to: line(d.End()), decl: d}
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Doc != nil {
				s.from = line(d.Doc.Pos())
			}
		case *ast.GenDecl:
			if d.Doc != nil {
				s.from = line(d.Doc.Pos())
			}
		}
		spans = append(spans, s)
	}
	test := strings.HasSuffix(rel, "_test.go")
	packageLevel := func(what string) finding {
		out := base
		out.Declaration = what
		if test {
			out.shards = all
			out.Reason = "a build directive or package clause of the harness's test binary, which every shard's run builds"
			return out
		}
		out.shards = a.packages[pkg]
		out.Reason = "a package-level declaration of " + pkg + reachWord(out.shards, all, "a function of which")
		return out
	}

	touched := map[int][]int{}
	var outside []int
	for _, l := range lines {
		i, found := slices.BinarySearchFunc(spans, l, func(s span, l int) int {
			switch {
			case s.to < l:
				return -1
			case s.from > l:
				return 1
			}
			return 0
		})
		if found {
			touched[i] = append(touched[i], l)
		} else {
			outside = append(outside, l)
		}
	}
	var out []finding
	for _, i := range slices.Sorted(maps.Keys(touched)) {
		s := spans[i]
		switch d := s.decl.(type) {
		case *ast.FuncDecl:
			key := rel + ":" + strconv.Itoa(line(d.Pos()))
			fd := base
			fd.Line, fd.Declaration = line(d.Pos()), funcName(d)
			switch {
			case d.Recv == nil && d.Name.Name == "init" && test:
				fd.shards = a.testDecls[key]
				fd.Reason = "an init function of the harness's test binary" + reachWord(fd.shards, all, "whose cases register through it")
			case d.Recv == nil && d.Name.Name == "init":
				fd = packageLevel(fd.Declaration)
				fd.Line = line(d.Pos())
			case a.every[key]:
				fd.shards = all
				fd.Reason = "a function every shard's run runs: Dispatch's or the listener's start, the route layers, the keyed layer, the request decoder or the sign-in issuer, or one they reach"
			default:
				route, harness := a.routes[key], a.harness[key]
				fd.shards = route | harness
				switch {
				case route != 0 && harness != 0:
					fd.Reason = "a function the routes of these shards' runs, and their harness cases, run"
				case route != 0:
					fd.Reason = "a function the routes these shards' runs serve run"
				case harness != 0:
					fd.Reason = "a function these shards' harness cases run"
				default:
					fd.Reason = "a function in no shard's closure"
				}
			}
			out = append(out, fd)
		case *ast.GenDecl:
			if d.Tok == token.IMPORT {
				for _, spec := range d.Specs {
					is := spec.(*ast.ImportSpec)
					if is.Name == nil || is.Name.Name != "_" && is.Name.Name != "." || !overlaps(touched[i], line(is.Pos()), line(is.End())) {
						continue
					}
					fd := packageLevel("import " + is.Name.Name + " " + is.Path.Value)
					fd.Line = line(is.Pos())
					if test {
						fd.shards, fd.Reason = a.testDecls[rel+":"+strconv.Itoa(fd.Line)], "a blank import of the harness's test binary"
					}
					out = append(out, fd)
				}
				continue
			}
			if test {
				fd := base
				fd.Line, fd.Declaration = line(d.Pos()), genName(d)
				inSpec := false
				for _, spec := range d.Specs {
					if overlaps(touched[i], line(spec.Pos()), line(spec.End())) {
						fd.shards |= a.testDecls[rel+":"+strconv.Itoa(line(spec.Pos()))]
						inSpec = true
					}
				}
				if !inSpec || slices.ContainsFunc(touched[i], func(l int) bool {
					return !slices.ContainsFunc(d.Specs, func(spec ast.Spec) bool { return l >= line(spec.Pos()) && l <= line(spec.End()) })
				}) {
					fd.shards |= a.testDecls[rel+":"+strconv.Itoa(fd.Line)]
				}
				fd.Reason = "a package-level declaration of the harness's test binary" + reachWord(fd.shards, all, "whose cases read it")
				out = append(out, fd)
				continue
			}
			fd := packageLevel(genName(d))
			fd.Line = line(d.Pos())
			out = append(out, fd)
		default:
			fd := base
			fd.Line, fd.Declaration, fd.Reason, fd.shards = s.from, "declaration", "a declaration the tool cannot read", all
			out = append(out, fd)
		}
	}
	if len(outside) > 0 {
		pkgLine := line(f.Package)
		directive := false
		for _, l := range outside {
			if l == pkgLine {
				directive = true
			}
		}
		for _, cg := range f.Comments {
			for _, c := range cg.List {
				if overlaps(outside, line(c.Pos()), line(c.End())) && isDirective(c.Text) {
					directive = true
				}
			}
		}
		if directive {
			fd := packageLevel("package clause or build directive")
			fd.Line = outside[0]
			out = append(out, fd)
		} else {
			fd := base
			fd.Line, fd.Declaration, fd.Reason = outside[0], "comments, blank lines and imports", "lines outside every declaration, which change no program"
			out = append(out, fd)
		}
	}
	return out
}

func isDirective(text string) bool {
	return strings.HasPrefix(text, "//go:") || strings.HasPrefix(text, "// +build") || strings.HasPrefix(text, "//line ") || strings.HasPrefix(text, "/*line ")
}

func overlaps(lines []int, from, to int) bool {
	return slices.ContainsFunc(lines, func(l int) bool { return l >= from && l <= to })
}

// reachWord is the end of a reason: who runs the thing a finding names, by the shards it reaches.
func reachWord(s, all shardSet, who string) string {
	switch s {
	case 0:
		return ", " + who + " no shard's run runs"
	case all:
		return ", " + who + " every shard's run runs"
	}
	return ", " + who + " these shards' runs run"
}

func funcName(d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return "func " + d.Name.Name
	}
	var buf bytes.Buffer
	var recv func(e ast.Expr)
	recv = func(e ast.Expr) {
		switch t := e.(type) {
		case *ast.StarExpr:
			buf.WriteString("*")
			recv(t.X)
		case *ast.Ident:
			buf.WriteString(t.Name)
		case *ast.IndexExpr:
			recv(t.X)
		case *ast.IndexListExpr:
			recv(t.X)
		case *ast.ParenExpr:
			recv(t.X)
		}
	}
	recv(d.Recv.List[0].Type)
	return "func (" + buf.String() + ")." + d.Name.Name
}

func genName(d *ast.GenDecl) string {
	var names []string
	for _, spec := range d.Specs {
		switch s := spec.(type) {
		case *ast.ValueSpec:
			for _, n := range s.Names {
				names = append(names, n.Name)
			}
		case *ast.TypeSpec:
			names = append(names, s.Name.Name)
		}
	}
	if len(names) > 3 {
		names = append(names[:3], fmt.Sprintf("and %d more", len(names)-3))
	}
	return d.Tok.String() + " " + strings.Join(names, ", ")
}

// classifyPath judges a changed file other than a Go file a program compiles, on the pair's side
// where it exists: every shard where a shard's run reads or builds it (a migration or other SQL, a
// build or configuration file, an embedded asset, the dispatch CLI the harness runs, and on the
// head side the harness's script, libraries and test data) or the tool cannot place it within
// packages/envoy, and none where no shard's run reads it (documentation, a changelog entry, the
// test data of another package, or a file outside the module, the CLI and the harness).
func classifyPath(kind pairKind, rel string, embedded string) (bool, string) {
	base := path.Base(rel)
	ext := path.Ext(rel)
	switch {
	case embedded != "":
		return true, "an asset " + embedded + " embeds"
	case strings.HasPrefix(rel, "packages/envoy/") && (strings.Contains(rel, "/migrations/") || ext == ".sql"):
		return true, "a migration, SQL file or schema"
	case base == "go.mod" || base == "go.sum" || base == "go.work" || base == "go.work.sum" ||
		base == "BUILD" || base == "BUILD.bazel" || ext == ".bzl" || ext == ".bazel" || base == "WORKSPACE" ||
		base == ".bazelrc" || base == ".bazelversion" || base == "package.json" || base == "bun.lock" ||
		base == "bunfig.toml" || base == ".bun-version" || rel == ".github/ci-tools.yaml" || rel == ".github/ci-images.yaml":
		return true, "a build or configuration file"
	case strings.Contains(rel, "/.changes/") || strings.HasPrefix(rel, ".changes/"):
		return false, "a changelog entry"
	case ext == ".md":
		return false, "documentation no program embeds"
	case rel == wrapperFile || strings.HasPrefix(rel, "scripts/e2e/lib/") ||
		strings.HasPrefix(rel, harnessDir+"/testdata/") || strings.HasPrefix(rel, "packages/envoy/internal/dispatch/api/testdata/") ||
		strings.HasPrefix(rel, "packages/envoy/internal/dispatch/store/testdata/"):
		if kind == mainPair {
			return false, "a harness file, which runs from the head's tree alone"
		}
		return true, "a harness file every shard's run reads"
	case cliFile(rel):
		return true, "the dispatch CLI (packages/envoy-client/bin/dispatch.ts) the harness runs, or a workspace package it imports"
	case strings.HasPrefix(rel, "packages/envoy/infra/"):
		return false, "the infra module, which no shard's run builds"
	case strings.HasPrefix(rel, "packages/envoy/") && strings.Contains(rel, "/testdata/"):
		return false, "the test data of another package's tests"
	case ext == ".go":
		return false, "a Go file no program a shard's run builds compiles"
	case strings.HasPrefix(rel, "packages/envoy/"):
		return true, "a file of the envoy module the tool cannot place"
	}
	return false, "outside every input of a shard's run: the envoy module, the dispatch CLI, the harness's script and libraries, and the build configuration"
}

// cliFile reports whether rel is a source of the dispatch CLI the harness runs
// (packages/envoy-client/bin/dispatch.ts) or of a workspace package it imports at run time, other
// than a test.
func cliFile(rel string) bool {
	for _, dir := range []string{"packages/envoy-client/", "packages/contracts/", "packages/cipher-client/"} {
		if strings.HasPrefix(rel, dir) {
			return !strings.Contains(rel, "/__tests__/") && !strings.Contains(rel, ".test.")
		}
	}
	return false
}
