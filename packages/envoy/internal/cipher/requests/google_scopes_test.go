package requests

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAScopesTagChangeEndsTheGrantsDecidedUnderTheOldScopes: a google-service-account secret's
// scopes tag is what its minted token may do, so a grant decided under one scopes tag does not
// release a token minted under another. The secret by its own name, and a profile of it with no
// google block of its own, which mints under its source's tag, are each granted under
// devstorage.read_only and released once through the real minter against a stand-in of IAM's
// generateAccessToken, which records the scopes each mint asked for; the source's tag is then
// widened to cloud-platform, and the next release of the same grant ends it (ErrGrantNotLive)
// with no mint at all. The controls: a profile with a google block of its own, whose scopes are
// its entry's and not the tag's, mints under the widened tag at its own scope, the grant live;
// and the first release of each grant mints at the scope it was decided under.
func TestAScopesTagChangeEndsTheGrantsDecidedUnderTheOldScopes(t *testing.T) {
	t.Parallel()
	const (
		account  = "robot-1@acme-deployment.iam.gserviceaccount.com"
		readOnly = "https://www.googleapis.com/auth/devstorage.read_only"
		bigquery = "https://www.googleapis.com/auth/bigquery"
	)
	for _, c := range []struct {
		name, profiles, asked, sourceScopes string
		// firstScopes is the scope the first release mints at; live is whether the grant
		// outlives the tag's change, and then secondScopes is the scope its next release mints at.
		firstScopes  []string
		live         bool
		secondScopes []string
	}{
		{"the source by its own name", "", "GCP_FLEET", "devstorage.read_only", []string{readOnly}, false, nil},
		{"a profile with no google block", `{"name": "GCP_FLEET_READ", "source": "GCP_FLEET"}`, "GCP_FLEET_READ", "devstorage.read_only", []string{readOnly}, false, nil},
		{"the control: a profile with a google block", `{"name": "GCP_FLEET_BIGQUERY", "source": "GCP_FLEET", "google": {"scopes": ["bigquery"]}}`, "GCP_FLEET_BIGQUERY", "bigquery devstorage.read_only", []string{bigquery}, true, []string{bigquery}},
	} {
		t.Run(c.name, func(t *testing.T) {
			machine, enrollmentID, key, _ := newFixture(t)
			source := policytest.TypeSecret("GCP_FLEET", fixtureOperator, policy.TierAgent, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount))
			source.Tags[policy.TagScopes] = c.sourceScopes
			fixtureStore(machine).Put(source)
			machine.Policy = policytest.Roll(t, machine.Policy, fixtureStore(machine), machine.Store, policytest.ProfilesFile(c.profiles), fixtureService)
			var mu sync.Mutex
			var asked [][]string
			iam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var sent secrets.GenerateAccessTokenRequest
				if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
					t.Errorf("the minter's request to IAM is no JSON: %v", err)
				}
				mu.Lock()
				asked = append(asked, sent.Scope)
				n := len(asked)
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": "minted-" + strconv.Itoa(n)})
			}))
			t.Cleanup(iam.Close)
			minter := &secrets.GoogleServiceAccount{
				BaseURL: iam.URL, HTTP: iam.Client(), Source: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "broker-own-not-a-secret"}),
				Accounts: map[string]string{"GCP_FLEET": account},
			}
			machine.Minters = map[string]TypeMinter{policy.TypeGoogleServiceAccount: {Mint: minter.Mint, Metadata: minter.Metadata}}
			hour := 3600
			compact, err := record.Sign(key, machine.Audience, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: c.asked, Actions: []string{"inject"}}}, "read the bucket", "", &hour, time.Now())
			if err != nil {
				t.Fatalf("record.Sign: %v", err)
			}
			request, err := machine.Create(t.Context(), fixturePrincipal(t, machine, enrollmentID), compact, "")
			if err != nil || request.GrantID == nil {
				t.Fatalf("Create(%s) = %+v, %v; want a grant", c.asked, request, err)
			}
			if release, err := machine.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{}); err != nil || release.Values[c.asked] != "minted-1" {
				t.Fatalf("the first Values = %v, %v; want %s's token", release.Values, err, c.asked)
			}
			mu.Lock()
			if want := [][]string{c.firstScopes}; !reflect.DeepEqual(asked, want) {
				t.Errorf("the first release asked IAM for %v, want %v", asked, want)
			}
			mu.Unlock()

			source.Tags[policy.TagScopes] = "bigquery cloud-platform"
			retag(t, machine, source)
			release, err := machine.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{})
			mu.Lock()
			defer mu.Unlock()
			if !c.live {
				if !errors.Is(err, ErrGrantNotLive) || release.Values != nil || len(asked) != 1 {
					t.Errorf("after GCP_FLEET's scopes tag widened to cloud-platform, Values = %v, %v, and IAM was asked for %v; want the grant ended (ErrGrantNotLive) and no second mint", release.Values, err, asked)
				}
				if err != nil && !strings.Contains(err.Error(), policy.TagScopes+" tag") {
					t.Errorf("the refusal %q does not name the %s tag, which is what moved", err, policy.TagScopes)
				}
				return
			}
			if err != nil || release.Values[c.asked] != "minted-2" || len(asked) != 2 || !reflect.DeepEqual(asked[1], c.secondScopes) {
				t.Errorf("after the tag widened, the control's Values = %v, %v, and IAM was asked for %v; want the grant live, minting at %v", release.Values, err, asked, c.secondScopes)
			}
		})
	}
}

const singleTokenAccount = "test-robot@example-project.iam.gserviceaccount.com"

type singleTokenFixture struct {
	url    string
	loader policy.Loader
	minter *secrets.GoogleServiceAccount
	expiry time.Time
	calls  atomic.Int32
}

func newSingleTokenFixture(t *testing.T, tag, profiles bool, beforeAnswer func(int32)) *singleTokenFixture {
	t.Helper()
	accounts := map[string]string{"GCP_FIRST": singleTokenAccount, "GCP_SECOND": singleTokenAccount}
	first := policytest.TypeSecret("GCP_FIRST", fixtureOperator, policy.TierHuman, policy.TypeGoogleServiceAccount, `{"service_account":"`+singleTokenAccount+`"}`)
	second := policytest.TypeSecret("GCP_SECOND", otherPerson, policy.TierHuman, policy.TypeGoogleServiceAccount, `{"service_account":"`+singleTokenAccount+`"}`)
	first.Tags[policy.TagScopes] = "bigquery"
	if tag {
		first.Tags["one-live-token"], second.Tags["one-live-token"] = "true", "true"
	}
	loader := policytest.Loader(memory.New(first, second))
	loader.Configuration.ServiceAccounts = accounts
	if profiles {
		loader.Profiles = policytest.Profiles(t, policytest.ProfilesFile(`{"name":"GCP_FIRST","google":{"scopes":["bigquery"]}}`))
	}
	f := &singleTokenFixture{url: storetest.URL(t), loader: loader, expiry: time.Now().Add(45 * time.Minute).UTC().Truncate(time.Second)}
	iam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sent secrets.GenerateAccessTokenRequest
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil || sent.Lifetime != "3600s" ||
			r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/"+singleTokenAccount+":generateAccessToken") {
			t.Errorf("IAM request was %s %s with %+v (%v)", r.Method, r.URL.Path, sent, err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		n := f.calls.Add(1)
		if beforeAnswer != nil {
			beforeAnswer(n)
		}
		_ = json.NewEncoder(w).Encode(secrets.GenerateAccessTokenAnswer{
			AccessToken: "minted-" + strconv.Itoa(int(n)), ExpireTime: f.expiry.Format(time.RFC3339),
		})
	}))
	t.Cleanup(iam.Close)
	f.minter = &secrets.GoogleServiceAccount{
		BaseURL: iam.URL, HTTP: iam.Client(), Source: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "broker-own-not-a-secret"}), Accounts: accounts,
	}
	return f
}

func (f *singleTokenFixture) broker(t *testing.T) *Machine {
	t.Helper()
	st, err := store.Open(t.Context(), f.url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	cur := policytest.Bound(t, f.loader, st, nil)
	return &Machine{
		Store: st, Policy: cur, Secrets: f.loader.Store, PendingTTL: time.Hour, Audience: testAudience,
		Skew: time.Minute, Replay: replayer(st), Subjects: identities(t),
		Chain:   NewChainVerifier(st, testAudience, time.Minute, cur),
		Minters: map[string]TypeMinter{policy.TypeGoogleServiceAccount: {Mint: f.minter.Mint, Metadata: f.minter.Metadata}},
	}
}

func approvedSingleTokenGrant(t *testing.T, m *Machine, name, enrollment, approver string, key *ecdsa.PrivateKey) string {
	t.Helper()
	asked, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollment), signRequest(t, m, key, "read the project", name), "")
	if err != nil || asked.State != "pending" || asked.RecordID == nil {
		t.Fatalf("Create(%s) = %+v, %v; want a request pending approval", name, asked, err)
	}
	approved, err := m.ApplyDecision(t.Context(), *asked.RecordID, true, approver)
	if err != nil || approved.GrantID == "" {
		t.Fatalf("approve %s = %+v, %v; want a new grant", name, approved, err)
	}
	return approved.GrantID
}

func checkAccountTokenRefusal(t *testing.T, f *singleTokenFixture, release Release, err error) {
	t.Helper()
	want := "a token for this Google service account is live until " + f.expiry.Format(time.RFC3339Nano)
	if err == nil || !strings.Contains(err.Error(), want) || len(release.Values) != 0 || f.calls.Load() != 1 {
		t.Fatalf("second Values = %v, %v, IAM calls = %d; want refusal %q and one call total", release.Values, err, f.calls.Load(), want)
	}
}

func TestOneLiveTokenReleases(t *testing.T) {
	t.Parallel()
	for _, check := range []struct {
		name, secondName        string
		tag, sameGrant, profile bool
	}{
		{"two sessions", "GCP_FIRST", true, false, false},
		{"same grant", "GCP_FIRST", true, true, false},
		{"aliases and different approvers", "GCP_SECOND", true, false, false},
		{"profile", "GCP_SECOND", true, false, true},
		{"untagged control", "GCP_FIRST", false, false, false},
	} {
		t.Run(check.name, func(t *testing.T) {
			f := newSingleTokenFixture(t, check.tag, check.profile, nil)
			m := f.broker(t)
			first, key := newEnrollment(t, m.Store, "session", "first", new(fixtureOperator), nil)
			grant := approvedSingleTokenGrant(t, m, "GCP_FIRST", first, fixtureOperator, key)
			if release, err := m.Values(t.Context(), grant, first, ReleaseCall{}); err != nil || release.Values["GCP_FIRST"] != "minted-1" {
				t.Fatalf("first Values = %v, %v; want minted-1", release.Values, err)
			}
			second, secondGrant := first, grant
			secondBroker := m
			if check.name == "two sessions" {
				secondBroker = f.broker(t)
			}
			approver := fixtureOperator
			if check.secondName == "GCP_SECOND" {
				approver = otherPerson
			}
			if !check.sameGrant {
				second, key = newEnrollment(t, m.Store, "session", "second", &approver, nil)
				secondGrant = approvedSingleTokenGrant(t, secondBroker, check.secondName, second, approver, key)
			}
			params := ReleaseCall{}
			release, err := secondBroker.Values(t.Context(), secondGrant, second, params)
			if !check.tag {
				if err != nil || release.Values[check.secondName] != "minted-2" || f.calls.Load() != 2 {
					t.Fatalf("untagged second Values = %v, %v, IAM calls = %d; want minted-2 with two calls", release.Values, err, f.calls.Load())
				}
				return
			}
			checkAccountTokenRefusal(t, f, release, err)
			if check.name != "two sessions" {
				return
			}
			if _, err := m.Store.Pool.Exec(t.Context(), `update google_account_live_tokens set expires_at = clock_timestamp() - interval '1 second' where account = $1 and grant_id = $2`, singleTokenAccount, grant); err != nil {
				t.Fatal(err)
			}
			if release, err := secondBroker.Values(t.Context(), secondGrant, second, params); !errors.Is(err, ErrGrantNotLive) || len(release.Values) != 0 {
				t.Fatalf("Values of refused grant after expiry = %v, %v; want the grant ended", release.Values, err)
			}
			fresh := approvedSingleTokenGrant(t, secondBroker, check.secondName, second, approver, key)
			if release, err := secondBroker.Values(t.Context(), fresh, second, params); err != nil || release.Values[check.secondName] != "minted-2" || f.calls.Load() != 2 {
				t.Fatalf("Values after expiry and fresh approval = %v, %v, IAM calls = %d; want minted-2 with two calls", release.Values, err, f.calls.Load())
			}
		})
	}
}

func TestOneLiveTokenEndsARefusedGrantWhileAnotherReleaseHoldsTheLock(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		t.Run("lock held "+strconv.FormatBool(held), func(t *testing.T) {
			f := newSingleTokenFixture(t, true, false, nil)
			m := f.broker(t)
			first, key := newEnrollment(t, m.Store, "session", "first", new(fixtureOperator), nil)
			grant := approvedSingleTokenGrant(t, m, "GCP_FIRST", first, fixtureOperator, key)
			if release, err := m.Values(t.Context(), grant, first, ReleaseCall{}); err != nil || release.Values["GCP_FIRST"] != "minted-1" {
				t.Fatalf("first Values = %v, %v; want minted-1", release.Values, err)
			}
			second, secondKey := newEnrollment(t, m.Store, "session", "second", new(fixtureOperator), nil)
			secondGrant := approvedSingleTokenGrant(t, m, "GCP_FIRST", second, fixtureOperator, secondKey)
			if held {
				holder, err := m.Store.Pool.Acquire(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := holder.Exec(t.Context(), `select pg_advisory_lock(hashtextextended('broker-google-token:' || $1, 0))`, singleTokenAccount); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					holder.Exec(context.Background(), `select pg_advisory_unlock_all()`)
					holder.Release()
				})
			}
			release, err := m.Values(t.Context(), secondGrant, second, ReleaseCall{})
			checkAccountTokenRefusal(t, f, release, err)
			if _, err := m.Store.Pool.Exec(t.Context(), `update google_account_live_tokens set expires_at = clock_timestamp() - interval '1 second' where account = $1`, singleTokenAccount); err != nil {
				t.Fatal(err)
			}
			if release, err := m.Values(t.Context(), secondGrant, second, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || len(release.Values) != 0 || f.calls.Load() != 1 {
				t.Fatalf("Values of refused grant after expiry = %v, %v with %d IAM calls; want the grant ended and no mint", release.Values, err, f.calls.Load())
			}
		})
	}
}

func TestOneLiveTokenSerializesTwoBrokers(t *testing.T) {
	t.Parallel()
	minting, finish := make(chan struct{}), make(chan struct{})
	var finishOnce sync.Once
	allowMint := func() { finishOnce.Do(func() { close(finish) }) }
	f := newSingleTokenFixture(t, true, false, func(call int32) {
		if call == 1 {
			close(minting)
			<-finish
		}
	})
	defer allowMint()
	first, second := f.broker(t), f.broker(t)
	firstID, firstKey := newEnrollment(t, first.Store, "session", "first", new(fixtureOperator), nil)
	secondID, secondKey := newEnrollment(t, second.Store, "session", "second", new(fixtureOperator), nil)
	grantFirst := approvedSingleTokenGrant(t, first, "GCP_FIRST", firstID, fixtureOperator, firstKey)
	grantSecond := approvedSingleTokenGrant(t, second, "GCP_FIRST", secondID, fixtureOperator, secondKey)
	type answer struct {
		release Release
		err     error
	}
	start := func(broker *Machine, grant, enrollment string) <-chan answer {
		done := make(chan answer, 1)
		go func() {
			release, err := broker.Values(t.Context(), grant, enrollment, ReleaseCall{})
			done <- answer{release, err}
		}()
		return done
	}
	firstDone := start(first, grantFirst, firstID)
	testwait.Receive(t, "the first broker to reach IAM", minting)
	secondDone := start(second, grantSecond, secondID)
	pending := testwait.Receive(t, "the second broker to answer while IAM is held", secondDone)
	if !errors.Is(pending.err, ErrAccountTokenPending) || len(pending.release.Values) != 0 || f.calls.Load() != 1 {
		t.Fatalf("concurrent release = %v, %v with %d IAM calls; want an in-flight reservation refusal", pending.release.Values, pending.err, f.calls.Load())
	}
	allowMint()
	firstReply := testwait.Receive(t, "the first broker's release", firstDone)
	if firstReply.err != nil || firstReply.release.Values["GCP_FIRST"] != "minted-1" {
		t.Errorf("first broker answered %v, %v; want minted-1", firstReply.release.Values, firstReply.err)
	}
	secondReply, err := second.Values(t.Context(), grantSecond, secondID, ReleaseCall{})
	checkAccountTokenRefusal(t, f, secondReply, err)
}

func TestOneLiveTokenStillBlocksAnAliasAfterRemovingTheTags(t *testing.T) {
	t.Parallel()
	f := newSingleTokenFixture(t, true, false, nil)
	first, second := f.broker(t), f.broker(t)
	enrollment, key := newEnrollment(t, first.Store, "session", "first", new(fixtureOperator), nil)
	grant := approvedSingleTokenGrant(t, first, "GCP_FIRST", enrollment, fixtureOperator, key)
	if release, err := first.Values(t.Context(), grant, enrollment, ReleaseCall{}); err != nil || release.Values["GCP_FIRST"] != "minted-1" {
		t.Fatalf("first Values = %v, %v; want minted-1", release.Values, err)
	}
	local := fixtureStore(first)
	for _, name := range []string{"GCP_FIRST", "GCP_SECOND"} {
		source, ok := local.Get(policytest.ID(name))
		if !ok {
			t.Fatalf("missing fixture source %s", name)
		}
		delete(source.Tags, policy.TagOneLiveToken)
		local.Put(source)
	}
	if err := first.Policy.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := second.Policy.CatchUp(t.Context()); err != nil {
		t.Fatal(err)
	}
	enrollment, key = newEnrollment(t, second.Store, "session", "second", new(otherPerson), nil)
	grant = approvedSingleTokenGrant(t, second, "GCP_SECOND", enrollment, otherPerson, key)
	release, err := second.Values(t.Context(), grant, enrollment, ReleaseCall{})
	checkAccountTokenRefusal(t, f, release, err)
}

// mintSourceBroker is one broker over a new database. Its store holds GCP_FIRST, which is bound
// to singleTokenAccount and tagged one-live-token when the fixture asks, and GCP_READER and
// GCP_SOURCE, each bound to mintSourceTarget; its profiles file serves GCP_PROFILE over
// GCP_SOURCE. BROKER_SERVICE_ACCOUNT_MINT_SOURCES names singleTokenAccount as the minting source
// of GCP_READER, a stored name, and of GCP_PROFILE, a profile, each by the name a session asks
// for. The machine and the minter read one map of minting sources, as cipherd wires them. asked
// returns each IAM call so far as the account and the lifetime asked.
type mintSourceBroker struct {
	m      *Machine
	cur    *policy.Current
	store  *memory.Store
	first  memory.Secret
	expiry time.Time
	asked  func() []string
}

const mintSourceTarget = "reader-robot@example-project.iam.gserviceaccount.com"

func newMintSourceBroker(t *testing.T, tagged bool) mintSourceBroker {
	t.Helper()
	google := func(name, account string) memory.Secret {
		return policytest.TypeSecret(name, fixtureOperator, policy.TierHuman, policy.TypeGoogleServiceAccount, `{"service_account":"`+account+`"}`)
	}
	first := google("GCP_FIRST", singleTokenAccount)
	if tagged {
		first.Tags[policy.TagOneLiveToken] = "true"
	}
	secretStore := memory.New(first, google("GCP_READER", mintSourceTarget), google("GCP_SOURCE", mintSourceTarget))
	accounts := map[string]string{"GCP_FIRST": singleTokenAccount, "GCP_READER": mintSourceTarget, "GCP_SOURCE": mintSourceTarget, "GCP_PROFILE": mintSourceTarget}
	mintSources := map[string]string{"GCP_READER": singleTokenAccount, "GCP_PROFILE": singleTokenAccount}
	loader := policytest.Loader(secretStore)
	loader.Configuration.ServiceAccounts = accounts
	loader.Configuration.GoogleMintSources = mintSources
	loader.Profiles = policytest.Profiles(t, policytest.ProfilesFile(`{"name":"GCP_PROFILE","source":"GCP_SOURCE"}`))
	expiry := time.Now().Add(45 * time.Minute).UTC().Truncate(time.Second)
	var mu sync.Mutex
	var asked []string
	iam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sent secrets.GenerateAccessTokenRequest
		_ = json.NewDecoder(r.Body).Decode(&sent)
		account := strings.TrimSuffix(r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:], ":generateAccessToken")
		mu.Lock()
		asked = append(asked, account+" "+sent.Lifetime)
		n := len(asked)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(secrets.GenerateAccessTokenAnswer{AccessToken: "minted-" + strconv.Itoa(n), ExpireTime: expiry.Format(time.RFC3339)})
	}))
	t.Cleanup(iam.Close)
	minter := &secrets.GoogleServiceAccount{BaseURL: iam.URL, HTTP: iam.Client(), Source: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "broker-own-not-a-secret"}),
		Accounts: accounts, MintSources: mintSources}
	st, err := store.Open(t.Context(), storetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	cur := policytest.Bound(t, loader, st, nil)
	m := &Machine{
		Store: st, Policy: cur, Secrets: secretStore, PendingTTL: time.Hour, Audience: testAudience,
		Skew: time.Minute, Replay: replayer(st), Subjects: identities(t),
		Chain:             NewChainVerifier(st, testAudience, time.Minute, cur),
		Minters:           map[string]TypeMinter{policy.TypeGoogleServiceAccount: {Mint: minter.Mint, Metadata: minter.Metadata}},
		GoogleMintSources: mintSources,
	}
	return mintSourceBroker{m: m, cur: cur, store: secretStore, first: first, expiry: expiry, asked: func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(asked)
	}}
}

// TestAMintSourceReleaseReadsTheSourceAccountsRecord: GCP_READER, a stored name, and GCP_PROFILE,
// a profile, each mint through their minting source, singleTokenAccount, which is GCP_FIRST's
// account. Before IAM is asked, the release of each reads that account's live token record, as an
// alias's release would:
//   - live: GCP_FIRST, tagged one-live-token, hands out its token. Then the tag is removed, so the
//     policy serves the name again. While that token lives, its release is refused
//     ErrAccountTokenLive, until the token's expiry, with no value and no IAM call.
//   - pending: with no tag at any time, a reserved mint of the source account refuses the release
//     ErrAccountTokenPending, with no value and no IAM call.
//   - the control: with no tag and no record, the release mints, and IAM is asked for the source
//     account's token and then the name's target's.
func TestAMintSourceReleaseReadsTheSourceAccountsRecord(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"GCP_READER", "GCP_PROFILE"} {
		refusedKey := policytest.ID(name)
		if name == "GCP_PROFILE" {
			refusedKey = "profile:" + name
		}
		release := func(t *testing.T, b mintSourceBroker) (Release, []string, error) {
			t.Helper()
			before := len(b.asked())
			enrollment, key := newEnrollment(t, b.m.Store, "session", "reader", new(fixtureOperator), nil)
			grant := approvedSingleTokenGrant(t, b.m, name, enrollment, fixtureOperator, key)
			released, err := b.m.Values(t.Context(), grant, enrollment, ReleaseCall{})
			return released, b.asked()[before:], err
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			t.Run("live", func(t *testing.T) {
				t.Parallel()
				b := newMintSourceBroker(t, true)
				if refusal := b.cur.Get().Refused[refusedKey]; refusal.Reason != policy.ReasonOneLiveTokenMintSource {
					t.Fatalf("precondition: %s's refusal while the tag stands = %+v; want %s", name, refusal, policy.ReasonOneLiveTokenMintSource)
				}
				enrollment, key := newEnrollment(t, b.m.Store, "session", "first", new(fixtureOperator), nil)
				grant := approvedSingleTokenGrant(t, b.m, "GCP_FIRST", enrollment, fixtureOperator, key)
				if released, err := b.m.Values(t.Context(), grant, enrollment, ReleaseCall{}); err != nil || released.Values["GCP_FIRST"] != "minted-1" {
					t.Fatalf("GCP_FIRST's release = %v, %v; want minted-1", released.Values, err)
				}
				delete(b.first.Tags, policy.TagOneLiveToken)
				b.store.Put(b.first)
				if err := b.cur.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
				if _, served := b.cur.Get().Secrets[name]; !served {
					t.Fatalf("precondition: %s is not served after the tag's removal: %+v", name, b.cur.Get().Refused[refusedKey])
				}
				released, asked, err := release(t, b)
				want := "until " + b.expiry.Format(time.RFC3339Nano)
				if !errors.Is(err, ErrAccountTokenLive) || !strings.Contains(err.Error(), want) || len(released.Values) != 0 || len(asked) != 0 {
					t.Errorf("%s's release while GCP_FIRST's token lives = %v, %v, IAM asked %q; want ErrAccountTokenLive %s, no value and no IAM call", name, released.Values, err, asked, want)
				}
			})
			t.Run("pending", func(t *testing.T) {
				t.Parallel()
				b := newMintSourceBroker(t, false)
				var expires time.Time
				if err := b.m.Store.Pool.QueryRow(t.Context(), `insert into google_account_live_tokens (account, grant_id, reservation_id, released, expires_at)
					values ($1, gen_random_uuid(), gen_random_uuid(), false, statement_timestamp() + interval '1 minute') returning expires_at`, singleTokenAccount).Scan(&expires); err != nil {
					t.Fatal(err)
				}
				released, asked, err := release(t, b)
				want := "until " + expires.UTC().Format(time.RFC3339Nano)
				if !errors.Is(err, ErrAccountTokenPending) || !strings.Contains(err.Error(), want) || len(released.Values) != 0 || len(asked) != 0 {
					t.Errorf("%s's release while a mint of its source account is reserved = %v, %v, IAM asked %q; want ErrAccountTokenPending %s, no value and no IAM call", name, released.Values, err, asked, want)
				}
			})
			t.Run("control", func(t *testing.T) {
				t.Parallel()
				b := newMintSourceBroker(t, false)
				released, asked, err := release(t, b)
				want := []string{singleTokenAccount + " 300s", mintSourceTarget + " " + secrets.GoogleAccessTokenLifetime}
				if err != nil || released.Values[name] != "minted-2" || !slices.Equal(asked, want) {
					t.Errorf("%s's release with no record of its source account = %v, %v, IAM asked %q; want minted-2 and IAM asked %q", name, released.Values, err, asked, want)
				}
			})
		})
	}
}

type tokenPoolReader struct {
	secretstore.Reader
	store *store.Store
}

func (r tokenPoolReader) Read(ctx context.Context, source string, opts secretstore.ReadOptions) (string, error) {
	if _, err := r.store.Pool.Exec(ctx, "select 1"); err != nil {
		return "", err
	}
	return r.Reader.Read(ctx, source, opts)
}

func TestOneLiveTokenAllowsTheSecretReaderToUseTheOnlyConnection(t *testing.T) {
	t.Parallel()
	f := newSingleTokenFixture(t, true, false, nil)
	f.url += "&pool_max_conns=1"
	m := f.broker(t)
	m.Secrets = tokenPoolReader{Reader: m.Secrets, store: m.Store}
	enrollment, key := newEnrollment(t, m.Store, "session", "first", new(fixtureOperator), nil)
	grant := approvedSingleTokenGrant(t, m, "GCP_FIRST", enrollment, fixtureOperator, key)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	release, err := m.Values(ctx, grant, enrollment, ReleaseCall{})
	if err != nil || release.Values["GCP_FIRST"] != "minted-1" {
		t.Fatalf("Values with one connection = %v, %v; want minted-1", release.Values, err)
	}
}

func TestOneLiveTokenRefusesABundleOfTwoNamesBeforeApproval(t *testing.T) {
	t.Parallel()
	for _, names := range [][]string{{"GCP_FIRST", "GCP_SECOND"}, {"GCP_READ", "GCP_WRITE"}} {
		t.Run(names[0], func(t *testing.T) {
			f := newSingleTokenFixture(t, true, false, nil)
			local := f.loader.Store.(*memory.Store)
			if names[0] == "GCP_FIRST" {
				source, ok := local.Get(policytest.ID("GCP_SECOND"))
				if !ok {
					t.Fatal("missing GCP_SECOND")
				}
				source.Tags[policy.TagOwner], source.Tags[policy.TagRequesters] = fixtureOperator, fixtureOperator
				local.Put(source)
			} else {
				f.loader.Profiles = policytest.Profiles(t, policytest.ProfilesFile(
					`{"name":"GCP_READ","source":"GCP_FIRST"}`, `{"name":"GCP_WRITE","source":"GCP_FIRST"}`))
			}
			first, second := f.broker(t), f.broker(t)
			enrollment, key := newEnrollment(t, first.Store, "session", "first", new(fixtureOperator), nil)
			req, err := second.Create(t.Context(), fixturePrincipal(t, second, enrollment), signRequest(t, second, key, "read both", names...), "")
			if err == nil || !strings.Contains(err.Error(), "request one at a time, each once no token of the account is live") || req.RecordID != nil || f.calls.Load() != 0 {
				t.Fatalf("Create(%v) = %+v, %v with %d IAM calls; want duplicate-account refusal before approval", names, req, err, f.calls.Load())
			}
		})
	}
}

func TestOneLiveTokenDiscardsMintsAfterAFenceOrRevoke(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"policy revision", "policy stale", "revoke", "request ended"} {
		t.Run(name, func(t *testing.T) {
			var change func() error
			done := make(chan error, 1)
			f := newSingleTokenFixture(t, true, false, func(call int32) {
				if call == 1 && change != nil {
					done <- change()
				}
			})
			first, second := f.broker(t), f.broker(t)
			enrollment, key := newEnrollment(t, first.Store, "session", "first", new(fixtureOperator), nil)
			grant := approvedSingleTokenGrant(t, first, "GCP_FIRST", enrollment, fixtureOperator, key)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch name {
			case "policy revision":
				change = func() error {
					_, err := policytest.CommitThrough(t.Context(), second.Store, second.Policy, func() {
						unrelated(fixtureStore(second), "MOVED_DURING_THE_MINT")
					})
					return err
				}
			case "policy stale":
				next := f.loader
				next.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, second.Policy, policytest.ProfilesFile()))
				change = func() error {
					cur, err := policy.NewCurrentOn(t.Context(), policytest.Bind(next, second.Store), time.Hour, nil)
					if err == nil {
						second.Policy = cur
						second.Chain = NewChainVerifier(second.Store, second.Audience, second.Skew, cur)
					}
					return err
				}
			case "revoke":
				change = func() error { return second.RevokeGrant(t.Context(), grant, enrollment, nil) }
			case "request ended":
				inner := first.Minters[policy.TypeGoogleServiceAccount]
				first.Minters[policy.TypeGoogleServiceAccount] = TypeMinter{Mint: func(ctx context.Context, req secrets.MintRequest) (secrets.Minted, error) {
					got, err := inner.Mint(ctx, req)
					cancel()
					return got, err
				}}
			}
			release, err := first.Values(ctx, grant, enrollment, ReleaseCall{})
			if change != nil {
				if changed := testwait.Receive(t, "the competing operation", done); changed != nil {
					t.Fatal(changed)
				}
			}
			switch name {
			case "policy revision":
				if err != nil || release.Values["GCP_FIRST"] != "minted-2" || f.calls.Load() != 2 {
					t.Fatalf("fenced retry = %v, %v with %d IAM calls; want minted-2", release.Values, err, f.calls.Load())
				}
				return
			case "policy stale":
				if !errors.Is(err, policy.ErrPolicyStale) {
					t.Fatalf("release after another profile generation became active = %v, %v; want POLICY_STALE", release.Values, err)
				}
			case "revoke":
				if !errors.Is(err, ErrGrantNotLive) {
					t.Fatalf("revoked release = %v, %v; want ErrGrantNotLive", release.Values, err)
				}
				enrollment, key = newEnrollment(t, second.Store, "session", "second", new(fixtureOperator), nil)
				grant = approvedSingleTokenGrant(t, second, "GCP_FIRST", enrollment, fixtureOperator, key)
			case "request ended":
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("release after caller left = %v, %v; want context.Canceled", release.Values, err)
				}
			}
			if len(release.Values) != 0 {
				t.Fatalf("failed release handed over %v", release.Values)
			}
			release, err = second.Values(t.Context(), grant, enrollment, ReleaseCall{})
			if err != nil || release.Values["GCP_FIRST"] != "minted-2" || f.calls.Load() != 2 {
				t.Fatalf("second broker release = %v, %v with %d IAM calls; want minted-2", release.Values, err, f.calls.Load())
			}
		})
	}
}

func TestOneLiveTokenRefusesAnUnusableGoogleExpiry(t *testing.T) {
	t.Parallel()
	for _, check := range []struct {
		name    string
		expires time.Time
	}{
		{"missing", time.Time{}},
		{"beyond the limit", time.Now().Add(62 * time.Minute)},
	} {
		t.Run(check.name, func(t *testing.T) {
			f := newSingleTokenFixture(t, true, false, nil)
			m := f.broker(t)
			inner := m.Minters[policy.TypeGoogleServiceAccount]
			m.Minters[policy.TypeGoogleServiceAccount] = TypeMinter{Mint: func(ctx context.Context, req secrets.MintRequest) (secrets.Minted, error) {
				got, err := inner.Mint(ctx, req)
				got.Expires = check.expires
				return got, err
			}}
			enrollment, key := newEnrollment(t, m.Store, "session", "first", new(fixtureOperator), nil)
			grant := approvedSingleTokenGrant(t, m, "GCP_FIRST", enrollment, fixtureOperator, key)
			release, err := m.Values(t.Context(), grant, enrollment, ReleaseCall{})
			if !errors.Is(err, ErrMintFailed) || len(release.Values) != 0 {
				t.Fatalf("Values = %v, %v; want a mint failure and no values", release.Values, err)
			}
			m.Minters[policy.TypeGoogleServiceAccount] = inner
			if next, err := m.Values(t.Context(), grant, enrollment, ReleaseCall{}); err != nil || next.Values["GCP_FIRST"] != "minted-2" {
				t.Fatalf("Values after a valid expiry = %v, %v; want minted-2", next.Values, err)
			}
		})
	}
}

func TestOneLiveTokenKeepsOnlyTheReservationAfterAnUnansweredMint(t *testing.T) {
	t.Parallel()
	f := newSingleTokenFixture(t, true, false, nil)
	first, second := f.broker(t), f.broker(t)
	var unanswered atomic.Int32
	iam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			t.Error("IAM fixture does not support disconnecting without an answer")
			return
		}
		conn, _, err := hijacker.Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		unanswered.Add(1)
		_ = conn.Close()
	}))
	t.Cleanup(iam.Close)
	minter := &secrets.GoogleServiceAccount{BaseURL: iam.URL, HTTP: iam.Client(), Source: f.minter.Source, Accounts: f.minter.Accounts}
	first.Minters[policy.TypeGoogleServiceAccount] = TypeMinter{Mint: minter.Mint}
	enrollment, key := newEnrollment(t, first.Store, "session", "first", new(fixtureOperator), nil)
	grant := approvedSingleTokenGrant(t, first, "GCP_FIRST", enrollment, fixtureOperator, key)
	databaseNow := func() time.Time {
		t.Helper()
		var now time.Time
		if err := first.Store.Pool.QueryRow(t.Context(), `select statement_timestamp()`).Scan(&now); err != nil {
			t.Fatal(err)
		}
		return now
	}
	before := databaseNow()
	release, err := first.Values(t.Context(), grant, enrollment, ReleaseCall{})
	after := databaseNow()
	if !errors.Is(err, ErrMintFailed) || len(release.Values) != 0 || unanswered.Load() != 1 {
		t.Fatalf("release without an IAM answer = %v, %v with %d attempts; want a mint failure", release.Values, err, unanswered.Load())
	}
	// The reservation's expiry is the database time of its insert plus one minute, and that insert
	// ran between the two readings of the database clock.
	var released bool
	var expires time.Time
	if err := first.Store.Pool.QueryRow(t.Context(), `select released, expires_at from google_account_live_tokens where account = $1`, singleTokenAccount).Scan(&released, &expires); err != nil {
		t.Fatal(err)
	}
	if released || expires.Before(before.Add(time.Minute)) || expires.After(after.Add(time.Minute)) {
		t.Fatalf("reservation after an unanswered mint: released %t, expires %s; want pending, expiring one minute after a time in [%s, %s]", released, expires, before, after)
	}
	release, err = second.Values(t.Context(), grant, enrollment, ReleaseCall{})
	if want := "until " + expires.UTC().Format(time.RFC3339Nano); !errors.Is(err, ErrAccountTokenPending) || !strings.Contains(err.Error(), want) || len(release.Values) != 0 || f.calls.Load() != 0 {
		t.Fatalf("release before the reservation's expiry = %v, %v with %d IAM calls; want ErrAccountTokenPending %s and no mint", release.Values, err, f.calls.Load(), want)
	}
	// The minute passing: the reservation's expiry moves back by the one minute measured above, to
	// the time of its insert, which is past.
	if _, err := second.Store.Pool.Exec(t.Context(), `update google_account_live_tokens set expires_at = expires_at - interval '1 minute' where account = $1`, singleTokenAccount); err != nil {
		t.Fatal(err)
	}
	if release, err = second.Values(t.Context(), grant, enrollment, ReleaseCall{}); err != nil || release.Values["GCP_FIRST"] != "minted-1" {
		t.Fatalf("release after the reservation's minute = %v, %v; want minted-1 without another approval", release.Values, err)
	}
}

// TestOneLiveTokenClearsTheFirstReservationWhenALaterNameFails: one grant of two names, released
// in its name order. The release reserves and mints the one-live-token account for GCP_FIRST,
// then the mint of GCP_OTHER fails, so it hands no token out. The first account's reservation is
// gone when the release answers, so the account's next release, under a new grant, mints at once
// rather than being refused ACCOUNT_TOKEN_PENDING for the reservation's minute.
func TestOneLiveTokenClearsTheFirstReservationWhenALaterNameFails(t *testing.T) {
	t.Parallel()
	f := newSingleTokenFixture(t, true, false, nil)
	f.loader.Store.(*memory.Store).Put(policytest.TypeSecret("GCP_OTHER", fixtureOperator, policy.TierHuman, policy.TypeGoogleServiceAccount, `{"service_account":"other-robot@example-project.iam.gserviceaccount.com"}`))
	m := f.broker(t)
	var mu sync.Mutex
	var minted []string
	inner := m.Minters[policy.TypeGoogleServiceAccount]
	m.Minters[policy.TypeGoogleServiceAccount] = TypeMinter{Mint: func(ctx context.Context, req secrets.MintRequest) (secrets.Minted, error) {
		mu.Lock()
		minted = append(minted, req.Name)
		mu.Unlock()
		if req.Name == "GCP_OTHER" {
			return secrets.Minted{}, fmt.Errorf("%w: the fixture refuses GCP_OTHER", secrets.ErrMintUpstream)
		}
		return inner.Mint(ctx, req)
	}, Metadata: inner.Metadata}
	enrollment, key := newEnrollment(t, m.Store, "session", "first", new(fixtureOperator), nil)
	asked, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollment), signRequest(t, m, key, "read both", "GCP_FIRST", "GCP_OTHER"), "")
	if err != nil || asked.State != "pending" || asked.RecordID == nil {
		t.Fatalf("Create(GCP_FIRST, GCP_OTHER) = %+v, %v; want a request pending approval", asked, err)
	}
	approved, err := m.ApplyDecision(t.Context(), *asked.RecordID, true, fixtureOperator)
	if err != nil || approved.GrantID == "" {
		t.Fatalf("approve both = %+v, %v; want a new grant", approved, err)
	}
	release, err := m.Values(t.Context(), approved.GrantID, enrollment, ReleaseCall{})
	mu.Lock()
	order := slices.Clone(minted)
	mu.Unlock()
	if err == nil || len(release.Values) != 0 || f.calls.Load() != 1 || !slices.Equal(order, []string{"GCP_FIRST", "GCP_OTHER"}) {
		t.Fatalf("release of both = %v, %v with %d IAM calls and mints %v; want GCP_FIRST minted, GCP_OTHER failed and nothing handed out", release.Values, err, f.calls.Load(), order)
	}
	var rows int
	if err := m.Store.Pool.QueryRow(t.Context(), `select count(*) from google_account_live_tokens where account = $1`, singleTokenAccount).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("the failed release left %d records of GCP_FIRST's account; want its reservation cleared", rows)
	}
	second, secondKey := newEnrollment(t, m.Store, "session", "second", new(fixtureOperator), nil)
	fresh := approvedSingleTokenGrant(t, m, "GCP_FIRST", second, fixtureOperator, secondKey)
	if release, err := m.Values(t.Context(), fresh, second, ReleaseCall{}); err != nil || release.Values["GCP_FIRST"] != "minted-2" || f.calls.Load() != 2 {
		t.Fatalf("next release of GCP_FIRST's account = %v, %v with %d IAM calls; want minted-2", release.Values, err, f.calls.Load())
	}
}

func TestOneLiveTokenDoesNotPublishWhenGrantUseCommitFails(t *testing.T) {
	t.Parallel()
	f := newSingleTokenFixture(t, true, false, nil)
	first, second := f.broker(t), f.broker(t)
	enrollment, key := newEnrollment(t, first.Store, "session", "first", new(fixtureOperator), nil)
	grant := approvedSingleTokenGrant(t, first, "GCP_FIRST", enrollment, fixtureOperator, key)
	if _, err := first.Store.Pool.Exec(t.Context(), `create function refuse_use_commit() returns trigger language plpgsql as $$
		begin raise exception 'fixture grant-use commit failure'; end $$;
		create constraint trigger refuse_use_commit after insert on audit deferrable initially deferred
		for each row when (new.kind = 'grant.used') execute function refuse_use_commit()`); err != nil {
		t.Fatal(err)
	}
	release, err := first.Values(t.Context(), grant, enrollment, ReleaseCall{})
	if err == nil || !strings.Contains(err.Error(), "fixture grant-use commit failure") || len(release.Values) != 0 || f.calls.Load() != 1 {
		t.Fatalf("release at failed commit = %v, %v with %d IAM calls; want the commit failure and no token", release.Values, err, f.calls.Load())
	}
	if _, err := first.Store.Pool.Exec(t.Context(), `drop trigger refuse_use_commit on audit`); err != nil {
		t.Fatal(err)
	}
	if release, err = second.Values(t.Context(), grant, enrollment, ReleaseCall{}); err != nil || release.Values["GCP_FIRST"] != "minted-2" {
		t.Fatalf("release after failed commit = %v, %v; want minted-2", release.Values, err)
	}
}

func TestOneLiveTokenCannotReplaceAnExpiryConfirmedWhileItWaits(t *testing.T) {
	t.Parallel()
	f := newSingleTokenFixture(t, true, false, nil)
	first := f.broker(t)
	f.url += "&pool_max_conns=1"
	second := f.broker(t)
	enrollment, key := newEnrollment(t, second.Store, "session", "second", new(fixtureOperator), nil)
	grant := approvedSingleTokenGrant(t, second, "GCP_FIRST", enrollment, fixtureOperator, key)
	var waiter uint32
	if err := second.Store.Pool.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&waiter); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Store.Pool.Exec(t.Context(), `insert into google_account_live_tokens (account, grant_id, reservation_id, released, expires_at)
		values ($1, gen_random_uuid(), gen_random_uuid(), false, statement_timestamp() - interval '1 second')`, singleTokenAccount); err != nil {
		t.Fatal(err)
	}
	confirm, err := first.Store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer confirm.Rollback(t.Context())
	if _, err := confirm.Exec(t.Context(), `update google_account_live_tokens set released = true, expires_at = $2 where account = $1`,
		singleTokenAccount, f.expiry); err != nil {
		t.Fatal(err)
	}
	type result struct {
		release Release
		err     error
	}
	answer := make(chan result, 1)
	go func() {
		release, err := second.Values(t.Context(), grant, enrollment, ReleaseCall{})
		answer <- result{release, err}
	}()
	blocker := confirm.Conn().PgConn().PID()
	testwait.Until(t, "the second broker to wait for the confirming transaction", func() (bool, bool) {
		var waiting bool
		if err := confirm.QueryRow(t.Context(), `select $1::bigint = any(pg_blocking_pids($2))`, int64(blocker), int32(waiter)).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	if err := confirm.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the second broker's refusal", answer)
	if !errors.Is(got.err, ErrAccountTokenLive) || len(got.release.Values) != 0 || f.calls.Load() != 0 {
		t.Fatalf("release after another broker confirmed the row = %v, %v with %d IAM calls; want the live-token refusal", got.release.Values, got.err, f.calls.Load())
	}
}

func TestOneLiveTokenRefusesApprovalOfABundleAfterRetagging(t *testing.T) {
	t.Parallel()
	f := newSingleTokenFixture(t, false, false, nil)
	local := f.loader.Store.(*memory.Store)
	alias, ok := local.Get(policytest.ID("GCP_SECOND"))
	if !ok {
		t.Fatal("missing GCP_SECOND")
	}
	alias.Tags[policy.TagOwner], alias.Tags[policy.TagRequesters] = fixtureOperator, fixtureOperator
	local.Put(alias)
	local.Put(policytest.Secret("OTHER_KEY", fixtureOperator, policy.TierHuman, "other"))
	first, second := f.broker(t), f.broker(t)
	enrollment, key := newEnrollment(t, first.Store, "session", "first", new(fixtureOperator), nil)
	request, err := first.Create(t.Context(), fixturePrincipal(t, first, enrollment), signRequest(t, first, key, "read all three", "OTHER_KEY", "GCP_FIRST", "GCP_SECOND"), "")
	if err != nil || request.State != "pending" || request.RecordID == nil {
		t.Fatalf("create before retag = %+v, %v; want a pending request", request, err)
	}
	for _, name := range []string{"GCP_FIRST", "GCP_SECOND"} {
		source, ok := local.Get(policytest.ID(name))
		if !ok {
			t.Fatalf("missing %s", name)
		}
		source.Tags[policy.TagOneLiveToken] = "true"
		local.Put(source)
	}
	if err := first.Policy.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := second.Policy.CatchUp(t.Context()); err != nil {
		t.Fatal(err)
	}
	decision, err := second.ApplyDecision(t.Context(), *request.RecordID, true, fixtureOperator)
	if err != nil || decision.State != "denied" || decision.GrantID != "" {
		t.Fatalf("approve after retag = %+v, %v; want denial with no grant", decision, err)
	}
	if !strings.HasPrefix(decision.Detail, "GCP_FIRST: ") || !strings.Contains(decision.Detail, "GCP_FIRST and GCP_SECOND") {
		t.Errorf("the denial's detail is %q; want it to name GCP_FIRST, one of the two names of the account, and then both", decision.Detail)
	}
}

// secondItemStore is a memory store that, while held, lists GCP_FIRST as the 1Password store lists a
// title two active items have: from the first, with the source and the tags of each.
type secondItemStore struct {
	*memory.Store
	held, tagged bool // whether there is a second item, and whether it carries one-live-token
}

func (s *secondItemStore) mark(ls secretstore.Listing) secretstore.Listing {
	if !s.held || ls.ID != policytest.ID("GCP_FIRST") {
		return ls
	}
	second, tags := ls.Source+"-second", maps.Clone(ls.Tags)
	if s.tagged {
		tags[policy.TagOneLiveToken] = "true"
	}
	ls.Duplicates = []string{ls.Source, second}
	ls.DuplicateTags = map[string]map[string]string{ls.Source: ls.Tags, second: tags}
	return ls
}

func (s *secondItemStore) List(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, error) {
	listings, err := s.Store.List(ctx, prefix, opts)
	for i, ls := range listings {
		listings[i] = s.mark(ls)
	}
	return listings, err
}

func (s *secondItemStore) Describe(ctx context.Context, id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	ls, err := s.Store.Describe(ctx, id, opts)
	return s.mark(ls), err
}

// TestOneLiveTokenTagChangedAndChangedBackEndsEarlierGrants: two committed changes of a secret's
// one-live-token tag, the second restoring the first, leave the policy a grant was decided under,
// so only a record of the change can end the grant. Nothing reads the grant between the two
// changes. Each of two grants decided before them is then refused, one at its release and one at
// Create's reuse of it, which asks afresh instead, and a grant decided afterwards releases. The
// controls keep the grant live: another secret's tag changed and restored, and the secret itself
// deleted and restored with its tag.
func TestOneLiveTokenTagChangedAndChangedBackEndsEarlierGrants(t *testing.T) {
	t.Parallel()
	setTag := func(tagged bool, names ...string) func(*testing.T, *secondItemStore) {
		return func(t *testing.T, local *secondItemStore) {
			for _, name := range names {
				secret, ok := local.Get(policytest.ID(name))
				if !ok {
					t.Fatalf("missing fixture source %s", name)
				}
				delete(secret.Tags, policy.TagOneLiveToken)
				if tagged {
					secret.Tags[policy.TagOneLiveToken] = "true"
				}
				local.Put(secret)
			}
		}
	}
	var deleted memory.Secret
	remove := func(_ *testing.T, local *secondItemStore) {
		deleted, _ = local.Get(policytest.ID("GCP_FIRST"))
		local.Delete(policytest.ID("GCP_FIRST"))
	}
	restore := func(_ *testing.T, local *secondItemStore) { local.Put(deleted) }
	secondItem := func(held, tagged bool) func(*testing.T, *secondItemStore) {
		return func(_ *testing.T, local *secondItemStore) { local.held, local.tagged = held, tagged }
	}
	type changes []func(*testing.T, *secondItemStore)
	both := []string{"GCP_FIRST", "GCP_SECOND"}
	for _, c := range []struct {
		name, asked  string
		tagged, live bool
		changes      changes
	}{
		{"removed and restored", "GCP_FIRST", true, false, changes{setTag(false, both...), setTag(true, both...)}},
		{"added and removed", "GCP_FIRST", false, false, changes{setTag(true, both...), setTag(false, both...)}},
		{"removed from one alias alone and restored", "GCP_FIRST", true, false, changes{setTag(false, "GCP_FIRST"), setTag(true, "GCP_FIRST")}},
		{"a profile's source removed and restored", "GCP_PROFILE", true, false, changes{setTag(false, both...), setTag(true, both...)}},
		{"added to and removed from a second item of its title", "GCP_FIRST", false, false, changes{secondItem(true, false), secondItem(true, true), secondItem(true, false), secondItem(false, false)}},
		{"another secret's removed and restored", "GCP_FIRST", true, true, changes{setTag(false, "GCP_SECOND"), setTag(true, "GCP_SECOND")}},
		{"deleted and restored with its tag", "GCP_FIRST", true, true, changes{remove, restore}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newSingleTokenFixture(t, c.tagged, false, nil)
			local := &secondItemStore{Store: f.loader.Store.(*memory.Store)}
			f.loader.Store = local
			if c.asked == "GCP_PROFILE" {
				f.loader.Profiles = policytest.Profiles(t, policytest.ProfilesFile(`{"name":"GCP_PROFILE","source":"GCP_FIRST","google":{"scopes":["bigquery"]}}`))
				f.loader.Configuration.ServiceAccounts["GCP_PROFILE"] = singleTokenAccount
			}
			m := f.broker(t)
			released, releasedKey := newEnrollment(t, m.Store, "session", "released", new(fixtureOperator), nil)
			releasedGrant := approvedSingleTokenGrant(t, m, c.asked, released, fixtureOperator, releasedKey)
			reused, reusedKey := newEnrollment(t, m.Store, "session", "reused", new(fixtureOperator), nil)
			reusedGrant := approvedSingleTokenGrant(t, m, c.asked, reused, fixtureOperator, reusedKey)
			decided := m.Policy.Get().Head.Revision
			for _, change := range c.changes {
				change(t, local)
				if err := m.Policy.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if revision := m.Policy.Get().Head.Revision; revision < decided+int64(len(c.changes)) {
				t.Fatalf("the head is at revision %d after %d changes to revision %d; want each change committed", revision, len(c.changes), decided)
			}

			release, err := m.Values(t.Context(), releasedGrant, released, ReleaseCall{})
			if c.live && (err != nil || release.Values[c.asked] != "minted-1") {
				t.Errorf("Values of the earlier grant = %v, %v; want minted-1", release.Values, err)
			}
			if !c.live && (!errors.Is(err, ErrGrantNotLive) || !strings.Contains(err.Error(), "one-live-token tag changed") || len(release.Values) != 0 || f.calls.Load() != 0) {
				t.Errorf("Values of the earlier grant = %v, %v with %d IAM calls; want it ended for the tag's change and nothing minted", release.Values, err, f.calls.Load())
			}
			asked, err := m.Create(t.Context(), fixturePrincipal(t, m, reused), signRequest(t, m, reusedKey, "read the project", c.asked), "")
			if err != nil {
				t.Fatal(err)
			}
			if c.live {
				if asked.GrantID == nil || *asked.GrantID != reusedGrant {
					t.Errorf("Create after the changes = %+v; want the earlier grant %s reused", asked, reusedGrant)
				}
				return
			}
			var endedBy *string
			if err := m.Store.Pool.QueryRow(t.Context(), `select revoked_by from grants where id=$1`, reusedGrant).Scan(&endedBy); err != nil {
				t.Fatal(err)
			}
			if asked.State != "pending" || asked.RecordID == nil || endedBy == nil || *endedBy != GrantEndedActor {
				t.Fatalf("Create after the changes = %+v, the earlier grant ended by %v; want it ended by %s and a new request pending", asked, endedBy, GrantEndedActor)
			}
			approved, err := m.ApplyDecision(t.Context(), *asked.RecordID, true, fixtureOperator)
			if err != nil || approved.GrantID == "" {
				t.Fatalf("approve the new request = %+v, %v; want a grant", approved, err)
			}
			if release, err := m.Values(t.Context(), approved.GrantID, reused, ReleaseCall{}); err != nil || release.Values[c.asked] != "minted-1" {
				t.Fatalf("Values of a grant decided after the changes = %v, %v; want minted-1", release.Values, err)
			}
		})
	}
}

// commitLoss is one lost reply to the COMMIT of a transaction that sent statement.
type commitLoss struct {
	statement string
	// inFlight keeps the COMMIT from PostgreSQL until send is closed, the broker being told
	// meanwhile that its connection failed. Without it PostgreSQL has applied the COMMIT when the
	// broker is told.
	inFlight bool
	// shortIdle has PostgreSQL end a transaction that holds an account and says nothing after 3
	// seconds, still longer than the broker's cleanup waits, in place of 15.
	shortIdle bool
	armed     atomic.Bool
	sent      chan struct{} // closed when the broker sends the COMMIT
	send      chan struct{}
	answered  chan struct{} // closed when PostgreSQL has answered the COMMIT
	reply     []byte        // PostgreSQL's answer, read once answered is closed
}

// brokerLosing is a broker of f whose connections to PostgreSQL lose loss's reply once loss is armed.
func (f *singleTokenFixture) brokerLosing(t *testing.T, loss *commitLoss) *Machine {
	t.Helper()
	loss.sent, loss.send, loss.answered = make(chan struct{}), make(chan struct{}), make(chan struct{})
	cut := f.broker(t)
	st, err := store.Open(t.Context(), f.url, func(config *pgxpool.Config) {
		config.ConnConfig.TLSConfig, config.ConnConfig.Fallbacks = nil, nil
		dial := config.ConnConfig.DialFunc
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return &commitLosingConn{Conn: conn, loss: loss}, nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	cut.Store = st
	return cut
}

// commitLosingConn is one of the broker's connections to PostgreSQL, which loses loss's reply.
type commitLosingConn struct {
	net.Conn
	loss   *commitLoss
	stated bool
	lost   atomic.Bool
	read   sync.Once
}

func (c *commitLosingConn) Write(b []byte) (int, error) {
	if c.lost.Load() {
		return len(b), nil // nothing more of a lost connection reaches the server
	}
	if c.loss.shortIdle {
		const idle = "'idle_in_transaction_session_timeout', "
		b = bytes.ReplaceAll(b, []byte(idle+"'15s'"), []byte(idle+"' 3s'"))
	}
	c.stated = c.stated || bytes.Contains(b, []byte(c.loss.statement))
	if !c.stated || !bytes.Contains(b, []byte("commit\x00")) || !c.loss.armed.CompareAndSwap(true, false) {
		return c.Conn.Write(b)
	}
	c.lost.Store(true)
	close(c.loss.sent)
	if !c.loss.inFlight {
		return c.Conn.Write(b)
	}
	commit := bytes.Clone(b)
	go func() {
		<-c.loss.send
		_ = c.SetDeadline(time.Time{})
		if _, err := c.Conn.Write(commit); err == nil {
			c.readReply()
		}
		_ = c.Conn.Close()
	}()
	return len(b), nil
}

func (c *commitLosingConn) Read(b []byte) (int, error) {
	if !c.lost.Load() {
		return c.Conn.Read(b)
	}
	if !c.loss.inFlight {
		c.readReply()
	}
	return 0, errors.New("the reply to COMMIT was lost")
}

func (c *commitLosingConn) Close() error {
	if c.lost.Load() && c.loss.inFlight {
		return nil // Write's goroutine closes it once PostgreSQL has the COMMIT
	}
	return c.Conn.Close()
}

// readReply reads PostgreSQL's answer to the COMMIT up to its ReadyForQuery message.
func (c *commitLosingConn) readReply() {
	c.read.Do(func() {
		defer close(c.loss.answered)
		buf := make([]byte, 512)
		for !bytes.Contains(c.loss.reply, []byte{'Z', 0, 0, 0, 5}) {
			n, err := c.Conn.Read(buf)
			c.loss.reply = append(c.loss.reply, buf[:n]...)
			if err != nil {
				return
			}
		}
	})
}

// TestOneLiveTokenClearsAReservationWhoseCommitReplyIsLost: the COMMIT of a release's reservation
// loses its reply, so the broker cannot tell whether the account is reserved. The release fails
// before IAM is asked and leaves no record, and the next release mints.
//   - committed: PostgreSQL has applied the COMMIT when the reply is lost.
//   - still on its way: the COMMIT reaches PostgreSQL only after the broker has given up on it,
//     once its cleanup waits for the account's lock, or after a second where nothing waits.
func TestOneLiveTokenClearsAReservationWhoseCommitReplyIsLost(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		inFlight bool
	}{{"committed", false}, {"still on its way", true}} {
		t.Run(c.name, func(t *testing.T) {
			f := newSingleTokenFixture(t, true, false, nil)
			m := f.broker(t)
			loss := &commitLoss{statement: "insert into google_account_live_tokens", inFlight: c.inFlight}
			cut := f.brokerLosing(t, loss)
			enrollment, key := newEnrollment(t, m.Store, "session", "first", new(fixtureOperator), nil)
			grant := approvedSingleTokenGrant(t, m, "GCP_FIRST", enrollment, fixtureOperator, key)
			loss.armed.Store(true)
			type result struct {
				release Release
				err     error
			}
			answer := make(chan result, 1)
			go func() {
				release, err := cut.Values(t.Context(), grant, enrollment, ReleaseCall{})
				answer <- result{release, err}
			}()
			if c.inFlight {
				testwait.Receive(t, "the broker to send the COMMIT", loss.sent)
				testwait.Holds(time.Second, testwait.Poll, func() bool {
					var waiting bool
					if err := m.Store.Pool.QueryRow(t.Context(), `select exists(select from pg_locks where locktype='advisory' and not granted
						and database=(select oid from pg_database where datname=current_database()))`).Scan(&waiting); err != nil {
						t.Error(err)
					}
					return waiting
				})
				close(loss.send)
			}
			got := testwait.Receive(t, "the release whose COMMIT lost its reply", answer)
			testwait.Receive(t, "PostgreSQL's answer to the COMMIT", loss.answered)
			if !bytes.Contains(loss.reply, []byte("COMMIT\x00")) {
				t.Fatalf("PostgreSQL answered the COMMIT %q; want it applied, or this proves nothing", loss.reply)
			}
			if got.err == nil || len(got.release.Values) != 0 || f.calls.Load() != 0 {
				t.Fatalf("Values with the reply to COMMIT lost = %v, %v with %d IAM calls; want an error and nothing minted", got.release.Values, got.err, f.calls.Load())
			}
			var held int
			if err := m.Store.Pool.QueryRow(t.Context(), `select count(*) from google_account_live_tokens where account = $1`, singleTokenAccount).Scan(&held); err != nil {
				t.Fatal(err)
			}
			if held != 0 {
				t.Errorf("the release that minted nothing left %d records of the account; want the reservation cleared", held)
			}
			if release, err := m.Values(t.Context(), grant, enrollment, ReleaseCall{}); err != nil || release.Values["GCP_FIRST"] != "minted-1" {
				t.Fatalf("the next release = %v, %v; want minted-1", release.Values, err)
			}
		})
	}
}

// TestOneLiveTokenClearsATokenWhoseCommitReplyIsLostUnderAHeldLock: PostgreSQL applies the COMMIT
// that records a release's token, its reply is lost, and another connection holds the account's
// lock throughout. The release hands no token out and leaves no record of the account, since the
// COMMIT of its reservation was answered, so its cleanup does not wait for the lock. The next
// release mints rather than being refused until the expiry of a token nobody was handed.
func TestOneLiveTokenClearsATokenWhoseCommitReplyIsLostUnderAHeldLock(t *testing.T) {
	t.Parallel()
	var holder *pgxpool.Conn
	f := newSingleTokenFixture(t, true, false, func(call int32) {
		if call != 1 {
			return
		}
		if _, err := holder.Exec(context.Background(), `select pg_advisory_lock(hashtextextended('broker-google-token:' || $1, 0))`, singleTokenAccount); err != nil {
			t.Error(err)
		}
	})
	m := f.broker(t)
	loss := &commitLoss{statement: "update google_account_live_tokens set released = true"}
	cut := f.brokerLosing(t, loss)
	enrollment, key := newEnrollment(t, m.Store, "session", "first", new(fixtureOperator), nil)
	grant := approvedSingleTokenGrant(t, m, "GCP_FIRST", enrollment, fixtureOperator, key)
	var err error
	if holder, err = m.Store.Pool.Acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	unlock := sync.OnceFunc(func() {
		holder.Exec(context.Background(), `select pg_advisory_unlock_all()`)
		holder.Release()
	})
	t.Cleanup(unlock)
	loss.armed.Store(true)
	release, err := cut.Values(t.Context(), grant, enrollment, ReleaseCall{})
	if err == nil || len(release.Values) != 0 || f.calls.Load() != 1 {
		t.Fatalf("Values with the reply to its last COMMIT lost = %v, %v with %d IAM calls; want an error and no token handed out", release.Values, err, f.calls.Load())
	}
	testwait.Receive(t, "PostgreSQL's answer to the COMMIT", loss.answered)
	if !bytes.Contains(loss.reply, []byte("COMMIT\x00")) {
		t.Fatalf("PostgreSQL answered the COMMIT %q; want it applied, or this proves nothing", loss.reply)
	}
	var held int
	if err := m.Store.Pool.QueryRow(t.Context(), `select count(*) from google_account_live_tokens where account = $1`, singleTokenAccount).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if held != 0 {
		t.Errorf("the release that handed no token out left %d records of the account; want its record cleared while the lock is held", held)
	}
	unlock()
	if release, err := m.Values(t.Context(), grant, enrollment, ReleaseCall{}); err != nil || release.Values["GCP_FIRST"] != "minted-2" {
		t.Fatalf("the next release = %v, %v; want minted-2", release.Values, err)
	}
}

// TestOneLiveTokenFreesTheAccountOfAReservationWhoseCommitNeverArrives: the COMMIT of a release's
// reservation does not reach PostgreSQL, so the reservation's transaction still holds the account's
// lock when the broker's cleanup has given up on it. PostgreSQL ends that transaction by itself,
// and the next release then mints. The limits are that transaction's alone: no connection that has
// made a reservation keeps them.
func TestOneLiveTokenFreesTheAccountOfAReservationWhoseCommitNeverArrives(t *testing.T) {
	t.Parallel()
	f := newSingleTokenFixture(t, true, false, nil)
	m := f.broker(t)
	loss := &commitLoss{statement: "insert into google_account_live_tokens", inFlight: true, shortIdle: true}
	cut := f.brokerLosing(t, loss)
	t.Cleanup(func() { close(loss.send) })
	enrollment, key := newEnrollment(t, m.Store, "session", "first", new(fixtureOperator), nil)
	grant := approvedSingleTokenGrant(t, m, "GCP_FIRST", enrollment, fixtureOperator, key)
	loss.armed.Store(true)
	release, err := cut.Values(t.Context(), grant, enrollment, ReleaseCall{})
	if err == nil || len(release.Values) != 0 || f.calls.Load() != 0 {
		t.Fatalf("Values with its COMMIT held back = %v, %v with %d IAM calls; want an error and nothing minted", release.Values, err, f.calls.Load())
	}
	testwait.Receive(t, "the broker to send the COMMIT", loss.sent)
	err = testwait.Until(t, "PostgreSQL to end the reservation whose COMMIT never arrives", func() (error, bool) {
		release, err = m.Values(t.Context(), grant, enrollment, ReleaseCall{})
		return err, !errors.Is(err, ErrAccountTokenPending)
	})
	if err != nil || release.Values["GCP_FIRST"] != "minted-1" {
		t.Fatalf("the next release = %v, %v; want minted-1", release.Values, err)
	}
	idle := m.Store.Pool.AcquireAllIdle(t.Context())
	if len(idle) == 0 {
		t.Fatal("the broker that released has no idle connection to read the limits of")
	}
	for _, conn := range idle {
		var kept []string
		err := conn.QueryRow(t.Context(), `select array_agg(name) from pg_settings
			where name in ('statement_timeout', 'idle_in_transaction_session_timeout') and setting <> reset_val`).Scan(&kept)
		conn.Release()
		if err != nil || len(kept) != 0 {
			t.Errorf("a connection that made a reservation keeps the limits %v (%v); want each at its default", kept, err)
		}
	}
}

// newLapsingTokenFixture is a one-live-token fixture and a broker of it, whose first reservation
// lapses 3 seconds after IAM is asked, in place of a minute after the reservation was made.
func newLapsingTokenFixture(t *testing.T) (*singleTokenFixture, *Machine) {
	t.Helper()
	var m *Machine
	f := newSingleTokenFixture(t, true, false, func(call int32) {
		if call != 1 {
			return
		}
		tag, err := m.Store.Pool.Exec(context.Background(), `update google_account_live_tokens set expires_at = statement_timestamp() + interval '3 seconds'
			where account = $1 and not released`, singleTokenAccount)
		if err != nil || tag.RowsAffected() != 1 {
			t.Errorf("shorten the reservation: %d rows, %v; want 1", tag.RowsAffected(), err)
		}
	})
	m = f.broker(t)
	return f, m
}

// TestOneLiveTokenFreesTheAccountWhenItsLastCommitNeverArrives: the last COMMIT of a release does
// not reach PostgreSQL, so its transaction still locks the account's record when the reservation
// has lapsed. PostgreSQL ends that transaction by itself, and the next release then mints.
//   - the token's record: the release minted, and the COMMIT records its token.
//   - the cleared reservation: the mint failed, and the COMMIT deletes the reservation.
func TestOneLiveTokenFreesTheAccountWhenItsLastCommitNeverArrives(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, statement string
		mintFails       bool
	}{
		{"the token's record", "update google_account_live_tokens set released = true", false},
		{"the cleared reservation", "delete from google_account_live_tokens where account", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f, m := newLapsingTokenFixture(t)
			loss := &commitLoss{statement: c.statement, inFlight: true, shortIdle: true}
			cut := f.brokerLosing(t, loss)
			t.Cleanup(func() { close(loss.send) })
			if c.mintFails {
				inner := cut.Minters[policy.TypeGoogleServiceAccount]
				cut.Minters[policy.TypeGoogleServiceAccount] = TypeMinter{Mint: func(ctx context.Context, req secrets.MintRequest) (secrets.Minted, error) {
					if _, err := inner.Mint(ctx, req); err != nil {
						return secrets.Minted{}, err
					}
					return secrets.Minted{}, fmt.Errorf("%w: the fixture refuses the mint", secrets.ErrMintUpstream)
				}}
			}
			enrollment, key := newEnrollment(t, m.Store, "session", "first", new(fixtureOperator), nil)
			grant := approvedSingleTokenGrant(t, m, "GCP_FIRST", enrollment, fixtureOperator, key)
			loss.armed.Store(true)
			release, err := cut.Values(t.Context(), grant, enrollment, ReleaseCall{})
			if err == nil || len(release.Values) != 0 || f.calls.Load() != 1 || errors.Is(err, ErrMintFailed) != c.mintFails {
				t.Fatalf("Values with its last COMMIT held back = %v, %v with %d IAM calls; want an error, a failed mint %t, and no token handed out", release.Values, err, f.calls.Load(), c.mintFails)
			}
			testwait.Receive(t, "the broker to send the COMMIT", loss.sent)
			err = testwait.Until(t, "the reservation to lapse", func() (error, bool) {
				release, err = m.Values(t.Context(), grant, enrollment, ReleaseCall{})
				return err, !errors.Is(err, ErrAccountTokenPending)
			})
			if err != nil || release.Values["GCP_FIRST"] != "minted-2" {
				t.Fatalf("the next release = %v, %v; want minted-2", release.Values, err)
			}
		})
	}
}

// TestOneLiveTokenSweepPassesOverTheRecordAStalledReleaseLocks: the COMMIT that records a
// release's token does not reach PostgreSQL, so its transaction still locks the account's lapsed
// record while a sweep runs. The tick leaves that record to a later one and ends before the
// transaction does.
func TestOneLiveTokenSweepPassesOverTheRecordAStalledReleaseLocks(t *testing.T) {
	t.Parallel()
	f, m := newLapsingTokenFixture(t)
	loss := &commitLoss{statement: "update google_account_live_tokens set released = true", inFlight: true}
	cut := f.brokerLosing(t, loss)
	t.Cleanup(func() { close(loss.send) })
	enrollment, key := newEnrollment(t, m.Store, "session", "first", new(fixtureOperator), nil)
	grant := approvedSingleTokenGrant(t, m, "GCP_FIRST", enrollment, fixtureOperator, key)
	loss.armed.Store(true)
	if release, err := cut.Values(t.Context(), grant, enrollment, ReleaseCall{}); err == nil || len(release.Values) != 0 || f.calls.Load() != 1 {
		t.Fatalf("Values with its last COMMIT held back = %v, %v with %d IAM calls; want an error and no token handed out", release.Values, err, f.calls.Load())
	}
	testwait.Receive(t, "the broker to send the COMMIT", loss.sent)
	testwait.Until(t, "the reservation to lapse", func() (bool, bool) {
		var lapsed bool
		if err := m.Store.Pool.QueryRow(t.Context(), `select expires_at <= statement_timestamp() from google_account_live_tokens where account = $1`, singleTokenAccount).Scan(&lapsed); err != nil {
			t.Fatal(err)
		}
		return lapsed, lapsed
	})
	sweeper := &Sweeper{Enrollments: enrollments(t, m.Store), Machine: m, MachineLogins: machineLogins(t, m), OAuth: oauthstore.New(m.Store.Pool)}
	sweeper.Tick(t.Context())
	var records, unlocked int
	if err := m.Store.Pool.QueryRow(t.Context(), `with unlocked as (select account from google_account_live_tokens where account = $1 for update skip locked)
		select (select count(*) from google_account_live_tokens where account = $1), (select count(*) from unlocked)`, singleTokenAccount).Scan(&records, &unlocked); err != nil {
		t.Fatal(err)
	}
	if records != 1 || unlocked != 0 {
		t.Errorf("after the tick the account has %d records, %d of them unlocked; want 1 that the stalled release still locks, or the tick waited for its end", records, unlocked)
	}
}

// TestOneLiveTokenRefusesAGrantThatEndsWhileItsTokenConfirmWaits: a release of GCP_FIRST, a
// one-live-token name, mints its token while the grant, or its enrollment's lease, has two seconds
// left and another transaction holds the account's reservation row. The release's confirmation of
// the token (confirmGoogleToken) waits for that row past that end. Once the row is free, the
// release answers ErrGrantNotLive, writes no grant.used row, logs no released line, gives the token
// back and clears the reservation.
func TestOneLiveTokenRefusesAGrantThatEndsWhileItsTokenConfirmWaits(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, shorten, ended string
		lease                bool
	}{
		{"grant expiry", `update grants set expires_at=clock_timestamp()+interval '2 seconds' where id=$1`, `select clock_timestamp() > expires_at from grants where id=$1`, false},
		{"lease expiry", `update enrollments set lease_expires_at=clock_timestamp()+interval '2 seconds' where id=$1`, `select clock_timestamp() > lease_expires_at from enrollments where id=$1`, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var m *Machine
			var grant, enrollment string
			target := func() string {
				if c.lease {
					return enrollment
				}
				return grant
			}
			held := make(chan pgx.Tx, 1)
			f := newSingleTokenFixture(t, true, false, func(n int32) {
				if n != 1 {
					return
				}
				ctx := context.Background()
				if _, err := m.Store.Pool.Exec(ctx, c.shorten, target()); err != nil {
					t.Errorf("shorten the %s: %v", c.name, err)
					return
				}
				tx, err := m.Store.Pool.Begin(ctx)
				if err != nil {
					t.Errorf("open the reservation's holder: %v", err)
					return
				}
				t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
				if _, err := tx.Exec(ctx, `select 1 from google_account_live_tokens where account=$1 for update`, singleTokenAccount); err != nil {
					t.Errorf("hold the reservation: %v", err)
					return
				}
				held <- tx
			})
			m = f.broker(t)
			capture := captureRecords(m)
			var givenBack, wrongGiveBack atomic.Int32
			m.GiveBacks = map[string]GiveBack{policy.TypeGoogleServiceAccount: func(_ context.Context, name, value, _ string) {
				givenBack.Add(1)
				if name != "GCP_FIRST" || value != "minted-1" {
					wrongGiveBack.Add(1)
				}
			}}
			var key *ecdsa.PrivateKey
			enrollment, key = newEnrollment(t, m.Store, "session", "first", new(fixtureOperator), nil)
			grant = approvedSingleTokenGrant(t, m, "GCP_FIRST", enrollment, fixtureOperator, key)
			type answer struct {
				release Release
				err     error
			}
			done := make(chan answer, 1)
			go func() {
				release, err := m.Values(t.Context(), grant, enrollment, ReleaseCall{})
				done <- answer{release, err}
			}()
			var tx pgx.Tx
			select {
			case tx = <-held:
			case got := <-done:
				t.Fatalf("the release answered %v before its mint held the reservation", got.err)
			}
			pid := tx.Conn().PgConn().PID()
			var early *answer
			if waited := testwait.Until(t, "the release to wait for the held reservation, or answer", func() (bool, bool) {
				select {
				case a := <-done:
					early = &a
					return false, true
				default:
				}
				return true, len(storetest.LockWaitersBehind(t, m.Store.Pool, pid)) > 0
			}); !waited {
				t.Fatalf("the release answered %v before it waited for the held reservation", early.err)
			}
			testwait.Until(t, "the "+c.name+" to pass while the release waits for its reservation", func() (struct{}, bool) {
				var past bool
				if err := m.Store.Pool.QueryRow(t.Context(), c.ended, target()).Scan(&past); err != nil {
					t.Fatalf("read the %s: %v", c.name, err)
				}
				return struct{}{}, past
			})
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatalf("free the reservation: %v", err)
			}
			got := testwait.Receive(t, "the release to answer once the reservation is free", done)
			m.WaitGiveBacks()
			if !errors.Is(got.err, ErrGrantNotLive) || len(got.release.Values) != 0 {
				t.Errorf("release after the %s during its token confirmation = %v, %v; want ErrGrantNotLive and no value", c.name, got.release.Values, got.err)
			}
			if rows := len(grantUsedDetails(t, m, grant)); rows != 0 {
				t.Errorf("refused release wrote %d grant.used rows; want none", rows)
			}
			logged := 0
			for _, record := range releasedRecords(t, capture) {
				if record["grant"] == grant {
					logged++
				}
			}
			if logged != 0 {
				t.Errorf("refused release logged %d %q lines; want none", logged, ReleasedMessage)
			}
			var tokens int
			if err := m.Store.Pool.QueryRow(t.Context(), `select count(*) from google_account_live_tokens where account=$1`, singleTokenAccount).Scan(&tokens); err != nil {
				t.Fatalf("read the account's token records: %v", err)
			}
			if givenBack.Load() != 1 || wrongGiveBack.Load() != 0 || tokens != 0 {
				t.Errorf("refused release gave back %d tokens (%d unexpected) and left %d token records; want its one token given back and none left", givenBack.Load(), wrongGiveBack.Load(), tokens)
			}
		})
	}
}
