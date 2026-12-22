package proxy

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestGitHubQuotaObservesUpstreamRefusalsOnly(t *testing.T) {
	log := newLogCapture()
	quota := githubrate.NewQuotaObserver(slog.New(log), nil)
	r := newGitHubConditionalRig(t, Options{GitHubAPIHost: boundHost, GitHubQuota: quota})
	client := r.client(workerPlaceholder)

	for _, row := range []struct {
		name, host string
		status     int
		remaining  string
		class, id  string
	}{
		{"primary", boundHost, http.StatusForbidden, "0", "primary", "1234:ABCD:123:ABC"},
		{"secondary", boundHost, http.StatusTooManyRequests, "18", "secondary", "not-a-request-id"},
		{"permission", boundHost, http.StatusForbidden, "18", "", ""},
		{"other host", conditionalHost, http.StatusTooManyRequests, "18", "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			const body = `{"message":"Resource not accessible by integration"}`
			r.answerWith(conditionalAnswer(row.status, http.Header{
				"X-Ratelimit-Resource": {"core"}, "X-Ratelimit-Remaining": {row.remaining},
				"X-Github-Request-Id": {row.id},
			}, body))
			before := len(log.lines(githubrate.QuotaRefusalMsg))
			got, carried := conditionalRead(t, r, client, http.MethodGet, "https://"+row.host+"/repos/acme/example", nil)
			if got.StatusCode != row.status || carried != body {
				t.Fatalf("carried response = %d %q, want %d %q", got.StatusCode, carried, row.status, body)
			}
			lines := log.lines(githubrate.QuotaRefusalMsg)[before:]
			if row.class == "" {
				if len(lines) != 0 {
					t.Fatalf("got %d quota events, want none", len(lines))
				}
				return
			}
			if len(lines) != 1 {
				t.Fatalf("got %d quota events, want one %s refusal", len(lines), row.class)
			}
			fields := lines[0].fields
			for key, want := range map[string]string{"class": row.class, "resource": "core"} {
				if fields[key] != want {
					t.Errorf("%s = %v, want %q", key, fields[key], want)
				}
			}
			if at, ok := fields["observed_timestamp_seconds"].(int64); !ok || at <= 0 {
				t.Errorf("refusal observation time = %v, want a Unix timestamp", fields["observed_timestamp_seconds"])
			}
			wantFields := 3
			if row.class == "primary" {
				wantFields++
			}
			if len(fields) != wantFields {
				t.Errorf("refusal recorded %d fields, want only the typed fields (%d)", len(fields), wantFields)
			}
			if _, ok := fields["installation"]; ok {
				t.Error("a refusal with no selected installation metadata was attributed")
			}
			if row.class == "primary" && fields["request_id"] != row.id {
				t.Error("the primary refusal lost the upstream request ID")
			}
			if _, ok := fields["request_id"]; row.class == "secondary" && ok {
				t.Error("the refusal recorded a non-GitHub request ID")
			}
		})
	}
	if got := len(r.requests()); got != 4 {
		t.Errorf("upstream received %d requests, want exactly the four callers made", got)
	}
	if got := quota.Snapshot(); len(got.Refusals) != 2 || len(got.Windows) != 0 {
		t.Errorf("unattributed calls yielded %d refusals and %d budget windows, want 2 and 0", len(got.Refusals), len(got.Windows))
	}
}

func TestGitHubQuotaTransportObservesBeforeConditionalReplay(t *testing.T) {
	clock := fakeClock()
	start := clock.Now()
	quota := githubrate.NewQuotaObserver(nil, clock.Now)
	proxy := &Server{clock: clock}
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("If-None-Match") == `"original"`:
			setQuotaFixtureHeaders(w.Header(), start.Add(15*time.Minute), 99)
			w.WriteHeader(http.StatusNotModified)
		case r.URL.Path == "/second":
			setQuotaFixtureHeaders(w.Header(), start.Add(9*time.Minute), 40)
			fmt.Fprint(w, "second window")
		case r.URL.Path == "/lower":
			setQuotaFixtureHeaders(w.Header(), start.Add(5*time.Minute), 20)
			fmt.Fprint(w, "below peak")
		case r.URL.Path == "/secondary":
			w.Header().Set("X-RateLimit-Resource", "core")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, "too many requests")
		default:
			setQuotaFixtureHeaders(w.Header(), start.Add(5*time.Minute), 82)
			w.Header().Set("ETag", `"original"`)
			fmt.Fprint(w, "original body")
		}
	}))
	t.Cleanup(upstream.Close)

	read := func(path, wantBody string, installation int64, wantStatus int) boundResult {
		t.Helper()
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, upstream.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		token := fmt.Sprintf("fixture-token-%d", installation)
		request.Header.Set("Authorization", "token "+token)
		result := boundResult{}
		transport := proxy.boundResponseTransport(upstream.Client().Transport, &result, githubQuotaReply{observer: quota, installation: installation, token: token}, true, request.Method, token)
		got, err := transport.RoundTrip(request)
		if err != nil {
			t.Fatal(err)
		}
		wantDownstream := wantStatus
		if wantStatus == http.StatusNotModified {
			wantDownstream = http.StatusOK
		}
		if body := bodyOf(t, got); got.StatusCode != wantDownstream || body != wantBody {
			t.Fatalf("%s: downstream=%d %q; want %d %q", path, got.StatusCode, body, wantDownstream, wantBody)
		}
		return result
	}
	read("/first", "original body", 101, http.StatusOK)
	// A second reset within five minutes must not replace the earlier peak.
	read("/second", "second window", 101, http.StatusOK)
	read("/second", "second window", 202, http.StatusOK)
	clock.Advance(time.Minute)
	read("/lower", "below peak", 101, http.StatusOK)
	clock.Advance(time.Minute)
	replay := read("/first", "original body", 101, http.StatusNotModified)
	if replay.cache != "revalidated" {
		t.Fatalf("cache result = %q, want a real 304 translated into a cached 200", replay.cache)
	}

	want := map[string]githubrate.QuotaWindow{
		"101/0": {Used: 82, Remaining: 18, Limit: 100, Utilization: 0.82, Reset: start.Add(5 * time.Minute), ObservedAt: start, LatestAt: start.Add(time.Minute)},
		"101/1": {Used: 40, Remaining: 60, Limit: 100, Utilization: 0.4, Reset: start.Add(9 * time.Minute), ObservedAt: start, LatestAt: start},
		"202/0": {Used: 40, Remaining: 60, Limit: 100, Utilization: 0.4, Reset: start.Add(9 * time.Minute), ObservedAt: start, LatestAt: start},
	}
	got := quota.Snapshot()
	if len(got.Windows) != len(want) || len(got.Refusals) != 0 {
		t.Fatalf("quota after upstream positives and cache replay: %+v; want 3 windows and no refusal", got)
	}
	for _, window := range got.Windows {
		key := window.Installation + "/" + strconv.Itoa(window.Slot)
		if window.Resource != "core" {
			t.Errorf("%s resource = %q, want core", key, window.Resource)
		}
		window.QuotaSource, window.Slot = githubrate.QuotaSource{}, 0
		if window != want[key] {
			t.Errorf("%s window = %+v; want %+v", key, window, want[key])
		}
		delete(want, key)
	}
	if replay.upstreamStatus != http.StatusNotModified {
		t.Errorf("recorded upstream status = %d, want 304", replay.upstreamStatus)
	}

	read("/secondary", "too many requests", 202, http.StatusTooManyRequests)
	refusals := quota.Snapshot().Refusals
	if len(refusals) != 1 || refusals[0] != (githubrate.QuotaRefusal{
		QuotaSource: githubrate.QuotaSource{Installation: "202", Resource: "core"},
		Class:       "secondary", At: start.Add(2 * time.Minute),
	}) {
		t.Errorf("refusals = %+v, want only installation 202's actual secondary refusal", refusals)
	}
}

func TestGitHubQuotaIgnoresLocalHoldAndTLSFailure(t *testing.T) {
	t.Run("local hold", func(t *testing.T) {
		dispatch := projectaccesstest.NewServer(t, nil, map[string]string{heldPerson: projectaccess.MemberFull})
		dispatch.SetHeld(heldPerson, true)
		access := projectaccess.New(dispatch.URL, &standInAccount{bearer: dispatch.Token}, nil)
		access.Keep(storetest.Open(t), slog.New(slog.DiscardHandler), nil)
		quota := githubrate.NewQuotaObserver(nil, nil)
		r := newGitHubConditionalRig(t, Options{Hold: hold.New(hold.Config{Access: access}), GitHubQuota: quota})
		client := r.client(workerPlaceholder)
		conditionalGet(t, r, client, "/fixture", nil)
		connection := testConnection()
		connection.Operator = heldPerson
		r.grants.setConnection(workerPlaceholder, connection)
		answer, _ := r.get(client, "https://"+conditionalHost+"/fixture", "Authorization", "Bearer "+workerPlaceholder)
		if answer.StatusCode != http.StatusForbidden || answer.Header.Get(codeHeader) != "MEMBERSHIP_HELD" {
			t.Fatalf("local hold = %d / %q, want membership hold", answer.StatusCode, answer.Header.Get(codeHeader))
		}
		if len(r.requests()) != 1 || len(quota.Snapshot().Refusals) != 0 {
			t.Fatal("the held request reached the upstream or became a GitHub refusal")
		}
	})
	t.Run("TLS failure", func(t *testing.T) {
		quota := githubrate.NewQuotaObserver(nil, nil)
		r := newGitHubConditionalRig(t, Options{GitHubQuota: quota})
		// A real TLS peer, but its certificate is not a certificate for the API.
		r.dialTo[conditionalHost+":443"] = r.dialTo[tunnelHost+":443"]
		answer, _ := r.get(r.client(workerPlaceholder), "https://"+conditionalHost+"/fixture", "Authorization", "Bearer "+workerPlaceholder)
		if answer.StatusCode != http.StatusBadGateway {
			t.Fatalf("TLS failure = %d, want 502", answer.StatusCode)
		}
		if len(r.requests()) != 0 || len(quota.Snapshot().Refusals) != 0 {
			t.Fatal("a failed TLS handshake became an upstream reply")
		}
	})
}

func setQuotaFixtureHeaders(h http.Header, reset time.Time, used int) {
	h.Set("X-RateLimit-Resource", "core")
	h.Set("X-RateLimit-Limit", "100")
	h.Set("X-RateLimit-Used", strconv.Itoa(used))
	h.Set("X-RateLimit-Remaining", strconv.Itoa(100-used))
	h.Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
}

func TestGitHubQuotaFollowsTheRoutedInstallationNotThePlaceholder(t *testing.T) {
	quota := githubrate.NewQuotaObserver(nil, nil)
	rr := newRoutedRigWithProxy(t, newFakeGrants(), nil, Options{GitHubQuota: quota}, routedStand(),
		appGrant(routedApp, "acme", "beta"))
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	rr.answerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		w.Header().Set("X-RateLimit-Reset", fmt.Sprint(reset.Unix()))
		return rr.stand.Answer(w, r, seen)
	})
	answer, body := rr.call(http.MethodGet, "/repos/beta/b", "", rr.holder(routedApp, "acme"))
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("the cross-account routed read answered %d %q", answer.StatusCode, body)
	}
	windows := quota.Snapshot().Windows
	if len(windows) != 1 || windows[0].Installation != "7002" || !windows[0].Reset.Equal(reset) {
		t.Fatalf("quota windows = %+v; want one for beta's selected installation 7002 and reset %v", windows, reset)
	}
	if windows[0].Used != 1 || windows[0].Remaining != 4999 || windows[0].Limit != 5000 {
		t.Errorf("quota counts = %+v; want the stand's actual 1 used and 4999 remaining", windows[0])
	}
}

func TestGitHubQuotaDoesNotAttributeHopByHopAuthorization(t *testing.T) {
	quota := githubrate.NewQuotaObserver(nil, nil)
	rr := newRoutedRigWithProxy(t, newFakeGrants(), nil, Options{GitHubQuota: quota}, routedStand(),
		appGrant(routedApp, "acme", "beta"))
	rr.protocol = protocolHTTP1
	const path = "/repos/beta/b"
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	rr.answerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		if r.URL.Path != path {
			return rr.stand.Answer(w, r, seen)
		}
		w.Header().Set("X-RateLimit-Resource", "core")
		w.Header().Set("X-RateLimit-Limit", "100")
		w.Header().Set("X-RateLimit-Used", "82")
		w.Header().Set("X-RateLimit-Remaining", "18")
		w.Header().Set("X-RateLimit-Reset", fmt.Sprint(reset.Unix()))
		fmt.Fprint(w, `{"public":true}`)
		return true
	})
	answer, body := rr.call(http.MethodGet, path, "", rr.holder(routedApp, "acme"), "Connection", "Authorization")
	if answer.StatusCode != http.StatusOK || body != `{"public":true}` {
		t.Fatalf("the real upstream replied %s %q, want its public response", answer.Status, body)
	}
	count := 0
	for _, seen := range rr.requests() {
		if seen.Path != path {
			continue
		}
		count++
		if seen.Header.Get("Authorization") != "" {
			t.Error("the fixture's hop-by-hop Authorization reached the upstream")
		}
	}
	if count != 1 {
		t.Fatalf("the actual upstream saw %d public budget replies, want one request", count)
	}
	if windows := quota.Snapshot().Windows; len(windows) != 0 {
		t.Fatalf("assigned an unauthenticated response to an installation: %+v", windows)
	}
}

func TestGitHubQuotaIncludesRepositoryOwnerLookups(t *testing.T) {
	quota := githubrate.NewQuotaObserver(nil, nil)
	rr := newRoutedRigWithProxy(t, newFakeGrants(), nil, Options{GitHubQuota: quota}, routedStand(),
		appGrant(routedApp, "acme", "beta"))
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	rr.answerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		w.Header().Set("X-RateLimit-Reset", fmt.Sprint(reset.Unix()))
		return rr.stand.Answer(w, r, seen)
	})
	enqueue := enqueueByID(proxyrulestest.GitHubNodeID("PR", 1900000202, 4))
	answer, body := rr.call(http.MethodPost, "/graphql", enqueue, rr.holder(routedApp, "acme"))
	if answer.StatusCode != http.StatusOK || !strings.Contains(body, `"mergeQueueEntry"`) {
		t.Fatalf("enqueue = %d %q, want the upstream merge queue entry", answer.StatusCode, body)
	}
	calls := rr.standCalls(0)
	if len(calls) != 3 || calls[0].Path != "/repositories/1900000202" || calls[0].Installation != 7001 ||
		calls[1].Path != "/repositories/1900000202" || calls[1].Installation != 7002 {
		t.Fatalf("the fixture did not make both real owner lookups: %+v", calls)
	}
	var installations []string
	for _, window := range quota.Snapshot().Windows {
		if window.Resource == "core" && window.Reset.Equal(reset) && window.Used == 1 && window.Limit == 5000 {
			installations = append(installations, window.Installation)
		}
	}
	slices.Sort(installations)
	if !slices.Equal(installations, []string{"7001", "7002"}) {
		t.Errorf("the wire owner lookups reported core quota for %q, want both installations 7001 and 7002", installations)
	}
}

func TestGitHubQuotaCountsTypedGraphQLRepliesOnTheWire(t *testing.T) {
	for _, row := range []struct {
		name, body, class string
		status            int
	}{
		{"served", `{"data":{"repository":{"name":"b"}}}`, "", http.StatusOK},
		{"refused", `{"data":null,"errors":[{"type":"RATE_LIMITED"}]}`, "primary", http.StatusOK},
		{"typed forbidden", `{"data":null,"errors":[{"type":"RATE_LIMITED"}]}`, "primary", http.StatusForbidden},
	} {
		t.Run(row.name, func(t *testing.T) {
			quota := githubrate.NewQuotaObserver(nil, nil)
			rr := newRoutedRigWithProxy(t, newFakeGrants(), nil, Options{GitHubQuota: quota}, routedStand(),
				appGrant(routedApp, "acme", "beta"))
			reset := time.Now().Add(time.Hour).Truncate(time.Second)
			rr.answerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
				if r.URL.Path != "/graphql" {
					return rr.stand.Answer(w, r, seen)
				}
				w.Header().Set("X-RateLimit-Resource", "graphql")
				w.Header().Set("X-RateLimit-Limit", "100")
				w.Header().Set("X-RateLimit-Used", "82")
				w.Header().Set("X-RateLimit-Remaining", "18")
				w.Header().Set("X-RateLimit-Reset", fmt.Sprint(reset.Unix()))
				if row.status == http.StatusOK {
					w.Header().Set("Retry-After", "25")
				}
				w.WriteHeader(row.status)
				fmt.Fprint(w, row.body)
				return true
			})
			answer, body := rr.call(http.MethodPost, "/graphql", graphQL(`{repository(owner:"beta",name:"b"){name}}`, `{}`), rr.holder(routedApp, "acme"))
			if answer.StatusCode != row.status || body != row.body {
				t.Fatalf("the caller did not receive GitHub's original GraphQL reply: %d %q", answer.StatusCode, body)
			}
			got := quota.Snapshot()
			if len(got.Windows) != 1 || got.Windows[0].Installation != "7002" || got.Windows[0].Used != 82 {
				t.Fatalf("the actual routed budget was not recorded: %+v", got.Windows)
			}
			if row.class == "" {
				if len(got.Refusals) != 0 {
					t.Errorf("a served GraphQL reply with Retry-After counted as refused: %+v", got.Refusals)
				}
			} else if len(got.Refusals) != 1 || got.Refusals[0].Class != row.class || got.Refusals[0].Installation != "7002" {
				t.Errorf("the typed GraphQL refusal did not reach the selected installation: %+v", got.Refusals)
			}
		})
	}
}
