package githubrate

import (
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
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

func TestGitHubQuotaBlockedObservationDoesNotBlockRegistration(t *testing.T) {
	t.Parallel()
	now := time.Unix(24680, 0).UTC()
	accounting := make(chan struct{})
	var clockMu sync.Mutex
	var readsUntilAccounting int
	counter := NewCounterWithClock(func() time.Time {
		// The response first timestamps quota arrival, then reads the accounting clock.
		// Start registration from that second read while the quota update is held below.
		clockMu.Lock()
		defer clockMu.Unlock()
		if readsUntilAccounting > 0 {
			readsUntilAccounting--
			if readsUntilAccounting == 0 {
				close(accounting)
			}
		}
		return now
	})
	quota := counter.EnableQuotaObservation()
	counter.Register("fixture-first", "101")

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.invalid/repos/fixture/repo", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer fixture-first")
	header := make(http.Header)
	header.Set("X-RateLimit-Resource", "core")
	header.Set("X-RateLimit-Limit", "100")
	header.Set("X-RateLimit-Used", "25")
	header.Set("X-RateLimit-Remaining", "75")
	header.Set("X-RateLimit-Reset", strconv.FormatInt(now.Add(time.Minute).Unix(), 10))
	transport := counter.CountingTransport("", nativeTransport(func(*http.Request) (*http.Response, error) {
		clockMu.Lock()
		readsUntilAccounting = 2
		clockMu.Unlock()
		return &http.Response{StatusCode: http.StatusOK, Header: header, Body: http.NoBody}, nil
	}))

	replied := make(chan error, 1)
	func() {
		quota.mu.Lock()
		defer quota.mu.Unlock()
		go func() {
			_, err := transport.RoundTrip(request)
			replied <- err
		}()
		testwait.Receive(t, "response reaching the accounting clock", accounting)
		registered := make(chan struct{})
		go func() {
			counter.Register("fixture-second", "202")
			close(registered)
		}()
		testwait.Receive(t, "registering another token while quota observation is blocked", registered)
		select {
		case err := <-replied:
			t.Fatalf("response returned before the quota lock was released: %v", err)
		default:
		}
	}()
	if err := testwait.Receive(t, "response after releasing the quota lock", replied); err != nil {
		t.Fatal(err)
	}
	windows := quota.Snapshot().Windows
	if len(windows) != 1 || windows[0].Installation != "101" || windows[0].Used != 25 {
		t.Fatalf("window after releasing the quota lock = %+v, want installation 101 with 25 used", windows)
	}
}
