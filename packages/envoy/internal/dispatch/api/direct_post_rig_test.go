package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	directSession    = "s-alpha"
	strangerSession  = "s-beta"
	successorSession = "s-gamma"
	directRole       = "r-alpha"
)

type directPostRig struct {
	*intentRig
	broker    *ciphertokentest.StubBroker
	caller    *brokerCaller
	published *recordingOutboxPublisher

	mu     sync.Mutex
	tokens map[string]bool
}

func newDirectPostRig(t *testing.T) *directPostRig {
	t.Helper()
	return newDirectPostRigOn(t, testServerOptions{})
}

func newDirectPostRigOn(t *testing.T, options testServerOptions) *directPostRig {
	t.Helper()
	modes := []string{"btw", "aside", "steer"}
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		directSession:    {title: "alpha", capabilities: modes},
		strangerSession:  {title: "beta", capabilities: modes},
		successorSession: {title: "gamma", capabilities: modes},
	}, map[string]string{directRole: directSession})
	broker := ciphertokentest.NewStubBroker(t)
	standing := clocktest.New(time.Now())
	options.brokerTokens = stubBrokerTokens(t, broker, func(verifier *ciphertoken.Options) { verifier.Now = standing.Now })
	rig := &directPostRig{
		intentRig: newIntentRig(t, "REL", listener, nil, options),
		broker:    broker, caller: newBrokerCaller(t), published: &recordingOutboxPublisher{}, tokens: map[string]bool{},
	}
	for _, quiet := range quietServersOn(rig.database.Pool.Config().ConnConfig.Database) {
		if quiet.served == rig.served {
			quiet.relaying.Store(true)
			testcleanup.Add(t, func() { quiet.relaying.Store(false) })
		}
	}
	runRelayBesideThrough(t, rig.served, rig.published)
	return rig
}

func directText(what string) string {
	return what + " " + uuid.NewString()
}

func (rig *directPostRig) post(t *testing.T, version, session, body string) string {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/agents/"+session+"/comments",
		map[string]any{"body": body, "delivery": "steer"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("alice's direct post to %s at %s: status=%d body=%s, want 201", session, version, response.Code, response.Body.String())
	}
	id := decodeBody[struct {
		ID string `json:"id"`
	}](t, response).ID
	awaitIntentsSettled(t, rig.database, id)
	return id
}

func (rig *directPostRig) sessionToken(session string, readOnly bool) string {
	token := "named-" + session
	answer := liveNamedToken(rig.caller.jkt)
	if readOnly {
		token, answer = "read-only-"+session, readOnlyToken(rig.caller.jkt)
	}
	answer.Session = session
	rig.mu.Lock()
	defer rig.mu.Unlock()
	if !rig.tokens[token] {
		rig.broker.Says(token, answer)
		rig.tokens[token] = true
	}
	return token
}

func (rig *directPostRig) asSession(t *testing.T, token, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, rig.caller.presenting(t, method, path, token, body))
	return response
}

func requireDirectRefusal(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code, text string) {
	t.Helper()
	if response.Code != status || refusalCode(response.Body.Bytes()) != code {
		t.Errorf("%s: status=%d body=%s, want %d %s", what, response.Code, response.Body.String(), status, code)
	}
	if text != "" && strings.Contains(response.Body.String(), text) {
		t.Errorf("%s: the refusal holds the post's text %q: %s", what, text, response.Body.String())
	}
}
