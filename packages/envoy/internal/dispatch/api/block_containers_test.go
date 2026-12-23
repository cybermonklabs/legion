package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func TestAContainersPrefixIsWhatItsLeadWritesBeforeEachLaterLine(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, lead, prefix string
		ok                 bool
	}{
		{"no lead, a block at the start of its line", "", "", true},
		{"a list item's content indentation", "  ", "  ", true},
		{"a quote's `>` and its space", "> ", "> ", true},
		{"a quote's `>` with no space after it", ">", ">", true},
		{"a bullet item's marker", "- ", "  ", true},
		{"an ordered item's marker of two digits", "10. ", "    ", true},
		{"an ordered item's marker closed by `)`", "3) ", "   ", true},
		{"a task item's marker and checkbox", "- [ ] ", "  ", true},
		{"a list item in a quote", "> - ", ">   ", true},
		{"an ordered item in a quote two columns into a list item", "  > 1. ", "  >    ", true},
		{"a footnote definition's label holding an escaped `]`", "[^a\\]b]: ", "    ", true},
		{"a footnote definition's label two columns into a list item", "  [^1]: ", "      ", true},
		{"a lead holding a byte no container writes", "x ", "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			prefix, ok := containerPrefix(row.lead)
			if prefix != row.prefix || ok != row.ok {
				t.Fatalf("containerPrefix(%q) = %q, %t, want %q, %t", row.lead, prefix, ok, row.prefix, row.ok)
			}
		})
	}
}

func placedPrefix(outer, text string) (prefix string, ambiguous bool) {
	unlimited := math.MaxInt
	prefix, ambiguous, _ = newContainerIndex(outer).place(text, &unlimited)
	return prefix, ambiguous
}

func listWhoseLinesRepeatItsBlock(r, run int) (list, block string) {
	line := "\n  " + strings.Repeat("z", run) + "A"
	block = "zA\\" + strings.Repeat(line+"\\", r-2) + line
	return "- xA\\" + strings.Repeat(line+"\\", 2*r-2) + "\n- " + block, block
}

func TestABlockInAContainerWhoseLinesRepeatItsTextTakesItsOwnPrefix(t *testing.T) {
	t.Parallel()
	list, block := listWhoseLinesRepeatItsBlock(1_000, 30)
	if prefix, _ := placedPrefix(list, block); prefix != "  " {
		t.Fatalf("the prefix of the second item's block of %d bytes in the list of %d bytes is %q, want %q, the item's two columns",
			len(block), len(list), prefix, "  ")
	}
}

// A block is ambiguous only where two of the starts that its bytes stand at in its outermost
// container's text, each after a lead that container syntax allows, write different prefixes
// (placedPrefix): its prefix is then the first start's, which its read replaces with the one its
// document's parse gives it. Where every start writes one prefix, the block's own start among
// them, that prefix is the block's and the block is not ambiguous, so its read spends none of the
// request's documents on a parse that could answer only that prefix. The rows are a list whose two
// items each hold the same code block, of two lines of code, two columns in, which answers the
// items' two columns and is not ambiguous; the shape of row 12 of check c-open-fence, a quote
// holding a code block fenced with four backticks whose code is `> ` and then the block, before
// the block itself, which answers the prefix `> > ` of the first start and is ambiguous; a quote
// holding the block twice and then that code block, whose third start alone writes another
// prefix, which answers the quote's `> ` and is ambiguous, since the walk goes on past a start
// that writes the first start's prefix; and a quote holding the block at one start alone, which
// answers the quote's `> ` and is not ambiguous. It reads no database.
func TestABlockIsAmbiguousOnlyWhereItsStartsWriteDifferentPrefixes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, outer, text, prefix string
		ambiguous                 bool
	}{
		{name: "a list whose two items each hold the same code block two columns in",
			outer:  "- The first item.\n\n  ```\n  first code line\n  second code line\n  ```\n\n- The second item.\n\n  ```\n  first code line\n  second code line\n  ```",
			text:   "```\n  first code line\n  second code line\n  ```",
			prefix: "  "},
		{name: "row 12's quote, whose code block fenced with four backticks holds the block after `> > `",
			outer:  "> ````\n> > ```\n> > The code line.\n> ```\n> ````\n>\n> ```\n> > The code line.\n> ```",
			text:   "```\n> > The code line.\n> ```",
			prefix: "> > ", ambiguous: true},
		{name: "a quote holding the block twice after `> ` and then in a code block's code after `> > `",
			outer:  "> ```\n> > The code line.\n> ```\n>\n> ```\n> > The code line.\n> ```\n>\n> ````\n> > ```\n> > The code line.\n> ```\n> ````",
			text:   "```\n> > The code line.\n> ```",
			prefix: "> ", ambiguous: true},
		{name: "a quote holding the block at one start alone",
			outer:  "> The quote's paragraph.\n>\n> ```\n> The code line.\n> ```",
			text:   "```\n> The code line.\n> ```",
			prefix: "> "},
	} {
		t.Run(row.name, func(t *testing.T) {
			prefix, ambiguous := placedPrefix(row.outer, row.text)
			if prefix != row.prefix || ambiguous != row.ambiguous {
				t.Fatalf("placedPrefix(%q, %q) = %q, %t, want %q, %t", row.outer, row.text, prefix, ambiguous, row.prefix, row.ambiguous)
			}
		})
	}
}

var mebibyteList struct {
	sync.Once
	list, block string
	size        pmdoc.DocumentSize
}

// BenchmarkABlockPlacedInAMebibyteContainerWhoseLinesRepeatItsText times one placement of the
// second item of listWhoseLinesRepeatItsBlock with r = 5,000 and a run of 63 `z`, a list of about
// a mebibyte whose first item's lines hold the block's bytes 4,999 times before its own
// occurrence. Each operation is one call of placedPrefix, which must answer the item's two
// columns. The list is made and measured outside the timed loop, and the benchmark fails where an
// upload refuses it for its bytes or its elements, so what it times is a placement one upload can
// ask of a read.
func BenchmarkABlockPlacedInAMebibyteContainerWhoseLinesRepeatItsText(b *testing.B) {
	shape := &mebibyteList
	shape.Do(func() {
		shape.list, shape.block = listWhoseLinesRepeatItsBlock(5_000, 63)
		shape.size = pmdoc.MeasureDocument(shape.list)
		b.Logf("the list is %d bytes and %d elements (counted %t)", shape.size.Bytes, shape.size.Elements, shape.size.Counted)
	})
	if shape.size.TooLong() || shape.size.TooHeavy() {
		b.Fatalf("the list is %d bytes and %d elements (counted %t), past the %d bytes and %d elements one upload may send",
			shape.size.Bytes, shape.size.Elements, shape.size.Counted, pmdoc.MaxDocumentBytes, pmdoc.MaxDocumentElements)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if prefix, _ := placedPrefix(shape.list, shape.block); prefix != "  " {
			b.Fatalf("the prefix of the second item's block is %q, want %q, the item's two columns", prefix, "  ")
		}
	}
}

func mebibyteListOfParagraphs() (list string, texts []string) {
	words := strings.Fields("this item says once more what each line says")
	items := make([]string, 256)
	texts = make([]string, len(items))
	for n := range texts {
		var line strings.Builder
		fmt.Fprintf(&line, "No. %03d", n)
		for index := range 406 {
			line.WriteByte(' ')
			line.WriteString(words[index%len(words)])
		}
		texts[n] = line.String() + "\\\n  " + line.String()
		items[n] = "- " + texts[n]
	}
	return strings.Join(items, "\n"), texts
}

func requestPlacements(outer string, texts []string) []blockPlacement {
	holder := refs.DocumentBlock{ArtifactID: "document", BlockID: "list"}
	outermost := refs.Outermost{
		Holders: make(map[refs.DocumentBlock]refs.DocumentBlock, len(texts)),
		Texts:   map[refs.DocumentBlock]string{holder: outer},
	}
	blocks := make([]refs.DocumentBlock, len(texts))
	for index := range texts {
		blocks[index] = refs.DocumentBlock{ArtifactID: holder.ArtifactID, BlockID: "paragraph-" + strconv.Itoa(index)}
		outermost.Holders[blocks[index]] = holder
	}
	left := placementWorkMax
	return containerPlacements(outermost, blocks, texts, &left)
}

func placeRequest(outer string, texts []string) (prefixes []string, ambiguous []bool) {
	placed := requestPlacements(outer, texts)
	prefixes, ambiguous = make([]string, len(texts)), make([]bool, len(texts))
	for index, placement := range placed {
		prefixes[index], ambiguous[index] = placement.prefix, placement.ambiguous
	}
	return prefixes, ambiguous
}

func TestARequestPlacesEachBlockOfOneContainerAsItPlacesItAlone(t *testing.T) {
	t.Parallel()
	list := "- The item's first line, a hard break after it.\\\n" +
		"  The item's second line.\n" +
		"\n" +
		"- A quote holding code:\n" +
		"\n" +
		"  > ````\n" +
		"  > > ```\n" +
		"  > The code line.\n" +
		"  > ```\n" +
		"  > ````\n" +
		"\n" +
		"- An item holding a list.\n" +
		"\n" +
		"  - The nested item's first line.\\\n" +
		"    And its second line, which is longer than the first.\n" +
		"\n" +
		"- An item holding an ordered list.\n" +
		"\n" +
		"  1. Ordered\\\n" +
		"     line.\n" +
		"\n" +
		"- > The quote's first line\\\n" +
		"  > and the quote's last line, the longest line of the list.\n" +
		"\n" +
		"- The quoted code itself:\n" +
		"\n" +
		"  > ```\n" +
		"  > The code line.\n" +
		"  > ```"
	blocks := []struct {
		name, text, prefix string
		ambiguous          bool
	}{
		{name: "the first item's paragraph",
			text:   "The item's first line, a hard break after it.\\\n  The item's second line.",
			prefix: "  "},
		{name: "the paragraph of the nested list's item",
			text:   "The nested item's first line.\\\n    And its second line, which is longer than the first.",
			prefix: "    "},
		{name: "the paragraph of the nested ordered list's item",
			text:   "Ordered\\\n     line.",
			prefix: "     "},
		{name: "the paragraph of the quote in the fifth item",
			text:   "The quote's first line\\\n  > and the quote's last line, the longest line of the list.",
			prefix: "  > "},
		{name: "the code block in the last item's quote, which the second item's quoted code holds after `> `",
			text:   "```\n  > The code line.\n  > ```",
			prefix: "  > > ", ambiguous: true},
	}
	texts := make([]string, len(blocks))
	for index, block := range blocks {
		texts[index] = block.text
	}
	check := func(way string, index int, prefix string, ambiguous bool) {
		t.Helper()
		if block := blocks[index]; prefix != block.prefix || ambiguous != block.ambiguous {
			t.Errorf("%s takes %q (ambiguous %t) %s, want %q (ambiguous %t)",
				block.name, prefix, ambiguous, way, block.prefix, block.ambiguous)
		}
	}
	prefixes, ambiguous := placeRequest(list, texts)
	if len(prefixes) != len(texts) || len(ambiguous) != len(texts) {
		t.Fatalf("the request answers %d prefixes and %d flags for %d blocks", len(prefixes), len(ambiguous), len(texts))
	}
	for index := range blocks {
		check("placed with the request in the list's order", index, prefixes[index], ambiguous[index])
	}
	reversed := slices.Clone(texts)
	slices.Reverse(reversed)
	prefixes, ambiguous = placeRequest(list, reversed)
	if len(prefixes) != len(texts) || len(ambiguous) != len(texts) {
		t.Fatalf("the request in the reverse order answers %d prefixes and %d flags for %d blocks", len(prefixes), len(ambiguous), len(texts))
	}
	for at := range reversed {
		check("placed with the request in the reverse order", len(blocks)-1-at, prefixes[at], ambiguous[at])
	}
	for index, block := range blocks {
		prefix, alone := placedPrefix(list, block.text)
		check("placed alone", index, prefix, alone)
	}
}

var paragraphList struct {
	sync.Once
	list  string
	texts []string
	size  pmdoc.DocumentSize
}

func BenchmarkARequestPlacing256BlocksOfAMebibyteList(b *testing.B) {
	shape := &paragraphList
	shape.Do(func() {
		shape.list, shape.texts = mebibyteListOfParagraphs()
		shape.size = pmdoc.MeasureDocument(shape.list)
		b.Logf("the list is %d bytes and %d elements (counted %t)", shape.size.Bytes, shape.size.Elements, shape.size.Counted)
	})
	if shape.size.TooLong() || shape.size.TooHeavy() {
		b.Fatalf("the list is %d bytes and %d elements (counted %t), past the %d bytes and %d elements one upload may send",
			shape.size.Bytes, shape.size.Elements, shape.size.Counted, pmdoc.MaxDocumentBytes, pmdoc.MaxDocumentElements)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		prefixes, ambiguous := placeRequest(shape.list, shape.texts)
		if len(prefixes) != len(shape.texts) || len(ambiguous) != len(shape.texts) {
			b.Fatalf("the request answers %d prefixes and %d flags for %d paragraphs", len(prefixes), len(ambiguous), len(shape.texts))
		}
		for index, prefix := range prefixes {
			if prefix != "  " || ambiguous[index] {
				b.Fatalf("the prefix of paragraph %d is %q (ambiguous %t), want %q, its item's two columns, and not ambiguous", index, prefix, ambiguous[index], "  ")
			}
		}
	}
}

func listWithManyCopies() (list string, texts []string) {
	texts = make([]string, 256)
	for index := range texts {
		texts[index] = "a\\\n  b"
	}
	return "- ```\n" + strings.Repeat("  a\\\n  b\n", 110_000) + "  ```" + strings.Repeat("\n- a\\\n  b", len(texts)), texts
}

func listWithSharedEnds() (list string, texts []string) {
	texts = make([]string, 256)
	var items strings.Builder
	for index := range texts {
		texts[index] = fmt.Sprintf("front of %03d\\\n  the back", index)
		items.WriteString("\n- " + texts[index])
	}
	return "- ```\n" + strings.Repeat("  the back front of xyz\\\n", 40_254) + "  ```" + items.String(), texts
}

func listWithDistinctCopies() (list string, texts []string) {
	texts = make([]string, 256)
	var copies, items strings.Builder
	for index := range texts {
		texts[index] = fmt.Sprintf("a%03d\\\n  b", index+1)
		items.WriteString("\n- " + texts[index])
	}
	for index := range 324 * len(texts) {
		copies.WriteString("  " + texts[index%len(texts)] + "\n")
	}
	return "- ```\n" + copies.String() + "  ```" + items.String(), texts
}

func listWithDistinctQuotedCopies() (list string, texts []string) {
	texts = make([]string, 256)
	var copies, items strings.Builder
	for index := range texts {
		texts[index] = fmt.Sprintf("a%03d\\\n  > b", index+1)
		items.WriteString("\n- > " + texts[index])
	}
	for index := range 243 * len(texts) {
		copies.WriteString("  > " + texts[index%len(texts)] + "\n")
	}
	return "- ```\n" + copies.String() + "  ```" + items.String(), texts
}

func placeRequestAsDocument(markdown, outer string, texts []string) []string {
	placed := requestPlacements(outer, texts)
	prefixes := make([]string, len(texts))
	var nested [][2]int
	parsed := false
	for index, placement := range placed {
		prefixes[index] = placement.prefix
		if !placement.ambiguous && !placement.unplaced {
			continue
		}
		if !parsed {
			nested, parsed = footnoteParseOf(markdown, "document", true).Nested, true
		}
		if prefix, found := rangedPrefix(markdown, nested, texts[index]); found {
			prefixes[index] = prefix
		}
	}
	return prefixes
}

type manyCopiesShape struct {
	name  string
	build func() (list string, texts []string)

	once     sync.Once
	list     string
	texts    []string
	document string
	size     pmdoc.DocumentSize
	parsed   []string
	unranged int
}

var manyCopiesShapes = []*manyCopiesShape{
	{name: "copies", build: listWithManyCopies},
	{name: "shared-ends", build: listWithSharedEnds},
	{name: "distinct-copies", build: listWithDistinctCopies},
}

func TestARequestPlacesBlocksWithManyCopiesAsTheirDocumentDoes(t *testing.T) {
	t.Parallel()
	for _, shape := range manyCopiesShapes {
		t.Run(shape.name, func(t *testing.T) {
			list, texts := shape.build()
			markdown := list + "\n"
			size := pmdoc.MeasureDocument(markdown)
			t.Logf("the document is %d bytes and %d elements (counted %t)", size.Bytes, size.Elements, size.Counted)
			if size.TooLong() || size.TooHeavy() {
				t.Fatalf("the document is %d bytes and %d elements (counted %t), past the %d bytes and %d elements one upload may send",
					size.Bytes, size.Elements, size.Counted, pmdoc.MaxDocumentBytes, pmdoc.MaxDocumentElements)
			}
			nested := footnoteParseOf(markdown, "document", true).Nested
			parsed := make([]string, len(texts))
			for index, text := range texts {
				prefix, found := rangedPrefix(markdown, nested, text)
				if !found || prefix != "  " {
					t.Fatalf("the parse gives paragraph %d, %q, the prefix %q (found %t), want %q, its item's two columns",
						index, text, prefix, found, "  ")
				}
				parsed[index] = prefix
			}
			prefixes := placeRequestAsDocument(markdown, list, texts)
			if len(prefixes) != len(texts) {
				t.Fatalf("the request answers %d prefixes for %d paragraphs", len(prefixes), len(texts))
			}
			for index, prefix := range prefixes {
				if prefix != parsed[index] {
					t.Errorf("paragraph %d, %q, takes %q placed with the request, want %q, the prefix its document's parse gives it",
						index, texts[index], prefix, parsed[index])
				}
			}
		})
	}
}

func BenchmarkARequestPlacingBlocksWithManyCopiesInOneContainer(b *testing.B) {
	for _, shape := range manyCopiesShapes {
		b.Run(shape.name, func(b *testing.B) {
			shape.once.Do(func() {
				shape.list, shape.texts = shape.build()
				shape.document = shape.list + "\n"
				shape.size = pmdoc.MeasureDocument(shape.document)
				b.Logf("the document is %d bytes and %d elements (counted %t)", shape.size.Bytes, shape.size.Elements, shape.size.Counted)
				nested := footnoteParseOf(shape.document, "document", true).Nested
				shape.parsed = make([]string, len(shape.texts))
				for index, text := range shape.texts {
					prefix, found := rangedPrefix(shape.document, nested, text)
					if !found {
						shape.unranged++
					}
					shape.parsed[index] = prefix
				}
			})
			if shape.size.TooLong() || shape.size.TooHeavy() {
				b.Fatalf("the document is %d bytes and %d elements (counted %t), past the %d bytes and %d elements one upload may send",
					shape.size.Bytes, shape.size.Elements, shape.size.Counted, pmdoc.MaxDocumentBytes, pmdoc.MaxDocumentElements)
			}
			if shape.unranged > 0 {
				b.Fatalf("the parse of the document gives %d of its %d paragraphs no range", shape.unranged, len(shape.texts))
			}
			footnoteParseOf(shape.document, "document", true)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				prefixes := placeRequestAsDocument(shape.document, shape.list, shape.texts)
				if len(prefixes) != len(shape.texts) {
					b.Fatalf("the request answers %d prefixes for %d paragraphs", len(prefixes), len(shape.texts))
				}
				for index, prefix := range prefixes {
					if prefix != shape.parsed[index] {
						b.Fatalf("paragraph %d takes %q placed with the request, want %q, the prefix its document's parse gives it", index, prefix, shape.parsed[index])
					}
				}
			}
		})
	}
}

// The batched reference read answers each document block that its request's placement leaves
// unplaced the tree that the block's document's parse gives it. The document is the list of
// listWithDistinctQuotedCopies and the newline the renderer writes after a document's last line,
// which an upload stores as it stands: 256 paragraphs, each in a quote inside an item of one
// top-level list, whose first item holds a code block of copies of the paragraphs' bytes, each
// after a lead that writes the paragraphs' own prefix, `  > `. The block index records a
// container for each paragraph, and their outermost container's stored text is the list. One
// request names the 256 paragraphs in order, with trees. Placed in that order with one budget for
// the request, as the read places them (requestPlacements), each paragraph's placement would be
// charged at each of the 62,208 copies and the 256 paragraphs, whichever paragraph's bytes they
// hold, so the budget places the first 4, runs out in the fifth, and leaves it and the 251 after
// it unplaced, with the prefix of a block whose containers the block index does not record, which
// is none. The read hands each unplaced paragraph to its document's parse (calledFootnotes), which
// gives it the prefix `  > ` that the lead of its range writes (rangedPrefix). So each of the 256
// paragraphs, placed or unplaced, answers the tree of its text with `  > ` taken off its later
// line, one paragraph of `aNNN`, a hard break and `b`, and not the tree of its text as it stands, a
// paragraph `aNNN\` and then a quote of `b`.
func TestTheReferenceTargetsReadDrawsAnUnplacedBlockAsItsDocumentsParseDoes(t *testing.T) {
	t.Parallel()
	list, texts := listWithDistinctQuotedCopies()
	document := list + "\n"
	size := pmdoc.MeasureDocument(document)
	t.Logf("the document is %d bytes and %d elements (counted %t)", size.Bytes, size.Elements, size.Counted)
	if size.TooLong() || size.TooHeavy() {
		t.Fatalf("the document is %d bytes and %d elements (counted %t), past the %d bytes and %d elements one upload may send",
			size.Bytes, size.Elements, size.Counted, pmdoc.MaxDocumentBytes, pmdoc.MaxDocumentElements)
	}
	handler, database := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "TBU")
	issue := createReferenceAPIIssue(t, handler, "TBU")
	uploaded := uploadIssueDocument(t, handler, issue.Key, "unplaced-quoted-copies.md", document)
	if stored := versionText(t, database, uploaded.ID, 1); stored != document {
		t.Fatalf("the document's version 1 stores %d bytes that are not the %d bytes it was sent", len(stored), len(document))
	}

	ctx := context.Background()
	ids := blockIDsByText(t, handler, uploaded.ID)
	blocks := make([]refs.DocumentBlock, len(texts))
	references := make([]string, len(texts))
	for index, text := range texts {
		id := ids[text]
		if id == "" {
			t.Fatalf("the document lists no block for paragraph %d, %q", index, text)
		}
		if stored := storedBlockText(t, database, uploaded.ID, id); stored != text {
			t.Fatalf("paragraph %d's stored text is %q, want %q, its later line carrying its item's and its quote's `  > `", index, stored, text)
		}
		blocks[index] = refs.DocumentBlock{ArtifactID: uploaded.ID, BlockID: id}
		references[index] = refs.BlockRef("dispatch://"+issue.Key+"/artifact/"+uploaded.Slug, id)
	}
	outermost, err := refs.OutermostContainers(ctx, database.Pool, blocks)
	if err != nil {
		t.Fatalf("read the paragraphs' outermost container: %v", err)
	}
	for index, block := range blocks {
		outer, held := outermost.Of(block)
		if !held {
			t.Fatalf("paragraph %d, %q, has no outermost container in the block index, which records no container for it, want the list", index, texts[index])
		}
		if outer != list {
			t.Fatalf("paragraph %d's outermost container is %d bytes, want the list, the document's %d bytes but its last newline",
				index, len(outer), len(list))
		}
	}

	placements := requestPlacements(list, texts)
	unplaced := make([]bool, len(texts))
	placedCount, unplacedCount := 0, 0
	for index, placement := range placements {
		if placement.ambiguous {
			t.Fatalf("the request's placement answers paragraph %d, %q, ambiguous, want every place's lead to write `  > `", index, texts[index])
		}
		if unplaced[index] = placement.unplaced; unplaced[index] {
			unplacedCount++
		} else {
			placedCount++
		}
	}
	t.Logf("the request's placement places %d paragraphs and leaves %d unplaced", placedCount, unplacedCount)
	if placedCount == 0 || unplacedCount == 0 {
		t.Fatalf("the request's placement places %d paragraphs and leaves %d unplaced, want at least one of each", placedCount, unplacedCount)
	}

	read := decodeBody[displaymodel.ReferenceTargets](t, treesRequest(t, handler, referenceTargetsOf(references...), true)).Targets
	if len(read) != len(texts) {
		t.Fatalf("the read answered %d members, want one for each of the %d paragraphs", len(read), len(texts))
	}
	for index, member := range read {
		if member.Gone || member.TextTree == nil {
			t.Fatalf("paragraph %d, %q: the member %#v, want one that is not gone, with a text_tree", index, texts[index], member)
		}
	}

	nested := footnoteParseOf(document, uploaded.ID, true).Nested
	for index, text := range texts {
		what := "placed"
		if unplaced[index] {
			what = "unplaced"
		}
		prefix, found := rangedPrefix(document, nested, text)
		if !found || prefix != "  > " {
			t.Fatalf("the parse gives paragraph %d, %q, the prefix %q (found %t), want %q, its item's and its quote's", index, text, prefix, found, "  > ")
		}
		number := fmt.Sprintf("a%03d", index+1)
		content := withoutPrefix(text, prefix)
		if content != number+"\\\nb" {
			t.Fatalf("paragraph %d, %q, with %q taken off is %q, want %q", index, text, prefix, content, number+"\\\nb")
		}
		want := pmdoc.DisplayJSON(content, pmdoc.DisplayLatest)
		var root footnotedTreeNode
		if err := json.Unmarshal(want, &root); err != nil {
			t.Fatalf("decode the tree %s: %v", want, err)
		}
		if len(root.Content) != 1 || root.Content[0].Type != "paragraph" || len(root.Content[0].Content) != 3 ||
			root.Content[0].Content[0].Text != number || root.Content[0].Content[1].Type != "hardbreak" || root.Content[0].Content[2].Text != "b" {
			t.Fatalf("the tree of %q is\n\t%s\nwant one paragraph of %q, a hard break and %q", content, want, number, "b")
		}
		if got := json.RawMessage(read[index].TextTree); !bytes.Equal(sameShape(t, got), sameShape(t, want)) {
			t.Errorf("paragraph %d, %q, %s by the request, answers the text_tree\n\t%s\nwant the tree its document's parse gives it, of %q\n\t%s",
				index, text, what, got, content, want)
		}
	}
}
