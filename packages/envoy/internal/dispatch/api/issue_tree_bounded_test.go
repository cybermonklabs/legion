package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func TestIssueTreePreparationChargesEveryRepeatedTree(t *testing.T) {
	t.Parallel()
	const text = "A **shared** title & value."
	newNode := func() displaymodel.IssueTreeNode {
		return displaymodel.IssueTreeNode{
			Kind: "risk", ID: "repeated", Text: text,
			Attributes: map[string]string{"heading": text, "early_warning": text, "prevention": text},
			Parent:     &displaymodel.IssueTreeParent{Kind: "issue", ID: "TREE-1", FirstLine: text},
			Child:      &displaymodel.IssueChild{Key: "TREE-2", Title: text, Blockers: []displaymodel.IssueBlocker{{Key: "TREE-3", Title: text}}},
		}
	}
	plain := newNode()
	plainJSON, err := json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	tree := pmdoc.DisplayJSON(text, pmdoc.DisplayLatest)
	want := newNode()
	want.TextTree = displaymodel.DisplayTree(tree)
	want.Parent.FirstLineTree = displaymodel.DisplayTree(tree)
	want.Child.TitleTree = displaymodel.DisplayTree(tree)
	want.Child.Blockers[0].TitleTree = displaymodel.DisplayTree(tree)
	want.AttributeTrees = map[string]displaymodel.DisplayTree{}
	for _, field := range []string{"heading", "early_warning", "prevention"} {
		want.AttributeTrees[field] = displaymodel.DisplayTree(tree)
	}
	encoded, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	exact := len(plainJSON) + 7*len(tree) + len(`,"text_tree":`) + len(`,"first_line_tree":`) + 2*len(`,"title_tree":`) +
		len(`,"attribute_trees":{"heading":,"early_warning":,"prevention":}`)
	if len(encoded) != exact {
		t.Fatalf("wire accounting: got %d, want independently framed %d", len(encoded), exact)
	}
	source := issueTreeTextSource{trees: true}
	got := newNode()
	if err := source.Prepare(t.Context(), &got, exact); err != nil {
		t.Fatalf("exact fit: %v", err)
	}
	actual, err := json.Marshal(got)
	if err != nil || !bytes.Equal(actual, encoded) {
		t.Fatalf("prepared tree = %s, err %v; want %s", actual, err, encoded)
	}
	short := newNode()
	if err := source.Prepare(t.Context(), &short, exact-1); !errors.Is(err, issuetree.ErrNodeTooLarge) {
		t.Fatalf("one byte short: %v, want ErrNodeTooLarge", err)
	}
}

func TestBoundedBlockTreeKeepsFootnotesAtTheFinalTreeBudget(t *testing.T) {
	t.Parallel()
	const block = ":::requirement{#r}\nRead the note[^a\\]b].\n:::"
	labels := make([]string, 32)
	var definitions strings.Builder
	for index := range labels {
		var label strings.Builder
		for bit := range 5 {
			if index&(1<<bit) == 0 {
				label.WriteByte('a')
			} else {
				label.WriteByte('A')
			}
		}
		labels[index] = label.String()
		fmt.Fprintf(&definitions, "\n\n[^%s]: Definition %d.", labels[index], index)
	}
	for _, test := range []struct {
		name, document, markdown, blockID string
		wantLabels                        []string
	}{
		{name: "called", document: block + "\n\n[^a\\]b]: The indexed definition.", markdown: block, blockID: "r", wantLabels: []string{"a]b"}},
		{name: "written", document: "Read the note[^aaaaa]." + definitions.String(), markdown: "Read the note[^aaaaa].", blockID: "absent", wantLabels: labels},
	} {
		t.Run(test.name, func(t *testing.T) {
			parsed, err := readFootnoteParse(test.document, true, true)
			if err != nil {
				t.Fatal(err)
			}
			sources := footnotesCalledIn(parsed, map[int]drawnText{
				0: {block: refs.DocumentBlock{BlockID: test.blockID}, text: test.markdown},
			})
			source := sources[0]
			if !slices.Equal(source.labels, test.wantLabels) {
				t.Fatalf("source labels = %q, want %q", source.labels, test.wantLabels)
			}
			source.piece = true
			markdown := pmdoc.PieceMarkdown(test.markdown)
			augmented := pmdoc.WithStandInDefinitions(markdown, source.labels)
			want, stripped := withoutStandInDefinitions(pmdoc.DisplayJSON(augmented, pmdoc.DisplayLatest), len(source.labels))
			if !stripped {
				t.Fatal("the existing reading did not remove its trailing stand-ins")
			}
			if test.name == "written" && len(augmented) <= len(want) {
				t.Fatalf("temporary source = %d bytes, final tree = %d; want source larger than final allowance", len(augmented), len(want))
			}
			got, fits := boundedBlockTree(pmdoc.DisplayLatest, test.markdown, source, len(want))
			if !fits || !bytes.Equal(got, want) {
				t.Fatalf("exact final fit = %s, fits %v; want unchanged %s", got, fits, want)
			}
			if got, fits := boundedBlockTree(pmdoc.DisplayLatest, test.markdown, source, len(want)-1); fits || got != nil {
				t.Fatalf("one byte short = %s, fits %v; want refusal", got, fits)
			}
			requireFootnotedTree(t, test.name, want, &footnotedReference{label: test.wantLabels[0], follows: "Read the note"}, "Read the note", ".")
		})
	}
	t.Run("fallback", func(t *testing.T) {
		const markdown = "An open fence keeps the synthetic definitions inside its code.\n\n```"
		source := blockTreeSource{labels: []string{"a]b"}, piece: true}
		piece := pmdoc.PieceMarkdown(markdown)
		augmented := pmdoc.DisplayJSON(pmdoc.WithStandInDefinitions(piece, source.labels), pmdoc.DisplayLatest)
		if _, stripped := withoutStandInDefinitions(augmented, len(source.labels)); stripped {
			t.Fatal("the open fence unexpectedly exposed trailing synthetic definition nodes")
		}
		want := pmdoc.DisplayJSON(piece, pmdoc.DisplayLatest)
		got, fits := boundedBlockTree(pmdoc.DisplayLatest, markdown, source, len(want))
		if !fits || !bytes.Equal(got, want) {
			t.Fatalf("fallback exact fit = %s, fits %v; want unchanged %s", got, fits, want)
		}
		if got, fits := boundedBlockTree(pmdoc.DisplayLatest, markdown, source, len(want)-1); fits || got != nil {
			t.Fatalf("fallback one byte short = %s, fits %v; want refusal", got, fits)
		}
	})
}
