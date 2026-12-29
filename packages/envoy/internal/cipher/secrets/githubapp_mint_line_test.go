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

	"github.com/sjawhar/envoy/internal/cipher/secrets"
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

// mintCallLines answers the lines the broker wrote for GitHub's answers to its
// mint calls, without the time and level.
func (l *lockedLog) mintCallLines(t *testing.T) []map[string]any {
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
		if line["msg"] == "broker: GitHub answered a mint call" {
			delete(line, "time")
			delete(line, "level")
			lines = append(lines, line)
		}
	}
	return lines
}

// The broker writes one line for each answer GitHub gives one of its own App
// calls, success or failure, with the status, the App, the installation and
// GitHub's rate headers. agent-infra's github-quota-seen metric counts these
// lines, so the census can tell a broker credential GitHub answered from one no
// line names (INFRA-3663).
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
	line := func(path string, status int, installation string, remaining float64, more map[string]any) map[string]any {
		l := map[string]any{"msg": "broker: GitHub answered a mint call", "app": appID, "path": path, "status": float64(status),
			"ratelimit_remaining": remaining, "ratelimit_reset": float64(1798441103), "ratelimit_resource": "core"}
		if installation != "" {
			l["installation"] = installation
		}
		for k, v := range more {
			l[k] = v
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
				line("/app/installations", http.StatusOK, "", 4999, nil),
				line("/app/installations/7/access_tokens", http.StatusCreated, "7", 4998, nil),
			},
		},
		{
			name: "a mint GitHub refuses for rate",
			answer: func(w http.ResponseWriter, r *http.Request) {
				rate(w, "0")
				w.Header().Set("Retry-After", "60")
				http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
			},
			want: []map[string]any{line("/app/installations", http.StatusForbidden, "", 0, map[string]any{"retry_after": "60", "rate_limited": true})},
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
			if got := log.mintCallLines(t); !reflect.DeepEqual(got, c.want) {
				t.Errorf("the mint call lines are\n%v\nwant\n%v", got, c.want)
			}
		})
	}
}

// TokenLive asks GitHub whether a scope's token still works, a call of the
// broker's own that no Airlock call line records. Each answer writes the mint
// call line too, with the installation the caller names, and a rate refusal
// names rate_limited, which agent-infra's refusal metric reads (INFRA-3663).
func TestGitHubAppTokenLiveWritesALineForEachAnswerOfGitHub(t *testing.T) {
	for _, c := range []struct {
		name      string
		status    int
		remaining string
		live      bool
		want      map[string]any
	}{
		{"a live token", http.StatusOK, "4999", true, map[string]any{"status": float64(http.StatusOK), "ratelimit_remaining": float64(4999)}},
		{"a rate refusal", http.StatusForbidden, "0", false, map[string]any{"status": float64(http.StatusForbidden), "ratelimit_remaining": float64(0), "rate_limited": true}},
		{"a 429 with quota left", http.StatusTooManyRequests, "4999", false, map[string]any{"status": float64(http.StatusTooManyRequests), "ratelimit_remaining": float64(4999), "rate_limited": true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/installation/repositories" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.String())
				}
				w.Header().Set("X-RateLimit-Remaining", c.remaining)
				w.Header().Set("X-RateLimit-Reset", "1798441103")
				w.Header().Set("X-RateLimit-Resource", "core")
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
			want := map[string]any{"msg": "broker: GitHub answered a mint call", "path": "/installation/repositories", "installation": "7",
				"ratelimit_reset": float64(1798441103), "ratelimit_resource": "core"}
			for k, v := range c.want {
				want[k] = v
			}
			if got := log.mintCallLines(t); !reflect.DeepEqual(got, []map[string]any{want}) {
				t.Errorf("the mint call lines are\n%v\nwant\n%v", got, []map[string]any{want})
			}
		})
	}
}
