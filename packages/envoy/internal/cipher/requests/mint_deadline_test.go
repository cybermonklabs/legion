package requests

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/metricstest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

// mintAttemptTimeout is the timeout each attempt of a mint call runs under (secrets'
// mintAttemptTimeout), which a retry must have left after its wait.
const mintAttemptTimeout = 5 * time.Second

// slowStore is a secretstore.Reader whose every read moves clock on by took before it answers, as
// a store that takes that long does, and counts the reads it answered.
type slowStore struct {
	secretstore.Reader
	clock *clocktest.Fake
	took  time.Duration
	reads *atomic.Int64
}

func (s slowStore) Read(ctx context.Context, source string, options secretstore.ReadOptions) (string, error) {
	s.reads.Add(1)
	s.clock.Advance(s.took)
	return s.Reader.Read(ctx, source, options)
}

// TestAMintUnderTheReleasesBoundStartsNoRetryItCannotFinish: a release bounded as the broker
// bounds it, wire.ReleaseDeadline (25 s) from its start, mints with a real Google login minter,
// which retries only where the time left holds the wait and a whole attempt after it. Its store
// read takes 5 s, Google answers each refresh 503 once 5 s have passed (the longest an attempt
// runs), and each wait is drawn at its ceiling, 2 s and then 4 s, all on the one fake clock the
// store, Google and the minter's Retry read. The mint's first attempt runs from 5 s to 10 s,
// leaving 15 s, which holds the 2 s wait and a 5 s attempt after it; the second runs from 12 s to
// 17 s, leaving 8 s, which holds the 4 s wait but not a whole attempt after it, so Google sees 2
// attempts and the mint makes no third, which would have run from 21 s to 26 s, past the bound. A
// mint that started within 4 s of the release's start would fit all three. The release fails as
// ErrMintFailed of class upstream, and writes one MintFailedMessage line naming attempts=2. The
// fake clock starts at the wall clock's present, so it and the real deadline of the release's
// context agree at the start; the test ends long before that real deadline.
func TestAMintUnderTheReleasesBoundStartsNoRetryItCannotFinish(t *testing.T) {
	t.Parallel()
	machine, enrollmentID, key, _ := newFixture(t)
	retag(t, machine, requestTypeSecret("BOUNDED_LOGIN", policy.TypeGoogleLogin, policy.TierAgent, ""))
	fake := clocktest.New(time.Now())
	start := fake.Now()
	// began is when each attempt reached Google, and waited when each wait began and how long it
	// was, each from the release's start on the fake clock.
	var mu sync.Mutex
	var began []time.Duration
	var waited [][2]time.Duration
	google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		began = append(began, fake.Now().Sub(start))
		mu.Unlock()
		fake.Advance(mintAttemptTimeout)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer google.Close()
	registry := prometheus.NewRegistry()
	retry := secrets.NewRetry(registry)
	retry.Now = fake.Now
	retry.Sleep = func(_ context.Context, wait time.Duration) error {
		mu.Lock()
		waited = append(waited, [2]time.Duration{fake.Now().Sub(start), wait})
		mu.Unlock()
		fake.Advance(wait)
		return nil
	}
	retry.Draw = func(ceiling time.Duration) time.Duration { return ceiling }
	machine.Minters = map[string]Minter{
		policy.TypeGoogleLogin: secrets.GoogleLogin{TokenURL: google.URL, HTTP: google.Client(), Retry: retry}.Mint,
	}
	request, err := machine.Create(t.Context(), enrollmentID, signRequest(t, machine, key, "read login", "BOUNDED_LOGIN"), "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create = %+v, %v; want an automatic grant", request, err)
	}
	reads := &atomic.Int64{}
	machine.Secrets = slowStore{Reader: machine.Secrets, clock: fake, took: 5 * time.Second, reads: reads}
	capture := captureRecords(machine)
	ctx, cancel := context.WithDeadline(t.Context(), start.Add(wire.ReleaseDeadline))
	defer cancel()
	release, err := machine.Values(ctx, *request.GrantID, enrollmentID, ReleaseCall{})
	if !errors.Is(err, ErrMintFailed) || secrets.MintErrorClass(err) != "upstream" || secrets.MintAttempts(err) != 2 || release.Values != nil {
		t.Fatalf("Values = %v, %v (class %q, %d attempts); want ErrMintFailed of class upstream after 2 attempts", release.Values, err, secrets.MintErrorClass(err), secrets.MintAttempts(err))
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("the release read the store %d times; want 1, the read the clock is worked out from", n)
	}
	mu.Lock()
	attempts, waits := slices.Clone(began), slices.Clone(waited)
	mu.Unlock()
	if want := []time.Duration{5 * time.Second, 12 * time.Second}; !slices.Equal(attempts, want) {
		t.Fatalf("Google's attempts began at %v; want %v", attempts, want)
	}
	if want := [][2]time.Duration{{10 * time.Second, 2 * time.Second}}; !slices.Equal(waits, want) {
		t.Fatalf("the mint waited %v (each from when, how long); want %v", waits, want)
	}
	for _, at := range attempts {
		if at+mintAttemptTimeout > wire.ReleaseDeadline {
			t.Fatalf("an attempt began at %v, too late to end its %v by the release's bound of %v", at, mintAttemptTimeout, wire.ReleaseDeadline)
		}
	}
	for _, wait := range waits {
		if wait[0]+wait[1]+mintAttemptTimeout > wire.ReleaseDeadline {
			t.Fatalf("a wait of %v began at %v, too late for it and an attempt to end by the release's bound of %v", wait[1], wait[0], wire.ReleaseDeadline)
		}
	}
	if lines := loggedLines(t, capture, MintFailedMessage); len(lines) != 1 || lines[0].level != slog.LevelError {
		t.Fatalf("the log holds\n%s\nwant one %q line at ERROR", loggedText(capture), MintFailedMessage)
	}
	if want := MintFailedMessage + " name=BOUNDED_LOGIN type=google-login class=upstream attempts=2 error="; !strings.Contains(loggedText(capture), want) {
		t.Fatalf("the log holds\n%s\nwant a line that opens %q", loggedText(capture), want)
	}
	recorder := httptest.NewRecorder()
	promhttp.HandlerFor(registry, promhttp.HandlerOpts{}).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if want := `broker_mint_attempts_total{type="google-login",outcome="upstream",attempt="2"} 1` + "\n"; !metricstest.Contains(t, recorder.Body.String(), want) || strings.Contains(recorder.Body.String(), `attempt="3"`) {
		t.Fatalf("the registry serves\n%s\nwant %s and no attempt 3", recorder.Body.String(), want)
	}
}
