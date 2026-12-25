package requests

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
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
			approver := fixtureOperator
			if check.secondName == "GCP_SECOND" {
				approver = otherPerson
			}
			if !check.sameGrant {
				second, key = newEnrollment(t, m.Store, "session", "second", &approver, nil)
				secondGrant = approvedSingleTokenGrant(t, m, check.secondName, second, approver, key)
			}
			params := ReleaseCall{}
			release, err := m.Values(t.Context(), secondGrant, second, params)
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
			if err := m.RevokeGrant(t.Context(), secondGrant, second, nil); err != nil {
				t.Fatal(err)
			}
			fresh := approvedSingleTokenGrant(t, m, check.secondName, second, approver, key)
			if release, err := m.Values(t.Context(), fresh, second, params); err != nil || release.Values[check.secondName] != "minted-2" || f.calls.Load() != 2 {
				t.Fatalf("Values after expiry and fresh approval = %v, %v, IAM calls = %d; want minted-2 with two calls", release.Values, err, f.calls.Load())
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
	testwait.Until(t, "the second broker to wait on the account lock or reach IAM", func() (int32, bool) {
		var waiting bool
		if err := first.Store.Pool.QueryRow(t.Context(), `select exists (
			select 1 from pg_stat_activity where datname = current_database() and wait_event = 'advisory'
			and query like '%broker-google-token:%')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		count := f.calls.Load()
		return count, waiting || count > 1
	})
	allowMint()
	firstReply := testwait.Receive(t, "the first broker's release", firstDone)
	if firstReply.err != nil || firstReply.release.Values["GCP_FIRST"] != "minted-1" {
		t.Errorf("first broker answered %v, %v; want minted-1", firstReply.release.Values, firstReply.err)
	}
	secondReply := testwait.Receive(t, "the second broker's refusal", secondDone)
	checkAccountTokenRefusal(t, f, secondReply.release, secondReply.err)
}
