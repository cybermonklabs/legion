//go:build testhooks

package api

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The same holds for a human watching an agent's live conversation: the socket that carries the
// agent view resolves its person on each heartbeat and closes with 1008 at the first of those
// after their session has ended, read off the server's clock and the lookups as the event feed's
// is, so the view stops relaying. The view re-arms the session on the same clock,
// agentStreamWatchInterval from its start, past the heartbeats the row moves through.
func TestAgentStreamClosesOnceItsViewerNoLongerResolves(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
	person := &endableIdentity{}
	logins := &countedLogins{Identity: person}
	source := agentstream.NewMemory()
	source.SetResponder(plannerSessionID, true)
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	deps, err := NewDeps(DepsInput{
		Store: database, Identity: logins, AgentTokens: sharedAgentTokens(t, "agent-token"), Docs: documents, Events: broker,
		AgentStream: source, StreamHeartbeat: lookupHeartbeat, Clock: fake,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	server := serveLiveSockets(t, deps)

	client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev", nil).read()
	client.subscribeAgent(t, "agent", plannerSessionID)
	if data := client.agentFrame(t, "agent", "responder"); data != `{"v":1,"responding":true}` {
		t.Fatalf("the agent view's first frame has data %s, want the session responding", data)
	}
	next := resolvedThrough(t, fake, opened.Add(lookupHeartbeat), 1, lookupHeartbeat, logins)

	person.ended.Store(true)
	closesAtTheNextLookup(t, fake, next, logins, "the agent view's socket", client.ended, func() string { return fmt.Sprint(client.err) }, func() {
		if closed := client.closeError(t); closed.Code != gws.ClosePolicyViolation {
			t.Fatalf("the agent view's socket closed with %d %q once its viewer stopped resolving, want 1008", closed.Code, closed.Text)
		}
	})
	waitUntil(t, "the closed socket's view leaves the session's frames", func() bool { return source.Viewers(plannerSessionID) == 0 })
}
