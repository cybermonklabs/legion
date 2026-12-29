package pmdoc

import "slices"

// AgreeWithReadBackFromBlocks settles only the changed window when the layout decides its reading.
func (l *Layout) AgreeWithReadBackFromBlocks(before, doc *SparseDocument, first, last int, halves bool) (*SparseDocument, bool) {
	out, decided := l.agreeWithReadBackFromBlocks(before.node(), doc.node(), first, last, halves)
	if !decided {
		return nil, false
	}
	return doc.derived(out), true
}

// AgreeWithReadBack uses the exact whole agreement only when the block window is undecided.
func (l *Layout) AgreeWithReadBack(before, doc *Node, first, last int, halves bool) *Node {
	if out, decided := l.agreeWithReadBackFromBlocks(before, doc, first, last, halves); decided {
		return out
	}
	return AgreeWithReadBack(before, doc, first, last, halves)
}

func (l *Layout) agreeWithReadBackFromBlocks(before, doc *Node, first, last int, halves bool) (*Node, bool) {
	if first < 0 || last >= len(doc.Children) || last < first {
		return nil, false
	}
	beforeLast := last - (len(doc.Children) - len(before.Children))
	if beforeLast < first-1 || beforeLast >= len(before.Children) {
		return nil, false
	}
	var runs []BlockRun
	for _, run := range []BlockRun{{Edit: BlockKept, Blocks: first}, {Edit: BlockDeleted, Blocks: beforeLast - first + 1}, {Edit: BlockInserted, Blocks: last - first + 1}, {Edit: BlockKept, Blocks: len(before.Children) - 1 - beforeLast}} {
		if run.Blocks > 0 {
			runs = append(runs, run)
		}
	}
	if !l.blocksDecide(before, doc, runs) {
		return nil, false
	}
	out := &Node{Type: doc.Type, Attrs: doc.Attrs, Children: slices.Clone(doc.Children)}
	for index := first; index <= last; index++ {
		if !doc.Children[index].unfilled() {
			out.Children[index] = cloneNode(doc.Children[index])
		}
	}
	if halves {
		kept := make([]*Node, 0, len(out.Children))
		written := writtenChildren(out)
		dropped := 0
		for index, child := range out.Children {
			changed := index >= first && index <= last && !child.unfilled()
			if changed {
				dropUnwrittenHalves(child)
			}
			if changed && !slices.Contains(written, child) && child.ID() == "" {
				dropped++
				continue
			}
			kept = append(kept, child)
		}
		out.Children = kept
		last -= dropped
	}
	backs, ok := l.readBackWindow(out, first, last, beforeLast)
	if !ok {
		return out, true
	}
	held := map[string]*Node{}
	Walk(before, func(node *Node) bool {
		if id := node.ID(); id != "" {
			held[id] = node
		}
		return true
	})
	stale, known := l.staleSpreadsIn(before, first, beforeLast)
	for index := first; index <= last; index++ {
		window := &Node{Type: "doc", Children: []*Node{out.Children[index]}}
		back := &Node{Type: "doc", Children: backs[index-first]}
		spreadDifferences(window, back, 0, 0, func(node, read *Node) {
			id := node.ID()
			if previous, found := held[id]; found && previous.Equal(node) && (!known || stale[id]) {
				return
			}
			setListSpread(node, listSpread(read))
		})
	}
	return out, true
}

func (l *Layout) agreeWithReadBackAt(before, doc *Node, tops [2]*Node) (*Node, bool) {
	var indexes [2]int
	count := 0
	for _, top := range tops {
		if top == nil {
			continue
		}
		index := childIndex(doc, top)
		if index == len(doc.Children) || count == 1 && indexes[0] == index {
			continue
		}
		indexes[count] = index
		count++
	}
	touched := indexes[:count]
	if len(touched) == 0 {
		return doc, true
	}
	if len(doc.Children) != len(before.Children) || !l.blocksDecide(before, doc, inPlaceRuns(len(before.Children), touched)) {
		return nil, false
	}
	for _, index := range touched {
		if doc.Children[index].unfilled() || before.Children[index].unfilled() {
			return nil, false
		}
	}
	kept, ok := l.keptMeasurements(inPlaceRuns(len(before.Children), touched))
	if !ok {
		return nil, false
	}
	if kept.refused != 0 || kept.unrenderable != 0 {
		return doc, true
	}
	padding := kept.written
	var backs [2][]*Node
	for at, index := range touched {
		read := readBackBlock(doc.Children[index], index, maxSpanCells, l.footnoteKeys())
		if read.read != nil {
			return doc, true
		}
		padding += int64(read.padding)
		backs[at] = read.nodes
	}
	if padding > int64(maxSpanCells) {
		return doc, true
	}
	held := map[string]*Node{}
	stale := map[string]bool{}
	known := true
	for _, index := range touched {
		Walk(before.Children[index], func(node *Node) bool {
			if id := node.ID(); id != "" {
				held[id] = node
			}
			return true
		})
		spreads, read := l.staleSpreadsIn(before, index, index)
		known = known && read
		for id := range spreads {
			stale[id] = true
		}
	}
	out := &Node{Type: doc.Type, Attrs: doc.Attrs, Children: slices.Clone(doc.Children)}
	for at, index := range touched {
		block := cloneNode(doc.Children[index])
		out.Children[index] = block
		window := &Node{Type: "doc", Children: []*Node{block}}
		back := &Node{Type: "doc", Children: backs[at]}
		spreadDifferences(window, back, 0, 0, func(node, read *Node) {
			id := node.ID()
			if previous, found := held[id]; found && previous.Equal(node) && (!known || stale[id]) {
				return
			}
			setListSpread(node, listSpread(read))
		})
	}
	return out, true
}

func (l *Layout) readBackWindow(doc *Node, first, last, beforeLast int) ([][]*Node, bool) {
	if !l.BlocksMeasured() && !l.HoldsDocumentTotals() || first < 0 || last >= len(doc.Children) || last < first-1 || beforeLast < first-1 || beforeLast >= len(l.ends) {
		return nil, false
	}
	var runs []BlockRun
	for _, run := range []BlockRun{
		{Edit: BlockKept, Blocks: first},
		{Edit: BlockDeleted, Blocks: beforeLast - first + 1},
		{Edit: BlockKept, Blocks: len(l.ends) - beforeLast - 1},
	} {
		if run.Blocks > 0 {
			runs = append(runs, run)
		}
	}
	kept, ok := l.keptMeasurements(runs)
	if !ok {
		return nil, false
	}
	if kept.refused != 0 || kept.unrenderable != 0 {
		return nil, false
	}
	padding := kept.written
	backs := make([][]*Node, 0, last-first+1)
	for index := first; index <= last; index++ {
		if doc.Children[index].unfilled() {
			return nil, false
		}
		read := readBackBlock(doc.Children[index], index, maxSpanCells, l.footnoteKeys())
		if read.read != nil {
			return nil, false
		}
		padding += int64(read.padding)
		backs = append(backs, read.nodes)
	}
	if padding > int64(maxSpanCells) {
		return nil, false
	}
	return backs, true
}

// StaleSpreads returns list spreads that already differ from the document's own read-back.
func (l *Layout) StaleSpreads(before *Node) (map[string]bool, bool) {
	if !l.blocksDecide(before, before, nil) {
		return staleSpreads(before)
	}
	return l.staleSpreadsIn(before, 0, len(before.Children)-1)
}

func (l *Layout) staleSpreadsIn(before *Node, first, last int) (map[string]bool, bool) {
	first, last = max(first, 0), min(last, len(before.Children)-1)
	backs, ok := l.readBackWindow(before, first, last, last)
	if !ok {
		return nil, false
	}
	stale := map[string]bool{}
	for index := first; index <= last; index++ {
		window := &Node{Type: "doc", Children: []*Node{before.Children[index]}}
		back := &Node{Type: "doc", Children: backs[index-first]}
		spreadDifferences(window, back, 0, 0, func(node, _ *Node) { stale[node.ID()] = true })
	}
	return stale, true
}
