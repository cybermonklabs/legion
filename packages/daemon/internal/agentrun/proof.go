package agentrun

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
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
	return cmp.Or(other.began.Compare(s.began), cmp.Compare(len(other.sought[0].Blocks), len(s.sought[0].Blocks)), s.went.Compare(other.went))
}

func (r *runner) promptOf(t *turn) *sent {
	message := r.journal.Message(t.message)
	s := &sent{id: t.message, turn: t.id, conversation: t.conversation, began: t.started, went: message.Went, named: len(t.took) > 0}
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
		places, err := r.program.Shows(s.conversation, sought)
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
	sure = m == nil || !m.unsure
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
	if first {
		if err := r.claim(line); err != nil {
			r.log.Error("the place of a message in the conversation is not saved", "message", s.id, "error", err)
			return false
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
	delete(r.messages, s.id)
	delete(r.unshown, s.id)
	if first {
		r.hub.MessageState(s.id, legionacp.MessageSaved)
		if s.inside {
			r.watchers.Go(func() { r.untilRead(s, place) })
		}
		if place.Row != "" && place.Message == "" {
			r.watchers.Go(func() { r.nameRow(s.conversation, line) })
		}
	}
	r.notify()
	return true
}

func (r *runner) untilRead(s *sent, place Place) {
	read := s.sought[0]
	read.Seen = true
	for wait, late := firstLook, 0; late < missedLooks; wait = min(2*wait, slowestLook) {
		_, over := r.journal.End(s.turn)
		seen := &sent{id: s.id, conversation: s.conversation, sought: []Sought{read}}
		switch known := r.locate(seen); {
		case slices.ContainsFunc(seen.places, place.touches):
			return
		case known && over:
			late++
		}
		if backoff.Sleep(r.life, wait) != nil {
			return
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if end, _ := r.journal.LastEnd(); end.Turn != s.turn || end.Reason != launcherwire.EndReasonCompleted || !r.free() || r.owes() {
		return
	}
	if err := r.begin(journal.KindWork, "", unreadPrompt()); err != nil {
		r.log.Error("the turn for a message that the model did not read did not start", "message", s.id, "turn", s.turn, "error", err)
	}
}
