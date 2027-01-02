package main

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
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// The GitHub requests a Dispatch process sends over one hour beside its own calls, counted at a stub
// GitHub by the budget each request charges. This file is the same at main, whose sampler reads the
// counters, and at the branch that takes readings from replies; startRateReadingsForRequests, in
// ratereading_requests_adapter_test.go, starts each tree's readings. The hour runs in a synctest
// bubble, so each tree's own timers run on one fake clock.

// rateRequestCount is what the stub answered over the hour: Charged under an installation's token
// (its core budget), AppJWT signed with an App's key (the App's budget), Free to GET /rate_limit,
// NotModified answered 304, and Ordinary, the test's own calls among Charged.
type rateRequestCount struct {
	Charged, AppJWT, Free, NotModified, Total, Ordinary int
}

type rateRequestInstallation struct {
	id         int64
	owner      string
	repository string
	// listedFrom is how long after the hour's start the primary App's GET /app/installations
	// first lists it.
	listedFrom time.Duration
	// other marks an installation of another App, whose client mints its token and which no
	// primary listing names.
	other bool
}

type rateRequestGitHub struct {
	t             *testing.T
	start         time.Time
	installations []rateRequestInstallation
	mu            sync.Mutex
	count         rateRequestCount
	routes        map[string]int
	tokens        map[string]int64
	used          map[int64]int
}

func (g *rateRequestGitHub) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
	}
	w := httptest.NewRecorder()
	g.serve(w, r)
	return w.Result(), nil
}

func (g *rateRequestGitHub) installation(id int64) (rateRequestInstallation, bool) {
	for _, installation := range g.installations {
		if installation.id == id {
			return installation, true
		}
	}
	return rateRequestInstallation{}, false
}

func (g *rateRequestGitHub) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	path := r.URL.Path
	authorization := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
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
	case strings.Count(authorization, ".") == 2:
		g.count.AppJWT++
	default:
		g.count.Charged++
	}
	g.routes[route]++
	switch {
	case r.Method == http.MethodGet && path == "/app":
		_, _ = fmt.Fprint(w, `{"id":4242,"slug":"example-app","name":"Example App"}`)
		return
	case r.Method == http.MethodGet && path == "/app/installations":
		listed := []map[string]any{}
		if page := r.URL.Query().Get("page"); page == "" || page == "1" {
			for _, installation := range g.installations {
				if !installation.other && !time.Now().Before(g.start.Add(installation.listedFrom)) {
					listed = append(listed, map[string]any{"id": installation.id, "app_id": 4242, "app_slug": "example-app",
						"account": map[string]any{"login": installation.owner}, "permissions": map[string]string{"checks": "read"}})
				}
			}
		}
		_ = json.NewEncoder(w).Encode(listed)
		return
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/app/installations/") && !strings.Contains(strings.TrimPrefix(path, "/app/installations/"), "/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(path, "/app/installations/"), 10, 64)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "permissions": map[string]string{"checks": "read"}})
		return
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/app/installations/") && strings.HasSuffix(path, "/access_tokens"):
		id, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(path, "/app/installations/"), "/access_tokens"), 10, 64)
		if _, ok := g.installation(id); err != nil || !ok {
			g.t.Errorf("GitHub was asked to mint a token of installation %q, which it does not hold", path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		token := fmt.Sprintf("ghs_requests_%d_%d", id, len(g.tokens))
		g.tokens[token] = id
		w.WriteHeader(http.StatusCreated)
		// GitHub's installation tokens last an hour, so the hour holds a second mint of each.
		_ = json.NewEncoder(w).Encode(map[string]any{"token": token, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			"permissions": map[string]string{"checks": "read"}})
		return
	}
	id, minted := g.tokens[authorization]
	installation, ok := g.installation(id)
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
	switch {
	case r.Method == http.MethodGet && path == "/installation/repositories":
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "repositories": []map[string]any{{"full_name": installation.owner + "/" + installation.repository}}})
	case r.Method == http.MethodGet && path == "/repos/"+installation.owner+"/"+installation.repository+"/actions/workflows":
		_, _ = fmt.Fprint(w, `{"total_count":0,"workflows":[]}`)
	case r.Method == http.MethodGet && path == "/rate_limit":
		_ = json.NewEncoder(w).Encode(map[string]any{"resources": map[string]any{
			"core":    map[string]any{"limit": 5000, "used": g.used[id], "remaining": 5000 - g.used[id], "reset": reset},
			"graphql": map[string]any{"limit": 5000, "used": 0, "remaining": 5000, "reset": reset},
		}})
	case r.Method == http.MethodGet && path == "/repos/"+installation.owner+"/"+installation.repository+"/check-runs/1":
		g.count.Ordinary++
		_, _ = fmt.Fprint(w, `{"id":1}`)
	default:
		g.t.Errorf("GitHub was asked %s %s, which the stub does not answer", r.Method, path)
		w.WriteHeader(http.StatusNotFound)
	}
}

var rateRequestsAppPEM = sync.OnceValue(func() string {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(fmt.Errorf("generate the request harness's App key: %w", err))
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
})

// measureRateReadingRequests runs one hour from 00:00:30 with a core reset at 01:00:00, and an
// ordinary call on each installation at each minute where steady holds, and returns what the stub
// answered and the routes it answered.
func measureRateReadingRequests(t *testing.T, steady bool, installations ...rateRequestInstallation) (rateRequestCount, map[string]int) {
	t.Helper()
	key := rateRequestsAppPEM()
	var count rateRequestCount
	var routes map[string]int
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(30 * time.Second)
		github := &rateRequestGitHub{t: t, start: time.Now(), installations: installations,
			routes: map[string]int{}, tokens: map[string]int64{}, used: map[int64]int{}}
		counter := githubrate.NewCounter()
		client := func(id int64, clientID string) *githubapp.Client {
			built, err := githubapp.New(&auth.AppConfig{ID: id, ClientID: clientID, PEM: key}, "https://github.test",
				githubapp.WithHTTPClient(&http.Client{Transport: github}), githubapp.WithRateCounter(counter))
			if err != nil {
				t.Fatalf("build the App client: %v", err)
			}
			return built
		}
		primary, other := client(4242, "Iv1.rate-requests"), client(5151, "Iv1.rate-requests-other")
		ctx, cancel := context.WithCancel(t.Context())
		startRateReadingsForRequests(ctx, primary, counter, slog.New(slog.NewJSONHandler(io.Discard, nil)))
		calls := githubrate.WithCaller(ctx, "api")
		for minute := 0; minute <= 60; minute++ {
			synctest.Wait()
			for _, installation := range installations {
				if !steady {
					break
				}
				from := primary
				if installation.other {
					from = other
				}
				token, err := from.Token(calls, installation.id)
				if err != nil {
					t.Fatalf("mint a token of installation %d: %v", installation.id, err)
				}
				if installation.other {
					// What the merge-group cancel App's scoped mint tells the counter of its
					// installation (githubapp's mintScoped).
					counter.SeeInstallation("5151", strconv.FormatInt(installation.id, 10), installation.owner)
				}
				if _, status, err := from.CheckRunJSON(calls, token, installation.owner, installation.repository, 1); err != nil || status != http.StatusOK {
					t.Fatalf("the ordinary call of installation %d answered %d: %v", installation.id, status, err)
				}
			}
			if minute < 60 {
				time.Sleep(time.Minute)
			}
		}
		synctest.Wait()
		cancel()
		synctest.Wait()
		github.mu.Lock()
		defer github.mu.Unlock()
		count, routes = github.count, maps.Clone(github.routes)
	})
	return count, routes
}

var rateRequestInstallations = []rateRequestInstallation{
	{id: 101, owner: "acme", repository: "widgets"},
	{id: 102, owner: "globex", repository: "gadgets"},
	{id: 103, owner: "initech", repository: "tps"},
}

// mainRateRequests is what each hour sent at main, where this harness starts main's sampler
// (ratereading_requests_adapter_test.go there calls readRates).
var mainRateRequests = map[string]rateRequestCount{
	"steady":       {Charged: 189, AppJWT: 13, Free: 21, NotModified: 18, Total: 241, Ordinary: 183},
	"quiet":        {Charged: 6, AppJWT: 13, Free: 21, NotModified: 18, Total: 58, Ordinary: 0},
	"listed later": {Charged: 189, AppJWT: 14, Free: 17, NotModified: 14, Total: 234, Ordinary: 183},
	"another App":  {Charged: 250, AppJWT: 17, Free: 21, NotModified: 18, Total: 306, Ordinary: 244},
}

func TestRateReadingsSendNoMoreRequestsThanMainsSampler(t *testing.T) {
	later := []rateRequestInstallation{rateRequestInstallations[0], rateRequestInstallations[1],
		{id: 103, owner: "initech", repository: "tps", listedFrom: 35 * time.Minute}}
	another := append([]rateRequestInstallation{}, rateRequestInstallations...)
	another = append(another, rateRequestInstallation{id: 201, owner: "umbrella", repository: "hive", other: true})
	for _, hour := range []struct {
		name          string
		steady        bool
		installations []rateRequestInstallation
		ordinary      int
	}{
		{"steady", true, rateRequestInstallations, 61 * 3},
		{"quiet", false, rateRequestInstallations, 0},
		{"listed later", true, later, 61 * 3},
		{"another App", true, another, 61 * 4},
	} {
		t.Run(hour.name, func(t *testing.T) {
			got, routes := measureRateReadingRequests(t, hour.steady, hour.installations...)
			t.Logf("RATE_REQUESTS %q: %+v", hour.name, got)
			t.Logf("RATE_ROUTES %q: %v", hour.name, routes)
			if got.Ordinary != hour.ordinary {
				t.Fatalf("the stub answered %d ordinary calls, want %d: the harness did not drive the hour it names", got.Ordinary, hour.ordinary)
			}
			if got.Total == 0 {
				t.Fatal("the stub answered no request at all: UNKNOWN, not a pass")
			}
			main, ok := mainRateRequests[hour.name]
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
