package secrets_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

// userDataAccount, userDataBucket and userDataDomain are a userdata secret's account, bucket and
// domain, and userDataValue its stored value.
const (
	userDataAccount = "user-data-minter@example-project.iam.gserviceaccount.com"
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

// TestUserDataMintsTheSessionsPersonsToken: a release for ada@example.com asks IAM for the bound
// account's token as the broker's own credential, trades that token at the Security Token Service
// for one whose access boundary is ada's prefix of the stored bucket, and hands over that token
// alone, never the account's own. Its expiry is the exchange's expires_in counted from now, held
// to the account token's own end.
func TestUserDataMintsTheSessionsPersonsToken(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	rig := newUserDataRig(t, answerAccountToken("2026-12-18T13:00:00Z"), answerUserDataToken(1800))
	got, err := rig.minter(nil, now).Mint(t.Context(), userDataRequest("ada@example.com"))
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
		got, err := rig.minter(nil, now).Mint(t.Context(), userDataRequest("ada@example.com"))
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
	got, err := minter.Mint(t.Context(), userDataRequest(""))
	if got.Value != "" || !errors.Is(err, secrets.ErrMintRefused) || !strings.Contains(err.Error(), "no person") {
		t.Fatalf("Mint with no person = %q, %v; want nothing and ErrMintRefused naming no person", got.Value, err)
	}
	if iam, sts := rig.calls(); iam != 0 || sts != 0 {
		t.Fatalf("a refused mint made %d IAM and %d exchange calls, want none", iam, sts)
	}
	if got, err := minter.Mint(t.Context(), userDataRequest("ada@example.com")); err != nil || got.Value != userDataToken {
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
		got, err := rig.minter(nil, time.Now()).Mint(t.Context(), userDataRequest(person))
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

// TestUserDataBoundaryNamesThePersonsPrefixAlone: the condition names one prefix, the person's,
// in both of its halves, and nothing of any other person: every users/ in it is followed by the
// person's address and a slash, so a person whose address starts another's (ada@ and adam@) gets
// no reach into the other's objects.
func TestUserDataBoundaryNamesThePersonsPrefixAlone(t *testing.T) {
	for _, person := range []string{"ada@example.com", "adam@example.com", "a@example.com"} {
		var boundary sentBoundary
		if err := json.Unmarshal([]byte(secrets.UserDataBoundary(userDataBucket, person)), &boundary); err != nil {
			t.Fatalf("UserDataBoundary for %q is no JSON object: %v", person, err)
		}
		expression := boundary.AccessBoundary.AccessBoundaryRules[0].AvailabilityCondition.Expression
		parts := strings.Split(expression, "users/")
		if len(parts) != 3 {
			t.Fatalf("the condition for %q names users/ %d times, want twice: %s", person, len(parts)-1, expression)
		}
		for _, after := range parts[1:] {
			if !strings.HasPrefix(after, person+"/'") {
				t.Fatalf("the condition for %q names a prefix other than %q: %s", person, secrets.UserDataPrefix(person), expression)
			}
		}
		if got := secrets.UserDataCondition(userDataBucket, person); got != expression {
			t.Fatalf("UserDataCondition = %q, want the boundary's own expression %q", got, expression)
		}
	}
	// The control: a condition with a second person's prefix fails the same reading.
	planted := secrets.UserDataCondition(userDataBucket, "ada@example.com") + " || resource.name.startsWith('projects/_/buckets/example-user-data/objects/users/bob@example.com/')"
	if parts := strings.Split(planted, "users/"); len(parts) == 3 {
		t.Fatalf("the planted condition names users/ twice; the reading cannot fail")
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
	if _, err := minter.Mint(t.Context(), unbound); !errors.Is(err, secrets.ErrMintNotBound) {
		t.Fatalf("Mint of an unbound secret = %v, want ErrMintNotBound", err)
	}
	other := userDataRequest("ada@example.com")
	other.Value = strings.Replace(userDataValue, userDataAccount, "someone-else@example-project.iam.gserviceaccount.com", 1)
	if _, err := minter.Mint(t.Context(), other); !errors.Is(err, secrets.ErrMintNotBound) {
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
		_, err := rig.minter(nil, time.Now()).Mint(t.Context(), request)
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
			got, err := rig.minter(retry, time.Now()).Mint(t.Context(), userDataRequest("ada@example.com"))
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
