package catchup

import (
	"context"
	"math/rand/v2"
	"sync"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

// StoredReadRefusalsSeries counts the stored reads a replica refused for admission, by caller kind
// and reason (storedReadRefusal).
const StoredReadRefusalsSeries = "envoy_catchup_stored_read_refusals_total"

// storedReadRefusalReason is why a replica refused a stored read for admission (R3): rate, where
// it had no admission left to give, as while it covers no rate slot, and in_flight, where a read
// of the same context already runs on it.
type storedReadRefusalReason string

const (
	storedReadRefusalRate     storedReadRefusalReason = "rate"
	storedReadRefusalInFlight storedReadRefusalReason = "in_flight"
)

// storedReadDaemon is the Legion daemon's trusted read as a caller kind of the stored reads.
const storedReadDaemon = listenerwire.CatchupStoredReadKind(listenerwire.CatchupDaemonReadKind)

// The retry interval of a stored-read refusal is drawn at random between storedReadRetryLeast and
// storedReadRetryMost milliseconds, so that callers refused together retry apart (R3).
const (
	storedReadRetryLeast = 1000
	storedReadRetryMost  = 3000
)

// storedReadRefusal is the refusal of a stored read of kind for reason: unavailable, with a retry
// interval drawn at random from storedReadRetryLeast to storedReadRetryMost milliseconds, counted in
// StoredReadRefusalsSeries under kind and reason.
func (s *Service) storedReadRefusal(kind listenerwire.CatchupStoredReadKind, reason storedReadRefusalReason) *listenerwire.CatchupRefusal {
	draw := rand.Uint64
	if s.hooks.retryDraw != nil {
		draw = s.hooks.retryDraw
	}
	retry := storedReadRetryLeast + draw()%(storedReadRetryMost-storedReadRetryLeast+1)
	s.storedReadRefusals.Inc([2]string{"kind", string(kind)}, [2]string{"reason", string(reason)})
	return &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &retry}
}

// uncovered is the refusal, for reason rate, of a stored read of kind that reached the replica
// while it covers no rate slot, nil while it covers one: a read its draining subscription had
// already taken, or one a server routed to it before it learnt of the drain.
func (s *Service) uncovered(kind listenerwire.CatchupStoredReadKind) *listenerwire.CatchupRefusal {
	if s.slots.covers(s.slots.clock.Now()) {
		return nil
	}
	return s.storedReadRefusal(kind, storedReadRefusalRate)
}

// storedReadSubjects are the subjects of the stored reads, by the name a failed answer's log gives
// each: the session's stored read through the session account's import, the Legion daemon's trusted
// read, and the read of any other caller kind, which no account imports and which the stored read
// refuses unless the closed list of kinds holds it. A read on two of them still reaches one
// subscription, since the servers pick within a queue group whatever subject each member took, and
// each answers it alike (reads).
var storedReadSubjects = []struct{ name, subject string }{
	{"read", readPrefix + string(listenerwire.CatchupStoredReadSession) + ".*.*"},
	{"daemon-read", daemonReadPrefix + "*"},
	{"read-other-kinds", readPrefix + ">"},
}

// readSubscriptions are a replica's queue subscriptions to the stored-read subjects, in queueGroup
// on its answering client: one to each subject for each rate slot it covers, and no other, so the
// servers hand each replica the share of the stored reads its slots give it and none to a replica
// that covers no slot (R3, "Reads follow the slots"). follow adds and drains them as the count
// covered changes (rateSlots.onChange), which falls to 0 when the replica stops serving or stops.
type readSubscriptions struct {
	s *Service
	// handlers are the handler of each subject's subscriptions, in storedReadSubjects' order.
	handlers []func(context.Context, *bus.ServiceRequest)

	mu   sync.Mutex
	held [][]*bus.QueueServer
}

func newReadSubscriptions(s *Service) *readSubscriptions {
	r := &readSubscriptions{s: s, held: make([][]*bus.QueueServer, len(storedReadSubjects))}
	read := s.storedReads()
	for _, subject := range storedReadSubjects {
		r.handlers = append(r.handlers, s.serve(endpoint{name: subject.name, subject: subject.subject, handle: read}))
	}
	return r
}

// follow adds or drains subscriptions until each subject has one for each slot the replica covers
// now. It reads the count afresh rather than taking the count onChange told, since two counts told
// from two goroutines can arrive out of order, and it holds its lock across the change, so the
// last change made follows the last count read. A subscription the client refuses is logged and
// left for the next change of the count.
func (r *readSubscriptions) follow() {
	r.mu.Lock()
	defer r.mu.Unlock()
	want := r.s.slots.held(r.s.slots.clock.Now())
	r.s.mu.Lock()
	answer := r.s.answer
	r.s.mu.Unlock()
	for i, subject := range storedReadSubjects {
		for len(r.held[i]) > want {
			last := len(r.held[i]) - 1
			if err := r.held[i][last].Drain(); err != nil {
				r.s.logger.Warn("catch-up's drain of a stored-read subscription failed", "subject", subject.subject, "error", err)
			}
			r.held[i] = r.held[i][:last]
		}
		for answer != nil && len(r.held[i]) < want {
			// The context of each read is the subscription's alone, and s.serve bounds every read
			// by the replica's stop, so a drain ends no read its subscription took.
			server, err := answer.ServeQueue(context.Background(), subject.subject, queueGroup, r.handlers[i])
			if err != nil {
				r.s.logger.Warn("catch-up could not add a stored-read subscription", "subject", subject.subject, "held", len(r.held[i]), "slots", want, "error", err)
				break
			}
			r.held[i] = append(r.held[i], server)
		}
	}
}
