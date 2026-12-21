package githubrate

import (
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"testing"
	"time"
)

func TestGitHubQuotaConcurrentResetWindows(t *testing.T) {
	t.Parallel()
	now := time.Now().Truncate(time.Second)
	q := NewQuotaObserver(slog.New(slog.NewJSONHandler(io.Discard, nil)), func() time.Time { return now })
	first, second := now.Add(10*time.Minute), now.Add(11*time.Minute)
	answer := func(installation, path string, status, used int, reset time.Time) {
		t.Helper()
		h := make(http.Header)
		h.Set("X-RateLimit-Resource", "core")
		h.Set("X-RateLimit-Limit", "100")
		h.Set("X-RateLimit-Used", strconv.Itoa(used))
		h.Set("X-RateLimit-Remaining", strconv.Itoa(100-used))
		h.Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		q.ObserveResponse(installation, path, &http.Response{StatusCode: status, Header: h, Body: http.NoBody})
	}
	answer("101", "/repos/fixture/rate_limit", http.StatusOK, 82, first)
	answer("101", "/repos/fixture/rate_limit", http.StatusOK, 70, second)
	answer("202", "/repos/fixture/rate_limit", http.StatusOK, 3, first)
	answer("101", "/rate_limit", http.StatusOK, 100, first)
	answer("101", "/repos/fixture/rate_limit", http.StatusNotModified, 100, first)
	answer("", "/repos/fixture/rate_limit", http.StatusForbidden, 100, first)

	snapshot := q.Snapshot()
	type windowKey struct {
		installation string
		reset        time.Time
	}
	got := make(map[windowKey]int)
	for _, row := range snapshot.Windows {
		got[windowKey{row.Installation, row.Reset}] = row.Used
	}
	if len(snapshot.Windows) != 3 {
		t.Errorf("got %d windows, want three: %+v", len(snapshot.Windows), snapshot.Windows)
	}
	for _, row := range []struct {
		installation string
		reset        time.Time
		used         int
	}{
		{"101", first.UTC(), 82}, {"101", second.UTC(), 70}, {"202", first.UTC(), 3},
	} {
		key := windowKey{row.installation, row.reset}
		if got[key] != row.used {
			t.Errorf("installation %s, reset %v: used = %d, want %d", row.installation, row.reset, got[key], row.used)
		}
	}
	if len(snapshot.Refusals) != 1 || snapshot.Refusals[0].Installation != "" || snapshot.Refusals[0].Class != "primary" {
		t.Errorf("refusals = %+v, want one actual primary with no invented installation", snapshot.Refusals)
	}
}
