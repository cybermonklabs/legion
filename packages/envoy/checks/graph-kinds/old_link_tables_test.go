package graphkinds

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"testing"
)

var oldLinkTableFiles = map[string]string{
	"cmd/dispatch-seed/report.go":                           "counts the rows of each table that it filled",
	"internal/cipher/identity/github/settings.go":           "the refs of a git repository",
	"internal/cipher/proxy/github_route.go":                 "the refs of a git repository",
	"internal/dispatch/mergewindow/conflicts/gitrepo.go":    "the refs of a git repository",
	"internal/dispatch/mergewindow/conflicts/merge_tree.go": "the refs of a git repository",
	"internal/dispatch/refs/text_links_compare.go":          "compares text_links with the old tables",
	"internal/dispatch/refs/text_links_fill.go":             "copies the old tables into text_links",
	"internal/dispatch/refs/text_links_names.go":            "opens the texts whose rows in the old tables text_links does not have",
	"internal/dispatch/store/row_security_classes.go":       "the rights of each table of the schema",
	"internal/dispatch/store/row_security_direct_posts.go":  "the rights of each table of the schema",
	"internal/dispatch/store/row_security_relationships.go": "the rights of each table of the schema",
	"internal/redact/refusals.go":                           "the refs of a git repository",
}

var (
	oldLinkTable = regexp.MustCompile(`\b(?:block_refs|comment_block_refs|ask_block_refs|graph_edges)\b` +
		`|(?i:\b(?:from|join|into|update|only|table|using|on|truncate)|,)\s+(?:public\.)?refs\b(?:\s+(?:as\s+)?[a-z]\w{0,2}\b|\s*[(;]|\s*$|\s+(?:where|set|group|order|join)\b)` +
		`|\bpublic\.refs\b|^refs$`)
	onlyForTests = regexp.MustCompile(`test/`)
	sqlComment   = regexp.MustCompile(`(?s)--[^\n]*|/\*.*?\*/`)
)

// TestNoStatementNamesAnOldLinkTable fails on each text in the server's code that names a table of
// the links that text_links replaced, or the view over those tables, outside the files that copy and
// compare them: the next release drops them, and a reader of one would fail only then.
func TestNoStatementNamesAnOldLinkTable(t *testing.T) {
	named := map[string]string{}
	eachServerFile(t, func(name string, source []byte) {
		if onlyForTests.MatchString(name) {
			return
		}
		if table := oldLinkTableIn(t, name, source); table != "" {
			named[name] = table
		}
	})
	for _, name := range slices.Sorted(maps.Keys(named)) {
		if oldLinkTableFiles[name] == "" {
			t.Errorf("%s names %q, which the next release drops: read the links of a text from text_links, and the links of every kind from the view graph_ties", name, named[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(oldLinkTableFiles)) {
		if named[name] == "" {
			t.Errorf("%s names no old link table, so take it out of oldLinkTableFiles", name)
		}
	}
}

func TestAnOldLinkTableIsFoundInAStatement(t *testing.T) {
	for source, want := range map[string]string{
		"`select 1 from refs r where r.to_id = $1`":                    "from refs r",
		"`insert into refs (from_kind) values ('ask')`":                "into refs (",
		"`select 1 from issues i, refs r`":                             ", refs r",
		"`delete from public.refs`":                                    "from public.refs",
		"\"select 1\\n\\tfrom refs\\n\\twhere to_id = $1\"":            "from refs\n\twhere",
		"`select 1 from ` + `block_refs`":                              "block_refs",
		"`select 1 from graph_edges g`":                                "graph_edges",
		"\"refs\"":                                                     "refs",
		"`select 1 from text_links l -- once refs r and block_refs\n`": "",
		"`select 1 from graph_ties g`":                                 "",
		"\"cannot read the refs of a commit\"":                         "",
		"`select references_of(1)`":                                    "",
	} {
		if got := oldLinkTableIn(t, "case.go", []byte("package p\n\nvar statement = "+source+"\n")); got != want {
			t.Errorf("%s names %q, want %q", source, got, want)
		}
	}
}

func oldLinkTableIn(t *testing.T, name string, source []byte) (table string) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), name, source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.ImportSpec:
			return false
		case *ast.BasicLit:
			if node.Kind != token.STRING || table != "" {
				return false
			}
			text, err := strconv.Unquote(node.Value)
			if err != nil {
				t.Fatalf("read a text of %s: %v", name, err)
			}
			table = oldLinkTable.FindString(sqlComment.ReplaceAllString(text, ""))
		}
		return true
	})
	return table
}
