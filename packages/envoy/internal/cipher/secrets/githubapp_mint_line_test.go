package secrets_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
)

type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) githubAnswerLines(t *testing.T) []map[string]any {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var lines []map[string]any
	for _, raw := range bytes.Split(bytes.TrimSpace(l.buf.Bytes()), []byte("\n")) {
		if len(raw) == 0 {
			continue
		}
		var line map[string]any
		if err := json.Unmarshal(raw, &line); err != nil {
			t.Fatalf("log line %q: %v", raw, err)
		}
		if line["msg"] == "broker: GitHub answered a mint call" || line["msg"] == "github_quota_refusal" {
			delete(line, "time")
			delete(line, "level")
			delete(line, "observed_timestamp_seconds")
			lines = append(lines, line)
		}
	}
	return lines
}

func TestGitHubAppMintWritesALineForEachAnswerOfGitHub(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	const appID = "123456"
	rate := func(w http.ResponseWriter, remaining string) {
		w.Header().Set("X-RateLimit-Remaining", remaining)
		w.Header().Set("X-RateLimit-Reset", "1798441103")
		w.Header().Set("X-RateLimit-Resource", "core")
	}
	line := func(path string, status int, installation string, remaining float64) map[string]any {
		l := map[string]any{"msg": "broker: GitHub answered a mint call", "app": appID, "path": path, "status": float64(status),
			"ratelimit_remaining": remaining, "ratelimit_reset": float64(1798441103), "ratelimit_resource": "core"}
		if installation != "" {
			l["installation"] = installation
		}
		return l
	}
	for _, c := range []struct {
		name   string
		answer http.HandlerFunc
		minted bool
		want   []map[string]any
	}{
		{
			name: "a mint GitHub answers",
			answer: func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
					rate(w, "4999")
					_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 7, "account": map[string]string{"login": "acme"}, "permissions": listedHolding}})
				case r.Method == http.MethodPost && r.URL.Path == "/app/installations/7/access_tokens":
					rate(w, "4998")
					w.WriteHeader(http.StatusCreated)
					_ = json.NewEncoder(w).Encode(readToken("installation-token-7", now.Add(time.Hour).Format(time.RFC3339)))
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.String())
					http.NotFound(w, r)
				}
			},
			minted: true,
			want: []map[string]any{
				line("/app/installations", http.StatusOK, "", 4999),
				line("/app/installations/7/access_tokens", http.StatusCreated, "7", 4998),
			},
		},
		{
			name: "a mint GitHub refuses for rate",
			answer: func(w http.ResponseWriter, r *http.Request) {
				rate(w, "0")
				w.Header().Set("Retry-After", "60")
				w.Header().Set("X-GitHub-Request-Id", "ABCD:1234:5678:9ABC")
				http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
			},
			want: []map[string]any{{
				"msg": "github_quota_refusal", "app": "123456", "installation": "app-123456",
				"path": "/app/installations", "status": float64(403), "class": "primary",
				"resource": "core", "request_id": "ABCD:1234:5678:9ABC", "retry_after": "60",
				"ratelimit_remaining": float64(0), "ratelimit_reset": float64(1798441103), "ratelimit_resource": "core",
			}},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			server := httptest.NewServer(c.answer)
			defer server.Close()
			var log lockedLog
			app := secrets.GitHubApp{Base: server.URL, HTTP: server.Client(), Now: func() time.Time { return now }, Log: slog.New(slog.NewJSONHandler(&log, nil))}
			_, err := app.Mint(t.Context(), mintFor(githubAppValue(t, appID, key), "acme"))
			if (err == nil) != c.minted {
				t.Fatalf("Mint error = %v, want minted %v", err, c.minted)
			}
			if got := log.githubAnswerLines(t); !reflect.DeepEqual(got, c.want) {
				t.Errorf("GitHub answer records = %v, want %v", got, c.want)
			}
		})
	}
}

func TestGitHubAppTokenLiveWritesALineForEachAnswerOfGitHub(t *testing.T) {
	for _, c := range []struct {
		name      string
		status    int
		remaining string
		retry     string
		live      bool
		want      map[string]any
	}{
		{"a live token", http.StatusOK, "4999", "", true, map[string]any{"msg": "broker: GitHub answered a mint call", "status": float64(200), "ratelimit_remaining": float64(4999)}},
		{"a rate refusal", http.StatusForbidden, "0", "", false, map[string]any{"msg": "github_quota_refusal", "status": float64(403), "ratelimit_remaining": float64(0), "class": "primary", "resource": "core", "request_id": "ABCD:1234:5678:9ABC"}},
		{"a 429 with quota left", http.StatusTooManyRequests, "4999", "60", false, map[string]any{"msg": "github_quota_refusal", "status": float64(429), "ratelimit_remaining": float64(4999), "class": "secondary", "resource": "core", "request_id": "ABCD:1234:5678:9ABC", "retry_after": "60"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/installation/repositories" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.String())
				}
				w.Header().Set("X-RateLimit-Remaining", c.remaining)
				w.Header().Set("X-RateLimit-Reset", "1798441103")
				w.Header().Set("X-RateLimit-Resource", "core")
				w.Header().Set("X-GitHub-Request-Id", "ABCD:1234:5678:9ABC")
				if c.retry != "" {
					w.Header().Set("Retry-After", c.retry)
				}
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(`{"total_count":0,"repositories":[]}`))
			}))
			defer server.Close()
			var log lockedLog
			app := secrets.GitHubApp{Base: server.URL, HTTP: server.Client(), Log: slog.New(slog.NewJSONHandler(&log, nil))}
			live, err := app.TokenLive(t.Context(), "installation-token", 7)
			if live != c.live || (err == nil) != c.live {
				t.Fatalf("TokenLive = %v, %v; want live %v", live, err, c.live)
			}
			want := map[string]any{"path": "/installation/repositories", "installation": "7",
				"ratelimit_reset": float64(1798441103), "ratelimit_resource": "core"}
			for k, v := range c.want {
				want[k] = v
			}
			if got := log.githubAnswerLines(t); !reflect.DeepEqual(got, []map[string]any{want}) {
				t.Errorf("GitHub answer records = %v, want one record %v", got, want)
			}
		})
	}
}
