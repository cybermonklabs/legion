package doctext

import "testing"

// VisibleMarkdown removes HTML comments and keeps every source line's number: a comment around a
// fenced block hides that block, its fences among it; a comment around a list hides the list; a
// comment inside a line hides that part of it, across the lines of its paragraph; a comment
// opened on a line of its own, after a list item's marker, or inside a line of a block that a tag
// opens, and never closed, hides the rest of the text. A "<!--" inside a line that its paragraph
// never closes is text the page shows, and so is a "<!--" inside a fenced block, so the lines after
// either stay as written. A fence inside a block that a tag opens is a line of that block and opens
// no fenced block, so a comment it is followed by hides as the block's would.
func TestVisibleMarkdownShowsWhatTheRenderedPageShows(t *testing.T) {
	for _, text := range []struct{ shape, written, shown string }{
		{"a comment around a fenced block",
			"Run this:\n<!--\n```sh\nlegion start\n```\n-->\nThen this.",
			"Run this:\n\n\n\n\n\nThen this."},
		{"a comment around a list",
			"The list:\n<!--\n- one\n- two\n-->\nAfter it.",
			"The list:\n\n\n\n\nAfter it."},
		{"a comment inside a line",
			"Shown <!-- hidden --> and shown.",
			"Shown  and shown."},
		{"a comment inside a line, closed on a later line of its paragraph",
			"Shown <!-- hidden\nhidden --> and shown.",
			"Shown \n and shown."},
		{"a comment never closed, opened on a line of its own",
			"Shown.\n<!-- hidden\nhidden too.",
			"Shown.\n\n"},
		{"a comment never closed, opened after a list item's marker",
			"- <!-- hidden\n- hidden too, though the page ends the comment with its item",
			"- \n"},
		{"a \"<!--\" inside a line that its paragraph never closes",
			"Shown. <!-- shown too\nshown.\n\nShown --> as well.",
			"Shown. <!-- shown too\nshown.\n\nShown --> as well."},
		{"a \"<!--\" inside a line before a comment on a line of its own, which ends the paragraph",
			"Shown <!-- shown\n<!-- hidden -->\nShown.",
			"Shown <!-- shown\n\nShown."},
		{"a comment never closed inside a line of a block that a tag opens",
			"<div>\nShown <!-- hidden\n\nhidden too.",
			"<div>\nShown \n\n"},
		{"a \"<!--\" inside a line after the blank line that ends a block a tag opens",
			"<div>\n\nShown <!-- shown too\n\nShown.",
			"<div>\n\nShown <!-- shown too\n\nShown."},
		{"a comment's opening inside a fenced block",
			"```html\n<!--\n```\nShown.",
			"```html\n<!--\n```\nShown."},
		{"a fence inside a block that a tag opens, which opens no fenced block",
			"<div>\n```\n<!-- hidden\nhidden too.",
			"<div>\n```\n\n"},
	} {
		if shown := VisibleMarkdown(text.written); shown != text.shown {
			t.Errorf("%s: the page shows %q, want %q", text.shape, shown, text.shown)
		}
	}
}
