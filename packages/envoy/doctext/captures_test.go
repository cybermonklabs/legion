package doctext

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

const (
	githubCasesFile  = "testdata/github_render_cases.json"
	githubStatesFile = "testdata/github_render_states.json"
)

// leavesHiddenTokenOpen is an allowance, not a removal oracle. It reads only an HTML block's
// source and permits later flow bytes when the block ends inside a hidden token. No rendered
// stream, provenance entry or removal result participates in this reading.
func leavesHiddenTokenOpen(raw []byte) bool {
	raw = bytes.Clone(raw)
	tagFilter(raw)
	tokens := html.NewTokenizer(bytes.NewReader(raw))
	open := false
	for {
		kind := tokens.Next()
		if kind == html.ErrorToken {
			return open
		}
		token := tokens.Raw()
		open = false
		if kind == html.CommentToken || kind == html.DoctypeToken {
			if bytes.HasPrefix(token, []byte("<!--")) {
				open = !bytes.HasSuffix(token, []byte("-->")) && !bytes.HasSuffix(token, []byte("--!>"))
			} else {
				open = !bytes.HasSuffix(token, []byte(">"))
			}
		}
		markupInNoscript(tokens, kind)
	}
}

func pageAttributes(t *testing.T, fragment string) []string {
	t.Helper()
	nodes := pageNodes(t, fragment)
	var attributes []string
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		for _, attribute := range node.Attr {
			attributes = append(attributes, attribute.Val)
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	for _, node := range nodes {
		walk(node)
	}
	return attributes
}

func TestVisibleMarkdownGivesTheSourceGitHubsPageReads(t *testing.T) {
	cases := readGitHubRender(t, githubCasesFile)
	stored := make(map[string]githubRow, len(cases.Rows))
	generatedPages := map[string]githubRow{}
	for _, row := range cases.Rows {
		if _, duplicate := stored[row.Name]; duplicate {
			t.Fatalf("duplicate captured Go row %q", row.Name)
		}
		stored[row.Name] = row
		if row.SHA256 != "" {
			if _, duplicate := generatedPages[row.SHA256]; duplicate {
				t.Fatalf("duplicate generated document sha256 %q", row.SHA256)
			}
			generatedPages[row.SHA256] = row
		}
	}
	compareGo := func(name, doc, want string, generated bool) {
		t.Helper()
		row, found := stored[name]
		if generated {
			row, found = generatedPages[fmt.Sprintf("%x", sha256.Sum256([]byte(doc)))]
		}
		if !found {
			t.Errorf("Go row %q has no stored GitHub page", name)
			return
		}
		delete(stored, name)
		if doc != row.Doc {
			t.Errorf("Go row %q and stored document differ: %q, %q", name, doc, row.Doc)
		}
		if want != row.Want {
			t.Errorf("Go row %q and stored exact answer differ: %q, %q", name, want, row.Want)
		}
		if generated && row.Name != name {
			t.Errorf("generated document hash names %q, want %q", row.Name, name)
		}
	}
	for _, row := range exactRows {
		compareGo("exactRows: "+row.name, row.doc, row.want, row.doc == manyCommentsDoc || row.doc == manyOpenersDoc)
	}
	for _, row := range markerRows {
		compareGo("markerRows: "+row.name, row.doc, row.want, false)
	}
	for _, row := range visibleRows {
		compareGo("visibleRows: "+row.shape, row.written, row.shown, false)
	}
	for name := range stored {
		t.Errorf("stored GitHub case %q has no Go row", name)
	}

	states := readGitHubRender(t, githubStatesFile)
	if len(cases.Rows) == 0 || len(states.Rows) == 0 {
		t.Fatal("captured source inventory is empty")
	}
	stateNames := make(map[string]bool, len(states.Rows))
	for _, row := range states.Rows {
		if stateNames[row.Name] {
			t.Errorf("duplicate captured state %q", row.Name)
		}
		stateNames[row.Name] = true
	}
	for _, name := range []string{
		"closed-plain-indentation", "run-on-quote-prefix", "run-on-list-indentation",
		"run-on-plain-indentation", "unclosed-inline-quote", "unclosed-inline-list",
		"unclosed-inline-plain",
	} {
		if !stateNames[name] {
			t.Errorf("prefix boundary %q has no stored GitHub page", name)
		}
	}
	for kind := range cmarkKinds {
		for _, quote := range []string{"double", "single"} {
			name := "kind-" + kind.String() + "-" + quote
			if !stateNames[name] {
				t.Errorf("node kind %s has no %s-quoted capture", kind, quote)
			}
		}
	}
	for _, render := range []githubRender{cases, states} {
		for _, row := range render.Rows {
			t.Run(row.Name, func(t *testing.T) {
				got := VisibleMarkdown(row.Doc)
				if got != row.Want {
					t.Errorf("VisibleMarkdown(%q) = %q, want %q", row.Doc, got, row.Want)
				}
				for _, end := range []string{"\r", "\n"} {
					if strings.Count(got, end) != strings.Count(row.Doc, end) {
						t.Errorf("source line-end %q count changes in %q", end, got)
					}
				}
				page := ""
				if len(row.Markers) > 0 {
					page = pageText(t, row.HTML)
				}
				for _, marker := range row.Markers {
					if strings.Contains(page, marker) != strings.Contains(got, marker) {
						t.Errorf("%s: on GitHub's page %v, in exact source %v", marker, strings.Contains(page, marker), strings.Contains(got, marker))
					}
				}
				var attributes []string
				if len(row.InTag) > 0 {
					attributes = pageAttributes(t, row.HTML)
				}
				for _, held := range row.InTag {
					found := false
					for _, attribute := range attributes {
						found = found || strings.Contains(attribute, held)
					}
					if !found {
						t.Errorf("GitHub's parsed page holds %q in no attribute value", held)
					}
					if !strings.Contains(got, held) {
						t.Errorf("source takes out tag attribute %q", held)
					}
				}
			})
		}
	}
}
