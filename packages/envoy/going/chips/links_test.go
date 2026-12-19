package chips

import (
	"slices"
	"strings"
	"testing"

	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
)

// TestALinkAfterABacktickInAnAddressIsOutsideCode: RewriteLinks writes each link outside code, and
// reads code as text reads it beside the links, so a backtick in a link's address opens no code
// span. After [x](/a`b), the next backtick opens a span only where a backtick closes it in its own
// paragraph, which a heading ends as a blank line does: a backtick in the heading below pairs with
// nothing above it, and the links on both lines are outside code.
func TestALinkAfterABacktickInAnAddressIsOutsideCode(t *testing.T) {
	for _, c := range []struct{ name, markdown, address string }{
		{"a heading ends the paragraph", "[x](/a`b) ` [DEMO-3](/issues/DEMO-3)\n# heading`\n", "/a`b"},
		{"a link in the heading", "[x](/a`b) `\n# [DEMO-3](/issues/DEMO-3) and `\n", "/a`b"},
		{"a blank line ends the paragraph", "[x](/a`b) ` [DEMO-3](/issues/DEMO-3)\n\n# heading`\n", "/a`b"},
		{"no backtick in the address", "[x](/a) ` [DEMO-3](/issues/DEMO-3)\n# heading`\n", "/a"},
	} {
		var hrefs []string
		got := RewriteLinks(c.markdown, func(out *strings.Builder, written, _, href string) {
			hrefs = append(hrefs, href)
			out.WriteString(written)
		})
		if want := []string{c.address, "/issues/DEMO-3"}; !slices.Equal(hrefs, want) {
			t.Errorf("%s: RewriteLinks(%q) rewrote the links %q, want %q: each stands outside code", c.name, c.markdown, hrefs, want)
		}
		if got != c.markdown {
			t.Errorf("%s: RewriteLinks(%q) wrote %q, want it as written", c.name, c.markdown, got)
		}
	}
}

// TestRewriteCodeReadsEachCodeRangeOnce: rewriteCode writes the text between two code blocks with
// the code spans that stand in it, which it takes from the ordered ranges as it reads them, so an
// answer of many fenced blocks costs one read of each range, never a read of every range for each
// block.
func TestRewriteCodeReadsEachCodeRangeOnce(t *testing.T) {
	const blocks = 2000
	markdown := strings.Repeat("```\nDEMO-3\n```\nsee `DEMO-3` and [DEMO-21](dispatch://DEMO-21)\n", blocks)
	ranges, links := readCode(markdown)
	if len(ranges) != 2*blocks || len(links) != blocks {
		t.Fatalf("readCode read %d code ranges and %d links, want a block and a span, and a link, for each of %d", len(ranges), len(links), blocks)
	}
	visits := 0
	counted := func(yield func(dispatchtext.CodeRange) bool) {
		for _, code := range ranges {
			visits++
			if !yield(code) {
				return
			}
		}
	}
	written := 0
	got := rewriteCode(markdown, counted, links, func(out *strings.Builder, link, _, _ string) {
		written++
		out.WriteString(link)
	}, writeText)
	if visits != len(ranges) {
		t.Errorf("rewriteCode read %d code ranges, want each of the %d once", visits, len(ranges))
	}
	if got != markdown || written != blocks {
		t.Errorf("rewriteCode wrote %d links and changed the markdown: %t; want %d links and the markdown as written", written, got != markdown, blocks)
	}
}
