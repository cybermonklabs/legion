package agentrun

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/backoff"
)

type sent struct {
	id           string
	turn         string
	conversation string
	began        time.Time
	went         time.Time
	named        bool
	inside       bool
	note         bool
	unsure       bool
	prompt       *turn
	sought       []Sought
	places       []Place
}

func (s *sent) before(other *sent) int {
	switch {
	case s.named && !other.named:
		return -1
	case other.named && !s.named:
		return 1
	}
	return cmp.Or(other.began.Compare(s.began), cmp.Compare(len(other.sought[0].Blocks), len(s.sought[0].Blocks)), s.went.Compare(other.went), strings.Compare(s.id, other.id))
}

func (r *runner) promptOf(t *turn) *sent {
	message := r.journal.Message(t.message)
	s := &sent{id: t.message, turn: t.id, conversation: t.conversation, began: t.started, went: message.Went, named: len(t.took) > 0, prompt: t}
	for _, id := range t.took {
		s.sought = append(s.sought, Sought{ID: id, Blocks: t.blocks})
	}
	if !s.named && message.Turn == t.id {
		s.sought = []Sought{{Blocks: t.blocks, Since: message.Window.Since, Until: message.Window.Until}}
	}
	return s
}

func (r *runner) steered(id string, m *message) *sent {
	message := r.journal.Message(id)
	return &sent{id: id, turn: m.turn.id, conversation: m.turn.conversation, began: m.turn.started, went: message.Went, inside: true,
		sought: []Sought{{Blocks: m.blocks, Since: message.Window.Since}}}
}

func (r *runner) unproven(except string) (others []*sent) {
	for id, m := range r.messages {
		if m.steered && id != except {
			others = append(others, r.steered(id, m))
		}
	}
	for _, t := range append(slices.Collect(maps.Values(r.unshown)), r.turn) {
		if t == nil || t.message == "" || t.message == except || t.shown || !t.sent {
			continue
		}
		if s := r.promptOf(t); len(s.sought) > 0 {
			others = append(others, s)
		}
	}
	return others
}

func (r *runner) find(s *sent) (shown, read bool) {
	if !r.locate(s) {
		return false, false
	}
	if len(s.places) == 0 {
		return false, true
	}
	r.mu.Lock()
	others := r.unproven(s.id)
	r.mu.Unlock()
	for _, other := range others {
		if !r.locate(other) {
			return false, false
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	place, sure, found := r.placeOf(s, others)
	if !found {
		return false, true
	}
	shown = r.prove(s, place, sure)
	return shown, shown
}

func (r *runner) locate(s *sent) bool {
	for _, sought := range s.sought {
		places, err := r.shows(s.conversation, sought)
		if err != nil {
			r.log.Error("look for a message in the conversation", "message", s.id, "error", err)
			return false
		}
		s.places = append(s.places, places...)
	}
	return true
}

func (r *runner) placeOf(s *sent, others []*sent) (place Place, sure, found bool) {
	var taken []Place
	for _, each := range slices.SortedStableFunc(slices.Values(append(others, s)), (*sent).before) {
		i := slices.IndexFunc(each.places, func(place Place) bool {
			return (each.note || r.unclaimed(each.id, place)) && !slices.ContainsFunc(taken, place.touches)
		})
		if each == s {
			if i < 0 {
				return Place{}, false, false
			}
			place = s.places[i]
			break
		}
		if i >= 0 {
			taken = append(taken, each.places[i])
		}
	}
	m := r.messages[s.id]
	sure = !s.unsure && (m == nil || !m.unsure)
	for _, other := range others {
		if s.named || !slices.ContainsFunc(other.places, func(theirs Place) bool { return r.unclaimed(other.id, theirs) && theirs.touches(place) }) {
			continue
		}
		if !s.inside && time.Since(s.began) < slowestLook {
			return Place{}, false, false
		}
		sure = false
		if m := r.messages[other.id]; m != nil {
			m.unsure = true
		}
	}
	return place, sure, true
}

func (r *runner) prove(s *sent, place Place, sure bool) bool {
	before := r.journal.Message(s.id)
	line := written{Place: place, Delivery: s.id, Actor: r.writer(s.id), Unsure: !sure, At: cmp.Or(before.Went, s.went)}
	first := before.State != journal.MessageStarted
	if first || s.prompt != nil && !s.prompt.shown {
		if err := r.claim(line); err != nil {
			r.log.Error("the place of a message in the conversation is not saved", "message", s.id, "error", err)
			return false
		}
		if place.Row != "" && place.Message == "" {
			r.watchers.Go(func() { r.nameRow(s.conversation, line) })
		}
	}
	if s.turn != "" {
		if err := r.failure(r.journal.Shown(s.turn, s.id)); err != nil {
			r.log.Error("the proof of a message is not saved", "turn", s.turn, "message", s.id, "error", err)
			return false
		}
	}
	for _, t := range []*turn{r.turn, r.unshown[s.id]} {
		if t != nil && t.id == s.turn && t.message == s.id {
			t.shown = true
		}
	}
	if s.prompt != nil {
		s.prompt.shown = true
	}
	delete(r.messages, s.id)
	delete(r.unshown, s.id)
	if first {
		r.hub.MessageState(s.id, legionacp.MessageSaved)
	}
	r.notify()
	return true
}

// completeProofs gives the journal each proof of which the last launcher saved only the first half: it died between
// the line in the file of writers and the journal.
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

// readUnread is the one place that decides on the unread messages: those that went into a turn that ran, and that are in
// the conversation. Such a message stays unread until the model answers a request that had it. No start or end of a turn
// changes that, no failure, no compaction and no new launcher. When a few looks after the last turn found no answer and
// nothing else starts a turn, one turn points to all of them. It is the only one: when it fails for good, the next turn
// has them.
func (r *runner) readUnread(ctx context.Context) {
	past, count := 0, 0
	for wait, late := firstLook, 0; ; {
		r.mu.Lock()
		changed, ended := r.changed, r.past
		r.mu.Unlock()
		unread, read := r.unanswered()
		if ended != past || unread != count {
			past, count, wait, late = ended, unread, firstLook, 0
		}
		late++
		if unread > 0 && (!read || late <= missedLooks || !r.pointToUnread(ended)) {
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

// unanswered looks for an answer to each unread message, and gives how many still have none. read says whether each look
// could read the conversation.
func (r *runner) unanswered() (unread int, read bool) {
	messages, _ := r.journal.Unread()
	read = true
	for _, id := range messages {
		answered, err := r.isAnswered(id)
		if answered {
			err = r.failure(r.journal.Seen(id))
		}
		if err != nil {
			r.log.Error("look whether the model read a message", "message", id, "error", err)
			read = false
		}
		if !answered || err != nil {
			unread++
		}
	}
	return unread, read
}

func (r *runner) isAnswered(id string) (bool, error) {
	r.mu.Lock()
	var place Place
	for _, lines := range r.claims {
		for _, line := range lines {
			if line.Delivery == id {
				place = line.Place
			}
		}
	}
	conversation := r.conversation
	r.mu.Unlock()
	for _, id := range []string{place.Row, place.Message} {
		if id == "" || conversation == "" {
			continue
		}
		if places, err := r.shows(conversation, Sought{ID: id, Seen: true}); err != nil || len(places) > 0 {
			return err == nil, err
		}
	}
	return false, nil
}

// pointToUnread starts the turn that points to the unread messages, when one is due, no turn runs or waits, and no new
// try is to come. It starts none when a turn ended since the look. It says no when the turn did not start for an error, or
// while the runner looks for the end of a job that went into a turn, which the same turn is for when the conversation has it.
func (r *runner) pointToUnread(past int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, due := r.journal.Unread()
	if !due || r.session == nil || r.closing || r.past != past || !r.free() || r.owes() || r.triesAgain() {
		return true
	}
	if slices.ContainsFunc(r.items, func(it *item) bool { return it.soon }) {
		return false
	}
	err := r.begin(journal.KindPointing, "", []acp.ContentBlock{acp.TextBlock(unreadNote)})
	if err != nil {
		r.log.Error("the turn for the unread messages did not start", "error", err)
	}
	return err == nil
}

const unreadNote = "What came in before this message, at the very end of your turn, you have not read yet. Read it now, and go on."
