package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// privClaimsSession is the daemon state of PRIV whose settings name the token priv, and whose
// issue PRIV-1 has a reviewer whose claim names session as its session, as Dispatch reads it
// through the intake's own whole read (fakeLegionDaemon).
func privClaimsSession(session string) string {
	return legionStateReporting(privateTestProject, "priv",
		`"PRIV-1":{"key":"PRIV-1","phase":"reviewing","workers":{"reviewer":{"claim":{"state":"queued","session":"`+session+`"}}}}`)
}

// A session is the agent of each project whose Legion daemon's claim names it, whatever the
// listener's record of the session says: a stopped session's record names no roles. So a
// restricted member's message to a stopped session that PRIV's daemon reported as the session of
// PRIV-1's reviewer claim fails with the text of a session the listener holds no record of, names
// no session, and nothing is sent or stored for it. The controls, in the same run: bob's message
// to that session is stored for it, and carol's message to a stopped session no claim names is
// stored too.
func TestARestrictedMembersMessageToAStoppedAgentOfAPrivateProjectReachesNothing(t *testing.T) {
	t.Parallel()
	capabilities := []string{"aside", "btw", "steer"}
	listener := newQueueingListener(t, map[string]fakeSession{
		"priv-stopped-session":  {title: "reviewer of PRIV-1", capabilities: capabilities, stopped: true},
		"other-stopped-session": {title: "a stopped session", capabilities: capabilities, stopped: true},
	})
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.url})
	seedRestrictedCarol(t, handler, database, deps)
	newFakeLegionDaemon(t, handler, privateTestProject).read(t, database, privClaimsSession("priv-stopped-session"))
	message := func(writer, session string) model.MessageDelivery {
		t.Helper()
		sent := createIssueMessage(t, handler, "TEST-1", map[string]any{
			"body": "Read this.", "target": "session:" + session, "delivery": "aside",
		}, writer)
		if len(sent.Deliveries) != 1 {
			t.Fatalf("%s's message to session:%s has attempts %#v, want one", writer, session, sent.Deliveries)
		}
		return sent.Deliveries[0]
	}
	sends := func() int {
		listener.mu.Lock()
		defer listener.mu.Unlock()
		return len(listener.sends)
	}

	if bobs := message("bob", "priv-stopped-session"); bobs.State == model.DeliveryStateFailed || sends() != 1 {
		t.Fatalf("bob's message to the stopped session:priv-stopped-session is %s (error %q) with %d sends, want it stored for the session",
			bobs.State, deref(bobs.Error), sends())
	}
	if other := message(restrictedCarol, "other-stopped-session"); other.State == model.DeliveryStateFailed || sends() != 2 {
		t.Fatalf("carol's message to the stopped session:other-stopped-session is %s (error %q) with %d sends, want it stored for the session",
			other.State, deref(other.Error), sends())
	}
	refused := contracts.NoLiveSession + " priv-stopped-session"
	carols := message(restrictedCarol, "priv-stopped-session")
	if carols.State != model.DeliveryStateFailed || carols.SessionID != "" || deref(carols.Error) != refused || carols.EnvelopeID != nil {
		t.Fatalf("carol's message to session:priv-stopped-session is %s (session %q, error %q, envelope %q), want it failed %q with no session",
			carols.State, carols.SessionID, deref(carols.Error), deref(carols.EnvelopeID), refused)
	}
	if got := sends(); got != 2 {
		t.Fatalf("the listener took %d sends, want bob's and carol's two to sessions she may reach", got)
	}
}

// An issue's subscriber list leaves out a stopped agent of a project the caller does not see: the
// listener's registry lists no stopped session, so nothing but PRIV's daemon's claim, which names
// priv-stopped-session as the session of PRIV-1's reviewer, tells it is PRIV's agent. Both
// priv-stopped-session and other-stopped-session, which no claim names, follow TEST-1. Bob's read,
// the control, lists both; carol, restricted and listed on TEST alone, reads other-stopped-session
// alone, so the claim is what leaves the first out.
func TestARestrictedMembersSubscriberListLeavesOutAStoppedAgentOfAPrivateProject(t *testing.T) {
	t.Parallel()
	setup := newQueueingListener(t, nil)
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: setup.url})
	seedRestrictedCarol(t, handler, database, deps)
	newFakeLegionDaemon(t, handler, privateTestProject).read(t, database, privClaimsSession("priv-stopped-session"))
	topics := []string{"notifications.dispatch.issue.TEST-1.>"}
	url, _ := newFakeListener(t, map[string][]string{"priv-stopped-session": topics, "other-stopped-session": topics}, []map[string]any{})
	handler = newSubscribersHandler(t, database, url)
	subscribers := func(reader string) []string {
		t.Helper()
		read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/TEST-1/subscribers", nil, reader)
		if read.Code != http.StatusOK {
			t.Fatalf("%s reads TEST-1's subscribers: status=%d body=%s", reader, read.Code, read.Body.String())
		}
		var ids []string
		for _, row := range decodeBody[[]subscriber](t, read) {
			ids = append(ids, row.SessionID)
		}
		slices.Sort(ids)
		return ids
	}
	if got, want := subscribers("bob"), []string{"other-stopped-session", "priv-stopped-session"}; !slices.Equal(got, want) {
		t.Fatalf("bob reads TEST-1's subscribers as %v, want %v", got, want)
	}
	if got := subscribers(restrictedCarol); !slices.Equal(got, []string{"other-stopped-session"}) {
		t.Fatalf("carol reads TEST-1's subscribers as %v, want other-stopped-session alone", got)
	}
}
