package reqctx

import (
	"slices"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
)

// projection holds the fold through the last successful reply, including any earlier
// inputs that reply did not see. Only events after that reply may move when a later reply
// arrives. Keep its open calls and deferred inputs unresolved until the next reply.
type projection struct {
	through  int
	fold     itemFold
	messages []agentloop.Message
	split    int
	prefix   agentloop.RequestPrefix
	// Preview can extend the last message. Save its committed value before lending the buffer.
	last     agentloop.Message
	target   Target
	rejected rejection
}

// Build projects the newly committed events in an append-only window. The message slices
// are read-only and valid until the next Build on this window and target. Appending log
// events does not change them. Resume and WindowOf create a new projection, even if a
// checkpoint covers the same sequence as the preceding one.
func (w *Window) Build(current event.WindowHead, target Target) (modelcall.Request, error) {
	head := current
	if w.Checkpoint != nil && w.Checkpoint.WindowHead != nil {
		head = *w.Checkpoint.WindowHead
	}
	rejected := w.rejectionFor(target)
	requestWindow, replayTarget := w.forRequest(target, head.Digest, rejected)
	if w.projections == nil {
		w.projections = make(map[Target]*projection)
	}
	p := w.projections[target]
	if p == nil || p.target != replayTarget || p.rejected != rejected {
		p = &projection{target: replayTarget, rejected: rejected}
		if requestWindow.Checkpoint != nil {
			p.fold.checkpoint(requestWindow.Checkpoint.WindowItems)
		}
		w.projections[target] = p
	}
	msgs, split, ok := p.build(requestWindow, replayTarget)
	if !ok {
		// Preserve the full builder's error and item index. A malformed provisional
		// tail may also be reordered by the next reply, so do not keep a partial fold.
		delete(w.projections, target)
		return Build(current, *w, target)
	}
	req := request(head, msgs, split)
	req.Prefix = &p.prefix
	return req, nil
}

func (p *projection) build(w Window, target Target) ([]agentloop.Message, int, bool) {
	if n := len(p.messages); n > 0 {
		p.messages[n-1] = p.last
	}
	for i := p.through; i < len(w.Events); i++ {
		if w.Events[i].Kind != event.KindModelReply {
			continue
		}
		b := w.body(i)
		if b.err != nil {
			return nil, 0, false
		}
		if b.reply.Fault == nil {
			if !p.foldReply(w, i, b.reply.RequestSeq, target) {
				return nil, 0, false
			}
			p.through = i + 1
		}
	}
	old := len(p.messages)
	msgs, err := modelcall.AppendMessages(p.messages, p.fold.out)
	if err != nil {
		return nil, 0, false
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

	// Without a later reply, the remaining events stay in sequence order. Preview
	// the request without treating its synthetic missing results as committed facts.
	preview := itemFold{pending: slices.Clone(p.fold.pending), deferred: slices.Clone(p.fold.deferred)}
	for i := p.through; i < len(w.Events); i++ {
		if err := preview.event(w.Events[i], w.body(i), target); err != nil {
			return nil, 0, false
		}
	}
	preview.settle()
	msgs, err = modelcall.AppendMessages(msgs, preview.out)
	if err != nil {
		return nil, 0, false
	}
	p.messages = msgs[:stable]
	return msgs, lastAssistant(msgs, stable, p.split), true
}

// foldReply orders the one segment whose inputs this reply can move. The older
// prefix already has a successful reply to decide where every earlier input goes.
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
