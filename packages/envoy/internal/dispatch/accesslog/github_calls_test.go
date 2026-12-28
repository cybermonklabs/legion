package accesslog_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// githubCalls is the github_calls an access-log line writes.
var githubCalls = regexp.MustCompile(` github_calls=(\d+)(?: |$)`)

// The access line counts, as github_calls, the requests its request sent to GitHub on its own
// context through Dispatch's GitHub clients, the App's (githubapp) and the account link's
// (githuboauth), a 304 revalidation among them. A request that sends none writes 0, as db_calls
// does. A read run on a context Detached masks adds nothing, and nor does the request to the
// storage GitHub redirects an artifact's download to, which is no request to GitHub, though the
// fake answers each. A redirect the client follows within GitHub's API is two requests, and a
// GraphQL query is one. A lookup the shared rate limit holds sends nothing and adds nothing. Reads
// sent from several goroutines of one request each add one, and the race detector sees the adds.
func TestTheAccessLineCountsTheRequestsGitHubCalls(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate the App's key: %v", err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	const (
		token = "ghs_accesslog"
		pull  = "/repos/acme/widgets/pulls/7"
		moved = "/repos/acme/gadgets/pulls/7"
		etag  = `"pull-7"`
		limit = 1 << 20
	)
	for _, row := range []struct {
		name  string
		serve func(t *testing.T, ctx context.Context, app *githubapp.Client, link *githuboauth.Client)
		// options are the App client's (githubapp.New).
		options []githubapp.Option
		// calls is the line's github_calls, and received the requests the fake answered.
		calls    int
		received []string
	}{
		{name: "a request that sends two, one through each client",
			serve: func(t *testing.T, ctx context.Context, app *githubapp.Client, link *githuboauth.Client) {
				if _, status, _, err := app.ReadConditionalWithin(ctx, token, pull, etag, limit); err != nil || status != http.StatusNotModified {
					t.Errorf("the revalidation answered %d, %v; want 304", status, err)
				}
				if user, err := link.User(ctx, "ghu_accesslog"); err != nil || user.Login != "octocat" {
					t.Errorf("the account read answered %+v, %v; want octocat", user, err)
				}
			},
			calls: 2, received: []string{"GET " + pull, "GET /user"}},
		{name: "a request that sends none",
			serve: func(*testing.T, context.Context, *githubapp.Client, *githuboauth.Client) {}},
		{name: "a read run on a context Detached masks",
			serve: func(t *testing.T, ctx context.Context, app *githubapp.Client, _ *githuboauth.Client) {
				if _, status, _, err := app.ReadConditionalWithin(accesslog.Detached(ctx), token, pull, "", limit); err != nil || status != http.StatusOK {
					t.Errorf("the read answered %d, %v; want 200", status, err)
				}
			},
			received: []string{"GET " + pull}},
		{name: "an artifact's download, whose storage is no GitHub",
			serve: func(t *testing.T, ctx context.Context, app *githubapp.Client, _ *githuboauth.Client) {
				if body, status, _, err := app.ArtifactZip(ctx, token, "acme", "widgets", 9, limit); err != nil || status != http.StatusOK || string(body) != "zip" {
					t.Errorf("the download answered %q, %d, %v; want storage's zip", body, status, err)
				}
			},
			calls: 1, received: []string{"GET /repos/acme/widgets/actions/artifacts/9/zip", "GET /storage/artifact-9"}},
		{name: "a REST read GitHub redirects within its API",
			serve: func(t *testing.T, ctx context.Context, app *githubapp.Client, _ *githuboauth.Client) {
				if body, status, _, err := app.Read(ctx, token, moved); err != nil || status != http.StatusOK || string(body) != `{"number":7}` {
					t.Errorf("the read answered %q, %d, %v; want the pull it was redirected to", body, status, err)
				}
			},
			calls: 2, received: []string{"GET " + moved, "GET " + pull}},
		{name: "a GraphQL query",
			serve: func(t *testing.T, ctx context.Context, app *githubapp.Client, _ *githuboauth.Client) {
				if _, status, _, err := app.GraphQL(ctx, token, "query{viewer{login}}", nil); err != nil || status != http.StatusOK {
					t.Errorf("the query answered %d, %v; want 200", status, err)
				}
			},
			calls: 1, received: []string{"POST /graphql"}},
		{name: "an installation lookup the shared rate limit holds",
			options: []githubapp.Option{githubapp.WithLimits(appHeld{})},
			serve: func(t *testing.T, ctx context.Context, app *githubapp.Client, _ *githuboauth.Client) {
				_, err := app.ListInstallations(ctx)
				if limited, ok := githubapp.AsRateLimit(err); !ok || !limited.Held {
					t.Errorf("the lookup answered %v; want the held rate limit", err)
				}
			}},
		{name: "reads sent from 8 goroutines of one request",
			serve: func(t *testing.T, ctx context.Context, app *githubapp.Client, _ *githuboauth.Client) {
				var reads sync.WaitGroup
				for range 8 {
					reads.Go(func() {
						if _, status, _, err := app.Read(ctx, token, pull); err != nil || status != http.StatusOK {
							t.Errorf("a read answered %d, %v; want 200", status, err)
						}
					})
				}
				reads.Wait()
			},
			calls: 8, received: slices.Repeat([]string{"GET " + pull}, 8)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var received []string
			fake := githubtest.Serve(t, githubtest.Spec{
				Record: func(r *http.Request) {
					mu.Lock()
					defer mu.Unlock()
					received = append(received, r.Method+" "+r.URL.Path)
				},
				Handle: func(w http.ResponseWriter, r *http.Request) {
					switch r.Method + " " + r.URL.Path {
					case "GET " + pull:
						w.Header().Set("ETag", etag)
						if r.Header.Get("If-None-Match") == etag {
							w.WriteHeader(http.StatusNotModified)
							return
						}
						fmt.Fprint(w, `{"number":7}`)
					case "GET /user":
						fmt.Fprint(w, `{"id":42,"login":"octocat"}`)
					case "GET " + moved:
						http.Redirect(w, r, githubtest.URL(r, pull), http.StatusMovedPermanently)
					case "POST /graphql":
						fmt.Fprint(w, `{"data":{"viewer":{"login":"octocat"}}}`)
					case "GET /repos/acme/widgets/actions/artifacts/9/zip":
						http.Redirect(w, r, githubtest.URL(r, "/storage/artifact-9"), http.StatusFound)
					case "GET /storage/artifact-9":
						fmt.Fprint(w, "zip")
					default:
						githubtest.Unexpected(t, w, r)
					}
				},
			})
			app, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.accesslog", PEM: pemText}, fake.URL, row.options...)
			if err != nil {
				t.Fatalf("the App's client: %v", err)
			}
			link := githuboauth.New("Iv1.accesslog", "link-secret", fake.URL, fake.URL)
			logged := &logtest.Buffer{}
			accesslog.HandlerOn("/r", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				row.serve(t, r.Context(), app, link)
			}), nil, slog.New(slog.NewTextHandler(logged, nil)), nil).
				ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
			lines := accesslogtest.Lines(logged.String())
			if len(lines) != 1 {
				t.Fatalf("want one access-log line, got %d: %q", len(lines), lines)
			}
			match := githubCalls.FindStringSubmatch(lines[0])
			if match == nil {
				t.Fatalf("access-log line %q writes no github_calls", lines[0])
			}
			if calls, _ := strconv.Atoi(match[1]); calls != row.calls {
				t.Errorf("github_calls = %d, want %d: %q", calls, row.calls, lines[0])
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(received, row.received) {
				t.Errorf("the fake answered %q, want %q", received, row.received)
			}
		})
	}
}

// appHeld is the shared ledger of GitHub's rate limits (githubapp.Limits) with a limit in force on
// the App's scope for the next hour and on no other scope, and that records nothing.
type appHeld struct{}

func (appHeld) InForce(_ context.Context, scopes ...string) (limitstate.Limit, bool, error) {
	for _, scope := range scopes {
		if scope == githubapp.AppScope {
			return limitstate.Limit{Scope: scope, Until: time.Now().Add(time.Hour), Wait: time.Hour}, true, nil
		}
	}
	return limitstate.Limit{}, false, nil
}

func (h appHeld) SharedInForce(ctx context.Context, scopes ...string) (limitstate.Limit, bool, error) {
	return h.InForce(ctx, scopes...)
}

func (h appHeld) Held(ctx context.Context, scope string) ([]limitstate.Limit, error) {
	limit, found, err := h.InForce(ctx, scope)
	if !found {
		return nil, err
	}
	return []limitstate.Limit{limit}, nil
}

func (appHeld) Record(context.Context, string, time.Duration, githubrate.Cause) (limitstate.Limit, error) {
	return limitstate.Limit{}, nil
}

func (appHeld) RecordRESTPrimary(context.Context, string, time.Duration, githubrate.Cause) (limitstate.Limit, error) {
	return limitstate.Limit{}, nil
}

func (appHeld) Strike(context.Context, string, time.Duration, githubrate.Cause) (limitstate.Limit, error) {
	return limitstate.Limit{}, nil
}
