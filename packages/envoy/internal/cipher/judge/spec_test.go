// packages/envoy/internal/cipher/judge/spec_test.go
// The extract of a spec document the model is shown: which sections it takes, where each of them
// ends, what it does with a document that has no heading, and the bound on the whole of it. Each
// case states the outline Dispatch's parser reads in its markdown, since the judge reads no
// Markdown itself.
package judge

import (
	"strings"
	"testing"
)

// writtenHeading is one top-level heading as a case states it: its level and words, and line, the
// whole of what the markdown writes for it, both lines of a heading underlined with = or -.
type writtenHeading struct {
	level       int
	words, line string
}

// outlineOf is the outline of markdown whose top-level headings are headings, in order: each is
// placed at the first line after the one before it that starts with what it writes, as the text
// route places a heading at its first byte.
func outlineOf(t *testing.T, markdown string, headings ...writtenHeading) []Heading {
	t.Helper()
	outline := make([]Heading, 0, len(headings))
	at := 0
	for _, heading := range headings {
		offset := lineAt(markdown, heading.line, at)
		if offset < 0 {
			t.Fatalf("%q holds no line %q after byte %d", markdown, heading.line, at)
		}
		outline = append(outline, Heading{Level: heading.level, Words: heading.words, From: offset, To: offset + len(heading.line)})
		at = offset + len(heading.line)
	}
	return outline
}

// lineAt is the offset of the first line of markdown at or after from that starts with line, and
// -1 where none does.
func lineAt(markdown, line string, from int) int {
	for offset := from; offset <= len(markdown); {
		index := strings.Index(markdown[offset:], line)
		if index < 0 {
			return -1
		}
		start := offset + index
		if start == 0 || markdown[start-1] == '\n' {
			return start
		}
		offset = start + 1
	}
	return -1
}

func TestSpecExtractTakesTheSummaryAndTheRequirements(t *testing.T) {
	for _, c := range []struct {
		name     string
		markdown string
		outline  []writtenHeading
		want     string
	}{
		{
			name: "both sections, each to the next heading of level one or two",
			markdown: "# Title\n\n## Summary\n\nIt judges.\n\n## Problem\n\nPeople wait.\n\n" +
				"## Requirements\n\n**R1.** It never denies.\n\n## Verification\n\nElsewhere.\n",
			outline: []writtenHeading{{1, "Title", "# Title"}, {2, "Summary", "## Summary"}, {2, "Problem", "## Problem"},
				{2, "Requirements", "## Requirements"}, {2, "Verification", "## Verification"}},
			want: "## Summary\n\nIt judges.\n\n## Requirements\n\n**R1.** It never denies.",
		},
		{
			name:     "a deeper heading inside a section is more of that section",
			markdown: "## Summary\n\nIt judges.\n\n### How\n\nOnce.\n\n## Design\n\nLater.\n",
			outline:  []writtenHeading{{2, "Summary", "## Summary"}, {3, "How", "### How"}, {2, "Design", "## Design"}},
			want:     "## Summary\n\nIt judges.\n\n### How\n\nOnce.",
		},
		{
			name:     "a heading inside a fenced block is text",
			markdown: "## Requirements\n\n```md\n## Summary\n\nnot a heading\n```\n\nDone.\n\n# End\n",
			outline:  []writtenHeading{{2, "Requirements", "## Requirements"}, {1, "End", "# End"}},
			want:     "## Requirements\n\n```md\n## Summary\n\nnot a heading\n```\n\nDone.",
		},
		{
			name:     "the summary alone",
			markdown: "## Summary\n\nIt judges.\n\n## Problem\n\nPeople wait.\n",
			outline:  []writtenHeading{{2, "Summary", "## Summary"}, {2, "Problem", "## Problem"}},
			want:     "## Summary\n\nIt judges.",
		},
		{
			name:     "the requirements alone",
			markdown: "## Goals\n\nSome.\n\n## Requirements\n\n**R1.** One.\n",
			outline:  []writtenHeading{{2, "Goals", "## Goals"}, {2, "Requirements", "## Requirements"}},
			want:     "## Requirements\n\n**R1.** One.",
		},
		{
			name:     "the first of a repeated heading",
			markdown: "## Summary\n\nFirst.\n\n## Other\n\nx\n\n## Summary\n\nSecond.\n",
			outline:  []writtenHeading{{2, "Summary", "## Summary"}, {2, "Other", "## Other"}, {2, "Summary", "## Summary"}},
			want:     "## Summary\n\nFirst.",
		},
		{
			name:     "a closed heading, and one in another case",
			markdown: "## SUMMARY ##\n\nIt judges.\n\n## requirements\n\n**R1.** One.\n",
			outline:  []writtenHeading{{2, "SUMMARY", "## SUMMARY ##"}, {2, "requirements", "## requirements"}},
			want:     "## SUMMARY ##\n\nIt judges.\n\n## requirements\n\n**R1.** One.",
		},
		{
			name:     "neither heading is the head of the document",
			markdown: "# Title\n\nSome prose and no sections at all.\n",
			outline:  []writtenHeading{{1, "Title", "# Title"}},
			want:     "# Title\n\nSome prose and no sections at all.\n",
		},
		{
			name:     "a level-one Summary is not the section",
			markdown: "# Summary\n\nIt judges.\n",
			outline:  []writtenHeading{{1, "Summary", "# Summary"}},
			want:     "# Summary\n\nIt judges.\n",
		},
		{
			name:     "an empty document",
			markdown: "",
			want:     "",
		},
		{
			name:     "a heading underlined with dashes is a level-two heading",
			markdown: "Summary\n-------\n\nIt judges.\n\nProblem\n-------\n\nPeople wait.\n",
			outline:  []writtenHeading{{2, "Summary", "Summary\n-------"}, {2, "Problem", "Problem\n-------"}},
			want:     "Summary\n-------\n\nIt judges.",
		},
		{
			name:     "a heading's words are read without its emphasis",
			markdown: "## **Summary**\n\nIt judges.\n\n## Problem\n\nPeople wait.\n",
			outline:  []writtenHeading{{2, "Summary", "## **Summary**"}, {2, "Problem", "## Problem"}},
			want:     "## **Summary**\n\nIt judges.",
		},
		{
			name:     "a heading in a list item is no top-level heading and ends no section",
			markdown: "## Summary\n\nIt judges.\n\n- ## Requirements\n\nStill the summary.\n",
			outline:  []writtenHeading{{2, "Summary", "## Summary"}},
			want:     "## Summary\n\nIt judges.\n\n- ## Requirements\n\nStill the summary.",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := specExtract(c.markdown, outlineOf(t, c.markdown, c.outline...)); got != c.want {
				t.Errorf("specExtract = %q\nwant %q", got, c.want)
			}
		})
	}
}

// TestAnEmptyOutlineIsTheHeadOfTheDocument: a present, empty outline says the document has no
// top-level heading, whatever its lines look like, so the extract is the head of the document.
func TestAnEmptyOutlineIsTheHeadOfTheDocument(t *testing.T) {
	const markdown = "<div>\n## Summary\n</div>\n\nProse.\n"
	if got := specExtract(markdown, []Heading{}); got != markdown {
		t.Errorf("specExtract with no heading = %q; want the head of the document, %q", got, markdown)
	}
}

// TestSpecExtractIsCutToItsBound: a spec larger than the bound is cut to it, whichever path it
// came down, so what reaches the model is bounded whatever an agent wrote into the document.
func TestSpecExtractIsCutToItsBound(t *testing.T) {
	long := strings.Repeat("é ", specRunes)
	for _, c := range []struct {
		name     string
		markdown string
		outline  []writtenHeading
	}{
		{"the sections", "## Summary\n\n" + long + "\n\n## Requirements\n\n" + long + "\n",
			[]writtenHeading{{2, "Summary", "## Summary"}, {2, "Requirements", "## Requirements"}}},
		{"a document with neither heading", long, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			if runes := len([]rune(specExtract(c.markdown, outlineOf(t, c.markdown, c.outline...)))); runes != specRunes {
				t.Errorf("the extract is %d runes; want it cut to %d", runes, specRunes)
			}
		})
	}
}

// TestCheckOutlineRefusesRangesThatDoNotIndexTheMarkdown: a heading past the end of the markdown,
// one that ends before it starts, and one that starts before the heading before it ends are each
// refused, and an outline of headings in order inside the markdown is not.
func TestCheckOutlineRefusesRangesThatDoNotIndexTheMarkdown(t *testing.T) {
	const markdown = "## Summary\n\nIt judges.\n\n## Requirements\n\nOne.\n"
	held := outlineOf(t, markdown, writtenHeading{2, "Summary", "## Summary"}, writtenHeading{2, "Requirements", "## Requirements"})
	if err := checkOutline(markdown, held); err != nil {
		t.Fatalf("checkOutline(%+v) = %v; want the outline taken", held, err)
	}
	if err := checkOutline(markdown, []Heading{}); err != nil {
		t.Fatalf("checkOutline of no heading = %v; want it taken", err)
	}
	for _, c := range []struct {
		name    string
		outline []Heading
	}{
		{"past the end", []Heading{{Level: 2, Words: "Summary", From: 0, To: len(markdown) + 1}}},
		{"ending before it starts", []Heading{{Level: 2, Words: "Summary", From: 10, To: 4}}},
		{"starting before its start", []Heading{{Level: 2, Words: "Summary", From: -1, To: 4}}},
		{"out of order", []Heading{held[1], held[0]}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := checkOutline(markdown, c.outline); err == nil {
				t.Errorf("checkOutline(%+v) took it; want a refusal", c.outline)
			}
		})
	}
}
