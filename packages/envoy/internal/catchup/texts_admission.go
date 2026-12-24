package catchup

import (
	"errors"
	"sync"
	"time"
)

// A context's texts requests on one replica come from a bucket of textsBurst, enough for a full set
// of 256 digests at once, which refills one request every textsRefill, the retry interval a held
// context answers: the bucket asks a library's start to wait no longer than a hold does, and a
// context that sends texts in a loop costs the context bucket's stream leader a burst of 256 text
// reads and then 64 every textsRefill on each replica.
const (
	textsBurst  = 4
	textsRefill = 10 * time.Second
)

// errTextsInFlight is a texts request of a context that has one in flight on the replica.
var errTextsInFlight = errors.New("a texts request of the context is in flight on this replica")

// textsAdmission is one replica's admission of texts requests, by context: at most one in flight,
// and a bucket of textsBurst requests refilling one every textsRefill on the service's clock. A
// context holds an entry only while a request of it is in flight or its bucket is short of full,
// since a full bucket is the one a context that never sent texts has: each admission first forgets
// every other context, so the map holds only contexts read in the last textsBurst refills. The zero
// value is ready, every bucket full.
type textsAdmission struct {
	mu       sync.Mutex
	contexts map[string]textsContext
}

// textsContext is a context's entry: whether a request of it is in flight here, the requests its
// bucket holds, and the time its next refill is counted from.
type textsContext struct {
	inFlight bool
	tokens   int
	from     time.Time
}

// refilled is e with its bucket refilled to now: one request for each textsRefill since from, at
// most textsBurst.
func (e textsContext) refilled(now time.Time) textsContext {
	if refills := int(now.Sub(e.from) / textsRefill); e.tokens < textsBurst && refills > 0 {
		e.tokens = min(textsBurst, e.tokens+refills)
		e.from = e.from.Add(time.Duration(refills) * textsRefill)
	}
	return e
}

// admitTexts admits a texts request of context cid of session sid now, by the service's clock, and
// answers the release that ends it. A request of a context that has one in flight here is refused
// errTextsInFlight, and one past the context's bucket an unavailableError of reason texts_rate whose
// retry is the time until the bucket's next refill; neither takes a request from the bucket.
func (s *Service) admitTexts(sid, cid string) (func(), error) {
	key := sid + "." + cid
	now := s.now()
	a := &s.texts
	a.mu.Lock()
	defer a.mu.Unlock()
	a.forget(now)
	e, held := a.contexts[key]
	if !held {
		e = textsContext{tokens: textsBurst}
	}
	if e.inFlight {
		return nil, errTextsInFlight
	}
	e = e.refilled(now)
	if e.tokens == 0 {
		return nil, &unavailableError{reason: "texts_rate", retry: e.from.Add(textsRefill).Sub(now)}
	}
	if e.tokens == textsBurst {
		e.from = now
	}
	e.tokens--
	e.inFlight = true
	if a.contexts == nil {
		a.contexts = map[string]textsContext{}
	}
	a.contexts[key] = e
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		e := a.contexts[key]
		e.inFlight = false
		a.contexts[key] = e
	}, nil
}

// forget drops the entry of each context with no request in flight whose bucket is full again by
// now.
func (a *textsAdmission) forget(now time.Time) {
	for key, e := range a.contexts {
		if !e.inFlight && e.refilled(now).tokens == textsBurst {
			delete(a.contexts, key)
		}
	}
}
