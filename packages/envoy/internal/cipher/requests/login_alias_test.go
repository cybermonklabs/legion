package requests

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
)

const (
	directSlackName   = "SLACK_LOGIN"
	aliasedSlackName  = "OWNER_SLACK_LOGIN"
	directGoogleName  = "GOOGLE_LOGIN"
	aliasedGoogleName = "OWNER_GOOGLE_LOGIN"
)

// TestLoginAliasServesAGoogleLoginToItsSourcesAudience: an alias of a person's google-login
// secret is decided as its source is, for each identity, and a release under either name mints
// from the source's stored refresh token. With the owner as the only requester at agent tier,
// the owner is granted at once and another person is denied on both names. With no requesters
// tag at human tier, a request of either identity under either name waits for the owner's
// approval, and the owner's approval releases it.
func TestLoginAliasServesAGoogleLoginToItsSourcesAudience(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, tier, requesters string
		// owner and other are the states the requests of the owner's session and of another
		// person's session end in, under both names.
		owner, other string
	}{
		{"the owner as the only requester at agent tier", policy.TierAgent, fixtureOperator, "granted", "denied"},
		{"no requesters tag at human tier", policy.TierHuman, "", "pending", "pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, ownerEnrollment, ownerKey, approver := newFixture(t)
			ctx := t.Context()
			const refresh, access = "fixture-source-refresh", "ya29.fixture-from-the-source"
			source := policytest.TypeSecret(directGoogleName, fixtureOperator, tc.tier, policy.TypeGoogleLogin,
				`{"type":"authorized_user","client_id":"fixture-client","client_secret":"fixture-client-secret","refresh_token":"`+refresh+`"}`)
			source.Tags[policy.TagScopes] = "calendar.readonly userinfo.email"
			if tc.requesters != "" {
				source.Tags[policy.TagRequesters] = tc.requesters
			}
			retag(t, m, source)
			if before, err := m.Create(ctx, fixturePrincipal(t, m, ownerEnrollment), signRequest(t, m, ownerKey, "read the calendar", aliasedGoogleName), ""); !errors.Is(err, policy.ErrUnknownSecret) || before.GrantID != nil {
				t.Fatalf("alias before the rollout: grant=%t error=%v, want unknown name", before.GrantID != nil, err)
			}
			file := policytest.ProfilesFile(`{"name":"` + aliasedGoogleName + `","source":"` + directGoogleName + `","loginAlias":true}`)
			m.Policy = policytest.Roll(t, m.Policy, fixtureStore(m), m.Store, file, fixtureService)
			m.Chain = NewChainVerifier(m.Store, testAudience, m.Skew, m.Policy)

			var mints atomic.Int32
			mux := http.NewServeMux()
			mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
				if r.PostFormValue("refresh_token") != refresh || r.PostFormValue("client_id") != "fixture-client" {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
					return
				}
				mints.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"acc" + "ess_token": access, "expires_in": 3599})
			})
			mux.HandleFunc("/tokeninfo", func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]string{"scope": "https://www.googleapis.com/auth/calendar.readonly https://www.googleapis.com/auth/userinfo.email", "email": fixtureOperator})
			})
			google := httptest.NewServer(mux)
			t.Cleanup(google.Close)
			minter := secrets.GoogleLogin{TokenURL: google.URL + "/token", TokenInfoURL: google.URL + "/tokeninfo", HTTP: google.Client()}
			m.Minters = map[string]TypeMinter{policy.TypeGoogleLogin: {Mint: minter.Mint, Metadata: minter.Metadata}}

			other, otherKey := newEnrollment(t, m.Store, "session", "other-"+t.Name(), new(otherPerson), nil)
			for _, name := range []string{directGoogleName, aliasedGoogleName} {
				var owned Request
				for _, who := range []struct {
					label, enrollment string
					key               *ecdsa.PrivateKey
					want              string
				}{{"the owner", ownerEnrollment, ownerKey, tc.owner}, {"another person", other, otherKey, tc.other}} {
					got, err := m.Create(ctx, fixturePrincipal(t, m, who.enrollment), signRequest(t, m, who.key, "read the calendar", name), "")
					if err != nil || got.State != who.want {
						t.Fatalf("%s for %s: state=%q error=%v, want %s", name, who.label, got.State, err, who.want)
					}
					switch who.want {
					case "granted":
						if got.GrantID == nil {
							t.Fatalf("%s for %s: granted with no grant", name, who.label)
						}
					case "denied":
						if got.GrantID != nil || got.Detail == nil || *got.Detail != name+": "+policy.ReasonRequesterNotListed {
							t.Fatalf("%s for %s: grant=%t detail=%v, want %s", name, who.label, got.GrantID != nil, got.Detail, policy.ReasonRequesterNotListed)
						}
					case "pending":
						if got.RecordID == nil || got.Approver == nil || *got.Approver != fixtureOperator {
							t.Fatalf("%s for %s: record=%t approver=%v, want the owner's approval", name, who.label, got.RecordID != nil, got.Approver)
						}
					}
					if who.enrollment == ownerEnrollment {
						owned = got
					}
				}
				grantID := owned.GrantID
				if owned.State == "pending" {
					decision, err := m.ApplyDecision(ctx, *owned.RecordID, true, approver)
					if err != nil || decision.GrantID == "" {
						t.Fatalf("the owner's approval of %s: %+v %v", name, decision, err)
					}
					grantID = &decision.GrantID
				}
				release, err := m.Values(ctx, *grantID, ownerEnrollment, ReleaseCall{})
				if err != nil || release.Values[name] != access {
					t.Fatalf("the owner's release of %s = %v, %v; want the token minted from the source's refresh token", name, release.Values, err)
				}
			}
			if got := mints.Load(); got != 2 {
				t.Fatalf("the Google token endpoint minted %d tokens from the source's refresh token, want one per name", got)
			}
		})
	}
}

func TestSlackLoginAliasKeepsTheExistingGrantAndRefreshChain(t *testing.T) {
	m, ownerEnrollment, ownerKey, _ := newFixture(t)
	const seed = `{"client_id":"fixture-client","token_url":"https://slack.com/api/oauth.v2.user.access","resource":"https://mcp.slack.com","refresh_token":"xoxe-1-fixture-seed"}`
	source := policytest.Secret(directSlackName, fixtureOperator, policy.TierAgent, seed)
	source.Tags[policy.TagType] = policy.TypeSlackLogin
	source.Tags[policy.TagRequesters] = fixtureOperator
	source.Tags[policy.TagDefaultGrant] = policy.DefaultGrantSession
	retag(t, m, source)
	ctx := t.Context()
	ask := func(name string) (Request, error) {
		return m.Create(ctx, fixturePrincipal(t, m, ownerEnrollment), signRequest(t, m, ownerKey, "read Slack", name), "")
	}
	existing, err := ask(directSlackName)
	if err != nil || existing.State != "granted" || existing.GrantID == nil || existing.LifetimeSeconds != nil {
		t.Fatalf("direct login before the rollout: state=%q session_grant=%t error=%v", existing.State, existing.GrantID != nil && existing.LifetimeSeconds == nil, err)
	}
	if before, err := ask(aliasedSlackName); !errors.Is(err, policy.ErrUnknownSecret) || before.GrantID != nil {
		t.Fatalf("alias before the rollout: grant=%t error=%v, want unknown name", before.GrantID != nil, err)
	}

	file := policytest.ProfilesFile(`{"name":"OWNER_SLACK_LOGIN","source":"SLACK_LOGIN","loginAlias":true}`)
	m.Policy = policytest.Roll(t, m.Policy, fixtureStore(m), m.Store, file, fixtureService)
	m.Chain = NewChainVerifier(m.Store, testAudience, m.Skew, m.Policy)
	alias, err := ask(aliasedSlackName)
	if err != nil || alias.State != "granted" || alias.GrantID == nil || alias.LifetimeSeconds != nil {
		t.Fatalf("aliased login: state=%q session_grant=%t error=%v", alias.State, alias.GrantID != nil && alias.LifetimeSeconds == nil, err)
	}

	stranger, strangerKey := newEnrollment(t, m.Store, "session", "stranger", new(otherPerson), nil)
	for _, name := range []string{directSlackName, aliasedSlackName} {
		denied, err := m.Create(ctx, fixturePrincipal(t, m, stranger), signRequest(t, m, strangerKey, "read Slack", name), "")
		if err != nil || denied.State != "denied" || denied.GrantID != nil || denied.Detail == nil || *denied.Detail != name+": "+policy.ReasonRequesterNotListed {
			t.Fatalf("%s for another identity: state=%q grant=%t error=%v, want requester-not-listed", name, denied.State, denied.GrantID != nil, err)
		}
	}

	var refreshes atomic.Int32
	const access = "xoxe.xoxp-fixture-access"
	releaseCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resumeRefresh := make(chan struct{})
	waiting := make(chan struct{})
	reportWait := sync.OnceFunc(func() { close(waiting) })
	slack := &secrets.SlackLogin{
		Chains: m.Store.SecretStoreDatabase(),
		Sealer: fixtureSlackSealer{},
		WaitArm: func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
			if bound == 15*time.Second {
				reportWait()
			}
			return context.WithTimeout(ctx, bound)
		},
		HTTP: &http.Client{Transport: fixtureSlackTransport(func(req *http.Request) (*http.Response, error) {
			var body string
			switch req.URL.Path {
			case "/api/oauth.v2.user.access":
				if refreshes.Add(1) == 1 {
					select {
					case <-resumeRefresh:
					case <-req.Context().Done():
						return nil, req.Context().Err()
					}
				}
				body = `{"ok":true,"access_token":"` + access + `","refresh_token":"xoxe-1-fixture-rotated","expires_in":43200}`
			case "/api/auth.test":
				body = `{"ok":true,"team_id":"T0FIXTURE","user_id":"U0FIXTURE"}`
			default:
				return nil, fmt.Errorf("unexpected Slack path: %s", req.URL.Path)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		})},
	}
	m.Minters = map[string]TypeMinter{policy.TypeSlackLogin: {Mint: slack.Mint, Metadata: slack.Metadata}}

	type result struct {
		name  string
		value Release
		err   error
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	for _, grant := range []struct{ name, id string }{{directSlackName, *existing.GrantID}, {aliasedSlackName, *alias.GrantID}} {
		go func() {
			<-start
			value, err := m.Values(releaseCtx, grant.id, ownerEnrollment, ReleaseCall{})
			results <- result{grant.name, value, err}
		}()
	}
	close(start)
	select {
	case <-waiting:
	case <-releaseCtx.Done():
		t.Error("the second release did not wait for the first name's refresh claim")
	}
	close(resumeRefresh)
	for range 2 {
		got := <-results
		if got.err != nil || got.value.Values[got.name] != access || got.value.Airlock != nil {
			t.Errorf("%s did not release the underlying Slack access token: %v", got.name, got.err)
		}
	}
	var chains int
	var sourceName string
	var writes int64
	if err := m.Store.Pool.QueryRow(ctx, `select count(*), coalesce(min(source), ''), coalesce(sum(refresh_count), 0) from slack_login_chains`).Scan(&chains, &sourceName, &writes); err != nil {
		t.Fatal(err)
	}
	if chains != 1 || sourceName != directSlackName || writes != 1 || refreshes.Load() != 1 {
		t.Fatalf("chains=%d, source=%q, saves=%d, provider refreshes=%d, want one refresh under the original source", chains, sourceName, writes, refreshes.Load())
	}
}

// TestSlackLoginAliasThatReplacesItsSourceKeepsTheOneRefreshChain walks a person's Slack login
// through its rename: served by its own name, then beside an alias of a new name, then by the
// alias alone (replacesSource). The provider refreshes the login once, under the source's name,
// and every later release under either name reads that one chain. Once the alias replaces its
// source, a new request of the old name is refused as a name served only through the alias, and
// the old name's grant releases nothing. The flag is an edit of the alias's entry, so it ends the
// alias's earlier grant as any edit of a profile does, and the owner's next request of the alias
// is granted at once for the session. The alias is denied to another identity, and the broker
// still holds one chain, keyed by the source's name.
func TestSlackLoginAliasThatReplacesItsSourceKeepsTheOneRefreshChain(t *testing.T) {
	t.Parallel()
	m, ownerEnrollment, ownerKey, _ := newFixture(t)
	const seed = `{"client_id":"fixture-client","token_url":"https://slack.com/api/oauth.v2.user.access","resource":"https://mcp.slack.com","refresh_token":"xoxe-1-fixture-seed"}`
	source := policytest.Secret(directSlackName, fixtureOperator, policy.TierAgent, seed)
	source.Tags[policy.TagType] = policy.TypeSlackLogin
	source.Tags[policy.TagRequesters] = fixtureOperator
	source.Tags[policy.TagDefaultGrant] = policy.DefaultGrantSession
	retag(t, m, source)
	ctx := t.Context()
	ask := func(enrollment string, key *ecdsa.PrivateKey, name string) (Request, error) {
		return m.Create(ctx, fixturePrincipal(t, m, enrollment), signRequest(t, m, key, "read Slack", name), "")
	}
	roll := func(profile string) {
		m.Policy = policytest.Roll(t, m.Policy, fixtureStore(m), m.Store, policytest.ProfilesFile(profile), fixtureService)
		m.Chain = NewChainVerifier(m.Store, testAudience, m.Skew, m.Policy)
	}
	var refreshes atomic.Int32
	const access = "xoxe.xoxp-fixture-access"
	slack := &secrets.SlackLogin{
		Chains: m.Store.SecretStoreDatabase(),
		Sealer: fixtureSlackSealer{},
		HTTP: &http.Client{Transport: fixtureSlackTransport(func(req *http.Request) (*http.Response, error) {
			var body string
			switch req.URL.Path {
			case "/api/oauth.v2.user.access":
				refreshes.Add(1)
				body = `{"ok":true,"access_token":"` + access + `","refresh_token":"xoxe-1-fixture-rotated","expires_in":43200}`
			case "/api/auth.test":
				body = `{"ok":true,"team_id":"T0FIXTURE","user_id":"U0FIXTURE"}`
			default:
				return nil, fmt.Errorf("unexpected Slack path: %s", req.URL.Path)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		})},
	}
	m.Minters = map[string]TypeMinter{policy.TypeSlackLogin: {Mint: slack.Mint, Metadata: slack.Metadata}}
	release := func(label, name string, grant *string) {
		t.Helper()
		if grant == nil {
			t.Fatalf("%s: no grant to release", label)
		}
		got, err := m.Values(ctx, *grant, ownerEnrollment, ReleaseCall{})
		if err != nil || got.Values[name] != access {
			t.Fatalf("%s: release of %s = %v, %v; want the login's access token", label, name, got.Values, err)
		}
	}
	sessionGrant := func(label string, got Request, err error) {
		t.Helper()
		if err != nil || got.State != "granted" || got.GrantID == nil || got.LifetimeSeconds != nil {
			t.Fatalf("%s: state=%q session_grant=%t error=%v, want the owner's session grant", label, got.State, got.GrantID != nil && got.LifetimeSeconds == nil, err)
		}
	}

	direct, err := ask(ownerEnrollment, ownerKey, directSlackName)
	sessionGrant("the old name before the rename", direct, err)
	release("the old name before the rename", directSlackName, direct.GrantID)

	roll(`{"name":"OWNER_SLACK_LOGIN","source":"SLACK_LOGIN","loginAlias":true}`)
	kept, err := ask(ownerEnrollment, ownerKey, aliasedSlackName)
	sessionGrant("the alias beside its source", kept, err)
	release("the alias beside its source", aliasedSlackName, kept.GrantID)
	release("the old name's grant beside the alias", directSlackName, direct.GrantID)

	roll(`{"name":"OWNER_SLACK_LOGIN","source":"SLACK_LOGIN","loginAlias":true,"replacesSource":true}`)
	old, err := ask(ownerEnrollment, ownerKey, directSlackName)
	if want := directSlackName + " is served only through its profiles: ask for " + aliasedSlackName; !errors.Is(err, policy.ErrServedOnlyAsProfiles) || err.Error() != want || old.GrantID != nil {
		t.Fatalf("the old name once the alias replaces it: grant=%t error=%v, want the refusal %q", old.GrantID != nil, err, want)
	}
	if got, err := m.Values(ctx, *direct.GrantID, ownerEnrollment, ReleaseCall{}); err == nil {
		t.Fatalf("the old name's grant once the alias replaces it released %d values; want no release", len(got.Values))
	}
	if got, err := m.Values(ctx, *kept.GrantID, ownerEnrollment, ReleaseCall{}); err == nil {
		t.Fatalf("the alias's grant from before replacesSource released %d values; want it ended by the edit of the alias's entry", len(got.Values))
	}
	replaced, err := ask(ownerEnrollment, ownerKey, aliasedSlackName)
	sessionGrant("the alias that replaces its source", replaced, err)
	release("the alias that replaces its source", aliasedSlackName, replaced.GrantID)
	stranger, strangerKey := newEnrollment(t, m.Store, "session", "stranger", new(otherPerson), nil)
	denied, err := ask(stranger, strangerKey, aliasedSlackName)
	if err != nil || denied.State != "denied" || denied.GrantID != nil || denied.Detail == nil || *denied.Detail != aliasedSlackName+": "+policy.ReasonRequesterNotListed {
		t.Fatalf("the replacing alias for another identity: state=%q grant=%t error=%v, want requester-not-listed", denied.State, denied.GrantID != nil, err)
	}

	var chains int
	var sourceName string
	var writes int64
	if err := m.Store.Pool.QueryRow(ctx, `select count(*), coalesce(min(source), ''), coalesce(sum(refresh_count), 0) from slack_login_chains`).Scan(&chains, &sourceName, &writes); err != nil {
		t.Fatal(err)
	}
	if chains != 1 || sourceName != directSlackName || writes != 1 || refreshes.Load() != 1 {
		t.Fatalf("chains=%d, source=%q, saves=%d, provider refreshes=%d, want one refresh under the original source", chains, sourceName, writes, refreshes.Load())
	}
}

type fixtureSlackTransport func(*http.Request) (*http.Response, error)

func (f fixtureSlackTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type fixtureSlackSealer struct{}

func (fixtureSlackSealer) Seal(_ context.Context, plaintext, _ []byte) ([]byte, error) {
	return slices.Clone(plaintext), nil
}

func (fixtureSlackSealer) Open(_ context.Context, ciphertext, _ []byte) ([]byte, error) {
	return slices.Clone(ciphertext), nil
}
