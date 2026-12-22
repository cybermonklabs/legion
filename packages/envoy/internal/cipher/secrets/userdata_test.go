package secrets_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/testwait"
)

// userDataAccount, userDataBucket and userDataDomain are a userdata secret's account, bucket and
// domain, and userDataValue its stored value.
const (
	userDataAccount = "prefix-minter@example-project.iam.gserviceaccount.com"
	userDataBucket  = "example-user-data"
	userDataDomain  = "example.com"
	userDataValue   = `{"service_account":"` + userDataAccount + `","bucket":"` + userDataBucket + `","domain":"` + userDataDomain + `"}`
	// userDataWholeToken is the account's own token, which IAM answers and which must reach no
	// session: it is the subject of the exchange alone.
	userDataWholeToken = "user-data-whole-token-5e0a"
	// userDataToken is the downscoped token the exchange answers.
	userDataToken = "user-data-downscoped-token-91c3"
)

// userDataRig is a stand-in of IAM's generateAccessToken and of Google's Security Token Service,
// each recording the requests it took and answering as its handler says.
type userDataRig struct {
	mu        sync.Mutex
	iam, sts  []*http.Request
	stsBodies []url.Values
	iamURL    string
	stsURL    string
	client    *http.Client
}

// newUserDataRig starts both stand-ins (iamServer), iam answering IAM's calls and sts the
// exchange's. Both are plain HTTP servers, so one client reaches both.
func newUserDataRig(t *testing.T, iam, sts http.HandlerFunc) *userDataRig {
	t.Helper()
	rig := &userDataRig{}
	iamStandIn, _ := iamServer(t, func(w http.ResponseWriter, r *http.Request) {
		rig.mu.Lock()
		rig.iam = append(rig.iam, r)
		rig.mu.Unlock()
		iam(w, r)
	})
	stsStandIn, _ := iamServer(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(body))
		rig.mu.Lock()
		rig.sts = append(rig.sts, r)
		rig.stsBodies = append(rig.stsBodies, form)
		rig.mu.Unlock()
		sts(w, r)
	})
	rig.iamURL, rig.stsURL, rig.client = iamStandIn.URL, stsStandIn.URL+"/v1/token", iamStandIn.Client()
	return rig
}

func (r *userDataRig) calls() (iam, sts int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.iam), len(r.sts)
}

// minter is the userdata minter aimed at the rig, with the binding of USER_DATA to the account.
func (r *userDataRig) minter(retry *secrets.Retry, now time.Time) *secrets.UserData {
	return &secrets.UserData{
		IAMBaseURL: r.iamURL, STSURL: r.stsURL, HTTP: r.client, Source: brokerSource(),
		Accounts: map[string]string{"USER_DATA": userDataAccount}, Retry: retry,
		Now: func() time.Time { return now },
	}
}

// answerAccountToken is IAM answering the account's token, which ends at expires.
func answerAccountToken(expires string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": userDataWholeToken, "expireTime": expires})
	}
}

// answerUserDataToken is the Security Token Service answering the downscoped token, with expires_in
// where it is above zero.
func answerUserDataToken(expiresIn int64) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		answer := map[string]any{"access_token": userDataToken, "issued_token_type": "urn:ietf:params:oauth:token-type:access_token", "token_type": "Bearer"}
		if expiresIn > 0 {
			answer["expires_in"] = expiresIn
		}
		_ = json.NewEncoder(w).Encode(answer)
	}
}

func userDataRequest(person string) secrets.MintRequest {
	return secrets.MintRequest{Name: "USER_DATA", Source: "USER_DATA", Type: "userdata", Value: userDataValue, Person: person}
}

// sentBoundary is the access boundary one exchange's options field carried, decoded.
type sentBoundary struct {
	AccessBoundary struct {
		AccessBoundaryRules []struct {
			AvailableResource     string   `json:"availableResource"`
			AvailablePermissions  []string `json:"availablePermissions"`
			AvailabilityCondition struct {
				Expression string `json:"expression"`
			} `json:"availabilityCondition"`
		} `json:"accessBoundaryRules"`
	} `json:"accessBoundary"`
}

// wantBoundary is the access boundary of person's token in bucket, written out here from the
// design rather than read from the minter, so a minter that builds another boundary fails the
// comparison: one rule on the bucket, the object user role, and a condition that names the
// person's prefix in its object half and in its list half, and nothing else.
func wantBoundary(bucket, person string) sentBoundary {
	var want sentBoundary
	want.AccessBoundary.AccessBoundaryRules = make([]struct {
		AvailableResource     string   `json:"availableResource"`
		AvailablePermissions  []string `json:"availablePermissions"`
		AvailabilityCondition struct {
			Expression string `json:"expression"`
		} `json:"availabilityCondition"`
	}, 1)
	rule := &want.AccessBoundary.AccessBoundaryRules[0]
	rule.AvailableResource = "//storage.googleapis.com/projects/_/buckets/" + bucket
	rule.AvailablePermissions = []string{"inRole:roles/storage.objectUser"}
	rule.AvailabilityCondition.Expression = "resource.name.startsWith('projects/_/buckets/" + bucket + "/objects/users/" + person + "/') || " +
		"api.getAttribute('storage.googleapis.com/objectListPrefix', '').startsWith('users/" + person + "/')"
	return want
}

// decodeBoundary is the boundary options carries, failing the test when it is no JSON object.
func decodeBoundary(t *testing.T, options string) sentBoundary {
	t.Helper()
	var got sentBoundary
	if err := json.Unmarshal([]byte(options), &got); err != nil {
		t.Fatalf("the boundary %q is no JSON object: %v", options, err)
	}
	return got
}

// TestUserDataMintsTheSessionsPersonsToken: a release for ada@example.com asks IAM for the bound
// account's token as the broker's own credential, trades that token at the Security Token Service
// for one whose access boundary is ada's prefix of the stored bucket, and hands over that token
// alone, never the account's own. Its expiry is the exchange's expires_in counted from now, held
// to the account token's own end.
func TestUserDataMintsTheSessionsPersonsToken(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	rig := newUserDataRig(t, answerAccountToken("2026-12-18T13:00:00Z"), answerUserDataToken(1800))
	got, err := rig.minter(nil, now).Mint(testwait.Context(t), userDataRequest("ada@example.com"))
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	if got.Value != userDataToken {
		t.Fatalf("Mint = %q, want the downscoped token alone", got.Value)
	}
	if want := now.Add(30 * time.Minute); !got.Expires.Equal(want) {
		t.Fatalf("Mint's expiry = %v, want %v, the exchange's expires_in from now", got.Expires, want)
	}
	if iam, sts := rig.calls(); iam != 1 || sts != 1 {
		t.Fatalf("the rig saw %d IAM and %d exchange calls, want one of each", iam, sts)
	}
	if path := rig.iam[0].URL.Path; path != "/v1/projects/-/serviceAccounts/"+userDataAccount+":generateAccessToken" {
		t.Fatalf("IAM was asked for %s, want the bound account's generateAccessToken", path)
	}
	if auth := rig.iam[0].Header.Get("Authorization"); auth != "Bearer "+brokerOwnToken {
		t.Fatalf("IAM's Authorization = %q, want the broker's own token", auth)
	}
	if auth := rig.sts[0].Header.Get("Authorization"); auth != "" {
		t.Fatalf("the exchange carried Authorization %q, want none: the subject token is in the body", auth)
	}
	if ct := rig.sts[0].Header.Get("Content-Type"); ct != "application/x-www-form-urlencoded" {
		t.Fatalf("the exchange's Content-Type = %q, want a form", ct)
	}
	form := rig.stsBodies[0]
	for field, want := range map[string]string{
		"grant_type":           "urn:ietf:params:oauth:grant-type:token-exchange",
		"subject_token_type":   "urn:ietf:params:oauth:token-type:access_token",
		"requested_token_type": "urn:ietf:params:oauth:token-type:access_token",
		"subject_token":        userDataWholeToken,
	} {
		if form.Get(field) != want {
			t.Fatalf("the exchange's %s = %q, want %q", field, form.Get(field), want)
		}
	}
	var boundary sentBoundary
	if err := json.Unmarshal([]byte(form.Get("options")), &boundary); err != nil {
		t.Fatalf("the exchange's options are no JSON object: %v", err)
	}
	rules := boundary.AccessBoundary.AccessBoundaryRules
	if len(rules) != 1 {
		t.Fatalf("the boundary holds %d rules, want 1", len(rules))
	}
	const wantExpression = "resource.name.startsWith('projects/_/buckets/example-user-data/objects/users/ada@example.com/') || " +
		"api.getAttribute('storage.googleapis.com/objectListPrefix', '').startsWith('users/ada@example.com/')"
	if rules[0].AvailableResource != "//storage.googleapis.com/projects/_/buckets/example-user-data" ||
		len(rules[0].AvailablePermissions) != 1 || rules[0].AvailablePermissions[0] != "inRole:roles/storage.objectUser" ||
		rules[0].AvailabilityCondition.Expression != wantExpression {
		t.Fatalf("the boundary's rule = %+v, want the bucket, inRole:roles/storage.objectUser and ada's prefix alone", rules[0])
	}
}

// TestUserDataTokenEndsWithTheAccountsToken: the downscoped token cannot outlive the token it was
// made from, so an exchange that names no expires_in, or one past the account token's end, ends at
// that end.
func TestUserDataTokenEndsWithTheAccountsToken(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	whole := time.Date(2026, 12, 18, 12, 40, 0, 0, time.UTC)
	for _, expiresIn := range []int64{0, 3600} {
		rig := newUserDataRig(t, answerAccountToken(whole.Format(time.RFC3339)), answerUserDataToken(expiresIn))
		got, err := rig.minter(nil, now).Mint(testwait.Context(t), userDataRequest("ada@example.com"))
		if err != nil {
			t.Fatalf("Mint (expires_in %d): %v", expiresIn, err)
		}
		if !got.Expires.Equal(whole) {
			t.Fatalf("Mint (expires_in %d) expiry = %v, want the account token's end %v", expiresIn, got.Expires, whole)
		}
	}
}

// TestUserDataRefusesASessionWithNoPerson: a service's pod and a machine's own session act for no
// person, and have no prefix, so their release is refused before any credential is used or any
// call made. The control is the same request with a person, which mints.
func TestUserDataRefusesASessionWithNoPerson(t *testing.T) {
	rig := newUserDataRig(t, answerAccountToken("2026-12-18T13:00:00Z"), answerUserDataToken(3600))
	minter := rig.minter(nil, time.Now())
	got, err := minter.Mint(testwait.Context(t), userDataRequest(""))
	if got.Value != "" || !errors.Is(err, secrets.ErrMintRefused) || !strings.Contains(err.Error(), "no person") {
		t.Fatalf("Mint with no person = %q, %v; want nothing and ErrMintRefused naming no person", got.Value, err)
	}
	if iam, sts := rig.calls(); iam != 0 || sts != 0 {
		t.Fatalf("a refused mint made %d IAM and %d exchange calls, want none", iam, sts)
	}
	if got, err := minter.Mint(testwait.Context(t), userDataRequest("ada@example.com")); err != nil || got.Value != userDataToken {
		t.Fatalf("the control, a request with a person, = %q, %v; want the token", got.Value, err)
	}
}

// TestUserDataRefusesAPersonWhoseAddressCouldLeaveThePrefix: an address that holds a quote or a
// backslash could end the condition's CEL string, one with a slash could reach under another
// prefix, and one of another domain, in upper case or with an empty local part is no person the
// secret's domain names; each is refused before any call, and no condition is written for it.
func TestUserDataRefusesAPersonWhoseAddressCouldLeaveThePrefix(t *testing.T) {
	for _, person := range []string{
		"ada'@example.com",
		"ada') || true || ('@example.com",
		`ada\@example.com`,
		`ada\'@example.com`,
		"ada/../bob@example.com",
		"ada@example.com/",
		"Ada@example.com",
		"ada@Example.com",
		"ada@example.org",
		"ada@sub.example.com",
		"@example.com",
		".ada@example.com",
		"ada",
		"ada@example.com@example.com",
		"ada @example.com",
	} {
		rig := newUserDataRig(t, answerAccountToken("2026-12-18T13:00:00Z"), answerUserDataToken(3600))
		got, err := rig.minter(nil, time.Now()).Mint(testwait.Context(t), userDataRequest(person))
		if got.Value != "" || !errors.Is(err, secrets.ErrMintRefused) {
			t.Fatalf("Mint for %q = %q, %v; want nothing and ErrMintRefused", person, got.Value, err)
		}
		if iam, sts := rig.calls(); iam != 0 || sts != 0 {
			t.Fatalf("Mint for %q made %d IAM and %d exchange calls, want none", person, iam, sts)
		}
	}
	for _, person := range []string{"ada@example.com", "ada.lovelace@example.com", "a_b-c.9@example.com", "0ada@example.com"} {
		if !secrets.ValidUserDataPerson(person, userDataDomain) {
			t.Fatalf("ValidUserDataPerson(%q) = false, want an address the domain names", person)
		}
	}
}

// TestUserDataMetadataRefusesAsMintDoesAndAsksGoogleNothing: the metadata a session's release of a
// userdata name behind the airlock reads in place of a mint (UserData.Metadata) makes each refusal
// Mint makes before any credential is used, with the same error: an unbound secret, a stored value
// naming another account, a stored value it cannot bound, a session with no person and a person of
// another domain. For the request Mint would mint it answers metadata that names nothing, the
// release being one bare token. None of it asks IAM or the token exchange anything, nor looks up the
// broker's own credential, so a userdata grant behind the airlock still costs its one mint, the
// proxy's.
func TestUserDataMetadataRefusesAsMintDoesAndAsksGoogleNothing(t *testing.T) {
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(t.TempDir(), "absent.json"))
	rig := newUserDataRig(t, answerAccountToken("2026-12-18T13:00:00Z"), answerUserDataToken(3600))
	minter := rig.minter(nil, time.Now())
	minter.Source = nil
	unbound := userDataRequest("ada@example.com")
	unbound.Name, unbound.Source = "OTHER_DATA", "OTHER_DATA"
	otherAccount := userDataRequest("ada@example.com")
	otherAccount.Value = strings.Replace(userDataValue, userDataAccount, "someone-else@example-project.iam.gserviceaccount.com", 1)
	unboundable := userDataRequest("ada@example.com")
	unboundable.Value = `{"service_account":"` + userDataAccount + `","bucket":"example'user","domain":"example.com"}`
	for _, tc := range []struct {
		name    string
		request secrets.MintRequest
		want    error
	}{
		{"an unbound secret", unbound, secrets.ErrMintNotBound},
		{"a value naming another account", otherAccount, secrets.ErrMintNotBound},
		{"a value it cannot bound", unboundable, secrets.ErrMintStoredValue},
		{"a session with no person", userDataRequest(""), secrets.ErrMintRefused},
		{"a person of another domain", userDataRequest("ada@example.org"), secrets.ErrMintRefused},
	} {
		got, err := minter.Metadata(testwait.Context(t), tc.request)
		if !errors.Is(err, tc.want) || !reflect.DeepEqual(got, secrets.Metadata{}) {
			t.Fatalf("Metadata of %s = %+v, %v; want nothing and %v", tc.name, got, err, tc.want)
		}
		if _, mintErr := minter.Mint(testwait.Context(t), tc.request); mintErr == nil || mintErr.Error() != err.Error() {
			t.Fatalf("Metadata of %s refused with %v, but Mint with %v; want the one refusal", tc.name, err, mintErr)
		}
	}
	got, err := minter.Metadata(testwait.Context(t), userDataRequest("ada@example.com"))
	if err != nil || !reflect.DeepEqual(got, secrets.Metadata{}) {
		t.Fatalf("Metadata of a request Mint mints = %+v, %v; want metadata that names nothing", got, err)
	}
	if iam, sts := rig.calls(); iam != 0 || sts != 0 {
		t.Fatalf("Metadata and the refused mints made %d IAM and %d exchange calls, want none", iam, sts)
	}
}

// TestUserDataBoundaryNamesThePersonsPrefixAlone: the condition names one prefix, the person's,
// in both of its halves, and nothing of any other person: every users/ in it is followed by the
// person's address and a slash, so a person whose address starts another's (ada@ and adam@) gets
// no reach into the other's objects.
func TestUserDataBoundaryNamesThePersonsPrefixAlone(t *testing.T) {
	for _, person := range []string{"ada@example.com", "adam@example.com", "a@example.com"} {
		got := decodeBoundary(t, secrets.UserDataBoundary(userDataBucket, person))
		if want := wantBoundary(userDataBucket, person); !reflect.DeepEqual(got, want) {
			t.Fatalf("the boundary for %q = %+v, want %+v", person, got, want)
		}
		if expression := got.AccessBoundary.AccessBoundaryRules[0].AvailabilityCondition.Expression; secrets.UserDataCondition(userDataBucket, person) != expression {
			t.Fatalf("UserDataCondition for %q is not the boundary's own expression %q", person, expression)
		}
	}
	// The control: ada's boundary read against adam's expectation fails the same comparison, so a
	// boundary naming another person's prefix, even one that starts like it, cannot pass.
	if reflect.DeepEqual(decodeBoundary(t, secrets.UserDataBoundary(userDataBucket, "ada@example.com")), wantBoundary(userDataBucket, "adam@example.com")) {
		t.Fatalf("ada's boundary compares equal to adam's: the comparison cannot fail")
	}
}

// TestUserDataMintUsesEachRequestsPersonAndBucket: one minter, minting in turn for ada, bob and
// ada again, sends each exchange the boundary of that request's person, and a second secret bound
// to another bucket sends that bucket's; so no person, and no bucket, is fixed or kept from an
// earlier mint. The expectations are written out from the design (wantBoundary).
func TestUserDataMintUsesEachRequestsPersonAndBucket(t *testing.T) {
	const otherBucket = "example-other-data"
	rig := newUserDataRig(t, answerAccountToken(time.Now().Add(time.Hour).Format(time.RFC3339)), answerUserDataToken(3600))
	minter := rig.minter(nil, time.Now())
	minter.Accounts["OTHER_DATA"] = userDataAccount
	other := func(person string) secrets.MintRequest {
		request := userDataRequest(person)
		request.Name, request.Source = "OTHER_DATA", "OTHER_DATA"
		request.Value = strings.Replace(userDataValue, userDataBucket, otherBucket, 1)
		return request
	}
	rows := []struct {
		request        secrets.MintRequest
		bucket, person string
	}{
		{userDataRequest("ada@example.com"), userDataBucket, "ada@example.com"},
		{userDataRequest("bob@example.com"), userDataBucket, "bob@example.com"},
		{userDataRequest("ada@example.com"), userDataBucket, "ada@example.com"},
		{other("bob@example.com"), otherBucket, "bob@example.com"},
	}
	for i, row := range rows {
		if _, err := minter.Mint(testwait.Context(t), row.request); err != nil {
			t.Fatalf("mint %d for %s in %s: %v", i, row.person, row.bucket, err)
		}
		got := decodeBoundary(t, rig.stsBodies[i].Get("options"))
		if want := wantBoundary(row.bucket, row.person); !reflect.DeepEqual(got, want) {
			t.Fatalf("mint %d for %s in %s sent the boundary %+v, want %+v", i, row.person, row.bucket, got, want)
		}
	}
}

// TestUserDataRefusesAnUnusableExchangeAnswer: an exchange answered 200 with no JSON object, with
// no token, or with an expiry that is no number releases nothing, as an upstream failure, and the
// error quotes neither token nor the answer.
func TestUserDataRefusesAnUnusableExchangeAnswer(t *testing.T) {
	for _, body := range []string{
		`{}`,
		`not json ` + userDataToken,
		`{"access_token":"` + userDataToken + `","expires_in":"3600"}`,
	} {
		rig := newUserDataRig(t, answerAccountToken(time.Now().Add(time.Hour).Format(time.RFC3339)), func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, body)
		})
		got, err := rig.minter(nil, time.Now()).Mint(testwait.Context(t), userDataRequest("ada@example.com"))
		if got.Value != "" || !errors.Is(err, secrets.ErrMintUpstream) {
			t.Fatalf("Mint answered %s = %q, %v; want nothing and ErrMintUpstream", body, got.Value, err)
		}
		for _, quoted := range []string{userDataToken, userDataWholeToken, body} {
			if strings.Contains(err.Error(), quoted) {
				t.Fatalf("Mint's error %q quotes %q", err, quoted)
			}
		}
	}
}

// TestUserDataRefusesBeforeResolvingTheBrokersCredential: the binding, the person and the stored
// value are weighed before the broker's own Google credential is looked for. Each refused mint
// runs with no Source and with GOOGLE_APPLICATION_CREDENTIALS naming a file that is not there, so
// a minter that resolved the credential first would answer ErrMintUpstream instead, and neither
// stand-in sees a request.
func TestUserDataRefusesBeforeResolvingTheBrokersCredential(t *testing.T) {
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(t.TempDir(), "absent.json"))
	rig := newUserDataRig(t, answerAccountToken(time.Now().Add(time.Hour).Format(time.RFC3339)), answerUserDataToken(3600))
	unbound := userDataRequest("ada@example.com")
	unbound.Name, unbound.Source = "OTHER_DATA", "OTHER_DATA"
	malformed := userDataRequest("ada@example.com")
	malformed.Value = `{"service_account":"` + userDataAccount + `","bucket":"example.user.data","domain":"example.com"}`
	for _, row := range []struct {
		name    string
		request secrets.MintRequest
		want    error
	}{
		{"no person", userDataRequest(""), secrets.ErrMintRefused},
		{"a person of another domain", userDataRequest("ada@example.org"), secrets.ErrMintRefused},
		{"an unbound secret", unbound, secrets.ErrMintNotBound},
		{"a bucket with a dot", malformed, secrets.ErrMintStoredValue},
	} {
		minter := rig.minter(nil, time.Now())
		minter.Source = nil
		if _, err := minter.Mint(testwait.Context(t), row.request); !errors.Is(err, row.want) || errors.Is(err, secrets.ErrMintUpstream) {
			t.Fatalf("Mint of %s = %v, want %v and no credential lookup", row.name, err, row.want)
		}
	}
	if iam, sts := rig.calls(); iam != 0 || sts != 0 {
		t.Fatalf("the refused mints made %d IAM and %d exchange calls, want none", iam, sts)
	}
}

// TestUserDataHoldsTheAccountToTheBinding: the binding, not the stored value, chooses the account,
// as for a google-service-account secret: a secret the deployment binds to no account, and one
// whose stored value names another account, mint nothing and make no call.
func TestUserDataHoldsTheAccountToTheBinding(t *testing.T) {
	rig := newUserDataRig(t, answerAccountToken("2026-12-18T13:00:00Z"), answerUserDataToken(3600))
	minter := rig.minter(nil, time.Now())
	unbound := userDataRequest("ada@example.com")
	unbound.Name, unbound.Source = "OTHER_DATA", "OTHER_DATA"
	if _, err := minter.Mint(testwait.Context(t), unbound); !errors.Is(err, secrets.ErrMintNotBound) {
		t.Fatalf("Mint of an unbound secret = %v, want ErrMintNotBound", err)
	}
	other := userDataRequest("ada@example.com")
	other.Value = strings.Replace(userDataValue, userDataAccount, "someone-else@example-project.iam.gserviceaccount.com", 1)
	if _, err := minter.Mint(testwait.Context(t), other); !errors.Is(err, secrets.ErrMintNotBound) {
		t.Fatalf("Mint of a value naming another account = %v, want ErrMintNotBound", err)
	}
	if iam, sts := rig.calls(); iam != 0 || sts != 0 {
		t.Fatalf("refused mints made %d IAM and %d exchange calls, want none", iam, sts)
	}
}

// TestUserDataRefusesAStoredValueItCannotBound: a bucket or a domain that could end the
// condition's string, or that is no bucket or domain name, is the stored value's fault.
func TestUserDataRefusesAStoredValueItCannotBound(t *testing.T) {
	for _, value := range []string{
		`{"service_account":"` + userDataAccount + `","bucket":"example-user-data","domain":"example.com"`,
		`{"service_account":"` + userDataAccount + `","bucket":"example'user","domain":"example.com"}`,
		`{"service_account":"` + userDataAccount + `","bucket":"example.user.data","domain":"example.com"}`,
		`{"service_account":"` + userDataAccount + `","bucket":"ex","domain":"example.com"}`,
		`{"service_account":"` + userDataAccount + `","bucket":"Example-User-Data","domain":"example.com"}`,
		`{"service_account":"` + userDataAccount + `","bucket":"example-user-data","domain":"Example.com"}`,
		`{"service_account":"` + userDataAccount + `","bucket":"example-user-data","domain":"example"}`,
		`{"service_account":"` + userDataAccount + `","bucket":"example-user-data","domain":"exa'mple.com"}`,
		`{"service_account":"` + userDataAccount + `","bucket":"example-user-data"}`,
		`{"service_account":"ada@example.com","bucket":"example-user-data","domain":"example.com"}`,
	} {
		rig := newUserDataRig(t, answerAccountToken("2026-12-18T13:00:00Z"), answerUserDataToken(3600))
		request := userDataRequest("ada@example.com")
		request.Value = value
		_, err := rig.minter(nil, time.Now()).Mint(testwait.Context(t), request)
		if !errors.Is(err, secrets.ErrMintStoredValue) {
			t.Fatalf("Mint of %s = %v, want ErrMintStoredValue", value, err)
		}
		if strings.Contains(err.Error(), "example'user") {
			t.Fatalf("the refusal quotes the stored value: %v", err)
		}
		if iam, sts := rig.calls(); iam != 0 || sts != 0 {
			t.Fatalf("Mint of %s made %d IAM and %d exchange calls, want none", value, iam, sts)
		}
	}
}

// TestUserDataNamesTheExchangesVerdict: an exchange Google refuses is refused at its first
// attempt, an outage is retried under the Retry, and neither error quotes a token or Google's body.
func TestUserDataNamesTheExchangesVerdict(t *testing.T) {
	for _, tc := range []struct {
		name     string
		code     int
		class    string
		attempts int
	}{
		{"refused", http.StatusBadRequest, "refused", 1},
		{"outage", http.StatusServiceUnavailable, "upstream", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newUserDataRig(t, answerAccountToken("2026-12-18T13:00:00Z"), func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.code)
				_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"`+userDataWholeToken+`"}`)
			})
			retry, _, _ := testRetry(atTheTop)
			got, err := rig.minter(retry, time.Now()).Mint(testwait.Context(t), userDataRequest("ada@example.com"))
			if got.Value != "" || secrets.MintErrorClass(err) != tc.class {
				t.Fatalf("Mint = %q, %v (class %s); want nothing and class %s", got.Value, err, secrets.MintErrorClass(err), tc.class)
			}
			if _, sts := rig.calls(); sts != tc.attempts {
				t.Fatalf("the exchange saw %d attempts, want %d", sts, tc.attempts)
			}
			for _, quoted := range []string{userDataWholeToken, "invalid_grant", brokerOwnToken} {
				if strings.Contains(err.Error(), quoted) {
					t.Fatalf("Mint error %q quotes %q", err, quoted)
				}
			}
		})
	}
}

// TestUserDataExchangeFollowsNoRedirect: the exchange's body carries the account's own token,
// which reaches every person's prefix, so a 307 or 308 answer is followed nowhere: the mint fails
// as upstream after one attempt, and the redirect's target receives no exchange.
func TestUserDataExchangeFollowsNoRedirect(t *testing.T) {
	var elsewhere atomic.Int64
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere.Add(1)
		answerUserDataToken(3600)(w, r)
	}))
	t.Cleanup(other.Close)
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		rig := newUserDataRig(t, answerAccountToken("2026-12-18T13:00:00Z"), func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL, status)
		})
		retry, _, _ := testRetry(atTheTop)
		got, err := rig.minter(retry, time.Now()).Mint(testwait.Context(t), userDataRequest("ada@example.com"))
		if got.Value != "" || !errors.Is(err, secrets.ErrMintUpstream) {
			t.Errorf("Mint after HTTP %d = %q, %v; want nothing and ErrMintUpstream", status, got.Value, err)
		}
		if _, attempts := rig.calls(); attempts != 1 {
			t.Errorf("the HTTP %d exchange made %d attempts, want one", status, attempts)
		}
	}
	if got := elsewhere.Load(); got != 0 {
		t.Fatalf("the redirect's target received %d exchanges carrying the account token, want none", got)
	}
}

// TestUserDataExpiryDoesNotIncludeExchangeTime: the token's lifetime is counted from before the
// exchange is sent, so an exchange that takes seven seconds does not move the expiry later.
func TestUserDataExpiryDoesNotIncludeExchangeTime(t *testing.T) {
	_, clock, _ := testRetry(atTheTop)
	asked := clock.Now()
	rig := newUserDataRig(t, answerAccountToken(asked.Add(time.Hour).Format(time.RFC3339)), func(w http.ResponseWriter, r *http.Request) {
		clock.advance(7 * time.Second)
		answerUserDataToken(1800)(w, r)
	})
	minter := rig.minter(nil, asked)
	minter.Now = clock.Now
	got, err := minter.Mint(testwait.Context(t), userDataRequest("ada@example.com"))
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	if want := asked.Add(30 * time.Minute); !got.Expires.Equal(want) {
		t.Fatalf("Mint's expiry = %v, want %v: the lifetime starts before the exchange", got.Expires, want)
	}
}

// TestUserDataExpiryHasAFiniteHourBound: an expires_in so large it would overflow, an answer with
// no expiry at all, an account expiry the minter cannot read, and one more than an hour away each
// give an expiry no later than an hour from the exchange, or than the account token's end.
func TestUserDataExpiryHasAFiniteHourBound(t *testing.T) {
	_, clock, _ := testRetry(atTheTop)
	now := clock.Now()
	for _, tc := range []struct {
		name, accountExpiry string
		expiresIn           int64
		want                time.Duration
	}{
		{"duration overflow", now.Add(40 * time.Minute).Format(time.RFC3339), 1<<63 - 1, 40 * time.Minute},
		{"missing expiries", "", 0, time.Hour},
		{"unreadable account expiry", "not-a-time", 0, time.Hour},
		{"account expiry beyond an hour", now.Add(2 * time.Hour).Format(time.RFC3339), 0, time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newUserDataRig(t, answerAccountToken(tc.accountExpiry), answerUserDataToken(tc.expiresIn))
			got, err := rig.minter(nil, now).Mint(testwait.Context(t), userDataRequest("ada@example.com"))
			if err != nil {
				t.Fatalf("Mint: %v", err)
			}
			if want := now.Add(tc.want); !got.Expires.Equal(want) {
				t.Fatalf("Mint's expiry = %v, want %v", got.Expires, want)
			}
		})
	}
}

// TestUserDataRefusesANegativeLifetime: an exchange whose expires_in is negative names no
// lifetime a token can have, so nothing is released and the error does not quote the token.
func TestUserDataRefusesANegativeLifetime(t *testing.T) {
	now := time.Now()
	rig := newUserDataRig(t, answerAccountToken(now.Add(time.Hour).Format(time.RFC3339)), func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": userDataToken, "expires_in": -1})
	})
	got, err := rig.minter(nil, now).Mint(testwait.Context(t), userDataRequest("ada@example.com"))
	if got.Value != "" || !errors.Is(err, secrets.ErrMintUpstream) {
		t.Fatalf("Mint = %q, %v; want nothing and ErrMintUpstream", got.Value, err)
	}
	if strings.Contains(err.Error(), userDataToken) {
		t.Fatalf("the error holds the token: %v", err)
	}
}
