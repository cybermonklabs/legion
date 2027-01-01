//go:build testhooks

package apitest

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

type Placement struct {
	Quote       string
	Orphaned    bool
	Block       *string
	AnchorBlock string
}

func RequirePlacement(t *testing.T, when string, anchor *model.Anchor, position model.AnchorPosition, want Placement) {
	t.Helper()
	if anchor == nil {
		t.Errorf("%s: the read gives no anchor, want %s", when, DescribePlacement(want))
		return
	}
	seen := Placement{Quote: anchor.Quote, Orphaned: anchor.Orphaned, Block: anchor.BlockID}
	if position.AnchorBlock != nil {
		seen.AnchorBlock = position.AnchorBlock.ID
	}
	if DescribePlacement(seen) != DescribePlacement(want) {
		t.Errorf("%s: the read gives %s, want %s", when, DescribePlacement(seen), DescribePlacement(want))
	}
	if position.AnchorBlockError != "" {
		t.Errorf("%s: the read answers anchor_block_error %q, so it could not read the document",
			when, position.AnchorBlockError)
	}
}

func DescribePlacement(want Placement) string {
	block := "null"
	if want.Block != nil {
		block = strconv.Quote(*want.Block)
	}
	return fmt.Sprintf("quote %q orphaned %t block_id %s anchor_block %q",
		want.Quote, want.Orphaned, block, want.AnchorBlock)
}

func CalloutHolding(id, text string) string {
	return ":::callout{#" + id + " kind=\"note\" title=\"T\"}\n" + text + "\n:::"
}

func SplitPeerBlock(tree *pmdoc.Node, word, secondID string) error {
	index, block, err := PeerBlock(tree, word)
	if err != nil {
		return err
	}
	before, after, err := cutRuns(block.Children, word)
	if err != nil {
		return err
	}
	first := &pmdoc.Node{Type: block.Type, Attrs: block.Attrs, Children: before}
	TrimRunEnd(first)
	second := &pmdoc.Node{Type: block.Type, Attrs: block.Attrs, Children: after}
	if secondID == "" {
		second.Attrs.BlockID = pmdoc.Attr[string]{}
	} else {
		second.SetID(secondID)
	}
	ReplaceChild(tree, index, first, second)
	return nil
}

func cutRuns(children []*pmdoc.Node, word string) ([]*pmdoc.Node, []*pmdoc.Node, error) {
	for index, run := range children {
		at := strings.Index(run.Text, word)
		if run.Type != "text" || at < 0 {
			continue
		}
		before := append([]*pmdoc.Node{}, children[:index]...)
		if at > 0 {
			before = append(before, &pmdoc.Node{Type: run.Type, Text: run.Text[:at], Marks: run.Marks})
		}
		after := []*pmdoc.Node{{Type: run.Type, Text: run.Text[at:], Marks: run.Marks}}
		return before, append(after, children[index+1:]...), nil
	}
	return nil, nil, fmt.Errorf("no text run of the block holds %q", word)
}

func ReplaceChild(tree *pmdoc.Node, index int, nodes ...*pmdoc.Node) {
	children := append([]*pmdoc.Node{}, tree.Children[:index]...)
	children = append(children, nodes...)
	tree.Children = append(children, tree.Children[index+1:]...)
}

func TrimRunEnd(block *pmdoc.Node) {
	for len(block.Children) > 0 {
		last := block.Children[len(block.Children)-1]
		if last.Type != "text" {
			return
		}
		last.Text = strings.TrimRight(last.Text, " ")
		if last.Text != "" {
			return
		}
		block.Children = block.Children[:len(block.Children)-1]
	}
}

func PeerBlock(tree *pmdoc.Node, word string) (int, *pmdoc.Node, error) {
	for index, block := range tree.Children {
		if strings.Contains(BlockText(block), word) {
			return index, block, nil
		}
	}
	return -1, nil, fmt.Errorf("no top-level block holds %q", word)
}

func BlockText(block *pmdoc.Node) string {
	text := ""
	pmdoc.Walk(block, func(node *pmdoc.Node) bool {
		text += node.Text
		return true
	})
	return text
}

func DropPeerBlock(tree *pmdoc.Node, word string) error {
	index, _, err := PeerBlock(tree, word)
	if err != nil {
		return err
	}
	tree.Children = append(tree.Children[:index:index], tree.Children[index+1:]...)
	return nil
}

func JoinPeerBlock(tree *pmdoc.Node, word, before string) error {
	_, kept, err := PeerBlock(tree, before)
	if err != nil {
		return err
	}
	index, joined, err := PeerBlock(tree, word)
	if err != nil {
		return err
	}
	kept.Children = append(kept.Children, &pmdoc.Node{Type: "text", Text: " "})
	kept.Children = append(kept.Children, joined.Children...)
	tree.Children = append(tree.Children[:index:index], tree.Children[index+1:]...)
	return nil
}

func MovePeerMark(tree *pmdoc.Node, word, into string) error {
	index, block, err := PeerBlock(tree, word)
	if err != nil {
		return err
	}
	var marked *pmdoc.Node
	for _, child := range block.Children {
		if marked == nil && child.Type == "text" && len(child.Marks) > 0 {
			marked = child
		}
	}
	if marked == nil {
		return fmt.Errorf("the block holding %q holds no marked run", word)
	}
	tree.Children = append(tree.Children[:index:index], tree.Children[index+1:]...)
	_, target, err := PeerBlock(tree, into)
	if err != nil {
		return err
	}
	target.Children = append(target.Children, &pmdoc.Node{Type: "text", Text: " "}, marked)
	return nil
}

func RepeatPeerBlockID(tree *pmdoc.Node, word, id string) error {
	_, block, err := PeerBlock(tree, word)
	if err != nil {
		return err
	}
	block.SetID(id)
	return nil
}
