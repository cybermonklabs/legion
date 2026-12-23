package githubrate

import (
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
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

func TestHTTPQuotaRequiresAnAffirmativeGitHubRefusal(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body, retryAfter string
		kind                   LimitKind
		inspected              bool
	}{
		{"permission that quotes a name", `{"message":"Resource not accessible by integration for 'rate limit docs'."}`, "", NoLimit, true},
		{"incidental secondary wording", `{"message":"Resource not accessible by integration for 'secondary rate limit'."}`, "", NoLimit, true},
		{"documentation is not a message", `{"message":"Resource not accessible by integration","documentation_url":"https://example.test/secondary rate limit"}`, "", NoLimit, true},
		{"primary wording without a header", `{"message":"API rate limit exceeded for installation ID 101."}`, "", SecondaryLimit, true},
		{"provider secondary wording", `{"message":"You have exceeded a secondary rate limit."}`, "", SecondaryLimit, true},
		{"duplicate messages", `{"message":"You have exceeded a secondary rate limit.","message":"Resource not accessible by integration"}`, "", NoLimit, false},
		{"malformed reply keeps retry header", `{"message":"You have exceeded a secondary rate limit."`, "30", SecondaryLimit, false},
		{"non-numeric retry header is not proof", `{"message":"Resource not accessible by integration."}`, "no retry", NoLimit, true},
		{"negative retry header is not proof", `{"message":"Resource not accessible by integration."}`, "-30", NoLimit, true},
		{"HTTP-date retry header survives invalid body", `{"message":`, "Wed, 21 Oct 2015 07:28:00 GMT", SecondaryLimit, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := &http.Response{
				StatusCode: http.StatusForbidden,
				Header:     http.Header{"X-Ratelimit-Remaining": {"20"}},
				Body:       io.NopCloser(strings.NewReader(row.body)),
			}
			if row.retryAfter != "" {
				response.Header.Set("Retry-After", row.retryAfter)
			}
			count := 0
			ObserveHTTPQuotaResponse("101", "/repos/acme/widgets", response, time.Now(), func(answer QuotaResponse, inspected bool) {
				count++
				if answer.Kind != row.kind || inspected != row.inspected {
					t.Errorf("receipt = (%v, inspected=%t), want (%v, inspected=%t)", answer.Kind, inspected, row.kind, row.inspected)
				}
			})
			body, err := io.ReadAll(response.Body)
			if closeErr := response.Body.Close(); err != nil || closeErr != nil || string(body) != row.body {
				t.Fatalf("body changed: got %q, read error %v, close error %v", body, err, closeErr)
			}
			if count != 1 {
				t.Fatalf("observed %d replies, want one", count)
			}
		})
	}
}

func TestCountedQuotaDoesNotPublishLegacyPacingAsARefusal(t *testing.T) {
	t.Parallel()
	now := time.Now()
	const body = `{"message":"Resource not accessible by integration for 'rate limit docs'."}`
	url := refusingServer(t, http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"20"}}, body)
	counter := NewCounterWithClock(func() time.Time { return now })
	quota := counter.EnableQuotaObservation()
	counter.Register("fixture", "101")
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url+"/repos/acme/widgets", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer fixture")
	response, err := counter.Transport(url, nil).RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(response.Body)
	if closeErr := response.Body.Close(); err != nil || closeErr != nil || string(got) != body {
		t.Fatalf("body changed: got %q, read error %v, close error %v", got, err, closeErr)
	}
	if until := counter.SecondaryUntil("101"); !until.Equal(now.Add(time.Minute)) {
		t.Errorf("legacy hold = %s, want %s", until, now.Add(time.Minute))
	}
	if got := quota.Snapshot().Refusals; len(got) != 0 {
		t.Errorf("permission reply appeared as a quota refusal: %v", got)
	}
}

// If this test fails because it is brittle, delete it.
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
