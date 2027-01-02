package reqctx

import (
	"slices"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
)

type projection struct {
	through  int
	fold     itemFold
	convert  modelcall.Converter
	messages []agentloop.Message
	split    int
	prefix   agentloop.RequestPrefix
	last     agentloop.Message
	target   Target
}

// Build projects the newly committed events in an append-only window. The message slices
// are read-only and valid until the next Build on this window and target. Appending log
// events does not change them. Resume and WindowOf create a new projection, even if a
// checkpoint covers the same sequence as the preceding one.
func (w *Window) Build(current event.WindowHead, target Target, bases ...[]string) (modelcall.Request, error) {
	head := current
	if w.Checkpoint != nil && w.Checkpoint.WindowHead != nil {
		head = *w.Checkpoint.WindowHead
	}
	rejected := w.rejectionFor(target)
	replayTarget := rejected.target(target, head.Digest, w.OpenedAt)
	if w.projections == nil {
		w.projections = make(map[Target]*projection)
	}
	p := w.projections[target]
	if p == nil || p.target != replayTarget {
		p = &projection{target: replayTarget}
		opening, native, err := w.requestOpening(replayTarget)
		if err != nil {
			return modelcall.Request{}, err
		}
		if native.Kind == agentloop.CompactionBlock {
			p.last = nativeMessage(native)
			p.messages = []agentloop.Message{p.last}
			p.split = 1
		}
		p.fold.checkpoint(opening)
		w.projections[target] = p
	}
	msgs, split, changes, ok := p.build(*w, replayTarget)
	if !ok {
		delete(w.projections, target)
		return Build(current, *w, target, bases...)
	}
	req := request(head, msgs, split, changes, baseTools(bases))
	req.RefusedHistory = rejected.plain.Seq != 0
	req.Prefix = &p.prefix
	return req, nil
}

func (p *projection) build(w Window, target Target) ([]agentloop.Message, int, []agentloop.ToolChange, bool) {
	if n := len(p.messages); n > 0 {
		p.messages[n-1] = p.last
	}
	for i := p.through; i < len(w.Events); i++ {
		if w.Events[i].Kind != event.KindModelReply {
			continue
		}
		b := w.body(i)
		if b.err != nil {
			return nil, 0, nil, false
		}
		if b.reply.Fault == nil {
			if !p.foldReply(w, i, b.reply.RequestSeq, target) {
				return nil, 0, nil, false
			}
			p.through = i + 1
		}
	}
	old := len(p.messages)
	msgs, err := p.convert.Append(p.messages, p.fold.out)
	if err != nil {
		return nil, 0, nil, false
	}
	clear(p.fold.out)
	p.fold.out = p.fold.out[:0]
	p.split = lastAssistant(msgs, old, p.split)
	p.messages = msgs
	stable := len(msgs)
	if stable > 0 {
		p.last = msgs[stable-1]
		msgs[stable-1].Blocks = slices.Clip(p.last.Blocks)
	}

	preview := itemFold{
		pending: slices.Clone(p.fold.pending), deferred: slices.Clone(p.fold.deferred),
	}
	for i := p.through; i < len(w.Events); i++ {
		if err := preview.event(w.Events[i], w.body(i), target); err != nil {
			return nil, 0, nil, false
		}
	}
	preview.settle()
	convert := p.convert.Preview()
	msgs, err = convert.Append(msgs, preview.out)
	if err != nil {
		return nil, 0, nil, false
	}
	p.messages = msgs[:stable]
	return msgs, lastAssistant(msgs, stable, p.split), convert.Finish(msgs), true
}

func (p *projection) foldReply(w Window, end int, requestSeq int64, target Target) bool {
	var held []int
	for i := p.through; i <= end; i++ {
		ev := w.Events[i]
		if (ev.Kind == event.KindInput || ev.Kind == event.KindWorkspaceSet) && requestSeq > 0 && ev.Seq > requestSeq {
			held = append(held, i)
			continue
		}
		if err := p.fold.event(ev, w.body(i), target); err != nil {
			return false
		}
	}
	for _, i := range held {
		if err := p.fold.event(w.Events[i], w.body(i), target); err != nil {
			return false
		}
	}
	return true
}
