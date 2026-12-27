package catchup

import (
	"time"

	"github.com/sjawhar/envoy/listenerwire"
)

// R3's stored-read admission: at most storedReadMax stored reads a second across the service, of
// which daemonShare are the daemon caller kind's and sessionShare the session kind's, never
// borrowed from each other.
const (
	storedReadMax = 800
	daemonShare   = 11
	sessionShare  = storedReadMax - daemonShare
	// A bucket counts in slot-nanoseconds, so one read is rateSlotCount seconds of one slot and a
	// refill keeps every fraction of a read whatever the clock's step.
	readToken = int64(rateSlotCount * time.Second)
)

// StoredReadsSeries counts the stored reads a replica admitted, by caller kind.
const StoredReadsSeries = "envoy_catchup_stored_reads_total"

// readAdmission is a replica's two read buckets and the session contexts it has a read in flight
// for. Its state is guarded by the slots' mutex, so a change of the slots and a token are ordered.
type readAdmission struct {
	s *Service
	// at is the slot clock's time the buckets are refilled to.
	at              time.Duration
	session, daemon int64
	inFlight        map[string]struct{}
}

func newReadAdmission(s *Service) *readAdmission {
	return &readAdmission{s: s, at: s.slots.clock.Now(), inFlight: make(map[string]struct{})}
}

// advanceLocked refills both buckets to now at each kind's share of the slots covered, segment by
// segment between the cutoffs that fall before now, and never moves back.
func (a *readAdmission) advanceLocked(now time.Duration) {
	for a.at < now {
		next := now
		for _, slot := range a.s.slots.slots {
			if cutoff := slot.acked + slotCutoff; slot.phase == slotHeld && cutoff > a.at && cutoff < next {
				next = cutoff
			}
		}
		held := int64(a.s.slots.heldLocked(a.at))
		elapsed := int64(next - a.at)
		a.session = min(a.session+elapsed*held*sessionShare, max(readToken, held*sessionShare*int64(time.Second)))
		a.daemon = min(a.daemon+elapsed*held*daemonShare, daemonShare*readToken)
		a.at = next
		a.clampLocked(next)
		a.s.slots.observeLocked(next)
	}
}

// clampLocked drops what the session bucket holds above one second's refill at the slots covered
// at now, and at least one read.
func (a *readAdmission) clampLocked(now time.Duration) {
	held := int64(a.s.slots.heldLocked(max(now, a.at)))
	a.session = min(a.session, max(readToken, held*sessionShare*int64(time.Second)))
}

// admit takes a token of kind's bucket for a stored read, and for a session read marks context, its
// <sid>.<ctx>, in flight until release. It refuses, for reason rate, every read once Stop has begun
// or while the replica covers no slot or the bucket holds less than one read, and for reason
// in_flight a session read whose context already has one in flight here. The cutoff is checked at
// the token alone: an admitted read runs to its end whatever the slots do after it.
func (a *readAdmission) admit(kind listenerwire.CatchupStoredReadKind, context string) (release func(), refusal *listenerwire.CatchupRefusal) {
	s := a.s
	s.mu.Lock()
	s.slots.mu.Lock()
	now := max(s.slots.clock.Now(), a.at)
	a.advanceLocked(now)
	reason := storedReadRefusalReason("")
	switch {
	case s.stopping || s.slots.heldLocked(now) == 0:
		reason = storedReadRefusalRate
	case kind == listenerwire.CatchupStoredReadSession:
		if _, busy := a.inFlight[context]; busy {
			reason = storedReadRefusalInFlight
		} else if a.session < readToken {
			reason = storedReadRefusalRate
		} else {
			a.session -= readToken
			a.inFlight[context] = struct{}{}
		}
	default:
		if a.daemon < readToken {
			reason = storedReadRefusalRate
		} else {
			a.daemon -= readToken
		}
	}
	var (
		slots []int
		order uint64
	)
	if reason == "" {
		s.slots.order++
		order = s.slots.order
		if s.hooks.readAdmitted != nil {
			for i := range s.slots.slots {
				if s.slots.coveredLocked(i, now) {
					slots = append(slots, i)
				}
			}
		}
	}
	observed := s.slots.takeObservedLocked()
	s.slots.mu.Unlock()
	s.mu.Unlock()
	observed.tell()
	if reason != "" {
		if reason == storedReadRefusalInFlight {
			s.logger.Warn("catch-up refuses a stored read whose context has another read in flight", "kind", string(kind), "subject", readPrefix+string(kind)+"."+context)
		}
		return nil, s.storedReadRefusal(kind, reason)
	}
	s.admittedReads.Inc([2]string{"kind", string(kind)})
	release = func() {}
	if kind == listenerwire.CatchupStoredReadSession {
		release = func() {
			s.slots.mu.Lock()
			delete(a.inFlight, context)
			s.slots.mu.Unlock()
		}
	}
	if s.hooks.readAdmitted != nil {
		s.hooks.readAdmitted(kind, slots, now, order)
	}
	return release, nil
}
