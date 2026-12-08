package doctext

import (
	"os"
	"testing"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

func TestEveryNodeKindHasItsCmarkMarkup(t *testing.T) {
	source, err := os.ReadFile("testdata/every_node_kind.md")
	if err != nil {
		t.Fatal(err)
	}
	root := markdown.Parser().Parse(text.NewReader(source))
	seen := map[ast.NodeKind]bool{}
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering {
			kind := node.Kind()
			seen[kind] = true
			if _, ok := cmarkKinds[kind]; !ok {
				t.Errorf("node kind %s has no cmark markup and source-owner row", kind)
			}
		}
		return ast.WalkContinue, nil
	})
	for kind, row := range cmarkKinds {
		if !seen[kind] {
			t.Errorf("cmark markup row %s has no node in every_node_kind.md", kind)
		}
		if row.markup == "" || row.owner == "" {
			t.Errorf("cmark markup row %s lacks its markup or source-owner rule", kind)
		}
	}
}
