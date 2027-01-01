package main

import (
	"slices"
	"strings"
	"testing"
)

func httpOAuthRowsAt(w *world) map[string][]row {
	out := map[string][]row{}
	for _, r := range w.httpOAuthRows(w.routes()) {
		out[r.From[0].Expr] = append(out[r.From[0].Expr], r)
	}
	return out
}

// A call site whose request reaches the client call through two wrapper chains is one row: as
// Legion's rawRoleFileAt calls GetRaw or GetRawBounded, both of which reach one Do through getRaw
// and exchange. Its how names the other chain.
func TestHTTPClientOneRowPerCallSite(t *testing.T) {
	w := fixture(t, "", `
import ("context"; "net/http")
const rolesDir = "/contents/.legion/roles"
type Client struct{ API string }
func HTTPClient() *http.Client { return http.DefaultClient }
func (c Client) GetRaw(ctx context.Context, path string) (string, error) { return c.getRaw(ctx, path, 0) }
func (c Client) GetRawBounded(ctx context.Context, path string, most int64) (string, error) {
	return c.getRaw(ctx, path, most+1)
}
func (c Client) getRaw(ctx context.Context, path string, limit int64) (string, error) {
	_, err := c.exchange(ctx, HTTPClient(), http.MethodGet, c.API+path)
	return "", err
}
func (c Client) exchange(ctx context.Context, through *http.Client, method, target string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return 0, err
	}
	resp, err := through.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}
func rawRoleFileAt(ctx context.Context, github Client, role string) (string, error) {
	path := rolesDir + "/" + role
	if role == "legion" {
		return github.GetRaw(ctx, path)
	}
	return github.GetRawBounded(ctx, path, 1<<20)
}
func readRoleFileAt(ctx context.Context, github Client, role string) (string, error) {
	return rawRoleFileAt(ctx, github, role)
}
func definitions(ctx context.Context, github Client, role string) (string, error) {
	return readRoleFileAt(ctx, github, role)
}
`)
	const site = `readRoleFileAt(ctx, github, role)`
	var at []row
	for _, r := range w.httpClients(w.routes()) {
		if r.From[0].Expr == site {
			at = append(at, r)
		}
	}
	if len(at) != 1 {
		t.Fatalf("the call site sends one request, so one row; got %d: %+v", len(at), at)
	}
	how := at[0].Via[0].How
	if at[0].Name != "GET /contents/.legion/roles/{x}" || !strings.Contains(at[0].Join.Detail, ".GetRaw in ") ||
		!strings.Contains(how, "; the same request also goes through (*net/http.Client).Do in (example.org/fixture.Client).exchange in (example.org/fixture.Client).getRaw in (example.org/fixture.Client).GetRawBounded in example.org/fixture.rawRoleFileAt in example.org/fixture.readRoleFileAt") {
		t.Errorf("the row names the other wrapper chain in its how: %+v", at[0])
	}
}

// The pod launcher's metadata server: Token on a cached externalaccount source sends the token
// exchange to the TokenURL the config literal sets, cmp.Or(a field only tests write, a constant),
// and, when the code sets one, the service account impersonation URL. Both hosts are fixed, so
// both rows reach their service's thing; the how names the constant and the config literal.
func TestHTTPOAuthFixedTokenURL(t *testing.T) {
	w := httpSDKFixture(t, `
import (
	"cmp"
	"context"
	"net/url"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google/externalaccount"
)
const STSTokenURL = "https://sts.googleapis.com/v1/token"
type Config struct {
	ServiceAccount      string
	tokenFile, tokenURL string
}
type server struct {
	ctx                                   context.Context
	mu                                    sync.Mutex
	tokenURL, impersonationURL, tokenFile string
	sources                               map[string]oauth2.TokenSource
}
func newServer(ctx context.Context, cfg Config) *server {
	var impersonationURL string
	if cfg.ServiceAccount != "" {
		impersonationURL = "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/" +
			url.PathEscape(cfg.ServiceAccount) + ":generateAccessToken"
	}
	return &server{ctx: ctx, impersonationURL: impersonationURL, tokenFile: cfg.tokenFile,
		tokenURL: cmp.Or(cfg.tokenURL, STSTokenURL), sources: map[string]oauth2.TokenSource{}}
}
func (s *server) tokenSource(key string) (oauth2.TokenSource, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if source, ok := s.sources[key]; ok {
		return source, nil
	}
	source, err := externalaccount.NewTokenSource(s.ctx, externalaccount.Config{
		Audience:                       "identitynamespace:pool:provider",
		SubjectTokenType:               "urn:ietf:params:oauth:token-type:jwt",
		TokenURL:                       s.tokenURL,
		ServiceAccountImpersonationURL: s.impersonationURL,
		CredentialSource:               &externalaccount.CredentialSource{File: s.tokenFile},
	})
	if err != nil {
		return nil, err
	}
	source = oauth2.ReuseTokenSourceWithExpiry(nil, source, time.Minute)
	s.sources[key] = source
	return source, nil
}
func (s *server) token(key string) (*oauth2.Token, error) {
	source, err := s.tokenSource(key)
	if err != nil {
		return nil, err
	}
	return source.Token()
}
func Token(s *server, key string) (*oauth2.Token, error) { return s.token(key) }
`)
	rows := httpOAuthRowsAt(w)
	got := map[string]row{}
	for _, r := range rows[`source.Token()`] {
		got[r.Name] = r
	}
	if len(got) != 2 {
		t.Fatalf("Token sends to the token exchange and the impersonation URL: %+v", rows)
	}
	sts := got["POST /v1/token"]
	if to, ok := sts.To.(httpThingEnd); !ok || to.Thing != "outside|Google Security Token Service" ||
		!strings.Contains(sts.Via[0].How, "golang.org/x/oauth2/google/externalaccount.NewTokenSource at fixture.go:") ||
		!strings.Contains(sts.Via[0].How, "its TokenURL is field tokenURL of parameter cfg of example.org/fixture.newServer (by default https://sts.googleapis.com/v1/token); that value is field tokenURL of server, stored at fixture.go:") ||
		!strings.Contains(sts.Via[0].How, "field tokenURL of Config, which no code outside _test.go files writes") ||
		!strings.Contains(sts.Via[0].How, "constant example.org/fixture.STSTokenURL") {
		t.Errorf("the token exchange reaches the Security Token Service by default, naming the constant: %+v", sts)
	}
	iam := got["POST /v1/projects/-/serviceAccounts/{x}"]
	if to, ok := iam.To.(httpThingEnd); !ok || to.Thing != "outside|Google IAM Credentials" ||
		!strings.Contains(iam.Via[0].How, "its ServiceAccountImpersonationURL is ") ||
		!strings.Contains(iam.Via[0].How, "on other paths the ServiceAccountImpersonationURL is empty") {
		t.Errorf("the impersonation, when the code sets its URL, reaches IAM Credentials: %+v", iam)
	}
	if !slices.ContainsFunc(w.httpCallRows(w.routes()), func(r row) bool {
		to, ok := r.To.(httpThingEnd)
		return r.Name == "POST /v1/token" && ok && to.Thing == "outside|Google Security Token Service"
	}) {
		t.Error("the http rows leave out the oauth2 token request rows")
	}
}

// A token URL the code builds at run time stays open: a Config endpoint that is a parameter, and a
// cmp.Or default that code outside tests replaces (the row names the write). A runtime base with
// a fixed path joins the route that path matches, as a client request does; with no such route
// the row is open and says so.
func TestHTTPOAuthRuntimeTokenURLStaysOpen(t *testing.T) {
	rows := httpOAuthRowsAt(httpSDKFixture(t, `
import (
	"cmp"
	"context"
	"os"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google/externalaccount"
)
func Discovered(ctx context.Context, tokenURL, code string) (*oauth2.Token, error) {
	cfg := &oauth2.Config{ClientID: "client", Endpoint: oauth2.Endpoint{TokenURL: tokenURL}}
	return cfg.Exchange(ctx, code)
}
type Broker struct{ URL string }
func (b *Broker) oauthConfig() *oauth2.Config {
	return &oauth2.Config{ClientID: "client", Endpoint: oauth2.Endpoint{TokenURL: b.URL + "/v1/oauth/token"}}
}
func (b *Broker) Redeem(ctx context.Context, refresh string) (*oauth2.Token, error) {
	return b.oauthConfig().TokenSource(ctx, &oauth2.Token{RefreshToken: refresh}).Token()
}
type Settings struct{ stsURL string }
func Load() Settings { return Settings{stsURL: os.Getenv("STS_URL")} }
func (s Settings) Exchange(ctx context.Context) (*oauth2.Token, error) {
	source, err := externalaccount.NewTokenSource(ctx, externalaccount.Config{
		Audience: "aud", SubjectTokenType: "urn:ietf:params:oauth:token-type:jwt",
		TokenURL:         cmp.Or(s.stsURL, "https://sts.googleapis.com/v1/token"),
		CredentialSource: &externalaccount.CredentialSource{File: "/var/run/token"},
	})
	if err != nil {
		return nil, err
	}
	return source.Token()
}
func Static() (*oauth2.Token, error) {
	return oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "t"}).Token()
}
`))
	one := func(expr string) row {
		t.Helper()
		if len(rows[expr]) != 1 {
			t.Fatalf("one row at %s: %+v", expr, rows)
		}
		return rows[expr][0]
	}
	exchange := one(`cfg.Exchange(ctx, code)`)
	if open, ok := exchange.To.(openEnd); !ok || exchange.Name != "POST (runtime path)" ||
		!strings.Contains(open.Reason, "parameter tokenURL of example.org/fixture.Discovered") {
		t.Errorf("an endpoint a parameter gives stays open and names it: %+v", exchange)
	}
	redeem := one(`b.oauthConfig().TokenSource(ctx, &oauth2.Token{RefreshToken: refresh}).Token()`)
	if open, ok := redeem.To.(openEnd); !ok || redeem.Name != "POST /v1/oauth/token" ||
		!strings.Contains(open.Reason, "no route registered in the loaded Go code serves POST /v1/oauth/token") ||
		!strings.Contains(redeem.Via[0].How, "the base URL is field URL of Broker, known only at run time") {
		t.Errorf("a runtime base with a fixed path is matched against the routes: %+v", redeem)
	}
	replaced := one(`source.Token()`)
	if open, ok := replaced.To.(openEnd); !ok ||
		!strings.Contains(open.Reason, "the URL names sts.googleapis.com by default, a server outside the loaded Go code, but the code can replace the default: field stsURL of Settings, which the code sets at fixture.go:") {
		t.Errorf("a default that code outside tests replaces stays open and names the write: %+v", replaced)
	}
	if len(rows[`oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "t"}).Token()`]) != 0 {
		t.Errorf("a static token source sends nothing: %+v", rows)
	}
}
