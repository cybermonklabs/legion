package cipherclient

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/roundtrip"
)

const actionsRequestToken = "example-actions-request-token"

type actionsFixture struct {
	RequestURL struct {
		QueryKeys []string `json:"query_keys"`
	} `json:"request_url"`
	Audience string `json:"audience"`
	Answer   struct {
		Status      int               `json:"status"`
		ContentType string            `json:"content_type"`
		Body        map[string]string `json:"body"`
	} `json:"answer"`
	JWT struct {
		Header map[string]string `json:"header"`
		Claims map[string]any    `json:"claims"`
	} `json:"jwt"`
	Refused struct {
		RequestToken string          `json:"request_token"`
		Status       int             `json:"status"`
		ContentType  string          `json:"content_type"`
		Body         json.RawMessage `json:"body"`
	} `json:"refused"`
}

func readActionsFixture(t *testing.T) actionsFixture {
	t.Helper()
	raw, err := os.ReadFile("testdata/github-actions-token.json")
	if err != nil {
		t.Fatalf("read the GitHub fixture: %v", err)
	}
	var fixture actionsFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("read the GitHub fixture: %v", err)
	}
	if fixture.Answer.Body["value"] != "${jwt}" || len(fixture.RequestURL.QueryKeys) == 0 {
		t.Fatalf("the GitHub fixture's answer is %v with the query keys %v; want the ${jwt} placeholder and the URL's own keys", fixture.Answer.Body, fixture.RequestURL.QueryKeys)
	}
	return fixture
}

var runTokenKey = sync.OnceValues(func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) })

func signRunToken(fixture actionsFixture) (string, error) {
	key, err := runTokenKey()
	if err != nil {
		return "", err
	}
	claims := maps.Clone(fixture.JWT.Claims)
	claims["jti"] = rand.Text()
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.SignatureAlgorithm(fixture.JWT.Header["alg"]), Key: jose.JSONWebKey{Key: key, KeyID: fixture.JWT.Header["kid"]}},
		(&jose.SignerOptions{}).WithType(jose.ContentType(fixture.JWT.Header["typ"])).WithHeader("x5t", fixture.JWT.Header["x5t"]),
	)
	if err != nil {
		return "", err
	}
	signed, err := signer.Sign(payload)
	if err != nil {
		return "", err
	}
	return signed.CompactSerialize()
}

type actionsRequest struct {
	Method, Path, Authorization string
	Query                       url.Values
}

type stubGitHub struct {
	requestURL string
	mu         sync.Mutex
	requests   []actionsRequest
	answered   []string
}

func newStubGitHub(t *testing.T, fixture actionsFixture) *stubGitHub {
	t.Helper()
	stub := &stubGitHub{}
	base := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		stub.mu.Lock()
		defer stub.mu.Unlock()
		stub.requests = append(stub.requests, actionsRequest{
			Method: r.Method, Path: r.URL.Path, Authorization: r.Header.Get("Authorization"), Query: r.URL.Query(),
		})
		if r.Header.Get("Authorization") != "bearer "+actionsRequestToken {
			w.Header().Set("Content-Type", fixture.Refused.ContentType)
			w.WriteHeader(fixture.Refused.Status)
			_, _ = w.Write(fixture.Refused.Body)
			return
		}
		token, err := signRunToken(fixture)
		if err != nil {
			t.Errorf("sign a run token: %v", err)
			http.Error(w, "no token signed", http.StatusInternalServerError)
			return
		}
		stub.answered = append(stub.answered, token)
		body := maps.Clone(fixture.Answer.Body)
		for member, value := range body {
			if value == "${jwt}" {
				body[member] = token
			}
		}
		w.Header().Set("Content-Type", fixture.Answer.ContentType)
		w.WriteHeader(fixture.Answer.Status)
		_ = json.NewEncoder(w).Encode(body)
	})
	stub.requestURL = base + "/idtoken?" + actionsQuery(fixture).Encode()
	return stub
}

func actionsQuery(fixture actionsFixture) url.Values {
	query := url.Values{}
	for _, key := range fixture.RequestURL.QueryKeys {
		query.Set(key, "example-"+key)
	}
	return query
}

func (s *stubGitHub) seen() ([]actionsRequest, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests), slices.Clone(s.answered)
}

func actionsIdentity(t *testing.T, fixture actionsFixture, requestURL, requestToken string) *GitHubActionsIdentity {
	return &GitHubActionsIdentity{RequestURL: requestURL, RequestToken: requestToken, Audience: fixture.Audience, HTTP: ownHTTPClient(t)}
}

func TestGitHubActionsIdentityAsksForItsAudienceWithTheRequestToken(t *testing.T) {
	t.Parallel()
	fixture := readActionsFixture(t)
	github := newStubGitHub(t, fixture)
	broker := newStubBroker(t, func(int, url.Values) (int, map[string]any) {
		return 200, map[string]any{
			"acc" + "ess_token": "dispatch-token-for-the-run", "token_type": "DPoP",
			"issued_token_type": "urn:ietf:params:oauth:token-type:access_token", "expires_in": 900,
		}
	})
	client, err := New(Config{
		BrokerURL: broker.Address(), Key: testKey(t),
		Subject: actionsIdentity(t, fixture, github.requestURL, actionsRequestToken),
		HTTP:    &http.Client{Transport: ownTransport(t)},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	token, err := client.Token(context.Background())
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if token.AccessToken != "dispatch-token-for-the-run" {
		t.Errorf("the client held %q, want the token the broker answered", token.AccessToken)
	}

	requests, answered := github.seen()
	if len(requests) != 1 || len(answered) != 1 {
		t.Fatalf("GitHub was asked %d times and answered %d tokens, want one of each", len(requests), len(answered))
	}
	asked := requests[0]
	if asked.Method != http.MethodGet || asked.Path != "/idtoken" {
		t.Errorf("GitHub was asked %s %s, want GET at the request URL's own path", asked.Method, asked.Path)
	}
	want := actionsQuery(fixture)
	want.Set("audience", fixture.Audience)
	if asked.Query.Encode() != want.Encode() {
		t.Errorf("GitHub was asked with the query %q, want the request URL's own with the audience added: %q", asked.Query.Encode(), want.Encode())
	}
	if asked.Authorization != "bearer "+actionsRequestToken {
		t.Errorf("GitHub was asked with Authorization %q, want the job's request token as its bearer", asked.Authorization)
	}

	trades := broker.Requests()
	if len(trades) != 1 {
		t.Fatalf("the broker saw %d trades, want one", len(trades))
	}
	if got := trades[0].Form.Get("subject_token"); got != answered[0] {
		t.Errorf("the trade carried the subject token %q, want the one GitHub answered", got)
	}
	if got := trades[0].Form.Get("subject_token_type"); got != oauthwire.SubjectTokenTypeGitHub {
		t.Errorf("the trade presented the run's token as %q, want %q", got, oauthwire.SubjectTokenTypeGitHub)
	}
}

func TestGitHubActionsIdentityAsksAgainForEveryToken(t *testing.T) {
	t.Parallel()
	fixture := readActionsFixture(t)
	github := newStubGitHub(t, fixture)
	identity := actionsIdentity(t, fixture, github.requestURL, actionsRequestToken)
	var got []string
	for range 2 {
		token, tokenType, err := identity.Token(context.Background())
		if err != nil {
			t.Fatalf("Token: %v", err)
		}
		if tokenType != oauthwire.SubjectTokenTypeGitHub {
			t.Errorf("the token type is %q, want %q", tokenType, oauthwire.SubjectTokenTypeGitHub)
		}
		got = append(got, token)
	}
	requests, answered := github.seen()
	if len(requests) != 2 {
		t.Fatalf("GitHub was asked %d times for two tokens, want twice", len(requests))
	}
	if !slices.Equal(got, answered) || got[0] == got[1] {
		t.Errorf("the identity answered %q, want each token GitHub answered, in turn: %q", got, answered)
	}
}

func TestGitHubActionsIdentityRefusalNamesItsStatusAndNothingItWasSent(t *testing.T) {
	t.Parallel()
	fixture := readActionsFixture(t)
	github := newStubGitHub(t, fixture)
	broker := newStubBroker(t, func(int, url.Values) (int, map[string]any) {
		return 200, map[string]any{"access_token": "never", "token_type": "DPoP", "expires_in": 60}
	})
	wrong := fixture.Refused.RequestToken + "-" + printedSecret
	client, err := New(Config{BrokerURL: broker.Address(), Key: testKey(t), Subject: actionsIdentity(t, fixture, github.requestURL, wrong), HTTP: &http.Client{Transport: ownTransport(t)}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = client.Token(context.Background())
	if err == nil {
		t.Fatal("the trade went ahead with a request token GitHub refused")
	}
	namesAll(t, "the refusal", err.Error(), ActionsIDTokenRequestURLVar, "HTTP 401")
	holdsNoSecret(t, "the refusal", err.Error())
	var answer map[string]any
	if err := json.Unmarshal(fixture.Refused.Body, &answer); err != nil {
		t.Fatal(err)
	}
	for _, said := range []string{answer["source"].(string), answer["errorMessage"].(string), "malformed", "statusCode"} {
		if strings.Contains(err.Error(), said) {
			t.Errorf("the refusal %q holds %q, which GitHub's answer said", err, said)
		}
	}
	if requests, _ := github.seen(); len(requests) != 1 {
		t.Errorf("GitHub was asked %d times, want once", len(requests))
	}
	if n := len(broker.Requests()); n != 0 {
		t.Errorf("the broker saw %d trades with no run token to show it, want none", n)
	}

	lost := actionsIdentity(t, fixture, "http://"+testport.Refused(t)+"/idtoken?sig="+printedSecret, actionsRequestToken)
	_, _, err = lost.Token(context.Background())
	if err == nil {
		t.Fatal("Token answered with no GitHub to ask")
	}
	namesAll(t, "the failed request", err.Error(), ActionsIDTokenRequestURLVar, redact.ClassRefused)
	holdsNoSecret(t, "the failed request", err.Error())
}

func TestGitHubActionsIdentityFollowsNoRedirect(t *testing.T) {
	t.Parallel()
	fixture := readActionsFixture(t)
	for _, status := range []int{
		http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			elsewhere := newStubGitHub(t, fixture)
			var asked atomic.Int64
			moving := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
				asked.Add(1)
				http.Redirect(w, r, elsewhere.requestURL, status)
			})
			_, _, err := actionsIdentity(t, fixture, moving+"/idtoken?"+actionsQuery(fixture).Encode(), actionsRequestToken).Token(context.Background())
			if err == nil {
				t.Fatal("Token took a redirect for a token")
			}
			namesAll(t, "the refusal", err.Error(), ActionsIDTokenRequestURLVar, "HTTP "+strconv.Itoa(status))
			if n := asked.Load(); n != 1 {
				t.Errorf("the request URL was asked %d times, want once", n)
			}
			if requests, _ := elsewhere.seen(); len(requests) != 0 {
				t.Errorf("the redirect's target was asked %d times, want none", len(requests))
			}
		})
		t.Run(http.StatusText(status)+" within the same origin", func(t *testing.T) {
			var asked atomic.Int64
			moving := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
				asked.Add(1)
				if r.URL.Path == "/idtoken" {
					http.Redirect(w, r, "/_apis/collect", status)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]string{"value": "token-from-the-redirect"})
			})
			token, _, err := actionsIdentity(t, fixture, moving+"/idtoken", actionsRequestToken).Token(t.Context())
			if token != "" || err == nil {
				t.Fatalf("Token = %q, %v; want no token and a redirect refusal", token, err)
			}
			namesAll(t, "the refusal", err.Error(), "HTTP "+strconv.Itoa(status))
			if n := asked.Load(); n != 1 {
				t.Errorf("the runner's origin was asked %d times, want only the original request", n)
			}
		})
	}
}

func TestGitHubActionsIdentityRefusesAPlainHTTPRequestURLOffLoopback(t *testing.T) {
	t.Parallel()
	fixture := readActionsFixture(t)
	var sent atomic.Int64
	recording := &http.Client{Transport: roundtrip.Func(func(*http.Request) (*http.Response, error) {
		sent.Add(1)
		return nil, context.Canceled
	})}
	for _, requestURL := range []string{
		"http://token.actions.example/idtoken?api-version=" + printedSecret,
		"http://127.0.0.1.example/idtoken?api-version=2.0",
		"http://localhost.example/idtoken?api-version=2.0",
		"ftp://token.actions.example/idtoken?api-version=2.0",
		"token.actions.example/idtoken?api-version=" + printedSecret,
		"http://[::1/idtoken?api-version=" + printedSecret,
	} {
		t.Run(requestURL, func(t *testing.T) {
			identity := actionsIdentity(t, fixture, requestURL, actionsRequestToken)
			identity.HTTP = recording
			_, _, err := identity.Token(context.Background())
			if err == nil {
				t.Fatal("Token asked a request URL that is not https")
			}
			namesAll(t, "the refusal", err.Error(), ActionsIDTokenRequestURLVar, "https")
			holdsNoSecret(t, "the refusal", err.Error())
			if n := sent.Load(); n != 0 {
				t.Errorf("%d requests were sent, want none", n)
			}
		})
	}
	github := newStubGitHub(t, fixture)
	if _, _, err := actionsIdentity(t, fixture, github.requestURL, actionsRequestToken).Token(context.Background()); err != nil {
		t.Fatalf("Token at %s: %v; want a loopback request URL asked", github.requestURL, err)
	}
}

func TestGitHubActionsIdentityRefusesAnAnswerWithNoValue(t *testing.T) {
	t.Parallel()
	fixture := readActionsFixture(t)
	said := map[string]string{}
	for _, row := range []struct{ name, body, fault string }{
		{"no value", `{}`, "no value"},
		{"an empty value", `{"value":""}`, "no value"},
		{"no JSON", printedSecret, "not JSON"},
		{"control: a value", `{"value":"job.oidc.token"}`, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			github := newRawServer(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", fixture.Answer.ContentType)
				_, _ = w.Write([]byte(row.body))
			})
			token, _, err := actionsIdentity(t, fixture, github+"/idtoken?"+actionsQuery(fixture).Encode(), actionsRequestToken).Token(context.Background())
			if row.fault == "" {
				if err != nil || token != "job.oidc.token" {
					t.Fatalf("control: Token = %q, %v; want the answer's value", token, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Token took %s for a token", row.body)
			}
			namesAll(t, "the refusal", err.Error(), ActionsIDTokenRequestURLVar)
			holdsNoSecret(t, "the refusal", err.Error())
			for fault, before := range said {
				if (fault == row.fault) != (before == err.Error()) {
					t.Errorf("the refusal for %s is %q, and for %s %q; want one refusal per fault", row.fault, err, fault, before)
				}
			}
			said[row.fault] = err.Error()
		})
	}
}
