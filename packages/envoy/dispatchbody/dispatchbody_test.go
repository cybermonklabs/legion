package dispatchbody

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
)

// theDecisionBlock is an ask block as a writer writes one into a body: a question and its
// options inside an `ask` directive, which the reader draws a decision card for and nobody can
// answer where it stands.
const theDecisionBlock = ":::ask{urgency=\"med\"}\n" +
	"Which transport should we expose?\n\n- REST: the platform's own\n- gRPC: streaming\n:::"

// A caller outside this module refuses its own caller differently for an ask block than for
// a bound — the text is not too long, and shortening it changes nothing — so it must read the
// two apart. IsDecisionBlock answers the ask block alone: not a block over the unit bound,
// not a body of more blocks than the count bound, not a body Dispatch takes, and not the nil
// Check answers that one with.
func TestIsDecisionBlockAnswersTheDecisionBlockRefusalAlone(t *testing.T) {
	for _, tc := range []struct {
		name              string
		body              string
		refused, decision bool
	}{
		{"a body holding an ask block", "Lead text.\n\n" + theDecisionBlock + "\n", true, true},
		{"a body whose one block passes the unit bound", strings.Repeat("x", BlockUnits+1), true, false},
		{"a body of one block more than the count bound", strings.TrimSuffix(strings.Repeat("y\n\n", ItemBlocks+1), "\n\n"), true, false},
		{"a body Dispatch takes", "Lead text.\n\n- REST: the platform's own\n- gRPC: streaming\n", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Check(tc.body)
			if (err != nil) != tc.refused {
				t.Fatalf("Check = %v, want refused %t", err, tc.refused)
			}
			if got := IsDecisionBlock(err); got != tc.decision {
				t.Fatalf("IsDecisionBlock(%v) = %t, want %t", err, got, tc.decision)
			}
		})
	}
	if IsDecisionBlock(nil) {
		t.Fatal("IsDecisionBlock(nil) = true, want false: no error is no refusal")
	}
}

// The refusal the reader reads is the server's own, worded by itemblocks and nowhere else, over
// the field name every Dispatch body route passes. A caller quotes it whole, so it is pinned
// whole here: the block it names is the body's second, the one the ask block stands at.
func TestCheckAnswersTheServersOwnDecisionBlockRefusal(t *testing.T) {
	err := Check("Lead text.\n\n" + theDecisionBlock + "\n")
	if err == nil {
		t.Fatal("Check = nil, want the ask block refused")
	}
	want := "body block 2 (ask) holds an ask block, which nobody can answer where it stands: " +
		"ask the question in the issue's own document, as an ask block there, or open an ask with " +
		"`dispatch ask`; to show an ask block as an example, put it in a fenced code block"
	if err.Error() != want {
		t.Fatalf("Check = %q, want %q", err, want)
	}
}

// itemLines is the offset in body of each line that begins with one of prefixes.
func itemLines(body string, prefixes ...string) []int {
	var starts []int
	at := 0
	for _, line := range strings.SplitAfter(body, "\n") {
		for _, prefix := range prefixes {
			if strings.HasPrefix(line, prefix) {
				starts = append(starts, at)
				break
			}
		}
		at += len(line)
	}
	return starts
}

// A caller cuts a body at the blocks Blocks answers, so they must be the blocks Dispatch stores
// for it: Split's, type, start and end, across the blocks Dispatch reads over empty lines.
func TestBlocksCutsABodyAsSplitDoes(t *testing.T) {
	t.Parallel()
	body := "# Heading\nLead.\n\n```text\na\n\nb\n```\n\n:::callout{kind=\"note\" title=\"note\"}\none\n\ntwo\n:::\n\n" +
		"[^1]: first\n\n    second\n\n- a\n  - b\n\n- c\n\n| x | y |\n| --- | --- |\n| 1 | 2 |\n\nSee [^1].  \n"
	blocks, err := Blocks(body)
	if err != nil {
		t.Fatal(err)
	}
	split := itemblocks.Split(body)
	if len(blocks) != len(split) {
		t.Fatalf("%d blocks, want Split's %d", len(blocks), len(split))
	}
	for i, block := range blocks {
		if block.Type != split[i].Type || block.From != split[i].From || block.To != split[i].To {
			t.Errorf("block %d is a %s at [%d, %d), want Split's %s at [%d, %d)", i+1, block.Type, block.From, block.To, split[i].Type, split[i].From, split[i].To)
		}
	}
	if blocks, err := Blocks(" \n\t\n"); blocks != nil || err != nil {
		t.Errorf("Blocks of only whitespace = %v, %v, want no block, as Split answers", blocks, err)
	}
}

// A list whose first item is empty is one list over the ordered list under it, as Dispatch reads
// it, so a caller that counts its items counts the empty one and all 150 under it.
func TestBlocksReadsAnEmptyFirstItemAsOneList(t *testing.T) {
	t.Parallel()
	var children strings.Builder
	for i := range 150 {
		fmt.Fprintf(&children, "  1. child %d\n", i)
	}
	body := "# Report\n\n-\n" + children.String()
	blocks, err := Blocks(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 2 || blocks[1].Type != "bullet_list" || fmt.Sprint(blocks[1].Items) != fmt.Sprint(itemLines(body, "-", "  1. ")) {
		t.Fatalf("blocks %+v, want a heading and one bullet list of 151 items", blocks)
	}
}

// Blocks holds a body to no element bound: a table that weighs past it, which Split reads as no
// table and cuts at its blank lines, is read with every row.
func TestBlocksReadsATablePastTheElementBound(t *testing.T) {
	t.Parallel()
	body := "| x | y |\n| --- | --- |\n" + strings.Repeat("| 1 | `a` |\n", 20000)
	if split := itemblocks.Split(body); len(split) != 1 || split[0].Type != "text" {
		t.Fatalf("Split reads %d blocks, want one text block past the element bound", len(split))
	}
	blocks, err := Blocks(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 1 || blocks[0].Type != "table" || len(blocks[0].Items) != 20000 || blocks[0].Items[0] != len("| x | y |\n| --- | --- |\n") {
		t.Fatalf("Blocks reads %d blocks, want one table of 20000 rows", len(blocks))
	}
}
