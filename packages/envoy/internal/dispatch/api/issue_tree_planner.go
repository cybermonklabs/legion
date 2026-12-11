package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// treePageResult is either an encoded page or one of the two bounded-node refusals.
// The HTTP handler supplies the refusal's public code and status.
type treePageResult struct {
	body            []byte
	tooLarge        *issueTreeNodeTooLarge
	contextTooLarge *issueTreeNodeContextTooLarge
}

// treePagePlanner owns one request's page cut, display prefetch and continuation costs.
// No method writes HTTP. Work counters describe the actual continuation states visited;
// onVisit lets a test stop an over-budget traversal before it exhausts memory.
type treePagePlanner struct {
	s        *server
	ctx      context.Context
	wants    bool
	walk     *issueTreeWalk
	asked    treeQuery
	maxNodes int
	source   string
	contexts map[refs.Target]*displaymodel.IssueTreeNode
	prepared []bool
	plan     *treeContextPlan
	cut      *treePageCut
	base     displaymodel.IssueTreeRead

	// Each payload is encoded once per representation, even across different owed sets.
	// The second size includes commas within the tuple group, not before that group.
	nodeBytes     [][2]int
	contextBytes  map[refs.Target][2]int
	plainNodes    map[int][2]int
	plainContexts map[refs.Target][2]int
	minimumFits   map[int]bool
	contextCounts map[treeTailKey]int

	states, pending int
	onVisit         func()
}

func newTreePagePlanner(s *server, ctx context.Context, wants bool, walk *issueTreeWalk, asked treeQuery, maxNodes int) *treePagePlanner {
	return &treePagePlanner{s: s, ctx: ctx, wants: wants, walk: walk, asked: asked, maxNodes: maxNodes}
}

// page cuts the requested walk from its cursor's node, or its first node. Context arrives on
// its first reference page; a standalone refusal owes it to the continuation. Remaining counts
// every later walk node, refused ones included, and the contexts the full continuation delivers.
func (p *treePagePlanner) page() (treePageResult, error) {
	walk, asked, maxNodes := p.walk, p.asked, p.maxNodes
	source, err := treeSourceDigest(walk)
	if err != nil {
		return treePageResult{}, err
	}
	if asked.cursor != nil && asked.cursor.Source != source {
		return treePageResult{}, errorf(apicode.InvalidQuery, "cursor's legacy sources changed: read the first page again")
	}
	p.source = source
	start := 0
	var owing [][2]string
	if asked.cursor != nil {
		start = walk.indexOf(refs.Target{Kind: asked.cursor.Kind, ID: asked.cursor.ID})
		if start < 0 {
			return treePageResult{}, errorf(apicode.InvalidQuery, "cursor names no node of the tree of %s: read the first page again", walk.key)
		}
		owing = asked.cursor.Owed
	}
	p.plan = newTreeContextPlan(walk)
	p.cut = p.plan.cut(start, owing)
	p.contexts = map[refs.Target]*displaymodel.IssueTreeNode{}
	p.prepared = make([]bool, len(walk.nodes))
	p.nodeBytes = make([][2]int, len(walk.nodes))
	p.contextBytes = map[refs.Target][2]int{}
	p.plainNodes = map[int][2]int{}
	p.plainContexts = map[refs.Target][2]int{}
	p.minimumFits = map[int]bool{}
	p.contextCounts = map[treeTailKey]int{}
	read := displaymodel.IssueTreeRead{
		Issue: walk.key, Documents: &walk.documents, View: asked.view, Kinds: asked.kinds,
		Nodes: []displaymodel.IssueTreeNode{}, DocumentNodes: []displaymodel.IssueTreeDocumentNode{}, Tuples: []displaymodel.IssueTreeTuple{},
	}
	if walk.first && asked.cursor == nil {
		read.DocumentNodes = walk.listed
	}
	if walk.window.next != nil {
		next := walk.window.next.String()
		read.CommentsBefore = &next
	}
	p.base = read
	p.base.DocumentNodes = []displaymodel.IssueTreeDocumentNode{}
	cut := p.cut
	nodes := walk.nodes[start:min(len(walk.nodes), start+maxNodes)]
	var brought []refs.Target
	payload, count, held, chunk := 0, 0, 0, treeDisplayChunk
	for offset := range nodes {
		index, node := start+offset, &nodes[offset]
		if offset > 0 {
			bringing := cut.bring(index)
			minimum, err := p.payloadCost(index, count, held, bringing, true)
			if err != nil {
				return treePageResult{}, err
			}
			_, minimum.envelope, err = p.envelope(index+1, cut.owing(index+1, bringing, cut.owed), 0, read)
			if err != nil {
				return treePageResult{}, err
			}
			// A node not returned needs no display read when its smallest payload and
			// envelope already force the same cut.
			if count+minimum.taking > maxNodes || !treePageFits(payload, minimum) {
				break
			}
		}
		if !p.prepared[index] {
			if err := p.prepare(index, chunk); err != nil {
				return treePageResult{}, err
			}
			chunk *= 2
		}
		cost, err := p.measure(cut, index, count, held, read)
		if err != nil {
			return treePageResult{}, err
		}
		if offset > 0 && (!treePageFits(payload, cost) || count+cost.taking > maxNodes) {
			break
		}
		if !treePageFits(payload, cost) || cost.taking > maxNodes {
			refused := p.cursorAt(index+1, cut.owing(index+1, nil, cut.refusedOwed(cost.bringing)))
			if !treePageFits(payload, cost) {
				return treePageResult{tooLarge: &issueTreeNodeTooLarge{
					Error:        fmt.Sprintf("the %s %s cannot fit with its required context in a tree page bounded to %d bytes; read on from cursor or read the document whole", node.Kind, node.ID, contracts.TreePageMaxBytes),
					Node:         displaymodel.IssueTreeEnd{Kind: node.Kind, ID: node.ID},
					EncodedBytes: cost.size, Bound: contracts.TreePageMaxBytes, Cursor: refused,
				}}, nil
			}
			return treePageResult{contextTooLarge: &issueTreeNodeContextTooLarge{
				Error:     fmt.Sprintf("the %s %s and the context nodes it brings are %d nodes, past a tree page's bound of %d nodes; read on from cursor", node.Kind, node.ID, cost.taking, maxNodes),
				Node:      displaymodel.IssueTreeEnd{Kind: node.Kind, ID: node.ID},
				NodeCount: cost.taking, Bound: maxNodes, Cursor: refused,
			}}, nil
		}
		payload, count, held = payload+cost.add, count+cost.taking, held+cost.tuples
		read.Nodes = append(read.Nodes, *node)
		read.Tuples = append(read.Tuples, walk.tuples[index]...)
		read.Cursor, read.Remaining = cost.shell.Cursor, cost.shell.Remaining
		for _, target := range cost.bringing {
			cut.placed[target] = true
			brought = append(brought, target)
		}
	}
	for _, target := range brought {
		read.Nodes = append(read.Nodes, *p.contexts[target])
		read.Tuples = append(read.Tuples, walk.contextTuples[target]...)
	}
	var body bytes.Buffer
	if err := json.NewEncoder(&body).Encode(read); err != nil {
		return treePageResult{}, fmt.Errorf("encode a page of the tree of %s: %w", walk.key, err)
	}
	if body.Len() > contracts.TreePageMaxBytes {
		return treePageResult{}, fmt.Errorf("tree page accounting exceeded its byte bound: %d", body.Len())
	}
	return treePageResult{body: body.Bytes()}, nil
}

// prepareMany shares one batched display-tree read between the page and its continuation.
func (p *treePagePlanner) prepareMany(indexes []int) {
	if len(indexes) == 0 {
		return
	}
	trees, built := p.s.readDisplayTrees(p.ctx, p.wants), builtDisplayTrees(p.wants)
	var prepareContext func(refs.Target)
	prepareContext = func(target refs.Target) {
		if p.contexts[target] != nil || p.cut.answered(target, p.cut.owed) {
			return
		}
		context := p.walk.contexts[target]
		p.contexts[target] = &context
		if treeWholeContext(&context) {
			registerTreeNodeText(trees, &context, p.walk.sources[target])
		} else {
			built.textIn(treeTextMode(context.Kind), &context.TextTree, context.Text)
		}
		for _, far := range p.plan.pointsTo[target] {
			prepareContext(far)
		}
	}
	for _, at := range indexes {
		if p.prepared[at] {
			continue
		}
		node := &p.walk.nodes[at]
		registerTreeNodeText(trees, node, p.walk.sources[refs.Target{Kind: node.Kind, ID: node.ID}])
		for _, target := range p.walk.names[at] {
			prepareContext(target)
		}
		p.prepared[at] = true
	}
	trees.resolve()
	built.resolve()
}

// treeWholeContext reports whether context is a whole node kept as context (retainTreeContext): a
// requirement a check serves or a shaping decision or ask, which carries a tree node's payload -
// its place in a document, its decision, its ask or its result - and draws its text as the walk's
// node would. A parent or a relation's far end carries none of them, and draws its words alone.
func treeWholeContext(context *displaymodel.IssueTreeNode) bool {
	return context.Document != nil || context.Decision != nil || context.Ask != nil || context.Result != nil
}

func (p *treePagePlanner) prepare(index, batch int) error {
	if p.prepared[index] {
		return nil
	}
	if !p.wants {
		p.prepareMany([]int{index})
		return nil
	}
	indexes := make([]int, 0, min(batch, len(p.walk.nodes)-index))
	for at := index; at < min(len(p.walk.nodes), index+batch); at++ {
		if p.prepared[at] {
			continue
		}
		if at != index {
			fits, err := p.prefetchable(at)
			if err != nil {
				return err
			}
			if !fits {
				continue
			}
		}
		indexes = append(indexes, at)
	}
	p.prepareMany(indexes)
	return nil
}

func (p *treePagePlanner) cursorAt(index int, owing [][2]string) *string {
	if index >= len(p.walk.nodes) {
		return nil
	}
	cursor := treeCursor{Issue: p.walk.key, Source: p.source, Reader: p.asked.reader, Before: p.asked.beforeText(), Kind: p.walk.nodes[index].Kind, ID: p.walk.nodes[index].ID, Owed: owing, View: p.asked.view, Kinds: p.asked.kinds}
	if p.walk.window.floor != nil {
		cursor.Floor, cursor.Ceiling = p.walk.window.floor.String(), p.walk.window.ceiling.String()
	}
	encoded := cursor.encode()
	return &encoded
}

func treeTuplesSize(tuples []displaymodel.IssueTreeTuple) (int, error) {
	total := 0
	for index := range tuples {
		size, err := encodedLength(&tuples[index])
		if err != nil {
			return 0, err
		}
		total += size + treeComma(index)
	}
	return total, nil
}

func (p *treePagePlanner) encoded(node *displaymodel.IssueTreeNode, tuples []displaymodel.IssueTreeTuple, omitTrees bool) ([2]int, error) {
	if omitTrees {
		plain := *node
		plain.TextTree = nil
		if node.Decision != nil {
			decision := *node.Decision
			decision.TextTree = nil
			plain.Decision = &decision
		}
		if node.Ask != nil {
			ask := *node.Ask
			ask.AnswerTree = nil
			plain.Ask = &ask
		}
		if node.Result != nil {
			result := *node.Result
			result.ObservedTree = nil
			plain.Result = &result
		}
		node = &plain
	}
	size, err := encodedLength(node)
	if err != nil {
		return [2]int{}, err
	}
	tupleBytes, err := treeTuplesSize(tuples)
	return [2]int{size, tupleBytes}, err
}

func treeGroupBytes(size, count, held int) int {
	if count > 0 && held > 0 {
		size += len(",")
	}
	return size
}

func (p *treePagePlanner) payloadCost(index, count, held int, bringing []refs.Target, plain bool) (treePageCost, error) {
	walk := p.walk
	cost := treePageCost{taking: 1, tuples: len(walk.tuples[index]), bringing: bringing}
	plainNode := plain && p.wants && !p.prepared[index]
	size := p.nodeBytes[index]
	if plainNode {
		size = p.plainNodes[index]
	}
	if size[0] == 0 {
		var err error
		if size, err = p.encoded(&walk.nodes[index], walk.tuples[index], plainNode); err != nil {
			return cost, err
		}
		if plainNode {
			p.plainNodes[index] = size
		} else {
			p.nodeBytes[index] = size
		}
	}
	cost.size = size[0]
	cost.add = size[0] + treeComma(count) + treeGroupBytes(size[1], cost.tuples, held)
	for _, target := range bringing {
		context := p.contexts[target]
		plainContext := plain && p.wants && context == nil
		size := p.contextBytes[target]
		if plainContext {
			size = p.plainContexts[target]
		}
		if size[0] == 0 {
			if context == nil {
				node := walk.contexts[target]
				context = &node
			}
			var err error
			if size, err = p.encoded(context, walk.contextTuples[target], plainContext); err != nil {
				return cost, err
			}
			if plainContext {
				p.plainContexts[target] = size
			} else {
				p.contextBytes[target] = size
			}
		}
		own := len(walk.contextTuples[target])
		cost.add += size[0] + treeComma(count+cost.taking) + treeGroupBytes(size[1], own, held+cost.tuples)
		cost.taking++
		cost.tuples += own
	}
	return cost, nil
}

func (p *treePagePlanner) envelope(after int, owing [][2]string, futureContexts int, base displaymodel.IssueTreeRead) (displaymodel.IssueTreeRead, int, error) {
	shell := base
	shell.Nodes, shell.Tuples = []displaymodel.IssueTreeNode{}, []displaymodel.IssueTreeTuple{}
	shell.Cursor = p.cursorAt(after, owing)
	shell.Remaining = nil
	if after < len(p.walk.nodes) {
		remaining := len(p.walk.nodes) - after + futureContexts
		shell.Remaining = &remaining
	}
	size, err := encodedLength(shell)
	return shell, size, err
}

func treePageFits(payload int, cost treePageCost) bool {
	return payload+cost.add+cost.envelope+len("\n") <= contracts.TreePageMaxBytes
}

// prefetchable assumes all earlier contexts were delivered and no cursor owes any. Only when
// even this lower bound cannot fit is it safe to omit a future node's display-tree read.
func (p *treePagePlanner) prefetchable(index int) (bool, error) {
	if fits, held := p.minimumFits[index]; held {
		return fits, nil
	}
	bringing := p.plan.cut(index, nil).bring(index)
	if len(bringing)+1 > p.maxNodes {
		p.minimumFits[index] = false
		return false, nil
	}
	minimum, err := p.payloadCost(index, 0, 0, bringing, true)
	if err != nil {
		return false, err
	}
	_, minimum.envelope, err = p.envelope(index+1, nil, 0, p.base)
	if err != nil {
		return false, err
	}
	fit := treePageFits(0, minimum)
	p.minimumFits[index] = fit
	return fit, nil
}

// prepareTail batches only context-relevant nodes whose plain payload may fit. Bounds guide
// prefetch and branching only; every response still uses the exact full-continuation count.
func (p *treePagePlanner) prepareTail(index int, owing [][2]string) error {
	indexes := make([]int, 0, treeDisplayChunk)
	for at, seen := index, 0; at < len(p.walk.nodes) && seen < treeDisplayChunk; seen++ {
		if !p.prepared[at] {
			fit, err := p.prefetchable(at)
			if err != nil {
				return err
			}
			if fit {
				indexes = append(indexes, at)
			}
		}
		at = p.plan.nextRelevant(at+1, owing)
	}
	p.prepareMany(indexes)
	return nil
}

func (p *treePagePlanner) keyOf(index int, owing [][2]string) treeTailKey {
	index = p.plan.nextRelevant(index, owing)
	if index == len(p.walk.nodes) {
		return treeTailKey{index: index}
	}
	return treeTailKeyOf(index, owing)
}

// contextCount counts delivery over the entire continuation. Ordinary page breaks retry a node
// alone; only standalone refusals change delivery. Memoized states skip ordinary index spans.
// Lower and upper envelopes differ only in Remaining's decimal width. A lower-envelope refusal
// visits only the refused child; an upper-envelope fit only the accepted child. An ambiguity
// evaluates the accepted child's exact count before deciding, without recursing on the Go stack.
func (p *treePagePlanner) contextCount(index int, owing [][2]string) (int, error) {
	key := p.keyOf(index, owing)
	if key.index == len(p.walk.nodes) {
		return 0, nil
	}
	if count, held := p.contextCounts[key]; held {
		return count, nil
	}
	stack := []treeTailFrame{{key: key, page: p.plan.cut(key.index, owing), owing: owing}}
	refuse := func(frame *treeTailFrame) {
		frame.phase = tailRefused
		frame.refused = frame.page.owing(frame.key.index+1, nil, frame.page.refusedOwed(frame.cost.bringing))
		frame.next = p.keyOf(frame.key.index+1, frame.refused)
	}
	for len(stack) != 0 {
		frame := &stack[len(stack)-1]
		at := frame.key.index
		if frame.phase == tailEnter {
			p.states++
			p.pending = len(stack)
			if p.onVisit != nil {
				p.onVisit()
			}
			frame.cost.bringing = frame.page.bring(at)
			frame.accepted = frame.page.owing(at+1, frame.cost.bringing, frame.page.owed)
			frame.next = p.keyOf(at+1, frame.accepted)
			frame.phase = tailAccepted
			if len(frame.cost.bringing)+1 > p.maxNodes {
				refuse(frame)
				continue
			}
			if len(frame.cost.bringing) != 0 {
				cost, err := p.payloadCost(at, 0, 0, frame.cost.bringing, true)
				if err != nil {
					return 0, err
				}
				_, lower, err := p.envelope(at+1, frame.accepted, 0, p.base)
				if err != nil {
					return 0, err
				}
				cost.envelope = lower
				frame.cost = cost
				if !treePageFits(0, cost) {
					refuse(frame)
					continue
				}
				if p.wants && !p.prepared[at] {
					if err := p.prepareTail(at, frame.owing); err != nil {
						return 0, err
					}
					cost, err = p.payloadCost(at, 0, 0, frame.cost.bringing, false)
					if err != nil {
						return 0, err
					}
					cost.envelope = lower
					frame.cost = cost
				}
				if !treePageFits(0, cost) {
					refuse(frame)
					continue
				}
				// All undelivered contexts are either due later or carried by this cursor.
				possible := len(frame.accepted)
				if len(p.plan.dueSuffix) != 0 {
					possible += p.plan.dueSuffix[at+1]
				}
				_, upper, err := p.envelope(at+1, frame.accepted, possible, p.base)
				if err != nil {
					return 0, err
				}
				cost.envelope = upper
				if !treePageFits(0, cost) {
					frame.phase = tailAmbiguous
				}
			}
		}
		count, held := p.contextCounts[frame.next]
		if !held {
			if frame.next.index == len(p.walk.nodes) {
				p.contextCounts[frame.next] = 0
				continue
			}
			owing := frame.accepted
			if frame.phase == tailRefused {
				owing = frame.refused
			}
			stack = append(stack, treeTailFrame{key: frame.next, page: p.plan.cut(frame.next.index, owing), owing: owing})
			continue
		}
		if frame.phase == tailAmbiguous {
			_, size, err := p.envelope(at+1, frame.accepted, count, p.base)
			if err != nil {
				return 0, err
			}
			frame.cost.envelope = size
			if !treePageFits(0, frame.cost) {
				refuse(frame)
				continue
			}
		}
		if frame.phase != tailRefused {
			count += len(frame.cost.bringing)
		}
		p.contextCounts[frame.key] = count
		stack = stack[:len(stack)-1]
	}
	p.pending = 0
	return p.contextCounts[key], nil
}

func (p *treePagePlanner) measure(page *treePageCut, index, count, held int, base displaymodel.IssueTreeRead) (treePageCost, error) {
	cost, err := p.payloadCost(index, count, held, page.bring(index), false)
	if err != nil {
		return cost, err
	}
	owing := page.owing(index+1, cost.bringing, page.owed)
	futureContexts, err := p.contextCount(index+1, owing)
	if err != nil {
		return cost, err
	}
	cost.shell, cost.envelope, err = p.envelope(index+1, owing, futureContexts, base)
	return cost, err
}
