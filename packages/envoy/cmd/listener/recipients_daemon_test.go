package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// countedFollowers is how many sessions follow the topic each publish of the tests below is on.
const countedFollowers = 3

// newCountedBrokerRig is the broker rig (newBrokerRig) with the known-session store the counts read
// (listenerDeps.known), and countedFollowers live sessions that follow topic, each with a live
// session entry, an interest row of the rig's machine and a known-session record. It returns once
// the three copies a count reads hold every follower.
func newCountedBrokerRig(t *testing.T, topic string) *brokerRig {
	t.Helper()
	rig := newBrokerRig(t)
	rig.deps.known = openKnownSessionsOn(t, rig.deps.client.Conn, time.Now)
	ctx := testwait.Context(t)
	followers := make([]string, 0, countedFollowers)
	for i := range countedFollowers {
		id := fmt.Sprintf("ses_counted_follower_%d", i)
		followers = append(followers, id)
		rig.register(t, id)
		if _, err := rig.deps.registry.UpsertWithin(ctx, store.Interest{SessionID: id, MachineID: "test-machine"}, []string{topic}, nil); err != nil {
			t.Fatalf("write %s's interest row: %v", id, err)
		}
		if err := rig.deps.known.RecordWithin(ctx, session.KnownSession{SessionID: id, Title: id, Topics: []string{topic}}, nil); err != nil {
			t.Fatalf("write %s's known-session record: %v", id, err)
		}
	}
	testwait.Until(t, "the three copies a count reads to hold each follower of "+topic, func() (string, bool) {
		for _, id := range followers {
			if _, cached := rig.deps.registry.CachedInterest(id); !cached {
				return id + " has no interest row in the copy", false
			}
			if _, known := rig.deps.known.Get(id); !known {
				return id + " has no known-session record in the copy", false
			}
			if _, state := rig.deps.sessions.Lookup(id); state != session.Live {
				return fmt.Sprintf("%s reads %s in the session copy", id, state), false
			}
		}
		return "every follower held", true
	})
	return rig
}

// countedPublishOf is one publish of a message on topic, from no source session as the Legion
// daemon publishes its notices, through handler: under token, a broker access token the rig's
// broker answers for, or, where token is empty, under the shared bearer listenerTestToken. It
// returns the answer and the session id of each record either store's matcher emitted to the
// publish's count (countVisitsKey), so a publish that makes no count returns none.
func countedPublishOf(t *testing.T, rig *brokerRig, handler http.Handler, token, topic string) (*httptest.ResponseRecorder, []string) {
	t.Helper()
	body := messageJSON(t, map[string]any{"topic": topic, "message": "who reads the daemon"}, nil)
	var request *http.Request
	if token != "" {
		request = brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/messages/publish", token, body)
	} else {
		request = httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(body))
		request.Host = "127.0.0.1:9020"
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+listenerTestToken)
	}
	var (
		mu      sync.Mutex
		visited []string
	)
	request = request.WithContext(context.WithValue(request.Context(), countVisitsKey{}, func(_ countStore, sessionID string) {
		mu.Lock()
		defer mu.Unlock()
		visited = append(visited, sessionID)
	}))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("publish on %s: status %d, body %s; want 200", topic, recorder.Code, recorder.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	return recorder, visited
}

// TestADaemonsPublishCarriesNoCount: the Legion daemon reads no recipient count
// (notify.HTTPPublisher reads only the holder), so a publish under a Legion daemon's own broker
// token (daemonCaller) is answered with neither recipients nor recipients_connected, and its count
// visits no record: the listener does no count for it. The controls, on the same followers, are
// counted and visit each follower: the same daemon session's token without the broker's Legion
// status (unmarkedDaemonAnswer), which daemonCaller does not name, and a session's own token.
func TestADaemonsPublishCarriesNoCount(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.daemon-uncounted"
	rig := newCountedBrokerRig(t, topic)
	const (
		daemonToken   = "access-token-of-the-counted-daemon"
		unmarkedToken = "access-token-of-the-daemon-session-without-legion-status"
		sessionToken  = "access-token-of-a-counted-session"
	)
	rig.broker.Says(daemonToken, daemonAnswer("EXAMPLE", "ada@example.com", rig.caller.JKT()))
	rig.broker.Says(unmarkedToken, unmarkedDaemonAnswer("EXAMPLE", "ada@example.com", rig.caller.JKT()))
	rig.broker.Says(sessionToken, sessionAnswer("ses_counted_publisher", "ada@example.com", rig.caller.JKT()))

	answer, visited := countedPublishOf(t, rig, rig.handler, daemonToken, topic)
	assertNoCounts(t, answer)
	if len(visited) != 0 {
		t.Fatalf("the daemon's publish on %s visited the records of %v, want no count made for it", topic, visited)
	}
	for _, control := range []struct{ name, token string }{
		{"the daemon's session without the Legion status", unmarkedToken},
		{"a session's own token", sessionToken},
	} {
		answer, visited := countedPublishOf(t, rig, rig.handler, control.token, topic)
		assertCounts(t, answer, countedFollowers, countedFollowers)
		if len(visited) != 2*countedFollowers {
			t.Fatalf("the publish under %s visited the records of %v, want the record and the row of each of the %d followers", control.name, visited, countedFollowers)
		}
	}
}

// TestASessionsPublishStillCarriesBothCounts: a publish that daemonCaller does not name keeps both
// counts. Under a session's own broker token, and under the shared bearer, which the Legion daemon
// still publishes under (its state events among them) and which no rule tells apart from the other
// callers whose answers a session may show, each follower is counted, and each is live.
func TestASessionsPublishStillCarriesBothCounts(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.session-counted"
	rig := newCountedBrokerRig(t, topic)
	const sessionToken = "access-token-of-a-session-still-counted"
	rig.broker.Says(sessionToken, sessionAnswer("ses_still_counted_publisher", "ada@example.com", rig.caller.JKT()))

	answer, _ := countedPublishOf(t, rig, rig.handler, sessionToken, topic)
	assertCounts(t, answer, countedFollowers, countedFollowers)
	answer, _ = countedPublishOf(t, rig, rig.daemon, "", topic)
	assertCounts(t, answer, countedFollowers, countedFollowers)
}
