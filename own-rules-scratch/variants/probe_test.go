//go:build testhooks

package pmdoc

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

func TestProbeTextlessTasks(t *testing.T) {
	seen := map[string]bool{}
	for _, fx := range append(loadFixtures(t), loadTaskFormNear(t)...) {
		doc, err := Parse(fx.Markdown)
		if err != nil {
			continue
		}
		Walk(doc, func(node *Node) bool {
			if node.Type != "list_item" || len(node.Children) == 0 || node.Children[0].Type != "paragraph" || TextContent(node.Children[0]) != "" {
				return true
			}
			if _, task := attrsOf[ListItemAttrs](node.Attrs.Core).Checked.Get(); !task {
				return true
			}
			first := cloneNode(node.Children[0])
			first.SetID("")
			blocks, _ := first.JSON()
			own, err := Render(&Node{Type: "doc", Children: []*Node{first}})
			line, _ := json.Marshal(map[string]any{"blocks": json.RawMessage(blocks), "own": own, "err": fmt.Sprint(err)})
			if !seen[string(line)] {
				seen[string(line)] = true
				probe(line)
			}
			return true
		})
	}
}

func probe(line []byte) {
	if file, err := os.OpenFile(os.Getenv("CAPTURE")+".probe", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		file.Write(append(line, '\n'))
		file.Close()
	}
}
