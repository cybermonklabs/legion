package daemon

import (
	"encoding/json"
	"fmt"
	stdlog "log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, in countingTokens) and the process's default logger, which the daemon's quota observer writes its refusal line to.
func TestEachRateRefusalThroughTheDaemonsRESTTransportSetsItsGaugeAndWritesOneLine(t *testing.T) {
	const token = "ghs_invented-installation-token-not-a-secret"
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	for _, row := range []struct {
		name   string
		status int
		header map[string]string
		body   string
		class  string
	}{
		{
			name: "primary 403", status: http.StatusForbidden,
			header: map[string]string{"X-RateLimit-Used": "5000", "X-RateLimit-Remaining": "0"},
			body:   `{"message":"API rate limit exceeded for installation ID 77."}`, class: "primary",
		},
		{
			name: "secondary 403", status: http.StatusForbidden,
			header: map[string]string{"X-RateLimit-Used": "1200", "X-RateLimit-Remaining": "3800", "Retry-After": "60"},
			body:   `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`, class: "secondary",
		},
		{
			name: "429", status: http.StatusTooManyRequests,
			header: map[string]string{"X-RateLimit-Used": "1200", "X-RateLimit-Remaining": "3800"},
			body:   `{"message":"Too many requests"}`, class: "secondary",
		},
		{
			name: "200", status: http.StatusOK,
			header: map[string]string{"X-RateLimit-Used": "1200", "X-RateLimit-Remaining": "3800"},
			body:   `{"number":71}`,
		},
		{
			name: "permission 403", status: http.StatusForbidden,
			header: map[string]string{"X-RateLimit-Used": "1200", "X-RateLimit-Remaining": "3800"},
			body:   `{"message":"Resource not accessible by integration"}`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				h := w.Header()
				h.Set("Content-Type", "application/json")
				h.Set("X-RateLimit-Resource", "core")
				h.Set("X-RateLimit-Limit", "5000")
				h.Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
				for name, value := range row.header {
					h.Set(name, value)
				}
				w.WriteHeader(row.status)
				fmt.Fprint(w, row.body)
			}))
			t.Cleanup(github.Close)
			var logs testlog.Buffer
			previous, writer, flags := slog.Default(), stdlog.Writer(), stdlog.Flags()
			t.Cleanup(func() {
				if stdlog.Writer() != writer || stdlog.Flags() != flags {
					t.Errorf("after the test the standard log writes to %v with flags %d, want %v with flags %d as before it", stdlog.Writer(), stdlog.Flags(), writer, flags)
				}
			})
			// slog.SetDefault also points the standard log at the new handler and clears its flags,
			// and setting the previous logger back does not undo either.
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			t.Cleanup(func() {
				slog.SetDefault(previous)
				stdlog.SetOutput(writer)
				stdlog.SetFlags(flags)
			})
			t.Cleanup(func() { githubrest.SetTransport(nil) })
			tokens, counter := countingTokens(config.GitHubApps{}, github.URL, nil, quietLogger())
			t.Cleanup(tokens.Close)
			var quota gitHubQuotaListener
			quota.observe(counter)
			counter.Register(token, "77")

			before := time.Now().Unix()
			err := githubrest.Client{Token: token, API: github.URL + "/repos/acme/widgets"}.Get(testwait.Context(t), "/pulls/71", nil)
			after := time.Now().Unix()
			if refused := row.status != http.StatusOK; refused != (err != nil) {
				t.Fatalf("GET through the daemon's REST transport = %v, want an error exactly when GitHub answers %d", err, row.status)
			}

			scrape := httptest.NewRecorder()
			quota.server.Handler.ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			if scrape.Code != http.StatusOK {
				t.Fatalf("GET /metrics = %d: %s", scrape.Code, scrape.Body)
			}
			text := scrape.Body.String()
			var lines []map[string]any
			for line := range strings.Lines(logs.String()) {
				var entry map[string]any
				if err := json.Unmarshal([]byte(line), &entry); err != nil {
					t.Fatalf("log line %q: %v", line, err)
				}
				if entry["msg"] == "github_quota_refusal" {
					lines = append(lines, entry)
				}
			}

			if row.class == "" {
				if got := strings.Count(text, "github_api_rate_limit_last_refusal_timestamp_seconds{"); got != 0 {
					t.Errorf("a %s set %d last_refusal series, want none:\n%s", row.name, got, text)
				}
				if len(lines) != 0 {
					t.Errorf("a %s wrote github_quota_refusal lines %v, want none", row.name, lines)
				}
				return
			}
			if got := strings.Count(text, "github_api_rate_limit_last_refusal_timestamp_seconds{"); got != 1 {
				t.Errorf("a %s set %d last_refusal series, want one:\n%s", row.name, got, text)
			}
			if at := quotaMetric(t, text, "last_refusal_timestamp_seconds", `installation="77"`, `resource="core"`, `source="response"`, `class="`+row.class+`"`); at < float64(before) || at > float64(after) {
				t.Errorf("a %s set last_refusal to %v, want the call's time in [%d, %d]", row.name, at, before, after)
			}
			if len(lines) != 1 || lines[0]["class"] != row.class || lines[0]["installation"] != "77" || lines[0]["resource"] != "core" {
				t.Errorf("a %s wrote github_quota_refusal lines %v, want one of class %s for installation 77's core budget", row.name, lines, row.class)
			}
		})
	}
}
