package api

import (
	"context"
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

// The sessions of a direct post's tests: S, whose conversation the posts are of; T, a session
// outside it; a session the listener names as S's successor where a test names it so; and the
// role S holds.
const (
	directSession    = "s-alpha"
	outsideSession   = "s-beta"
	successorSession = "s-gamma"
	directRole       = "r-alpha"
)

// directPostRig is the server the tests of a direct post drive: newIntentRig's, whose listener
// stand-in knows S and T and names S the holder of directRole, with the outbox run beside it
// publishing to published, and a broker's stub that answers a token proving one session
// (sessionToken).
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

// newDirectPostRigOn is newDirectPostRig on a server built with options' other settings: the
// agent stream a Stop reaches, an agent publisher. The clock of the broker's answers stands: an
// answer holds for eight seconds at most, less than a search waits behind others on a busy machine.
func newDirectPostRigOn(t *testing.T, options testServerOptions) *directPostRig {
	t.Helper()
	modes := []string{"btw", "aside", "steer"}
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		directSession:    {title: "alpha", capabilities: modes},
		outsideSession:   {title: "beta", capabilities: modes},
		successorSession: {title: "gamma", capabilities: modes},
	}, map[string]string{directRole: directSession})
	broker := ciphertokentest.NewStubBroker(t)
	standing := clocktest.New(time.Now())
	options.brokerTokens = stubBrokerTokens(t, broker, func(verifier *ciphertoken.Options) { verifier.Now = standing.Now })
	rig := &directPostRig{
		intentRig: newIntentRig(t, "REL", listener, nil, options),
		broker:    broker, caller: newBrokerCaller(t), published: &recordingOutboxPublisher{}, tokens: map[string]bool{},
	}
	// The outbox beside the server, marked as the one that relays, so no wait starts another
	// (relayBesideOnce).
	for _, quiet := range quietServersOn(rig.database.Pool.Config().ConnConfig.Database) {
		if quiet.served == rig.served {
			quiet.relaying.Store(true)
			testcleanup.Add(t, func() { quiet.relaying.Store(false) })
		}
	}
	runRelayBesideThrough(t, rig.served, rig.published)
	return rig
}

// directText is a body no other post of the rig holds, so a read that answers it read the post and
// a refusal that holds it leaked it.
func directText(what string) string {
	return what + " " + uuid.NewString()
}

// post writes alice's direct post of body to session at version, in mode steer, waits until the
// relay has settled its attempt, and answers its id.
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

// ownerlessRolePost writes, as a base process writes it, a message of body to directRole with no
// issue whose attempt the listener kept for the role, and answers its id: the bridge carries it as
// a comment marked carried_role that no session owns.
func (rig *directPostRig) ownerlessRolePost(t *testing.T, body string) string {
	t.Helper()
	ctx := context.Background()
	var id string
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into messages (author, body, target) values ($1::jsonb, $2, $3) returning id::text`,
		`{"kind":"user","id":"alice"}`, body, "role:"+directRole).Scan(&id); err != nil {
		t.Fatalf("write a base message to role %s: %v", directRole, err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1, 1, 'steer', '', 'queued')`, id); err != nil {
		t.Fatalf("write the kept attempt of the base message %s: %v", id, err)
	}
	var carried, owner *string
	if err := rig.database.Pool.QueryRow(ctx, `select carried_role, direct_session_id from comments where id = $1`, id).Scan(&carried, &owner); err != nil {
		t.Fatalf("read the comment the bridge made of message %s: %v", id, err)
	}
	if carried == nil || *carried != "role:"+directRole || owner != nil {
		t.Fatalf("the bridge made message %s as carried_role %v owned by %v, want role:%s and no owner", id, carried, owner, directRole)
	}
	return id
}

// sessionToken is a token the broker's stub answers as one that proves session and holds no person
// scope: a read-only token where readOnly is set, and otherwise one scoped to one project.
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

// asSession is a request presenting token, which sessionToken minted.
func (rig *directPostRig) asSession(t *testing.T, token, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, rig.caller.presenting(t, method, path, token, body))
	return response
}

// requireDirectRefusal fails t unless response is status with code, holding none of text.
func requireDirectRefusal(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code, text string) {
	t.Helper()
	if response.Code != status || refusalCode(response.Body.Bytes()) != code {
		t.Errorf("%s: status=%d body=%s, want %d %s", what, response.Code, response.Body.String(), status, code)
	}
	if text != "" && strings.Contains(response.Body.String(), text) {
		t.Errorf("%s: the refusal holds the post's text %q: %s", what, text, response.Body.String())
	}
}
