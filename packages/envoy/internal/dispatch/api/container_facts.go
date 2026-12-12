package api

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// containerFacts is the container syntax the editor's parser records in a text
// (pmdoc.ReadSyntax), each list in the order of its first byte: each line's prefix of each block
// quote (the root's quotePrefixes), each list item's marker (its marker fact) with where its first
// child starts and whether it is a task item, and each container with where each of its lines
// starts its content (containerSpan). What a block's containers take off its later lines is read
// off them at the block's place (cuts), so no rule of the renderer's, and no Markdown grammar of
// this package's, says what a container writes.
type containerFacts struct {
	quotes     []quotePrefixFact
	markers    []listMarkerFact
	labels     []footnoteLabelFact
	containers []containerSpan
	codeLeads  []codeLeadFact
}

// codeLeadFact is a run of a code block's or a code span's characters that starts with spaces or
// tabs: start, where it starts, lead, the columns the run of spaces and tabs it starts with
// reaches in the text as the parser counts them, rest, how many of those are the virtual spaces
// left of a tab the containers or the code's indentation took only part of (the node's
// valueStarts and valueLeads), and span, whether it is a code span's.
type codeLeadFact struct {
	start, lead, rest int
	span              bool
}

// footnoteLabelFact is a footnote definition's label from start, `[^` on, and first where the
// definition's first child starts, -1 where it holds none.
type footnoteLabelFact struct{ start, first int }

// footnoteIndent is what a footnote definition writes before each line of its content after the
// line its label opens, the renderer's definitionIndent (pmdoc's renderer.block): four columns,
// whether its first block stands on the label's line or on the line after it.
const footnoteIndent = "    "

// quotePrefixFact is one line's prefix of one block quote: its `>` from start to marker, and the
// space or tab after it the prefix takes, to end.
type quotePrefixFact struct{ start, marker, end int }

// listMarkerFact is a list item's marker from start to end, and the spaces after it that the
// item's content column counts, to content; first is where the item's first child starts, -1
// where it holds none, and task is whether the item is a task item, whose checkbox stands from
// content to first.
type listMarkerFact struct {
	start, end, content, first int
	task                       bool
}

// containerSpan is a block quote, a list, a footnote definition or a container directive the
// parser read, from from to to, and starts, where each line it goes on to starts its content past
// its own prefix and every prefix around it, in line order (the node's contentStarts, or its
// directive's), with columns, the column the run of spaces and tabs at each start reaches (the
// node's contentColumns).
type containerSpan struct {
	from, to int
	starts   []int
	columns  []int
}

// readContainerFacts reads text's container facts off the parser's syntax tree. An error is the
// Markdown engine's.
func readContainerFacts(text string) (containerFacts, error) {
	tree, err := pmdoc.ReadSyntax(text)
	if err != nil {
		return containerFacts{}, err
	}
	return containerFactsOf(tree), nil
}

// containerFactsOf is the container facts the parser recorded in tree, the syntax tree of a text.
func containerFactsOf(tree *pmdoc.SyntaxNode) containerFacts {
	var facts containerFacts
	if tree.Data != nil {
		for _, quote := range tree.Data.QuotePrefixes {
			facts.quotes = append(facts.quotes, quotePrefixFact{start: quote.Start, marker: quote.MarkerEnd, end: quote.End})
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
			marker := node.Data.Marker
			facts.markers = append(facts.markers, listMarkerFact{
				start: marker.Start, end: marker.End, content: marker.ContentStart,
				first: firstChild(node), task: node.Checked != nil,
			})
		case node.Type == "blockquote" || node.Type == "list" || node.Type == "footnoteDefinition":
			if node.Type == "footnoteDefinition" && node.Data.Label != nil {
				facts.labels = append(facts.labels, footnoteLabelFact{start: node.Data.Label.Start, first: firstChild(node)})
			}
			facts.containers = append(facts.containers, containerSpan{from: node.From, to: node.To, starts: node.Data.ContentStarts, columns: node.Data.ContentColumns})
		case node.Type == "containerDirective" && node.Data.Directive != nil:
			facts.containers = append(facts.containers, containerSpan{from: node.From, to: node.To, starts: node.Data.Directive.ContentStarts, columns: node.Data.ContentColumns})
		case (node.Type == "code" || node.Type == "inlineCode") && len(node.Data.ValueStarts) == len(node.Data.ValueLeads):
			for index, start := range node.Data.ValueStarts {
				lead := node.Data.ValueLeads[index]
				facts.codeLeads = append(facts.codeLeads, codeLeadFact{start: start, lead: lead.Lead, rest: lead.Rest, span: node.Type == "inlineCode"})
			}
		}
		return true
	})
	slices.SortFunc(facts.quotes, func(a, b quotePrefixFact) int { return a.start - b.start })
	slices.SortFunc(facts.markers, func(a, b listMarkerFact) int { return a.start - b.start })
	slices.SortStableFunc(facts.containers, func(a, b containerSpan) int { return a.from - b.from })
	slices.SortFunc(facts.labels, func(a, b footnoteLabelFact) int { return a.start - b.start })
	slices.SortFunc(facts.codeLeads, func(a, b codeLeadFact) int { return a.start - b.start })
	return facts
}

// markerAt is where the container marker the parser read at offset ends, a quote's `>` or a list
// item's marker, with quoted true for a quote's, and -1 where it read none there.
func (facts containerFacts) markerAt(offset int) (end int, quoted bool) {
	if quote, found := factAt(facts.quotes, offset, func(fact quotePrefixFact) int { return fact.start }); found {
		return quote.marker, true
	}
	if marker, found := factAt(facts.markers, offset, func(fact listMarkerFact) int { return fact.start }); found {
		return marker.end, false
	}
	return -1, false
}

// runColumns is the column the parser counted at the end of each run of spaces and tabs in text
// that starts at a content start, keyed by where the run ends: starts and columns (a typed
// block's own, as columnsOff takes them) and every container's. Each column is the parser's
// count from the line's start, where a tab reaches its next stop of four, so a reader writes a
// run as spaces without counting tabs itself. A list of starts whose columns the parser did not
// record one for one is left out.
func (facts containerFacts) runColumns(text string, starts, columns []int) map[int]int {
	reached := map[int]int{}
	add := func(starts, columns []int) {
		if len(starts) != len(columns) {
			return
		}
		for index, start := range starts {
			if start >= 0 && start <= len(text) {
				reached[runEnd(text, start)] = columns[index]
			}
		}
	}
	add(starts, columns)
	for _, container := range facts.containers {
		add(container.starts, container.columns)
	}
	return reached
}

// writeCodeLead writes the run of spaces and tabs in text from from to end, which reaches the
// column reached from the column before, and the rest of its line up to lineEnd, where a run of a
// code block's code or of a code span's characters starts in the run (codeLeadFact), and reports
// whether it did. The columns up to where the code starts are the containers' and the code
// block's indentation and are written as spaces; from there the code is written as the parser
// reads it: the rest of a tab the containers or the indentation took only part of as spaces, then
// the line's bytes as they stand, so a tab of the code stays a tab.
//
// shifted reports a code span's run whose spaces and tabs hold a tab. Such a tab stands columns
// earlier in the cut than in the text, and a tab reaches the next stop from where it stands, so the
// line's words can start at another column and the line read as another block: a code block's
// line is code past its indentation whatever its words, and a code span's is not. Where spanTabs
// is false, such a run is not written, and its caller writes it as spaces.
func (facts containerFacts) writeCodeLead(written *strings.Builder, text string, from, end, reached, before, lineEnd int, spanTabs bool) (wrote, shifted bool) {
	index, _ := slices.BinarySearchFunc(facts.codeLeads, from, func(lead codeLeadFact, offset int) int { return lead.start - offset })
	if index == len(facts.codeLeads) || facts.codeLeads[index].start > end {
		return false, false
	}
	lead := facts.codeLeads[index]
	shifted = lead.span && strings.IndexByte(text[lead.start:end], '\t') >= 0
	if shifted && !spanTabs {
		return false, false
	}
	writeSpaces(written, reached-lead.lead-before)
	writeSpaces(written, lead.rest)
	written.WriteString(text[lead.start:lineEnd])
	return true, shifted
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
// a block: code text, say, at a place a placement tests that is no block's. The placement tells
// two places of a block's bytes apart by it (containerIndex.place), and cuts no line by it.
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

// cuts is how many bytes the containers of a block take off the start of each of its lines after
// the first, where block, the block's stored text, stands at start in text, read off the content
// starts the parser recorded for each container around start (containerSpan): on each such line,
// where the innermost of them that goes on to the line starts its content, less the line's start,
// and 0 for a line none of them goes on to, such as a paragraph's lazy line at the top level. A
// container's content start is past its own prefix and every prefix around it, so that is the
// prefix of every container of the block on that line: a quote's `>` as written, a list item's or
// a footnote definition's indentation, as much of it as the line holds, and on a blank line what
// the line holds of them.
//
// ok is whether a block stands at start: the innermost container around start starts its content
// on start's line at start, or before it with only spaces and tabs between, or before a task
// item's checkbox where start is the item's first child; at the top level, start begins its line.
// It is false at a place a placement tests that is no block's, such as code text after a lead the
// parser read as no container's.
//
// For text the writer wrote, the cut of each line is the prefix the writer writes before it
// (pmdoc's renderer.block and renderer.list): a quote's `> `, a marker's width in spaces, nothing
// for a checkbox, four columns for a definition.
func (facts containerFacts) cuts(text string, start int, block string) (cuts []int, ok bool) {
	chain := facts.around(start)
	line := lineStart(text, start)
	if content, held := contentStartOn(chain, line, start); held {
		ok = content == start || strings.Trim(text[content:start], " \t") == "" ||
			facts.checkboxBefore(content, start)
	} else {
		ok = len(chain) == 0 && line == start
	}
	if !ok {
		return nil, false
	}
	for at := strings.IndexByte(block, '\n'); at >= 0; {
		from := start + at + 1
		next := strings.IndexByte(block[at+1:], '\n')
		end := start + len(block)
		if next >= 0 {
			end = from + next
		}
		cut := 0
		if content, held := contentStartOn(chain, from, end); held {
			cut = content - from
		}
		cuts = append(cuts, cut)
		if next < 0 {
			break
		}
		at += next + 1
	}
	return cuts, true
}

// around is each container whose content holds offset, outermost first: one that starts before
// offset and ends past it.
func (facts containerFacts) around(offset int) []containerSpan {
	var chain []containerSpan
	for _, container := range facts.containers {
		if container.from >= offset {
			break
		}
		if container.to > offset {
			chain = append(chain, container)
		}
	}
	return chain
}

// contentStartOn is where the innermost container of chain, outermost first, that goes on to the
// line from from to end starts its content there, and false where none goes on to it.
func contentStartOn(chain []containerSpan, from, end int) (int, bool) {
	for index := len(chain) - 1; index >= 0; index-- {
		starts := chain[index].starts
		at, _ := slices.BinarySearch(starts, from)
		if at < len(starts) && starts[at] <= end {
			return starts[at], true
		}
	}
	return 0, false
}

// checkboxBefore reports whether a task item starts its content at content and its first child at
// start, the checkbox between them.
func (facts containerFacts) checkboxBefore(content, start int) bool {
	for _, marker := range facts.markers {
		if marker.content == content && marker.task && marker.first == start {
			return true
		}
	}
	return false
}
