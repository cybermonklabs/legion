//go:build natslive

package main

import (
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestEdgeCurrentProjectsSessionBoundHoldsAgainstAConcurrentBurst holds the bound on one person's
// sessions at the edge (edgeSessionsPerPerson, 16) against first registrations that arrive at
// once, as the edge forwards a client's requests: of three times the bound registrations of
// distinct ids by one person's token, sent together while the person holds no session, exactly the
// bound are served and leave a record, and every other one is refused 429 edge_sessions_at_bound,
// which says the person holds the bound. A count of the person's sessions read before a create,
// with no fence between the read and the create, lets each of them through.
func TestEdgeCurrentProjectsSessionBoundHoldsAgainstAConcurrentBurst(t *testing.T) {
	t.Parallel()
	rig := newBoundRig(t, edgeAgentShared)
	shared := rig.startShared(t, edgeAgentShared, rig.hub.url)
	token := newEdgeAgentCredential(t, "dee", "tok-bounded-burst", boundSeen)
	rig.dispatch.live(t, token)
	topic := issueTopic(boundSeen, boundSeen+"-41")
	burst := 3 * edgeSessionsPerPerson
	sessionOf := func(n int) string { return fmt.Sprintf("ses_bounded_burst_%02d", n) }

	type answer struct {
		status int
		body   string
		err    error
	}
	answers := make([]answer, burst)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for n := range burst {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			status, _, body, err := rig.client.send(testwait.Context(t), shared.port, http.MethodPost, "/v1/interests/subscribe",
				consumerRegistration(sessionOf(n), "epoch", topic), rig.forwarded(token))
			answers[n] = answer{status: status, body: body, err: err}
		}()
	}
	close(start)
	wg.Wait()

	served := 0
	for n, got := range answers {
		switch {
		case got.err != nil:
			t.Fatalf("the registration of %s got no answer: %v", sessionOf(n), got.err)
		case got.status == http.StatusOK:
			served++
		default:
			requireEdgeRefusalReason(t, got.status, got.body, http.StatusTooManyRequests, listenerwire.EdgeReasonSessionsAtBound,
				fmt.Sprintf("the registration of %s, one of %d sent at once by person %s", sessionOf(n), burst, token.owner))
		}
	}
	recorded := 0
	for n := range burst {
		if _, found := rig.record(t, sessionOf(n)); found {
			recorded++
		}
	}
	if served != edgeSessionsPerPerson || recorded != served {
		t.Errorf("of %d first registrations person %s sent at once, %d were served and %d left a record; want exactly %d of each, the bound of live sessions at the edge for one person",
			burst, token.owner, served, recorded, edgeSessionsPerPerson)
	}
}
