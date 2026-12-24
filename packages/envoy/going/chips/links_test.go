package chips

import (
	"slices"
	"strings"
	"testing"
)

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
