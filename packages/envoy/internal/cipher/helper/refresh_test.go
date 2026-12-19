// packages/envoy/internal/cipher/helper/refresh_test.go
//go:build linux

package helper

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redact/redacttest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// keptLogin logs a Broker in against f and returns the machine file it kept, for a second Broker
// to Start on.
func keptLogin(t *testing.T, f *fakeBroker) (path string, kept *MachineFile) {
	t.Helper()
	b := loggedInBroker(t, f, "ada@example.com")
	kept, err := LoadMachineFile(b.MachineFile)
	if err != nil {
		t.Fatal(err)
	}
	return b.MachineFile, kept
}

// TestALoginIsKeptOnDiskAndAStartResumesIt: an approved login is saved to the machine file before
// the helper installs it, and a new Broker started on that file holds the same credential at once,
// reports it issued, and refreshes it right away: the refresh spends the kept refresh token, and
// the file then holds the rotated one.
func TestALoginIsKeptOnDiskAndAStartResumesIt(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	b := loggedInBroker(t, f, "ada@example.com")
	held := b.cred.Load()
	kept, err := LoadMachineFile(b.MachineFile)
	if err != nil {
		t.Fatalf("the approved login's machine file: %v", err)
	}
	if kept.CredentialID != held.id || kept.RefreshToken != held.refreshToken || !kept.ExpiresAt.Equal(held.expiresAt) || kept.Key.D.Cmp(held.key.D) != 0 {
		t.Fatalf("machine file %+v; want the held login %s", kept, held.id)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resumed := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: b.OperatorFile, MachineFile: b.MachineFile, HTTP: f.srv.Client()}
	t.Cleanup(resumed.Close)
	if err := resumed.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if ls := resumed.LoginStatus(); ls.State != "issued" || !ls.CredentialHeld || ls.Code != "" {
		t.Fatalf("login-status of a helper started on the machine file: %+v; want issued and held, with no code", ls)
	}
	if got := resumed.cred.Load(); got.id != held.id {
		t.Fatalf("resumed credential %s; want %s", got.id, held.id)
	}
	waitFor(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.refreshes == 1
	})
	waitFor(t, func() bool {
		now, err := LoadMachineFile(b.MachineFile)
		return err == nil && now.RefreshToken != kept.RefreshToken && now.RefreshToken == resumed.cred.Load().refreshToken
	})
	f.mu.Lock()
	_, spent := f.refreshTokens[kept.RefreshToken]
	f.mu.Unlock()
	if spent {
		t.Fatal("the kept refresh token is still live after the refresh spent it")
	}
}

// TestARefusedRefreshDropsTheLoginAndItsFile: a refresh the broker answers invalid_grant (the
// login was revoked, lapsed, or its refresh token was reused) drops the credential with its own
// reason and deletes the machine file, so the next start holds no login.
func TestARefusedRefreshDropsTheLoginAndItsFile(t *testing.T) {
	t.Parallel()
	var out syncBuffer
	f := newFakeBroker(t)
	b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: machineFilePath(t), HTTP: f.srv.Client(),
		Clock: clocktest.New(time.Now()), Log: slog.New(slog.NewJSONHandler(&out, nil))}
	t.Cleanup(b.Close)
	if _, err := b.Login(context.Background(), "helper-host"); err != nil {
		t.Fatal(err)
	}
	fireFirstPoll(t, b)
	waitFor(t, func() bool { return b.LoginStatus().State == "issued" })
	held := b.cred.Load()
	f.mu.Lock()
	f.refreshOutcome = "invalid_grant"
	f.mu.Unlock()
	if err := b.refresh(context.Background()); err != nil {
		t.Fatalf("a refused refresh is settled, not retried: %v", err)
	}
	if ls := b.LoginStatus(); ls.CredentialHeld || ls.State != "expired" || ls.Dropped != dropRefreshRefused {
		t.Fatalf("login-status after a refused refresh: %+v; want expired, dropped for %q", ls, dropRefreshRefused)
	}
	if _, err := LoadMachineFile(b.MachineFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the machine file after a refused refresh: %v; want it deleted", err)
	}
	line := waitForRecord(t, &out, dropRefreshRefused+"; cleared: no session can enroll under this machine's credential; run: agent-secrets machine login, and have a human approve it")
	if line["level"] != "ERROR" || line["credential_id"] != held.id || line["code"] != "invalid_grant" {
		t.Fatalf("the drop line: %v; want an ERROR naming %s and invalid_grant", line, held.id)
	}
}

// TestARefusedRefreshTakesTheDropBranchWhateverItsWordsQuote: a refresh the broker refuses
// invalid_grant takes Broker.refresh's refusal branch - the login dropped for dropRefreshRefused and
// its machine file deleted - whether its description is absent, quotes a URL carrying a
// credential, or holds words the rule cannot read. The branch is chosen on redact.RefusalCode,
// decided from the code as x/oauth2 read it, and its log line names the code as that closed set
// prints it, never the broker's words.
func TestARefusedRefreshTakesTheDropBranchWhateverItsWordsQuote(t *testing.T) {
	for name, words := range map[string]string{"no words": "", "a credential's URL": redacttest.Words, "words the rule cannot read": redacttest.Unreadable} {
		t.Run(name, func(t *testing.T) {
			var out syncBuffer
			f := newFakeBroker(t)
			b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: machineFilePath(t), HTTP: f.srv.Client(),
				Log: slog.New(slog.NewJSONHandler(&out, nil))}
			t.Cleanup(b.Close)
			if _, err := b.Login(context.Background(), "helper-host"); err != nil {
				t.Fatal(err)
			}
			waitFor(t, func() bool { return b.LoginStatus().State == "issued" })
			held := b.cred.Load()
			f.mu.Lock()
			f.refreshOutcome, f.refreshWords = "invalid_grant", words
			f.mu.Unlock()
			if err := b.refresh(context.Background()); err != nil {
				t.Fatalf("a refused refresh is settled, not retried: %v", err)
			}
			if ls := b.LoginStatus(); ls.CredentialHeld || ls.State != "expired" || ls.Dropped != dropRefreshRefused {
				t.Fatalf("login-status after a refused refresh: %+v; want expired, dropped for %q", ls, dropRefreshRefused)
			}
			if _, err := LoadMachineFile(b.MachineFile); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the machine file after a refused refresh: %v; want it deleted", err)
			}
			line := waitForRecord(t, &out, dropRefreshRefused+"; cleared: no session can enroll under this machine's credential; run: agent-secrets machine login, and have a human approve it")
			if line["level"] != "ERROR" || line["credential_id"] != held.id || line["code"] != "invalid_grant" {
				t.Fatalf("the drop line: %v; want an ERROR naming %s and invalid_grant", line, held.id)
			}
			redacttest.RequireNone(t, "the helper's log", out.String())
		})
	}
}

// TestARefreshThatDoesNotReachTheBrokerKeepsTheLogin: a refresh that fails for any other reason
// (here the broker answers 503) keeps the credential and the machine file as they were, and the
// refresh loop retries it at the fixed retry until one succeeds.
func TestARefreshThatDoesNotReachTheBrokerKeepsTheLogin(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	fake := clocktest.New(time.Now())
	b := loggedInBroker(t, f, "ada@example.com", func(b *Broker) { b.Clock = fake })
	held := b.cred.Load()
	f.mu.Lock()
	f.refreshOutcome = "unavailable"
	f.mu.Unlock()
	if err := b.refresh(context.Background()); err == nil {
		t.Fatal("a refresh the broker answered 503 must be retried")
	}
	if b.cred.Load() != held {
		t.Fatal("a refresh that did not reach the broker replaced the credential")
	}
	kept, err := LoadMachineFile(b.MachineFile)
	if err != nil || kept.RefreshToken != held.refreshToken {
		t.Fatalf("the machine file after a failed refresh: %+v %v; want the held login unchanged", kept, err)
	}

	// The loop's retry is armed on the broker's own clock at the production retry, and each
	// one is fired here: two retries after the loop's own first refresh, all three refused. The
	// row counts the three from the refreshes before the loop (the one above), and waits for
	// the third to reach the broker before the broker answers again, so the third is refused
	// too and the loop arms its retry rather than the next hour's refresh.
	f.mu.Lock()
	before := f.refreshes
	f.mu.Unlock()
	b.refreshEvery = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.refreshLoop(ctx, 0, b.newRetrySchedule())
	for range 2 {
		fireArmedAt(t, fake, fake.Now().Add(b.refreshRetryOrDefault()), "the refresh loop's retry after a 503")
	}
	waitFor(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.refreshes >= before+3
	})
	if b.cred.Load() != held {
		t.Fatal("failed refreshes replaced the credential")
	}
	f.mu.Lock()
	f.refreshOutcome = ""
	f.mu.Unlock()
	fireArmedAt(t, fake, fake.Now().Add(b.refreshRetryOrDefault()), "the refresh loop's retry once the broker answers again")
	waitFor(t, func() bool { cred := b.cred.Load(); return cred != nil && cred != held && cred.id == held.id })
	if ls := b.LoginStatus(); ls.State != "issued" || !ls.CredentialHeld {
		t.Fatalf("login-status after the retried refresh: %+v; want issued and held", ls)
	}
}

// TestARefreshKeepsTheLoginUnlessTheBrokerEndsItsGrant: the helper reads the broker's invalid_grant
// as the login's end only from a 400 or 401 answer (oauthrefusal.EndsGrant), narrower than the
// refusal it reads a login poll's code from. A 403 or a 408 naming invalid_grant, and a 5xx, a
// broker that could not answer, end nothing: the refresh is retried and the credential and the
// machine file stay as they were.
func TestARefreshKeepsTheLoginUnlessTheBrokerEndsItsGrant(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusForbidden, http.StatusRequestTimeout, http.StatusInternalServerError, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			f := newFakeBroker(t)
			b := loggedInBroker(t, f, "ada@example.com")
			held := b.cred.Load()
			f.mu.Lock()
			f.refreshOutcome, f.oauthErrorStatus = "invalid_grant", status
			f.mu.Unlock()
			if err := b.refresh(context.Background()); err == nil {
				t.Fatalf("a refresh the broker answered %d invalid_grant settled; want it retried", status)
			}
			if b.cred.Load() != held {
				t.Fatalf("a refresh the broker answered %d invalid_grant dropped or replaced the credential", status)
			}
			kept, err := LoadMachineFile(b.MachineFile)
			if err != nil || kept.RefreshToken != held.refreshToken {
				t.Fatalf("the machine file after a refresh answered %d invalid_grant: %+v %v; want the held login unchanged", status, kept, err)
			}
		})
	}
}

// TestARefreshTheBrokerDidNotAnswerIsRetriedEvery15sForAsLongAsItLasts: a refresh with no answer
// from the broker (a refused dial, a DNS failure, no route, a timeout, a lost answer, a cancelled
// request), a 5xx or a 408, the outage set but 429 (oauthrefusal.Outage), waits the fixed 15 s
// retry every time, however long the run, with no switch to backoff past the broker's five-minute
// grace. The schedule's answers are computed, with no clock.
func TestARefreshTheBrokerDidNotAnswerIsRetriedEvery15sForAsLongAsItLasts(t *testing.T) {
	t.Parallel()
	post := func(err error) error {
		return &url.Error{Op: "Post", URL: "https://broker.internal.example/v1/oauth/token", Err: err}
	}
	noAnswer := map[string]error{
		"a refused dial":      post(&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}),
		"a DNS failure":       post(&net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "broker.internal.example", IsNotFound: true}}),
		"no route":            post(&net.OpError{Op: "dial", Net: "tcp", Err: syscall.EHOSTUNREACH}),
		"a timeout":           post(context.DeadlineExceeded),
		"a lost answer":       post(io.ErrUnexpectedEOF),
		"a cancelled request": post(context.Canceled),
		"a 502":               &oauth2.RetrieveError{Response: &http.Response{StatusCode: http.StatusBadGateway, Header: http.Header{}}},
		"a 503":               &oauth2.RetrieveError{Response: &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}}},
		"a 408":               &oauth2.RetrieveError{Response: &http.Response{StatusCode: http.StatusRequestTimeout, Header: http.Header{}}},
	}
	for name, err := range noAnswer {
		s := (&Broker{}).newRetrySchedule()
		// An hour of attempts, each failing at once: 240 retries, far past the five-minute grace.
		for i := range 240 {
			if wait := s.next(err); wait != defaultRefreshRetry {
				t.Fatalf("%s: wait after attempt %d = %s; want the fixed %s", name, i+1, wait, defaultRefreshRetry)
			}
		}
	}
}

// TestARateLimitedRefreshWaitsItsRetryAfter: a 429 waits the Retry-After the broker named, no less
// than the fixed retry when it names a shorter one or none (at most a minute, capped elsewhere),
// and does not start a backoff.
func TestARateLimitedRefreshWaitsItsRetryAfter(t *testing.T) {
	t.Parallel()
	limited := func(retryAfter string) error {
		h := http.Header{}
		if retryAfter != "" {
			h.Set("Retry-After", retryAfter)
		}
		return &oauth2.RetrieveError{Response: &http.Response{StatusCode: http.StatusTooManyRequests, Header: h}}
	}
	s := (&Broker{}).newRetrySchedule()
	for retryAfter, want := range map[string]time.Duration{"45": 45 * time.Second, "1": defaultRefreshRetry, "": defaultRefreshRetry} {
		for i := range 3 {
			if wait := s.next(limited(retryAfter)); wait != want {
				t.Fatalf("Retry-After %q: wait %d = %s; want %s", retryAfter, i+1, wait, want)
			}
		}
	}
	if s.backoff != defaultRefreshBackoff {
		t.Fatalf("429s moved the backoff to %s; want it untouched at %s", s.backoff, defaultRefreshBackoff)
	}
}

// TestARefreshTheBrokerRefusedOtherwiseBacksOff: an error the broker answered that is neither a
// 429 nor invalid_grant (a 400, a 403) waits a minute, doubling to an hour and holding there; a
// success restarts it at a minute, and a run of no answers between keeps the fixed retry.
func TestARefreshTheBrokerRefusedOtherwiseBacksOff(t *testing.T) {
	t.Parallel()
	refused := func(status int, code string) error {
		return &oauth2.RetrieveError{Response: &http.Response{StatusCode: status, Header: http.Header{}}, ErrorCode: code}
	}
	for name, err := range map[string]error{"a 400": refused(http.StatusBadRequest, "invalid_request"), "a 403": refused(http.StatusForbidden, "")} {
		s := (&Broker{}).newRetrySchedule()
		for i, want := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, time.Hour, time.Hour, time.Hour} {
			if wait := s.next(err); wait != want {
				t.Fatalf("%s: wait %d = %s; want %s", name, i+1, wait, want)
			}
		}
		lost := &url.Error{Op: "Post", URL: "https://broker.internal.example/v1/oauth/token", Err: io.ErrUnexpectedEOF}
		if wait := s.next(lost); wait != defaultRefreshRetry {
			t.Fatalf("%s: wait after a lost answer during a backoff = %s; want the fixed %s", name, wait, defaultRefreshRetry)
		}
		s.reset()
		if wait := s.next(err); wait != time.Minute {
			t.Fatalf("%s: wait after a success, then a refusal = %s; want a minute", name, wait)
		}
	}
}

// TestARefreshMovesTheExpiryAndSilencesTheOldWatch: a refresh swaps in the broker's new expiry,
// so the credential is not dropped at the expiry it was installed with, and no warning or drop is
// logged for that earlier expiry.
func TestARefreshMovesTheExpiryAndSilencesTheOldWatch(t *testing.T) {
	t.Parallel()
	var out syncBuffer
	f := newFakeBroker(t)
	f.mu.Lock()
	f.loginLifetime = 3 * time.Hour
	f.mu.Unlock()
	b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: machineFilePath(t), HTTP: f.srv.Client(),
		Log: slog.New(slog.NewJSONHandler(&out, nil)), expiryWarning: time.Hour}
	t.Cleanup(b.Close)
	timers := installExpiryTimers(b)
	watchEnded := make(chan *machineCredential, 4)
	b.testWatchEnded = func(cred *machineCredential) { watchEnded <- cred }
	old := expiryLogin(t, b)
	f.mu.Lock()
	f.loginLifetime = 7 * 24 * time.Hour
	f.mu.Unlock()
	if err := b.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	fireArmedAt(t, timers.fake, old.expiresAt.Add(-time.Hour), "the warning of the expiry the refresh moved")
	// The old credential's watch has said all it will once it ends; another watch may end first.
	for testwait.Receive(t, "the expiry watch of the credential the refresh replaced to end", watchEnded) != old {
	}
	now := b.cred.Load()
	if now == nil || now.id != old.id || now.expiresAt.Sub(timers.fake.Now()) < 6*24*time.Hour {
		t.Fatalf("the credential after its first expiry's timer: %+v; want %s held a week out", now, old.id)
	}
	for _, rec := range logRecords(t, &out) {
		if rec["msg"] == expiresSoonMsg || rec["msg"] == expiredMsg {
			t.Fatalf("the refreshed-away expiry was logged: %v", rec)
		}
	}
	if kept, err := LoadMachineFile(b.MachineFile); err != nil || !kept.ExpiresAt.Equal(now.expiresAt) {
		t.Fatalf("machine file after the refresh: %+v %v; want expiry %s", kept, err, now.expiresAt)
	}
}

// TestAMachineFileThatDoesNotParseStopsTheStart: Start refuses a machine file it cannot read as a
// login, naming it, rather than starting with no login and a file it would later overwrite.
func TestAMachineFileThatDoesNotParseStopsTheStart(t *testing.T) {
	t.Parallel()
	path := machineFilePath(t)
	if err := os.MkdirAll(path[:len(path)-len("/machine.json")], 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	b := &Broker{URL: cipheraddr.New("http://127.0.0.1:1"), MachineFile: path}
	if err := b.Start(context.Background()); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Start on an unreadable machine file: %v; want an error naming it", err)
	}
}

// heldRefresh starts b.refresh with the fake holding its refresh grant at a gate, and returns once
// the grant has reached the fake (refresh then holds credMu), with the function that releases the
// grant and waits for refresh's answer.
func heldRefresh(t *testing.T, f *fakeBroker, b *Broker) (release func() error) {
	t.Helper()
	gate := make(chan struct{})
	f.mu.Lock()
	f.refreshGate = gate
	f.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- b.refresh(context.Background()) }()
	waitFor(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.refreshArrivals == 1
	})
	return func() error {
		close(gate)
		return testwait.Receive(t, "the held refresh to return once it was let go", done)
	}
}

// TestAnExpiryDuringARefreshNeverUndoesIt: the held credential reaches its stored expiry while a
// refresh of it is in flight, after the broker has rotated its tokens and before the helper swaps
// the result in. The expiry's drop waits for the refresh, then finds the credential refreshed and
// drops nothing: the helper holds the refreshed credential, its machine file names it, and no
// expiry is logged.
func TestAnExpiryDuringARefreshNeverUndoesIt(t *testing.T) {
	t.Parallel()
	var out syncBuffer
	f := newFakeBroker(t)
	b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: machineFilePath(t), HTTP: f.srv.Client(),
		Clock: clocktest.New(time.Now()), Log: slog.New(slog.NewJSONHandler(&out, nil))}
	t.Cleanup(b.Close)
	if _, err := b.Login(context.Background(), "helper-host"); err != nil {
		t.Fatal(err)
	}
	fireFirstPoll(t, b)
	waitFor(t, func() bool { return b.LoginStatus().State == "issued" })
	// The held credential, as one whose stored expiry has just passed by the Broker's clock, which
	// its watch reads; its watch is started below, once the refresh is in flight, so the order of
	// the two is the test's, not the timer's.
	login := b.cred.Load()
	lapsing := &machineCredential{key: login.key, id: login.id, expiresAt: b.Clock.Now().Add(-time.Second), refreshToken: login.refreshToken, gone: make(chan struct{})}
	b.stateMu.Lock()
	b.cred.Store(lapsing)
	b.stateMu.Unlock()
	close(login.gone)

	// The fake names the refreshed credential's expiry on a clock the row holds still, so the
	// verdict below reads that expiry against the moment the fake named it from, never the wall
	// clock.
	expiries := clocktest.New(time.Now())
	f.mu.Lock()
	f.clock = expiries.Now
	f.mu.Unlock()
	release := heldRefresh(t, f, b)
	waiting := make(chan struct{})
	b.testBeforeDrop = func() { close(waiting) }
	watched := make(chan struct{})
	go func() { b.watchExpiry(lapsing); close(watched) }()
	testwait.Receive(t, "the expiry's drop to be reached while the refresh holds credMu", waiting)
	if err := release(); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	testwait.Receive(t, "the expiry watch to return once the refresh was let go", watched)

	held := b.cred.Load()
	if held == nil || held == lapsing || held.id != login.id || held.expiresAt.Sub(expiries.Now()) < 6*24*time.Hour {
		t.Fatalf("after an expiry that raced a refresh the helper holds %+v; want the refreshed %s, a week out by the broker's clock", held, login.id)
	}
	if ls := b.LoginStatus(); ls.State != "issued" || ls.Refused || !ls.CredentialHeld {
		t.Fatalf("login-status: %+v; want issued and held", ls)
	}
	if kept, err := LoadMachineFile(b.MachineFile); err != nil || kept.RefreshToken != held.refreshToken {
		t.Fatalf("machine file %+v (%v); want the refreshed login", kept, err)
	}
	for _, rec := range logRecords(t, &out) {
		if rec["msg"] == expiredMsg {
			t.Fatalf("an expiry dropped the credential a refresh had just renewed: %v", rec)
		}
	}
}

// TestARefusalDuringARefreshNeverUndoesIt: a launcher call signed with the credential being
// refreshed is refused 401 LAUNCHER_INVALID while the refresh is in flight. The refusal's drop
// waits for the refresh, then finds the credential refreshed: it drops nothing and hands the
// caller the broker's refusal to retry, not errNoCredential.
func TestARefusalDuringARefreshNeverUndoesIt(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	b := loggedInBroker(t, f, "ada@example.com")
	signed := b.cred.Load()
	release := heldRefresh(t, f, b)
	waiting := make(chan struct{})
	b.testBeforeDrop = func() { close(waiting) }
	rejected := newBrokerError(http.StatusUnauthorized, redact.NewRemoteText("LAUNCHER_INVALID"), redact.NewRemoteText("the launcher credential is not valid"), false)
	refused := make(chan error, 1)
	go func() { refused <- b.clearOnInvalid(context.Background(), signed, rejected) }()
	testwait.Receive(t, "the refusal's drop to be reached while the refresh holds credMu", waiting)
	if err := release(); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if err := testwait.Receive(t, "the refusal's clear to return once the refresh was let go", refused); err != rejected {
		t.Fatalf("a refusal of the credential a refresh replaced reached its caller as %v; want the broker's refusal as it came", err)
	}
	if held := b.cred.Load(); held == nil || held == signed || held.id != signed.id {
		t.Fatalf("after a refusal that raced a refresh the helper holds %+v; want the refreshed %s", held, signed.id)
	}
	if ls := b.LoginStatus(); ls.State != "issued" || ls.Refused {
		t.Fatalf("login-status: %+v; want issued, not refused", ls)
	}
}

// TestAStartRefreshesTheKeptLoginBeforeItHoldsIt: Start refreshes a kept login before it returns,
// so a restarted helper's first answer already holds the rotated login, in memory and on disk.
func TestAStartRefreshesTheKeptLoginBeforeItHoldsIt(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	path, kept := keptLogin(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: path, HTTP: f.srv.Client()}
	t.Cleanup(b.Close)
	if err := b.Start(ctx); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	refreshes := f.refreshes
	f.mu.Unlock()
	held := b.cred.Load()
	if refreshes != 1 || held == nil || held.refreshToken == kept.RefreshToken || held.id != kept.CredentialID {
		t.Fatalf("as Start returns: %d refreshes, holding %+v; want the kept login %s refreshed once", refreshes, held, kept.CredentialID)
	}
	if now, err := LoadMachineFile(path); err != nil || now.RefreshToken != held.refreshToken {
		t.Fatalf("the machine file as Start returns: %+v %v; want the rotated login", now, err)
	}
	if ls := b.LoginStatus(); ls.State != "issued" || !ls.CredentialHeld {
		t.Fatalf("login-status: %+v; want issued and held", ls)
	}
}

// TestAStartWhoseRefreshIsRefusedHoldsNothing: the broker refuses the kept login's refresh
// (revoked, lapsed or reused), so by the time Start returns the helper holds no credential,
// reads expired, refused for that reason, and the machine file is gone: a revoked machine never
// resumes its login as issued.
func TestAStartWhoseRefreshIsRefusedHoldsNothing(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	path, _ := keptLogin(t, f)
	f.mu.Lock()
	f.refreshOutcome = "invalid_grant"
	f.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: path, HTTP: f.srv.Client()}
	t.Cleanup(b.Close)
	if err := b.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if ls := b.LoginStatus(); ls.CredentialHeld || ls.State != "expired" || ls.Dropped != dropRefreshRefused {
		t.Fatalf("login-status as Start returns: %+v; want expired, dropped for %q", ls, dropRefreshRefused)
	}
	if _, err := LoadMachineFile(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the machine file as Start returns: %v; want it deleted", err)
	}
}

// TestAStartWhoseRefreshFailsResumesTheLogin: a refresh whose outcome the helper does not learn
// (here a 503) resumes the kept login as issued, the file unchanged, for the loop to retry.
func TestAStartWhoseRefreshFailsResumesTheLogin(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	path, kept := keptLogin(t, f)
	f.mu.Lock()
	f.refreshOutcome = "unavailable"
	f.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// A retry an hour out: this row reads Start's own refresh, and no retry of the loop's may
	// land under it.
	b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: path, HTTP: f.srv.Client(), refreshRetry: time.Hour}
	t.Cleanup(b.Close)
	if err := b.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if held := b.cred.Load(); held == nil || held.refreshToken != kept.RefreshToken {
		t.Fatalf("as Start returns the helper holds %+v; want the kept login", held)
	}
	if now, err := LoadMachineFile(path); err != nil || now.RefreshToken != kept.RefreshToken {
		t.Fatalf("the machine file: %+v %v; want it unchanged", now, err)
	}
}

// TestALauncherRefusalSettlesTheMachineFileAtOnce: a launcher call the broker answers 401
// LAUNCHER_INVALID drops the credential and wakes the refresh loop, which refreshes the dropped
// login at once; the broker refuses it (the machine was revoked), so the machine file is deleted
// within seconds rather than at the next day's refresh.
func TestALauncherRefusalSettlesTheMachineFileAtOnce(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: machineFilePath(t), HTTP: f.srv.Client(), Clock: clocktest.New(time.Now())}
	t.Cleanup(b.Close)
	if err := b.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Login(ctx, "helper-host"); err != nil {
		t.Fatal(err)
	}
	fireFirstPoll(t, b)
	waitFor(t, func() bool { return b.LoginStatus().State == "issued" })
	f.mu.Lock()
	f.enrollUnauthorizedNext = 1
	f.refreshOutcome = "invalid_grant"
	f.mu.Unlock()
	if _, _, err := b.EnrollSessionKey(ctx, "rt", "tp", nil, nil); !errors.Is(err, errNoCredential) {
		t.Fatalf("an enroll the broker refused: %v; want errNoCredential", err)
	}
	waitFor(t, func() bool {
		_, err := LoadMachineFile(b.MachineFile)
		return errors.Is(err, os.ErrNotExist)
	})
	if ls := b.LoginStatus(); ls.CredentialHeld || ls.Dropped != dropRefused {
		t.Fatalf("login-status: %+v; want no credential, dropped for %q", ls, dropRefused)
	}
}

// TestALauncherRefusalTheBrokerStillRefreshesKeepsTheFile: a 401 LAUNCHER_INVALID can be a proof
// the broker could not verify (clock skew, a URL mismatch) of a login it has not ended: the
// refresh the drop wakes succeeds, and the machine file keeps the rotated login for a restart.
func TestALauncherRefusalTheBrokerStillRefreshesKeepsTheFile(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: machineFilePath(t), HTTP: f.srv.Client(), Clock: clocktest.New(time.Now())}
	t.Cleanup(b.Close)
	if err := b.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Login(ctx, "helper-host"); err != nil {
		t.Fatal(err)
	}
	fireFirstPoll(t, b)
	waitFor(t, func() bool { return b.LoginStatus().State == "issued" })
	held := b.cred.Load()
	f.mu.Lock()
	f.enrollUnauthorizedNext = 1
	f.mu.Unlock()
	if _, _, err := b.EnrollSessionKey(ctx, "rt", "tp", nil, nil); !errors.Is(err, errNoCredential) {
		t.Fatalf("an enroll the broker refused: %v; want errNoCredential", err)
	}
	waitFor(t, func() bool {
		now, err := LoadMachineFile(b.MachineFile)
		return err == nil && now.RefreshToken != held.refreshToken
	})
	if b.HasCredential() {
		t.Fatal("the helper holds a credential the broker refused")
	}
}

// unwritable makes the directory holding path refuse new files until the returned restore runs
// (also at cleanup), so a machine-file save fails the way a full or read-only disk fails it.
func unwritable(t *testing.T, path string) (restore func()) {
	t.Helper()
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	restore = func() {
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(restore)
	return restore
}

// fileHoldsTheHeldLogin reports whether b holds a credential other than the one whose refresh
// token is old, and its machine file names that credential's refresh token.
func fileHoldsTheHeldLogin(b *Broker, old string) bool {
	b.credMu.Lock()
	defer b.credMu.Unlock()
	held := b.cred.Load()
	now, err := LoadMachineFile(b.MachineFile)
	return err == nil && held != nil && now.RefreshToken == held.refreshToken && now.RefreshToken != old
}

// TestAStartWhoseSaveFailsRetriesWithinTheRetryInterval: Start's refresh succeeds but its save
// fails, so the disk still names the refresh token the broker just rotated. The helper holds the
// rotated login and retries at the retry interval, not at the next day's refresh, so the file
// holds a current refresh token soon after the disk takes writes again.
func TestAStartWhoseSaveFailsRetriesWithinTheRetryInterval(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	path, kept := keptLogin(t, f)
	restore := unwritable(t, path)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fake := clocktest.New(time.Now())
	b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: path, HTTP: f.srv.Client(), Clock: fake}
	t.Cleanup(b.Close)
	if err := b.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if now, err := LoadMachineFile(path); err != nil || now.RefreshToken != kept.RefreshToken {
		t.Fatalf("the machine file after the failed save: %+v %v; want the kept login unchanged", now, err)
	}
	if !b.HasCredential() {
		t.Fatal("the helper must hold the rotated login whose save failed")
	}
	restore()
	// The retry is armed at the production retry interval, not at the next day's refresh, and
	// firing it saves the held login. A loop that armed the next day's refresh instead never
	// arms this one, and the wait names every timer it did arm.
	fireArmedAt(t, fake, fake.Now().Add(b.refreshRetryOrDefault()), "the refresh loop's retry of the failed save, at the retry interval rather than the next day's refresh")
	waitFor(t, func() bool { return fileHoldsTheHeldLogin(b, kept.RefreshToken) })
}

// TestALauncherRefusalWhoseSettlementSaveFailsIsRetried: the settlement refresh a 401
// LAUNCHER_INVALID wakes succeeds, but the rotated login cannot be saved. The helper holds the
// rotated credential, so it keeps working, and retries at the retry interval until the file holds
// the login it holds.
func TestALauncherRefusalWhoseSettlementSaveFailsIsRetried(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fake := clocktest.New(time.Now())
	b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: machineFilePath(t), HTTP: f.srv.Client(), Clock: fake}
	t.Cleanup(b.Close)
	if err := b.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Login(ctx, "helper-host"); err != nil {
		t.Fatal(err)
	}
	fireFirstPoll(t, b)
	waitFor(t, func() bool { return b.LoginStatus().State == "issued" })
	original := b.cred.Load().refreshToken
	restore := unwritable(t, b.MachineFile)
	f.mu.Lock()
	f.enrollUnauthorizedNext = 1
	f.mu.Unlock()
	if _, _, err := b.EnrollSessionKey(ctx, "rt", "tp", nil, nil); !errors.Is(err, errNoCredential) {
		t.Fatalf("an enroll the broker refused: %v; want errNoCredential", err)
	}
	waitFor(t, b.HasCredential)
	// Several retries against the unwritable directory, each the loop's own wait fired here,
	// then one once the disk takes writes again. The loop re-arms its one timer for the retry
	// only once the save it fired has failed, and the credential's expiry watch stays armed a
	// week out meanwhile, so each move waits for the retry itself, at the retry interval after
	// the moment the fake stands at, rather than taking whichever timer is earliest: moving to
	// the watch would end the credential. A move only sends on the loop's timer, and the loop
	// saves afterwards, so the retry armed again after the third move is the proof that the third
	// save met the unwritable directory: the row waits for it before the disk takes writes, or
	// that save could land after the restore and leave the loop at its next day's refresh.
	for range 3 {
		fireArmedAt(t, fake, fake.Now().Add(b.refreshRetryOrDefault()), "the refresh loop's retry of the settlement's save")
	}
	retry := fake.Now().Add(b.refreshRetryOrDefault())
	fake.AwaitArmedAt(t, "the refresh loop's retry after the third save met the unwritable directory", retry)
	restore()
	fake.Set(retry)
	waitFor(t, func() bool { return fileHoldsTheHeldLogin(b, original) })
}

// TestARateLimitedRefreshKeepsTheLoginAndWaitsItsRetryAfter: the broker's 429 (its token
// endpoint's per-address limit) is a refresh whose outcome the helper must retry, never a refusal:
// the credential and the machine file stay as they were, and the next attempt waits at least the
// Retry-After the broker named (1 s here), however short the loop's own retry. What the loop
// waits is read from the wait it arms on this broker's own clock, never from the clock itself.
func TestARateLimitedRefreshKeepsTheLoginAndWaitsItsRetryAfter(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	fake := clocktest.New(time.Now())
	b := loggedInBroker(t, f, "ada@example.com", func(b *Broker) { b.Clock = fake })
	held := b.cred.Load()
	f.mu.Lock()
	f.refreshOutcome = "rate_limited"
	f.mu.Unlock()
	err := b.refresh(context.Background())
	if err == nil {
		t.Fatal("a rate-limited refresh must be retried")
	}
	if got := retryAfter(err); got != time.Second {
		t.Fatalf("retryAfter of the 429 = %s; want the broker's 1 s", got)
	}
	if b.cred.Load() != held {
		t.Fatal("a rate-limited refresh replaced or dropped the credential")
	}
	if kept, err := LoadMachineFile(b.MachineFile); err != nil || kept.RefreshToken != held.refreshToken {
		t.Fatalf("the machine file after a rate-limited refresh: %+v %v; want it unchanged", kept, err)
	}

	// A 429 waits its Retry-After (1 s here), however short the fixed retry.
	b.refreshEvery, b.refreshRetry = time.Hour, 10*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.mu.Lock()
	before := f.refreshes
	f.mu.Unlock()
	go b.refreshLoop(ctx, 0, b.newRetrySchedule())
	waitFor(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.refreshes >= before+1
	})
	// The wait the loop armed after that 429, read on the clock it armed it on: a loop that
	// took its own 10 ms retry instead would be armed for that. The credential's expiry watch
	// stands armed a week out beside it, so the row reads the loop's wait once one inside the
	// hour is armed, rather than whichever timer is earliest when it first reads.
	hour := fake.Now().Add(time.Hour)
	retry := testwait.Until(t, "the wait the refresh loop takes after a 429", func() (time.Time, bool) {
		for _, at := range fake.Armed() {
			if at.Before(hour) {
				return at, true
			}
		}
		return time.Time{}, false
	})
	if retry.Before(fake.Now().Add(time.Second)) {
		t.Fatalf("the loop retries the 429 at %s, %s from now; want at least its Retry-After of 1 s", retry, retry.Sub(fake.Now()))
	}
	if !b.HasCredential() {
		t.Fatal("rate-limited refreshes dropped the login")
	}
}

// TestAStartWhoseRefreshHangsResumesTheLoginWithinItsBound: a startup refresh the broker does not
// answer is abandoned at Start's bound (defaultStartRefreshBound, armed on the broker's clock and
// fired here), so serve listens within the wait `register` gives it: the kept login is installed
// as issued and the loop retries the refresh.
func TestAStartWhoseRefreshHangsResumesTheLoginWithinItsBound(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	path, kept := keptLogin(t, f)
	gate := make(chan struct{})
	f.mu.Lock()
	f.refreshGate = gate
	f.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fake := clocktest.New(time.Now())
	b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: path, HTTP: f.srv.Client(), Clock: fake}
	// One cleanup, gate first: Close waits on credMu, which a Start that ignored its bound would
	// hold until the gate opens.
	t.Cleanup(func() { close(gate); b.Close() })
	done := make(chan error, 1)
	go func() { done <- b.Start(ctx) }()
	fireArmedAt(t, fake, fake.Now().Add(defaultStartRefreshBound), "Start to bound its refresh at defaultStartRefreshBound")
	if err := testwait.Receive(t, "Start to return once its refresh's bound ran out", done); err != nil {
		t.Fatal(err)
	}
	if held := b.cred.Load(); held == nil || held.refreshToken != kept.RefreshToken {
		t.Fatalf("as Start returns the helper holds %+v; want the kept login", held)
	}
	if ls := b.LoginStatus(); ls.State != "issued" || !ls.CredentialHeld {
		t.Fatalf("login-status: %+v; want issued and held", ls)
	}
}

// TestAShortLivedCredentialIsRefreshedBeforeItLapses: a broker that mints credentials for less
// than the day between refreshes still sees each refreshed before it lapses: the loop refreshes
// at half the time left, rescheduled when a login installs one. The schedule is read from the
// refresh the loop arms on the broker's own clock, and fired there. The fake names each
// credential's expiry on that same clock: on the wall clock, in whole seconds, a refresh the row
// fires a moment after the login would name the same expiry as the login, and the row would wait
// for a later one that never comes.
func TestAShortLivedCredentialIsRefreshedBeforeItLapses(t *testing.T) {
	t.Parallel()
	refreshShortLivedLogin(t, false)
}

// TestALoginInstalledBeforeTheRefreshLoopRunsIsRescheduled: Start hands the refresh loop to a
// goroutine of its own and returns, so a login can install its credential before that goroutine
// has run at all. The loop still refreshes at half that credential's time left, not a day after
// Start: the row holds the loop's goroutine where it starts, before it reads its signals or arms
// its first wait, until the login's install has asked it to reschedule, and only then lets it run.
func TestALoginInstalledBeforeTheRefreshLoopRunsIsRescheduled(t *testing.T) {
	t.Parallel()
	refreshShortLivedLogin(t, true)
}

// refreshShortLivedLogin logs a Started broker with no machine file in to a credential of 2 s,
// fires the refresh the loop arms at half its time left, and waits for the refreshed credential.
// With holdLoop the loop's goroutine starts only once the login's install has asked it to
// reschedule.
func refreshShortLivedLogin(t *testing.T, holdLoop bool) {
	t.Helper()
	fake := clocktest.New(time.Now())
	f := newFakeBroker(t)
	f.mu.Lock()
	f.loginLifetime = 2 * time.Second
	f.clock = fake.Now
	f.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: machineFilePath(t), HTTP: f.srv.Client(), Clock: fake}
	release := make(chan struct{})
	if holdLoop {
		b.testRefreshLoopStarts = func() {
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	}
	t.Cleanup(b.Close)
	if err := b.Start(ctx); err != nil {
		t.Fatal(err)
	}
	first := expiryLogin(t, b)
	if holdLoop {
		testwait.Until(t, "the login's install to ask the held refresh loop to reschedule", func() (int, bool) {
			pending := len(b.refreshSignals().reschedule)
			return pending, pending == 1
		})
		close(release)
	}
	refreshAt := fake.Now().Add(first.expiresAt.Sub(fake.Now()) / 2)
	if !refreshAt.Before(first.expiresAt) {
		t.Fatalf("half the time left is %s, not before the credential's expiry %s", refreshAt, first.expiresAt)
	}
	fireArmedAt(t, fake, refreshAt, "the refresh loop to reschedule its refresh at half the time left")
	waitFor(t, func() bool {
		cred := b.cred.Load()
		return cred != nil && cred != first && cred.id == first.id && cred.expiresAt.After(first.expiresAt)
	})
}

// heldRefreshLoop holds a refresh loop's goroutine for a row, through the loop's test hooks: at
// the due of its nth refresh (testRefreshDue), and where it next waits once the row asks for that
// (releaseToNextWait, testRefreshLoopWaits). Each hold announces itself on due or waiting and
// lasts until the row sends on resume, or ctx ends.
type heldRefreshLoop struct {
	due, waiting, resume chan struct{}
	dues                 atomic.Int32
	holdWait             atomic.Bool
}

func holdRefreshLoop(ctx context.Context, b *Broker, nth int32) *heldRefreshLoop {
	h := &heldRefreshLoop{due: make(chan struct{}), waiting: make(chan struct{}), resume: make(chan struct{})}
	hold := func(at chan struct{}) {
		select {
		case at <- struct{}{}:
		case <-ctx.Done():
			return
		}
		select {
		case <-h.resume:
		case <-ctx.Done():
		}
	}
	b.testRefreshDue = func() {
		if h.dues.Add(1) == nth {
			hold(h.due)
		}
	}
	b.testRefreshLoopWaits = func() {
		if h.holdWait.CompareAndSwap(true, false) {
			hold(h.waiting)
		}
	}
	return h
}

// releaseToNextWait lets the loop held at a due run its refresh, and holds it where it next waits.
func (h *heldRefreshLoop) releaseToNextWait(t *testing.T, what string) {
	t.Helper()
	h.holdWait.Store(true)
	h.resume <- struct{}{}
	testwait.Receive(t, what, h.waiting)
}

// reloginWhileHeld logs b in again while its refresh loop is held at a due, and waits for the
// login's install to ask the loop to reschedule. It returns the login's credential.
func reloginWhileHeld(t *testing.T, b *Broker) *machineCredential {
	t.Helper()
	relogged := expiryLogin(t, b)
	testwait.Until(t, "the login's install to ask the held refresh loop to reschedule", func() (int, bool) {
		pending := len(b.refreshSignals().reschedule)
		return pending, pending == 1
	})
	return relogged
}

// TestARefreshThatRacesALoginKeepsItsRetryAfterALostAnswer: a login can install its credential
// after the refresh loop's timer fired and before the refresh that timer fires takes credMu, so
// that refresh renews the login's credential. When the broker's answer to it is lost, the loop
// retries at the 15 s retry, inside the broker's rotation grace, with the outcome unknown. The
// login's reschedule, which that refresh already covered, must not reset the schedule once that
// outcome is read: that would clear the unknown outcome and wait for the next refresh of the
// day, past the grace, and a refresh after the grace presents a token the broker may have rotated
// away, which it revokes the machine for. The row holds the loop between its timer and its
// refresh for the login, then where it next waits, and reads its wait and its pending wake-ups
// there.
func TestARefreshThatRacesALoginKeepsItsRetryAfterALostAnswer(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	fake := clocktest.New(time.Now())
	b := loggedInBroker(t, f, "ada@example.com", func(b *Broker) { b.Clock = fake })
	b.refreshEvery = time.Hour
	// A refresh before the loop takes the first login's reschedule, as Start takes its own
	// install's, so the loop starts with no reschedule pending.
	if err := b.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := holdRefreshLoop(ctx, b, 1)
	go b.refreshLoop(ctx, 0, b.newRetrySchedule())
	testwait.Receive(t, "the refresh loop's first refresh to come due", h.due)
	relogged := reloginWhileHeld(t, b)
	f.mu.Lock()
	f.refreshOutcome = "unavailable"
	f.mu.Unlock()
	h.releaseToNextWait(t, "the refresh loop to wait after the refresh the broker did not answer")
	if held := b.cred.Load(); held != relogged {
		t.Fatalf("after the refresh the broker did not answer the helper holds %+v; want the login's credential, kept", held)
	}
	retryAt := fake.Now().Add(b.refreshRetryOrDefault())
	if armed := fake.Armed(); !slices.ContainsFunc(armed, retryAt.Equal) {
		t.Fatalf("after the refresh the broker did not answer the fake holds %v; want the loop's retry at %s", armed, retryAt)
	}
	if pending := len(b.refreshSignals().reschedule); pending != 0 {
		t.Fatalf("as the loop waits for its retry, %d reschedule is pending for the login the refresh already renewed: the loop would read it, clear the unknown outcome and wait %s instead of its retry of %s",
			pending, b.nextRefresh(b.refreshEvery), b.refreshRetryOrDefault())
	}
	h.resume <- struct{}{}
	f.mu.Lock()
	f.refreshOutcome = ""
	f.mu.Unlock()
	fireArmedAt(t, fake, retryAt, "the refresh loop's retry after the refresh the broker did not answer")
	waitFor(t, func() bool {
		cred := b.cred.Load()
		return cred != nil && cred != relogged && cred.id == relogged.id
	})
}

// TestARefreshThatRacesALoginStartsTheLoginsBackoff: a login that installs after the refresh
// loop's timer fired and before the refresh that timer fires takes credMu resets the loop's
// schedule as every install does, though that refresh takes the login's reschedule. When the
// broker refuses the login's refresh without ending its grant, the loop waits the backoff's start
// (a minute), not the backoff the previous credential's refusals grew, which goes up to an hour
// and can outlast a credential that lives an hour or less. The row grows the backoff with three
// refusals, holds the loop at its fourth refresh's due for the login, then where it next waits,
// and reads its wait there.
func TestARefreshThatRacesALoginStartsTheLoginsBackoff(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	fake := clocktest.New(time.Now())
	b := loggedInBroker(t, f, "ada@example.com", func(b *Broker) { b.Clock = fake })
	b.refreshEvery = time.Hour
	// The broker refuses each refresh with an answer that ends no grant (invalid_grant at 403,
	// oauthrefusal.EndsGrant), so the loop backs off.
	f.mu.Lock()
	f.refreshOutcome, f.oauthErrorStatus = "invalid_grant", http.StatusForbidden
	f.mu.Unlock()
	// A refresh before the loop takes the first login's reschedule, as Start takes its own
	// install's, so the loop starts with no reschedule pending.
	if err := b.refresh(context.Background()); err == nil {
		t.Fatal("a refresh the broker answered 403 invalid_grant settled; want it refused")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := holdRefreshLoop(ctx, b, 4)
	go b.refreshLoop(ctx, 0, b.newRetrySchedule())
	for _, wait := range []time.Duration{defaultRefreshBackoff, 2 * defaultRefreshBackoff, 4 * defaultRefreshBackoff} {
		fireArmedAt(t, fake, fake.Now().Add(wait), "the refresh loop's backoff of "+wait.String()+" after a refused refresh")
	}
	testwait.Receive(t, "the refresh loop's fourth refresh to come due", h.due)
	relogged := reloginWhileHeld(t, b)
	h.releaseToNextWait(t, "the refresh loop to wait after the broker refused the login's refresh")
	if held := b.cred.Load(); held != relogged {
		t.Fatalf("after the broker refused the login's refresh the helper holds %+v; want the login's credential, kept", held)
	}
	backoffAt := fake.Now().Add(defaultRefreshBackoff)
	if armed := fake.Armed(); !slices.ContainsFunc(armed, backoffAt.Equal) {
		t.Fatalf("after the broker refused the login's refresh the fake holds %v, the fake at %s; want the loop's backoff restarted at %s, %s from now",
			armed, fake.Now(), backoffAt, defaultRefreshBackoff)
	}
	h.resume <- struct{}{}
	f.mu.Lock()
	f.refreshOutcome, f.oauthErrorStatus = "", 0
	f.mu.Unlock()
	fireArmedAt(t, fake, backoffAt, "the refresh loop's restarted backoff")
	waitFor(t, func() bool {
		cred := b.cred.Load()
		return cred != nil && cred != relogged && cred.id == relogged.id
	})
}

func TestNextRefreshIsHalfTheTimeLeftAtMostEvery(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	b := &Broker{Clock: fake}
	if got := b.nextRefresh(24 * time.Hour); got != 24*time.Hour {
		t.Fatalf("holding nothing: %s; want every", got)
	}
	b.cred.Store(&machineCredential{expiresAt: fake.Now().Add(4 * time.Hour)})
	if got := b.nextRefresh(24 * time.Hour); got != 2*time.Hour {
		t.Fatalf("4 h left: %s; want 2 h", got)
	}
	b.cred.Store(&machineCredential{expiresAt: fake.Now().Add(7 * 24 * time.Hour)})
	if got := b.nextRefresh(24 * time.Hour); got != 24*time.Hour {
		t.Fatalf("a week left: %s; want a day", got)
	}
	b.cred.Store(&machineCredential{expiresAt: fake.Now().Add(-time.Hour)})
	if got := b.nextRefresh(24 * time.Hour); got != 0 {
		t.Fatalf("past its expiry: %s; want 0", got)
	}
}
