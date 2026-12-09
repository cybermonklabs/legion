package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

// recordedSignIn is one sign-in an identity made: whose, and whether the request already held its
// Idempotency-Key (requestKeyClaimKey) when it ran, where a sign-in's own bookkeeping would commit
// beside the request's write and the key would mark nothing of it.
type recordedSignIn struct {
	person   string
	underKey bool
}

// signInRecordingIdentity is the package's header identity (headerIdentity) answering the
// verified-browser interface production's cookie and IAP identities answer
// (identity.PrincipalIdentity), which records each sign-in it makes. principals is each person's
// verified principal, and a person it does not name has none; Principal signs nobody in, as the
// interface says.
type signInRecordingIdentity struct {
	header     identity.HeaderIdentity
	principals map[string]auth.Principal
	mu         sync.Mutex
	signIns    []recordedSignIn
}

func (i *signInRecordingIdentity) Login(r *http.Request) (string, error) {
	_, underKey := r.Context().Value(requestKeyClaimKey{}).(requestKeyClaim)
	person, err := i.header.Login(r)
	i.mu.Lock()
	defer i.mu.Unlock()
	i.signIns = append(i.signIns, recordedSignIn{person: person, underKey: underKey})
	return person, err
}

func (i *signInRecordingIdentity) Principal(_ *http.Request, email string) (auth.Principal, bool, error) {
	principal, found := i.principals[email]
	return principal, found, nil
}

// taken is every sign-in made since the last call.
func (i *signInRecordingIdentity) taken() []recordedSignIn {
	i.mu.Lock()
	defer i.mu.Unlock()
	taken := i.signIns
	i.signIns = nil
	return taken
}

var _ identity.PrincipalIdentity = (*signInRecordingIdentity)(nil)

// A keyed disconnect signs its caller in once, before its Idempotency-Key is claimed, and reads the
// caller's principal under the key without signing anyone in again, so the key marks the
// disconnect alone. The principal is the one the request's own person holds: alice's disconnect
// ends her connection and leaves bob's standing, and so does a machine credential sent beside
// bob's person, which signs nobody in and ends nothing. Alice's repeat under her key is answered
// from the key, signed in once more before the key, and bob's unkeyed /api/v1 disconnect signs him
// in once and ends his own connection.
func TestGitHubAccountKeyedDisconnectSignsInBeforeItsKeyAndEndsOnlyItsOwnPrincipalsConnection(t *testing.T) {
	t.Parallel()
	const issuer = "https://issuer.example"
	people := &signInRecordingIdentity{principals: map[string]auth.Principal{
		"alice": {Issuer: issuer, Subject: "alice-subject"},
		"bob":   {Issuer: issuer, Subject: "bob-subject"},
	}}
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{identity: people})
	people.header = headerIdentity(database)
	// A connected row as the account routes read it: neither of them opens its token.
	for person, id := range map[string]int64{"alice": 10, "bob": 20} {
		seedExec(t, database, person+"'s connection", `insert into github_connections
			(issuer, subject, state, github_user_id, github_login, access_token) values ($1, $2, 'connected', $3, $4, 'gh1:never-opened')`,
			issuer, people.principals[person].Subject, id, person+"-gh")
	}
	const v1, v2 = "/api/v1/me/github-account", "/api/v2/me/github-account"
	account := func(what string, response *httptest.ResponseRecorder, state, generation string) {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s, want 200", what, response.Code, response.Body.String())
		}
		if got := decodeBody[gitHubAccountStatus](t, response); got.State != state || got.ConnectionGeneration != generation {
			t.Fatalf("%s: %s, want state %s at connection generation %s", what, response.Body.String(), state, generation)
		}
	}
	signedIn := func(what string, want ...recordedSignIn) {
		t.Helper()
		if got := people.taken(); !slices.Equal(got, want) {
			t.Fatalf("%s signed in %+v, want %+v: once a request, before its key is claimed", what, got, want)
		}
	}

	first := keyedRequest(t, handler, http.MethodDelete, v2, nil, "alice", "disconnect-1")
	account("alice's keyed disconnect", first, githubAccountUnlinked, "2")
	signedIn("alice's keyed disconnect", recordedSignIn{person: "alice"})

	machine := newDispatchRequest(t, http.MethodDelete, v2, nil, "bob")
	machine.Header.Set("Authorization", "Bearer agent-token")
	machine.Header.Set(contracts.IdempotencyKeyHeader, "disconnect-2")
	refused := httptest.NewRecorder()
	handler.ServeHTTP(refused, machine)
	if refused.Code != http.StatusForbidden || decodeBody[refusalAnswer](t, refused).Code != apicode.BrowserSignInRequired.Name() {
		t.Fatalf("a machine credential beside bob's person: %d %s, want 403 %s",
			refused.Code, refused.Body.String(), apicode.BrowserSignInRequired.Name())
	}
	signedIn("a machine credential beside bob's person")

	bobs := dispatchRequest(t, handler, http.MethodGet, v2, nil, "bob")
	account("bob's read after alice's disconnect and the machine credential", bobs, "connected", "1")
	if got := decodeBody[gitHubAccountStatus](t, bobs); got.GitHubUserID == nil || *got.GitHubUserID != "20" {
		t.Fatalf("bob's read after alice's disconnect and the machine credential: %s, want his own GitHub account 20", bobs.Body.String())
	}
	signedIn("bob's read", recordedSignIn{person: "bob"})

	repeat := keyedRequest(t, handler, http.MethodDelete, v2, nil, "alice", "disconnect-1")
	if repeat.Code != http.StatusOK || !replayed(repeat) || repeat.Body.String() != first.Body.String() {
		t.Fatalf("alice's repeat under her key: %d replayed=%t %s, want her first answer %s replayed",
			repeat.Code, replayed(repeat), repeat.Body.String(), first.Body.String())
	}
	signedIn("alice's repeat under her key", recordedSignIn{person: "alice"})

	account("bob's unkeyed /api/v1 disconnect", dispatchRequest(t, handler, http.MethodDelete, v1, nil, "bob"), githubAccountUnlinked, "2")
	signedIn("bob's unkeyed disconnect", recordedSignIn{person: "bob"})
}
