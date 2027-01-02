package oauth_test

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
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

func newOutsideAgent(t *testing.T, changes ...func(*oauth.Config)) *outsideAgent {
	t.Helper()
	d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: privateFor(person), otherProject: privateFor(otherPerson)}, person, otherPerson)
	paths := &tablePaths{rules: sessionpath.Rules{Offer: sessionpath.Offered}}
	f := newExchangeFixture(t, func(c *oauth.Config) {
		d.configure(c)
		paths.configure(c)
		c.AccessLifetime, c.AgentTokenSessions = 2*time.Hour, true
		for _, change := range changes {
			change(c)
		}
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
// reader hears that it is not live.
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
	if other := a.introspectedAs(t, issued.AccessToken); other.Active {
		t.Errorf("another reader reads the token as %+v, want it not live", other)
	}
}

// The broker gives the exchange its readers by policy (cmd/cipherd): the one that decides the request says
// whether Dispatch is asked, and by which client.
func TestASessionTokenIsDecidedWithThePolicysReaders(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		checksProjects bool
		want           error
	}{
		"a policy that checks projects": {true, nil},
		"a policy that checks none":     {false, oauth.ErrAccessUnread},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := newOutsideAgent(t, func(c *oauth.Config) {
				c.Exchange.Member = nil
				c.Exchange.MemberUnder = func(access projectaccess.Access) oauth.MemberOf { return projectaccess.Members(access, nil) }
				c.Exchange.ProjectsUnder = func(_ *policy.Set, access projectaccess.Access) projectaccess.Access {
					if !row.checksProjects {
						return nil
					}
					return access
				}
			})
			issued, err := a.provider.IssueSessionToken(t.Context(), a.asks(t, newKey(t), outsideSession))
			if !errors.Is(err, row.want) || (issued.AccessToken != "") != row.checksProjects {
				t.Errorf("the session gets a token %t and %v, want %t and %v", issued.AccessToken != "", err, row.checksProjects, row.want)
			}
		})
	}
}

// switchingAgent is a broker in a rollout: it serves a policy of generation 1 and holds one of generation 2. The
// policy that decides a request selects who is asked about its person, as in cmd/cipherd.
type switchingAgent struct {
	*outsideAgent
	activate func() error
	// decided runs when a policy's readers have allowed a request.
	decided func()
}

func newSwitchingAgent(t *testing.T, next func(serving projectaccess.Access) projectaccess.Access) *switchingAgent {
	t.Helper()
	s := &switchingAgent{decided: func() {}}
	s.outsideAgent = newOutsideAgent(t, func(c *oauth.Config) {
		first := c.Exchange.Projects
		second := next(first)
		c.Exchange.Member = nil
		c.Exchange.ProjectsUnder = func(set *policy.Set, _ projectaccess.Access) projectaccess.Access {
			if set.Head.ProfileGeneration == 2 {
				return requests.ProjectsByPolicy(set, second)
			}
			return requests.ProjectsByPolicy(set, first)
		}
		c.Exchange.MemberUnder = func(access projectaccess.Access) oauth.MemberOf {
			return andThen(projectaccess.Members(access, nil), func() { s.decided() })
		}
	})
	st := &store.Store{Pool: s.pool}
	secrets := memory.New(policytest.Secret("KEY", policy.OwnerShared, policy.TierAgent, "v"))
	loader := func(generation int) policy.Loader {
		loader := policytest.Loader(secrets)
		loader.Configuration.ProjectChecks = true
		loader.Profiles = policytest.Profiles(t, fmt.Sprintf(`{"generation":%d,"profiles":[]}`, generation))
		return policytest.Bind(loader, st)
	}
	serving, err := policy.NewCurrentOn(t.Context(), loader(1), 24*time.Hour, nil)
	if err != nil {
		t.Fatalf("load the served policy: %v", err)
	}
	following := loader(2)
	candidate, err := policy.NewCandidateOn(t.Context(), following, nil)
	if err != nil {
		t.Fatalf("load the candidate policy: %v", err)
	}
	serving.HoldCandidate(t.Context(), candidate, nil)
	oauth.SetPolicy(s.provider, serving)
	s.activate = func() error { return policytest.ActivateGeneration(context.Background(), following, st, nil) }
	return s
}

func andThen[T any](ask func(context.Context, string) (T, error), then func()) func(context.Context, string) (T, error) {
	return func(ctx context.Context, person string) (T, error) {
		answer, err := ask(ctx, person)
		then()
		return answer, err
	}
}

func sameReader(serving projectaccess.Access) projectaccess.Access { return serving }

func (s *switchingAgent) expectStored(t *testing.T, tokens int) {
	t.Helper()
	claimed := s.idOf(t, `select count(*)::text from oauth_session_bindings where principal = $1`, "person:"+person)
	if stored := s.count(t, "oauth_access_tokens"); stored != tokens || claimed != fmt.Sprint(tokens) {
		t.Errorf("the broker stored %d tokens and %s claims of a session's name for the person, want %d of each", stored, claimed, tokens)
	}
}

// A policy that activates between the decision of a session's token and its transaction has the token decided
// again, by its own readers. What the old policy allowed is stored nowhere.
//
// Control: testdata/mutants/oauth-session-token-lets-the-policy-move.patch.
func TestASessionTokenIsDecidedAgainWhereThePolicyMoved(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		next              func(projectaccess.Access) projectaccess.Access
		decisions, tokens int
	}{
		"the new policy allows it": {sameReader, 2, 1},
		"the new policy refuses it": {func(projectaccess.Access) projectaccess.Access {
			sees := newFakeAccess()
			sees.sees[person] = nil
			return sees
		}, 1, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, allowed := newSwitchingAgent(t, row.next), 0
			s.decided = func() {
				allowed++
				if err := s.activate(); err != nil {
					t.Errorf("activate generation 2: %v", err)
				}
			}
			issued, err := s.provider.IssueSessionToken(t.Context(), s.asks(t, newKey(t), outsideSession))
			_, unseen := errors.AsType[*projectaccess.NotVisibleError](err)
			if given := issued.AccessToken != ""; given != (row.tokens == 1) || given != (err == nil) || unseen == given {
				t.Errorf("IssueSessionToken gives a token %t and %v, want what generation 2 decides", given, err)
			}
			if allowed != row.decisions {
				t.Errorf("the readers allowed the request %d times, want %d", allowed, row.decisions)
			}
			s.expectStored(t, row.tokens)
		})
	}
}

// A session's token that holds the policy is stored under it: an activation waits until it is, and the session
// gets one token.
func TestAnActivationWaitsForASessionTokenInTheMaking(t *testing.T) {
	t.Parallel()
	s, ctx := newSwitchingAgent(t, sameReader), testwait.Context(t)
	holdsName, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holdsName.Rollback(ctx) }()
	if err := s.store.LockSessionName(oauthstore.WithTx(ctx, holdsName), outsideSession); err != nil {
		t.Fatal(err)
	}
	asked, given, activated := s.asks(t, newKey(t), outsideSession), make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := s.provider.IssueSessionToken(ctx, asked)
		given <- err
	}()
	storing := storetest.AwaitLockWaiters(t, s.pool, holdsName, 1)[0]
	go func() { activated <- s.activate() }()
	waitForBlocked(t, s.pool, storing, "%policy_head%")
	if err := holdsName.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the token's request to end", given); err != nil {
		t.Errorf("IssueSessionToken: %v", err)
	}
	if err := testwait.Receive(t, "the activation to end", activated); err != nil {
		t.Errorf("activate generation 2: %v", err)
	}
	s.expectStored(t, 1)
}

// The token ends at the first of three times: the agent token's end, the broker's own lifetime of a token,
// and an hour.
func TestASessionTokenEndsAtTheFirstOfThreeTimes(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ agentToken, broker, want time.Duration }{
		"the agent token's end":              {10 * time.Minute, 2 * time.Hour, 10 * time.Minute},
		"the broker's lifetime":              {50 * time.Minute, 20 * time.Minute, 20 * time.Minute},
		"an hour":                            {90 * time.Minute, 2 * time.Hour, time.Hour},
		"an hour, for one that does not end": {0, 2 * time.Hour, time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := newOutsideAgent(t, func(c *oauth.Config) { c.AccessLifetime = row.broker })
			asked := a.asks(t, newKey(t), outsideSession)
			if row.agentToken > 0 {
				end := time.Now().Add(row.agentToken)
				asked.AgentTokenExpiresAt = &end
			}
			told := time.Duration(a.given(t, asked).ExpiresIn) * time.Second
			var stored float64
			if err := a.pool.QueryRow(t.Context(), `select extract(epoch from expires_at - now())::float8 from oauth_access_tokens`).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			for what, good := range map[string]time.Duration{"the answer": told, "the stored token": time.Duration(stored * float64(time.Second))} {
				if good > row.want || good < row.want-2*time.Minute {
					t.Errorf("%s says that it is good for %s, want %s", what, good, row.want)
				}
			}
		})
	}
}

// A proof counts where its request is the session's own at the one address of the route. The session's id
// elsewhere in an address, such as where the route has a word of its own, is no name of the session.
func TestAProofNamesItsSessionInTheOnePlace(t *testing.T) {
	t.Parallel()
	a, key := newOutsideAgent(t), newKey(t)
	const route = "https://dispatch.example/api/v2/agents/"
	for _, row := range []struct {
		name, session, method, address string
		good                           bool
	}{
		{"the session's own request", outsideSession, "POST", route + outsideSession + "/envoy-tokens", true},
		{"an id with an equals sign", "example=box", "POST", route + "example=box/envoy-tokens", true},
		{"the same id escaped", "example=box", "POST", route + "example%3Dbox/envoy-tokens", true},
		{"an id with a slash, escaped", "example/box", "POST", route + "example%2Fbox/envoy-tokens", true},
		{"an id with a slash, as it is", "example/box", "POST", route + "example/box/envoy-tokens", false},
		{"another session's request, for one named agents", "agents", "POST", urlOfSession(otherAgents), false},
		{"another session's request, for one named envoy-tokens", "envoy-tokens", "POST", urlOfSession(otherAgents), false},
		{"another session's request, for one named v2", "v2", "POST", urlOfSession(otherAgents), false},
		{"an id escaped twice", "example=box", "POST", route + "example%253Dbox/envoy-tokens", false},
		{"another route of the session", outsideSession, "POST", route + outsideSession + "/messages", false},
		{"an address that goes on", outsideSession, "POST", route + outsideSession + "/envoy-tokens/more", false},
		{"an address that begins before", outsideSession, "POST", "https://dispatch.example/x/api/v2/agents/" + outsideSession + "/envoy-tokens", false},
		{"another method", outsideSession, "GET", route + outsideSession + "/envoy-tokens", false},
	} {
		asked := a.asks(t, key, row.session)
		claims := proofClaims(row.session)
		claims["htm"], claims["htu"] = row.method, row.address
		asked.Proof, asked.ProofMethod, asked.ProofURL = proofWith(t, key, claims), row.method, row.address
		issued, err := a.provider.IssueSessionToken(t.Context(), asked)
		if row.good && err != nil || !row.good && (!errors.Is(err, oauth.ErrSessionProof) || issued.AccessToken != "") {
			t.Errorf("%s: IssueSessionToken(%s) = %+v, %v, want it given: %t", row.name, row.session, issued, err, row.good)
		}
	}
}

// Off, the setting refuses every request in the words of a stack that has no native path, and the session
// can send the same proof again.
func TestWithoutItsSettingTheBrokerGivesNoSessionToken(t *testing.T) {
	t.Parallel()
	a := newOutsideAgent(t, func(c *oauth.Config) { c.AgentTokenSessions = false })
	if issued, err := a.provider.IssueSessionToken(t.Context(), a.asks(t, newKey(t), outsideSession)); !errors.Is(err, oauth.ErrNoNativePath) || issued.AccessToken != "" {
		t.Errorf("IssueSessionToken = %+v, %v, want the refusal %q", issued, err, oauth.ErrNoNativePath)
	}
	if proofs := a.idOf(t, `select count(*)::text from oauth_dpop_proofs`); proofs != "0" {
		t.Errorf("the refusal spent %s proofs, want none", proofs)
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

// What the broker refuses, it refuses with nothing stored: no token, no claim of the session's name, and no
// word on the session's path, which says who holds the session and what its program can run.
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
		"the judge's name": {asking(func(r *wire.SessionTokenRequest) { r.Session = oauthwire.DispatchJudge }), oauth.ErrSessionTokenInvalid},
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
		"a pod's name on the legacy path": {func(t *testing.T, a *outsideAgent, asked *wire.SessionTokenRequest) {
			a.registers(t, account, "pod-uid-1", asked.Session)
			a.paths.connects(t, asked.Session, sessionpath.Legacy)
		}, oauth.ErrSessionTaken},
		"a pane's name": {func(t *testing.T, a *outsideAgent, asked *wire.SessionTokenRequest) {
			a.holds(t, `insert into pane_session_registrars (session_name, machine) values ($1, 'example-machine')`, asked.Session)
		}, oauth.ErrSessionTaken},
		"a name that another person enrolled": {func(t *testing.T, a *outsideAgent, asked *wire.SessionTokenRequest) {
			a.enrolled(t, enrollment{session: asked.Session, operator: otherPerson})
		}, oauth.ErrSessionTaken},
		"a name that a pod enrolled under the person's login": {func(t *testing.T, a *outsideAgent, asked *wire.SessionTokenRequest) {
			a.enrolled(t, enrollment{session: asked.Session, operator: person, carry: "account:" + account})
		}, oauth.ErrSessionTaken},
		"a name that nobody is known to have enrolled": {func(t *testing.T, a *outsideAgent, asked *wire.SessionTokenRequest) {
			a.enrolled(t, enrollment{session: asked.Session})
		}, oauth.ErrSessionTaken},
		"a name that another person holds": {func(t *testing.T, a *outsideAgent, asked *wire.SessionTokenRequest) {
			a.heldBy(t, asked.Session, "person:"+otherPerson)
		}, oauth.ErrSessionTaken},
		"a name on the legacy path that a service holds": {func(t *testing.T, a *outsideAgent, asked *wire.SessionTokenRequest) {
			a.heldBy(t, asked.Session, "account:system:serviceaccount:example-ns:example-service")
			a.paths.connects(t, asked.Session, sessionpath.Legacy)
		}, oauth.ErrSessionTaken},
		"a session on the native path that another key holds": {func(t *testing.T, a *outsideAgent, asked *wire.SessionTokenRequest) {
			a.enrolled(t, enrollment{session: asked.Session, operator: person, live: true})
			a.paths.connects(t, asked.Session, sessionpath.Native)
		}, oauth.ErrSessionTaken},
		"a project that the person does not see": {asking(func(r *wire.SessionTokenRequest) { r.Projects = []string{otherProject} }), projectaccess.ErrNotVisible},
		"a limited member with no list": {func(_ *testing.T, a *outsideAgent, asked *wire.SessionTokenRequest) {
			a.dispatch.standIn.SetMemberKind(person, projectaccess.MemberRestricted)
			asked.Projects = nil
		}, projectaccess.ErrListRequired},
		"a member of no Workspace with no list": {func(_ *testing.T, a *outsideAgent, asked *wire.SessionTokenRequest) {
			a.dispatch.standIn.SetMemberKind(outsider, projectaccess.MemberNone)
			asked.Person, asked.Projects = outsider, nil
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
			const paths = `select coalesce(string_agg(to_jsonb(p)::text, ' ' order by session), 'none') from session_paths p`
			before := a.idOf(t, paths)
			if issued, err := a.provider.IssueSessionToken(t.Context(), asked); !errors.Is(err, row.want) || issued.AccessToken != "" {
				t.Errorf("IssueSessionToken = %+v, %v, want the refusal %q", issued, err, row.want)
			}
			if tokens := a.idOf(t, `select count(*)::text from oauth_access_tokens`); tokens != "0" {
				t.Errorf("the broker holds %s tokens, want none", tokens)
			}
			if held := a.idOf(t, holders, asked.Session, "person:"+person); held != "0" {
				t.Errorf("the name %q belongs to the person after the refusal", asked.Session)
			}
			if after := a.idOf(t, paths); after != before {
				t.Errorf("the refusal changed the stored paths from %s to %s", before, after)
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

func (a *outsideAgent) heldBy(t *testing.T, session, principal string) {
	t.Helper()
	a.holds(t, `insert into oauth_session_bindings (session, principal, expires_at) values ($1, $2, now() + interval '1 hour')`, session, principal)
}

type enrollment struct {
	session, operator, carry, thumbprint string
	live                                 bool
}

func (a *outsideAgent) enrolled(t *testing.T, e enrollment) {
	t.Helper()
	launcher, thumbprint := uuid.NewString(), cmp.Or(e.thumbprint, "example-thumbprint")
	a.holds(t, `insert into launcher_credentials (id, operator, service, host, key_thumbprint, public_jwk, expires_at)
		values ($1, nullif($2, ''), case when $2 = '' then 'example-service' end, 'example-host', $3, '{}'::jsonb, now() + interval '30 days')`,
		launcher, e.operator, "thumbprint-of-"+launcher)
	a.holds(t, `insert into enrollments (id, kind, runtime_id, operator, session_id, carry_principal, thumbprint, launcher_credential_id, lease_expires_at, revoked_at)
		values ($1, 'session', $8, nullif($2, ''), $3, nullif($4, ''), $5, $6, now() + interval '1 day', case when not $7 then now() end)`,
		uuid.NewString(), e.operator, e.session, e.carry, thumbprint, launcher, e.live, "runtime-of-"+launcher)
}

// A person's own enrollments of a session, from before and after an enrollment recorded whose name it has,
// the name that they hold already, and that of their own sign-in at Dispatch are no reason to refuse.
func TestAPersonsOwnSessionNameIsTheirs(t *testing.T) {
	t.Parallel()
	a, key := newOutsideAgent(t), newKey(t)
	a.enrolled(t, enrollment{session: outsideSession, operator: "Ada@Example.com"})
	a.enrolled(t, enrollment{session: outsideSession, operator: person, carry: "person:" + person})
	a.given(t, a.asks(t, key, outsideSession))
	a.given(t, a.asks(t, key, outsideSession))

	a.heldBy(t, otherAgents, "consented:"+person+":"+uuid.NewString())
	a.given(t, a.asks(t, key, otherAgents))
	if holder := a.idOf(t, `select principal from oauth_session_bindings where session = $1`, otherAgents); holder != "person:"+person {
		t.Errorf("the name that the person's sign-in held belongs to %s now, want the person", holder)
	}
}

// One key holds a session: another one, also of the same person, gets no token while a token or an
// enrollment of the session is live. So nobody who has the agent token alone gets the mail of a session
// that runs.
func TestAnotherKeyGetsNoTokenOfALiveSession(t *testing.T) {
	t.Parallel()
	held, another := newKey(t), newKey(t)
	for name, row := range map[string]struct {
		holds func(*testing.T, *outsideAgent)
		free  bool
	}{
		"a token": {func(t *testing.T, a *outsideAgent) { a.given(t, a.asks(t, held, outsideSession)) }, false},
		"a token that has run out": {func(t *testing.T, a *outsideAgent) {
			a.given(t, a.asks(t, held, outsideSession))
			a.holds(t, `update oauth_access_tokens set expires_at = now() - interval '1 second'`)
		}, true},
		"a token whose agent token has ended": {func(t *testing.T, a *outsideAgent) {
			a.given(t, a.asks(t, held, outsideSession))
			a.loses(t, wire.AccessLoss{AgentToken: a.agentToken})
			a.agentToken = uuid.NewString()
		}, true},
		"a token of a pod that has ended": {func(t *testing.T, a *outsideAgent) {
			a.given(t, a.asks(t, held, outsideSession))
			a.holds(t, `update oauth_access_tokens set request = jsonb_set(request, '{session,origin}', '{"pod": "example-pod"}')`)
			a.holds(t, `insert into service_ends (kind, record, ended_at, reason, ended_by) values ('pod', 'example-pod', now(), 'a test ends it', 'operator@example.com')`)
		}, true},
		"a narrowed token whose own access token has ended": {func(t *testing.T, a *outsideAgent) {
			a.holds(t, `insert into oauth_narrowed_access_tokens (signature, request_id, request, expires_at, jwk_thumbprint, subject_signature)
				values ('narrowed', 'narrowed', jsonb_build_object('session', jsonb_build_object('jwk_thumbprint', $2::text, 'extra', jsonb_build_object('session', $1::text))), now() + interval '1 hour', $2, 'ended')`,
				outsideSession, thumbprint(t, held))
		}, true},
		"a narrowed token": {func(t *testing.T, a *outsideAgent) {
			a.holds(t, `insert into oauth_narrowed_access_tokens (signature, request_id, request, expires_at, jwk_thumbprint)
				values ('narrowed', 'narrowed', jsonb_build_object('session', jsonb_build_object('jwk_thumbprint', $2::text, 'extra', jsonb_build_object('session', $1::text))), now() + interval '1 hour', $2)`,
				outsideSession, thumbprint(t, held))
		}, false},
		"an enrollment": {func(t *testing.T, a *outsideAgent) {
			a.enrolled(t, enrollment{session: outsideSession, operator: person, carry: "person:" + person, thumbprint: thumbprint(t, held), live: true})
		}, false},
		"an enrollment that has ended": {func(t *testing.T, a *outsideAgent) {
			a.enrolled(t, enrollment{session: outsideSession, operator: person, carry: "person:" + person, thumbprint: thumbprint(t, held)})
		}, true},
		"an enrollment whose lease has run out": {func(t *testing.T, a *outsideAgent) {
			a.enrolled(t, enrollment{session: outsideSession, operator: person, carry: "person:" + person, thumbprint: thumbprint(t, held), live: true})
			a.holds(t, `update enrollments set lease_expires_at = now() - interval '1 day'`)
		}, true},
		"a token of another session": {func(t *testing.T, a *outsideAgent) { a.given(t, a.asks(t, held, otherAgents)) }, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := newOutsideAgent(t)
			row.holds(t, a)
			const tokens = `select count(*)::text from oauth_access_tokens`
			before := a.idOf(t, tokens)
			issued, err := a.provider.IssueSessionToken(t.Context(), a.asks(t, another, outsideSession))
			if row.free {
				if err != nil {
					t.Errorf("the other key's request = %v, want a token: nothing live holds the session", err)
				}
				return
			}
			if !errors.Is(err, oauth.ErrSessionTaken) || issued.AccessToken != "" {
				t.Errorf("the other key's request = %+v, %v, want the refusal %q", issued, err, oauth.ErrSessionTaken)
			}
			if after := a.idOf(t, tokens); after != before {
				t.Errorf("the broker holds %s tokens after the refusal, want %s as before", after, before)
			}
			a.given(t, a.asks(t, held, outsideSession))
		})
	}
}

// A name that somebody takes while Dispatch's answer is on its way to the broker gets no token.
func TestANameThatIsTakenMeanwhileGetsNoToken(t *testing.T) {
	t.Parallel()
	for name, take := range map[string]func(context.Context, *outsideAgent) error{
		"a pod's registration": func(ctx context.Context, a *outsideAgent) error {
			_, err := a.provider.RegisterPodSession(ctx, nil, registrar, serviceends.Origin{}, oauthstore.PodEvidence{Account: account}, "pod-uid-1", outsideSession, "", 0)
			return err
		},
		"a pane's registration": func(ctx context.Context, a *outsideAgent) error {
			_, err := a.provider.RegisterPaneSession(ctx, kubernetes.Principal(daemonAccount), serviceends.Origin{}, outsideSession, "example-thumbprint", 1)
			return err
		},
		"another person's claim": func(ctx context.Context, a *outsideAgent) error {
			_, err := a.store.BindSession(ctx, outsideSession, "person:"+otherPerson, false, time.Now().Add(time.Hour))
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, taken := newOutsideAgent(t, func(c *oauth.Config) { listsPaneRegistrars(c, daemonAccount) }), false
			a.dispatch.standIn.WhileOnItsWay(project, func() {
				taken = true
				if err := take(context.WithoutCancel(t.Context()), a); err != nil {
					t.Errorf("take the name while Dispatch's answer is on its way: %v", err)
				}
			})
			issued, err := a.provider.IssueSessionToken(t.Context(), a.asks(t, newKey(t), outsideSession))
			if !taken {
				t.Fatal("the broker asked Dispatch nothing about the project")
			}
			if !errors.Is(err, oauth.ErrSessionTaken) || issued.AccessToken != "" {
				t.Errorf("IssueSessionToken = %+v, %v, want the refusal %q", issued, err, oauth.ErrSessionTaken)
			}
			a.expectNoGoodToken(t, outsideSession)
			if held := a.idOf(t, `select count(*)::text from oauth_session_bindings where principal = $1`, "person:"+person); held != "0" {
				t.Error("the name belongs to the person after the refusal")
			}
		})
	}
}

// A session's token and a registration of the same name take turns: the token waits for a registration that
// has not committed yet, and then finds it.
func TestASessionTokenWaitsForARegistrationOfItsName(t *testing.T) {
	t.Parallel()
	a, ctx := newOutsideAgent(t), testwait.Context(t)
	registering, err := a.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = registering.Rollback(ctx) }()
	if err := a.store.LockSessionName(oauthstore.WithTx(ctx, registering), outsideSession); err != nil {
		t.Fatal(err)
	}
	asked, done := a.asks(t, newKey(t), outsideSession), make(chan error, 1)
	go func() {
		_, err := a.provider.IssueSessionToken(ctx, asked)
		done <- err
	}()
	storetest.AwaitLockWaiters(t, a.pool, registering, 1)
	if _, err := registering.Exec(ctx, `insert into pane_session_registrars (session_name, machine) values ($1, 'example-machine')`, outsideSession); err != nil {
		t.Fatal(err)
	}
	if err := registering.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the token's request to end", done); !errors.Is(err, oauth.ErrSessionTaken) {
		t.Errorf("IssueSessionToken = %v, want the refusal %q", err, oauth.ErrSessionTaken)
	}
	a.expectNoGoodToken(t, outsideSession)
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
	for broker, provider := range map[string]*oauth.Provider{"the broker": a.provider, "a broker that starts after it": a.startedAgain(t)} {
		asked := a.asks(t, newKey(t), outsideSession)
		asked.AgentToken = ended
		if issued, err := provider.IssueSessionToken(t.Context(), asked); !errors.Is(err, oauth.ErrAgentTokenOver) {
			t.Errorf("after the end of the agent token %s answers %+v, %v, want %q", broker, issued, err, oauth.ErrAgentTokenOver)
		}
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

// startedAgain is a broker that starts on the database of a and remembers nothing of a's.
func (a *outsideAgent) startedAgain(t *testing.T) *oauth.Provider {
	t.Helper()
	return newFixtureOn(t, a.dsn, func(c *oauth.Config) {
		c.Exchange = a.config
		a.dispatch.restarted(a.dispatch.standIn.URL, nil).configure(c)
		a.paths.configure(c)
		c.AgentTokenSessions = true
	}).provider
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
