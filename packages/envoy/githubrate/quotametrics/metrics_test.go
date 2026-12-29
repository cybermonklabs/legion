package quotametrics_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrate/quotametrics"
)

func TestHandlerServesOnlyQuotaMetrics(t *testing.T) {
	now := time.Unix(1000, 0)
	quota := githubrate.NewQuotaObserver(slog.New(slog.DiscardHandler), func() time.Time { return now })
	quota.ObserveResponse("101", "/fixture", &http.Response{StatusCode: http.StatusOK, Header: http.Header{
		"X-Ratelimit-Resource": {"core"}, "X-Ratelimit-Limit": {"100"}, "X-Ratelimit-Used": {"82"},
		"X-Ratelimit-Remaining": {"18"}, "X-Ratelimit-Reset": {"1100"},
	}})
	for range 2 {
		quota.ObserveResponse("", "/fixture", &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{
			"X-Ratelimit-Resource": {"core"}, "Retry-After": {"60"},
		}})
	}
	quota.ObserveResponse("", "/fixture", &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{
		"X-Ratelimit-Resource": {"core"},
	}})
	refused := &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{"X-Ratelimit-Resource": {"core"}},
		Body: io.NopCloser(strings.NewReader(`{"message":"You have exceeded a secondary rate limit.","documentation_url":"` + strings.Repeat("a", 70<<10) + `"}`))}
	quota.ObserveResponse("101", "/fixture", refused)
	if _, err := io.Copy(io.Discard, refused.Body); err != nil {
		t.Fatal(err)
	}
	_ = refused.Body.Close()
	server := httptest.NewServer(quotametrics.Handler(quota))
	t.Cleanup(server.Close)
	client := server.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	wantFamilies := map[string]bool{
		"github_api_rate_limit_used":                              false,
		"github_api_rate_limit_remaining":                         false,
		"github_api_rate_limit_limit":                             false,
		"github_api_rate_limit_reset_timestamp_seconds":           false,
		"github_api_rate_limit_utilization_ratio":                 false,
		"github_api_rate_limit_observed_timestamp_seconds":        false,
		"github_api_rate_limit_latest_response_timestamp_seconds": false,
		"github_api_rate_limit_last_refusal_timestamp_seconds":    false,
		"github_api_rate_limit_refusals_total":                    false,
		"github_api_rate_limit_inspection_gaps_total":             false,
		"github_api_rate_limit_window_overflow":                   false,
	}
	for _, row := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, "/metrics", http.StatusOK},
		{http.MethodHead, "/metrics", http.StatusOK},
		{http.MethodPost, "/metrics", http.StatusMethodNotAllowed},
		{http.MethodGet, "/livez", http.StatusNotFound},
		{http.MethodGet, "/v1/grants", http.StatusNotFound},
		{http.MethodGet, "/metrics/", http.StatusNotFound},
		{http.MethodGet, "/./metrics", http.StatusNotFound},
		{http.MethodGet, "/met%72ics", http.StatusNotFound},
	} {
		request, err := http.NewRequestWithContext(t.Context(), row.method, server.URL+row.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != row.status {
			t.Errorf("%s %s = %d, want %d", row.method, row.path, response.StatusCode, row.status)
		}
		body := string(data)
		if row.method == http.MethodHead && body != "" {
			t.Error("HEAD sent a response body")
		}
		if row.status == http.StatusMethodNotAllowed && response.Header.Get("Allow") != "GET, HEAD" {
			t.Errorf("Allow = %q, want GET, HEAD", response.Header.Get("Allow"))
		}
		if row.status != http.StatusOK {
			if strings.Contains(body, "github_api_rate_limit_") {
				t.Errorf("%s %s returned quota data", row.method, row.path)
			}
			continue
		}
		if contentType := response.Header.Get("Content-Type"); contentType != "text/plain; version=0.0.4; charset=utf-8" {
			t.Errorf("%s %s Content-Type = %q, want Prometheus text", row.method, row.path, contentType)
		}
		if row.method != http.MethodGet {
			continue
		}
		for line := range strings.SplitSeq(body, "\n") {
			fields := strings.Fields(line)
			if len(fields) == 0 {
				continue
			}
			name, _, _ := strings.Cut(fields[0], "{")
			if fields[0] == "#" && len(fields) >= 3 {
				name = fields[2]
			}
			if _, ok := wantFamilies[name]; !ok {
				t.Errorf("unexpected metric family %q", name)
			}
			if len(fields) == 4 && fields[0] == "#" && fields[1] == "TYPE" {
				if want := wantType(name); fields[3] != want {
					t.Errorf("metric family %q is typed %s, want %s", name, fields[3], want)
				}
				if wantFamilies[name] {
					t.Errorf("metric family %q is registered more than once", name)
				}
				wantFamilies[name] = true
			}
		}
		for _, sample := range []string{
			`github_api_rate_limit_used{installation="101",resource="core",source="response",window_slot="0"} 82`,
			`github_api_rate_limit_remaining{installation="101",resource="core",source="response",window_slot="0"} 18`,
			`github_api_rate_limit_limit{installation="101",resource="core",source="response",window_slot="0"} 100`,
			`github_api_rate_limit_reset_timestamp_seconds{installation="101",resource="core",source="response",window_slot="0"} 1100`,
			`github_api_rate_limit_observed_timestamp_seconds{installation="101",resource="core",source="response",window_slot="0"} 1000`,
			`github_api_rate_limit_latest_response_timestamp_seconds{installation="101",resource="core",source="response",window_slot="0"} 1000`,
			`github_api_rate_limit_utilization_ratio{installation="101",resource="core",source="response",window_slot="0"} 0.82`,
			`github_api_rate_limit_last_refusal_timestamp_seconds{installation="unknown",resource="core",source="response",class="secondary"} 1000`,
			`github_api_rate_limit_refusals_total{installation="unknown",resource="core",source="response",class="secondary"} 2`,
			`github_api_rate_limit_refusals_total{installation="unknown",resource="core",source="response",class="unclassified"} 1`,
			`github_api_rate_limit_refusals_total{installation="unknown",resource="core",source="response",class="primary"} 0`,
			`github_api_rate_limit_refusals_total{installation="101",resource="core",source="response",class="unclassified"} 1`,
			`github_api_rate_limit_refusals_total{installation="101",resource="core",source="response",class="primary"} 0`,
			`github_api_rate_limit_refusals_total{installation="101",resource="core",source="response",class="secondary"} 0`,
			`github_api_rate_limit_inspection_gaps_total{installation="101",resource="core",source="response"} 1`,
			// The three 429s carry no body, so the rule read no envelope of theirs: three gaps.
			`github_api_rate_limit_inspection_gaps_total{installation="unknown",resource="core",source="response"} 3`,
		} {
			if !strings.Contains(body, sample+"\n") {
				t.Errorf("scrape missing %s:\n%s", sample, body)
			}
		}
		if served := strings.Count(body, `github_api_rate_limit_refusals_total{installation="unknown",resource="core",source="response",class="secondary"} `); served != 1 {
			t.Errorf("scrape serves the counted series %d times, want once:\n%s", served, body)
		}
		for _, absent := range []string{
			`github_api_rate_limit_last_refusal_timestamp_seconds{installation="101",resource="core",source="response",class="primary"}`,
			`github_api_rate_limit_last_refusal_timestamp_seconds{installation="unknown",resource="core",source="response",class="primary"}`,
		} {
			if strings.Contains(body, absent) {
				t.Errorf("scrape holds a refusal timestamp no refusal set, %s:\n%s", absent, body)
			}
		}
	}
	for name, declared := range wantFamilies {
		if !declared {
			t.Errorf("missing type declaration for %s", name)
		}
	}
}

func wantType(name string) string {
	if strings.HasSuffix(name, "_total") {
		return "counter"
	}
	return "gauge"
}

// TestASeriesNamesTheAppOfItsCredential: a refusal the counter observes is counted under the
// installation and the App that minted its token, and an App's JSON Web Token call under app-<id>
// and the App, so a reader can join every series to its App; each source serves its counts of every
// class and its inspection gaps at 0 from its first answer.
func TestASeriesNamesTheAppOfItsCredential(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Ratelimit-Resource", "core")
		if r.Header.Get("Authorization") == "Bearer ghs_first" {
			w.Header().Set("X-Ratelimit-Remaining", "0")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"API rate limit exceeded for installation ID 101."}`)
			return
		}
		_, _ = io.WriteString(w, `[]`)
	}))
	t.Cleanup(server.Close)
	counter := githubrate.NewCounter()
	quota := counter.EnableQuotaObservation()
	counter.RegisterInstallation("ghs_first", "101", "4242")
	counter.RegisterApp("app-jwt")
	client := &http.Client{Transport: counter.Transport(server.URL, nil)}
	for _, row := range []struct {
		path, token string
		app         bool
	}{
		{"/repos/acme/widgets", "ghs_first", false},
		{"/app/installations", "app-jwt", true},
	} {
		ctx := githubrate.WithCaller(t.Context(), "rate_reading")
		if row.app {
			ctx = githubrate.WithApp(ctx, "4242")
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+row.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+row.token)
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
	}
	scrape := httptest.NewRecorder()
	quotametrics.Handler(quota).ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := scrape.Body.String()
	for _, sample := range []string{
		`github_api_rate_limit_refusals_total{installation="101",app="4242",resource="core",source="response",class="primary"} 1`,
		`github_api_rate_limit_refusals_total{installation="101",app="4242",resource="core",source="response",class="secondary"} 0`,
		`github_api_rate_limit_refusals_total{installation="101",app="4242",resource="core",source="response",class="unclassified"} 0`,
		`github_api_rate_limit_refusals_total{installation="app-4242",app="4242",resource="core",source="response",class="primary"} 0`,
		`github_api_rate_limit_inspection_gaps_total{installation="101",app="4242",resource="core",source="response"} 0`,
		`github_api_rate_limit_inspection_gaps_total{installation="app-4242",app="4242",resource="core",source="response"} 0`,
	} {
		if !strings.Contains(body, sample+"\n") {
			t.Errorf("scrape missing %s:\n%s", sample, body)
		}
	}
}

// TestAWindowNamesNoApp: a window is the installation's budget, so a window filled through a token
// whose App the counter knows serves the labels the window gauges had before Apps were known, and
// a token of the same installation whose App the counter does not know fills the same window.
func TestAWindowNamesNoApp(t *testing.T) {
	reset := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	used := map[string]int{"Bearer ghs_minted": 250, "Bearer ghs_placeholder": 500}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		spent := used[r.Header.Get("Authorization")]
		w.Header().Set("X-Ratelimit-Resource", "core")
		w.Header().Set("X-Ratelimit-Limit", "5000")
		w.Header().Set("X-Ratelimit-Used", strconv.Itoa(spent))
		w.Header().Set("X-Ratelimit-Remaining", strconv.Itoa(5000-spent))
		w.Header().Set("X-Ratelimit-Reset", reset)
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(server.Close)
	counter := githubrate.NewCounter()
	quota := counter.EnableQuotaObservation()
	counter.RegisterInstallation("ghs_minted", "101", "4242")
	counter.Register("ghs_placeholder", "101")
	client := &http.Client{Transport: counter.Transport(server.URL, nil)}
	for _, token := range []string{"ghs_minted", "ghs_placeholder"} {
		request, err := http.NewRequestWithContext(githubrate.WithCaller(t.Context(), "rate_reading"), http.MethodGet, server.URL+"/repos/acme/widgets", nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+token)
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
	}
	scrape := httptest.NewRecorder()
	quotametrics.Handler(quota).ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := scrape.Body.String()
	const window = `{installation="101",resource="core",source="response",window_slot="0"}`
	for _, family := range []string{"used", "remaining", "limit", "reset_timestamp_seconds", "utilization_ratio", "observed_timestamp_seconds", "latest_response_timestamp_seconds"} {
		name := "github_api_rate_limit_" + family
		var served []string
		for line := range strings.Lines(body) {
			if strings.HasPrefix(line, name+"{") {
				served = append(served, strings.TrimSpace(line))
			}
		}
		if len(served) != 1 || !strings.HasPrefix(served[0], name+window+" ") {
			t.Errorf("%s serves %q, want one sample labelled %s", name, served, window)
		}
	}
	if want := "github_api_rate_limit_used" + window + " 500\n"; !strings.Contains(body, want) {
		t.Errorf("scrape missing %s, the higher of the two tokens' answers:\n%s", want, body)
	}
}
