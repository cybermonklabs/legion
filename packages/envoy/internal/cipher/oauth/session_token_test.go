package oauth_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	outsideSession = "example-outside-session"
	outsideToken   = "an-agent-token-of-dispatch"
	otherAgents    = "example-other-session"
)

// outsideAgent is a broker that Dispatch asks for the tokens of ada's agent tokens, on a stack that
// offers the native path to no session yet.
type outsideAgent struct {
	*exchangeFixture
	dispatch   *holdDispatch
	paths      *tablePaths
	agentToken string
}

func newOutsideAgent(t *testing.T) *outsideAgent {
	t.Helper()
	d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: privateFor(person), otherProject: privateFor(otherPerson)}, person, otherPerson)
	paths := &tablePaths{rules: sessionpath.Rules{Offer: sessionpath.Offered}}
	f := newExchangeFixture(t, func(c *oauth.Config) {
		d.configure(c)
		paths.configure(c)
		c.AccessLifetime = 2 * time.Hour
	})
	paths.store = sessionpath.Store{Pool: f.pool, Schema: f.idOf(t, `select current_schema()`)}
	d.keepsIn(f.fixture)
	return &outsideAgent{exchangeFixture: f, dispatch: d, paths: paths, agentToken: uuid.NewString()}
}

func hashOf(token string) string {
	sum := sha256.Sum256([]byte(token))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func urlOfSession(session string) string {
	return "https://dispatch.example/api/v2/agents/" + session + "/envoy-tokens"
}

func proofWith(t *testing.T, key *ecdsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, (&jose.SignerOptions{EmbedJWK: true}).WithType("dpop+jwt"))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	compact, err := signed.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return compact
}

func proofClaims(session string) map[string]any {
	return map[string]any{"jti": uuid.NewString(), "htm": "POST", "htu": urlOfSession(session), "iat": time.Now().Unix(), "ath": hashOf(outsideToken)}
}

func (a *outsideAgent) asks(t *testing.T, key *ecdsa.PrivateKey, session string) wire.SessionTokenRequest {
	t.Helper()
	return wire.SessionTokenRequest{
		Session: session, Person: person, Projects: []string{project}, AgentToken: a.agentToken, AgentTokenHash: hashOf(outsideToken),
		Proof: proofWith(t, key, proofClaims(session)), ProofMethod: "POST", ProofURL: urlOfSession(session),
	}
}

func (a *outsideAgent) given(t *testing.T, asked wire.SessionTokenRequest) wire.SessionToken {
	t.Helper()
	issued, err := a.provider.IssueSessionToken(t.Context(), asked)
	if err != nil {
		t.Fatalf("IssueSessionToken(%s): %v", asked.Session, err)
	}
	return issued
}

func (a *outsideAgent) atTheHub(t *testing.T, token string) oauthwire.Introspection {
	t.Helper()
	read, err := a.provider.IntrospectAs(testwait.Context(t), token, theHub)
	if err != nil {
		t.Fatalf("the hub reads the token: %v", err)
	}
	return read
}

// The token of an agent token's session is one that the hub reads as the session of the person with the
// agent token's projects, on the native path and bound to the key of the session's proof. Every other
// reader hears that it is not live. It lives for an hour at most, and no longer than the agent token.
func TestAnAgentTokensSessionGetsATokenOfTheHubAlone(t *testing.T) {
	t.Parallel()
	a, key := newOutsideAgent(t), newKey(t)
	issued := a.given(t, a.asks(t, key, outsideSession))
	read := a.atTheHub(t, issued.AccessToken)
	if !read.Active || read.Session != outsideSession || read.Person != person || read.ProjectScope != oauthwire.ProjectScopePerson ||
		!slices.Equal(read.Projects, []string{project}) || read.Thumbprint != thumbprint(t, key) || read.Path.Path != "native" {
		t.Errorf("the hub reads the token as %+v, want %s of %s in %s on the native path, bound to the session's key", read, outsideSession, person, project)
	}
	const rights = `{"scope":"person","read_only":false,"approve_only":false,"projects":["ACME"],"binding_generation":0,"on_behalf_of":"person:ada@example.com","member":"full"}`
	if issued.TokenType != "DPoP" || issued.Path != "native" || issued.PathProblem != "" || string(issued.Authority) != rights {
		t.Errorf("the answer is %+v with the rights %s, want the native path and the rights %s", issued, issued.Authority, rights)
	}
	if issued.ExpiresIn <= 0 || issued.ExpiresIn > 3600 {
		t.Errorf("the token is good for %d seconds, want at most an hour", issued.ExpiresIn)
	}
	if other := a.introspectedAs(t, issued.AccessToken); other.Active {
		t.Errorf("another reader reads the token as %+v, want it not live", other)
	}

	asked := a.asks(t, key, outsideSession)
	soon := time.Now().Add(10 * time.Minute)
	asked.AgentTokenExpiresAt = &soon
	if again := a.given(t, asked); again.ExpiresIn > 600 {
		t.Errorf("for an agent token that ends in ten minutes the token is good for %d seconds", again.ExpiresIn)
	}
}

func TestALimitedMembersSessionCarriesThatWord(t *testing.T) {
	t.Parallel()
	a := newOutsideAgent(t)
	a.dispatch.standIn.SetMemberKind(person, projectaccess.MemberRestricted)
	issued := a.given(t, a.asks(t, newKey(t), outsideSession))
	if !strings.Contains(string(issued.Authority), `"projects":["ACME"]`) || !strings.Contains(string(issued.Authority), `"member":"limited"`) {
		t.Errorf("the token's rights are %s, want the word limited and the one project", issued.Authority)
	}
}

// What the broker refuses, it refuses with nothing stored: no token, and no claim of the session's name.
func TestASessionTokenIsRefusedWithNothingStored(t *testing.T) {
	t.Parallel()
	proving := func(change func(claims map[string]any)) func(*testing.T, *outsideAgent, *wire.SessionTokenRequest) {
		return func(t *testing.T, _ *outsideAgent, asked *wire.SessionTokenRequest) {
			claims := proofClaims(asked.Session)
			change(claims)
			asked.Proof = proofWith(t, newKey(t), claims)
		}
	}
	asking := func(change func(*wire.SessionTokenRequest)) func(*testing.T, *outsideAgent, *wire.SessionTokenRequest) {
		return func(_ *testing.T, _ *outsideAgent, asked *wire.SessionTokenRequest) { change(asked) }
	}
	naming := func(t *testing.T, a *outsideAgent, asked *wire.SessionTokenRequest, session string) {
		t.Helper()
		*asked = a.asks(t, newKey(t), session)
	}
	for name, row := range map[string]struct {
		prepare func(*testing.T, *outsideAgent, *wire.SessionTokenRequest)
		want    error
	}{
		"no session":       {asking(func(r *wire.SessionTokenRequest) { r.Session = "" }), oauth.ErrSessionTokenInvalid},
		"a daemon's name":  {asking(func(r *wire.SessionTokenRequest) { r.Session = daemonSession }), oauth.ErrSessionTokenInvalid},
		"no name of a hub": {asking(func(r *wire.SessionTokenRequest) { r.Session = "example.box" }), oauth.ErrSessionTokenInvalid},
		"no person":        {asking(func(r *wire.SessionTokenRequest) { r.Person = " " }), oauth.ErrSessionTokenInvalid},
		"no agent token":   {asking(func(r *wire.SessionTokenRequest) { r.AgentToken = "one" }), oauth.ErrSessionTokenInvalid},
		"a project twice":  {asking(func(r *wire.SessionTokenRequest) { r.Projects = []string{project, project} }), oauth.ErrSessionTokenInvalid},
		"an agent token that has ended": {asking(func(r *wire.SessionTokenRequest) {
			ended := time.Now().Add(-time.Second)
			r.AgentTokenExpiresAt = &ended
		}), oauth.ErrAgentTokenOver},
		"no proof":                            {asking(func(r *wire.SessionTokenRequest) { r.Proof = "" }), oauth.ErrSessionProof},
		"a proof of another method":           {proving(func(claims map[string]any) { claims["htm"] = "GET" }), oauth.ErrSessionProof},
		"a proof of another address":          {proving(func(claims map[string]any) { claims["htu"] = urlOfSession(otherAgents) }), oauth.ErrSessionProof},
		"a proof with another token":          {proving(func(claims map[string]any) { claims["ath"] = hashOf("another") }), oauth.ErrSessionProof},
		"a proof with no token":               {proving(func(claims map[string]any) { delete(claims, "ath") }), oauth.ErrSessionProof},
		"a proof from an hour ago":            {proving(func(claims map[string]any) { claims["iat"] = time.Now().Add(-time.Hour).Unix() }), oauth.ErrSessionProof},
		"a proof with an id that none stores": {proving(func(claims map[string]any) { claims["jti"] = "a\x00b" }), oauth.ErrSessionProof},
		"no token, and a proof with none": {func(t *testing.T, a *outsideAgent, asked *wire.SessionTokenRequest) {
			proving(func(claims map[string]any) { delete(claims, "ath") })(t, a, asked)
			asked.AgentTokenHash = ""
		}, oauth.ErrSessionProof},
		"a proof that was used before": {func(t *testing.T, a *outsideAgent, asked *wire.SessionTokenRequest) {
			if _, err := a.provider.IssueSessionToken(t.Context(), wire.SessionTokenRequest{
				Session: asked.Session, Person: otherPerson, Projects: []string{project}, AgentToken: asked.AgentToken, AgentTokenHash: asked.AgentTokenHash,
				Proof: asked.Proof, ProofMethod: asked.ProofMethod, ProofURL: asked.ProofURL,
			}); err == nil {
				t.Fatal("a project that its person does not see got a token")
			}
		}, oauth.ErrSessionProof},
		"a proof of another session's request": {func(t *testing.T, a *outsideAgent, asked *wire.SessionTokenRequest) {
			of := a.asks(t, newKey(t), otherAgents)
			asked.Proof, asked.ProofURL = of.Proof, of.ProofURL
		}, oauth.ErrSessionProof},
		"a name that the configuration fixes": {func(t *testing.T, a *outsideAgent, asked *wire.SessionTokenRequest) {
			naming(t, a, asked, deploySession)
		}, oauth.ErrSessionTaken},
		"a pod's name": {func(t *testing.T, a *outsideAgent, asked *wire.SessionTokenRequest) {
			a.registers(t, account, "pod-uid-1", asked.Session)
		}, oauth.ErrSessionTaken},
		"a pane's name": {func(t *testing.T, a *outsideAgent, asked *wire.SessionTokenRequest) {
			a.holds(t, `insert into pane_session_registrars (session_name, machine) values ($1, 'example-machine')`, asked.Session)
		}, oauth.ErrSessionTaken},
		"a name that another person enrolled": {func(t *testing.T, a *outsideAgent, asked *wire.SessionTokenRequest) {
			a.enrolled(t, asked.Session, otherPerson)
		}, oauth.ErrSessionTaken},
		"a name that another person holds": {func(t *testing.T, a *outsideAgent, asked *wire.SessionTokenRequest) {
			a.holds(t, `insert into oauth_session_bindings (session, principal, expires_at) values ($1, 'person:`+otherPerson+`', now() + interval '1 hour')`, asked.Session)
		}, oauth.ErrSessionTaken},
		"a project that the person does not see": {asking(func(r *wire.SessionTokenRequest) { r.Projects = []string{otherProject} }), projectaccess.ErrNotVisible},
		"a limited member with no list": {func(_ *testing.T, a *outsideAgent, asked *wire.SessionTokenRequest) {
			a.dispatch.standIn.SetMemberKind(person, projectaccess.MemberRestricted)
			asked.Projects = nil
		}, projectaccess.ErrListRequired},
		"Dispatch's refusal": {func(_ *testing.T, a *outsideAgent, _ *wire.SessionTokenRequest) { a.dispatch.refuseAccount() }, oauth.ErrAccessUnread},
		"a stack that offers no native path": {func(_ *testing.T, a *outsideAgent, _ *wire.SessionTokenRequest) {
			a.paths.rules = sessionpath.Rules{}
		}, oauth.ErrNoNativePath},
		"a session on the legacy path": {func(t *testing.T, a *outsideAgent, asked *wire.SessionTokenRequest) {
			a.paths.connects(t, asked.Session, sessionpath.Legacy)
		}, oauth.ErrNoNativePath},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := newOutsideAgent(t)
			asked := a.asks(t, newKey(t), outsideSession)
			row.prepare(t, a, &asked)
			const holders = `select count(*)::text from oauth_session_bindings where session = $1 and principal = $2`
			if issued, err := a.provider.IssueSessionToken(t.Context(), asked); !errors.Is(err, row.want) || issued.AccessToken != "" {
				t.Errorf("IssueSessionToken = %+v, %v, want the refusal %q", issued, err, row.want)
			}
			if tokens := a.idOf(t, `select count(*)::text from oauth_access_tokens`); tokens != "0" {
				t.Errorf("the broker holds %s tokens, want none", tokens)
			}
			if held := a.idOf(t, holders, asked.Session, "person:"+person); held != "0" {
				t.Errorf("the name %q belongs to the person after the refusal", asked.Session)
			}
		})
	}
}

func (a *outsideAgent) holds(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := a.pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatal(err)
	}
}

func (a *outsideAgent) enrolled(t *testing.T, session, by string) {
	t.Helper()
	launcher := uuid.NewString()
	a.holds(t, `insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
		values ($1, $2, 'example-host', $3, '{}'::jsonb, now() + interval '30 days')`, launcher, by, "thumbprint-of-"+launcher)
	a.holds(t, `insert into enrollments (id, kind, runtime_id, operator, session_id, thumbprint, launcher_credential_id, lease_expires_at, revoked_at)
		values ($1, 'session', 'example-runtime', $2, $3, 'example-thumbprint', $4, now() - interval '1 day', now())`, uuid.NewString(), by, session, launcher)
}

// A person's own enrollment of a session, and the name that they hold already, are no reason to refuse.
func TestAPersonsOwnSessionNameIsTheirs(t *testing.T) {
	t.Parallel()
	a := newOutsideAgent(t)
	a.enrolled(t, outsideSession, "Ada@Example.com")
	a.given(t, a.asks(t, newKey(t), outsideSession))
	a.given(t, a.asks(t, newKey(t), outsideSession))
}

// The end of an agent token ends the tokens that were given for it and no other, whichever session holds
// them, and nothing is given for it again. The loss of a project ends those that name it.
func TestTheEndOfAnAgentTokenEndsItsSessionsTokens(t *testing.T) {
	t.Parallel()
	a := newOutsideAgent(t)
	first, second := a.given(t, a.asks(t, newKey(t), outsideSession)), a.given(t, a.asks(t, newKey(t), otherAgents))
	ended := a.agentToken
	a.agentToken = uuid.NewString()
	kept := a.given(t, a.asks(t, newKey(t), "example-kept-session"))

	a.loses(t, wire.AccessLoss{AgentToken: ended})
	for name, token := range map[string]string{"the first session's": first.AccessToken, "the second session's": second.AccessToken} {
		if a.atTheHub(t, token).Active {
			t.Errorf("%s token is good after the end of its agent token", name)
		}
	}
	if !a.atTheHub(t, kept.AccessToken).Active {
		t.Error("the token of another agent token ended with it")
	}
	asked := a.asks(t, newKey(t), outsideSession)
	asked.AgentToken = ended
	if issued, err := a.provider.IssueSessionToken(t.Context(), asked); !errors.Is(err, oauth.ErrAgentTokenOver) {
		t.Errorf("after the end of the agent token IssueSessionToken = %+v, %v, want %q", issued, err, oauth.ErrAgentTokenOver)
	}
	if again := a.given(t, a.asks(t, newKey(t), outsideSession)); !a.atTheHub(t, again.AccessToken).Active {
		t.Error("the session got no good token for another agent token")
	}

	a.dispatch.standIn.SetRow(project, privateFor())
	a.loses(t, wire.AccessLoss{Person: person, Project: project})
	if a.atTheHub(t, kept.AccessToken).Active {
		t.Error("the token is good after the loss of its project")
	}
}

// A loss that Dispatch tells while its own answer is on the way to the broker leaves no good token.
func TestALossThatOvertakesASessionTokenLeavesNone(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		loss func(*outsideAgent) wire.AccessLoss
		want error
	}{
		"the agent token's end": {func(a *outsideAgent) wire.AccessLoss { return wire.AccessLoss{AgentToken: a.agentToken} }, oauth.ErrAgentTokenOver},
		"the project's loss":    {func(*outsideAgent) wire.AccessLoss { return wire.AccessLoss{Person: person, Project: project} }, oauth.ErrSessionTokenLater},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, overtaken := newOutsideAgent(t), false
			a.dispatch.standIn.WhileOnItsWay(project, func() {
				overtaken = true
				if err := a.store.EndLost(context.WithoutCancel(t.Context()), lossOf(row.loss(a))); err != nil {
					t.Errorf("EndLost while Dispatch's answer is on its way: %v", err)
				}
			})
			issued, err := a.provider.IssueSessionToken(t.Context(), a.asks(t, newKey(t), outsideSession))
			if !overtaken {
				t.Fatal("the broker asked Dispatch nothing about the project")
			}
			if !errors.Is(err, row.want) {
				t.Errorf("IssueSessionToken = %+v, %v, want %q", issued, err, row.want)
			}
			a.expectNoGoodToken(t, outsideSession)
		})
	}
}
