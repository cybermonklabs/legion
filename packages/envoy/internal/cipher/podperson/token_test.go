package podperson_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/podperson"
)

const (
	podAccount   = "pod-reader@example-project.iam.gserviceaccount.com"
	defaultToken = "pod-default-token-5d2e"
	mintedToken  = "minted-cluster-token-8a41"
)

var mintPath = regexp.MustCompile(`^/v1/projects/-/serviceAccounts/([^/]+):generateAccessToken$`)

type refusal struct {
	status int
	body   string
}

var (
	mintDenied = refusal{http.StatusForbidden, `{"error":{"code":403,"message":"Permission 'iam.serviceAccounts.getAccessToken' denied on resource (or it may not exist).","status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"IAM_PERMISSION_DENIED","domain":"iam.googleapis.com","metadata":{"permission":"iam.serviceAccounts.getAccessToken"}}]}}`}
)

type mintCall struct {
	method, account, bearer, contentType string
	scope                                []string
	lifetime                             string
}

type iam struct {
	server *httptest.Server

	mu        sync.Mutex
	refused   *refusal
	expiresIn time.Duration
	noExpiry  bool
	mints     []mintCall
}

func newIAM(t *testing.T) *iam {
	t.Helper()
	g := &iam{expiresIn: time.Hour}
	g.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Scope    []string `json:"scope"`
			Lifetime string   `json:"lifetime"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		call := mintCall{method: r.Method, bearer: r.Header.Get("Authorization"), contentType: r.Header.Get("Content-Type"), scope: body.Scope, lifetime: body.Lifetime}
		if match := mintPath.FindStringSubmatch(r.URL.Path); match != nil {
			call.account = match[1]
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		g.mints = append(g.mints, call)
		if g.refused != nil {
			w.WriteHeader(g.refused.status)
			_, _ = io.WriteString(w, g.refused.body)
			return
		}
		answer := map[string]string{"accessToken": mintedToken}
		if !g.noExpiry {
			answer["expireTime"] = time.Now().Add(g.expiresIn).UTC().Format(time.RFC3339)
		}
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(g.server.Close)
	return g
}

func podToken() oauth2.TokenSource {
	return oauth2.StaticTokenSource(&oauth2.Token{AccessToken: defaultToken, TokenType: "Bearer"})
}

func (g *iam) source(account string) oauth2.TokenSource {
	return g.sourceWith(account, podToken())
}

func (g *iam) sourceWith(account string, own oauth2.TokenSource) oauth2.TokenSource {
	return podperson.NewTokenSource(podperson.TokenOptions{Account: account, IAMCredentialsURL: g.server.URL, HTTP: g.server.Client(), Default: own})
}

func (g *iam) refuse(answer *refusal) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refused = answer
}

func (g *iam) minted() []mintCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.mints)
}

type noToken struct{}

func (noToken) Token() (*oauth2.Token, error) {
	return nil, errors.New("google: could not find default credentials, read from " + defaultToken)
}

func TestTheTokenIsThePodAccountsWithTheClusterScopes(t *testing.T) {
	g := newIAM(t)
	token, err := g.source(podAccount).Token()
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if token.AccessToken != mintedToken {
		t.Fatalf("Token = %q, want the token IAM minted", token.AccessToken)
	}
	if until := time.Until(token.Expiry); until < 59*time.Minute || until > time.Hour {
		t.Fatalf("the token ends in %v, want the hour IAM's expireTime names", until)
	}
	mints := g.minted()
	if len(mints) != 1 {
		t.Fatalf("IAM was asked %d mints, want 1", len(mints))
	}
	mint := mints[0]
	if mint.method != http.MethodPost || mint.account != podAccount {
		t.Fatalf("IAM was asked %s for account %q, want POST generateAccessToken for %s, the pod account", mint.method, mint.account, podAccount)
	}
	if !slices.Equal(mint.scope, podperson.Scopes) || mint.lifetime != "3600s" {
		t.Fatalf("the mint asked for scope %v and lifetime %q, want exactly %v and 3600s", mint.scope, mint.lifetime, podperson.Scopes)
	}
	if mint.bearer != "Bearer "+defaultToken || mint.contentType != "application/json" {
		t.Fatalf("the mint carried Authorization %q and Content-Type %q, want the pod's own token and application/json", mint.bearer, mint.contentType)
	}
}

func TestTheMintedTokenIsReusedUntilItEnds(t *testing.T) {
	for _, tc := range []struct {
		name      string
		expiresIn time.Duration
		mints     int
	}{
		{"an hour left", time.Hour, 1},
		{"about to end", 5 * time.Second, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newIAM(t)
			g.expiresIn = tc.expiresIn
			source := g.source(podAccount)
			for range 2 {
				if _, err := source.Token(); err != nil {
					t.Fatalf("Token: %v", err)
				}
			}
			if got := len(g.minted()); got != tc.mints {
				t.Fatalf("two tokens with %v left took %d mints, want %d", tc.expiresIn, got, tc.mints)
			}
		})
	}
}

func TestEachTokenRefusalNamesItsCause(t *testing.T) {
	for _, tc := range []struct {
		name    string
		account string
		own     oauth2.TokenSource
		setUp   func(*iam)
		is      error
		names   []string
		mints   int
	}{
		{"no pod account", "", podToken(), func(*iam) {}, podperson.ErrNoAccount, []string{"no person pod account"}, 0},
		{"no pod credential", podAccount, noToken{}, func(*iam) {}, nil, []string{"own Google credentials gave no token"}, 0},
		{"a refused mint", podAccount, podToken(), func(g *iam) { g.refuse(&mintDenied) }, nil, []string{podAccount, "403", "IAM_PERMISSION_DENIED"}, 1},
		{"a token with no end", podAccount, podToken(), func(g *iam) { g.noExpiry = true }, nil, []string{"expireTime"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newIAM(t)
			tc.setUp(g)
			token, err := g.sourceWith(tc.account, tc.own).Token()
			if err == nil {
				t.Fatalf("Token = %v, want a refusal", token)
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Fatalf("Token's error %v is not %v", err, tc.is)
			}
			for _, name := range tc.names {
				if !strings.Contains(err.Error(), name) {
					t.Errorf("Token's error %q does not name %q", err, name)
				}
			}
			for _, secret := range []string{defaultToken, mintedToken} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("Token's error %q quotes a token", err)
				}
			}
			if got := len(g.minted()); got != tc.mints {
				t.Fatalf("IAM was asked %d mints, want %d", got, tc.mints)
			}
		})
	}
}
