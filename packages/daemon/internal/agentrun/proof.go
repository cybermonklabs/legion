package agentrun

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/backoff"
)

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

func (r *runner) findEarlier() {
	for _, id := range r.journal.Unfound() {
		if !r.saved[id] || r.journal.Message(id).State != journal.MessageStarted {
			r.find(id, nil)
		}
	}
}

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

func (r *runner) partOf(shown Shown, blocks []acp.ContentBlock) written {
	if r.program.Joins() {
		sent, known := r.texts[shown.Message]
		if !known {
			return written{}
		}
		line := written{part: part{Message: shown.Message}}
		if sent.Ahead > 0 {
			line.Block = 1
		}
		return line
	}
	size, end := cmp.Or(r.journal.Blocks(shown.ID), r.program.Size(blocks)), shown.Blocks
	for _, after := range shown.After {
		next := r.journal.Blocks(after)
		if next == 0 {
			return written{}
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

func (r *runner) prove(id string, t *turn, line written) bool {
	before := r.journal.Message(id)
	first := before.State != journal.MessageStarted
	if first || t != nil && !t.shown || !r.saved[id] {
		line.Delivery, line.Actor, line.At = id, r.writer(id), cmp.Or(before.Went, line.At)
		if err := r.claim(cmp.Or(before.Conversation, r.heldConversation()), line); err != nil {
			r.log.Error("the place of a message in the conversation is not saved", "message", id, "error", err)
			return false
		}
	}
	if first && before.Turn != "" {
		if err := r.failure(r.journal.Shown(before.Turn, id)); err != nil {
			r.log.Error("the proof of a message is not saved", "turn", before.Turn, "message", id, "error", err)
			return false
		}
		r.readShellsIn(before.Turn)
	}
	for _, each := range []*turn{t, r.turn, r.unshown[id]} {
		if each != nil && each.message == id {
			each.shown = true
		}
	}
	if m := r.messages[id]; m != nil && m.steered && !m.turn.runs() && r.program.Keeps() {
		r.late[id] = true
	}
	delete(r.messages, id)
	delete(r.unshown, id)
	if first {
		r.hub.MessageState(id, legionacp.MessageSaved)
	}
	r.notify()
	return true
}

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

func (r *runner) readUnread(ctx context.Context) {
	steps, count := 0, 0
	for wait, late := firstLook, 0; ; {
		r.mu.Lock()
		changed, now := r.changed, r.steps
		r.mu.Unlock()
		unread, read := r.unanswered()
		if now != steps || unread != count {
			steps, count, wait, late = now, unread, firstLook, 0
		}
		late++
		if unread > 0 && (!read || late <= missedLooks || !r.pointToUnread(now)) {
			if backoff.Sleep(ctx, wait) != nil {
				return
			}
			wait = min(2*wait, slowestLook)
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
	}
}

func (r *runner) unanswered() (unread int, read bool) {
	messages, _ := r.journal.Unread()
	read = true
	for _, id := range messages {
		message := r.journal.Message(id)
		shown, _, looked := r.shows(id, message.Conversation, message.Sent)
		if shown.Read {
			err := r.failure(r.journal.Seen(id))
			if err == nil {
				continue
			}
			r.log.Error("the journal does not say that the model read a message", "message", id, "error", err)
			looked = false
		}
		unread, read = unread+1, read && looked
	}
	return unread, read
}

func (r *runner) pointToUnread(steps int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, due := r.journal.Unread()
	if !due || r.session == nil || r.closing || r.steps != steps || !r.free() || r.owes() || r.triesAgain() {
		return true
	}
	if slices.ContainsFunc(r.items, func(it *item) bool { return it.soon }) {
		return false
	}
	note := unreadNote
	if r.program.Keeps() {
		note = keptNote
	}
	err := r.begin(journal.KindPointing, "", []acp.ContentBlock{acp.TextBlock(note)})
	if err != nil && !errors.Is(err, ErrAdmissionClosed) {
		r.log.Error("the turn for the unread messages did not start", "error", err)
	}
	return err == nil
}

const (
	unreadNote = "What came in before this message, at the very end of your turn, you have not read yet. Read it now, and go on."
	keptNote   = "What came in at the very end of your turn, right before or right after this message, you have not read yet. Read it now, and go on."
)
