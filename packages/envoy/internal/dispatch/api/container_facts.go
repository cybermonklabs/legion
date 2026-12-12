package api

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// containerFacts is the container syntax the editor's parser records in a text
// (pmdoc.ReadSyntax), each list in the order of its first byte: each line's prefix of each block
// quote (the root's quotePrefixes), each list item's marker (its marker fact) with where its first
// child starts and whether it is a task item, and each footnote definition's label (its label
// fact) with where its first child starts. A block's prefix is read off them at the block's place
// (prefix), so no rule of the renderer's, and no Markdown grammar of this package's, says what a
// container writes.
type containerFacts struct {
	quotes  []quotePrefixFact
	markers []listMarkerFact
	labels  []footnoteLabelFact
}

// quotePrefixFact is one line's prefix of one block quote: its `>` from start, and the space or
// tab after it the prefix takes, to end.
type quotePrefixFact struct{ start, end int }

// listMarkerFact is a list item's marker from start, and the spaces after it that the item's
// content column counts, to content; first is where the item's first child starts, -1 where it
// holds none, and task is whether the item is a task item, whose checkbox stands from content to
// first.
type listMarkerFact struct {
	start, content, first int
	task                  bool
}

// footnoteLabelFact is a footnote definition's label from start, `[^` on, and first where the
// definition's first child starts, -1 where it holds none.
type footnoteLabelFact struct{ start, first int }

// readContainerFacts reads text's container facts off the parser's syntax tree. An error is the
// Markdown engine's.
func readContainerFacts(text string) (containerFacts, error) {
	tree, err := pmdoc.ReadSyntax(text)
	if err != nil {
		return containerFacts{}, err
	}
	var facts containerFacts
	if tree.Data != nil {
		for _, quote := range tree.Data.QuotePrefixes {
			facts.quotes = append(facts.quotes, quotePrefixFact{start: quote.Start, end: quote.End})
		}
	}
	firstChild := func(node *pmdoc.SyntaxNode) int {
		if len(node.Children) == 0 {
			return -1
		}
		return node.Children[0].From
	}
	pmdoc.WalkSyntax(tree, func(node *pmdoc.SyntaxNode) bool {
		if node.Data == nil {
			return true
		}
		switch {
		case node.Type == "listItem" && node.Data.Marker != nil:
			facts.markers = append(facts.markers, listMarkerFact{
				start: node.Data.Marker.Start, content: node.Data.Marker.ContentStart,
				first: firstChild(node), task: node.Checked != nil,
			})
		case node.Type == "footnoteDefinition" && node.Data.Label != nil:
			facts.labels = append(facts.labels, footnoteLabelFact{start: node.Data.Label.Start, first: firstChild(node)})
		}
		return true
	})
	slices.SortFunc(facts.quotes, func(a, b quotePrefixFact) int { return a.start - b.start })
	slices.SortFunc(facts.markers, func(a, b listMarkerFact) int { return a.start - b.start })
	slices.SortFunc(facts.labels, func(a, b footnoteLabelFact) int { return a.start - b.start })
	return facts, nil
}

// factAt is the fact of facts, sorted by start, that starts at offset, and false where none does.
func factAt[T any](facts []T, offset int, start func(T) int) (T, bool) {
	index, found := slices.BinarySearchFunc(facts, offset, func(fact T, offset int) int { return start(fact) - offset })
	if !found {
		var none T
		return none, false
	}
	return facts[index], true
}

// prefix is what the containers of a block of text that starts at start write before each of the
// block's lines after the first, read off the text's own container syntax at the block's place:
// the bytes before start on its line, its lead, from the first on. A block quote's prefix is kept
// as the text writes it; a list item's marker, with the spaces after it the item's content column
// counts, is written as as many spaces, and a task item's checkbox after them as nothing, since a
// later line of the item stands at its content column; a footnote definition's label, up to the
// definition's first block, is written as the definition's four columns (footnoteIndent); and a
// space is kept. ok is false for a lead holding any other byte, which no container writes before
// a block: code text, say, at a place a placement tests that is no block's.
//
// For text the writer wrote, that is what the writer writes before each later line of the block
// (pmdoc's renderer.block and renderer.list): a quote's `> `, a marker's width in spaces, nothing
// for a checkbox, four columns for a definition.
func (facts containerFacts) prefix(text string, start int) (prefix string, ok bool) {
	var written strings.Builder
	for at := lineStart(text, start); at < start; {
		if quote, found := factAt(facts.quotes, at, func(fact quotePrefixFact) int { return fact.start }); found && quote.end <= start {
			written.WriteString(text[at:quote.end])
			at = quote.end
			continue
		}
		if marker, found := factAt(facts.markers, at, func(fact listMarkerFact) int { return fact.start }); found && marker.content <= start {
			writeSpaces(&written, marker.content-marker.start)
			at = marker.content
			if marker.task && marker.first > at && marker.first <= start {
				at = marker.first
			}
			continue
		}
		if label, found := factAt(facts.labels, at, func(fact footnoteLabelFact) int { return fact.start }); found && label.first > at && label.first <= start {
			written.WriteString(footnoteIndent)
			at = label.first
			continue
		}
		if text[at] != ' ' {
			return "", false
		}
		written.WriteByte(' ')
		at++
	}
	return written.String(), true
}
