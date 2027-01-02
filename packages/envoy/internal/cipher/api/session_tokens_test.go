package api_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/testwait"
)

const sessionTokensURL = "https://dispatch.example/api/v2/agents/example-agent/envoy-tokens"

// A token that POST /v1/session-tokens gave opens the hub and nothing else of the broker, like the token of
// TestATokenThatOnlyTheHubReadsOpensNothingElse. The broker that gave it stands on the same database.
func TestASessionTokenOpensNothingButTheHub(t *testing.T) {
	t.Parallel()
	ts, key := newTestServerWith(t, withoutRateLimits), newSigningKey(t)
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{"PRIV": {Visibility: "private", Listed: []string{heldAda}}},
		map[string]string{heldAda: projectaccess.MemberFull})
	access := projectaccess.New(dispatch.URL, dispatch.Account, nil)
	access.Keep(ts.deps.Enroll.Store, nil, nil)
	giving := ts.deps
	withProvider(t, func(c *oauth.Config) {
		c.AgentTokenSessions, c.Exchange.Projects, c.Exchange.Member = true, access, projectaccess.Members(access, nil)
		c.Paths = oauth.PathSettings{
			Hub: config.NATSAuthReader(),
			Tell: func(context.Context, sessionpath.TokenRequest) (sessionpath.Told, error) {
				return sessionpath.Told{Path: sessionpath.Native}, nil
			},
			ListDiffers: func(context.Context, string, sessionlist.List) ([]string, error) { return nil, nil },
		}
	})(&giving)
	mux := http.NewServeMux()
	api.Register(mux, giving)
	broker := httptest.NewServer(mux)
	t.Cleanup(broker.Close)
	asked := askForSessionToken(t, key)
	given := send(t, http.DefaultClient, request(t, http.MethodPost, broker.URL+"/v1/session-tokens", jsonBody(t, asked), map[string]string{"Authorization": "Bearer " + ts.uiToken}))
	if given.status != http.StatusOK {
		t.Fatalf("POST /v1/session-tokens = %d %s, want a token", given.status, given.body)
	}
	ts.requireOpensNothingButTheHub(t, decode[wire.SessionToken](t, given.body).AccessToken, asked.Session, key)
}

func askForSessionToken(t *testing.T, key *ecdsa.PrivateKey) wire.SessionTokenRequest {
	t.Helper()
	sum := sha256.Sum256([]byte("an-agent-token-of-dispatch"))
	hash := base64.RawURLEncoding.EncodeToString(sum[:])
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, (&jose.SignerOptions{EmbedJWK: true}).WithType("dpop+jwt"))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{"jti": uuid.NewString(), "htm": http.MethodPost, "htu": sessionTokensURL, "iat": time.Now().Unix(), "ath": hash})
	if err != nil {
		t.Fatal(err)
	}
	signed, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := signed.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return wire.SessionTokenRequest{
		Session: "example-agent", Person: heldAda, Projects: []string{"PRIV"}, AgentToken: uuid.NewString(), AgentTokenHash: hash,
		Proof: proof, ProofMethod: http.MethodPost, ProofURL: sessionTokensURL,
	}
}

// The route answers a token that the hub reads and Dispatch does not, and its own code for each reason to
// refuse. No refusal says who holds a name.
func TestTheSessionTokenRouteAnswersATokenOrItsReason(t *testing.T) {
	t.Parallel()
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		"PRIV": {Visibility: "private", Listed: []string{heldAda}}, "OTHER": {Visibility: "private", Listed: []string{servedBob}},
	}, map[string]string{heldAda: projectaccess.MemberFull, servedBob: projectaccess.MemberRestricted})
	clock := &gateClock{}
	access := projectaccess.New(dispatch.URL, &brokerAccount{bearer: dispatch.Token}, nil)
	access.UseClock(clock.now)
	path := sessionpath.Told{Path: sessionpath.Native}
	ts := newTestServerWith(t, func(d *api.Deps) {
		access.Keep(d.Enroll.Store, nil, nil)
		d.Hold = hold.New(hold.Config{Access: access, Now: clock.now})
		withProvider(t, func(c *oauth.Config) {
			c.AgentTokenSessions = true
			c.Exchange.Projects, c.Exchange.Hold, c.Exchange.Member = access, d.Hold, projectaccess.Members(access, nil)
			c.Paths = oauth.PathSettings{
				Hub:         config.NATSAuthReader(),
				Tell:        func(context.Context, sessionpath.TokenRequest) (sessionpath.Told, error) { return path, nil },
				ListDiffers: func(context.Context, string, sessionlist.List) ([]string, error) { return nil, nil },
			}
		})(d)
		d.MachineLogin.OAuth = d.OAuth
	})
	key := newSigningKey(t)
	asks := func(t *testing.T, body any) (int, []byte) {
		t.Helper()
		return ts.ui(t, http.MethodPost, "/v1/session-tokens", body)
	}

	asked := askForSessionToken(t, key)
	status, body := asks(t, asked)
	issued := decode[wire.SessionToken](t, body)
	if status != http.StatusOK || issued.TokenType != "DPoP" || issued.Path != "native" || issued.ExpiresIn <= 0 || len(issued.Authority) == 0 {
		t.Fatalf("POST /v1/session-tokens = %d %s, want a token", status, body)
	}
	read, err := ts.deps.OAuth.IntrospectAs(testwait.Context(t), issued.AccessToken, config.NATSAuthReader())
	if err != nil || !read.Active || read.Session != "example-agent" || read.Person != heldAda || read.Thumbprint != thumbprintOf(t, key) {
		t.Errorf("the hub reads the token as %+v, %v, want it live for its session, its person and its key", read, err)
	}
	if got := ts.introspectToken(t, issued.AccessToken); got.Active {
		t.Errorf("Dispatch reads the token as %+v, want it not live", got)
	}

	path.Problem = sessionpath.ProgramTooOld
	status, body = asks(t, askForSessionToken(t, key))
	if got := decode[wire.SessionToken](t, body); status != http.StatusOK || got.PathProblem != string(sessionpath.ProgramTooOld) {
		t.Errorf("where the path has a problem POST /v1/session-tokens = %d %s, want a token and the problem", status, body)
	}
	path.Problem = ""

	for _, row := range []struct {
		name   string
		change func(*wire.SessionTokenRequest)
		before func(t *testing.T)
		want   string
	}{
		{name: "the same proof again", change: func(r *wire.SessionTokenRequest) { *r = asked }, want: "400 SESSION_PROOF_INVALID"},
		{name: "no session", change: func(r *wire.SessionTokenRequest) { r.Session = "" }, want: "400 SESSION_TOKEN_INVALID"},
		{name: "an agent token that has ended", change: func(r *wire.SessionTokenRequest) {
			ended := time.Now().Add(-time.Minute)
			r.AgentTokenExpiresAt = &ended
		}, want: "403 AGENT_TOKEN_ENDED"},
		{name: "another person's project", change: func(r *wire.SessionTokenRequest) { r.Projects = []string{"OTHER"} }, want: "403 PROJECT_NOT_VISIBLE"},
		{name: "another key for the session", change: func(r *wire.SessionTokenRequest) { *r = askForSessionToken(t, newSigningKey(t)) }, want: "409 SESSION_TAKEN"},
		{name: "another person for the session", change: func(r *wire.SessionTokenRequest) { r.Person, r.Projects = servedBob, []string{"OTHER"} }, want: "409 SESSION_TAKEN"},
		{name: "a limited member with no list", change: func(r *wire.SessionTokenRequest) {
			*r = askForSessionToken(t, key)
			r.Person, r.Projects = servedBob, nil
			r.Session, r.ProofURL = "example-agent", sessionTokensURL
		}, before: func(t *testing.T) {
			if _, err := ts.Store.Pool.Exec(t.Context(), `delete from oauth_session_bindings`); err != nil {
				t.Fatal(err)
			}
		}, want: "400 PROJECTS_REQUIRED"},
		{name: "a session that the stack gives no native path", before: func(*testing.T) { path.Path = sessionpath.Legacy }, want: "409 NATIVE_PATH_REQUIRED"},
		{name: "a person whose credentials Dispatch holds", before: func(*testing.T) {
			dispatch.SetHeld(heldAda, true)
			clock.pastCache()
		}, want: "403 MEMBERSHIP_HELD"},
	} {
		request := askForSessionToken(t, key)
		if row.change != nil {
			row.change(&request)
		}
		if row.before != nil {
			row.before(t)
		}
		status, body := asks(t, request)
		if got := statusAndCode(status, body); got != row.want {
			t.Errorf("%s: %s (%s), want %s", row.name, got, body, row.want)
		}
	}
	if status, body := asks(t, map[string]string{"team": "a"}); statusAndCode(status, body) != "400 SESSION_TOKEN_INVALID" {
		t.Errorf("a body with an unknown field = %d %s, want 400 SESSION_TOKEN_INVALID", status, body)
	}
}
