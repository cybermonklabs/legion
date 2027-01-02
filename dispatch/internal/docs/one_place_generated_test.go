package docs

import (
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
)

const (
	onePersonSeeds = 24
	onePersonSteps = 4
)

func TestOnePersonsEditsLeaveTheCommentOnItsOwnWords(t *testing.T) {
	t.Parallel()
	requireOnePersonsEdits(t, quotedOnePlace(onePlaceText, "blue sky"), onePersonFault)
}

func TestOnePersonsEditsLeaveTheCommentBesideWordsOfItsQuote(t *testing.T) {
	t.Parallel()
	requireOnePersonsEdits(t, quotedOnePlace("Intro.\n\ntrueblue blue sky skyline.\n\nTail.\n", "blue sky"), onePersonFault)
}

func TestOnePersonsEditsLeaveTheCommentBesideWordsOfItsQuoteAndAHyphen(t *testing.T) {
	t.Parallel()
	requireOnePersonsEdits(t, quotedOnePlace("Intro.\n\nsky-blue blue sky sky-high.\n\nTail.\n", "blue sky"), onePersonFault)
}

func TestOnePersonsEditsLeaveTheCommentBesideWordsOfItsQuoteInAPathAndAShortForm(t *testing.T) {
	t.Parallel()
	requireOnePersonsEdits(t, quotedOnePlace("Intro.\n\ndocs/blue blue sky sky's.\n\nTail.\n", "blue sky"), onePersonFault)
}

func TestOnePersonsEditsLeaveTheCommentBesideWordsOfItsQuoteAndSigns(t *testing.T) {
	t.Parallel()
	requireOnePersonsEdits(t, quotedOnePlace("Intro.\n\n+blue blue sky sky% sky++.\n\nTail.\n", "blue sky"), onePersonFault)
}

func TestOnePersonsEditsLeaveTheCommentBetweenLinesWithWordsOfItsQuote(t *testing.T) {
	t.Parallel()
	requireOnePersonsEdits(t, quotedOnePlace("Intro.\n\nIt is blue\\\nblue sky\\\nsky is grey.\n\nTail.\n", "blue sky"), onePersonFault)
}

func TestOnePersonsEditsLeaveTheCommentBetweenParagraphsWithWordsOfItsQuote(t *testing.T) {
	t.Parallel()
	requireOnePersonsEdits(t, quotedOnePlace("Intro.\n\nrisky blue\n\nblue sky\n\nskyline report.\n\nTail.\n", "blue sky"), onePersonFault)
}

func TestOnePersonsEditsLeaveTheCommentOnARuleUnderFrontMatter(t *testing.T) {
	t.Parallel()
	requireOnePersonsEdits(t, quotedOnePlace("---\ntitle: Demo\n---\n\n--- up we go.\n\nTail.\n", "--- up"), onePersonFault)
}

func TestOnePersonsEditsLeaveTheCommentOnAColumn(t *testing.T) {
	t.Parallel()
	requireOnePersonsEdits(t, func(t *testing.T, service *Service) *onePlaceDocument {
		d := newOnePlaceText(t, service, "Intro.\n\n| h1 | h2 |\n| :--- | :--- |\n| a1 | blue sky |\n| a2 | red sea |\n\nOther.\n\nTail.\n")
		d.anchorOnBlocks(t, onePlaceOpenComment, 4, 6)
		d.settle(t)
		return d
	}, onePersonColumnFault)
}

func quotedOnePlace(text, quote string) func(*testing.T, *Service) *onePlaceDocument {
	return func(t *testing.T, service *Service) *onePlaceDocument {
		t.Helper()
		return newOnePlaceDocument(t, service, text, quote, onePlaceOpenComment)
	}
}

// requireOnePersonsEdits settles documents of one kind after random edits of one person. Each kind is a test of its
// own, because the time limit of a test counts all its subtests.
func requireOnePersonsEdits(
	t *testing.T,
	document func(t *testing.T, service *Service) *onePlaceDocument,
	faultOf func(comment onePlaceAnchor, before, after *pmdoc.Node, row onePlaceStoredRow) string,
) {
	t.Helper()
	service := newOnePlaceService(t)
	for seed := range uint64(onePersonSeeds) {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			chosen := rand.New(rand.NewPCG(seed, 1))
			d := document(t, service)
			comment := d.anchors[0]
			var steps []string
			for range onePersonSteps {
				d.peerEdits(t, func(_ *testing.T, tree *pmdoc.Node) {
					steps = append(steps, onePersonStep(chosen, tree, comment))
				})
			}
			before := liveTree(t, service, d.artifactID)
			d.settle(t)
			after, row := persistedProofTree(t, service.store, d.artifactID), d.row(t, comment)
			if fault := faultOf(comment, before, after, row); fault != "" {
				t.Errorf("seed %d: %s\nthe steps:\n\t%s\nbefore the settlement:\n\t%s\nafter it:\n\t%s\nthe row:\n\t%s", seed, fault,
					strings.Join(steps, "\n\t"), drawPlaces(before, comment.mark, comment.id), drawPlaces(after, comment.mark, comment.id), row.raw)
			}
		})
	}
}

func onePersonStep(chosen *rand.Rand, tree *pmdoc.Node, comment onePlaceAnchor) string {
	type marked struct {
		block *pmdoc.Node
		run   int
	}
	var own []marked
	var splittable []int
	for index, block := range tree.Children {
		if block.Type == "paragraph" && len(pmdoc.TextContent(block)) > 1 {
			splittable = append(splittable, index)
		}
	}
	blocks := onePlaceTextblocks(tree)
	for _, block := range blocks {
		for run, node := range block.Children {
			if carriesOnePlaceMark(node, comment.mark, comment.id) {
				own = append(own, marked{block, run})
			}
		}
	}
	take := func() []*pmdoc.Node {
		at := own[chosen.IntN(len(own))]
		run := at.block.Children[at.run]
		from := chosen.IntN(len(run.Text))
		to := from + 1 + chosen.IntN(len(run.Text)-from)
		before, rest := splitRuns([]*pmdoc.Node{run}, from)
		taken, after := splitRuns(rest, to-from)
		at.block.Children = slices.Concat(at.block.Children[:at.run], before, after, at.block.Children[at.run+1:])
		return taken
	}
	paste := func(block *pmdoc.Node, runs []*pmdoc.Node) int {
		at := chosen.IntN(len(pmdoc.TextContent(block)) + 1)
		left, right := splitRuns(block.Children, at)
		block.Children = slices.Concat(left, runs, right)
		return at
	}
	switch chosen.IntN(7) {
	case 0:
		at := own[chosen.IntN(len(own))]
		run := at.block.Children[at.run]
		letter := chosen.IntN(len(run.Text))
		run.Text = run.Text[:letter] + "x" + run.Text[letter+1:]
		return fmt.Sprintf("changed the letter %d of the own words, now %q", letter, run.Text)
	case 1:
		at := own[chosen.IntN(len(own))]
		run := at.block.Children[at.run]
		run.Text += "!"
		return fmt.Sprintf("typed at the end of the own words, now %q", run.Text)
	case 2:
		index := splittable[chosen.IntN(len(splittable))]
		block := tree.Children[index]
		at := 1 + chosen.IntN(len(pmdoc.TextContent(block))-1)
		first, later := splitRuns(block.Children, at)
		added := &pmdoc.Node{Type: block.Type, Attrs: block.Attrs, Children: later}
		added.SetID(pmdoc.MintBlockID())
		block.Children = first
		tree.Children = slices.Insert(tree.Children, index+1, added)
		return fmt.Sprintf("pressed Enter at %d in block %d", at, index)
	case 3:
		taken := take()
		index := chosen.IntN(len(blocks))
		at := paste(blocks[index], taken)
		return fmt.Sprintf("cut %q and pasted it at %d in block %d", taken[0].Text, at, index)
	case 4:
		taken := take()
		added := &pmdoc.Node{Type: "paragraph", Children: taken}
		added.SetID(pmdoc.MintBlockID())
		first := 0
		if tree.Children[0].Type == "frontmatter" {
			first = 1
		}
		index := first + chosen.IntN(len(tree.Children)+1-first)
		tree.Children = slices.Insert(tree.Children, index, added)
		return fmt.Sprintf("cut %q and pasted it as block %d", taken[0].Text, index)
	case 5:
		if len(own) == 1 && len(own[0].block.Children[own[0].run].Text) == 1 {
			return "left the one letter of the own words"
		}
		taken := take()
		if len(own) == 1 && !slices.ContainsFunc(own[0].block.Children, func(run *pmdoc.Node) bool { return carriesOnePlaceMark(run, comment.mark, comment.id) }) {
			paste(own[0].block, taken)
			return fmt.Sprintf("cut %q and pasted it in the same block", taken[0].Text)
		}
		return fmt.Sprintf("deleted %q", taken[0].Text)
	default:
		index := chosen.IntN(len(blocks))
		at := paste(blocks[index], []*pmdoc.Node{{Type: "text", Text: " and "}})
		return fmt.Sprintf("pasted unmarked words at %d in block %d", at, index)
	}
}

type onePersonRun struct {
	blocks []int
	texts  []string
}

func (r onePersonRun) text() string { return strings.Join(r.texts, " ") }

func onePersonRuns(tree *pmdoc.Node, comment onePlaceAnchor) []onePersonRun {
	var runs []onePersonRun
	open := false
	for index, block := range onePlaceTextblocks(tree) {
		for _, node := range block.Children {
			if !carriesOnePlaceMark(node, comment.mark, comment.id) {
				if open = open && node.Type == "hardbreak"; open {
					texts := runs[len(runs)-1].texts
					texts[len(texts)-1] = strings.TrimSuffix(texts[len(texts)-1], " ") + " "
				}
				continue
			}
			if !open {
				runs, open = append(runs, onePersonRun{}), true
			}
			run := &runs[len(runs)-1]
			if !slices.Contains(run.blocks, index) {
				run.blocks, run.texts = append(run.blocks, index), append(run.texts, "")
			}
			run.texts[len(run.texts)-1] += node.Text
		}
	}
	return runs
}

func onePersonFault(comment onePlaceAnchor, before, after *pmdoc.Node, row onePlaceStoredRow) string {
	if drawPlaces(before, "", "") != drawPlaces(after, "", "") {
		return "the settlement changed the text"
	}
	own := onePersonRuns(before, comment)
	holdsQuote := slices.ContainsFunc(own, func(run onePersonRun) bool {
		return strings.Contains(withoutSpace(run.text()), withoutSpace(comment.quote))
	})
	quotedBesideOthers := slices.ContainsFunc(own, func(run onePersonRun) bool {
		return len(own) > 1 && strings.Contains(run.text(), comment.quote) ||
			len(run.texts) > 1 && slices.ContainsFunc(run.texts, func(text string) bool { return strings.Contains(text, comment.quote) })
	})
	named := namedBlock(before, comment.block)
	ownInNamed := slices.ContainsFunc(own, func(run onePersonRun) bool {
		return slices.ContainsFunc(run.blocks, func(block int) bool { return named == fmt.Sprintf("block %d", block) })
	})
	if !holdsQuote && !ownInNamed && slices.ContainsFunc(onePlaceTextblocks(before), func(block *pmdoc.Node) bool {
		return block.ID() == comment.block && strings.Contains(onePersonText(block.Children), comment.quote)
	}) {
		switch {
		case len(onePersonRuns(after, comment)) > 0:
			return "the comment stands on other words, though its block holds its quote without the mark"
		case !row.orphaned:
			return "the comment has no mark and is no orphan"
		case row.quote != comment.quote:
			return fmt.Sprintf("the orphan's quote is %q, want %q", row.quote, comment.quote)
		}
		return ""
	}
	if !slices.Equal(onePersonMarks(before, comment), onePersonMarks(after, comment)) {
		return "the comment does not stand on all its own words and on them alone"
	}
	if row.orphaned {
		return "the comment is an orphan and still has a mark"
	}
	if row.block != "" && namedBlock(after, row.block) == "no block of the document" {
		return "the row names a block that is gone"
	}
	if quotedBesideOthers {
		if row.quote != comment.quote || row.block != comment.block && named != "no block of the document" {
			return fmt.Sprintf("the row has the quote %q and names %s, want them as they were beside other words", row.quote, namedBlock(after, row.block))
		}
		return ""
	}
	var blocks []int
	for _, run := range own {
		blocks = append(blocks, run.blocks...)
	}
	blocks = slices.Compact(blocks)
	if len(blocks) > 1 {
		quote := ""
		for _, run := range own {
			if len(own) == 1 || !ownInNamed || slices.ContainsFunc(run.blocks, func(block int) bool { return named == fmt.Sprintf("block %d", block) }) {
				quote += run.text()
			}
		}
		if missing := wordsMissing(row.quote, quote); missing != "" {
			return fmt.Sprintf("the quote is %q, and lacks %q of the marked words", row.quote, missing)
		}
		return ""
	}
	if block, want := namedBlock(after, row.block), fmt.Sprintf("block %d", blocks[0]); block != want {
		return fmt.Sprintf("the row names %s, and the comment stands in %s", block, want)
	}
	if row.quote == comment.quote && quotedOnItsMark(onePlaceTextblocks(after)[blocks[0]], comment) {
		return ""
	}
	marked := onePlaceTextblocks(after)[blocks[0]].Children
	isOwn := func(run *pmdoc.Node) bool { return carriesOnePlaceMark(run, comment.mark, comment.id) }
	for !isOwn(marked[len(marked)-1]) {
		marked = marked[:len(marked)-1]
	}
	marked = marked[slices.IndexFunc(marked, isOwn):]
	quote := onePersonText(marked)
	if words := withoutSpace(onePersonText(slices.DeleteFunc(slices.Clone(marked), func(run *pmdoc.Node) bool { return !isOwn(run) }))); words != withoutSpace(quote) {
		if withoutSpace(row.quote) != words {
			return fmt.Sprintf("the quote is %q, want the marked words alone of %q", row.quote, quote)
		}
		return ""
	}
	if row.quote != quote {
		return fmt.Sprintf("the quote is %q, want %q", row.quote, quote)
	}
	return ""
}

func wordsMissing(text, words string) string {
	words = withoutSpace(words)
	for _, letter := range withoutSpace(text) {
		words = strings.TrimPrefix(words, string(letter))
	}
	return words
}

func onePersonText(runs []*pmdoc.Node) string {
	var text strings.Builder
	broken := false
	for _, run := range runs {
		if run.Type == "hardbreak" && !broken {
			text.WriteString(" ")
		}
		text.WriteString(run.Text)
		broken = run.Type == "hardbreak"
	}
	return text.String()
}

func quotedOnItsMark(block *pmdoc.Node, comment onePlaceAnchor) bool {
	text, marked := " ", []bool{false}
	for _, run := range block.Children {
		words := pmdoc.TextContent(run)
		text += words
		marked = append(marked, slices.Repeat([]bool{carriesOnePlaceMark(run, comment.mark, comment.id)}, len(words))...)
	}
	asWords := regexp.MustCompile(`\s[\p{Ps}\p{Pi}\p{Pf}"']*(` + regexp.QuoteMeta(comment.quote) + `)[\p{Pe}\p{Pi}\p{Pf}"'.,;:!?…]*($|\s)`)
	for from := 0; ; {
		at := asWords.FindStringSubmatchIndex(text[from:])
		if at == nil {
			return false
		}
		if slices.Contains(marked[from+at[2]:from+at[3]], true) {
			return true
		}
		from += at[2] + 1
	}
}

func onePersonColumnFault(comment onePlaceAnchor, before, after *pmdoc.Node, row onePlaceStoredRow) string {
	part := func(tree *pmdoc.Node, table bool) *pmdoc.Node {
		return &pmdoc.Node{Type: tree.Type, Children: slices.DeleteFunc(slices.Clone(tree.Children), func(block *pmdoc.Node) bool { return (block.Type == "table") != table })}
	}
	draw := func(tree *pmdoc.Node) string {
		return strings.ReplaceAll(withoutSpace(drawPlaces(tree, comment.mark, comment.id)), "[]", "")
	}
	var own string
	textblocks, cells := onePlaceTextblocks(before), onePlaceTextblocks(part(before, true))
	for _, run := range onePersonRuns(before, comment) {
		if slices.ContainsFunc(run.blocks, func(block int) bool { return slices.Contains(cells, textblocks[block]) }) {
			own += withoutSpace(run.text())
		}
	}
	switch {
	case own == "":
		return onePersonFault(comment, before, after, row)
	case drawPlaces(before, "", "") != drawPlaces(after, "", ""):
		return "the settlement changed the text"
	case row.orphaned:
		return "the comment is an orphan, though its table holds its words"
	case draw(after) != draw(before):
		return "the comment does not stand on all its own words and on them alone"
	case withoutSpace(row.quote) != own && !(row.quote == comment.quote && strings.Contains(own, withoutSpace(comment.quote))):
		return fmt.Sprintf("the quote is %q, want the words of the marked cells and those that follow them without a break", row.quote)
	}
	return ""
}

func onePersonMarks(tree *pmdoc.Node, comment onePlaceAnchor) []bool {
	var marks []bool
	for _, block := range onePlaceTextblocks(tree) {
		for _, run := range block.Children {
			marks = append(marks, slices.Repeat([]bool{carriesOnePlaceMark(run, comment.mark, comment.id)}, len(run.Text))...)
		}
	}
	return marks
}
