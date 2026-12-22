//go:build !race

// A source guard, under the tag the source guards carry: it reads this package's Go sources as
// text and opens no database, so the race detector has nothing here to watch, and
// api_source_guards_test, which holds //packages/envoy:tree in its data, runs it by name.

package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var (
	// meaningListRanked finds a ranked CTE and the relation its select reads first.
	meaningListRanked = regexp.MustCompile(`(?s)\branked as \(\s*select\b.*?\bfrom\s+(\w+)`)
	// meaningListCount finds the count of a statement's distinct hits and the relation it reads.
	meaningListCount = regexp.MustCompile(`select distinct kind, id from\s+(\w+)`)
)

// meaningListKeywordBodies are the page builders whose ranked reads kinds as it stands: the
// keyword-only statements, which carry no meaning row, so no comment's meaning list.
var meaningListKeywordBodies = []string{"searchQueryBodyReading", "searchBM25QueryBody"}

// meaningListBypasses is each string literal of the Go sources of dir, test files left out, whose
// ranked CTE or whose count of distinct hits reads kinds rather than the comment kind's meaning
// list after it (searchCommentMeaningList), outside the keyword-only bodies, each as the function
// that holds it.
func meaningListBypasses(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	var bypasses []string
	read := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		read++
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Body == nil || slices.Contains(meaningListKeywordBodies, function.Name.Name) {
				continue
			}
			ast.Inspect(function.Body, func(node ast.Node) bool {
				literal, ok := node.(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					return true
				}
				text, err := strconv.Unquote(literal.Value)
				if err != nil {
					return true
				}
				for _, pattern := range []*regexp.Regexp{meaningListRanked, meaningListCount} {
					for _, match := range pattern.FindAllStringSubmatch(text, -1) {
						if match[1] == "kinds" {
							bypasses = append(bypasses, name+": "+function.Name.Name)
						}
					}
				}
				return true
			})
		}
	}
	if read == 0 {
		t.Fatalf("%s holds no Go source to read", dir)
	}
	return bypasses
}

// TestEveryRankedReadsTheCommentList holds every page builder of this package to ranking and
// counting a meaning statement's rows after the comment kind's meaning list, never from kinds
// itself, so a builder a later change adds cannot let a comment take a place of its kind's depth
// once for each arm that finds it, or rank a post of no issue and no document. The keyword-only
// bodies are left out: they carry no meaning row. The guard is run over a fixture source tree too,
// whose page builder ranks kinds, and must find it.
func TestEveryRankedReadsTheCommentList(t *testing.T) {
	t.Parallel()
	if bypasses := meaningListBypasses(t, filepath.Join(moduleRoot, "internal", "dispatch", "api")); len(bypasses) > 0 {
		t.Errorf("these read kinds where they rank or count a meaning statement's rows, not the comment kind's meaning list: %v", bypasses)
	}
	if bypasses := meaningListBypasses(t, filepath.Join("testdata", "meaning_list_bypass")); len(bypasses) != 2 {
		t.Errorf("the guard finds %v in the fixture whose page builder ranks and counts kinds, want its ranked and its count", bypasses)
	}
}
