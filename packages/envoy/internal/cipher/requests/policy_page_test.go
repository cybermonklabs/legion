package requests

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy/cedarpolicytest"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/ghrequest"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// The credential and the profile the guide's examples name. Its one person is cedarOwner.
const (
	pageApp     = "WIDGETS_APP"
	pageProfile = "WIDGETS_READ"
)

// pageRows is the policy store's rows of pageApp and pageProfile, a profile behind the github kind
// that holds one token for each installation, decided by texts alone. With sessionDefault a request
// that signs no lifetime gets a grant that lasts until its session ends.
func pageRows(t *testing.T, sessionDefault bool, texts ...string) policyrev.Rows {
	t.Helper()
	github, err := json.Marshal(policy.GitHubBlock{
		Accounts: []string{"acme"}, Permissions: map[string]string{"metadata": "read", "pull_requests": "write"}, Value: githubname.ValueInstallations,
	})
	if err != nil {
		t.Fatal(err)
	}
	legacy := map[string]string{policy.TagType: policy.TypeGitHubApp, policy.TagProxy: "github"}
	if sessionDefault {
		legacy[policy.TagDefaultGrant] = policy.DefaultGrantSession
	}
	rows := policyrev.Rows{
		Credentials: []policyrev.CredentialRow{{
			Name: pageApp, StoreID: policytest.Source(pageApp),
			Attributes: policyrev.CredentialAttributes{
				Kind: policy.TypeGitHubApp, Owner: cedarOwner, Tier: policy.TierAgent, Accounts: []string{"acme"}, AppID: "123", Legacy: legacy,
			},
		}},
		Profiles: []policyrev.ProfileRow{{Name: pageProfile, Credential: pageApp, GitHub: github, ProxyKind: "github"}},
	}
	for i, text := range texts {
		rows.Policies = append(rows.Policies, policyrev.PolicyRow{
			ID: "team/" + strconv.Itoa(i), Effect: strings.Fields(text)[0], Credentials: []string{pageApp}, Text: text,
		})
	}
	return rows
}

// pageMachine is a broker whose live policy is rows, which a test may replace through the source it
// answers, with one session cedarOwner runs. The broker mints from a GitHub stand-in and holds the
// profile's token behind its airlock proxy, where each GitHub request is decided.
func pageMachine(t *testing.T, rows policyrev.Rows) (*Machine, *ghrRows, string, *ecdsa.PrivateKey) {
	t.Helper()
	github, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(github.Close)
	github.AnswerWith(proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations: map[string]int64{"acme": 7},
		Permissions:   map[string]map[string]string{"acme": {"metadata": "read", "pull_requests": "write"}},
	}).Answer)
	st := storetest.Open(t)
	local := memory.New(policytest.TypeSecret(pageApp, cedarOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	operator := cedarOwner
	enrollmentID, key := newEnrollment(t, st, "session", "box-"+t.Name(), &operator, nil)
	source := &ghrRows{rows: rows}
	loader := policytest.Loader(local)
	loader.Profiles, loader.Policies = policytest.Profiles(t, cedarKindsOnly()), source
	current := policytest.Bound(t, loader, st, nil)
	app := secrets.GitHubApp{Base: github.URL(), Listings: &secrets.InstallationListings{}}
	m := &Machine{
		Store: st, Persons: &enroll.Service{}, Policy: current, Secrets: local,
		PendingTTL: 12 * time.Hour, Audience: testAudience, Skew: time.Minute,
		Replay: replayer(st), Subjects: identities(t),
		Minters:         map[string]TypeMinter{policy.TypeGitHubApp: {Mint: app.Mint, Metadata: app.Metadata}},
		AirlockProxyURL: testProxyURL, ProxyRoots: func() string { return testCACertificate },
	}
	m.Chain = NewChainVerifier(st, testAudience, time.Minute, current)
	return m, source, enrollmentID, key
}

// pagePermit gives the profile's grant at kind and has no condition on the request, as each permit
// the conversion writes has none.
func pagePermit(kind string) string {
	return `permit (principal, action == Action::"use", resource == Profile::"` + pageProfile + `") when { context.decision == "` + kind + `" };`
}

// pageRead is a request that GitHub's table lists, and pageUntyped are two that it does not: the
// same path by HEAD, and the GET / that gh auth status sends.
var (
	pageRead = ghrequest.Request{
		Repositories: []string{"acme/widgets"}, APIHost: true, Host: "api.github.com", Method: "GET", Path: "/repos/acme/widgets/pulls",
	}
	pageUntyped = []ghrequest.Request{
		{Repositories: []string{"acme/widgets"}, APIHost: true, Host: "api.github.com", Method: "HEAD", Path: "/repos/acme/widgets/pulls"},
		{APIHost: true, Host: "api.github.com", Method: "GET", Path: "/"},
	}
)

// TestThePagesPoliciesRefuseRequestsAndKeepTheGrant follows one grant under each example that
// decides requests: the session is given the grant and releases it, a request under that grant is
// refused, and the grant still releases.
//
// Then the same example without its test for a GitHub request, which is the form the guide warns of,
// is committed over the live grant: its next release ends it for good, and the session is given no
// new one.
func TestThePagesPoliciesRefuseRequestsAndKeepTheGrant(t *testing.T) {
	t.Parallel()
	const requestsAlone, orTheGrant = "context.target has method &&\n  ", "!(context.target has method) ||\n    "
	untyped := cedarpolicytest.Policy(t, "no-pull-request-writes-or-untyped")
	typed := cedarpolicytest.Policy(t, "only-pull-request-reads")
	project := cedarpolicytest.Policy(t, "only-one-project")
	automatic := pagePermit(policy.Automatic)
	for _, row := range []struct {
		name, reason     string
		published, bare  []string
		allowed, refused []ghrequest.Request
		why              string
	}{
		{"the forbid on a type or none", "WIDGETS-12 reads the pull requests",
			[]string{automatic, untyped}, []string{automatic, cedarpolicytest.Without(t, untyped, requestsAlone)},
			[]ghrequest.Request{pageRead}, pageUntyped, "forbid"},
		{"the permit of a type", "WIDGETS-12 reads the pull requests",
			[]string{typed}, []string{cedarpolicytest.Without(t, typed, orTheGrant)},
			[]ghrequest.Request{pageRead}, pageUntyped, "none"},
		{"the forbid on other projects, for its own", "WIDGETS-12 reads the pull requests",
			[]string{automatic, project}, []string{automatic, cedarpolicytest.Without(t, project, requestsAlone)},
			append([]ghrequest.Request{pageRead}, pageUntyped...), nil, ""},
		{"the forbid on other projects, for another", "GADGETS-3 reads the pull requests",
			[]string{automatic, project}, []string{automatic, cedarpolicytest.Without(t, project, requestsAlone)},
			nil, append([]ghrequest.Request{pageRead}, pageUntyped...), "forbid"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, source, enrollmentID, key := pageMachine(t, pageRows(t, false, row.published...))
			ask := func() (Request, error) {
				return m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID), signRequest(t, m, key, row.reason, pageProfile), "")
			}
			asked, err := ask()
			if err != nil || asked.GrantID == nil {
				t.Fatalf("the session's request under the published policy = %+v, %v; want a grant at once", asked, err)
			}
			release, err := m.Values(t.Context(), *asked.GrantID, enrollmentID, ReleaseCall{})
			if err != nil || release.Airlock == nil {
				t.Fatalf("the grant's release = %+v, %v; want it behind the airlock", release, err)
			}
			conn, err := m.AirlockConnection(t.Context(), release.Airlock.Names[pageProfile].Slots[GitHubSlot("acme")])
			if err != nil || conn.GrantID != *asked.GrantID {
				t.Fatalf("the connection the release opens = %+v, %v; want grant %s", conn, err, *asked.GrantID)
			}
			for _, req := range row.allowed {
				if out, err := m.DecideGitHubRequest(t.Context(), conn, pageProfile, req); err != nil || !out.Allowed {
					t.Errorf("%s %s = %+v, %v; want it allowed", req.Method, req.Path, out.Refusal, err)
				}
			}
			for _, req := range row.refused {
				if out, err := m.DecideGitHubRequest(t.Context(), conn, pageProfile, req); err != nil || out.Refusal == nil || out.Refusal.Reason != row.why {
					t.Errorf("%s %s = %+v, %v; want it refused, %s", req.Method, req.Path, out, err, row.why)
				}
			}
			if _, err := m.Values(t.Context(), *asked.GrantID, enrollmentID, ReleaseCall{}); err != nil {
				t.Fatalf("the grant's release after its requests were decided = %v; want it to work", err)
			}

			source.commitRows(t, m, pageRows(t, false, row.bare...))
			if _, err := m.Policy.AtHeadRevision(t.Context()); err != nil {
				t.Fatalf("read the bare policy: %v", err)
			}
			if _, err := m.Values(t.Context(), *asked.GrantID, enrollmentID, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) {
				t.Errorf("the grant's release under the bare form = %v; want ErrGrantNotLive", err)
			}
			var ended bool
			if err := m.Store.Pool.QueryRow(t.Context(), `select revoked_at is not null from grants where id=$1`, *asked.GrantID).Scan(&ended); err != nil {
				t.Fatal(err)
			}
			if !ended {
				t.Error("the bare form left the grant's row live; the guide says that it ends the grant")
			}
			if again, err := ask(); err != nil || again.State != "denied" || again.GrantID != nil {
				t.Errorf("the session's request under the bare form = %+v, %v; want it denied", again, err)
			}
		})
	}
}

// TestAnApprovalIsDecidedAsAGrantOfOneSecond: each condition the guide warns of allows the grant it
// is asked about, and still turns the owner's approval of that grant into a denial, since the check
// at an approval asks as a timed grant of one second. The controls are the same grant given at once
// under the same forbid, and the same approval with no forbid.
func TestAnApprovalIsDecidedAsAGrantOfOneSecond(t *testing.T) {
	t.Parallel()
	forbid := func(condition string) string {
		return `forbid (principal, action == Action::"use", resource in Credential::"` + pageApp + `") when { ` + condition + ` };`
	}
	for _, row := range []struct {
		name, condition string
		sign            func(t *testing.T, m *Machine, key *ecdsa.PrivateKey) string
	}{
		{"until the session ends", cedarpolicytest.Condition(t, "`(!context\\.session)`"), func(t *testing.T, m *Machine, key *ecdsa.PrivateKey) string {
			return signRequest(t, m, key, "WIDGETS-12 reads the pull requests", pageProfile)
		}},
		{"for half an hour", cedarpolicytest.Condition(t, "`(context\\.lifetime < [^`]+)`"), func(t *testing.T, m *Machine, key *ecdsa.PrivateKey) string {
			return signJudgeable(t, m, key, "WIDGETS-12 reads the pull requests", 1800, pageProfile)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ask := func(want string, texts ...string) (*Machine, Request) {
				t.Helper()
				m, _, enrollmentID, key := pageMachine(t, pageRows(t, true, texts...))
				asked, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID), row.sign(t, m, key), "")
				if err != nil || asked.State != want {
					t.Fatalf("the session's request under %q = %+v, %v; want it %s", texts, asked, err, want)
				}
				return m, asked
			}
			approve := func(m *Machine, asked Request) Decision {
				t.Helper()
				decided, err := m.ApplyDecision(t.Context(), *asked.RecordID, true, cedarOwner)
				if err != nil {
					t.Fatalf("the owner's approval: %v", err)
				}
				return decided
			}
			ask("granted", pagePermit(policy.Automatic), forbid(row.condition))
			if decided := approve(ask("pending", pagePermit("person"))); decided.State != "granted" {
				t.Fatalf("the owner's approval with no forbid = %+v; want a grant", decided)
			}
			if decided := approve(ask("pending", pagePermit("person"), forbid(row.condition))); decided.State != "denied" || decided.GrantID != "" {
				t.Errorf("the owner's approval under %q = %+v; want it denied", row.condition, decided)
			}
		})
	}
}
