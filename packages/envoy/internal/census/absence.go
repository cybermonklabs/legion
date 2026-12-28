package census

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
)

type activity struct {
	key    string
	token  string
	since  uint64
	absent bool
	record *absenceRecord
	seen   uint64
}

type population struct {
	window   int64
	takeover bool
	restored map[string]absenceRecord
	states   map[string]*activity
	desired  map[string]absenceRecord
	pass     uint64
}

func newPopulation(window int64, restored map[string]absenceRecord, takeover bool) *population {
	return &population{
		window: window, takeover: takeover, restored: restored,
		states: make(map[string]*activity), desired: make(map[string]absenceRecord),
	}
}

type visitor func(yield func(sessionID string, registration session.Registration, knownWritten time.Time))

func (p *population) reconcile(observed, live uint64, visit visitor) (map[string]absenceRecord, int, int) {
	p.pass++
	clear(p.desired)
	absent, known := 0, 0
	visit(func(sessionID string, registration session.Registration, knownWritten time.Time) {
		token := registration.AdmissionToken
		s := p.states[sessionID]
		if s == nil {
			s = p.first(sessionID, token, knownWritten, observed)
			p.states[sessionID] = s
		}
		if s.seen == p.pass {
			return
		}
		s.seen = p.pass
		known++
		if validToken(token) && token != s.token {
			s.token = token
			if s.absent {
				s.absent, s.since = false, observed
				s.record = &absenceRecord{Window: p.window, Activity: token}
			} else {
				s.since = observed
			}
		}
		if !s.absent && observed-min(s.since, observed) > live {
			s.absent = true
			s.record = &absenceRecord{Window: p.window, Activity: s.token, Since: s.since, Absent: true}
		}
		if s.record != nil {
			p.desired[s.key] = *s.record
		}
		if s.absent && observed-min(s.since, observed) < uint64(Window) {
			absent++
		}
	})
	for sessionID, s := range p.states {
		if s.seen != p.pass {
			delete(p.states, sessionID)
		}
	}
	return p.desired, absent, known
}

func (p *population) first(sessionID, token string, knownWritten time.Time, observed uint64) *activity {
	s := &activity{key: sessionKey(sessionID)}
	if record, found := p.restored[s.key]; found && record.Window == p.window {
		s.token, s.record = record.Activity, &record
		if record.Absent {
			s.since, s.absent = record.Since, true
		} else {
			s.since = observed
		}
		return s
	}
	activeNow := validToken(token)
	if p.takeover {
		activeNow = knownWritten.After(time.Unix(0, p.window))
	}
	if !activeNow {
		s.token, s.absent = token, true
		return s
	}
	s.token, s.since = token, observed
	s.record = &absenceRecord{Window: p.window, Activity: token}
	return s
}
