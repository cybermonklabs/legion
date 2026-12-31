package agentrun

import (
	"cmp"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/backoff"
)

// find looks for a message in the conversation under the ID of each of its tries, and proves it when it is there.
// t is the turn that this launcher started for it, or nil.
func (r *runner) find(id string, t *turn) (shown, read bool) {
	message := r.journal.Message(id)
	place, there, read := r.shows(id, message.Conversation, message.Sent)
	if !there {
		return false, read
	}
	var blocks []acp.ContentBlock
	if t != nil && t.id == place.ID {
		blocks = t.blocks
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	shown = r.prove(id, t, r.partOf(place, blocks))
	return shown, shown
}

func (r *runner) shows(id, conversation string, sent []string) (shown Shown, there, read bool) {
	if len(sent) == 0 {
		return Shown{}, false, true
	}
	shown, err := r.program.Shows(conversation, sent)
	if err != nil {
		r.log.Error("look for a message in the conversation", "message", id, "error", err)
	}
	return shown, shown.ID != "", err == nil
}

// partOf gives the blocks of its row that a message is. It counts them from the end, because a text for the model
// can stand before the message. The journal knows the size of each message of a client; blocks are those of
// another one. When the size of a message after it is not known, nobody can tell, and the answer names no message.
func (r *runner) partOf(shown Shown, blocks []acp.ContentBlock) written {
	size, end := cmp.Or(r.journal.Blocks(shown.ID), r.program.Size(blocks)), shown.Blocks
	for _, after := range shown.After {
		next := r.journal.Blocks(after)
		if size == 0 || next == 0 {
			return written{}
		}
		end -= next
	}
	if size > end {
		return written{}
	}
	line := written{part: part{Message: shown.Message}}
	if size > 0 {
		line.Block = end - size
	}
	if len(shown.After) > 0 {
		line.Blocks = size
	}
	return line
}

// prove saves that the conversation shows a message, and which part of it that is. t is the turn that this launcher
// started for it, or nil. The runner holds r.mu.
func (r *runner) prove(id string, t *turn, line written) bool {
	before := r.journal.Message(id)
	first := before.State != journal.MessageStarted
	if first || t != nil && !t.shown {
		line.Delivery, line.Actor, line.At = id, r.writer(id), cmp.Or(before.Went, line.At)
		if err := r.claim(line); err != nil {
			r.log.Error("the place of a message in the conversation is not saved", "message", id, "error", err)
			return false
		}
	}
	if first && before.Turn != "" {
		if err := r.failure(r.journal.Shown(before.Turn, id)); err != nil {
			r.log.Error("the proof of a message is not saved", "turn", before.Turn, "message", id, "error", err)
			return false
		}
	}
	for _, each := range []*turn{t, r.turn, r.unshown[id]} {
		if each != nil && each.message == id {
			each.shown = true
		}
	}
	delete(r.messages, id)
	delete(r.unshown, id)
	if first {
		r.hub.MessageState(id, legionacp.MessageSaved)
		if r.journal.Message(id).Unread {
			r.watchers.Go(func() { r.untilRead(id) })
		}
	}
	r.notify()
	return true
}

func (r *runner) untilRead(id string) {
	message := r.journal.Message(id)
	for wait, late := firstLook, 0; late < missedLooks; wait = min(2*wait, slowestLook) {
		_, over := r.journal.End(message.Turn)
		shown, _, read := r.shows(id, message.Conversation, message.Sent)
		switch {
		case shown.Read:
			if err := r.failure(r.journal.Seen(id)); err != nil {
				r.log.Error("the journal does not say that the model read a message", "message", id, "error", err)
			}
			return
		case read && over:
			late++
		}
		if backoff.Sleep(r.life, wait) != nil {
			return
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if end, _ := r.journal.LastEnd(); end.Turn != message.Turn || end.Reason != launcherwire.EndReasonCompleted || !r.free() || r.owes() {
		return
	}
	if err := r.begin(journal.KindWork, "", unreadPrompt()); err != nil {
		r.log.Error("the turn for a message that the model did not read did not start", "message", id, "turn", message.Turn, "error", err)
	}
}

func (r *runner) watchUnread() {
	for _, id := range r.journal.Unread() {
		r.watchers.Go(func() { r.untilRead(id) })
	}
}
