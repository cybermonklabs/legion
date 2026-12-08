package doctext

import (
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
)

type fenceLines struct {
	opening text.Segment
	closing text.Segment
	closed  bool
}

func sourceState(pc parser.Context) *inlineState {
	state, _ := pc.Get(inlineStateKey).(*inlineState)
	if state == nil {
		state = &inlineState{noBang: map[ast.Node]bool{}}
		pc.Set(inlineStateKey, state)
	}
	return state
}

// recordingFence leaves the fence grammar to goldmark and records only the consumed syntax.
type recordingFence struct{ parser.BlockParser }

func (p recordingFence) Open(parent ast.Node, reader text.Reader, pc parser.Context) (ast.Node, parser.State) {
	_, segment := reader.PeekLine()
	node, status := p.BlockParser.Open(parent, reader, pc)
	if node != nil {
		state := sourceState(pc)
		if state.fences == nil {
			state.fences = map[ast.Node]fenceLines{}
		}
		state.fences[node] = fenceLines{opening: segment}
	}
	return node, status
}

func (p recordingFence) Continue(node ast.Node, reader text.Reader, pc parser.Context) parser.State {
	_, segment := reader.PeekLine()
	status := p.BlockParser.Continue(node, reader, pc)
	if status&parser.Close != 0 {
		state := sourceState(pc)
		lines := state.fences[node]
		lines.closing, lines.closed = segment, true
		state.fences[node] = lines
	}
	return status
}

// recordingInline records the complete link, image or code-span spelling without scanning its
// grammar again. CloseBlock is forwarded because the link parser keeps a block-local label stack.
type recordingInline struct{ parser.InlineParser }

func (p recordingInline) Parse(parent ast.Node, reader text.Reader, pc parser.Context) ast.Node {
	_, before := reader.Position()
	node := p.InlineParser.Parse(parent, reader, pc)
	if node == nil {
		return nil
	}
	switch node.Kind() {
	case ast.KindLink, ast.KindImage, ast.KindCodeSpan:
		_, after := reader.Position()
		start := node.Pos()
		if start < 0 {
			start = before.Start
		}
		state := sourceState(pc)
		if state.inlines == nil {
			state.inlines = map[ast.Node][2]int{}
		}
		state.inlines[node] = [2]int{start, after.Start}
	}
	return node
}

func (p recordingInline) CloseBlock(parent ast.Node, reader text.Reader, pc parser.Context) {
	if closer, ok := p.InlineParser.(parser.CloseBlocker); ok {
		closer.CloseBlock(parent, reader, pc)
	}
}
