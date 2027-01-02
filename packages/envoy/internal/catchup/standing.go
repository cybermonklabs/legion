package catchup

import (
	"maps"
	"sync"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	standsTooLong    = 2 * time.Minute
	sayStandingEvery = 10 * time.Minute
	dropUnheardEvery = time.Minute
)

type standing struct {
	mu        sync.Mutex
	sessions  map[string]*standsAt
	said      map[string]time.Time
	droppedAt time.Time
}

type standsAt struct {
	through      map[string]native.SessionPlace
	since, heard time.Time
}

func newStanding() *standing {
	return &standing{sessions: map[string]*standsAt{}, said: map[string]time.Time{}}
}

func (s *Service) watchPlace(sid string, page native.SessionMailPage) {
	if stood := s.still.answered(sid, page, s.clock.Now()); stood != 0 {
		s.logger.Warn("the mail of a session stands still", "session", sid, "seq", page.Through[sid].Seq, "for", stood.Round(time.Second).String())
	}
}

func (s *standing) answered(sid string, page native.SessionMailPage, now time.Time) (say time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropUnheard(now)
	at := s.sessions[sid]
	stands := at != nil && now.Sub(at.heard) < unheardFor && samePlaces(at.through, page.Through)
	switch outcome := pageOutcome(page); {
	case stands && outcome == outcomePageWaitsForRow:
		at.heard = now
		return 0
	case outcome != outcomePageWaitsForOld:
		delete(s.sessions, sid)
		return 0
	case !stands:
		s.sessions[sid] = &standsAt{through: page.Through, since: now, heard: now}
		return 0
	}
	at.heard = now
	stood := now.Sub(at.since)
	if stood <= standsTooLong || now.Sub(s.said[sid]) < sayStandingEvery {
		return 0
	}
	s.said[sid] = now
	return stood
}

func (s *standing) dropUnheard(now time.Time) {
	if now.Sub(s.droppedAt) < dropUnheardEvery {
		return
	}
	s.droppedAt = now
	maps.DeleteFunc(s.sessions, func(_ string, at *standsAt) bool { return now.Sub(at.heard) >= unheardFor })
	maps.DeleteFunc(s.said, func(_ string, said time.Time) bool { return now.Sub(said) >= sayStandingEvery })
}

func samePlaces(a, b map[string]native.SessionPlace) bool {
	return maps.EqualFunc(a, b, func(a, b native.SessionPlace) bool { return a.Seq == b.Seq })
}
