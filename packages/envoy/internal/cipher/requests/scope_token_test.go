package requests_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The fixture's profiles, each a value-token profile behind the github kind unless it says
// otherwise. GITHUB_READ, GITHUB_PR and GITHUB_ISSUES are profiles of SCOPE_APP that differ in
// their permissions alone: GITHUB_PR adds pull_requests, and GITHUB_ISSUES adds issues, which the
// stand-in's installations do not hold, so its cut leaves issues out. GITHUB_ALL is GITHUB_READ in
// the installations form. GITHUB_OTHER is GITHUB_READ of OTHER_APP, another App. GITHUB_TWIN is
// GITHUB_READ of TWIN_APP, another secret whose value names SCOPE_APP's App at the same version
// number but in other bytes. GITHUB_VALUE is GITHUB_ISSUES of VALUE_APP, whose stored value is
// SCOPE_APP's own and which is behind no kind, so its release hands the session the token itself.
const (
	scopeSource = "SCOPE_APP"
	scopeTarget = "https://github.com/" + standInOwner
)

var scopeProfiles = policytest.KindsFile(
	`{"name": "GITHUB_READ", "source": "SCOPE_APP", "github": {"accounts": ["acme", "ada"], "permissions": {"contents": "read", "metadata": "read"}, "value": "token"}}`,
	`{"name": "GITHUB_PR", "source": "SCOPE_APP", "github": {"accounts": ["acme", "ada"], "permissions": {"contents": "read", "metadata": "read", "pull_requests": "read"}, "value": "token"}}`,
	`{"name": "GITHUB_ISSUES", "source": "SCOPE_APP", "github": {"accounts": ["acme", "ada"], "permissions": {"contents": "read", "issues": "read", "metadata": "read"}, "value": "token"}}`,
	`{"name": "GITHUB_ALL", "source": "SCOPE_APP", "github": {"accounts": ["acme", "ada"], "permissions": {"contents": "read", "metadata": "read"}}}`,
	`{"name": "GITHUB_OTHER", "source": "OTHER_APP", "github": {"accounts": ["acme", "ada"], "permissions": {"contents": "read", "metadata": "read"}, "value": "token"}}`,
	`{"name": "GITHUB_TWIN", "source": "TWIN_APP", "github": {"accounts": ["acme", "ada"], "permissions": {"contents": "read", "metadata": "read"}, "value": "token"}}`,
	`{"name": "GITHUB_VALUE", "source": "VALUE_APP", "github": {"accounts": ["acme", "ada"], "permissions": {"contents": "read", "issues": "read", "metadata": "read"}, "value": "token"}}`,
)

// If this test fails because it is brittle, delete it.
func TestAirlockReleaseNamesEachGitHubSlotsInstallation(t *testing.T) {
	t.Parallel()
	f := newScopeFixture(t, false)
	standIn := secrets.TokenScope{Account: standInOwner, InstallationID: 42}
	other := secrets.TokenScope{Account: otherOwner, InstallationID: 41}
	for _, row := range []struct {
		name, target string
		want         map[string]secrets.TokenScope
	}{
		{"GITHUB_ALL", "", map[string]secrets.TokenScope{requests.GitHubSlot(standInOwner): standIn, requests.GitHubSlot(otherOwner): other}},
		{"GITHUB_ALL", scopeTarget + "/" + standInRepository, map[string]secrets.TokenScope{requests.GitHubSlot(standInOwner): standIn}},
		{"GITHUB_READ", scopeTarget + "/" + standInRepository, map[string]secrets.TokenScope{requests.SlotValue: standIn}},
	} {
		grant, _ := f.grant(t, row.name, row.target)
		values, _, err := f.AirlockValues(t.Context(), grant)
		if err != nil {
			t.Fatalf("AirlockValues for %s at %q: %v", row.name, row.target, err)
		}
		value := values[row.name]
		if !maps.Equal(value.GitHubScopes, row.want) || len(value.Slots) != len(row.want) {
			t.Fatalf("%s at %q has %d slot(s) and metadata %v; want exactly %v", row.name, row.target, len(value.Slots), value.GitHubScopes, row.want)
		}
		for slot := range row.want {
			if value.Slots[slot] == "" {
				t.Errorf("%s at %q has metadata for %s but no token", row.name, row.target, slot)
			}
		}
	}
}

// scopeAppValue is a github-app secret's stored value naming the App appID and the test binary's
// App key, which the minter signs its App JWT with, indented by indent ("" for none): another
// indent writes the same fields in other bytes.
func scopeAppValue(t *testing.T, appID, indent string) string {
	t.Helper()
	_, pemText := githubtest.Key(t)
	fields := map[string]string{"app_id": appID, "private_key": pemText}
	value, err := json.Marshal(fields)
	if indent != "" {
		value, err = json.MarshalIndent(fields, "", indent)
	}
	if err != nil {
		t.Fatalf("encode the github-app secret: %v", err)
	}
	return string(value)
}

// numberedVersions is the fixture's store: the memory store, with each secret's value versions
// numbered from 1 in its listings, as Secret Manager numbers a secret's versions, where the memory
// store counts once across every secret. So two secrets each list a version 1, and a version tells
// no two secrets' values apart. With unversioned, its listings name no version at all, as a store
// that keeps none, where a reread of a name is the one sign that its value may be new.
type numberedVersions struct {
	*memory.Store
	unversioned bool

	mu      sync.Mutex
	numbers map[string]map[string]string
}

func (s *numberedVersions) number(listing secretstore.Listing) secretstore.Listing {
	if listing.Version == "" {
		return listing
	}
	if s.unversioned {
		listing.Version = ""
		return listing
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	numbered := s.numbers[listing.ID]
	if numbered == nil {
		numbered = map[string]string{}
		s.numbers[listing.ID] = numbered
	}
	number, seen := numbered[listing.Version]
	if !seen {
		number = strconv.Itoa(len(numbered) + 1)
		numbered[listing.Version] = number
	}
	listing.Version = number
	return listing
}

func (s *numberedVersions) List(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, error) {
	listings, err := s.Store.List(ctx, prefix, opts)
	for i := range listings {
		listings[i] = s.number(listings[i])
	}
	return listings, err
}

func (s *numberedVersions) Describe(ctx context.Context, id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	listing, err := s.Store.Describe(ctx, id, opts)
	return s.number(listing), err
}

// scopeFixture is a broker on a database of its own, its github-app minter and give-back aimed at
// the stand-in, installed on ada and acme and minting a token of its own for every token request.
// Every secret is of checkOperator at agent tier, so each session of theirs is granted at once.
type scopeFixture struct {
	*requests.Machine
	store   *numberedVersions
	service *proxyrulestest.Service
	stand   *proxyrulestest.GitHubStand
	// confirms counts the machine's asks whether GitHub still honours a token it refused, and
	// confirmed is the installation the last ask named.
	confirms, confirmed atomic.Int64
	// logs is what the minter writes (secrets.GitHubApp.Log), and limitChecks, when set, has the
	// stand-in refuse every ask whether a token still works for a secondary rate limit.
	logs        logtest.Buffer
	limitChecks atomic.Bool

	mu sync.Mutex
	// gate, when set, holds every token request until it is closed, and confirmGate every ask
	// whether a token still works.
	gate, confirmGate chan struct{}
}

func newScopeFixture(t *testing.T, unversioned bool) *scopeFixture {
	t.Helper()
	st := storetest.Open(t)
	appSecret := func(name, value string, proxied bool) memory.Secret {
		secret := policytest.TypeSecret(name, checkOperator, policy.TierAgent, policy.TypeGitHubApp, value)
		if proxied {
			secret = policytest.Proxied(secret, "github")
		}
		return secret
	}
	scopeValue := scopeAppValue(t, "123456", "")
	f := &scopeFixture{store: &numberedVersions{Store: memory.New(
		appSecret(scopeSource, scopeValue, true),
		appSecret("OTHER_APP", scopeAppValue(t, "654321", ""), true),
		appSecret("TWIN_APP", scopeAppValue(t, "123456", "\t"), true),
		appSecret("VALUE_APP", scopeValue, false),
	), unversioned: unversioned, numbers: map[string]map[string]string{}}}
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(service.Close)
	f.service = service
	stand := proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: map[string]int64{standInOwner: 42, otherOwner: 41}, DistinctTokens: true})
	f.stand = stand
	service.AnswerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		if isTokenRequest(seen) {
			f.mu.Lock()
			gate := f.gate
			f.mu.Unlock()
			if gate != nil {
				<-gate
			}
		}
		if f.limitChecks.Load() && seen.Method == http.MethodGet && seen.Path == "/installation/repositories" {
			w.Header().Set("Retry-After", "60")
			w.Header().Set("X-Ratelimit-Resource", "core")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`))
			return true
		}
		return stand.Answer(w, r, seen)
	})
	app := secrets.GitHubApp{Base: service.URL(), Log: slog.New(slog.NewJSONHandler(&f.logs, nil))}
	f.Machine = &requests.Machine{
		Store:      st,
		Policy:     policytest.BoundProfiled(t, f.store, st, scopeProfiles),
		Secrets:    f.store,
		PendingTTL: 12 * time.Hour,
		Audience:   checkAudience,
		Skew:       time.Minute,
		Replay:     replayer(st),
		Minters:    map[string]requests.TypeMinter{policy.TypeGitHubApp: {Mint: app.Mint, Metadata: app.Metadata}},
		GiveBacks:  map[string]requests.GiveBack{policy.TypeGitHubApp: app.GiveBack},
		ScopeTokenCheck: func(ctx context.Context, token string, installationID int64, appID string) (bool, error) {
			f.confirms.Add(1)
			f.confirmed.Store(installationID)
			f.mu.Lock()
			gate := f.confirmGate
			f.mu.Unlock()
			if gate != nil {
				<-gate
			}
			return app.TokenLive(ctx, token, installationID, appID)
		},
	}
	f.Chain = requests.NewChainVerifier(st, checkAudience, time.Minute, f.Policy)
	return f
}

// grant asks for name, narrowed to target, as a new session of checkOperator, and answers the
// grant it is granted at once and that session.
func (f *scopeFixture) grant(t *testing.T, name, target string) (grantID, enrollmentID string) {
	t.Helper()
	enrollmentID, key := ciphertest.InsertSession(t, f.Store.Pool, checkOperator)
	var locations []string
	if target != "" {
		locations = []string{target}
	}
	signed, err := record.Sign(key, checkAudience, []record.AuthorizationDetail{{
		Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}, Locations: locations,
	}}, "read a repository", "", nil, time.Now())
	if err != nil {
		t.Fatalf("sign the request object: %v", err)
	}
	request, err := f.Create(t.Context(), fixturePrincipal(t, f.Machine, enrollmentID), signed, "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create(%s, %s) = %+v, %v; want a grant at once", name, target, request, err)
	}
	return *request.GrantID, enrollmentID
}

// token is the token the proxy's release of grantID (AirlockValues) answers for name's one value
// slot: what the proxy swaps in for the grant's placeholder.
func (f *scopeFixture) token(t *testing.T, grantID, name string) string {
	t.Helper()
	values, _, err := f.AirlockValues(t.Context(), grantID)
	if err != nil {
		t.Fatalf("AirlockValues(%s): %v", name, err)
	}
	token := values[name].Slots[requests.SlotValue]
	if token == "" {
		t.Fatalf("the proxy's release of %s answers the slots %v; want the token in its value slot", name, values[name].Slots)
	}
	return token
}

// mints is how many token requests the stand-in has been sent: one for each token GitHub minted.
func (f *scopeFixture) mints() int {
	minted := 0
	for _, seen := range f.service.Requests() {
		if isTokenRequest(seen) {
			minted++
		}
	}
	return minted
}

func (f *scopeFixture) revoked() []string {
	var given []string
	for _, seen := range f.service.Requests() {
		if seen.Method == http.MethodDelete && seen.Path == "/installation/token" {
			given = append(given, strings.TrimPrefix(seen.Header.Get("Authorization"), "Bearer "))
		}
	}
	return given
}

// live reports whether the stand-in still honours token: a read of ada's repository with it, which
// every token of these rows reaches, is answered 401 only for a token given back.
func (f *scopeFixture) live(t *testing.T, token string) bool {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, f.service.URL()+"/repos/"+standInOwner+"/"+standInRepository, nil)
	if err != nil {
		t.Fatalf("build the read: %v", err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	answer, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("read with a minted token: %v", err)
	}
	_ = answer.Body.Close()
	return answer.StatusCode != http.StatusUnauthorized
}

// holdTokens holds every token request from here on until the gate it answers is closed.
func (f *scopeFixture) holdTokens() chan struct{} {
	gate := make(chan struct{})
	f.mu.Lock()
	f.gate = gate
	f.mu.Unlock()
	return gate
}

type countingReader struct {
	secretstore.Reader
	reads atomic.Int64
}

func (r *countingReader) Read(ctx context.Context, source string, opts secretstore.ReadOptions) (string, error) {
	r.reads.Add(1)
	return r.Reader.Read(ctx, source, opts)
}

// revokingReader revokes the grant revoke names, once, at the first store read made through it:
// a release reads its stored value after its release checks passed and before it takes its token
// and writes its grant.used row, so the grant ends while the release runs.
type revokingReader struct {
	secretstore.Reader
	once   sync.Once
	revoke func()
}

func (r *revokingReader) Read(ctx context.Context, source string, opts secretstore.ReadOptions) (string, error) {
	r.once.Do(r.revoke)
	return r.Reader.Read(ctx, source, opts)
}

// TestAScopeTokenIsSharedOnlyWhereEveryPartOfItsScopeIsTheSame: two grants of one scope are served
// one token, and a grant whose scope differs in any one part from the scope a token was minted for
// is minted a token of its own: another App, another secret's value that names the same App at the
// same version number, another account, other permissions, other repositories, and a new version
// of the stored value. A release of the installations form, whose value holds a token for each
// account, mints its own token while the scope's token is held.
//
// The named reverts: drop any one of the four parts from what a scope's token is held under (the
// stored value's own bytes, the account, the repositories, the permissions), and that part's rows
// are served the token of the scope they differ from; key the value by the App it names and the
// version the policy lists, and the other secret's value is served SCOPE_APP's token.
func TestAScopeTokenIsSharedOnlyWhereEveryPartOfItsScopeIsTheSame(t *testing.T) {
	t.Parallel()
	f := newScopeFixture(t, false)
	scope, _ := f.grant(t, "GITHUB_READ", scopeTarget)
	scopeToken := f.token(t, scope, "GITHUB_READ")
	again, _ := f.grant(t, "GITHUB_READ", scopeTarget)
	if token := f.token(t, again, "GITHUB_READ"); token != scopeToken || f.mints() != 1 {
		t.Fatalf("a second grant of one scope was served another token, or minted: %d mints; want the scope's one token", f.mints())
	}
	if f.Policy.Get().ValueVersion("GITHUB_TWIN") != f.Policy.Get().ValueVersion("GITHUB_READ") {
		t.Fatalf("GITHUB_TWIN lists version %q and GITHUB_READ %q; want one number, which tells the two values apart by nothing", f.Policy.Get().ValueVersion("GITHUB_TWIN"), f.Policy.Get().ValueVersion("GITHUB_READ"))
	}
	for _, row := range []struct{ part, name, target string }{
		{"the App", "GITHUB_OTHER", scopeTarget},
		{"the secret whose value names the App", "GITHUB_TWIN", scopeTarget},
		{"the account", "GITHUB_READ", "https://github.com/" + otherOwner},
		{"the permissions", "GITHUB_PR", scopeTarget},
		{"the repositories", "GITHUB_READ", scopeTarget + "/" + standInRepository},
	} {
		minted := f.mints()
		grantID, _ := f.grant(t, row.name, row.target)
		if token := f.token(t, grantID, row.name); token == scopeToken || f.mints() != minted+1 {
			t.Errorf("a scope that differs in %s was served the scope's token, or minted %d tokens; want one token of its own", row.part, f.mints()-minted)
		}
	}

	versioned := f.Policy.Get().ValueVersion("GITHUB_READ")
	source, held := f.store.Get(policytest.ID(scopeSource))
	if !held {
		t.Fatalf("the store holds no %s", scopeSource)
	}
	source.Value = scopeAppValue(t, "123456", "  ")
	f.store.Put(source)
	if err := f.Policy.Refresh(t.Context()); err != nil {
		t.Fatalf("read the new value: %v", err)
	}
	if moved := f.Policy.Get().ValueVersion("GITHUB_READ"); moved == versioned {
		t.Fatalf("the new value left GITHUB_READ's value version at %q", moved)
	}
	minted := f.mints()
	newer, _ := f.grant(t, "GITHUB_READ", scopeTarget)
	newerToken := f.token(t, newer, "GITHUB_READ")
	if newerToken == scopeToken || f.mints() != minted+1 {
		t.Errorf("a release of a new version of the value was served the old version's token, or minted %d tokens; want one token of its own", f.mints()-minted)
	}

	minted = f.mints()
	installations, _ := f.grant(t, "GITHUB_ALL", scopeTarget)
	values, _, err := f.AirlockValues(t.Context(), installations)
	if err != nil {
		t.Fatalf("AirlockValues(GITHUB_ALL): %v", err)
	}
	if token := values["GITHUB_ALL"].Slots[requests.GitHubSlot(standInOwner)]; token == "" || token == newerToken || f.mints() != minted+1 {
		t.Errorf("the installations form was answered the slots %v after %d mints; want ada's own token, minted for it", values["GITHUB_ALL"].Slots, f.mints()-minted)
	}
}

// TestAScopeTokenIsNotGivenBackWhenAReleaseServedItFails: a release served the scope's token whose
// grant is revoked while it runs fails at its grant.used row (ErrGrantNotLive) and hands nothing
// over, and gives back nothing it did not mint alone: GitHub is asked to revoke no token, and the
// other grant's next release is served that same token, which GitHub still honours.
//
// The named revert: give back each minted value of a failed release, the scope's token among them,
// and GitHub revokes the token the other grant's calls carry.
func TestAScopeTokenIsNotGivenBackWhenAReleaseServedItFails(t *testing.T) {
	t.Parallel()
	f := newScopeFixture(t, false)
	holding, _ := f.grant(t, "GITHUB_READ", scopeTarget)
	token := f.token(t, holding, "GITHUB_READ")
	failing, _ := f.grant(t, "GITHUB_READ", scopeTarget)
	f.Secrets = &revokingReader{Reader: f.store, revoke: func() {
		if _, err := f.Store.Pool.Exec(context.Background(), `update grants set revoked_at = now(), revoked_by = 'scope-token-test' where id = $1`, failing); err != nil {
			t.Errorf("revoke the failing grant: %v", err)
		}
	}}
	if _, _, err := f.AirlockValues(t.Context(), failing); !errors.Is(err, requests.ErrGrantNotLive) {
		t.Fatalf("the release of a grant revoked during it answered %v; want ErrGrantNotLive", err)
	}
	f.Secrets = f.store
	f.WaitGiveBacks()
	if given := f.revoked(); len(given) != 0 {
		t.Errorf("the failed release gave back %d tokens; want none, since the token it was served is the scope's", len(given))
	}
	if !f.live(t, token) {
		t.Errorf("GitHub no longer honours the scope's token")
	}
	if again := f.token(t, holding, "GITHUB_READ"); again != token || f.mints() != 1 {
		t.Errorf("the other grant's next release was served another token, or the scope was minted again (%d mints); want the scope's one token", f.mints())
	}
}

// TestAReleaseMintsNothingAndAnswersTheSameInAWarmScope: a session's release behind the airlock
// mints nothing, whether or not the broker holds a token of its scope, and answers the same in
// both: the one value slot, which it hands a placeholder for and never the token, and the entry the
// cut of the profile's permissions left out, which the first release alone logs. The proxy's read
// mints the scope's token. A release of the same scope's value outside the airlock, which hands the
// session the token itself, mints a token of its own. Nothing is given back to GitHub: the scope's
// token is one other releases hold, and the session holds the other.
//
// The named revert: mint for a release behind the airlock, and the first release mints; serve a
// release outside the airlock from the scope's token, and the session is handed the token the proxy
// swaps in.
func TestAReleaseMintsNothingAndAnswersTheSameInAWarmScope(t *testing.T) {
	t.Parallel()
	f := newScopeFixture(t, false)
	wantLeftOut := map[string]map[string][]string{"GITHUB_ISSUES": {standInOwner: {"issues"}}}
	said := &logtest.Recorder{}
	f.Log = slog.New(said)
	var placeholders []string
	var token string
	for i, scope := range []string{"cold", "warm"} {
		grantID, enrollmentID := f.grant(t, "GITHUB_ISSUES", scopeTarget+"/"+standInRepository)
		release, err := f.Values(t.Context(), grantID, enrollmentID, requests.ReleaseCall{})
		if err != nil {
			t.Fatalf("the release in a %s scope: %v", scope, err)
		}
		if f.mints() != i {
			t.Fatalf("after the release in a %s scope the stand-in minted %d tokens; want %d, the proxy's reads' alone", scope, f.mints(), i)
		}
		if _, inline := release.Values["GITHUB_ISSUES"]; inline || release.Airlock == nil {
			t.Fatalf("the release in a %s scope handed GITHUB_ISSUES over itself or named nothing behind the proxy: %+v", scope, release)
		}
		slots := release.Airlock.Names["GITHUB_ISSUES"].Slots
		if got := slices.Sorted(maps.Keys(slots)); !slices.Equal(got, []string{requests.SlotValue}) {
			t.Errorf("the release in a %s scope names the slots %v; want the one value slot", scope, got)
		}
		if !reflect.DeepEqual(release.GitHubLeftOut, wantLeftOut) {
			t.Errorf("the release in a %s scope says the cut left out %v; want %v", scope, release.GitHubLeftOut, wantLeftOut)
		}
		lines := 0
		for _, line := range said.Records() {
			if line.Message == requests.ProfilePermissionLeftOutMessage {
				lines++
			}
		}
		if lines != 1 {
			t.Errorf("the log says %d times by the release in a %s scope that the cut left an entry out; want once, at the first release", lines, scope)
		}
		placeholders = append(placeholders, slots[requests.SlotValue])
		token = f.token(t, grantID, "GITHUB_ISSUES")
	}
	if placeholders[1] == "" || placeholders[1] == token || placeholders[1] == placeholders[0] {
		t.Errorf("the release in the warm scope handed the placeholder %q beside the first release's %q; want one of its own, which is no token", placeholders[1], placeholders[0])
	}

	grantID, enrollmentID := f.grant(t, "GITHUB_VALUE", scopeTarget)
	release, err := f.Values(t.Context(), grantID, enrollmentID, requests.ReleaseCall{})
	if err != nil {
		t.Fatalf("the release outside the airlock: %v", err)
	}
	handed := release.Values["GITHUB_VALUE"]
	if handed == "" || handed == token || f.mints() != 2 {
		t.Errorf("the release outside the airlock handed the session the scope's token, or none, after %d mints; want a token minted for it alone", f.mints())
	}
	f.WaitGiveBacks()
	if given := f.revoked(); len(given) != 0 {
		t.Errorf("the releases gave back %d tokens; want none", len(given))
	}
	if !f.live(t, handed) || !f.live(t, token) {
		t.Errorf("GitHub no longer honours the session's token or the scope's")
	}
}

// onScopeClock sets clk as f's clock and gives f a policy of the fixture's profiles on the same
// clock, with a chain verifier that reads it, as cmd/cipherd gives the machine and its Current one
// clock: a release's age bound (requests.PolicyAgeLimit) reads the policy's full validation on clk.
// The new policy's first load finds the fixture's revision unchanged and only validates it, at
// clk's time.
func (f *scopeFixture) onScopeClock(t *testing.T, clk *clocktest.Fake) {
	t.Helper()
	f.Clock = clk
	loader := policytest.Loader(f.store)
	loader.Profiles = policytest.Profiles(t, scopeProfiles)
	f.Policy = policytest.Bound(t, loader, f.Store, clk)
	f.Chain = requests.NewChainVerifier(f.Store, checkAudience, time.Minute, f.Policy)
}

// revalidate has f's policy load again on its clock, as the broker's background reload does, so a
// release after a move of the clock past requests.PolicyAgeLimit rests on a validation younger
// than that bound.
func (f *scopeFixture) revalidate(t *testing.T) {
	t.Helper()
	if err := f.Policy.Refresh(t.Context()); err != nil {
		t.Fatalf("policy refresh: %v", err)
	}
}

// TestAScopeTokenIsMintedAgainOnceFiveMinutesBeforeItEnds: the scope's token is served while at
// least five minutes of it are left, the margin within which the proxy reads a grant again, and
// minted again once less is left, once for all the grants whose releases want it then: five
// releases that arrive while the new token is being minted wait for that one mint.
//
// The named reverts: mint at a smaller margin, and the release five minutes and a second before the
// token ends mints nothing where the proxy would have read it again; mint for each release that
// finds no live token, and the five releases mint five tokens.
// If this test fails because it is brittle, delete it.
func TestAScopeTokenIsMintedAgainOnceFiveMinutesBeforeItEnds(t *testing.T) {
	t.Parallel()
	f := newScopeFixture(t, false)
	clock := clocktest.New(time.Now())
	f.onScopeClock(t, clock)
	grants := make([]string, 5)
	for i := range grants {
		grants[i], _ = f.grant(t, "GITHUB_READ", scopeTarget)
	}
	values, _, err := f.AirlockValues(t.Context(), grants[0])
	if err != nil {
		t.Fatalf("AirlockValues: %v", err)
	}
	first, ends := values["GITHUB_READ"].Slots[requests.SlotValue], values["GITHUB_READ"].Expires
	if first == "" || ends.IsZero() {
		t.Fatalf("the first release answered %+v; want a token and when it ends", values["GITHUB_READ"])
	}

	clock.Set(ends.Add(-5*time.Minute - time.Second))
	f.revalidate(t)
	if token := f.token(t, grants[1], "GITHUB_READ"); token != first || f.mints() != 1 {
		t.Fatalf("a release five minutes and a second before the token ends was served another token, or minted (%d mints); want the scope's token", f.mints())
	}

	clock.Set(ends.Add(-5*time.Minute + time.Second))
	reads := &countingReader{Reader: f.store}
	f.Secrets = reads
	gate := f.holdTokens()
	tokens := make([]string, len(grants))
	errs := make([]error, len(grants))
	var releases sync.WaitGroup
	for i, grantID := range grants {
		releases.Go(func() {
			values, _, err := f.AirlockValues(t.Context(), grantID)
			tokens[i], errs[i] = values["GITHUB_READ"].Slots[requests.SlotValue], err
		})
	}
	testwait.Until(t, "every release to read its stored value", func() (int64, bool) {
		read := reads.reads.Load()
		return read, read >= int64(len(grants))
	})
	close(gate)
	releases.Wait()
	for i, token := range tokens {
		if errs[i] != nil || token == "" || token == first || token != tokens[0] {
			t.Errorf("release %d answered %v after the margin; want the one new token every release shares", i+1, errs[i])
		}
	}
	if f.mints() != 2 {
		t.Errorf("five releases within five minutes of the token's end minted %d tokens over the row; want two, the first and its one renewal", f.mints())
	}
}

// TestAScopeMintARereadDroppedIsGivenBack: the proxy's read of a grant starts its scope's mint, and
// while GitHub is still answering, a reread drops the name and the grant is revoked. The token that
// mint answers may be of the value as it stood before the reread, so it is not held for the scope,
// and the read whose grant ended hands it to nobody: it is given back to GitHub as any value a
// failed release minted. The next release of the scope mints anew.
//
// The named revert: mark every token a release minted for its scope as one other releases hold,
// and the dropped mint's token is never revoked.
// If this test fails because it is brittle, delete it.
func TestAScopeMintARereadDroppedIsGivenBack(t *testing.T) {
	t.Parallel()
	f := newScopeFixture(t, false)
	grantID, _ := f.grant(t, "GITHUB_READ", scopeTarget)
	gate := f.holdTokens()
	read := make(chan error, 1)
	go func() {
		_, _, err := f.AirlockValues(t.Context(), grantID)
		read <- err
	}()
	testwait.Until(t, "the read's token request to reach GitHub", func() (int, bool) {
		minted := f.mints()
		return minted, minted >= 1
	})
	f.DropScopeTokens("GITHUB_READ")
	if _, err := f.Store.Pool.Exec(t.Context(), `update grants set revoked_at = now(), revoked_by = 'scope-token-test' where id = $1`, grantID); err != nil {
		t.Fatalf("revoke the grant: %v", err)
	}
	close(gate)
	if err := <-read; !errors.Is(err, requests.ErrGrantNotLive) {
		t.Fatalf("the read of a grant revoked during its mint answered %v; want ErrGrantNotLive", err)
	}
	f.WaitGiveBacks()
	given := f.revoked()
	if len(given) != 1 || f.live(t, given[0]) {
		t.Fatalf("the read whose mint a reread dropped gave back %d tokens; want its one token, revoked", len(given))
	}
	next, _ := f.grant(t, "GITHUB_READ", scopeTarget)
	if token := f.token(t, next, "GITHUB_READ"); token == given[0] || f.mints() != 2 {
		t.Errorf("the next release was served the dropped mint's token, or minted %d tokens over the row; want a new token", f.mints())
	}
}

// TestTwentyRefusalsOfAnEndedScopeTokenConfirmOnceAndMintOnce: GitHub ends every token of the
// installation, as an uninstall and install again does, and twenty calls of the scope's token are
// refused together. The broker asks GitHub once whether the token still works, held open until
// all twenty have reported, drops the scope's token when GitHub answers 401, and the next release
// of the scope mints one new token, which GitHub honours.
//
// The named reverts: drop nothing, and the next release is served the ended token; confirm for
// each refusal rather than once for the scope, and the twenty refusals ask GitHub more than once.
// If this test fails because it is brittle, delete it.
func TestTwentyRefusalsOfAnEndedScopeTokenConfirmOnceAndMintOnce(t *testing.T) {
	t.Parallel()
	f := newScopeFixture(t, false)
	start := time.Now()
	clock := clocktest.New(start)
	f.Clock = clock
	grantID, _ := f.grant(t, "GITHUB_READ", scopeTarget)
	ended := f.token(t, grantID, "GITHUB_READ")
	clock.Set(start.Add(requests.MintedGrace))
	f.stand.EndTokens()
	gate := make(chan struct{})
	f.mu.Lock()
	f.confirmGate = gate
	f.mu.Unlock()
	var started atomic.Int64
	dropped := make([][]string, 20)
	var refusals sync.WaitGroup
	for i := range dropped {
		refusals.Go(func() {
			started.Add(1)
			dropped[i] = f.ScopeTokenRefused(t.Context(), ended)
		})
	}
	testwait.Until(t, "all twenty refusals to start and the first to ask GitHub", func() (int64, bool) {
		return started.Load(), started.Load() == 20 && f.confirms.Load() >= 1
	})
	close(gate)
	refusals.Wait()
	if got := f.confirms.Load(); got != 1 {
		t.Errorf("twenty refusals of one scope's token asked GitHub %d times; want once", got)
	}
	answered := 0
	for _, names := range dropped {
		if slices.Contains(names, "GITHUB_READ") {
			answered++
		}
	}
	if answered != 1 {
		t.Errorf("%d refusals answered GITHUB_READ among the names they dropped: %v; want the one that asked GitHub", answered, dropped)
	}
	if token := f.token(t, grantID, "GITHUB_READ"); token == ended || f.mints() != 2 || !f.live(t, token) {
		t.Errorf("the release after the drop was served the ended token, or minted %d tokens over the row, or one GitHub does not honour; want one new live token", f.mints())
	}
}

// TestARefusalOfAScopeTokenGitHubStillHonoursDropsNothing: a refusal of the scope's token within
// MintedGrace of its mint asks GitHub nothing, since GitHub may refuse a token it minted moments
// ago. After that, GitHub refuses a call that carried the token for a reason of the call's own and
// answers the broker's confirm 200, so nothing is dropped and the next release is served the same
// token; a second refusal within ConfirmAgainAfter asks GitHub nothing. Once ConfirmAgainAfter has
// passed, a confirm that gets no answer drops nothing either. Once it has passed again and GitHub
// has ended the token, the next refusal asks GitHub again and drops it. Each confirm names the
// installation the token was minted on. The check counter counts each of the three confirms, each a
// call to GitHub, by its result.
//
// The named reverts: drop on GitHub's 401 without the confirm, and the token GitHub still honours
// is dropped and minted again; confirm a token as soon as it is minted, and the first refusal asks
// GitHub; trust a confirm forever, and the token GitHub ended later is never dropped; count no
// confirm, and the counter serves no sample; name no installation, and the confirm names 0.
// If this test fails because it is brittle, delete it.
func TestARefusalOfAScopeTokenGitHubStillHonoursDropsNothing(t *testing.T) {
	t.Parallel()
	f := newScopeFixture(t, false)
	registry := metrics.New()
	f.ScopeTokenChecks = requests.NewScopeTokenChecks(registry)
	start := time.Now()
	clock := clocktest.New(start)
	f.Clock = clock
	grantID, _ := f.grant(t, "GITHUB_READ", scopeTarget)
	token := f.token(t, grantID, "GITHUB_READ")
	if names := f.ScopeTokenRefused(t.Context(), token); names != nil || f.confirms.Load() != 0 {
		t.Errorf("a refusal of a token minted moments ago dropped %v after %d asks of GitHub; want nothing and none", names, f.confirms.Load())
	}
	clock.Set(start.Add(requests.MintedGrace))
	for range 2 {
		if names := f.ScopeTokenRefused(t.Context(), token); names != nil {
			t.Errorf("a refusal of a token GitHub honours dropped %v; want nothing", names)
		}
	}
	if got := f.confirms.Load(); got != 1 || f.confirmed.Load() != 42 {
		t.Errorf("two refusals within a minute asked GitHub %d times, naming installation %d; want once, naming ada's 42", got, f.confirmed.Load())
	}
	if again := f.token(t, grantID, "GITHUB_READ"); again != token || f.mints() != 1 {
		t.Errorf("the release after the refusal was served another token, or minted %d tokens; want the scope's one token", f.mints())
	}
	clock.Set(start.Add(requests.MintedGrace + requests.ConfirmAgainAfter))
	unanswered, cancel := context.WithCancel(t.Context())
	cancel()
	if names := f.ScopeTokenRefused(unanswered, token); names != nil || f.confirms.Load() != 2 {
		t.Errorf("a refusal whose confirm got no answer dropped %v after %d asks of GitHub; want nothing after two", names, f.confirms.Load())
	}
	clock.Set(start.Add(requests.MintedGrace + 2*requests.ConfirmAgainAfter))
	f.stand.EndTokens()
	if names := f.ScopeTokenRefused(t.Context(), token); !slices.Contains(names, "GITHUB_READ") || f.confirms.Load() != 3 {
		t.Errorf("a refusal after the confirm's minute of a token GitHub ended dropped %v after %d asks of GitHub; want GITHUB_READ after three", names, f.confirms.Load())
	}

	recorder := httptest.NewRecorder()
	registry.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	var samples []string
	for line := range strings.Lines(recorder.Body.String()) {
		if strings.HasPrefix(line, "broker_scope_token_checks_total{") {
			samples = append(samples, strings.TrimSuffix(line, "\n"))
		}
	}
	slices.Sort(samples)
	want := []string{
		`broker_scope_token_checks_total{result="ended"} 1`,
		`broker_scope_token_checks_total{result="error"} 1`,
		`broker_scope_token_checks_total{result="live"} 1`,
	}
	if !slices.Equal(samples, want) {
		t.Errorf("the check counter serves %q; want %q", samples, want)
	}
}

// TestTheCheckOfAScopeTokenGitHubRefusesForARateNamesItsApp: GitHub refuses a call that carried a
// scope's token, and then refuses the broker's ask whether the token still works for a secondary
// rate limit. The ask's github_quota_refusal line names the installation the token was minted on
// and the App that minted it, so a count of refusals by App counts it under that App. Nothing is
// dropped. The named revert: the check names no App.
func TestTheCheckOfAScopeTokenGitHubRefusesForARateNamesItsApp(t *testing.T) {
	t.Parallel()
	f := newScopeFixture(t, false)
	start := time.Now()
	clock := clocktest.New(start)
	f.Clock = clock
	grantID, _ := f.grant(t, "GITHUB_READ", scopeTarget)
	token := f.token(t, grantID, "GITHUB_READ")
	clock.Set(start.Add(requests.MintedGrace))
	f.limitChecks.Store(true)
	if names := f.ScopeTokenRefused(t.Context(), token); names != nil || f.confirms.Load() != 1 {
		t.Fatalf("a refusal whose check GitHub refused for a rate dropped %v after %d asks of GitHub; want nothing after one", names, f.confirms.Load())
	}
	var refusals []map[string]any
	for _, line := range logtest.JSONLines(t, f.logs.String()) {
		if line["msg"] == "github_quota_refusal" {
			refusals = append(refusals, line)
		}
	}
	if len(refusals) != 1 || refusals[0]["installation"] != "42" || refusals[0]["app"] != "123456" || refusals[0]["class"] != "secondary" {
		t.Fatalf("the check wrote the refusal lines %v; want one secondary refusal of installation 42 naming the App 123456", refusals)
	}
}
