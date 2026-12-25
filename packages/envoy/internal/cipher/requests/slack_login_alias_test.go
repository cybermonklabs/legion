package requests

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

const (
	directSlackName  = "SLACK_LOGIN"
	aliasedSlackName = "OWNER_SLACK_LOGIN"
)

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

	file := policytest.ProfilesFile(`{"name":"OWNER_SLACK_LOGIN","source":"SLACK_LOGIN","slackLoginAlias":true}`)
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

type fixtureSlackTransport func(*http.Request) (*http.Response, error)

func (f fixtureSlackTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type fixtureSlackSealer struct{}

func (fixtureSlackSealer) Seal(_ context.Context, plaintext, _ []byte) ([]byte, error) {
	return slices.Clone(plaintext), nil
}

func (fixtureSlackSealer) Open(_ context.Context, ciphertext, _ []byte) ([]byte, error) {
	return slices.Clone(ciphertext), nil
}
