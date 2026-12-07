//go:build natslive

package main

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestEdgeSessionBoundSocketsAreTheRegisteringTokens holds the binding (task a-shared, "The
// binding") at the edge's relay socket, the rows of TestEdgeSessionBoundSurvivesEveryWrite that
// need the edge's own socket, on one deployment (edgeAgentStack): a shared listener and an edge,
// each started from its settings. A socket's open forwards the session's edge check, which the
// shared listener answers 403 session_not_bound for a session another token or an in-house
// credential registered, and 200 for an id with no record; the socket's recheck forwards it again,
// so a socket opened on an id another token then registers closes 4403 session_not_bound at its
// next check, having received none of that session's frames, which go out on the registering
// token's relay subject alone. Each refused socket's own control is the session's own socket, or
// its in-house subscriber, which keeps receiving.
func TestEdgeSessionBoundSocketsAreTheRegisteringTokens(t *testing.T) {
	t.Parallel()
	project := randomProjectKey(t)
	stack := startEdgeAgentStack(t, edgeAgentStackOptions{})
	edge := stack.edges[edgeAgentMachineA]

	// requireNotBound fails the row unless the upgrade of session's socket with credential was
	// refused 403 session_not_bound, as the shared listener refused its edge check.
	requireNotBound := func(t *testing.T, client *edgeAgentClient, credential edgeAgentCredential, session, what string) {
		t.Helper()
		socket, response, err := client.dial(t, edge.port, bearer(credential.token), session)
		if err == nil {
			socket.close()
			t.Fatalf("%s: the edge opened token %s's socket on session %s", what, credential.id, session)
		}
		if response == nil {
			t.Fatalf("%s: the upgrade of token %s's socket on session %s got no answer: %v", what, credential.id, session, err)
		}
		requireEdgeRefusalReason(t, response.StatusCode, strings.TrimPrefix(describeUpgrade(response), response.Status+" "), http.StatusForbidden,
			listenerwire.EdgeReasonSessionNotBound, what)
	}

	t.Run("a second token's socket on a bound session is refused at its open, and the session keeps receiving", func(t *testing.T) {
		t.Parallel()
		const session, issue = "ses_bound_socket_second", "-11"
		owner := newEdgeAgentCredential(t, "ada", "tok-bound-socket-owner", project)
		other := newEdgeAgentCredential(t, "ada", "tok-bound-socket-other", project)
		stack.dispatch.live(t, owner)
		stack.dispatch.live(t, other)
		client := newEdgeAgentClient()
		own := client.open(t, edge.port, owner, session)
		client.mustRegister(t, edge.port, owner, session, issueTopic(project, project+issue))
		requireNotBound(t, newEdgeAgentClient(), other, session, "token "+other.id+"'s socket on session "+session+", which token "+owner.id+" registered")
		item, _ := stack.hub.storeIssueEvent(t, project, project+issue)
		own.awaitDelivered(t, "a comment to session "+session+"'s own socket after another token's socket was refused", item.EventID)
	})

	t.Run("a socket on an in-house session's id is refused at its open, and the session keeps receiving", func(t *testing.T) {
		t.Parallel()
		const session, issue = "ses_bound_socket_in_house", "-12"
		outside := newEdgeAgentCredential(t, "ada", "tok-bound-socket-in-house", project)
		stack.dispatch.live(t, outside)
		// The in-house session reads its relay subject on a NATS connection of its own (the hub's
		// admin here), and answers each frame done, as the plugin does.
		frames, err := stack.hub.admin.SubscribeSync(bus.DeliverSubject(session))
		if err != nil {
			t.Fatalf("subscribe the in-house session's relay subject: %v", err)
		}
		t.Cleanup(func() { _ = frames.Unsubscribe() })
		if err := stack.hub.admin.Flush(); err != nil {
			t.Fatalf("flush the in-house session's subscription: %v", err)
		}
		registered := newEdgeAgentClient()
		if status, _, body := registered.call(t, stack.shared.port, http.MethodPost, "/v1/interests/subscribe",
			consumerRegistration(session, "epoch-"+session, issueTopic(project, project+issue)), bearer(listenerTestToken)); status != http.StatusOK {
			t.Fatalf("the in-house registration of %s on the shared listener was answered %d %s", session, status, body)
		}
		requireNotBound(t, newEdgeAgentClient(), outside, session, "token "+outside.id+"'s socket on the in-house session "+session)
		item, _ := stack.hub.storeIssueEvent(t, project, project+issue)
		testwait.Until(t, "the comment to the in-house session "+session+" after the outside socket was refused", func() (string, bool) {
			msg, err := frames.NextMsg(100 * time.Millisecond)
			if err != nil {
				return "no frame yet", false
			}
			if msg.Reply != "" {
				_ = stack.hub.admin.Publish(msg.Reply, []byte(relayReplyDone))
			}
			return string(msg.Data), strings.Contains(string(msg.Data), item.EventID)
		})
	})

	t.Run("a new session's first socket opens before any record, and the registration binds it", func(t *testing.T) {
		t.Parallel()
		const session, issue = "ses_bound_socket_first", "-13"
		credential := newEdgeAgentCredential(t, "ada", "tok-bound-socket-first", project)
		stack.dispatch.live(t, credential)
		client := newEdgeAgentClient()
		socket := client.open(t, edge.port, credential, session)
		client.mustRegister(t, edge.port, credential, session, issueTopic(project, project+issue))
		item, _ := stack.hub.storeIssueEvent(t, project, project+issue)
		socket.awaitDelivered(t, "a comment to session "+session+"'s socket, opened before its registration", item.EventID)
	})

	t.Run("a socket on an id another token then registers receives none of its frames and closes 4403 at its next check", func(t *testing.T) {
		t.Parallel()
		const session, issue = "ses_bound_socket_raced", "-14"
		registering := newEdgeAgentCredential(t, "ada", "tok-bound-socket-registering", project)
		early := newEdgeAgentCredential(t, "bea", "tok-bound-socket-early", project)
		stack.dispatch.live(t, registering)
		stack.dispatch.live(t, early)
		earlyClient, client := newEdgeAgentClient(), newEdgeAgentClient()
		stranger := earlyClient.open(t, edge.port, early, session)
		own := client.open(t, edge.port, registering, session)
		client.mustRegister(t, edge.port, registering, session, issueTopic(project, project+issue))
		item, _ := stack.hub.storeIssueEvent(t, project, project+issue)
		own.awaitDelivered(t, "a comment to session "+session+"'s socket of the registering token "+registering.id, item.EventID)
		// The socket's next check comes within relaySocketCheckDefault of its open, and takes at
		// most relaySocketCheckWait; five seconds more are the hops on the loopback.
		code, text, _ := stranger.awaitClose(t, relaySocketCheckDefault+relaySocketCheckWait+5*time.Second, "token "+early.id+"'s socket on session "+session+", which token "+registering.id+" registered")
		if code != relaySocketCloseRefused || text != relaySocketReasonNotBound {
			t.Errorf("token %s's socket on session %s closed %d %q, want %d %q at its next check", early.id, session, code, text, relaySocketCloseRefused, relaySocketReasonNotBound)
		}
		if n := stranger.count(item.EventID); n > 0 {
			t.Errorf("token %s's socket on session %s, which token %s registered, received its comment %d times", early.id, session, registering.id, n)
		}
	})
}
