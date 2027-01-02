package pmdoc

import (
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/dispatch/internal/text"
)

// ReadBacksOf is the WrittenReadBack of one edit of the document start, where rendered is a rendering
// of start, or nil. Where the text of that rendering is known to read back as the document,
// RefuseMisreadWrite and AgreeWithReadBack read only the blocks of their own document that changed
// since the last one of the edit that is known to read back, and RenderedDocument.ReadChanges takes
// what they have read. They read the whole document where those blocks do not read back as they were
// written or cannot decide, and where they hold half of start's text or more. Once a whole text does
// not read back as its document, they read whole texts alone. So they answer what they answer for an
// edit that knows nothing.
func ReadBacksOf(start *Node, rendered *RenderedDocument) *WrittenReadBack {
	return &WrittenReadBack{proven: &provenBlocks{start: start, rendered: rendered}}
}

type provenBlocks struct {
	start    *Node
	rendered *RenderedDocument
	blocks   []*Node
	cells    int
	read     map[partText]partRead
	held     int
}

type partText struct {
	markdown      string
	opensDocument bool
}

type partRead struct {
	back   *Node
	counts textCounts
}

type changedRead struct {
	windows []changedWindow
	parts   []partRead
	cells   int
}

func (p *provenBlocks) begin() bool {
	if p == nil || p.rendered == nil {
		return false
	}
	if p.blocks == nil {
		if !p.rendered.readsBlockByBlock() || p.rendered.Tree != p.start && !p.rendered.Tree.EqualWithBlockIDs(p.start) {
			p.rendered = nil
			return false
		}
		p.blocks, p.cells = p.start.Children, p.rendered.Layout.reading.counts.cells
	}
	return p.rendered.Layout.reading.schema == ServedSchema()
}

func (d *RenderedDocument) readsBlockByBlock() bool {
	return d != nil && d.Layout != nil && d.Layout.reading.Known() && d.Layout.incremental && len(d.Layout.charges) == 0 &&
		!laidOutOf(d).readsAcrossBlocks()
}

func (p *provenBlocks) prove(doc *Node) bool {
	if !p.begin() {
		return false
	}
	read, ok := p.readChanged(doc)
	if !ok || p.cells+read.cells > maxTablePaddingCells {
		return false
	}
	for index, window := range read.windows {
		if readDifference(asWritten(documentPart(doc, window.next)), read.parts[index].back, skip{}) != "" {
			return false
		}
	}
	p.blocks, p.cells = doc.Children, p.cells+read.cells
	return true
}

func (p *provenBlocks) agree(out *Node, first, last int, stood func(*Node) bool) bool {
	if !p.begin() || slices.ContainsFunc(out.Children, isWrittenAsNothing) {
		return false
	}
	type settling struct {
		node   *Node
		spread Attr[bool]
	}
	read, ok := p.readChanged(out)
	if !ok {
		return false
	}
	var settled []settling
	for index, window := range read.windows {
		part, back := documentPart(out, window.next), read.parts[index].back
		if readDifference(asWritten(part), back, spreadAside) != "" {
			return false
		}
		spreadDifferences(part, back, first-window.next.first, last-window.next.first, func(node, read *Node) {
			settled = append(settled, settling{node, listSpread(read)})
		})
	}
	if slices.ContainsFunc(settled, func(list settling) bool { return stood(list.node) }) {
		return false
	}
	for _, list := range settled {
		setListSpread(list.node, list.spread)
	}
	return true
}

func isWrittenAsNothing(block *Node) bool {
	last := len(block.Children) - 1
	if block.Type != "paragraph" || last < 0 {
		return false
	}
	end := block.Children[last]
	return (end.Type == "hardbreak" || end.Type == "text" && end.Text == "") && writtenClass(block) == blockEmptyParagraph
}

func (p *provenBlocks) readWhole(doc *Node, read *WrittenReadBack, same bool) {
	switch {
	case !p.begin():
	case !same:
		p.rendered = nil
	case read.reading.Known() && len(doc.Children) > 0 && !strings.Contains(read.Markdown, "[^") && !opensAsFrontmatter(read.Markdown, doc.Children[0]):
		p.blocks, p.cells = doc.Children, read.reading.counts.cells
	}
}

func (p *provenBlocks) readChanged(doc *Node) (changedRead, bool) {
	sinceStart, ok := changedFrom(p.start.Children, doc.Children)
	if !ok || laidOutOf(p.rendered).halfStandsIn(sinceStart) {
		return changedRead{}, false
	}
	windows, ok := changedFrom(p.blocks, doc.Children)
	if !ok {
		return changedRead{}, false
	}
	sources := make([]partText, len(windows))
	markers := markersOf{blocks: doc.Children}
	for index, window := range windows {
		markdown, err := renderPart(doc, window.next, markers.before(window.next.first))
		if err != nil || markdown == "" || strings.ContainsAny(markdown, "\x00\r") || window.next.first == 0 && opensAsFrontmatter(markdown, doc.Children[0]) {
			return changedRead{}, false
		}
		sources[index] = partText{markdown, window.next.first == 0}
	}
	read := changedRead{windows: windows}
	for _, source := range sources {
		part, err := p.part(source)
		if err != nil {
			return changedRead{}, false
		}
		read.parts, read.cells = append(read.parts, part), read.cells+part.counts.cells
	}
	if p.held > len(p.rendered.Markdown) {
		p.read, p.held = nil, 0
		for index, source := range sources {
			p.keep(source, read.parts[index])
		}
	}
	return read, true
}

func (p *provenBlocks) part(source partText) (partRead, error) {
	if p != nil {
		if part, held := p.read[source]; held {
			return part, nil
		}
	}
	back, counts, err := readPart(source.markdown, source.opensDocument)
	if err != nil {
		return partRead{}, err
	}
	part := partRead{back, counts}
	if p != nil {
		p.keep(source, part)
	}
	return part, nil
}

func (p *provenBlocks) keep(source partText, part partRead) {
	if p.read == nil {
		p.read = make(map[partText]partRead)
	}
	p.read[source] = part
	p.held += len(source.markdown)
}

func changedFrom(before, after []*Node) ([]changedWindow, bool) {
	were, are := markersOf{blocks: before}, markersOf{blocks: after}
	changed, ok := changedSpans(blockRuns(before, after), len(before), len(after), func(was, now blockSpan) bool {
		if (was.first == 0) != (now.first == 0) && isWrittenOtherwiseFirst(after[now.first]) {
			return false
		}
		old, next := were.before(was.first), are.before(now.first)
		for index := now.first; index < now.end && old != next; index++ {
			if class := writtenClass(after[index]); old.next(class) != next.next(class) {
				return false
			}
		}
		return true
	})
	return withNeighbours(changed, len(after), func(block int) bool {
		return writtenClass(after[block]) != blockEmptyParagraph
	}), ok
}

func documentPart(doc *Node, blocks blockSpan) *Node {
	return &Node{Type: doc.Type, Attrs: doc.Attrs, Children: doc.Children[blocks.first:blocks.end]}
}

func renderPart(doc *Node, blocks blockSpan, markers listMarkers) (markdown string, err error) {
	defer recoverPanic(&markdown, &err, "rendering the blocks that an edit changed")
	if len(doc.Children) < 2 {
		return "", nil
	}
	r := &renderer{spanBudget: maxSpanCells}
	if blocks.first > 0 {
		r.b.WriteString("\n\n")
	}
	lead := r.b.Len()
	writes := false
	for index := blocks.first; index < blocks.end; index++ {
		if index > blocks.first {
			r.b.WriteString("\n\n")
		}
		node := doc.Children[index]
		written := asWritten(node)
		class := markerClass(written)
		if holdsFootnoteDefinition(written) || !r.blockAtItsPlace(node, written, index, markers.next(class)) || r.spanBudget != maxSpanCells {
			return "", nil
		}
		writes = writes || class != blockEmptyParagraph
	}
	if !writes {
		return "", nil
	}
	r.b.WriteByte('\n')
	return r.b.String()[lead:], nil
}

func writtenClass(block *Node) blockFlags {
	if block.Type == "paragraph" {
		block = asWritten(block)
	}
	return markerClass(block)
}

type markersOf struct {
	blocks  []*Node
	at      int
	markers listMarkers
}

func (m *markersOf) before(index int) listMarkers {
	first := index
	for first > m.at && writtenClass(m.blocks[first-1]) != 0 {
		first--
	}
	if first > m.at {
		m.markers = listMarkers{}
	}
	for _, block := range m.blocks[first:index] {
		m.markers.next(writtenClass(block))
	}
	m.at = index
	return m.markers
}

func isWrittenOtherwiseFirst(block *Node) bool {
	return block.Type == "hr" || strings.HasPrefix(TextContent(block), text.ByteOrderMark)
}
