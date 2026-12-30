package ghroutetest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type SourceCall struct {
	Owner, At string
	Call      *ast.CallExpr
	Text      func(ast.Node) string
}

var shownCallees = []string{"Shown", "ghroute.Shown"}

func SourceCalls(t *testing.T, glob string) []SourceCall {
	t.Helper()
	files, err := filepath.Glob(glob)
	if err != nil {
		t.Fatal(err)
	}
	var calls []SourceCall
	fset := token.NewFileSet()
	read := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		read++
		source, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, name, source, 0)
		if err != nil {
			t.Fatal(err)
		}
		text := func(node ast.Node) string {
			return string(source[fset.Position(node.Pos()).Offset:fset.Position(node.End()).Offset])
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			owner := fn.Name.Name
			if fn.Recv != nil && len(fn.Recv.List) == 1 {
				recv := fn.Recv.List[0].Type
				if star, ok := recv.(*ast.StarExpr); ok {
					recv = star.X
				}
				switch generic := recv.(type) {
				case *ast.IndexExpr:
					recv = generic.X
				case *ast.IndexListExpr:
					recv = generic.X
				}
				if ident, ok := recv.(*ast.Ident); ok {
					owner = ident.Name + "." + owner
				} else {
					t.Fatalf("%s: a receiver of a form the walk does not read: %s", fset.Position(fn.Pos()), text(recv))
				}
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					calls = append(calls, SourceCall{Owner: owner, At: fset.Position(call.Pos()).String(), Call: call, Text: text})
				}
				return true
			})
		}
	}
	if read == 0 {
		t.Fatalf("UNKNOWN: no non-test file of %s was read", glob)
	}
	return calls
}

func shownPaths(t *testing.T, glob string) map[string]string {
	t.Helper()
	paths := map[string]string{}
	for _, c := range SourceCalls(t, glob) {
		if !slices.Contains(shownCallees, c.Text(c.Call.Fun)) {
			continue
		}
		if len(c.Call.Args) != 2 {
			t.Fatalf("%s: ghroute.Shown takes a value and a place, given %d arguments", c.At, len(c.Call.Args))
		}
		key := c.Owner + ": " + c.Text(c.Call.Args[1])
		if prior, seen := paths[key]; seen {
			t.Fatalf("%s and %s both call ghroute.Shown as %s: give each path a place of its own", prior, c.At, key)
		}
		paths[key] = c.At
	}
	if len(paths) == 0 {
		t.Fatalf("UNKNOWN: %s holds no call of ghroute.Shown, so this reads no refusal path", glob)
	}
	return paths
}

func FormatSites(calls []SourceCall) map[string]string {
	sites, found := map[string]string{}, map[string][]string{}
	for _, c := range calls {
		call, owner, text := c.Call, c.Owner, c.Text
		add := func(key string) { found[owner+": "+key] = append(found[owner+": "+key], c.At) }
		calls := func(expr ast.Expr, names ...string) bool {
			inner, ok := expr.(*ast.CallExpr)
			return ok && slices.Contains(names, text(inner.Fun))
		}
		switch callee := text(call.Fun); {
		case callee == "strconv.Quote" && len(call.Args) == 1:
			add("strconv.Quote(" + text(call.Args[0]) + ")")
		case callee == "errors.New" && len(call.Args) == 1:
			if _, literal := literalString(call.Args[0]); !literal {
				add("errors.New(" + text(call.Args[0]) + ")")
			}
		case callee == "cannotPlace" && len(call.Args) > 1:
			if _, literal := literalString(call.Args[0]); !literal && !calls(call.Args[0], shownCallees...) {
				add("cannotPlace(" + text(call.Args[0]) + ")")
			}
			for _, piece := range sumPieces(call.Args[1]) {
				if _, literal := literalString(piece); literal || calls(piece, append(slices.Clone(shownCallees), "fmt.Sprintf")...) {
					continue
				}
				add("cannotPlace why " + text(piece))
			}
		case strings.HasPrefix(callee, "fmt.") && len(call.Args) > 0:
			formatAt := 0
			if callee == "fmt.Fprintf" {
				formatAt = 1
			}
			if !strings.HasSuffix(callee, "f") || formatAt >= len(call.Args) {
				break
			}
			format, literal := literalString(call.Args[formatAt])
			if !literal {
				add(callee + " format " + text(call.Args[formatAt]))
				break
			}
			for i, verb := range formatVerbs(format) {
				arg := formatAt + 1 + i
				if arg >= len(call.Args) || !strings.ContainsRune("sqvxXw", verb) {
					continue
				}
				if _, literal := literalString(call.Args[arg]); literal || calls(call.Args[arg], append(slices.Clone(shownCallees), "ordinalArgument")...) {
					continue
				}
				add("%" + string(verb) + " " + text(call.Args[arg]))
			}
		}
	}
	for key, at := range found {
		if len(at) > 1 {
			key += " (" + strconv.Itoa(len(at)) + " places)"
		}
		sites[key] = strings.Join(at, ", ")
	}
	return sites
}

func RequireReviewed(t *testing.T, sites, reviewed map[string]string, table string) {
	t.Helper()
	if len(sites) == 0 {
		t.Fatal("UNKNOWN: the source holds no strconv.Quote call, no formatted value and no cannotPlace name, so this read nothing")
	}
	for _, key := range slices.Sorted(maps.Keys(sites)) {
		if _, ok := reviewed[key]; !ok {
			t.Errorf("%s formats a value itself, at %s, which %s does not hold: name a person's value by its place through ghroute.Shown, or name why this one is none", key, sites[key], table)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(reviewed)) {
		if _, ok := sites[key]; !ok {
			t.Errorf("%s holds %s, which the source no longer has", table, key)
		}
	}
	t.Logf("%d places format a value without ghroute.Shown, each reviewed", len(sites))
}

func literalString(expr ast.Expr) (string, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		value, err := strconv.Unquote(e.Value)
		return value, err == nil
	case *ast.ParenExpr:
		return literalString(e.X)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		left, ok := literalString(e.X)
		if !ok {
			return "", false
		}
		right, ok := literalString(e.Y)
		return left + right, ok
	}
	return "", false
}

func sumPieces(expr ast.Expr) []ast.Expr {
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return sumPieces(e.X)
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			return append(sumPieces(e.X), sumPieces(e.Y)...)
		}
	}
	return []ast.Expr{expr}
}

func formatVerbs(format string) []rune {
	var verbs []rune
	runes := []rune(format)
	for i := 0; i < len(runes); i++ {
		if runes[i] != '%' {
			continue
		}
		i++
		for i < len(runes) && strings.ContainsRune("+-# 0123456789.[]*", runes[i]) {
			i++
		}
		if i < len(runes) && runes[i] != '%' {
			verbs = append(verbs, runes[i])
		}
	}
	return verbs
}
