package pmdoc

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestAWriteSpellsAReferenceLinkInline(t *testing.T) {
	t.Parallel()
	label := strings.Repeat("a", 1_000)
	for _, test := range []struct{ name, markdown, want string }{
		{"a full use", "See [text][ref].\n\n[ref]: https://example.com/a\n", "See [text](https://example.com/a).\n"},
		{"a collapsed use", "See [text][].\n\n[text]: https://example.com/a\n", "See [text](https://example.com/a).\n"},
		{"a shortcut use", "See [text].\n\n[text]: https://example.com/a\n", "See [text](https://example.com/a).\n"},
		{"an image", "See ![alt][pic].\n\n[pic]: /i.png \"Picture\"\n", "See ![alt](/i.png \"Picture\").\n"},
		{"a definition before its use", "[ref]: /u\n\nSee [text][ref].\n", "See [text](/u).\n"},
		{"a definition on the first line of the paragraph that uses it", "[ref]: /u\nSee [text][ref].\n", "See [text](/u).\n"},
		{"one definition used twice", "[a][ref] and [b][ref]\n\n[ref]: /u\n", "[a](/u) and [b](/u)\n"},
		{"two definitions of one label", "[a][ref]\n\n[ref]: /first\n[ref]: /second\n", "[a](/first)\n\n\\[ref]: /second\n"},
		{"labels that differ in case and space", "[a][My   Label]\n\n[my label]: /u\n", "[a](/u)\n"},
		{"labels that fold to one", "[a][STRASSE]\n\n[straẞe]: /u\n", "[a](/u)\n"},
		{"a definition nothing uses", "Before.\n\n[TODO]: fix\n\nAfter.\n", "Before.\n\n\\[TODO]: fix\n\nAfter.\n"},
		{"a definition alone", "[TODO]: fix\n", "\\[TODO]: fix\n"},
		{
			"a list of definitions nothing uses",
			"- [Docs]: https://docs.example.com\n- [Repo]: https://github.com/o/r\n",
			"- \\[Docs]: https://docs.example.com\n- \\[Repo]: https://github.com/o/r\n",
		},
		{
			"definitions nothing uses in a quote and a typed block",
			"> [Docs]: https://docs.example.com\n\n:::callout{#c1 kind=\"note\" title=\"Note\"}\n[INFO]: started\n:::\n",
			"> \\[Docs]: https://docs.example.com\n\n:::callout{#c1 kind=\"note\" title=\"Note\"}\n\\[INFO]: started\n:::\n",
		},
		{"a definition nothing uses beside a used one", "See [a][ref].\n\n[TODO]: fix\n[ref]: /u\nMore.\n", "See [a](/u).\n\n\\[TODO]: fix\n\nMore.\n"},
		{"an address in the label of a definition nothing uses", "[https://a.test]: https://b.test\n", "\\[https://a.test]: https://b.test\n"},
		{"words and an address in the label of a definition nothing uses", "[see https://x.test/1]: /u\n", "\\[see https://x.test/1]: /u\n"},
		{
			"addresses in the labels of definitions nothing uses beside a used one", "See [a][ref].\n\n[https://a.test]: https://b.test\n[see https://x.test/1]: /u\n[ref]: /u\n",
			"See [a](/u).\n\n\\[https://a.test]: https://b.test\n\n\\[see https://x.test/1]: /u\n",
		},
		{"a definition nothing uses, of three lines", "[A *b*]:\n  </u v>\n  'title'\n", "\\[A \\*b\\*]: \\</u v> 'title'\n"},
		{"a definition only a link in an image's description uses", "![[alt][ref]](/i.png)\n\n[ref]: /u\n", "![alt](/i.png)\n\n\\[ref]: /u\n"},
		{"a definition only a picture in an image's description uses", "![![alt][ref]](/i.png)\n\n[ref]: /u\n", "![alt](/i.png)\n\n\\[ref]: /u\n"},
		{"an apostrophe's line under a definition", "[a][ref]\n\n[ref]: /u\n'tis the season\n[b]: /v\n[c]: /w\n", "[a](/u)\n\n'tis the season \\[b]: /v \\[c]: /w\n"},
		{"a quoted line under a definition", "[a][ref]\n\n[ref]: /u\n\"KEEP\n", "[a](/u)\n\n\"KEEP\n"},
		{"a definition behind a tab in a quote", "> See [t][r].\n>\n>\t[r]:/u\n", "> See [t](/u).\n"},
		{"a definition behind a tab in a list item", "- See [t][r].\n\n\t[r]: /u\n", "- See [t](/u).\n"},
		{"a definition behind three spaces", "See [t][r].\n\n   [r]: /u\n", "See [t](/u).\n"},
		{"a definition only a linked image uses", "[![alt](/i.png)][ref]\n\n[ref]: /u\n", "[![alt](/i.png)](/u)\n"},
		{"a definition only a linked image without a description uses", "[![](/i.png)][ref]\n\n[ref]: /u \"title\"\n", "[![](/i.png)](/u \"title\")\n"},
		{"a definition only a link around two images uses", "[![a](/i.png)![b](/j.png)][ref]\n\n[ref]: /u\n", "![a](/i.png)![b](/j.png)\n\n\\[ref]: /u\n"},
		{"a definition without an address that only a linked image uses", "[![alt](/i.png)][ref]\n\n[ref]: <>\n", "![alt](/i.png)\n\n\\[ref]: <>\n"},
		{"a definition whose address holds a control character that only a linked image uses", "[![alt](/i.png)][ref]\n\n[ref]: a\x01b\n", "![alt](/i.png)\n\n\\[ref]: a\x01b\n"},
		{"a definition whose label is longer than a use may be", "[" + label + "]: /u\n", "\\[" + label + "]: /u\n"},
		{
			"a definition in a typed block's footnote",
			"See [a][ref][^1].\n\n:::callout{#c1 kind=\"note\" title=\"Note\"}\n[^1]: Note.\n\n    [ref]: /u\n:::\n",
			"See [a](/u)[^1].\n\n:::callout{#c1 kind=\"note\" title=\"Note\"}\n[^1]: Note.\n:::\n",
		},
		{"a title in double quotes", "[a][ref]\n\n[ref]: /u \"title\"\n", "[a](/u \"title\")\n"},
		{"a title in single quotes", "[a][ref]\n\n[ref]: /u 'title'\n", "[a](/u \"title\")\n"},
		{"a title in parentheses", "[a][ref]\n\n[ref]: /u (title)\n", "[a](/u \"title\")\n"},
		{"a title alone on the line below its address", "[x][a]\n\n[a]: /u\n\"Quoted\"\n", "[x](/u \"Quoted\")\n"},
		{"a quoted phrase that opens the prose below an address", "[x][a]\n\n[a]: /u\n\"Quoted\" and more text\n", "[x](/u)\n\n\"Quoted\" and more text\n"},
		{"such a phrase below an address in angle brackets", "[x][a]\n\n[a]: </u v>\n(Quoted) and more text\n", "[x](</u v>)\n\n(Quoted) and more text\n"},
		{"a title of two lines in a paragraph", "[a][ref]\n\n[ref]: /u \"one\ntwo\"\n", "[a](/u \"one&#10;two\")\n"},
		{"a title of two lines in a heading", "# [a][ref]\n\nText.\n\n[ref]: /u \"one\ntwo\"\n", "# [a](/u \"one&#10;two\")\n\nText.\n"},
		{"a title of two lines around an image in a heading", "# [![a](/i.png)][r]\n\n[r]: /u \"one\ntwo\"\n", "# [![a](/i.png)](/u \"one&#10;two\")\n"},
		{"a title of two lines around an image in a table cell", "| a |\n| --- |\n| [![b](/i.png)][r] |\n\n[r]: /u \"one\ntwo\"\n", "| a |\n| --- |\n| [![b](/i.png)](/u \"one&#10;two\") |\n"},
		{"a line feed written as a reference in a table cell's title", "[ref]: /u 'one&#10;two'\n\n| a |\n| --- |\n| ![b][REF] |\n", "| a |\n| --- |\n| ![b](/u \"one&#10;two\") |\n"},
		{"a label of two lines, in a list item with a tab", "- See [t][a b].\n\n\t[a \t\n\t b]:\n\t/u\n", "- See [t](/u).\n"},
		{"escaped addresses on lines of their own", "[a][x] [b][y] [c][z]\n\n[x]:\n</a\\> b>\n'title'\n[y]:\n/v\\_w\n[z\\]z]:\n\t/&amp;\n", "[a](</a\\> b> \"title\") [b](/v_w) [c][z]\n\n[z]z]: /&\n"},
		{
			"definitions of one, two and three lines directly before prose",
			"[x]: /u\n[y]:\n  /v\n[z]:\n/w\n'title'\nSee [a][x], [b][y] and [c][z].\n", "See [a](/u), [b](/v) and [c](/w \"title\").\n",
		},
		{"an address in angle brackets", "[a][ref]\n\n[ref]: </a b>\n", "[a](</a b>)\n"},
		{"a definition in a list item", "- One.\n\n  [ref]: /u\n\n  See [a][ref].\n", "- One.\n\n  See [a](/u).\n"},
		{"a definition in a quote", "> One.\n>\n> [ref]: /u\n\nSee [a][ref].\n", "> One.\n\nSee [a](/u).\n"},
		{"a definition in a footnote", "One[^1] and [a][ref].\n\n[^1]: Note.\n\n    [ref]: /u\n", "One[^1] and [a](/u).\n\n[^1]: Note.\n"},
		{
			"a definition in a typed block",
			":::callout{#c1 kind=\"note\" title=\"Note\"}\nOne.\n\n[ref]: /u\n\nSee [a][ref].\n:::\n",
			":::callout{#c1 kind=\"note\" title=\"Note\"}\nOne.\n\nSee [a](/u).\n:::\n",
		},
		{"a definition after the only paragraph of a list item", "- See [a][ref].\n\n  [ref]: /u\n- Two.\n", "- See [a](/u).\n- Two.\n"},
		{"a quote of a definition alone", "> [ref]: /u\n\n[a][ref]\n", "> \n\n[a](/u)\n"},
		{"a list item of a definition alone", "- [ref]: /u\n- [a][ref]\n", "- \n- [a](/u)\n"},
		{"a footnote of a definition alone", "[a][ref][^1]\n\n[^1]: [ref]: /u\n", "[a](/u)[^1]\n\n[^1]: \n"},
		{
			"a typed block of a definition alone",
			":::callout{#c1 kind=\"note\" title=\"Note\"}\n[ref]: /u\n:::\n\n[a][ref]\n",
			":::callout{#c1 kind=\"note\" title=\"Note\"}\n\n:::\n\n[a](/u)\n",
		},
		{"a use in a heading", "# See [a][ref]\n\n[ref]: /u \"title\"\n", "# See [a](/u \"title\")\n"},
		{"a use in a table cell", "| a |\n| --- |\n| [b][ref] |\n\n[ref]: /u|v\n", "| a |\n| --- |\n| [b](/u\\|v) |\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if _, err := Parse(test.markdown); !errors.Is(err, ErrSchema) {
				t.Errorf("Parse answers %v, want the refusal of a definition", err)
			}
			written, _, back, err := ParseWritten(test.markdown, nil)
			if err != nil {
				t.Fatal(err)
			}
			if back.Markdown != test.want {
				t.Errorf("a write stores\n%q\nwant\n%q", back.Markdown, test.want)
			}
			replacement, back, err := ParseWrittenAsReplacement(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			if back.Markdown != test.want {
				t.Errorf("a replacement stores\n%q\nwant\n%q", back.Markdown, test.want)
			}
			if again, _, _, err := ParseWritten(back.Markdown, nil); err != nil || !again.Equal(written) {
				t.Errorf("%q written again gives %v (%v), want the same tree", back.Markdown, again, err)
			}
			if read, err := ParseRendering(test.want); err != nil || !read.Equal(written) || !read.Equal(replacement) {
				t.Errorf("%q reads back as %v (%v), want the tree written", test.want, read, err)
			}
		})
	}
}

func TestAReferenceDefinitionInATypedBlockSettlesBeforeIDCarry(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, markdown, inline, listPath string
		explicitIDs                      map[string]string
	}{
		{
			name:     "absent callout ID",
			markdown: ":::callout{kind=\"note\" title=\"Note\"}\n- See [a][ref].\n\n  [ref]: /u\n- Two.\n:::\n",
			inline:   ":::callout{kind=\"note\" title=\"Note\"}\n- See [a](/u).\n- Two.\n:::\n",
			listPath: "0/0",
		},
		{
			name:        "written callout ID",
			markdown:    ":::callout{#c1 kind=\"note\" title=\"Note\"}\n- See [a][ref].\n\n  [ref]: /u\n- Two.\n:::\n",
			inline:      ":::callout{#c1 kind=\"note\" title=\"Note\"}\n- See [a](/u).\n- Two.\n:::\n",
			listPath:    "0/0",
			explicitIDs: map[string]string{"0": "c1"},
		},
		{
			name:     "absent nested callout IDs",
			markdown: "::::callout{kind=\"note\" title=\"Outer\"}\n:::callout{kind=\"note\" title=\"Note\"}\n- See [a][ref].\n\n  [ref]: /u\n- Two.\n:::\n::::\n",
			inline:   "::::callout{kind=\"note\" title=\"Outer\"}\n:::callout{kind=\"note\" title=\"Note\"}\n- See [a](/u).\n- Two.\n:::\n::::\n",
			listPath: "0/0/0",
		},
		{
			name:        "written outer ID and absent inner ID",
			markdown:    "::::callout{#c1 kind=\"note\" title=\"Outer\"}\n:::callout{kind=\"note\" title=\"Note\"}\n- See [a][ref].\n\n  [ref]: /u\n- Two.\n:::\n::::\n",
			inline:      "::::callout{#c1 kind=\"note\" title=\"Outer\"}\n:::callout{kind=\"note\" title=\"Note\"}\n- See [a](/u).\n- Two.\n:::\n::::\n",
			listPath:    "0/0/0",
			explicitIDs: map[string]string{"0": "c1"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			want, err := ParseWithBlockIDs(test.inline, counterBlockIDs())
			if err != nil {
				t.Fatalf("parse the inline fixture: %v", err)
			}
			normalized := func(t *testing.T, tree *Node) map[string]*Node {
				t.Helper()
				if !tree.Equal(want) {
					t.Fatalf("the returned tree differs from the normalized inline form %q", test.inline)
				}
				byPath := map[string]*Node{}
				ids := map[string]string{}
				for node, path := range blockPaths(tree) {
					byPath[path] = node
					id := blockIDOfNode(t, node)
					if previous, duplicate := ids[id]; duplicate {
						t.Errorf("blocks %s and %s share ID %q", previous, path, id)
					}
					ids[id] = path
				}
				for path, id := range test.explicitIDs {
					if node := byPath[path]; node == nil || node.ID() != id {
						t.Errorf("block %s does not retain written ID %q", path, id)
					}
				}
				list := byPath[test.listPath]
				if list == nil || list.Type != "bullet_list" || len(list.Children) != 2 {
					t.Fatalf("block %s is not a two-item bullet list", test.listPath)
				}
				for index, node := range []*Node{list, list.Children[0], list.Children[1]} {
					if spread, present := listSpread(node).Get(); !present || spread {
						t.Errorf("list node %d has spread %v, want false", index, listSpread(node))
					}
				}
				for index, item := range list.Children {
					if item.Type != "list_item" || len(item.Children) != 1 || item.Children[0].Type != "paragraph" {
						t.Fatalf("list item %d does not hold exactly one paragraph", index)
					}
				}
				runs := list.Children[0].Children[0].Children
				if len(runs) != 3 || runs[0].Text != "See " || runs[1].Text != "a" || runs[2].Text != "." {
					t.Fatalf("the first item does not store the inline text See a.")
				}
				if marks := runs[1].Marks; len(marks) != 1 || marks[0].Type != "link" || attrsOf[LinkAttrs](marks[0].Attrs.Core).Href.Value() != "/u" {
					t.Errorf("the first item's a does not store a link to /u")
				}
				return byPath
			}

			_, _, live := writeLiveDocument(t, cloneNode(want))
			t.Run("first upload", func(t *testing.T) {
				written, _, _, err := ParseWritten(test.markdown, nil)
				if err != nil {
					t.Fatal(err)
				}
				normalized(t, written)
				_, _, live = writeLiveDocument(t, written)
				if !live.EqualWithBlockIDs(written) {
					t.Fatal("storing the first upload changes its semantics or IDs")
				}
			})
			t.Run("same original text reuploaded", func(t *testing.T) {
				before := cloneNode(live)
				written, stands, _, err := ParseWritten(test.markdown, live)
				if !live.EqualWithBlockIDs(before) {
					t.Error("the upload mutates the live tree")
				}
				if err != nil {
					t.Fatal(err)
				}
				byPath := normalized(t, written)
				found, err := stands.In(live, written)
				if err != nil {
					t.Fatalf("the parse's stand-ins in the returned tree: %v", err)
				}
				heldPaths := blockPaths(live)
				if len(found) != len(heldPaths) {
					t.Errorf("%d blocks stand in, want all %d surviving blocks", len(found), len(heldPaths))
				}
				for held, path := range heldPaths {
					node := byPath[path]
					if node == nil || node.ID() != held.ID() {
						t.Errorf("block %s does not retain live ID %q", path, held.ID())
					}
					if found[held] != node {
						t.Errorf("the stand-in for live block %s is not the returned node at the same path", path)
					}
					if stands.Unread(held) {
						t.Errorf("unchanged live block %s is unread", path)
					}
				}
				_, _, stored := writeLiveDocument(t, written)
				if !stored.EqualWithBlockIDs(written) {
					t.Error("storing the reupload changes its semantics or IDs")
				}
			})
		})
	}
}

func TestATypedLineThatReadsAsADefinitionStaysText(t *testing.T) {
	t.Parallel()
	bold := Mark{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("*")}}}
	storesAndReadsBack(t, []typedRow{
		{"an address in its label", "x\n", []*Node{typedText("[https://a.test]: https://b.test")}, "\\[https://a.test]: https://b.test\n",
			[]*Node{typedText("["), typedLink("https://a.test", "https://a.test"), typedText("]: "), typedLink("https://b.test", "https://b.test")}},
		{"words and an address in its label", "x\n", []*Node{typedText("[see https://x.test/1]: /u")}, "\\[see https://x.test/1]: /u\n",
			[]*Node{typedText("[see "), typedLink("https://x.test/1", "https://x.test/1"), typedText("]: /u")}},
		{"bold text in its label", "x\n", []*Node{typedText("["), typedText("b", bold), typedText("]: /u")}, "\\[**b**]: /u\n",
			[]*Node{typedText("["), typedText("b", bold), typedText("]: /u")}},
	})
	typedRow{"bold text in a line that defines nothing", "x\n", []*Node{typedText("["), typedText("b", bold), typedText("]: /u and more")}, "[**b**]: /u and more\n", nil}.stores(t)
}

func TestTextThatDefinesNoLinkIsWrittenAsItWas(t *testing.T) {
	t.Parallel()
	for markdown, want := range map[string]string{
		"[text][missing], [this] and [that][].\n":                    "[text][missing], [this] and [that][].\n",
		"\\[a]: https://example.com/a\n":                             "\\[a]: https://example.com/a\n",
		"[a] \\[a]: /u\n":                                            "[a] \\[a]: /u\n",
		"```markdown\n[a]: /u\n```\n":                                "```markdown\n[a]: /u\n```\n",
		"See `[text][a]`.\n\n    [a]: /u\n\n[text][a]\n":             "See `[text][a]`.\n\n```\n[a]: /u\n```\n\n[text][a]\n",
		"See [text][a].\n\n[a]: /u \"title\" more\n":                 "See [text][a].\n\n\\[a]: /u \"title\" more\n",
		"[a]: /u \"title\" more\n\nSee ![alt][a] and \\[text][a].\n": "\\[a]: /u \"title\" more\n\nSee ![alt][a] and [text][a].\n",
		"See [one [text][a] two](/v).\n\n[a]: /u \"title\" more\n":   "See [one [text][a] two](/v).\n\n\\[a]: /u \"title\" more\n",
		"See [text][a]\n[a]: /u\n":                                   "See [text][a] \\[a]: /u\n",
		"- See [text][a]\n[a]: /u\n":                                 "- See [text][a] \\[a]: /u\n",
		"text\n[a]: /u\n":                                            "text \\[a]: /u\n",
		"See [a]: /u here.\n":                                        "See \\[a]: /u here.\n",
		"See [text][^a].\n\n[^a]: /u\n":                              "See [text][^a].\n\n[^a]: /u\n",
	} {
		_, _, back, err := ParseWritten(markdown, nil)
		if err != nil || back.Markdown != want {
			t.Errorf("%q is stored as %q (%v), want %q", markdown, back.Markdown, err, want)
		}
	}
	if _, err := ParseForWrite(strings.Repeat("a line\n", maxReferenceLines+1), nil); err != nil {
		t.Errorf("a paragraph of more than %d lines that defines no link answers %v, want it written", maxReferenceLines, err)
	}
}

func TestDefinitionsAWriteCannotStoreAreRefused(t *testing.T) {
	t.Parallel()
	var definitions strings.Builder
	for line := range maxReferenceLines {
		fmt.Fprintf(&definitions, "[r%d]: /%d\n", line, line)
	}
	address := "/" + strings.Repeat("a", 999)
	uses := MaxDocumentBytes / len(address)
	for _, test := range []struct {
		name, markdown string
		refusal        error
		reason         string
	}{
		{"a definition only a link without text uses", "Text.\n\n[][ref]\n\n[ref]: /u\n", ErrSchema, "line 3 links no text to \"/u\""},
		{"text between two definitions on one line", "Text.\n\n[a]: /u\n\"KEEP\" [b]: /v\n", ErrSchema, "line 4 stands among link reference definitions"},
		{"a parenthesis inside one left open", "[a]: /u\n(KEEP (\n[b]: /v\n[c]: /w\n", ErrSchema, "line 2 stands among link reference definitions"},
		{"two parentheses left open", "[a]: /u\n((KEEP\n[b]: /v\n[c]: /w\n", ErrSchema, "line 2 stands among link reference definitions"},
		{"a parenthesis left open before one definition", "[a]: /u\n(see\n[b]: /v (t)\n[c]: /w\n", ErrSchema, "line 2 stands among link reference definitions"},
		{"a parenthesis left open before two definitions", "> [a]: /u\n> (see\n> [b]: /v (t)\n> [c]: /w\n> [d]: /x\n", ErrSchema, "line 2 stands among link reference definitions"},
		{"an address its definition's lines do not hold", "[r]:\nX[](KEEP)Y\n\"title\" tail\n", ErrSchema, "line 2 stands among link reference definitions"},
		{"a label of two lines above an address its definition's lines do not hold", "[t][a b]\n\n[a\nb]: /u\n\"title\" tail\n", ErrSchema, "line 4 stands among link reference definitions"},
		{"an address that its label's end repeats", "[a][y]\n\n[y]:\n]:\n\"t\" tail\n", ErrSchema, "line 4 stands among link reference definitions"},
		{"a label of two lines above such an address in a quote", "> [a\n> b]: /u\n> \"Quoted\" words here.\n", ErrSchema, "line 2 stands among link reference definitions"},
		{"a title of two lines before a definition a link uses", "[x][b]\n\n[a]: /u\n'KEEP\nMORE' [b]: /v\n", ErrSchema, "line 4 stands among link reference definitions"},
		{"a paragraph longer than its definitions are read", "[r0]\n\n" + definitions.String() + "Text.\n", ErrSchema, "line 3 opens a paragraph of more than 1024 lines"},
		{"a text that holds too much before its definitions go", strings.Repeat("a\n\n", 16_382) + "[x][r][y][s]\n\n[r]: /u\n\n[s]: /v\n", ErrTooManyElements, "makes more than 65536 elements"},
		{"addresses in images' descriptions that pass a document's bytes", strings.Repeat("![[a][r]](/i) ", uses+1) + "\n\n[r]: " + address + "\n", ErrTooManyElements, "passing that at line 1"},
		{"addresses that pass a document's bytes", strings.Repeat("[r] ", uses+1) + "\n\n[r]: " + address + "\n", ErrTooManyElements, "passing that at line 1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if _, _, _, err := ParseWritten(test.markdown, nil); !errors.Is(err, test.refusal) || !strings.Contains(err.Error(), test.reason) {
				t.Errorf("the write answers %v, want %v naming %q", err, test.refusal, test.reason)
			}
		})
	}
	for name, markdown := range map[string]string{
		"as many lines of definitions as are read": "[r0]\n\n" + definitions.String(),
		"addresses that fill a document's bytes":   strings.Repeat("[r] ", uses) + "\n\n[r]: " + address + "\n",
	} {
		if _, _, _, err := ParseWritten(markdown, nil); err != nil {
			t.Errorf("%s: %v, want them stored", name, err)
		}
	}
}

func TestAFragmentsParseSaysWhetherItReadADefinition(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		markdown         string
		found, blockHTML bool
	}{
		{markdown: "[x][a]\n\n[a]: /u", found: true},
		{markdown: "> [a]: /u\n> [x][a]", found: true},
		{markdown: "[a]: /u\n[x][a]\n<div>y</div>", found: true, blockHTML: true},
		{markdown: "<div>y</div>\n[a]: /u", blockHTML: true},
		{markdown: "<!-- c -->\n[a]: /u\n[x][a]", blockHTML: true},
		{markdown: "a]: b"},
		{markdown: "`[a]: /u`"},
		{markdown: "[a]\n[a]: /u"},
	} {
		_, found, err := ParseFragmentReadingDefinitions(test.markdown, false, NewWriteBudget(), nil)
		if found != test.found || errors.Is(err, ErrBlockHTML) != test.blockHTML || err != nil && !test.blockHTML {
			t.Errorf("%q holds a definition %t and answers %v, want %t and the refusal of block HTML %t", test.markdown, found, err, test.found, test.blockHTML)
		}
	}
}
