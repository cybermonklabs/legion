package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api/unreadablekeysettest"
	"github.com/sjawhar/envoy/internal/cipher/leasetime"
	"github.com/sjawhar/envoy/internal/logtest"
)

// syncWriter is a stderr a renew loop running on its own goroutine writes and a test reads.
type syncWriter = logtest.Buffer

// receive is the next value from ch, failing the test when none has arrived by the moment the
// waits of these tests give up (waitsGaveUp). A regression that turns a terminal refusal into a
// retry (or the reverse) then fails the test with this text, not go test's alarm.
func receive[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	v, ok := received(t, ch)
	if !ok {
		t.Fatalf("no %s, %s before the test binary's deadline", what, waitMargin)
	}
	return v
}

// awaitRetry waits for renewLoop to reach its retry wait and returns that wait's channel. It
// fails the test at once when the loop exits instead (the refusal was treated as terminal), and
// when it has done neither by the moment the waits of these tests give up (waitsGaveUp).
func awaitRetry(t *testing.T, waits <-chan chan time.Time, result <-chan int, what string) chan time.Time {
	t.Helper()
	giveUp := time.NewTimer(untilGiveUp(t))
	defer giveUp.Stop()
	select {
	case wait := <-waits:
		return wait
	case code := <-result:
		t.Fatalf("renew loop exited %d on %s, want it to wait and retry", code, what)
	case <-giveUp.C:
		t.Fatalf("renew loop neither retried nor exited on %s, %s before the test binary's deadline", what, waitMargin)
	}
	return nil
}

// steppedWaits is an injected renewLoop wait: each call hands the test a channel through waits,
// which the loop then blocks on until the test sends on it, so every step is the test's.
func steppedWaits(capacity int) (chan chan time.Time, func(time.Duration) <-chan time.Time) {
	waits := make(chan chan time.Time, capacity)
	return waits, func(time.Duration) <-chan time.Time {
		ch := make(chan time.Time, 1)
		waits <- ch
		return ch
	}
}

// releaseHeld releases a wait renewLoop is held on, a channel its injected wait handed back that
// holds no value, and returns once the loop has taken the release. It fails the test at once when
// a renewal reaches the stand-in first (arrived carries the stand-in's count of renewals): the
// loop sent it while the wait was held, before the test released it. As awaitRetry does, it fails
// the test when the loop exits instead, and when neither has come by the moment the waits of these
// tests give up (waitsGaveUp).
func releaseHeld(t *testing.T, held chan<- time.Time, arrived, result <-chan int, what string) {
	t.Helper()
	giveUp := time.NewTimer(untilGiveUp(t))
	defer giveUp.Stop()
	select {
	case held <- time.Now():
	case n := <-arrived:
		t.Fatalf("renewal %d reached the stand-in while renew was held on %s, before the test released it", n, what)
	case code := <-result:
		t.Fatalf("renew loop exited %d while held on %s, want it to wait for the test's release", code, what)
	case <-giveUp.C:
		t.Fatalf("renew loop never took the release of %s, %s before the test binary's deadline", what, waitMargin)
	}
}

func renewalSession(t *testing.T, broker string) (*client, Signer, string, string) {
	t.Helper()
	dir := newKeyDir(t)
	t.Setenv("AGENT_SECRETS_URL", broker)
	t.Setenv("AGENT_SECRETS_KEY_DIR", dir)
	t.Setenv("AGENT_SECRETS_HELPER_SOCK", "")
	base, enrollmentID, signer, err := sessionContext(io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	return newClient(base), signer, enrollmentID, dir
}

// TestRenewSendsThePodsCurrentToken: renewLoop reads the projected token again before every
// request. The test advances the loop through a channel, so the rotation and the terminal broker
// refusal are steps, not wall-clock delays. ENROLLMENT_NOT_LIVE exits exitRenewRefused so the
// worker shim can stop instead of restarting a renewer whose enrollment has ended.
func TestRenewSendsThePodsCurrentToken(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.renewalSession, t.Setenv at renew_test.go:69); it signals the test process or changes its signal handling (main.renewalSession, main.sessionContext, main.chainSessionContext, main.buildChainSigner, main.selectSigner, main.signerChain, main.machineChainSource, main.registerMachine, main.registerMachineSession, (*Client).Token, (*Client).tradeHeld, (*Client).trade, (*ExternalAccountIdentity).Token, (gcloudToken).Token, main.runGcloud, main.runRecorded, main.watchSignalsWhileGcloudRuns, signal.Notify at secret_gcp.go:558); it sets a package variable the package's other tests read (main.renewalSession, main.sessionContext, main.chainSessionContext, main.buildChainSigner, main.selectSigner, main.signerChain, main.machineChainSource, main.registerMachine, main.registerMachineSession, (*Client).Token, (*Client).tradeHeld, (*Client).trade, (*ExternalAccountIdentity).Token, (gcloudToken).Token, main.runGcloud, main.runRecorded, runningGcloud set at secret_gcp.go:516).
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("first-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var bodies []string
	first := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read renew body: %v", err)
		}
		mu.Lock()
		bodies = append(bodies, string(raw))
		n := len(bodies)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			if err := os.WriteFile(tokenFile, []byte("rotated-token\n"), 0o600); err != nil {
				t.Errorf("rotate token: %v", err)
			}
			first <- struct{}{}
			_ = json.NewEncoder(w).Encode(map[string]any{"lease_expires_at": time.Now().Add(time.Hour)})
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": "ENROLLMENT_NOT_LIVE", "error": "enrollment is not live"})
	}))
	defer srv.Close()
	client, signer, enrollmentID, _ := renewalSession(t, srv.URL)
	waits, after := steppedWaits(1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stderr bytes.Buffer
	result := make(chan int, 1)
	go func() {
		result <- renewLoop(ctx, client, signer, enrollmentID, tokenFile, &stderr, after)
	}()
	receive(t, first, "first renewal")
	receive(t, waits, "wait for the next renewal") <- time.Now()
	if code := receive(t, result, "renew loop exit"); code != exitRenewRefused {
		t.Fatalf("renew loop exit = %d, want terminal-refusal code %d", code, exitRenewRefused)
	}
	if got := stderr.String(); !strings.Contains(got, "enrollment "+enrollmentID) || !strings.Contains(got, "HTTP 401 ENROLLMENT_NOT_LIVE") {
		t.Fatalf("terminal refusal stderr %q, want enrollment, HTTP status and broker code", got)
	}
	mu.Lock()
	got := append([]string(nil), bodies...)
	mu.Unlock()
	want := []string{`{"pod_token":"first-token"}`, `{"pod_token":"rotated-token"}`}
	if len(got) != len(want) {
		t.Fatalf("renew bodies %q, want %q", got, want)
	}
	for i := range want {
		if strings.TrimSpace(got[i]) != want[i] {
			t.Fatalf("renew body %d = %q, want %q", i, got[i], want[i])
		}
	}
}

// TestRenewWithoutAPodTokenFileSendsNoBody: a box renewal posts no body, and a refusal outside the
// terminal set (here an iat-skewed PROOF_INVALID) reaches the retry wait rather than exit 76.
func TestRenewWithoutAPodTokenFileSendsNoBody(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.renewalSession, t.Setenv at renew_test.go:69); it signals the test process or changes its signal handling (main.renewalSession, main.sessionContext, main.chainSessionContext, main.buildChainSigner, main.selectSigner, main.signerChain, main.machineChainSource, main.registerMachine, main.registerMachineSession, (*Client).Token, (*Client).tradeHeld, (*Client).trade, (*ExternalAccountIdentity).Token, (gcloudToken).Token, main.runGcloud, main.runRecorded, main.watchSignalsWhileGcloudRuns, signal.Notify at secret_gcp.go:558); it sets a package variable the package's other tests read (main.renewalSession, main.sessionContext, main.chainSessionContext, main.buildChainSigner, main.selectSigner, main.signerChain, main.machineChainSource, main.registerMachine, main.registerMachineSession, (*Client).Token, (*Client).tradeHeld, (*Client).trade, (*ExternalAccountIdentity).Token, (gcloudToken).Token, main.runGcloud, main.runRecorded, runningGcloud set at secret_gcp.go:516).
	var mu sync.Mutex
	var bodies [][]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read renew body: %v", err)
		}
		mu.Lock()
		bodies = append(bodies, raw)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": "PROOF_INVALID", "error": "proof invalid: iat outside the allowed skew"})
	}))
	defer srv.Close()
	client, signer, enrollmentID, _ := renewalSession(t, srv.URL)
	waits, after := steppedWaits(1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan int, 1)
	go func() {
		result <- renewLoop(ctx, client, signer, enrollmentID, "", io.Discard, after)
	}()
	awaitRetry(t, waits, result, "an iat-skewed PROOF_INVALID")
	mu.Lock()
	got := append([][]byte(nil), bodies...)
	mu.Unlock()
	if len(got) != 1 || len(got[0]) != 0 {
		t.Fatalf("renew bodies %q, want one request with no body", got)
	}
	cancel()
	if code := receive(t, result, "renew loop exit after cancellation"); code != 0 {
		t.Fatalf("renew loop exit after retry cancellation = %d, want 0", code)
	}
}

// TestRenewStopsOnlyForTerminalBrokerCodes: POD_TOKEN_REQUIRED and ENROLLMENT_NOT_LIVE exit 76,
// and so does an older broker's PROOF_INVALID that says the enrollment is not live (its renew
// handler's and its proof check's wording), since that broker has no ENROLLMENT_NOT_LIVE to send.
// The injected wait fails the test, so a terminal code that regresses to a retry fails at once.
func TestRenewStopsOnlyForTerminalBrokerCodes(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.renewalSession, t.Setenv at renew_test.go:69); it signals the test process or changes its signal handling (main.renewalSession, main.sessionContext, main.chainSessionContext, main.buildChainSigner, main.selectSigner, main.signerChain, main.machineChainSource, main.registerMachine, main.registerMachineSession, (*Client).Token, (*Client).tradeHeld, (*Client).trade, (*ExternalAccountIdentity).Token, (gcloudToken).Token, main.runGcloud, main.runRecorded, main.watchSignalsWhileGcloudRuns, signal.Notify at secret_gcp.go:558); it sets a package variable the package's other tests read (main.renewalSession, main.sessionContext, main.chainSessionContext, main.buildChainSigner, main.selectSigner, main.signerChain, main.machineChainSource, main.registerMachine, main.registerMachineSession, (*Client).Token, (*Client).tradeHeld, (*Client).trade, (*ExternalAccountIdentity).Token, (gcloudToken).Token, main.runGcloud, main.runRecorded, runningGcloud set at secret_gcp.go:516).
	for _, tc := range []struct {
		code, message string
		status        int
	}{
		{"POD_TOKEN_REQUIRED", "a pod enrollment's renewal must carry its projected token", http.StatusForbidden},
		{"ENROLLMENT_NOT_LIVE", "enrollment is not live", http.StatusUnauthorized},
		{"PROOF_INVALID", "enrollment is not live", http.StatusUnauthorized},
		{"PROOF_INVALID", "proof invalid: not live", http.StatusUnauthorized},
	} {
		t.Run(tc.code+" "+tc.message, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).Encode(map[string]string{"code": tc.code, "error": tc.message})
			}))
			defer srv.Close()
			client, signer, enrollmentID, _ := renewalSession(t, srv.URL)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			after := func(time.Duration) <-chan time.Time {
				t.Errorf("renew loop waited to retry %s %q, want it to exit %d at once", tc.code, tc.message, exitRenewRefused)
				cancel()
				return make(chan time.Time)
			}
			if got := renewLoop(ctx, client, signer, enrollmentID, "", io.Discard, after); got != exitRenewRefused {
				t.Fatalf("renew loop exit = %d, want %d", got, exitRenewRefused)
			}
		})
	}
}

// TestRenewRetriesEveryOtherRefusal: a refusal outside the terminal set keeps the retry backoff.
// POD_IDENTITY_MISMATCH is among them because an older broker answers it for a token it could not
// verify while its issuer or key set was unreachable (a current one answers 503 ISSUER_UNAVAILABLE,
// whose Retry-After renew waits out); a real mismatch is bounded by the lease, after which the next
// renewal is ENROLLMENT_NOT_LIVE. POD_TOKEN_EXPIRED is retried with the token the file holds next,
// and PROOF_INVALID that does not say "not live" (clock skew, key, URL) can clear on its own.
func TestRenewRetriesEveryOtherRefusal(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.renewalSession, t.Setenv at renew_test.go:69); it signals the test process or changes its signal handling (main.renewalSession, main.sessionContext, main.chainSessionContext, main.buildChainSigner, main.selectSigner, main.signerChain, main.machineChainSource, main.registerMachine, main.registerMachineSession, (*Client).Token, (*Client).tradeHeld, (*Client).trade, (*ExternalAccountIdentity).Token, (gcloudToken).Token, main.runGcloud, main.runRecorded, main.watchSignalsWhileGcloudRuns, signal.Notify at secret_gcp.go:558); it sets a package variable the package's other tests read (main.renewalSession, main.sessionContext, main.chainSessionContext, main.buildChainSigner, main.selectSigner, main.signerChain, main.machineChainSource, main.registerMachine, main.registerMachineSession, (*Client).Token, (*Client).tradeHeld, (*Client).trade, (*ExternalAccountIdentity).Token, (gcloudToken).Token, main.runGcloud, main.runRecorded, runningGcloud set at secret_gcp.go:516).
	for _, tc := range []struct {
		code, message string
		status        int
	}{
		{"POD_IDENTITY_MISMATCH", "the projected token does not identify this pod", http.StatusForbidden},
		{"POD_TOKEN_EXPIRED", "the projected token has expired (oidc: token expired at 2026-10-11T07:41:46Z)", http.StatusForbidden},
		{"PROOF_INVALID", "proof invalid: iat outside the allowed skew", http.StatusUnauthorized},
		{"PROOF_INVALID", "proof invalid: htm/htu do not match the request", http.StatusUnauthorized},
	} {
		t.Run(tc.code+" "+tc.message, func(t *testing.T) {
			tokenFile := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(tokenFile, []byte("a-pod-token\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			requests := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				requests++
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).Encode(map[string]string{"code": tc.code, "error": tc.message})
			}))
			defer srv.Close()
			client, signer, enrollmentID, _ := renewalSession(t, srv.URL)
			waits, after := steppedWaits(1)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result := make(chan int, 1)
			go func() {
				result <- renewLoop(ctx, client, signer, enrollmentID, tokenFile, io.Discard, after)
			}()
			awaitRetry(t, waits, result, tc.code) <- time.Now()
			awaitRetry(t, waits, result, tc.code+" again")
			mu.Lock()
			got := requests
			mu.Unlock()
			if got != 2 {
				t.Fatalf("broker requests after two %s refusals = %d, want 2", tc.code, got)
			}
			cancel()
			if code := receive(t, result, "renew loop exit after cancellation"); code != 0 {
				t.Fatalf("renew loop exit after cancellation = %d, want 0", code)
			}
		})
	}
}

// TestRenewRefusesAnUnreadableOrBlankPodTokenFile: a configured token file must be nonblank before
// cmdRenew sends anything. A blank projected file is never silently turned into the legacy
// bodyless renewal, at startup or after a successful renewal, and the refusal is an ERROR naming
// the enrollment, since the broker hears nothing and the lease lapses.
func TestRenewRefusesAnUnreadableOrBlankPodTokenFile(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at renew_test.go:294); it signals the test process or changes its signal handling (main.cmdRenew, signal.NotifyContext at main.go:858); it sets a package variable the package's other tests read (main.cmdRenew, main.renewContext, main.chainSessionContext, main.buildChainSigner, main.selectSigner, main.signerChain, main.machineChainSource, main.registerMachine, main.registerMachineSession, (*Client).Token, (*Client).tradeHeld, (*Client).trade, (*ExternalAccountIdentity).Token, (gcloudToken).Token, main.runGcloud, main.runRecorded, runningGcloud set at secret_gcp.go:516).
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": "PROOF_INVALID", "error": "enrollment is not live"})
	}))
	defer srv.Close()
	keyDir := newKeyDir(t)
	t.Setenv("AGENT_SECRETS_URL", srv.URL)
	t.Setenv("AGENT_SECRETS_KEY_DIR", keyDir)
	t.Setenv("AGENT_SECRETS_HELPER_SOCK", "")
	for name, content := range map[string]*string{
		"unreadable": nil,
		"blank":      new(" \n\t "),
	} {
		t.Run(name, func(t *testing.T) {
			requests = 0
			path := filepath.Join(t.TempDir(), "token")
			if content != nil {
				if err := os.WriteFile(path, []byte(*content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var stderr bytes.Buffer
			if code := cmdRenew([]string{"--pod-token-file", path}, io.Discard, &stderr); code != exitUsageError ||
				!strings.Contains(stderr.String(), "--pod-token-file") || strings.Contains(stderr.String(), path) {
				t.Fatalf("renew --pod-token-file %s: exit %d stderr %q, want usage naming the file by --pod-token-file, never by its path", name, code, stderr.String())
			}
			if want := "ERROR: enrollment " + testEnrollmentID + " cannot read its pod token"; !strings.Contains(stderr.String(), want) {
				t.Fatalf("renew --pod-token-file %s: stderr %q, want %q", name, stderr.String(), want)
			}
			if requests != 0 {
				t.Fatalf("blank/unreadable token sent %d broker requests, want none", requests)
			}
		})
	}
}

// TestRenewNeverSendsABlankLaterToken: after one successful renewal, a token file that turns blank
// is a local transient error and starts the retry wait, printed as an ERROR naming the enrollment;
// it never makes a second, bodyless request.
func TestRenewNeverSendsABlankLaterToken(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.renewalSession, t.Setenv at renew_test.go:69); it signals the test process or changes its signal handling (main.renewalSession, main.sessionContext, main.chainSessionContext, main.buildChainSigner, main.selectSigner, main.signerChain, main.machineChainSource, main.registerMachine, main.registerMachineSession, (*Client).Token, (*Client).tradeHeld, (*Client).trade, (*ExternalAccountIdentity).Token, (gcloudToken).Token, main.runGcloud, main.runRecorded, main.watchSignalsWhileGcloudRuns, signal.Notify at secret_gcp.go:558); it sets a package variable the package's other tests read (main.renewalSession, main.sessionContext, main.chainSessionContext, main.buildChainSigner, main.selectSigner, main.signerChain, main.machineChainSource, main.registerMachine, main.registerMachineSession, (*Client).Token, (*Client).tradeHeld, (*Client).trade, (*ExternalAccountIdentity).Token, (gcloudToken).Token, main.runGcloud, main.runRecorded, runningGcloud set at secret_gcp.go:516).
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("first-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	first := make(chan struct{}, 1)
	var mu sync.Mutex
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		n := requests
		mu.Unlock()
		if n != 1 {
			t.Errorf("unexpected broker request %d", n)
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "ENROLLMENT_NOT_LIVE", "error": "enrollment is not live"})
			return
		}
		if err := os.WriteFile(tokenFile, []byte(" \n"), 0o600); err != nil {
			t.Errorf("blank the token: %v", err)
		}
		first <- struct{}{}
		_ = json.NewEncoder(w).Encode(map[string]any{"lease_expires_at": time.Now().Add(time.Hour)})
	}))
	defer srv.Close()
	client, signer, enrollmentID, _ := renewalSession(t, srv.URL)
	waits, after := steppedWaits(2)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan int, 1)
	var stderr syncWriter
	go func() {
		result <- renewLoop(ctx, client, signer, enrollmentID, tokenFile, &stderr, after)
	}()
	receive(t, first, "first renewal")
	awaitRetry(t, waits, result, "the wait after the first renewal") <- time.Now()
	awaitRetry(t, waits, result, "a blank later token")
	mu.Lock()
	got := requests
	mu.Unlock()
	if got != 1 {
		t.Fatalf("blank later token sent %d broker requests, want one", got)
	}
	if want := "ERROR: enrollment " + enrollmentID + " cannot read its pod token"; !strings.Contains(stderr.String(), want) {
		t.Fatalf("blank later token stderr %q, want %q", stderr.String(), want)
	}
	cancel()
	if code := receive(t, result, "renew loop exit after cancellation"); code != 0 {
		t.Fatalf("renew loop exit after cancellation = %d, want 0", code)
	}
}

func TestUsageDocumentsPermanentRenewalRefusalExit(t *testing.T) {
	t.Parallel()
	if !strings.Contains(usage(), "76 permanent renewal refusal") {
		t.Fatalf("usage does not document exit 76: %q", usage())
	}
}

// TestRenewHelpNamesTheTerminalSet: renew's help names every member of terminalRenewal, so the
// help and the set Permanent reads cannot drift apart.
func TestRenewHelpNamesTheTerminalSet(t *testing.T) {
	t.Parallel()
	summary := strings.ReplaceAll(lookupCommand("renew").summary, "\n", " ")
	for _, want := range append(append([]string(nil), terminalRenewal.Codes...), terminalRenewal.LegacyCode, `"`+terminalRenewal.LegacyMessage+`"`) {
		if !strings.Contains(summary, want) {
			t.Errorf("renew help %q does not name %s", summary, want)
		}
	}
	if strings.Contains(summary, "POD_IDENTITY_MISMATCH") {
		t.Errorf("renew help %q names POD_IDENTITY_MISMATCH, which retries", summary)
	}
}

// TestRenewWaitsOutA503sRetryAfter: a renewal the broker answers 503 with Retry-After, its answer
// when it could not check the pod's token because the issuer's key set could not be read, is tried
// again after the larger of renew's own backoff (2 s, doubling to 10 s) and that wait, a wait
// above a minute read as a minute. Each answer is the broker's own (unreadablekeysettest) with its
// Retry-After alone changed per row, and each of the loop's waits is held by the test: the
// injected wait sends how long the loop asked on asked, where the row reads it, and releaseHeld
// releases it. "5 s at 2 s": the first retry waits the 5 s over the 2 s backoff. "5 s at 10 s":
// the backoff passes the 5 s at its third step, 8 s, and the fourth waits the backoff's 10 s.
// "90 s": 60 s. "a front door's 503": a 503 that is not the broker's ISSUER_UNAVAILABLE, such as
// a front door's with no broker behind it, keeps the 2 s backoff whatever wait it names, the
// schedule the broker's lease bound walks.
//
// The stand-in answers a row's 503s, one for each wait the row names, then the 200 a renewal gets
// in this file's other tests, a lease of an hour, and counts the renewals it is sent. None reaches
// it while the loop is held on a wait: each wait is a channel that holds no value, so the test's
// release of it completes only when the loop takes it, and a renewal that reaches the stand-in
// before then fails the row (releaseHeld). The next renewal arrives only once the test has
// released the wait. The run ends on the stand-in's 200, which the loop takes as a renewal: the
// wait it asks for next is the lease's renewal step, a third of the hour left, and no retry wait,
// which is a minute at most, and no renewal reaches the stand-in while it holds that one.
func TestRenewWaitsOutA503sRetryAfter(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv in renewalSession).
	fixture := unreadablekeysettest.Read(t).JSONRoute
	for _, row := range []struct {
		name       string
		retryAfter string
		frontDoor  bool
		want       []time.Duration
	}{
		{"5 s at 2 s", "5", false, []time.Duration{5 * time.Second}},
		{"5 s at 10 s", "5", false, []time.Duration{5 * time.Second, 5 * time.Second, 8 * time.Second, 10 * time.Second}},
		{"90 s", "90", false, []time.Duration{time.Minute}},
		{"a front door's 503", "30", true, []time.Duration{2 * time.Second}},
	} {
		t.Run(row.name, func(t *testing.T) {
			tokenFile := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(tokenFile, []byte("a-pod-token\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			answer := fixture.Asking(row.retryAfter)
			// renewals counts the renewals the stand-in is sent, and arrived carries that count at
			// each. Its send never blocks, so a loop that stopped waiting cannot hold the stand-in,
			// and renewals still counts every renewal arrived dropped.
			var mu sync.Mutex
			renewals := 0
			arrived := make(chan int, len(row.want)+1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				mu.Lock()
				renewals++
				n := renewals
				mu.Unlock()
				select {
				case arrived <- n:
				default:
				}
				if n > len(row.want) {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{"lease_expires_at": time.Now().Add(time.Hour)})
					return
				}
				if row.frontDoor {
					w.Header().Set("Retry-After", row.retryAfter)
					http.Error(w, "no healthy upstream", http.StatusServiceUnavailable)
					return
				}
				answer.Write(w)
			}))
			defer srv.Close()
			client, signer, enrollmentID, _ := renewalSession(t, srv.URL)
			// Each wait the loop asks for is handed to the test (waits), with how long it asked
			// (asked), as steppedWaits hands it. Its channel holds no value, unlike steppedWaits',
			// so the test's release completes only when the loop takes it (releaseHeld).
			waits := make(chan chan time.Time, 1)
			asked := make(chan time.Duration, len(row.want)+1)
			after := func(d time.Duration) <-chan time.Time {
				asked <- d
				held := make(chan time.Time)
				waits <- held
				return held
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result := make(chan int, 1)
			go func() {
				result <- renewLoop(ctx, client, signer, enrollmentID, tokenFile, io.Discard, after)
			}()
			var got []time.Duration
			for i := range row.want {
				if n := receive(t, arrived, "renewal for the stand-in to answer 503"); n != i+1 {
					t.Fatalf("the stand-in counted renewal %d after renew had waited %d times, want renewal %d", n, i, i+1)
				}
				wait := awaitRetry(t, waits, result, "a 503 asking "+row.retryAfter+" s")
				got = append(got, <-asked)
				releaseHeld(t, wait, arrived, result, "its "+got[i].String()+" wait after a 503 asking "+row.retryAfter+" s")
			}
			if !slices.Equal(got, row.want) {
				t.Fatalf("renew waited %v after renewals answered 503 asking %s s, want %v", got, row.retryAfter, row.want)
			}
			if n := receive(t, arrived, "renewal after the last wait"); n != len(row.want)+1 {
				t.Fatalf("the stand-in counted renewal %d after renew had waited %d times, want renewal %d", n, len(row.want), len(row.want)+1)
			}
			awaitRetry(t, waits, result, "the renewal the stand-in answered 200")
			if step, most := <-asked, leasetime.RenewAfter(time.Hour); step <= time.Minute || step > most {
				t.Fatalf("after the stand-in answered the renewal 200 with a lease of an hour, renew waited %s, want the lease's renewal step, a third of what is left of the hour (at most %s), and no retry wait (a minute at most)", step, most)
			}
			cancel()
			if code := receive(t, result, "renew loop exit after cancellation"); code != 0 {
				t.Fatalf("renew loop exit after cancellation = %d, want 0", code)
			}
			mu.Lock()
			sent := renewals
			mu.Unlock()
			if want := len(row.want) + 1; sent != want {
				t.Fatalf("the stand-in was sent %d renewals, want %d: one for each 503, then the one it answered 200, and none while renew waited for the lease's renewal step", sent, want)
			}
		})
	}
}
