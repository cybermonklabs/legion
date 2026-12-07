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

// TestEdgeCurrentProjectsSessionBoundHoldsAcrossReplicas holds the bound on one person's sessions
// at the edge (edgeSessionsPerPerson, 16) across shared listeners that run as replicas on one hub,
// as the edge forwards a client's requests to whichever replica answers: of three times the bound
// first registrations of distinct ids by one person's token, sent at once while the person holds
// no session and split between replicas A and B in turn, exactly the bound are served and leave a
// record bound to the token, and every other one is refused 429 edge_sessions_at_bound and leaves
// none. A lock of one listener's fences only the registrations that listener serves, so it would
// let each replica serve up to the bound, twice the bound in all.
func TestEdgeCurrentProjectsSessionBoundHoldsAcrossReplicas(t *testing.T) {
	t.Parallel()
	const (
		replicaA = "example-shared"
		replicaB = "example-shared-b"
	)
	rig := newBoundRig(t, replicaA, replicaB)
	names := []string{replicaA, replicaB}
	replicas := []*listenerProcess{rig.startShared(t, replicaA, rig.hub.url), rig.startShared(t, replicaB, rig.hub.url)}
	token := newEdgeAgentCredential(t, "fay", "tok-bounded-replicas", boundSeen)
	rig.dispatch.live(t, token)
	topic := issueTopic(boundSeen, boundSeen+"-42")
	burst := 3 * edgeSessionsPerPerson
	sessionOf := func(n int) string { return fmt.Sprintf("ses_bounded_replicas_%02d", n) }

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
			status, _, body, err := rig.client.send(testwait.Context(t), replicas[n%len(replicas)].port, http.MethodPost, "/v1/interests/subscribe",
				consumerRegistration(sessionOf(n), "epoch", topic), rig.forwarded(token))
			answers[n] = answer{status: status, body: body, err: err}
		}()
	}
	close(start)
	wg.Wait()

	served := map[string]int{}
	for n, got := range answers {
		asked := fmt.Sprintf("the registration of %s through replica %s, one of %d sent at once by person %s to two replicas",
			sessionOf(n), names[n%len(names)], burst, token.owner)
		switch {
		case got.err != nil:
			t.Fatalf("%s got no answer: %v", asked, got.err)
		case got.status == http.StatusOK:
			served[names[n%len(names)]]++
			rig.requireBoundTo(t, sessionOf(n), token, asked)
		default:
			requireEdgeRefusalReason(t, got.status, got.body, http.StatusTooManyRequests, listenerwire.EdgeReasonSessionsAtBound, asked)
			if _, found := rig.record(t, sessionOf(n)); found {
				t.Errorf("%s was refused and left a record", asked)
			}
		}
	}
	if total := served[replicaA] + served[replicaB]; total != edgeSessionsPerPerson {
		t.Errorf("of %d first registrations person %s sent at once to two replicas, %d were served (%d by %s, %d by %s); want exactly %d, the bound of live sessions at the edge for one person on every replica together",
			burst, token.owner, total, served[replicaA], replicaA, served[replicaB], replicaB, edgeSessionsPerPerson)
	}
}
