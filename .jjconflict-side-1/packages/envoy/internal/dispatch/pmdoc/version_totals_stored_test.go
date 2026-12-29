package pmdoc

import (
	"reflect"
	"testing"
)

func TestVersionTotalsDeltaKeepsAndRemovesStoredExceptions(t *testing.T) {
	t.Parallel()
	before, err := Parse("First.\n\nAnnotated.\n\nLast.\n")
	if err != nil { t.Fatal(err) }
	ensureBlockIDs(before,counterBlockIDs())
	before.Children[1].Attrs.carried = carriedAttrs{"futureAnnotation":"editor value"}
	oldMarkdown, _, oldLayout := measuredReadbackLayout(t,before)
	oldTotals, held := oldLayout.DocumentTotals()
	if !held || len(oldTotals.Stored)!=1 { t.Fatal("fixture lost stored exception facts") }
	version, held := oldLayout.VersionBlocks(oldMarkdown)
	if !held { t.Fatal("fixture has no version blocks") }
	for _, row := range []struct {
		name string
		after *Node
		runs []BlockRun
	}{
		{"kept exception shifts right", &Node{Type:"doc",Children:append([]*Node{paragraph("Inserted.")},before.Children...)}, []BlockRun{{Edit:BlockInserted,Blocks:1},{Edit:BlockKept,Blocks:3}}},
		{"removed exception", &Node{Type:"doc",Children:[]*Node{before.Children[0],before.Children[2]}}, []BlockRun{{Edit:BlockKept,Blocks:1},{Edit:BlockDeleted,Blocks:1},{Edit:BlockKept,Blocks:1}}},
		{"replacement at colliding ordinal", &Node{Type:"doc",Children:[]*Node{paragraph("Inserted."),before.Children[0],paragraph("Replacement."),before.Children[2]}}, []BlockRun{{Edit:BlockInserted,Blocks:1},{Edit:BlockKept,Blocks:1},{Edit:BlockChanged,Blocks:1},{Edit:BlockKept,Blocks:1}}},
	} {
		t.Run(row.name,func(t *testing.T){
			markdown, _, layout, err := RenderWithLayout(row.after)
			if err != nil { t.Fatal(err) }
			read := func(index int)(*Node,error){ return row.after.Children[index],nil }
			derived,cause := layout.WithTotalsSince(markdown,read,version,oldTotals,row.runs,func(ordinal int)(string,bool){ from,length:=version.Cut(ordinal); return oldMarkdown[from:from+length],true })
			if cause!="" { t.Fatalf("delta declined: %s",cause) }
			_,_,fresh := measuredReadbackLayout(t,row.after)
			want,ok := fresh.DocumentTotals()
			got,held := derived.DocumentTotals()
			if !ok || !held || !reflect.DeepEqual(got,want) { t.Fatalf("derived=%+v fresh=%+v",got,want) }
			if !reflect.DeepEqual(oldTotals.Stored[0].Misreads,oldLayout.measurements().at(1).stored.reading().Misreads) { t.Fatal("delta mutated its stored source") }
		})
	}
}
