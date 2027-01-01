package daemon

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
)

// The GitHub requests the daemon sends over one hour beside its own calls, counted at a stub GitHub
// by the budget each request charges. This file is the same at main, whose sampler reads the
// counters, and at the branch that takes readings from replies; startDaemonRateReadingsForRequests,
// in rate_reading_requests_adapter_test.go, starts each tree's readings. The hour runs in a synctest
// bubble, so each tree's own timers run on one fake clock.

type daemonRateRequestCount struct {
	Charged, AppJWT, Free, NotModified, Total, Ordinary int
}

type daemonRateRequestInstallation struct {
	id, owner, repository string
	listedFrom            time.Duration
}

type daemonRateRequestGitHub struct {
	t             *testing.T
	start         time.Time
	installations []daemonRateRequestInstallation
	mu            sync.Mutex
	count         daemonRateRequestCount
	routes        map[string]int
	tokens        map[string]string
	used          map[string]int
}

func (g *daemonRateRequestGitHub) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	g.serve(w, r)
	if r.Body != nil {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
	}
	return w.Result(), nil
}

func (g *daemonRateRequestGitHub) installation(match func(daemonRateRequestInstallation) bool) (daemonRateRequestInstallation, bool) {
	for _, installation := range g.installations {
		if match(installation) {
			return installation, true
		}
	}
	return daemonRateRequestInstallation{}, false
}

func (g *daemonRateRequestGitHub) serve(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	authorization := strings.TrimPrefix(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), "token ")
	jwt := strings.Count(authorization, ".") == 2
	var permissions map[string]string
	if jwt && strings.HasSuffix(path, "/access_tokens") {
		permissions = exchangeBody(g.t, r)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	route := r.Method + " " + path
	g.count.Total++
	etag := ""
	if strings.HasSuffix(path, "/actions/workflows") || path == "/installation/repositories" {
		etag = `"` + path + `"`
	}
	switch {
	case path == "/rate_limit":
		g.count.Free++
	case r.Method == http.MethodGet && etag != "" && r.Header.Get("If-None-Match") == etag:
		g.count.NotModified++
		g.routes[route+" 304"]++
		w.WriteHeader(http.StatusNotModified)
		return
	case jwt:
		g.count.AppJWT++
	default:
		g.count.Charged++
	}
	g.routes[route]++
	if jwt {
		switch {
		case path == "/app":
			fmt.Fprint(w, `{"id":1,"slug":"legion-implementer"}`)
		case path == "/app/installations":
			entries := []string{}
			if page := r.URL.Query().Get("page"); page == "" || page == "1" {
				for _, installation := range g.installations {
					if !time.Now().Before(g.start.Add(installation.listedFrom)) {
						entries = append(entries, fmt.Sprintf(`{"id":%s,"app_slug":"legion-implementer","account":{"login":%q},"permissions":{"contents":"write","metadata":"read"},"suspended_at":null}`,
							installation.id, installation.owner))
					}
				}
			}
			fmt.Fprintf(w, "[%s]", strings.Join(entries, ","))
		case strings.HasSuffix(path, "/installation"):
			owner, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(path, "/repos/"), "/orgs/"), "/users/"), "/")
			installation, ok := g.installation(func(i daemonRateRequestInstallation) bool {
				return i.owner == owner && !time.Now().Before(g.start.Add(i.listedFrom))
			})
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"Not Found"}`)
				return
			}
			fmt.Fprintf(w, `{"id":%s,"account":{"login":%q}}`, installation.id, installation.owner)
		case strings.HasSuffix(path, "/access_tokens"):
			id := strings.TrimSuffix(strings.TrimPrefix(path, "/app/installations/"), "/access_tokens")
			if _, ok := g.installation(func(i daemonRateRequestInstallation) bool { return i.id == id }); !ok {
				g.t.Errorf("GitHub was asked to mint a token of installation %q, which it does not hold", id)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			token := fmt.Sprintf("daemon-requests-%s-%d", id, len(g.tokens)+1)
			g.tokens[token] = id
			w.WriteHeader(http.StatusCreated)
			mintedToken(w, token, permissions)
		case strings.HasPrefix(path, "/app/installations/"):
			fmt.Fprintf(w, `{"id":%s,"permissions":{"contents":"write","metadata":"read"},"suspended_at":null}`, strings.TrimPrefix(path, "/app/installations/"))
		default:
			g.t.Errorf("GitHub was asked %s %s under the App's key, which the stub does not answer", r.Method, path)
			w.WriteHeader(http.StatusNotFound)
		}
		return
	}
	id, minted := g.tokens[authorization]
	installation, ok := g.installation(func(i daemonRateRequestInstallation) bool { return i.id == id })
	if !minted || !ok {
		g.t.Errorf("GitHub was asked %s %s with no token it minted", r.Method, path)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	reset := time.Now().Truncate(time.Hour).Add(time.Hour).Unix()
	if path != "/rate_limit" {
		g.used[id]++
	}
	header := w.Header()
	if etag != "" {
		header.Set("ETag", etag)
	}
	header.Set("X-RateLimit-Resource", githubrate.Core)
	header.Set("X-RateLimit-Limit", "5000")
	header.Set("X-RateLimit-Used", strconv.Itoa(g.used[id]))
	header.Set("X-RateLimit-Remaining", strconv.Itoa(5000-g.used[id]))
	header.Set("X-RateLimit-Reset", strconv.FormatInt(reset, 10))
	full := installation.owner + "/" + installation.repository
	switch {
	case path == "/installation/repositories":
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "repositories": []map[string]any{{"full_name": full}}})
	case path == "/repos/"+full+"/actions/workflows":
		fmt.Fprint(w, `{"total_count":0,"workflows":[]}`)
	case path == "/rate_limit":
		_ = json.NewEncoder(w).Encode(map[string]any{"resources": map[string]any{
			"core":    map[string]any{"limit": 5000, "used": g.used[id], "remaining": 5000 - g.used[id], "reset": reset},
			"graphql": map[string]any{"limit": 5000, "used": 0, "remaining": 5000, "reset": reset},
		}})
	case path == "/repos/"+full+"/pulls/1":
		g.count.Ordinary++
		fmt.Fprint(w, `{"number":1}`)
	case r.Method == http.MethodGet && path == "/users/legion-implementer[bot]":
		// appauth's one read of the App's bot user, for the commits its tokens write.
		fmt.Fprint(w, `{"id":41898282,"login":"legion-implementer[bot]"}`)
	default:
		g.t.Errorf("GitHub was asked %s %s, which the stub does not answer", r.Method, path)
		w.WriteHeader(http.StatusNotFound)
	}
}

var daemonRateRequestsKey = sync.OnceValue(func() string {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(fmt.Errorf("generate the request harness's App key: %w", err))
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
})

const daemonRateRequestsAPI = "https://github.test"

func measureDaemonRateReadingRequests(t *testing.T, steady bool, installations ...daemonRateRequestInstallation) (daemonRateRequestCount, map[string]int) {
	t.Helper()
	app := config.GitHubApp{AppID: "1", PrivateKey: daemonRateRequestsKey()}
	apps := config.GitHubApps{Implement: app, Review: app}
	var count daemonRateRequestCount
	var routes map[string]int
	base := clientBase
	t.Cleanup(func() {
		clientBase = base
		githubrest.SetTransport(nil)
	})
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(30 * time.Second)
		github := &daemonRateRequestGitHub{t: t, start: time.Now(), installations: installations,
			routes: map[string]int{}, tokens: map[string]string{}, used: map[string]int{}}
		clientBase = github
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		tokens := startDaemonRateReadingsForRequests(ctx, apps, daemonRateRequestsAPI, slog.New(slog.NewJSONHandler(io.Discard, nil)))
		calls := githubrate.WithCaller(ctx, callerOutbox)
		for minute := 0; minute <= 60; minute++ {
			synctest.Wait()
			for _, installation := range installations {
				if !steady {
					break
				}
				if time.Now().Before(github.start.Add(installation.listedFrom)) {
					// GitHub lists no installation of the App on this owner yet, so no call of the
					// daemon's reaches it.
					continue
				}
				lease, err := tokens.Token(calls, appauth.Implement, installation.owner)
				if err != nil {
					t.Fatalf("mint %s's token: %v", installation.owner, err)
				}
				repository := ghrepo.MustParse(installation.owner + "/" + installation.repository)
				if err := (githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(daemonRateRequestsAPI, repository)}).Get(calls, "/pulls/1", nil); err != nil {
					t.Fatalf("the ordinary call of %s answered: %v", repository, err)
				}
			}
			if minute < 60 {
				time.Sleep(time.Minute)
			}
		}
		synctest.Wait()
		cancel()
		synctest.Wait()
		tokens.Close()
		synctest.Wait()
		github.mu.Lock()
		defer github.mu.Unlock()
		count, routes = github.count, maps.Clone(github.routes)
	})
	return count, routes
}

// mainDaemonRateRequests is what each hour sent at main, where this harness starts main's sampler
// (rate_reading_requests_adapter_test.go there runs rateReader.run).
var mainDaemonRateRequests = map[string]daemonRateRequestCount{
	"steady":       {Charged: 208, AppJWT: 32, Free: 21, NotModified: 0, Total: 261, Ordinary: 183},
	"quiet":        {Charged: 25, AppJWT: 20, Free: 21, NotModified: 0, Total: 66, Ordinary: 0},
	"listed later": {Charged: 169, AppJWT: 29, Free: 17, NotModified: 0, Total: 215, Ordinary: 148},
}

func TestDaemonRateReadingsSendNoMoreRequestsThanMainsSampler(t *testing.T) {
	installations := []daemonRateRequestInstallation{
		{id: "77", owner: "acme", repository: "widgets"},
		{id: "78", owner: "initech", repository: "gadgets"},
		{id: "79", owner: "globex", repository: "gizmos"},
	}
	later := append([]daemonRateRequestInstallation{}, installations...)
	later[2].listedFrom = 35 * time.Minute
	for _, hour := range []struct {
		name          string
		steady        bool
		installations []daemonRateRequestInstallation
		ordinary      int
	}{
		{"steady", true, installations, 61 * 3},
		{"quiet", false, installations, 0},
		{"listed later", true, later, 61*2 + 26},
	} {
		t.Run(hour.name, func(t *testing.T) {
			got, routes := measureDaemonRateReadingRequests(t, hour.steady, hour.installations...)
			t.Logf("RATE_REQUESTS %q: %+v", hour.name, got)
			t.Logf("RATE_ROUTES %q: %v", hour.name, routes)
			if got.Ordinary != hour.ordinary {
				t.Fatalf("the stub answered %d ordinary calls, want %d: the harness did not drive the hour it names", got.Ordinary, hour.ordinary)
			}
			if got.Total == 0 {
				t.Fatal("the stub answered no request at all: UNKNOWN, not a pass")
			}
			main, ok := mainDaemonRateRequests[hour.name]
			if !ok || main.Total == 0 {
				t.Fatalf("no main baseline for the %s hour", hour.name)
			}
			for _, kind := range []struct {
				name      string
				got, main int
			}{
				{"charged", got.Charged, main.Charged}, {"App JWT", got.AppJWT, main.AppJWT}, {"free", got.Free, main.Free},
				{"304", got.NotModified, main.NotModified}, {"total", got.Total, main.Total},
			} {
				if kind.got > kind.main {
					t.Errorf("the %s hour sent %d %s requests, main %d", hour.name, kind.got, kind.name, kind.main)
				}
			}
		})
	}
}
