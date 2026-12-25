package quotametrics_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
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
			"X-Ratelimit-Resource": {"core"},
		}})
	}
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
			`github_api_rate_limit_last_refusal_timestamp_seconds{resource="core",source="response",class="secondary"} 1000`,
			`github_api_rate_limit_refusals_total{resource="core",source="response",class="secondary"} 2`,
			`github_api_rate_limit_refusals_total{resource="core",source="response",class="primary"} 0`,
			`github_api_rate_limit_refusals_total{installation="101",resource="core",source="response",class="primary"} 0`,
			`github_api_rate_limit_refusals_total{installation="101",resource="core",source="response",class="secondary"} 0`,
		} {
			if !strings.Contains(body, sample+"\n") {
				t.Errorf("scrape missing %s:\n%s", sample, body)
			}
		}
		if served := strings.Count(body, `github_api_rate_limit_refusals_total{resource="core",source="response",class="secondary"} `); served != 1 {
			t.Errorf("scrape serves the counted series %d times, want once:\n%s", served, body)
		}
		for _, absent := range []string{
			`github_api_rate_limit_last_refusal_timestamp_seconds{installation="101"`,
			`github_api_rate_limit_last_refusal_timestamp_seconds{resource="core",source="response",class="primary"}`,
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
