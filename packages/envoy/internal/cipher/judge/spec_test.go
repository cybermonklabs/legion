// packages/envoy/internal/cipher/judge/spec_test.go
// The extract of a spec document the model is shown: which sections it takes, where each of them
// ends, what it does with a document that has neither heading, and the bound on the whole of it;
// and the fenced code blocks a section runs through, on the table goldmark and Dispatch's web
// markdown engine read too.
package judge

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

func TestSpecExtractTakesTheSummaryAndTheRequirements(t *testing.T) {
	for _, c := range []struct {
		name     string
		markdown string
		want     string
	}{
		{
			name: "both sections, each to the next heading of level one or two",
			markdown: "# Title\n\n## Summary\n\nIt judges.\n\n## Problem\n\nPeople wait.\n\n" +
				"## Requirements\n\n**R1.** It never denies.\n\n## Verification\n\nElsewhere.\n",
			want: "## Summary\n\nIt judges.\n\n## Requirements\n\n**R1.** It never denies.",
		},
		{
			name:     "a deeper heading inside a section is more of that section",
			markdown: "## Summary\n\nIt judges.\n\n### How\n\nOnce.\n\n## Design\n\nLater.\n",
			want:     "## Summary\n\nIt judges.\n\n### How\n\nOnce.",
		},
		{
			name:     "a heading inside a fenced block is text",
			markdown: "## Requirements\n\n```md\n## Summary\n\nnot a heading\n```\n\nDone.\n\n# End\n",
			want:     "## Requirements\n\n```md\n## Summary\n\nnot a heading\n```\n\nDone.",
		},
		{
			name:     "the summary alone",
			markdown: "## Summary\n\nIt judges.\n\n## Problem\n\nPeople wait.\n",
			want:     "## Summary\n\nIt judges.",
		},
		{
			name:     "the requirements alone",
			markdown: "## Goals\n\nSome.\n\n## Requirements\n\n**R1.** One.\n",
			want:     "## Requirements\n\n**R1.** One.",
		},
		{
			name:     "the first of a repeated heading",
			markdown: "## Summary\n\nFirst.\n\n## Other\n\nx\n\n## Summary\n\nSecond.\n",
			want:     "## Summary\n\nFirst.",
		},
		{
			name:     "a closed heading, and one in another case",
			markdown: "## SUMMARY ##\n\nIt judges.\n\n## requirements\n\n**R1.** One.\n",
			want:     "## SUMMARY ##\n\nIt judges.\n\n## requirements\n\n**R1.** One.",
		},
		{
			name:     "neither heading is the head of the document",
			markdown: "# Title\n\nSome prose and no sections at all.\n",
			want:     "# Title\n\nSome prose and no sections at all.\n",
		},
		{
			name:     "a level-one Summary is not the section",
			markdown: "# Summary\n\nIt judges.\n",
			want:     "# Summary\n\nIt judges.\n",
		},
		{
			name:     "an empty document",
			markdown: "",
			want:     "",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := specExtract(c.markdown); got != c.want {
				t.Errorf("specExtract = %q\nwant %q", got, c.want)
			}
		})
	}
}

// TestSpecExtractIsCutToItsBound: a spec larger than the bound is cut to it, whichever path it
// came down, so what reaches the model is bounded whatever an agent wrote into the document.
func TestSpecExtractIsCutToItsBound(t *testing.T) {
	long := strings.Repeat("é ", specRunes)
	for _, c := range []struct{ name, markdown string }{
		{"the sections", "## Summary\n\n" + long + "\n\n## Requirements\n\n" + long + "\n"},
		{"a document with neither heading", long},
	} {
		t.Run(c.name, func(t *testing.T) {
			if runes := len([]rune(specExtract(c.markdown))); runes != specRunes {
				t.Errorf("the extract is %d runes; want it cut to %d", runes, specRunes)
			}
		})
	}
}

// fenceRow is one row of testdata/fences.json, the one table of fenced code blocks that
// specSection, goldmark and Dispatch's web markdown engine are each held to
// (packages/dispatch/web/src/features/refs/judge-fences.test.ts reads it too): a document, the
// text of each of its headings of level 1 or 2, in order, and the Summary and Requirements
// sections specSection gives for it, "" where it holds none.
type fenceRow struct {
	Name     string   `json:"name"`
	Markdown string   `json:"markdown"`
	Headings []string `json:"headings"`
	Want     struct {
		Summary      string `json:"Summary"`
		Requirements string `json:"Requirements"`
	} `json:"want"`
}

// fenceRowNames are the rows the table must hold: the seven R4 of the issue's spec names, as it
// names them, then a closer CommonMark 0.31.2 takes with tabs after it and an opener it refuses.
var fenceRowNames = []string{
	"a tilde line inside a backtick fence",
	"a shorter backtick line inside a longer fence",
	"a closing line with text after it",
	"a fence with an info string",
	"a line of 4 spaces and three backticks",
	"an unclosed fence",
	"a heading after a closed fence",
	"a closing line with tabs after it",
	"a backtick in a backtick opener's info string",
}

// fenceTable is the rows of testdata/fences.json, refusing a member no row has.
func fenceTable(t *testing.T) []fenceRow {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "fences.json"))
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var rows []fenceRow
	if err := decoder.Decode(&rows); err != nil {
		t.Fatalf("read testdata/fences.json: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("testdata/fences.json holds no row")
	}
	return rows
}

// TestTheFenceTableHoldsEveryNamedRow: the table holds each row fenceRowNames names, once.
func TestTheFenceTableHoldsEveryNamedRow(t *testing.T) {
	held := map[string]int{}
	for _, row := range fenceTable(t) {
		held[row.Name]++
	}
	for _, name := range fenceRowNames {
		if held[name] == 0 {
			t.Errorf("testdata/fences.json holds no row %q", name)
		}
	}
	for name, rows := range held {
		if rows > 1 {
			t.Errorf("testdata/fences.json holds %d rows named %q, want one", rows, name)
		}
	}
}

// TestSpecSectionMatchesTheFenceTable: on each row of the table, specSection gives the row's
// Summary and Requirements sections, so a section runs through a fenced code block as CommonMark
// 0.31.2 reads one (§4.5), and a heading inside it is text.
func TestSpecSectionMatchesTheFenceTable(t *testing.T) {
	for _, row := range fenceTable(t) {
		t.Run(row.Name, func(t *testing.T) {
			for _, section := range []struct{ heading, want string }{
				{summaryHeading, row.Want.Summary},
				{requirementsHeading, row.Want.Requirements},
			} {
				if got := specSection(row.Markdown, section.heading); got != section.want {
					t.Errorf("specSection(%q) = %q\nwant %q", section.heading, got, section.want)
				}
			}
		})
	}
}

// TestTheFenceTableAgreesWithGoldmark: on each row of the table, goldmark, the CommonMark parser
// Dispatch's server reads markdown with, finds the row's headings of level 1 and 2, in order, so
// the table says where each fenced code block ends as a CommonMark parser does.
func TestTheFenceTableAgreesWithGoldmark(t *testing.T) {
	markdown := goldmark.New()
	for _, row := range fenceTable(t) {
		t.Run(row.Name, func(t *testing.T) {
			source := []byte(row.Markdown)
			var headings []string
			if err := ast.Walk(markdown.Parser().Parse(text.NewReader(source)), func(node ast.Node, entering bool) (ast.WalkStatus, error) {
				if heading, ok := node.(*ast.Heading); ok && entering && heading.Level <= 2 {
					headings = append(headings, strings.TrimSpace(string(heading.Lines().Value(source))))
				}
				return ast.WalkContinue, nil
			}); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(headings, row.Headings) {
				t.Errorf("goldmark reads the headings of level 1 and 2 %q, want %q", headings, row.Headings)
			}
		})
	}
}
