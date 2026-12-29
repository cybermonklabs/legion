//go:build testhooks

package api

import (
	"context"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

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
		AgentStream: source, CredentialCheck: lookupCheck, Clock: fake,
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
	next := resolvedThrough(t, fake, opened.Add(lookupCheck), 1, lookupCheck, logins)

	person.ended.Store(true)
	closesAtTheNextLookup(t, fake, next, logins, "the agent view's socket", liveSocketOpen(client), func() {
		if closed := client.closeError(t); closed.Code != gws.ClosePolicyViolation {
			t.Fatalf("the agent view's socket closed with %d %q once its viewer stopped resolving, want 1008", closed.Code, closed.Text)
		}
	})
	waitUntil(t, "the closed socket's view leaves the session's frames", func() bool { return source.Viewers(plannerSessionID) == 0 })
}
