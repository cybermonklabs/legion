// Package testoutbox holds the source inventory the outbox rewrite tests hold their cases to.
package testoutbox

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

var (
	updatePayload = regexp.MustCompile(`(?is)\bupdate\s+(?:public\.)?outbox(?:\s+(?:as\s+)?\w+)?\s+set\b[^;]*\bpayload\s*=`)
	upsertPayload = regexp.MustCompile(`(?is)\binsert\s+into\s+(?:public\.)?outbox\b[^;]*\bdo\s+update\s+set\b[^;]*\bpayload\s*=`)
)

// RunRewrite runs a rewrite case and records its source site only if it ran and did not fail.
// Rewrite cases must not call t.Parallel: RequireRewriteCases reads ran after this returns.
func RunRewrite(t *testing.T, ran *[]string, site, name string, test func(*testing.T)) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		defer func() {
			if !t.Skipped() && !t.Failed() {
				*ran = append(*ran, site)
			}
		}()
		test(t)
	})
}

// rewriteOwners are the packages whose rewrite tests hold cases for the payload-writing statements
// in them. A statement in any other package has no test that can hold a case for it.
var rewriteOwners = []string{"internal/record/", "internal/store/"}

// RequireRewriteCases fails t unless the payload-writing statements of the daemon's source in pkg
// (one of rewriteOwners) are, one statement each, the sites of ran, the rewrite cases of pkg that
// passed, and of replacing, its upserts that replace the whole payload. It also fails t for a
// statement outside every owner. A site is "<file under packages/daemon>:<function>".
func RequireRewriteCases(t *testing.T, pkg string, ran, replacing []string) {
	t.Helper()
	if !slices.Contains(rewriteOwners, pkg) {
		t.Fatalf("%s holds no rewrite cases; the owners are %v", pkg, rewriteOwners)
	}
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the daemon source")
	}
	root := filepath.Dir(filepath.Dir(filepath.Dir(testcheckout.Runfile(source))))
	found := map[string]int{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "testdata" || strings.HasPrefix(entry.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		for _, declaration := range file.Decls {
			function := "<package>"
			if fn, ok := declaration.(*ast.FuncDecl); ok {
				function = fn.Name.Name
			}
			ast.Inspect(declaration, func(node ast.Node) bool {
				literal, ok := node.(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					return true
				}
				text, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Errorf("%s: %v", fset.Position(literal.Pos()), err)
					return true
				}
				if !updatePayload.MatchString(text) && !upsertPayload.MatchString(text) {
					return true
				}
				site := filepath.ToSlash(rel) + ":" + function
				found[site]++
				if !slices.ContainsFunc(rewriteOwners, func(owner string) bool { return strings.HasPrefix(site, owner) }) {
					t.Errorf("payload rewrite %s at %s is in no package whose tests hold rewrite cases", site, fset.Position(literal.Pos()))
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) == 0 {
		t.Fatal("no payload-writing statements found")
	}
	covered := map[string]string{}
	for _, site := range ran {
		covered[site] = "a passing rewrite case"
	}
	for _, site := range replacing {
		covered[site] = "a replacing upsert"
	}
	mine := 0
	for site, count := range found {
		if !strings.HasPrefix(site, pkg) {
			continue
		}
		mine++
		how, ok := covered[site]
		switch {
		case !ok:
			t.Errorf("payload rewrite %s has no passing rewrite case and is no replacing upsert", site)
		case count != 1:
			t.Errorf("%s has %d payload-writing statements, want one per case", site, count)
		default:
			t.Logf("payload-writing statement %s: %s", site, how)
		}
	}
	for site, how := range covered {
		if found[site] == 0 {
			t.Errorf("%s names %s, but the source has no payload-writing statement there", how, site)
		}
	}
	if mine == 0 {
		t.Fatalf("found no payload-writing statement in %s: the walk saw none of its files", pkg)
	}
	t.Logf("payload-writing statements in %s: %d", pkg, mine)
}
