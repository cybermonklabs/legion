package agentrun

import (
	"cmp"
	"fmt"

	acp "github.com/coder/acp-go-sdk"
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
	r.mu.Lock()
	defer r.mu.Unlock()
	shown = r.prove(id, t, r.partOf(place, nil))
	return shown, shown
}

// shows looks for a message in the conversation under these IDs. Until Codex has compacted, its request for the summary
// looks like an answer to each message before it. So a look never says that the model read a message while a compaction
// runs, or when a turn began or ended during the look.
func (r *runner) shows(id, conversation string, sent []string) (shown Shown, there, read bool) {
	if len(sent) == 0 {
		return Shown{}, false, true
	}
	r.mu.Lock()
	steps, compacts := r.steps, r.turn != nil && r.turn.kind == journal.KindCompact
	r.mu.Unlock()
	shown, err := r.program.Shows(conversation, sent)
	r.mu.Lock()
	shown.Read = shown.Read && !compacts && r.steps == steps
	r.mu.Unlock()
	if err != nil {
		r.log.Error("look for a message in the conversation", "message", id, "error", err)
	}
	return shown, shown.ID != "", err == nil
}

// partOf gives the blocks of its row that a message is. It counts them from the end, because a text for the model
// can stand before the message, and also before a later one in the row (Journal.Noted). The journal knows the size of
// each message but the end of a job that went into a turn: blocks are those of such a one. Without the size of a
// message nobody can tell, and the answer names none.
func (r *runner) partOf(shown Shown, blocks []acp.ContentBlock) written {
	size, end := cmp.Or(r.journal.Blocks(shown.ID), r.program.Size(blocks)), shown.Blocks
	for _, after := range shown.After {
		next := r.journal.Blocks(after)
		if next == 0 {
			return written{}
		}
		if r.journal.Noted(after) {
			next++
		}
		end -= next
	}
	if size == 0 || size > end {
		return written{}
	}
	line := written{part: part{Message: shown.Message, Block: end - size}}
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

// untilRead waits until the model has a message that is in the conversation, and starts one turn when it does not come
// to that. So it does after a bad end too, because the launcher does not owe a turn after each of them. But after a
// person's stop, a full context or a refusal of the model no turn starts by itself, and a new try has the message too.
// While a turn runs, it can still read the message, so the launcher counts its looks only after it. A compaction asks
// the model only for a summary, and that is no answer.
func (r *runner) untilRead(id string) {
	message := r.journal.Message(id)
	for wait, late := firstLook, 0; late < missedLooks || !r.readsNow(id, message); wait = min(2*wait, slowestLook) {
		if !r.journal.Message(id).Unread {
			return
		}
		_, runs := r.journal.OpenTurn()
		shown, _, read := r.shows(id, message.Conversation, message.Sent)
		switch {
		case shown.Read:
			if err := r.failure(r.journal.Seen(id)); err != nil {
				r.log.Error("the journal does not say that the model read a message", "message", id, "error", err)
			}
			return
		case runs:
			late = 0
		case read:
			late++
		}
		if backoff.Sleep(r.life, wait) != nil {
			return
		}
	}
}

// readsNow starts the turn for an unread message, when one is due. While another turn runs, it says no.
func (r *runner) readsNow(id string, message journal.Message) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.turn != nil {
		return false
	}
	end, _ := r.journal.LastEnd()
	if !r.journal.Message(id).Unread || end.Conversation != message.Conversation || end.Holds() || !r.free() || r.owes() || r.triesAgain() {
		return true
	}
	if err := r.begin(journal.KindWork, "", unreadPrompt()); err != nil {
		r.log.Error("the turn for a message that the model did not read did not start", "message", id, "turn", message.Turn, "error", err)
	}
	return true
}

// completeProofs gives the journal each proof of which the last launcher saved only the first half: it died between
// the two saves of prove, so only the file of writers has the message.
func (r *runner) completeProofs() error {
	for id := range r.saved {
		message := r.journal.Message(id)
		if message.Turn == "" || message.State == journal.MessageStarted {
			continue
		}
		if err := r.failure(r.journal.Shown(message.Turn, id)); err != nil {
			return fmt.Errorf("save the proof of the message %s: %w", id, err)
		}
	}
	return nil
}

func (r *runner) watchUnread() {
	for _, id := range r.journal.Unread() {
		r.watchers.Go(func() { r.untilRead(id) })
	}
}
