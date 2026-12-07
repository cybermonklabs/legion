//go:build natslive

package main

import (
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestEdgeCurrentProjectsSessionBoundHoldsAgainstDuplicateFirstRegistrations holds the bound on one
// person's sessions at the edge (edgeSessionsPerPerson, 16) against a burst in which each first
// registration is sent twice, as a client retries a registration whose answer it has not had yet:
// of twice the bound distinct ids, each registered twice at once while the person holds no
// session, exactly the bound are served, each with a settled record bound to the token, and every
// other answer is 429 edge_sessions_at_bound or 503 first_registration_in_flight with Retry-After.
// An id served by neither of its registrations leaves no record, no consumer and no interest row.
// A second registration that took its id's placeholder for a settled session would be served
// uncounted, beside its first registration refused at the bound, or would make the consumer and the
// interest row of an id whose placeholder that refusal then released.
func TestEdgeCurrentProjectsSessionBoundHoldsAgainstDuplicateFirstRegistrations(t *testing.T) {
	t.Parallel()
	rig := newBoundRig(t, edgeAgentShared)
	shared := rig.startShared(t, edgeAgentShared, rig.hub.url)
	token := newEdgeAgentCredential(t, "gil", "tok-bounded-duplicates", boundSeen)
	rig.dispatch.live(t, token)
	topic := issueTopic(boundSeen, boundSeen+"-43")
	ids := 2 * edgeSessionsPerPerson
	sessionOf := func(n int) string { return fmt.Sprintf("ses_bounded_duplicates_%02d", n) }

	type answer struct {
		status     int
		body       string
		retryAfter string
		err        error
	}
	answers := make([][2]answer, ids)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for n := range ids {
		for try := range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				status, header, body, err := rig.client.send(testwait.Context(t), shared.port, http.MethodPost, "/v1/interests/subscribe",
					consumerRegistration(sessionOf(n), "epoch", topic), rig.forwarded(token))
				answers[n][try] = answer{status: status, body: body, retryAfter: header.Get("Retry-After"), err: err}
			}()
		}
	}
	close(start)
	wg.Wait()

	interests, err := rig.hub.js.KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	served, settled := 0, 0
	for n := range ids {
		sessionID := sessionOf(n)
		idServed := false
		for try, got := range answers[n] {
			asked := fmt.Sprintf("registration %d of %s, one of two of each of %d ids sent at once by person %s", try+1, sessionID, ids, token.owner)
			switch {
			case got.err != nil:
				t.Fatalf("%s got no answer: %v", asked, got.err)
			case got.status == http.StatusOK:
				idServed = true
			case got.status == http.StatusServiceUnavailable:
				requireEdgeRefusalReason(t, got.status, got.body, http.StatusServiceUnavailable, listenerwire.EdgeReasonFirstRegistrationInFlight, asked)
				if got.retryAfter == "" {
					t.Errorf("%s was refused %d %s with no Retry-After", asked, got.status, got.body)
				}
			default:
				requireEdgeRefusalReason(t, got.status, got.body, http.StatusTooManyRequests, listenerwire.EdgeReasonSessionsAtBound, asked)
				if got.retryAfter == "" {
					t.Errorf("%s was refused %d %s with no Retry-After", asked, got.status, got.body)
				}
			}
		}
		entry, found := rig.record(t, sessionID)
		live := found && entry.BoundTo(token.id) && entry.Delivery == session.DeliveryConsumer
		if idServed {
			served++
		}
		if live {
			settled++
		}
		switch {
		case idServed && !live:
			t.Errorf("%s was served and its record (found %v) is no settled session bound to token %s: delivery %q, token %q", sessionID, found, token.id, entry.Delivery, entry.Edge.Token())
		case !idServed && found:
			t.Errorf("%s was served by neither of its registrations and left a record: delivery %q, token %q", sessionID, entry.Delivery, entry.Edge.Token())
		case !idServed:
			name, _ := bus.SessionConsumerName(sessionID)
			if _, err := rig.hub.js.ConsumerInfo(bus.Stream, name); !errors.Is(err, natsgo.ErrConsumerNotFound) {
				t.Errorf("%s was served by neither of its registrations and its consumer %s is read with %v, want none", sessionID, name, err)
			}
			if _, err := interests.Get(sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
				t.Errorf("%s was served by neither of its registrations and its interest row is read with %v, want none", sessionID, err)
			}
		}
	}
	if served != edgeSessionsPerPerson || settled != served {
		t.Errorf("of %d ids person %s registered twice each at once, %d were served and %d hold a settled record; want exactly %d of each, the bound of live sessions at the edge for one person",
			ids, token.owner, served, settled, edgeSessionsPerPerson)
	}
}
