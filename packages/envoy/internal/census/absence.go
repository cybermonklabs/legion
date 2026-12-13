package census

import (
	"time"

	"github.com/sjawhar/envoy/internal/session"
)

// activity is what the owner holds of one known session in the window.
type activity struct {
	key   string
	token string
	// since is the observed clock of the last token change while active, and of the start of the
	// absence while absent. A session absent since before the window holds 0.
	since  uint64
	absent bool
	// record is the state record the bucket holds, or must hold, for the session; nil for a
	// session never seen active in the window, which holds none.
	record *absenceRecord
	seen   uint64
}

// population is the owner's view of every known session in one window.
type population struct {
	window   int64
	takeover bool
	restored map[string]absenceRecord
	states   map[string]*activity
	desired  map[string]absenceRecord
	machines map[string]struct{}
	// olderBuild says the last pass found a record written in the window by a build that does
	// not stamp written_at: one that dropped the field or kept a stale one.
	olderBuild bool
	pass       uint64
}

// newPopulation starts the owner's view of the window that began at the stored time window.
// restored holds the window's state records the bucket held when this owner took the clock over,
// and takeover says it did: a session is then judged by its record, and with none by when its
// known-session record was last written.
func newPopulation(window int64, restored map[string]absenceRecord, takeover bool) *population {
	return &population{
		window: window, takeover: takeover, restored: restored,
		states: make(map[string]*activity), desired: make(map[string]absenceRecord), machines: make(map[string]struct{}),
	}
}

// visitor yields each decoded logical known session: its id, its cached registration (the zero
// value with none) and when its known-session record was last written.
type visitor func(yield func(sessionID string, registration session.Registration, knownWritten time.Time))

// reconcile judges every known session at observed clock observed, with live the live window, and
// answers the state records the bucket must hold, the sessions absent less than Window, and the
// known sessions. Each call reads the current decoded state whole, so the order of what changed
// it does not matter.
func (p *population) reconcile(observed, live uint64, visit visitor) (map[string]absenceRecord, int, int) {
	p.pass++
	clear(p.desired)
	clear(p.machines)
	absent, known := 0, 0
	p.olderBuild = false
	visit(func(sessionID string, registration session.Registration, knownWritten time.Time) {
		token := registration.AdmissionToken
		// A record written in the window whose written_at is absent or not its updated_at was
		// written last by a build that does not stamp it.
		if registration.UpdatedAt*int64(time.Millisecond) > p.window && registration.WrittenAt != registration.UpdatedAt {
			p.olderBuild = true
		}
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
			p.machines[registration.MachineID] = struct{}{}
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

// first is a session's state where the owner first sees it in the window.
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
