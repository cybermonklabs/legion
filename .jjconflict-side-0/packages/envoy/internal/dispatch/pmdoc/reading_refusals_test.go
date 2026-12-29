package pmdoc

import (
	"errors"
	"strings"
	"testing"
)

func TestEveryReadingRefusalIsClassed(t *testing.T) {
	t.Parallel()
	wide := "|" + strings.Repeat(" h |", 1001) + "\n|" + strings.Repeat(" - |", 1001) + "\n" + strings.Repeat("| b |\n", 101)
	for _, row := range []struct {
		name, markdown string
		is             error
	}{
		{"block nesting", strings.Repeat("> ", 101) + "deep", nil},
		{"table padding", strings.TrimSuffix(wide, "\n"), ErrTablePadding},
		{"HTML kind 1", "<pre>\nx", ErrBlockHTML},
		{"HTML kind 4", "<!DOCTYPE html\nx", ErrBlockHTML},
		{"HTML kind 4 one ASCII letter", "<!a\nx", ErrBlockHTML},
		{"HTML kind 6", "<div>\nx", ErrBlockHTML},
		{"link reference definition", "[x]: /u", ErrSchema},
		{"code language escape", "```a\\_b\nx\n```", ErrSchema},
		{"unknown typed block", ":::nosuchblock\nx\n:::", ErrSchema},
		{"unclosed typed block", ":::callout{kind=\"note\" title=\"\"}\nx", ErrSchema},
		{"table wider row", "| a |\n| - |\n| b | c |", ErrSchema},
		{"source spelled reference", "[^&auml;]: x\n\nSee [^&AUML;] here.", ErrSchema},
	} {
		t.Run(row.name, func(t *testing.T) {
			fixture := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "A paragraph."}, spliceHTML("\n\n" + row.markdown)}}
			doc := blocksAlone([]*Node{paragraph("intro"), fixture, paragraph("last")})
			markdown, offsets, layout, err := RenderWithLayout(doc)
			if err != nil {
				t.Fatal(err)
			}
			_, wholeErr := ParseRendering(markdown)
			if wholeErr == nil || row.is != nil && !errors.Is(wholeErr, row.is) {
				t.Fatalf("whole parse refused %v; want %v", wholeErr, row.is)
			}
			own := markdown[layout.start(1):layout.ends[1]]
			_, _, _, localErr := readBlockAtItsPlace(own, false, blockStandIns(own, layout.footnoteKeys()))
			if localErr == nil || RefusalClass(localErr) != RefusalClass(wholeErr) {
				t.Fatalf("local refusal %v; whole refusal %v", localErr, wholeErr)
			}
			if _, _, _, ok, cause, _ := layout.AgentSplice(markdown, offsets, changedRuns(3, []int{2}), func(index int) (*Node, error) { return doc.Children[index], nil }); ok || cause != verbatimTextCause {
				t.Errorf("edit beside refusal spliced %t (%q)", ok, cause)
			}
		})
	}
}

func TestAnUnmarkedWholeParseRefusalIsNotAReadbackAdmission(t *testing.T) {
	t.Parallel()
	definition := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "["}, {Type: "text", Text: "x", Marks: []Mark{{Type: "strong"}}}, {Type: "text", Text: "]: /u"}}}
	harmless := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Before "}, spliceHTML("<i>"), {Type: "text", Text: "x"}, spliceHTML("</i>"), {Type: "text", Text: " after."}}}
	doc := blocksAlone([]*Node{definition, harmless})
	markdown, _, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	if layout.holdsFlaggedBlock() {
		t.Fatal("harmless writer was flagged")
	}
	if _, err := ParseRendering(markdown); err == nil {
		t.Fatal("whole parser admitted a link reference definition")
	}
	own := markdown[layout.start(0):layout.ends[0]]
	if _, _, _, err := readBlockAtItsPlace(own, true, ""); err == nil {
		t.Fatal("per-block facts missed the refusal")
	}
	if _, err := ReadBack(doc); err == nil {
		t.Fatal("whole readback admitted the refused document")
	}
}
