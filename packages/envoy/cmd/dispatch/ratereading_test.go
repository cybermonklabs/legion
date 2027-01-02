package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
)

const (
	listedRateInstallation    = `{"id":101,"app_id":4242,"app_slug":"example-app","account":{"login":"acme"},"permissions":{"pull_requests":"read"}}`
	newRateInstallation       = `{"id":102,"app_id":4242,"app_slug":"example-app","account":{"login":"example"},"permissions":{"contents":"read"}}`
	suspendedRateInstallation = `{"id":103,"app_id":4242,"app_slug":"example-app","account":{"login":"suspended"},"suspended_at":"2000-01-01T00:00:00Z"}`
	ordinaryRateRead          = "/repos/acme/widgets/pulls/1"
)

type replyTestTransport func(*http.Request) (*http.Response, error)

func (f replyTestTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type dispatchReadingRig struct {
	t              *testing.T
	client         *githubapp.Client
	counter        *githubrate.Counter
	scopes         *githubRateScopes
	log            logtest.Buffer
	requests       []string
	list           func(http.ResponseWriter, *http.Request)
	rates          bool
	primaryLimited bool
	reset          time.Time
}

func newDispatchReadingRig(t *testing.T, pem string) *dispatchReadingRig {
	t.Helper()
	r := &dispatchReadingRig{t: t, counter: githubrate.NewCounter(), scopes: newGitHubRateScopes(), rates: true, reset: time.Now().Add(2 * time.Hour)}
	r.list = func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "["+listedRateInstallation+"]")
	}
	httpClient := &http.Client{Transport: replyTestTransport(func(req *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		r.requests = append(r.requests, req.Method+" "+req.URL.Path)
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/app/installations":
			if kind := githubrate.CallerOf(req.Context()); kind != "rate_reading" && kind != "api" {
				t.Errorf("listing caller is %q, want rate_reading, or api for a mint whose grant aged out", kind)
			}
			r.list(w, req)
		case req.Method == http.MethodGet && req.URL.Path == "/app":
			_, _ = io.WriteString(w, `{"id":4242,"slug":"example-app"}`)
		case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/app/installations/"):
			_, _ = io.WriteString(w, `{"permissions":{"pull_requests":"read"}}`)
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/access_tokens"):
			id := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/app/installations/"), "/access_tokens")
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"token":%q,"expires_at":%q}`, "ghs_rate_"+id, time.Now().Add(3*time.Hour).UTC().Format(time.RFC3339))
		case req.Method == http.MethodGet && req.URL.Path == ordinaryRateRead:
			if r.primaryLimited {
				writeTestRateHeaders(w.Header(), githubrate.Core, 5000, 5000, r.reset)
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"message":"API rate limit exceeded"}`)
				break
			}
			if r.rates {
				writeTestRateHeaders(w.Header(), githubrate.Core, 19, 5000, r.reset)
			}
			_, _ = io.WriteString(w, `{"number":1,"state":"open"}`)
		default:
			t.Errorf("unexpected request %s %s", req.Method, req.URL)
			w.WriteHeader(http.StatusNotFound)
		}
		return w.Result(), nil
	})}
	r.client = newTestGitHubClient(t, "https://github.test", pem, githubapp.WithHTTPClient(httpClient), githubapp.WithRateCounter(r.counter),
		githubapp.WithLimits(&recordedLimits{until: map[string]time.Time{}}))
	return r
}

func (r *dispatchReadingRig) start() {
	startGitHubReplyReadings(r.t.Context(), r.client, r.counter, slog.New(slog.NewJSONHandler(&r.log, nil)), r.scopes)
}

func (r *dispatchReadingRig) token(id int64) string {
	r.t.Helper()
	token, err := r.client.Token(githubrate.WithCaller(r.t.Context(), "api"), id)
	if err != nil {
		r.t.Fatalf("mint installation %d's token: %v", id, err)
	}
	return token
}

func (r *dispatchReadingRig) read(token string) {
	r.t.Helper()
	_, status, _, err := r.client.Read(githubrate.WithCaller(r.t.Context(), "api"), token, ordinaryRateRead)
	if status != http.StatusOK || err != nil {
		r.t.Fatalf("ordinary GitHub read: status %d, %v", status, err)
	}
}

func (r *dispatchReadingRig) lines(message string) []map[string]any {
	r.t.Helper()
	var matched []map[string]any
	for _, line := range logtest.JSONLines(r.t, r.log.String()) {
		if line["msg"] == message {
			matched = append(matched, line)
		}
	}
	return matched
}

func TestBootInstallationListFeedsScopesAndReplyReadings(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	synctest.Test(t, func(t *testing.T) {
		r := newDispatchReadingRig(t, pem)
		r.list = func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "["+listedRateInstallation+","+suspendedRateInstallation+"]")
		}
		r.start()
		if got := r.scopes.scopes(); len(got) != 2 || got[0].InstallationID != 101 || got[0].AppID != 4242 || got[0].Account != "acme" {
			t.Fatalf("scopes immediately after listing = %+v, want installation 101 of App 4242 for acme and the Dispatch scope", got)
		}
		if got := r.lines(githubrate.Msg); len(got) != 0 {
			t.Fatalf("boot without an installation reply wrote %v", got)
		}
		r.read(r.token(101))
		lines := r.lines(githubrate.Msg)
		if len(lines) != 1 {
			t.Fatalf("ordinary reply wrote readings %v, want one", lines)
		}
		host, err := os.Hostname()
		if err != nil {
			t.Fatal(err)
		}
		for key, want := range map[string]any{"program": "dispatch", "process": host, "project": "", "app_id": "4242", "app_slug": "example-app", "owner": "acme",
			"installation_id": "101", "installations": float64(2), "core_limit": float64(5000), "core_used": float64(19), "graphql_limit": float64(0)} {
			if got := lines[0][key]; got != want {
				t.Errorf("%s = %v, want %v; line %v", key, got, want, lines[0])
			}
		}
		if permissions, _ := lines[0]["permissions"].(map[string]any); permissions["pull_requests"] != "read" {
			t.Errorf("line permissions = %v, want pull_requests:read", permissions)
		}
		if own, _ := lines[0]["core_own"].(map[string]any); own["api"] != float64(1) {
			t.Errorf("line core own counts = %v, want one api call", own)
		}
		want := []string{"GET /app/installations", "POST /app/installations/101/access_tokens", "GET " + ordinaryRateRead}
		if !slices.Equal(r.requests, want) {
			t.Errorf("requests = %q, want %q", r.requests, want)
		}
	})
}

func TestUnlistedReplyRelistsOnceAndNewlyListedReplyWrites(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	synctest.Test(t, func(t *testing.T) {
		r := newDispatchReadingRig(t, pem)
		suspendedToken := r.token(103)
		listings := 0
		release := make(chan struct{})
		r.list = func(w http.ResponseWriter, req *http.Request) {
			listings++
			if listings == 1 {
				_, _ = io.WriteString(w, "["+listedRateInstallation+","+suspendedRateInstallation+"]")
				return
			}
			if listings == 2 {
				select {
				case <-release:
				case <-req.Context().Done():
					return
				}
			}
			_, _ = io.WriteString(w, "["+listedRateInstallation+","+newRateInstallation+","+suspendedRateInstallation+"]")
		}
		r.start()
		newToken, unknownToken := r.token(102), r.token(104)
		time.Sleep(githubrate.Interval)
		r.read(suspendedToken)
		synctest.Wait()
		if listings != 1 || len(r.lines(githubrate.Msg)) != 0 {
			t.Fatalf("reply from suspended installation gave %d listings and readings %v, want one listing and no reading", listings, r.lines(githubrate.Msg))
		}
		r.read(newToken)
		synctest.Wait()
		if listings != 2 || len(r.lines(githubrate.Msg)) != 0 {
			t.Fatalf("first unlisted reply gave %d listings and readings %v, want two listings and no reading", listings, r.lines(githubrate.Msg))
		}
		r.read(unknownToken)
		synctest.Wait()
		if listings != 2 {
			t.Errorf("another unlisted reply during the listing made %d listings, want two", listings)
		}
		close(release)
		synctest.Wait()
		r.read(unknownToken)
		synctest.Wait()
		if listings != 2 {
			t.Errorf("unlisted reply right after the listing made %d listings, want two", listings)
		}
		r.read(newToken)
		lines := r.lines(githubrate.Msg)
		if len(lines) != 1 || lines[0]["installation_id"] != "102" || lines[0]["owner"] != "example" || lines[0]["installations"] != float64(3) {
			t.Errorf("the next listed reply gave %v, want one reading for installation 102 of example, from a list of three", lines)
		}
		if lines := r.lines("dispatch: skipped a suspended GitHub App installation"); len(lines) != 1 || lines[0]["installation_id"] != "103" {
			t.Errorf("suspension notices = %v, want one for installation 103 across both listings", lines)
		}
	})
}

func TestCancelAppRepliesDoNotRelistPrimaryInstallations(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	synctest.Test(t, func(t *testing.T) {
		r := newDispatchReadingRig(t, pem)
		r.counter.OnInstallation(r.scopes.see)
		const runPath = "/repos/acme/web/actions/runs/5"
		var answered, counted int
		r.counter.SetRecorder(func(call githubrate.Call) {
			if call.Caller == "merge_group_cancel" && call.Installation == "88" && call.Resource == githubrate.Core {
				counted++
			}
		})
		httpClient := &http.Client{Transport: replyTestTransport(func(req *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			switch req.Method + " " + req.URL.Path {
			case "GET /repos/acme/web/installation", "GET /app/installations/88":
				_, _ = io.WriteString(w, `{"id":88,"permissions":{"actions":"write","contents":"read","metadata":"read"}}`)
			case "POST /app/installations/88/access_tokens":
				w.WriteHeader(http.StatusCreated)
				_, _ = fmt.Fprintf(w, `{"token":"ghs_cancel","expires_at":%q,"permissions":{"actions":"read","contents":"read","metadata":"read"},
					"repository_selection":"selected","repositories":[{"id":11,"full_name":"acme/web"}]}`, time.Now().Add(2*time.Hour).UTC().Format(time.RFC3339))
			case "GET " + runPath:
				if got := req.Header.Get("Authorization"); got != "Bearer ghs_cancel" {
					t.Errorf("cancel read had authorization %q, want the cancel installation token", got)
				}
				answered++
				writeTestRateHeaders(w.Header(), githubrate.Core, 19, 5000, r.reset)
				_, _ = io.WriteString(w, `{"id":5,"status":"queued"}`)
			default:
				t.Errorf("unexpected cancel App request: %s %s", req.Method, req.URL)
				w.WriteHeader(http.StatusNotFound)
			}
			return w.Result(), nil
		})}
		cancel, err := githubapp.NewCancelClient(&auth.AppConfig{ID: 5151, ClientID: "Iv1.cancel", PEM: pem}, "https://github.test",
			githubapp.WithHTTPClient(httpClient), githubapp.WithRateCounter(r.counter))
		if err != nil {
			t.Fatal(err)
		}
		r.start()
		ctx := githubrate.WithCaller(t.Context(), "merge_group_cancel")
		for range 60 {
			if _, status, _, err := cancel.Read(ctx, "acme", "web", runPath, ""); status != http.StatusOK || err != nil {
				t.Fatalf("cancel App read: status %d, error %v", status, err)
			}
			synctest.Wait()
			time.Sleep(time.Minute)
		}
		if answered != 60 {
			t.Errorf("the cancel installation answered %d reads, want 60", answered)
		}
		if counted != answered {
			t.Errorf("the readings' counter counted %d of the cancel installation's %d replies", counted, answered)
		}
		if got := r.counter.AppJWT()["rate_reading"]; got != 1 || !slices.Equal(r.requests, []string{"GET /app/installations"}) {
			t.Errorf("the readings made %d App JWT calls during the cancel reads, primary requests %q, want only the boot listing", got, r.requests)
		}
		if lines := r.lines(githubrate.Msg); len(lines) != 0 {
			t.Errorf("cancel replies wrote readings %v, want none", lines)
		}

		r.counter.Register("ghs_unknown", "104")
		r.read("ghs_unknown")
		synctest.Wait()
		if got := r.counter.AppJWT()["rate_reading"]; got != 2 {
			t.Errorf("a reply from installation 104 with unknown App ownership gave %d readings' App JWT calls, want the boot listing and one refresh", got)
		}
	})
}

func TestFailedBootInstallationListWritesAppErrorAndRecoversOnAReply(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	synctest.Test(t, func(t *testing.T) {
		r := newDispatchReadingRig(t, pem)
		listed := r.list
		r.list = func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"listing refused"}`)
		}
		r.start()
		lines := r.lines(githubrate.Msg)
		if len(lines) != 1 || lines[0]["app_id"] != "4242" || lines[0]["app_slug"] != "example-app" || lines[0]["installation_id"] != "" ||
			!strings.Contains(fmt.Sprint(lines[0]["error"]), "list the App's installations:") {
			t.Fatalf("the refused listing wrote %v, want the App identity and list error with no installation", lines)
		}
		want := []string{"GET /app/installations", "GET /app"}
		if !slices.Equal(r.requests, want) {
			t.Fatalf("requests after boot = %q, want %q", r.requests, want)
		}
		r.list = listed
		token := r.token(101)
		time.Sleep(githubrate.Interval)
		r.read(token)
		synctest.Wait()
		r.read(token)
		lines = r.lines(githubrate.Msg)
		if len(lines) != 2 || lines[1]["installation_id"] != "101" || lines[1]["error"] != nil {
			t.Errorf("readings after recovery = %v, want the App error followed by a successful reading for 101", lines)
		}
		want = append(want, "GET /app/installations/101", "POST /app/installations/101/access_tokens",
			"GET "+ordinaryRateRead, "GET /app/installations", "GET "+ordinaryRateRead)
		if !slices.Equal(r.requests, want) {
			t.Errorf("requests = %q, want %q", r.requests, want)
		}
	})
}

func TestReplyReadingsSendNoRequestsInAQuietOrBusyHour(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	synctest.Test(t, func(t *testing.T) {
		r := newDispatchReadingRig(t, pem)
		r.start()
		time.Sleep(time.Hour)
		synctest.Wait()
		want := []string{"GET /app/installations"}
		if !slices.Equal(r.requests, want) || len(r.lines(githubrate.Msg)) != 0 {
			t.Fatalf("quiet hour: requests %q, readings %v, want only the boot list and no readings", r.requests, r.lines(githubrate.Msg))
		}
		r.reset = time.Now().Add(2 * time.Hour)
		token := r.token(101)
		// The boot list's grants are an hour old, past the client's ten-minute grant cache, and no
		// list ran in those ten minutes, so the mint lists the installations again: one request
		// refreshes every installation's grant, as main's ten-minute sampler list did.
		want = append(want, "GET /app/installations", "POST /app/installations/101/access_tokens")
		for range 60 {
			r.read(token)
			want = append(want, "GET "+ordinaryRateRead)
			time.Sleep(time.Minute)
		}
		synctest.Wait()
		if got := r.lines(githubrate.Msg); len(got) != 6 {
			t.Errorf("busy hour: got %d readings from 60 replies, want 6", len(got))
		}
		if !slices.Equal(r.requests, want) {
			t.Errorf("busy hour: got %q, want a boot list, the mint's list, one mint and 60 ordinary reads", r.requests)
		}
	})
}

func TestAnInstallationWithNoRateReplySendsItsFirstCall(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	synctest.Test(t, func(t *testing.T) {
		r := newDispatchReadingRig(t, pem)
		r.start()
		token := r.token(101)
		if got := r.lines(githubrate.Msg); len(got) != 0 {
			t.Fatalf("before the first installation call: readings %v, want none", got)
		}
		r.rates = false
		r.read(token)
		want := []string{"GET /app/installations", "POST /app/installations/101/access_tokens", "GET " + ordinaryRateRead}
		if !slices.Equal(r.requests, want) || len(r.lines(githubrate.Msg)) != 0 {
			t.Errorf("first call with no rate headers: requests %q, readings %v, want %q and no readings", r.requests, r.lines(githubrate.Msg), want)
		}
		r.rates = true
		r.read(token)
		if got := r.lines(githubrate.Msg); len(got) != 1 || got[0]["installation_id"] != "101" {
			t.Errorf("control reply with rate headers wrote %v, want one reading for 101", got)
		}
	})
}

func TestAnExhaustedReplyHoldsAnInstallationBurstUntilReset(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	synctest.Test(t, func(t *testing.T) {
		r := newDispatchReadingRig(t, pem)
		r.start()
		token := r.token(101)
		r.reset = time.Now().Add(2 * time.Minute)
		r.primaryLimited = true
		ctx := githubrate.WithCaller(t.Context(), "api")
		_, status, header, err := r.client.Read(ctx, token, ordinaryRateRead)
		if status != http.StatusForbidden || header.Get("X-RateLimit-Remaining") != "0" || err != nil {
			t.Fatalf("first call: status=%d remaining=%q error=%v, want GitHub's exhausted 403 reply", status, header.Get("X-RateLimit-Remaining"), err)
		}
		if got := r.lines(githubrate.Msg); len(got) != 1 || got[0]["core_used"] != float64(5000) {
			t.Fatalf("the exhausted reply wrote readings %v, want one with core_used=5000", got)
		}
		before := len(r.requests)
		r.primaryLimited = false
		assertHeld := func() {
			t.Helper()
			_, status, _, err := r.client.Read(ctx, token, ordinaryRateRead)
			hold, ok := githubapp.AsRateLimit(err)
			if status != 0 || !ok || !hold.Held || hold.Scope != githubapp.InstallationScope(101) {
				t.Errorf("call before reset: status=%d hold=%+v error=%v, want a local hold for 101", status, hold, err)
			}
		}
		for range 8 {
			assertHeld()
		}
		time.Sleep(time.Until(r.reset) - time.Second)
		assertHeld()
		if len(r.requests) != before {
			t.Errorf("GitHub saw %d more requests during the hold, want zero", len(r.requests)-before)
		}
		time.Sleep(time.Second)
		r.reset = time.Now().Add(time.Hour)
		r.read(token)
		if len(r.requests) != before+1 {
			t.Errorf("GitHub saw %d more requests after the exhausted reply, want just the read after reset", len(r.requests)-before)
		}
	})
}

func writeTestRateHeaders(header http.Header, resource string, used, limit int, reset time.Time) {
	header.Set("X-RateLimit-Resource", resource)
	header.Set("X-RateLimit-Used", strconv.Itoa(used))
	header.Set("X-RateLimit-Limit", strconv.Itoa(limit))
	header.Set("X-RateLimit-Remaining", strconv.Itoa(limit-used))
	header.Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
}

func newTestGitHubClient(t *testing.T, base, pem string, options ...githubapp.Option) *githubapp.Client {
	t.Helper()
	client, err := githubapp.New(&auth.AppConfig{ID: 4242, ClientID: "Iv1.rate-reading", PEM: pem}, base, options...)
	if err != nil || client == nil {
		t.Fatalf("build the GitHub App client: %v", err)
	}
	return client
}

func publishGitHubEvent(t *testing.T, publisher *envoybustest.Client, subject string, payload map[string]string) {
	t.Helper()
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode the payload: %v", err)
	}
	id := "test-github-event-" + strings.ReplaceAll(subject, ".", "-")
	if err := publisher.Publish(contracts.Envelope{
		EventID: id, Source: "github", SourceEventID: id, TraceID: id,
		Topic: subject, Payload: string(encoded), IssuedAt: time.Now().UnixMilli(),
	}); err != nil {
		t.Fatalf("publish %s: %v", subject, err)
	}
}

type serverRateGitHub struct {
	reset  time.Time
	minted atomic.Int64
}

func (g *serverRateGitHub) serve(w http.ResponseWriter, r *http.Request) {
	installation := map[string]any{"id": 1, "app_id": 4242, "app_slug": "example-app", "account": map[string]any{"login": "acme"}, "permissions": map[string]string{
		"contents": "read", "actions": "read", "pull_requests": "read", "checks": "read", "metadata": "read", "statuses": "read",
	}}
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ghs_") {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			_ = json.NewEncoder(w).Encode([]any{installation})
		case r.Method == http.MethodGet && (r.URL.Path == "/app/installations/1" ||
			strings.HasPrefix(r.URL.Path, "/repos/") && strings.HasSuffix(r.URL.Path, "/installation")):
			_ = json.NewEncoder(w).Encode(installation)
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": fmt.Sprintf("ghs_server_%d", g.minted.Add(1)), "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
		case r.Method == http.MethodGet && r.URL.Path == "/app/hook/deliveries":
			_, _ = io.WriteString(w, `[]`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
		return
	}
	resource, used := githubrate.Core, 250
	if r.URL.Path == "/graphql" {
		resource, used = githubrate.GraphQL, 60
	}
	writeTestRateHeaders(w.Header(), resource, used, 5000, g.reset)
	owner, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/repos/"), "/")
	name, _, _ := strings.Cut(rest, "/")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/installation/repositories":
		_, _ = io.WriteString(w, `{"total_count":1,"repositories":[{"full_name":"acme/widgets"}]}`)
	case r.Method == http.MethodGet && (r.URL.Path == "/repos/acme/deploy/actions/workflows/.github/workflows/deploy.yaml" ||
		r.URL.Path == "/repos/acme/deploy/actions/workflows/.github/workflows/pr.yaml"):
		_, path, _ := strings.Cut(r.URL.Path, "/actions/workflows/")
		_ = json.NewEncoder(w).Encode(map[string]string{"path": path})
	case r.Method == http.MethodGet && r.URL.Path == ordinaryRateRead:
		_, _ = io.WriteString(w, `{"number":1,"state":"open"}`)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/results/commits/") && strings.HasSuffix(r.URL.Path, "/pulls"):
		_, _ = io.WriteString(w, `[]`)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/") && rest != "" && !strings.Contains(rest, "/"):
		_ = json.NewEncoder(w).Encode(map[string]any{"full_name": owner + "/" + name, "id": 4242})
	case r.Method == http.MethodPost && r.URL.Path == "/graphql":
		_, _ = io.WriteString(w, `{"data":{"viewer":{"login":"octocat"}}}`)
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}
}

// cmpOr stays for the two-build suites (twobuild_release_one_moved_test.go, under the twobuild tag).
func cmpOr[T comparable](value, otherwise T) T {
	var zero T
	if value == zero {
		return otherwise
	}
	return value
}
