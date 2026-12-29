package pmdoc

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func TestCarriedTotalsEqualMeasuredBlocks(t *testing.T) {
	t.Parallel()
	tree, err := Parse("Intro.\n\n- [ ] Work\n- [x] Done\n\n| A | B |\n| --- | --- |\n| One | Two |\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	read := func(index int) (*Node, error) { return tree.Children[index], nil }
	owned, err := layout.Schema().MeasureOwnedTotals(layout, markdown, read)
	if err != nil {
		t.Fatal(err)
	}
	got, held := owned.DocumentTotals()
	if !held || got.Blocks != 3 || got.Tasks != 2 || got.Checked != 1 || len(owned.partial.blocks) != 0 {
		t.Fatalf("owned totals=%+v held=%t", got, held)
	}
	if err := layout.MeasureBlocks(markdown, read); err != nil {
		t.Fatal(err)
	}
	want, held := layout.DocumentTotals()
	if !held || !reflect.DeepEqual(got, want) {
		t.Fatalf("owned=%+v measured=%+v held=%t", got, want, held)
	}
	copy := owned.ForEdit()
	if err := copy.MeasureBlock(markdown, 0, tree.Children[0]); err != nil {
		t.Fatal(err)
	}
	if len(owned.partial.blocks) != 0 || len(copy.partial.blocks) != 1 {
		t.Fatal("one edit changed another rendering's measured blocks")
	}
	if _, err := owned.Schema().MeasureOwnedTotals(owned, markdown+"wrong", read); !errors.Is(err, ErrSchema) {
		t.Fatalf("wrong rendering=%v", err)
	}
}

func TestCarriedTotalsRefuseIncompleteCoverage(t *testing.T) {
	t.Parallel()
	tree, err := Parse("One.\n\nTwo.\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	measured, err := layout.WithMeasuredTotals(markdown, func(index int) (*Node, error) { return tree.Children[index], nil })
	if err != nil {
		t.Fatal(err)
	}
	totals, held := measured.DocumentTotals()
	if !held {
		t.Fatal("fixture has no totals")
	}
	bad := totals.clone()
	bad.Blocks++
	if layout.WithDocumentTotals(bad).HoldsDocumentTotals() {
		t.Fatal("another rendering's block count was accepted")
	}
	bad = totals.clone()
	bad.Since = nil
	if layout.WithDocumentTotals(bad).HoldsDocumentTotals() {
		t.Fatal("totals without schema coverage were accepted")
	}
	bad = totals.clone()
	bad.Tasks = -1
	if layout.WithDocumentTotals(bad).HoldsDocumentTotals() {
		t.Fatal("negative stored counts were accepted")
	}
}

func TestDocumentTotalsRetainStoredExceptionsAndIsolateCopies(t *testing.T) {
	t.Parallel()
	tree, err := Parse("First.\n\nSecond.\n")
	if err != nil {
		t.Fatal(err)
	}
	tree.Children[1].SetID("annotated")
	tree.Children[1].Attrs.carried = carriedAttrs{"futureAnnotation": "editor value"}
	markdown, _, layout := measuredReadbackLayout(t, tree)
	totals, held := layout.DocumentTotals()
	if !held || totals.StoredVersion != 1 || len(totals.Stored) != 1 || totals.Stored[0].Block != 1 {
		t.Fatalf("incomplete stored facts: held=%t totals=%+v", held, totals)
	}
	differences := totals.Stored[0].Misreads
	if len(differences) != 1 || differences[0].ID != "annotated" || differences[0].Differs == "" || differences[0].Kind == "" {
		t.Fatalf("stored differences=%+v", differences)
	}
	cloned := totals.clone()
	cloned.Stored[0].Misreads[0].ID = "changed"
	if totals.Stored[0].Misreads[0].ID != "annotated" {
		t.Fatal("cloning totals shared the stored differences")
	}
	raw, err := json.Marshal(totals)
	if err != nil {
		t.Fatal(err)
	}
	var decoded DocumentTotals
	if err := json.Unmarshal(raw, &decoded); err != nil || !reflect.DeepEqual(decoded, totals) || !decoded.valid() {
		t.Fatalf("stored JSON round trip differs: %v %+v", err, decoded)
	}
	unmeasuredMarkdown, _, unmeasured, err := RenderWithLayout(tree)
	if err != nil || unmeasuredMarkdown != markdown {
		t.Fatalf("unmeasured rendering: %v", err)
	}
	heldLayout := unmeasured.WithDocumentTotals(decoded)
	again, ok := heldLayout.DocumentTotals()
	if !ok || !reflect.DeepEqual(again.Stored, totals.Stored) {
		t.Fatal("attaching stored totals lost exception facts")
	}
	again.Stored[0].Misreads[0].Kind = "changed"
	last, _ := heldLayout.DocumentTotals()
	if last.Stored[0].Misreads[0].Kind != totals.Stored[0].Misreads[0].Kind {
		t.Fatal("reading totals exposed the retained exception slice")
	}
}

func TestDocumentTotalsRejectIncompleteStoredExceptionFacts(t *testing.T) {
	t.Parallel()
	base := DocumentTotals{Blocks: 2, Written: 2, Reads: 2, Since: []SinceBlocks{{Since: 1, Blocks: 2}}, StoredVersion: 1}
	if !base.valid() {
		t.Fatal("plain complete totals are invalid")
	}
	for _, row := range []struct {
		name string
		mutate func(*DocumentTotals)
	}{
		{"legacy counts without exception completeness", func(totals *DocumentTotals) { totals.StoredVersion = 0 }},
		{"future exception format", func(totals *DocumentTotals) { totals.StoredVersion = 2 }},
		{"out-of-range block", func(totals *DocumentTotals) { totals.Stored = []StoredBlockReading{{Block: 2, Spreads: []string{"a"}}} }},
		{"repeated block", func(totals *DocumentTotals) { totals.Stored = []StoredBlockReading{{Block: 1, Spreads: []string{"a"}}, {Block: 1, Spreads: []string{"b"}}}; totals.Spreading = 2 }},
		{"empty exceptional record", func(totals *DocumentTotals) { totals.Stored = []StoredBlockReading{{Block: 1}} }},
		{"missing spread facts", func(totals *DocumentTotals) { totals.Spreading = 1 }},
		{"unaccounted spread facts", func(totals *DocumentTotals) { totals.Stored = []StoredBlockReading{{Block: 1, Spreads: []string{"a"}}} }},
		{"missing difference kind", func(totals *DocumentTotals) { totals.Stored = []StoredBlockReading{{Block: 1, Misreads: []StoredReadingDifference{{ID: "a", Differs: "custom attr"}}}} }},
	} {
		t.Run(row.name, func(t *testing.T) {
			totals := base.clone()
			row.mutate(&totals)
			if totals.valid() {
				t.Fatalf("incomplete stored facts were accepted: %+v", totals)
			}
		})
	}
}
