package claude

import (
	"time"

	"github.com/sjawhar/envoy/agenthost/abi/mod"
)

type admission int

const (
	admitted admission = iota
	dismissed
	taken
	unnamed
)

type heldPoll struct {
	answered bool
	answer   func(requests []mod.Request)
	timer    *time.Timer
}

type holder struct {
	name       string
	session    string
	apartSince time.Time
	lastPollAt time.Time
	wasAway    bool
	givenUp    bool
	polls      map[*heldPoll]struct{}
}

type seat struct {
	now     func() time.Time
	away    time.Duration
	holder  *holder
	served  string
	shared  bool
	givenUp func(gone *holder)
}

func newSeat(now func() time.Time, away time.Duration, givenUp func(gone *holder)) *seat {
	return &seat{now: now, away: away, holder: nobody(), givenUp: givenUp}
}

func nobody() *holder {
	return &holder{polls: map[*heldPoll]struct{}{}}
}

func (s *seat) compare() {
	h := s.holder
	if s.shared && s.served != "" && h.session != "" && h.session != s.served {
		if h.apartSince.IsZero() {
			h.apartSince = s.now()
		}
		return
	}
	h.apartSince = time.Time{}
}

func (s *seat) shares() {
	s.shared = true
	s.compare()
}

func (s *seat) isConnected() bool {
	h := s.holder
	return len(h.polls) > 0 || (!h.lastPollAt.IsZero() && s.now().Sub(h.lastPollAt) < s.away)
}

func (s *seat) answersPolls() {
	for poll := range s.holder.polls {
		poll.timer.Stop()
		poll.answer(nil)
	}
	clear(s.holder.polls)
}

func (s *seat) givesUp() {
	s.answersPolls()
	gone := s.holder
	gone.givenUp = true
	s.holder = nobody()
	s.givenUp(gone)
}

func (s *seat) isOver() bool {
	since := s.holder.apartSince
	return !since.IsZero() && s.now().Sub(since) >= s.away
}

func (s *seat) admits(mod string, isPoll, namesSession bool) admission {
	name, over := s.holder.name, s.isOver()
	if name == mod {
		if !isPoll || !over {
			return admitted
		}
		s.givesUp()
		return dismissed
	}
	if name != "" {
		s.shares()
		if !over {
			return taken
		}
	}
	if !namesSession {
		return unnamed
	}
	if name != "" {
		s.givesUp()
	}
	s.holder.name = mod
	return admitted
}

func (s *seat) missedTwoLooks() bool {
	h := s.holder
	wasAway := h.wasAway
	h.wasAway = !s.isConnected()
	return h.name != "" && wasAway && h.wasAway
}

func (s *seat) hears() {
	s.holder.lastPollAt = s.now()
	s.holder.wasAway = false
}

func (s *seat) names(session string) {
	s.holder.session = session
	s.compare()
}

func (s *seat) serves(session string) {
	s.served = session
	s.compare()
}
