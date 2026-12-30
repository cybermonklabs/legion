//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type DirectPostRig struct {
	*IntentRig
	Broker    *ciphertokentest.StubBroker
	Caller    *BrokerCaller
	Published *apitest.RecordingOutboxPublisher

	mu     sync.Mutex
	tokens map[string]bool
}

func NewDirectPostRig(t *testing.T) *DirectPostRig {
	t.Helper()
	return NewDirectPostRigOn(t, TestServerOptions{})
}

func NewDirectPostRigOn(t *testing.T, options TestServerOptions) *DirectPostRig {
	t.Helper()
	modes := []string{"btw", "aside", "steer"}
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		apitest.DirectSession:    {Title: "alpha", Capabilities: modes},
		apitest.StrangerSession:  {Title: "beta", Capabilities: modes},
		apitest.SuccessorSession: {Title: "gamma", Capabilities: modes},
	}, map[string]string{apitest.DirectRole: apitest.DirectSession})
	broker := ciphertokentest.NewStubBroker(t)
	standing := clocktest.New(time.Now())
	options.BrokerTokens = apitest.StubBrokerTokens(t, broker, func(verifier *ciphertoken.Options) { verifier.Now = standing.Now })
	rig := &DirectPostRig{
		IntentRig: NewIntentRig(t, "REL", listener, nil, options),
		Broker:    broker, Caller: NewBrokerCaller(t), Published: &apitest.RecordingOutboxPublisher{}, tokens: map[string]bool{},
	}
	for _, quiet := range QuietServersOn(rig.Database.Pool.Config().ConnConfig.Database) {
		if quiet.served == rig.Served {
			quiet.Relaying.Store(true)
			testcleanup.Add(t, func() { quiet.Relaying.Store(false) })
		}
	}
	runRelayBesideThrough(t, rig.Served, rig.Published)
	return rig
}

func (rig *DirectPostRig) Post(t *testing.T, version, session, body string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/"+version+"/agents/"+session+"/comments",
		map[string]any{"body": body, "delivery": "steer"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("alice's direct post to %s at %s: status=%d body=%s, want 201", session, version, response.Code, response.Body.String())
	}
	id := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, response).ID
	AwaitIntentsSettled(t, rig.Database, id)
	return id
}

func (rig *DirectPostRig) SessionToken(session string, readOnly bool) string {
	token := "named-" + session
	answer := apitest.LiveNamedToken(rig.Caller.Jkt)
	if readOnly {
		token, answer = "read-only-"+session, apitest.ReadOnlyToken(rig.Caller.Jkt)
	}
	answer.Session = session
	rig.mu.Lock()
	defer rig.mu.Unlock()
	if !rig.tokens[token] {
		rig.Broker.Says(token, answer)
		rig.tokens[token] = true
	}
	return token
}

func (rig *DirectPostRig) AsSession(t *testing.T, token, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	rig.Handler.ServeHTTP(response, rig.Caller.Presenting(t, method, path, token, body))
	return response
}
