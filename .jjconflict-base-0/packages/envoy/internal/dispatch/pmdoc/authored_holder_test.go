package pmdoc

import (
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestAuthoredTextIncludesNestedBlocksOfSelectedHolder(t *testing.T) {
	t.Parallel()
	tree, err := ParseWithBlockIDs("> Inside.\n\nOutside.\n", counterBlockIDs())
	if err != nil {
		t.Fatal(err)
	}
	tree.Children[0].Attrs.BlockID = Some("holder")
	tree.Children[0].Children[0].Attrs.BlockID = Some("inner")
	tree.Children[1].Attrs.BlockID = Some("outside")
	doc := crdt.New(crdt.WithClientID(1))
	fragment := doc.GetXmlFragment("prosemirror")
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return Update(txn, fragment, tree) }); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, only, want string
	}{
		{name: "top-level holder", only: "holder", want: "inner"},
		{name: "nested block", only: "inner", want: "inner"},
		{name: "unknown holder", only: "missing"},
	} {
		got, err := AuthoredTextRuns(fragment, 1, 0, map[string]struct{}{row.only: {}})
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if row.want == "" {
			if len(got) != 0 {
				t.Fatalf("%s: unknown holder included text: %v", row.name, got)
			}
			continue
		}
		if len(got) != 1 || len(got[row.want]) == 0 {
			t.Fatalf("%s: selected %q gave %v; want only %q", row.name, row.only, got, row.want)
		}
		var clocks uint64
		for _, run := range got[row.want] {
			clocks += run.To - run.From
		}
		if clocks != 7 {
			t.Fatalf("%s: selected holder contains %d text clocks, want seven for Inside.", row.name, clocks)
		}
	}
}
