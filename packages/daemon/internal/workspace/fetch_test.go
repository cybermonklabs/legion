package workspace

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testport"
)

type gitFailure struct {
	name               string
	result             Result
	transient, outside bool
}

var gitFailures = func() []gitFailure {
	const access = "fatal: unable to access 'https://github.com/acme/widgets/': "
	return []gitFailure{
		{"an HTTP/2 stream cancelled mid-pack", fatal("error: RPC failed; curl 92 HTTP/2 stream 7 was not closed cleanly: CANCEL (err 8)\nfatal: early EOF\nfatal: fetch-pack: invalid index-pack output\n"), true, true},
		{"a 408 on the pack request", fatal("error: RPC failed; HTTP 408 curl 22 The requested URL returned error: 408\nfatal: expected 'packfile'\n"), true, true},
		{"a connect that timed out", fatal(access + "Failed to connect to github.com port 443 after 127010 ms: Couldn't connect to server\n"), true, true},
		{"a transfer cut short", fatal("error: RPC failed; curl 18 transfer closed with outstanding read data remaining\nerror: 32 bytes of body are still expected\nfatal: expected flush after ref listing\n"), true, true},
		{"a 502 on a request of the transfer", fatal("error: RPC failed; HTTP 502 curl 22 The requested URL returned error: 502\nfatal: expected flush after ref listing\n"), true, true},
		{"a TLS read that failed mid-transfer", fatal("error: RPC failed; curl 56 GnuTLS recv error (-9): Error decoding the received TLS packet.\nfatal: early EOF\n"), true, true},
		{"a 408 on the first request", fatal("remote: nope\n" + access + "The requested URL returned error: 408\n"), true, true},
		{"a 429 on the first request", fatal(access + "The requested URL returned error: 429\n"), true, true},
		{"a 500 on the first request", fatal(access + "The requested URL returned error: 500\n"), true, true},
		{"a 503 on the first request", fatal(access + "The requested URL returned error: 503\n"), true, true},
		{"a host that did not resolve", fatal(access + "Could not resolve host: github.com\n"), true, true},
		{"a connection refused", fatal(access + "Failed to connect to github.com port 443 after 3 ms: Couldn't connect to server\n"), true, true},
		{"a connection reset", fatal(access + "Recv failure: Connection reset by peer\n"), true, true},
		{"an empty reply", fatal(access + "Empty reply from server\n"), true, true},
		{"a request that timed out", fatal(access + "Operation timed out after 300000 milliseconds with 0 out of 0 bytes received\n"), true, true},
		{"a TLS handshake closed under GnuTLS", fatal(access + "gnutls_handshake() failed: The TLS connection was non-properly terminated.\n"), true, true},
		{"a TLS handshake closed under OpenSSL", fatal(access + "OpenSSL SSL_connect: SSL_ERROR_SYSCALL in connection to github.com:443\n"), true, true},
		{"an HTTP/2 stream on the first request", fatal(access + "HTTP/2 stream 1 was not closed cleanly: INTERNAL_ERROR (err 2)\n"), true, true},
		{"a pack stream that ended early", fatal("fetch-pack: unexpected disconnect while reading sideband packet\nfatal: early EOF\nfatal: fetch-pack: invalid index-pack output\n"), true, true},
		{"a pack answer that ended before its pack", fatal("fatal: protocol error: bad pack header\n"), true, true},
		{"a host that did not resolve, for a URL with an apostrophe", fatal("fatal: unable to access 'https://github.com/o'reilly/widgets/': Could not resolve host: github.com\n"), true, true},

		{"the token refused", fatal("remote: Invalid username or token. Password authentication is not supported for Git operations.\nfatal: Authentication failed for 'https://github.com/acme/widgets/'\n"), false, true},
		{"no credential reached git", fatal("fatal: could not read Username for 'https://github.com': terminal prompts disabled\n"), false, false},
		{"the repository not found", fatal("remote: Repository not found.\nfatal: repository 'https://github.com/acme/widgets/' not found\n"), false, true},
		{"a 403 on the first request", fatal("remote: Write access to repository not granted.\n" + access + "The requested URL returned error: 403\n"), false, true},
		{"a 403 on a request of the transfer", fatal("error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403\nfatal: expected flush after ref listing\n"), false, true},
		{"a certificate GnuTLS did not verify", fatal(access + "server certificate verification failed. CAfile: /etc/ssl/certs/ca-certificates.crt CRLfile: none\n"), false, false},
		{"a certificate OpenSSL did not verify", fatal(access + "SSL certificate problem: unable to get local issuer certificate\n"), false, false},
		{"a certificate refused on a request of the transfer", fatal("error: RPC failed; curl 60 SSL certificate problem: unable to get local issuer certificate\nfatal: expected flush after ref listing\n"), false, false},
		{"a write that failed on a request of the transfer", fatal("error: RPC failed; curl 23 Failure writing output to destination\nfatal: early EOF\n"), false, false},
		{"a write of received data that failed", fatal("error: RPC failed; curl 23 Failed writing received data to disk/application\n"), false, false},
		{"a curl error nobody has seen on a request of the transfer", fatal("error: RPC failed; curl 999 something nobody has seen\nfatal: early EOF\n"), false, false},
		{"a destination already there", fatal("fatal: destination path '/legion/repos/github.com/acme/widgets.clone-1234' already exists and is not an empty directory.\n"), false, false},
		{"a full disk", fatal("fatal: write error: No space left on device\nfatal: fetch-pack: invalid index-pack output\n"), false, false},
		{"a bad object in the clone", Result{ExitCode: 1, Stderr: "fatal: bad object refs/jj/keep/1111111111111111111111111111111111111111\nerror: file:///tmp/bad-object/remote.git did not send all necessary objects\n"}, false, false},
		{"a transient text under another exit", Result{ExitCode: 1, Stderr: "error: RPC failed; curl 92 HTTP/2 stream 7 was not closed cleanly: CANCEL (err 8)\n"}, false, false},
		{"a clone killed by a signal", Result{ExitCode: -1, Stderr: "error: RPC failed; curl 92 HTTP/2 stream 7 was not closed cleanly: CANCEL (err 8)\n"}, false, false},
		{"a server's refused connection after git's report of its error", fatal("fatal: remote error: Negotiation failed.\n" + access +
			"Failed to connect to github.com port 443 after 1 ms: Couldn't connect to server\n"), false, false},
		{"a server's error that quotes curl's words", fatal("fatal: remote error: RPC failed; curl 56 Recv failure: Connection reset by peer\n"), false, false},
		{"a server's cut stream after git's report of its error", fatal("fatal: remote error: Negotiation failed.\nfatal: early EOF\n"), false, false},
		{"a server's 503 after a carriage return, then git's 403", fatal("remote: Permission denied.\r" + access + "The requested URL returned error: 503\n" + access +
			"The requested URL returned error: 403\n"), false, true},
		{"a server's stream cut in git's report of its error", fatal("fatal: remote error: Negotiation failed: early EOF\n"), false, false},
		{"a server's stream cut in a ref list git cannot read", fatal("fatal: invalid ls-refs response: malformed response: early EOF\n"), false, false},
		{"a 404 body with curl's words after a carriage return", fatal("remote: Not found.\rerror: RPC failed; curl 56 Recv failure: Connection reset by peer\n" +
			"fatal: repository 'https://github.com/acme/widgets/' not found\n"), false, false},
		{"a connection reset after the server's progress", fatal("remote: Counting objects: 10%        \rerror: RPC failed; curl 56 Recv failure: Connection reset by peer\n" +
			"fatal: expected 'packfile'\n"), true, true},
		{"a clone that timed out", Result{ExitCode: -1, TimedOut: true}, false, true},
	}
}()

func TestATransientCloneFailureIsToldFromAPermanentOne(t *testing.T) {
	t.Parallel()
	for _, tc := range gitFailures {
		t.Run(tc.name, func(t *testing.T) {
			if got := transientCloneFailure(tc.result); got != tc.transient {
				t.Fatalf("transientCloneFailure(%q, exit %d) = %t, want %t", tc.result.Stderr, tc.result.ExitCode, got, tc.transient)
			}
		})
	}
}

func TestAFailureOutsideTheVolumeIsReadFromGitsOutput(t *testing.T) {
	t.Parallel()
	for _, tc := range gitFailures {
		t.Run(tc.name, func(t *testing.T) {
			if got := outsideVolumeFailure(tc.result); got != tc.outside {
				t.Fatalf("outsideVolumeFailure(%q, exit %d, timed out %t) = %t, want %t", tc.result.Stderr, tc.result.ExitCode, tc.result.TimedOut, got, tc.outside)
			}
		})
	}
}

func TestAServersWordsAreNoTransportFailure(t *testing.T) {
	t.Parallel()
	access := "fatal: unable to access 'https://github.com/acme/widgets/': "
	for _, tc := range []struct{ name, said string }{
		{"a refused connection after the server's error", "Negotiation failed.\n" + access + "Failed to connect to github.com port 443 after 1 ms: Couldn't connect to server"},
		{"a cut stream after the server's error", "Negotiation failed.\nfatal: early EOF"},
		{"a 403 after the server's error", "Negotiation failed.\n" + access + "The requested URL returned error: 403"},
		{"a cut stream in the server's error", "Negotiation failed: early EOF"},
		{"a status in the server's error", "Negotiation failed: The requested URL returned error: 503"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
					_, _ = io.WriteString(w, packetLine("version 2")+packetLine("ls-refs")+packetLine("fetch")+"0000")
					return
				}
				w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
				_, _ = io.WriteString(w, packetLine("ERR "+tc.said)+"0000")
			}))
			t.Cleanup(server.Close)
			env := merge(os.Environ(), []string{"no_proxy=127.0.0.1", "NO_PROXY=127.0.0.1", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "LC_ALL=C"})
			result, err := NewRunnerIn(procgroup.NoReaper, env, testTimeout, testTools(t)).Run(t.Context(), Command{Argv: []string{"git", "ls-remote", server.URL + "/acme/widgets"},
				Dir: t.TempDir(), Timeout: time.Minute, Env: []string{"GIT_ALLOW_PROTOCOL=http"}})
			if err != nil || result.ExitCode != gitFatalExit || !strings.Contains(result.Stderr, "fatal: remote error: "+tc.said+"\n") {
				t.Fatalf("Run = exit %d, stderr %q, %v; want git's remote error with the server's words", result.ExitCode, result.Stderr, err)
			}
			if transientCloneFailure(result) || outsideVolumeFailure(result) || reviewTransportFailure(result) {
				t.Fatalf("the server's words %q read as a transport failure: transient %t, outside the volume %t, review %t",
					tc.said, transientCloneFailure(result), outsideVolumeFailure(result), reviewTransportFailure(result))
			}
		})
	}
}

func fatal(stderr string) Result { return Result{ExitCode: 128, Stderr: stderr} }

type failingFetch struct {
	*recordingRunner
	clock  *testClock
	took   time.Duration
	result Result

	attempts []fetchAttempt
}

type fetchAttempt struct {
	at      time.Time
	timeout time.Duration
}

func newFailingFetch(t *testing.T, clock *testClock, took time.Duration, result Result) *failingFetch {
	t.Helper()
	return &failingFetch{recordingRunner: newLocalRunner(t), clock: clock, took: took, result: result}
}

func (r *failingFetch) Run(ctx context.Context, command Command) (Result, error) {
	if command.Argv[0] != "git" || !slices.Contains(command.Argv, "fetch") {
		return r.recordingRunner.Run(ctx, command)
	}
	r.attempts = append(r.attempts, fetchAttempt{at: r.clock.Now(), timeout: command.Timeout})
	if command.Timeout <= r.took {
		r.clock.advance(command.Timeout)
		return Result{ExitCode: -1, TimedOut: true}, nil
	}
	r.clock.advance(r.took)
	return r.result, nil
}

func fetchesUnderTheBound(t *testing.T, run *failingFetch, clock *testClock) time.Duration {
	t.Helper()
	start := run.attempts[0].at
	for i, attempt := range run.attempts {
		if want := FetchTimeout - attempt.at.Sub(start); attempt.timeout != want {
			t.Errorf("fetch attempt %d started %s in with timeout %s, want what remained of the bound, %s", i+1, attempt.at.Sub(start), attempt.timeout, want)
		}
	}
	elapsed := clock.Now().Sub(start)
	if elapsed > FetchTimeout {
		t.Errorf("the fetch ran %s, past its %s bound", elapsed, FetchTimeout)
	}
	return elapsed
}

func TestFetchStopsAfterItsLastRetry(t *testing.T) {
	t.Parallel()
	clock := newTestClock()
	run := newFailingFetch(t, clock, 0, fatal("fatal: unable to access 'https://github.com/acme/widgets/': The requested URL returned error: 503\n"))
	req := fetchRequest(t)
	req.Clock = clock
	var logged []string
	req.Log = func(line string) { logged = append(logged, line) }

	err := Fetch(context.Background(), run, req)
	want := "fetch attempt 5 failed, and the fetch retries a fetch at most 4 times"
	if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "returned error: 503") {
		t.Fatalf("Fetch = %v, want the 503 and %q", err, want)
	}
	if !errors.Is(err, ErrOutsideVolume) {
		t.Errorf("Fetch = %v, want a failure outside the volume (ErrOutsideVolume)", err)
	}
	if len(run.attempts) != 5 || len(logged) != 4 {
		t.Fatalf("Fetch fetched %d times and logged %d retries, want 5 and 4", len(run.attempts), len(logged))
	}
	if !slices.Equal(clock.waits, fetchBackoff) {
		t.Fatalf("Fetch waited %v, want %v", clock.waits, fetchBackoff)
	}
	if elapsed := fetchesUnderTheBound(t, run, clock); elapsed != time.Minute+50*time.Second {
		t.Errorf("the fetch gave up %s in, want 1m50s", elapsed)
	}
}

func TestFetchKillsTheAttemptThatReachesItsBound(t *testing.T) {
	t.Parallel()
	clock := newTestClock()
	run := newFailingFetch(t, clock, 10*time.Minute, fatal("error: RPC failed; curl 92 HTTP/2 stream 7 was not closed cleanly: CANCEL (err 8)\nfatal: early EOF\n"))
	req := fetchRequest(t)
	req.Clock = clock

	err := Fetch(context.Background(), run, req)
	if want := "command timed out: " + strings.Join(slices.Concat(isolatedGit, []string{"-c", "gc.auto=0"}), " "); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Fetch = %v, want the last attempt's timeout", err)
	}
	if !errors.Is(err, ErrOutsideVolume) {
		t.Errorf("Fetch = %v, want an attempt that ran out of its time outside the volume (ErrOutsideVolume)", err)
	}
	if len(run.attempts) != 3 {
		t.Fatalf("Fetch fetched %d times, want 3", len(run.attempts))
	}
	if elapsed := fetchesUnderTheBound(t, run, clock); elapsed != FetchTimeout {
		t.Errorf("the fetch gave up %s in, want at its bound, %s", elapsed, FetchTimeout)
	}
}

func TestFetchMakesNoRetryThatWouldStartPastItsBound(t *testing.T) {
	t.Parallel()
	clock := newTestClock()
	run := newFailingFetch(t, clock, FetchTimeout-3*time.Second,
		fatal("error: RPC failed; HTTP 408 curl 22 The requested URL returned error: 408\nfatal: expected 'packfile'\n"))
	req := fetchRequest(t)
	req.Clock = clock

	err := Fetch(context.Background(), run, req)
	want := "fetch attempt 1 failed, and a retry in 5s would start past the fetch's 30m0s bound"
	if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "HTTP 408") {
		t.Fatalf("Fetch = %v, want the 408 and %q", err, want)
	}
	if len(run.attempts) != 1 || len(clock.waits) != 0 {
		t.Fatalf("Fetch fetched %d times and waited %v, want one fetch and no wait", len(run.attempts), clock.waits)
	}
}

func TestFetchStartsNoAttemptOnceAWaitEndsPastItsBound(t *testing.T) {
	t.Parallel()
	clock := newTestClock()
	clock.overshoot = 2 * time.Millisecond
	run := newFailingFetch(t, clock, FetchTimeout-5*time.Second-time.Millisecond,
		fatal("error: RPC failed; HTTP 408 curl 22 The requested URL returned error: 408\nfatal: expected 'packfile'\n"))
	req := fetchRequest(t)
	req.Clock = clock

	err := Fetch(context.Background(), run, req)
	want := "fetch attempt 1 failed, and its retry after the 5s wait would start past the fetch's 30m0s bound"
	if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "HTTP 408") {
		t.Fatalf("Fetch = %v, want the 408 and %q", err, want)
	}
	if len(run.attempts) != 1 {
		t.Fatalf("Fetch fetched %d times, want 1", len(run.attempts))
	}
}

func TestFetchFailsAPermanentFetchFailureAtOnce(t *testing.T) {
	t.Parallel()
	clock := newTestClock()
	run := newFailingFetch(t, clock, 0, fatal("remote: Repository not found.\nfatal: repository 'https://github.com/acme/widgets/' not found\n"))
	req := fetchRequest(t)
	req.Clock = clock
	var logged []string
	req.Log = func(line string) { logged = append(logged, line) }

	err := Fetch(context.Background(), run, req)
	if err == nil || !strings.Contains(err.Error(), "fatal: repository 'https://github.com/acme/widgets/' not found") {
		t.Fatalf("Fetch = %v, want git's not found", err)
	}
	if !errors.Is(err, ErrOutsideVolume) {
		t.Errorf("Fetch = %v, want a failure outside the volume (ErrOutsideVolume)", err)
	}
	if len(run.attempts) != 1 || len(clock.waits) != 0 || len(logged) != 0 {
		t.Fatalf("Fetch fetched %d times, waited %v and logged %q; want one fetch, no wait, nothing logged", len(run.attempts), clock.waits, logged)
	}
}

func TestFetchEndsWithItsContextDuringAWait(t *testing.T) {
	t.Parallel()
	clock := newTestClock()
	run := newFailingFetch(t, clock, 0, fatal("error: RPC failed; curl 92 HTTP/2 stream 7 was not closed cleanly: CANCEL (err 8)\n"))
	req := fetchRequest(t)
	ctx, cancel := context.WithCancel(context.Background())
	req.Clock = clock
	req.Log = func(string) { cancel() }

	err := Fetch(ctx, run, req)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Fetch = %v, want it ended with its context", err)
	}
	if len(run.attempts) != 1 {
		t.Fatalf("Fetch fetched %d times, want 1", len(run.attempts))
	}
}

func TestTransientRetriesStartNoAttemptPastTheirDeadlineOrLastRetry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		left      time.Duration
		overshoot time.Duration
		attempts  int
		waits     []time.Duration
		says      string
	}{
		{name: "a retry would start past the deadline", left: 3 * time.Second, attempts: 1,
			says: "review fetch attempt 1 failed, and a retry in 5s would start past its deadline, 2026-10-13T17:49:26Z"},
		{name: "the wait ends past the deadline", left: 5*time.Second + time.Millisecond, overshoot: 2 * time.Millisecond, attempts: 1, waits: fetchBackoff[:1],
			says: "review fetch attempt 1 failed, and its retry after the 5s wait would start past its deadline"},
		{name: "every retry spent", left: time.Hour, attempts: 5, waits: fetchBackoff,
			says: "review fetch attempt 5 failed, and a review fetch is retried at most 4 times"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := newTestClock()
			clock.overshoot = tc.overshoot
			attempts := 0
			retries := transientRetries{verb: "review fetch", clock: clock, log: func(string) {}, deadline: clock.Now().Add(tc.left)}
			err := retries.run(t.Context(), func() (Result, error) {
				attempts++
				return Result{ExitCode: gitFatalExit, Stderr: "fatal: early EOF\nfatal: unpack-objects failed\n"}, errors.New("command failed (exit 128)")
			})
			if err == nil || !strings.Contains(err.Error(), tc.says) || !strings.Contains(err.Error(), "command failed (exit 128)") {
				t.Fatalf("the retries = %v, want the last failure and %q", err, tc.says)
			}
			if attempts != tc.attempts || !slices.Equal(clock.waits, tc.waits) {
				t.Fatalf("the retries made %d attempts and waited %v, want %d attempts and waits %v", attempts, clock.waits, tc.attempts, tc.waits)
			}
		})
	}
}

func TestAFirstFillsRetryStartsWithoutWhatTheFailedAttemptLeft(t *testing.T) {
	t.Parallel()
	clock := newTestClock()
	run := &leavesPartial{recordingRunner: newLocalRunner(t)}
	req := fetchRequest(t)
	req.Clock = clock
	var logged []string
	req.Log = func(line string) { logged = append(logged, line) }

	if err := Fetch(context.Background(), run, req); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(run.left) != 2 {
		t.Fatalf("the failed attempt left %q, want a partial pack and a lock", run.left)
	}
	for _, path := range run.left {
		if !slices.ContainsFunc(logged, func(line string) bool {
			return strings.HasPrefix(line, "removed the ") && strings.Contains(line, path+", last written ")
		}) {
			t.Errorf("the removal of %s before the retry was not logged: %q", path, logged)
		}
	}
	cache := filepath.Join(req.Root, "acme", "widgets.git")
	for _, name := range []string{filepath.Join("objects", "pack", "tmp_pack_cut"), "packed-refs.lock"} {
		if _, err := os.Lstat(filepath.Join(cache, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the cache holds the failed attempt's %s (%v)", name, err)
		}
	}
	if !slices.Equal(clock.waits, fetchBackoff[:1]) {
		t.Errorf("Fetch waited %v, want one backoff", clock.waits)
	}
}

type leavesPartial struct {
	*recordingRunner
	left []string
}

func (r *leavesPartial) Run(ctx context.Context, command Command) (Result, error) {
	if r.left != nil || command.Argv[0] != "git" || !slices.Contains(command.Argv, "fetch") {
		return r.recordingRunner.Run(ctx, command)
	}
	r.left = []string{}
	gitDir := gitDirOf(command.Argv)
	for _, name := range []string{filepath.Join("objects", "pack", "tmp_pack_cut"), "packed-refs.lock"} {
		path := filepath.Join(gitDir, name)
		if err := os.WriteFile(path, []byte("cut\n"), 0o600); err != nil {
			return Result{}, err
		}
		r.left = append(r.left, path)
	}
	return fatal("error: RPC failed; HTTP 502 curl 22 The requested URL returned error: 502\nfatal: expected flush after ref listing\n"), nil
}

func TestFetchRefusesARequestWithNoLogOrClock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(*FetchRequest)
		want string
	}{
		{"no log", func(r *FetchRequest) { r.Log = nil }, "workspace fetch log is required"},
		{"no clock", func(r *FetchRequest) { r.Clock = nil }, "workspace fetch clock is required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			req := fetchRequest(t)
			tc.edit(&req)
			if err := Fetch(context.Background(), run, req); err == nil || err.Error() != tc.want {
				t.Fatalf("Fetch = %v, want %q", err, tc.want)
			}
			if calls := run.Calls(); len(calls) != 0 {
				t.Errorf("Fetch ran %+v before refusing", calls)
			}
			if entries, err := os.ReadDir(req.Root); err != nil || len(entries) != 0 {
				t.Errorf("Fetch left %v (%v) on the cache's volume before refusing", entries, err)
			}
			if entries, err := os.ReadDir(req.CredentialDir); err != nil || len(entries) != 0 {
				t.Errorf("Fetch left %v (%v) in its credential directory", entries, err)
			}
		})
	}
}

func gitHubRunner(t *testing.T, github *fixturegit.GitHubStandIn) Runner {
	t.Helper()
	return NewRunnerIn(procgroup.NoReaper, merge(merge(os.Environ(), testIdentity), github.Env), testTimeout, testTools(t))
}

var gitHubTransfers = []struct {
	name     string
	before   int
	transfer func(t *testing.T, ctx context.Context, run Runner, token func() (string, error), clock Clock, log func(string)) (string, error)
}{
	{name: "the repository cache's first fill", before: 1, transfer: func(t *testing.T, ctx context.Context, run Runner, token func() (string, error), clock Clock, log func(string)) (string, error) {
		req := fetchRequest(t)
		req.Token, req.Clock, req.Log = token, clock, log
		return filepath.Join(req.Root, "acme", "widgets.git"), Fetch(ctx, run, req)
	}},
	{name: "the issue pod's fill", before: 1, transfer: func(t *testing.T, ctx context.Context, run Runner, token func() (string, error), clock Clock, log func(string)) (string, error) {
		clone := filepath.Join(t.TempDir(), "widgets")
		runSetup(t, filepath.Dir(clone), "git", "init", "--quiet", clone)
		_, _, _, err := fetchIssuePod(ctx, run, clone, issuePodRemote(t, token, "", clock, log), true, 0)
		return filepath.Join(clone, ".git"), err
	}},
}

func issuePodRemote(t *testing.T, token func() (string, error), cacheURL string, clock Clock, log func(string)) remote {
	t.Helper()
	cacheToken := ""
	if cacheURL != "" {
		cacheToken = testCacheToken
	}
	source := ForIssuePod(token, t.TempDir(), cacheURL, cacheToken, clock, 0, procgroup.NoReaper, log)
	if err := source.check(ghrepo.MustParse("acme/widgets")); err != nil {
		t.Fatal(err)
	}
	opened, err := source.open(ghrepo.MustParse("acme/widgets"), "legion/WIDGETS-42", "main")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = opened.remove() })
	return opened
}

func fillIssueClone(t *testing.T, run Runner, clock Clock, source remote) (string, error) {
	t.Helper()
	clone := filepath.Join(t.TempDir(), "repos", "github.com", "acme", "widgets")
	return clone, ensureRepoClone(t.Context(), run, clock, clone, GitHubURL(ghrepo.MustParse("acme/widgets")), source)
}

func TestGitHubTransfersKeepThePodRoute(t *testing.T) {
	t.Parallel()
	for _, transfer := range []string{"repository fetch", "issue clone"} {
		t.Run(transfer, func(t *testing.T) {
			t.Parallel()
			for _, routed := range []bool{true, false} {
				name := "empty include"
				if routed {
					name = "routed"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					repo := localBareRemote(t)
					upstream := fixturegit.NewGitHubStandIn(t, repo, false, testInstallationToken)
					cache := fixturegit.NewHTTPOrigin(t, repo, "acme/widgets", testInstallationToken)
					routes, ca := filepath.Join(t.TempDir(), "routes"), filepath.Join(t.TempDir(), "ca.pem")
					upstreamCA, err := os.ReadFile(strings.TrimPrefix(upstream.Env[0], "GIT_SSL_CAINFO="))
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(ca, slices.Concat(upstreamCA, cache.CA), 0o600); err != nil {
						t.Fatal(err)
					}
					if routed {
						routes = writeGitRoute(t, cache)
					} else if err := os.WriteFile(routes, nil, 0o600); err != nil {
						t.Fatal(err)
					}
					env := merge(merge(os.Environ(), testIdentity), upstream.Env)
					env = merge(env, []string{"no_proxy=127.0.0.1", "GIT_SSL_CAINFO=" + ca, "GIT_CONFIG_COUNT=1",
						"GIT_CONFIG_KEY_0=include.path", "GIT_CONFIG_VALUE_0=" + routes})
					run := NewPodRunner(procgroup.NoReaper, env, testTimeout, testTools(t))
					token := staticToken(testInstallationToken)
					clock, log := newTestClock(), func(line string) { t.Log(line) }
					var gitDir string
					if transfer == "issue clone" {
						var clone string
						clone, err = fillIssueClone(t, run, clock, issuePodRemote(t, token, "", clock, log))
						gitDir = filepath.Join(clone, ".git")
					} else {
						req := fetchRequest(t)
						req.Token, req.Clock, req.Log = token, clock, log
						err = Fetch(t.Context(), run, req)
						gitDir = filepath.Join(req.Root, "acme", "widgets.git")
					}
					if err != nil {
						t.Errorf("transfer: %v", err)
					}
					if got := len(upstream.Presented()); (got == 0) != routed {
						t.Errorf("upstream received %d authenticated requests, routed=%t", got, routed)
					}
					if got := cache.Presented(); (len(got) != 0) != routed || slices.ContainsFunc(got, func(password string) bool { return password != testInstallationToken }) {
						t.Errorf("cache received %d credentials, not the expected provisioning credentials (routed=%t)", len(got), routed)
					}
					if err == nil {
						head := strings.TrimSpace(runSetup(t, repo, "git", "rev-parse", "main"))
						runSetup(t, gitDir, "git", "cat-file", "-e", head+"^{commit}")
					}
				})
			}
		})
	}
}

func writeGitRoute(t *testing.T, cache *fixturegit.HTTPOrigin) string {
	t.Helper()
	dir := t.TempDir()
	routes, ca, helper := filepath.Join(dir, "routes"), filepath.Join(dir, "ca.pem"), filepath.Join(dir, "credential")
	if err := os.WriteFile(ca, cache.CA, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := execfile.Write(helper, []byte(`#!/bin/sh
[ "$1" = get ] || exit 0
path=
while IFS= read -r line && [ -n "$line" ]; do
	case "$line" in path=*) path=${line#path=} ;; esac
done
printf 'protocol=https\nhost=github.com\npath=%s\n\n' "$path" | GIT_TERMINAL_PROMPT=0 git credential fill
`), 0o700); err != nil {
		t.Fatal(err)
	}
	config := "[url \"" + cache.Base + "/\"]\n\tinsteadOf = https://github.com/\n" +
		"[http \"" + cache.Base + "/\"]\n\tsslCAInfo = " + ca + "\n" +
		"[credential \"" + cache.Base + "\"]\n\tuseHttpPath = true\n\thelper = " + helper + "\n"
	if err := os.WriteFile(routes, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return routes
}

func TestFetchRetriesWhatARealGitPrintsForATransientFailure(t *testing.T) {
	t.Parallel()
	for _, how := range gitHubTransfers {
		for _, tc := range []struct {
			name     string
			http2    bool
			failures []fixturegit.PackFailure
			logged   [][]string
		}{
			{
				name: "a 408, then a transfer cut short", failures: []fixturegit.PackFailure{http.StatusRequestTimeout, fixturegit.CutShort},
				logged: [][]string{
					{"error: RPC failed; HTTP 408 curl 22 The requested URL returned error: 408", "expected 'packfile'"},
					{"error: RPC failed; curl 18 transfer closed with outstanding read data remaining"},
				},
			},
			{
				name: "an HTTP/2 stream reset mid-pack", http2: true, failures: []fixturegit.PackFailure{fixturegit.ResetStream},
				logged: [][]string{{"error: RPC failed; curl 92 HTTP/2 stream", "was not closed cleanly"}},
			},
			{
				name: "a pack answer that ended before its pack", failures: []fixturegit.PackFailure{fixturegit.EndBeforePack},
				logged: [][]string{{"fatal: protocol error: bad pack header"}},
			},
		} {
			t.Run(how.name+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				github := fixturegit.NewGitHubStandIn(t, localBareRemote(t), tc.http2, testInstallationToken, tc.failures...)
				clock := newTestClock()
				var logged []string
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				defer cancel()

				gitDir, err := how.transfer(t, ctx, gitHubRunner(t, github), staticToken(testInstallationToken), clock, func(line string) { logged = append(logged, line) })
				if err != nil {
					t.Fatalf("the transfer: %v", err)
				}
				if len(logged) != len(tc.logged) {
					t.Fatalf("the transfer logged %q, want %d retries", logged, len(tc.logged))
				}
				for i, says := range tc.logged {
					t.Logf("retry %d logged: %s", i+1, logged[i])
					for _, text := range says {
						if !strings.Contains(logged[i], text) {
							t.Fatalf("retry %d logged %q, want it to name %q", i+1, logged[i], text)
						}
					}
				}
				if want := fetchBackoff[:len(tc.logged)]; !slices.Equal(clock.waits, want) {
					t.Fatalf("the transfer waited %v, want %v", clock.waits, want)
				}
				if attempts, want := github.AttemptCount(), how.before+len(tc.logged)+1; attempts != want {
					t.Fatalf("git made %d attempts, want %d", attempts, want)
				}
				github.TokensPresented(t, testInstallationToken)
				if main, want := strings.TrimSpace(runSetup(t, gitDir, "git", "--git-dir="+gitDir, "rev-parse", "refs/heads/main")), strings.TrimSpace(runSetup(t, gitDir, "git", "--git-dir="+github.Remote, "rev-parse", "main")); main != want {
					t.Errorf("the filled repository's main is %s, not the remote's %s", main, want)
				}
			})
		}
	}
}

func TestFetchFailsWhatARealGitPrintsForAPermanentFailureAtOnce(t *testing.T) {
	t.Parallel()
	for _, how := range gitHubTransfers {
		for _, tc := range []struct {
			name, accepts string
			failures      []fixturegit.PackFailure
			says          string
			refs          bool
		}{
			{name: "a 403 on the pack request", failures: []fixturegit.PackFailure{http.StatusForbidden, http.StatusForbidden}, says: "error: RPC failed; HTTP 403 curl 22"},
			{name: "the token refused", accepts: "ghs_another", says: "fatal: Authentication failed for 'https://github.com/acme/widgets/'", refs: true},
		} {
			t.Run(how.name+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				github := fixturegit.NewGitHubStandIn(t, localBareRemote(t), false, cmp.Or(tc.accepts, testInstallationToken), tc.failures...)
				clock := newTestClock()
				var logged []string
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				defer cancel()

				_, err := how.transfer(t, ctx, gitHubRunner(t, github), staticToken(testInstallationToken), clock, func(line string) { logged = append(logged, line) })
				if err == nil || !strings.Contains(err.Error(), tc.says) {
					t.Fatalf("the transfer = %v, want git's %q", err, tc.says)
				}
				t.Logf("the transfer failed: %v", err)
				if !errors.Is(err, ErrOutsideVolume) {
					t.Errorf("the transfer = %v, want a failure outside the volume (ErrOutsideVolume)", err)
				}
				want := how.before + 1
				if tc.refs {
					want = 1
				}
				if attempts := github.AttemptCount(); attempts != want || len(clock.waits) != 0 || len(logged) != 0 {
					t.Fatalf("git made %d attempts, the transfer waited %v and logged %q; want %d attempts, no wait, nothing logged", attempts, clock.waits, logged, want)
				}
				github.TokensPresented(t, testInstallationToken)
			})
		}
	}
}

func issueRefspecsWritten(bookmark string, keptLeftOut bool) []string {
	refspecs := []string{"+refs/heads/main:refs/remotes/origin/main", "+refs/heads/" + bookmark + "*:refs/remotes/origin/" + bookmark + "*"}
	for _, digit := range "0123456789" {
		refspecs = append(refspecs, "^refs/heads/"+bookmark+string(digit)+"*")
	}
	if keptLeftOut {
		refspecs = append(refspecs, "^refs/heads/"+bookmark+"-kept-*")
	}
	return refspecs
}

func originFetchConfig(t *testing.T, clone string) []string {
	t.Helper()
	return OutputLines(runSetup(t, clone, "git", "config", "--get-all", "remote.origin.fetch"))
}

func holdsCommit(clone, commit string) bool {
	probe := exec.Command("git", "cat-file", "-e", commit+"^{commit}")
	probe.Dir = clone
	probe.Env = append(setupEnvironment(), "GIT_NO_LAZY_FETCH=1")
	return probe.Run() == nil
}

func TestAnIssuePodFetchesItsBranchesAndNoKeptCopyOfThem(t *testing.T) {
	t.Parallel()
	const kept = "legion/WIDGETS-42-kept-20261229"
	for _, tc := range []struct {
		name  string
		fresh bool
	}{
		{name: "a first fill", fresh: true},
		{name: "a clone that holds no kept branch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github := fixturegit.NewGitHubStandIn(t, localBareRemote(t), false, testInstallationToken)
			for _, branch := range []string{"legion/WIDGETS-42", "legion/WIDGETS-42.d", "legion/WIDGETS-42-rescue-1", "legion/WIDGETS-420"} {
				pushRemoteBranch(t, github.Remote, branch, strings.ReplaceAll(branch, "/", "-")+".txt")
			}
			tip := pushRemoteBranch(t, github.Remote, kept, "kept.txt")
			clone := filepath.Join(t.TempDir(), "widgets")
			runSetup(t, filepath.Dir(clone), "git", "init", "--quiet", clone)
			gitDir := filepath.Join(clone, ".git")
			if !tc.fresh {
				runSetup(t, clone, "git", "--git-dir="+gitDir, "fetch", "--quiet", github.Remote, "+refs/heads/main:refs/remotes/origin/main")
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()

			if _, _, _, err := fetchIssuePod(ctx, gitHubRunner(t, github), clone, issuePodRemote(t, staticToken(testInstallationToken), "", newTestClock(), func(string) {}), tc.fresh, 0); err != nil {
				t.Fatalf("the issue pod's fetch: %v", err)
			}
			want := []string{
				"refs/remotes/origin/HEAD", "refs/remotes/origin/legion/WIDGETS-42", "refs/remotes/origin/legion/WIDGETS-42-rescue-1",
				"refs/remotes/origin/legion/WIDGETS-42.d", "refs/remotes/origin/main",
			}
			if got := OutputLines(runSetup(t, clone, "git", "--git-dir="+gitDir, "for-each-ref", "--format=%(refname)", "refs/remotes/origin/")); !slices.Equal(got, want) {
				t.Errorf("after the issue pod's fetch the clone holds %q, want the issue's branches and no kept copy: %q", got, want)
			}
			if holdsCommit(clone, tip) {
				t.Errorf("the issue pod's fetch brought %s, the kept branch's tip on GitHub", tip)
			}
			if got, want := originFetchConfig(t, clone), issueRefspecsWritten("legion/WIDGETS-42", true); !slices.Equal(got, want) {
				t.Errorf("the clone's remote.origin.fetch is %q, want %q, which leaves the kept branches out", got, want)
			}
		})
	}
}

func TestAnIssuePodCloneThatHoldsAKeptBranchFollowsGitHubForIt(t *testing.T) {
	t.Parallel()
	const kept = "legion/WIDGETS-42-kept-20261229"
	github := fixturegit.NewGitHubStandIn(t, localBareRemote(t), false, testInstallationToken)
	pushRemoteBranch(t, github.Remote, "legion/WIDGETS-42", "issue.txt")
	pushRemoteBranch(t, github.Remote, kept, "kept.txt")
	clone := filepath.Join(t.TempDir(), "widgets")
	runSetup(t, filepath.Dir(clone), "git", "init", "--quiet", clone)
	gitDir := filepath.Join(clone, ".git")
	runSetup(t, clone, "git", "--git-dir="+gitDir, "fetch", "--quiet", github.Remote, "+refs/heads/main:refs/remotes/origin/main", "+refs/heads/"+kept+":refs/remotes/origin/"+kept)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	provision := func() {
		t.Helper()
		if _, _, _, err := fetchIssuePod(ctx, gitHubRunner(t, github), clone, issuePodRemote(t, staticToken(testInstallationToken), "", newTestClock(), func(string) {}), false, 0); err != nil {
			t.Fatalf("the issue pod's fetch: %v", err)
		}
	}
	held := func() string {
		return strings.TrimSpace(runSetup(t, clone, "git", "for-each-ref", "--format=%(objectname)", "refs/remotes/origin/"+kept))
	}

	moved := pushRemoteBranch(t, github.Remote, kept, "kept-next.txt")
	provision()
	if at := held(); at != moved {
		t.Errorf("after GitHub moved %s the clone's ref of it is at %q, want %s, as before kept branches were left out", kept, at, moved)
	}
	if got, want := originFetchConfig(t, clone), issueRefspecsWritten("legion/WIDGETS-42", false); !slices.Equal(got, want) {
		t.Errorf("the remote.origin.fetch of a clone that holds a kept branch is %q, want %q, the list from before kept branches were left out", got, want)
	}

	runSetup(t, clone, "git", "--git-dir="+github.Remote, "update-ref", "-d", "refs/heads/"+kept)
	provision()
	if at := held(); at != "" {
		t.Errorf("after GitHub deleted %s the clone still holds it at %s, want it pruned, as before kept branches were left out", kept, at)
	}
	if got, want := originFetchConfig(t, clone), issueRefspecsWritten("legion/WIDGETS-42", false); !slices.Equal(got, want) {
		t.Errorf("the remote.origin.fetch of a clone that held a kept branch when the fetch began is %q, want %q", got, want)
	}

	provision()
	if got, want := originFetchConfig(t, clone), issueRefspecsWritten("legion/WIDGETS-42", true); !slices.Equal(got, want) {
		t.Errorf("the remote.origin.fetch of a clone that holds no kept branch any more is %q, want %q, which leaves the kept branches out", got, want)
	}
}

func TestAnIssuePodFetchesADefaultBranchNamedLikeAKeptCopy(t *testing.T) {
	t.Parallel()
	const named, other = "legion/WIDGETS-42-kept-default", "legion/WIDGETS-42-kept-other"
	for _, tc := range []struct {
		name, head, recorded string
	}{
		{name: "GitHub's default", head: named, recorded: "main"},
		{name: "the recorded default", head: "main", recorded: named},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github := fixturegit.NewGitHubStandIn(t, localBareRemote(t), false, testInstallationToken)
			pushRemoteBranch(t, github.Remote, "legion/WIDGETS-42", "issue.txt")
			tip := pushRemoteBranch(t, github.Remote, named, "default.txt")
			pushRemoteBranch(t, github.Remote, other, "other.txt")
			clone := filepath.Join(t.TempDir(), "widgets")
			runSetup(t, filepath.Dir(clone), "git", "init", "--quiet", clone)
			runSetup(t, clone, "git", "--git-dir="+github.Remote, "symbolic-ref", "HEAD", "refs/heads/"+tc.head)
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			provision := func(fresh bool) {
				t.Helper()
				source := ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, procgroup.NoReaper, func(string) {})
				if err := source.check(ghrepo.MustParse("acme/widgets")); err != nil {
					t.Fatal(err)
				}
				opened, err := source.open(ghrepo.MustParse("acme/widgets"), "legion/WIDGETS-42", tc.recorded)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = opened.remove() })
				if _, _, _, err := fetchIssuePod(ctx, gitHubRunner(t, github), clone, opened, fresh, 0); err != nil {
					t.Fatalf("a provision of a clone whose default branch is %s: %v", named, err)
				}
			}
			held := func(branch string) string {
				return strings.TrimSpace(runSetup(t, clone, "git", "for-each-ref", "--format=%(objectname)", "refs/remotes/origin/"+branch))
			}

			provision(true)
			if at := held(named); at != tip {
				t.Errorf("the clone's ref of its default branch %s is at %q, want %s", named, at, tip)
			}
			want := issueRefspecsWritten("legion/WIDGETS-42", false)
			want[0] = "+refs/heads/" + tc.head + ":refs/remotes/origin/" + tc.head
			if got := originFetchConfig(t, clone); !slices.Equal(got, want) {
				t.Errorf("the clone's remote.origin.fetch is %q, want %q, the list from before kept branches were left out, which fetches the default branch", got, want)
			}
			if held(other) == "" {
				t.Fatalf("control: the first fill did not fetch %s, so the next provision cannot show that it prunes it", other)
			}

			runSetup(t, clone, "git", "--git-dir="+github.Remote, "symbolic-ref", "HEAD", "refs/heads/main")
			runSetup(t, clone, "git", "--git-dir="+github.Remote, "update-ref", "-d", "refs/heads/"+other)
			provision(false)
			if at := held(other); at != "" {
				t.Errorf("after GitHub deleted %s, which the clone fetched with its default branch, the clone still holds it at %s, want it pruned", other, at)
			}
		})
	}
}

func TestFetchReadsTheProvisioningTokenAsItsFileStandsBeforeEveryTransfer(t *testing.T) {
	t.Parallel()
	t.Run("rewritten during the fill's wait on the repository cache", func(t *testing.T) {
		t.Parallel()
		github := fixturegit.NewGitHubStandIn(t, localBareRemote(t), false, "ghs_stale")
		github.Accept("ghs_fresh")
		served := &fakeCache{body: cacheTar(t, cacheOf(t, github.Remote)), notReady: 2}
		pushRemoteBranch(t, github.Remote, "legion/WIDGETS-42", "newer.txt")
		file := tokenFile(t, "ghs_stale")
		clock := &rewritingClock{testClock: newTestClock(), file: file, token: "ghs_fresh"}
		source := issuePodRemote(t, tokenFrom(file), served.serve(t), clock, func(string) {})

		if _, err := fillIssueClone(t, gitHubRunner(t, github), clock, source); err != nil {
			t.Fatalf("the fill: %v", err)
		}
		if served.healthAsked != 3 || served.tarAsked != 1 {
			t.Fatalf("the fill asked /healthz %d and /tar %d times, want the cache streamed once after the wait", served.healthAsked, served.tarAsked)
		}
		presented := github.Presented()
		fresh := slices.Index(presented, "ghs_fresh")
		if fresh <= 0 || slices.Contains(presented[fresh:], "ghs_stale") {
			t.Fatalf("git presented %q, want the stale token on the read of the object format before the wait, then the rewritten one alone", presented)
		}
	})
	t.Run("rewritten during a retry's backoff", func(t *testing.T) {
		t.Parallel()
		github := fixturegit.NewGitHubStandIn(t, localBareRemote(t), false, "ghs_stale", http.StatusRequestTimeout)
		github.Accept("ghs_fresh")
		req := fetchRequest(t)
		file := tokenFile(t, "ghs_stale")
		req.Token = tokenFrom(file)
		req.Clock = &rewritingClock{testClock: newTestClock(), file: file, token: "ghs_fresh"}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		if err := Fetch(ctx, gitHubRunner(t, github), req); err != nil {
			t.Fatalf("Fetch: %v", err)
		}
		presented := github.Presented()
		fresh := slices.Index(presented, "ghs_fresh")
		if github.AttemptCount() != 3 || fresh <= 0 || slices.Contains(presented[:fresh], "ghs_fresh") || slices.Contains(presented[fresh:], "ghs_stale") {
			t.Fatalf("git presented %q over %d transfers, want the stale token on the read of GitHub's HEAD and the first attempt, then the rewritten one alone", presented, github.AttemptCount())
		}
	})
	t.Run("unreadable when the fetch starts", func(t *testing.T) {
		run := newFailingFetch(t, newTestClock(), 0, Result{})
		req := fetchRequest(t)
		req.Token = tokenFrom(filepath.Join(t.TempDir(), "LEGION_PROVISION_TOKEN"))
		err := Fetch(context.Background(), run, req)
		if err == nil || !strings.Contains(err.Error(), "no such file or directory") || !errors.Is(err, ErrOutsideVolume) {
			t.Fatalf("Fetch = %v, want the failed read, outside the volume", err)
		}
		if len(run.attempts) != 0 {
			t.Fatalf("Fetch ran %d transfers, want none", len(run.attempts))
		}
	})
	t.Run("removed during a retry's backoff", func(t *testing.T) {
		t.Parallel()
		clock := newTestClock()
		run := newFailingFetch(t, clock, 0, fatal("error: RPC failed; HTTP 408 curl 22 The requested URL returned error: 408\nfatal: expected 'packfile'\n"))
		req := fetchRequest(t)
		file := tokenFile(t, "ghs_stale")
		req.Token = tokenFrom(file)
		req.Clock = &removingClock{testClock: clock, file: file}

		err := Fetch(context.Background(), run, req)
		if err == nil || !strings.Contains(err.Error(), "fetch attempt 2: read the provisioning token: ") || !errors.Is(err, ErrOutsideVolume) {
			t.Fatalf("Fetch = %v, want the retry's failed read, outside the volume", err)
		}
		if len(run.attempts) != 1 {
			t.Fatalf("Fetch ran %d transfers, want the first alone", len(run.attempts))
		}
	})
}

func tokenFile(t *testing.T, token string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "LEGION_PROVISION_TOKEN")
	if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func tokenFrom(file string) func() (string, error) {
	return func() (string, error) {
		contents, err := os.ReadFile(file)
		return strings.TrimSpace(string(contents)), err
	}
}

type rewritingClock struct {
	*testClock
	file, token string
	rewritten   bool
}

func (c *rewritingClock) Sleep(ctx context.Context, d time.Duration) error {
	if !c.rewritten {
		c.rewritten = true
		if err := os.WriteFile(c.file, []byte(c.token), 0o600); err != nil {
			return err
		}
	}
	return c.testClock.Sleep(ctx, d)
}

type removingClock struct {
	*testClock
	file    string
	removed bool
}

func (c *removingClock) Sleep(ctx context.Context, d time.Duration) error {
	if !c.removed {
		c.removed = true
		if err := os.Remove(c.file); err != nil {
			return err
		}
	}
	return c.testClock.Sleep(ctx, d)
}

func TestAnIssuePodsFormatReadIsRetriedAsATransferFromGitHub(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format+", failed once", func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			run := &failsListings{recordingRunner: origin.runner(), failures: 1}
			file := tokenFile(t, "ghs_stale")
			clock := &rewritingClock{testClock: newTestClock(), file: file, token: "ghs_fresh"}
			var logged []string

			clone, err := fillIssueClone(t, run, clock, issuePodRemote(t, tokenFrom(file), "", clock, func(line string) { logged = append(logged, line) }))
			if err != nil {
				t.Fatalf("the fill after a listing GitHub failed once: %v", err)
			}
			if !slices.Equal(clock.waits, fetchBackoff[:1]) {
				t.Errorf("the fill waited %v, want the first backoff alone", clock.waits)
			}
			retried := "ls-remote attempt 1 failed; retrying in " + fetchBackoff[0].String() + ": "
			if !slices.ContainsFunc(logged, func(line string) bool { return strings.HasPrefix(line, retried) }) {
				t.Errorf("the fill logged %q, want a line beginning %q", logged, retried)
			}
			if len(run.presented) < 2 || run.presented[0] != "ghs_stale" || slices.Contains(run.presented[1:], "ghs_stale") {
				t.Errorf("the listings held %q, want the stale token on the failed one, then the rewritten one alone", run.presented)
			}
			origin.requireCloneOf(clone)
		})
	}
	t.Run("failed every time", func(t *testing.T) {
		t.Parallel()
		run := &failsListings{recordingRunner: newLocalRunner(t), failures: len(fetchBackoff) + 1}
		clock := newTestClock()

		clone, err := fillIssueClone(t, run, clock, issuePodRemote(t, staticToken(testInstallationToken), "", clock, func(string) {}))
		limit := "ls-remote attempt " + strconv.Itoa(len(fetchBackoff)+1) + " failed, and the fetch retries a ls-remote at most " + strconv.Itoa(len(fetchBackoff)) + " times"
		if err == nil || !strings.Contains(err.Error(), "error: 502") || !strings.Contains(err.Error(), limit) || !errors.Is(err, ErrOutsideVolume) {
			t.Fatalf("the fill = %v, want GitHub's 502 after the last retry (%q), outside the volume (ErrOutsideVolume)", err, limit)
		}
		if !slices.Equal(clock.waits, fetchBackoff) || len(run.presented) != len(fetchBackoff)+1 {
			t.Errorf("the fill waited %v over %d listings, want each backoff once, a listing after each", clock.waits, len(run.presented))
		}
		if entries, err := os.ReadDir(filepath.Dir(clone)); err != nil || len(entries) != 0 {
			t.Errorf("the failed fill left %v (%v) where the clone goes, want nothing", entries, err)
		}
	})
	t.Run("the read and the delta share one bound", func(t *testing.T) {
		t.Parallel()
		clock := newTestClock()
		run := &failsListings{recordingRunner: newLocalRunner(t), after: 1, took: time.Minute - 2*time.Second, clock: clock, failures: 1}
		source := issuePodRemote(t, staticToken(testInstallationToken), "", clock, func(string) {})
		source.issue.bound = time.Minute

		_, err := fillIssueClone(t, run, clock, source)
		past := "ls-remote attempt 1 failed, and a retry in " + fetchBackoff[0].String() + " would start past the fetch's 1m0s bound"
		if err == nil || !strings.Contains(err.Error(), past) {
			t.Fatalf("the fill = %v, want the delta's failed listing not run again (%q)", err, past)
		}
		if len(run.presented) != 2 {
			t.Errorf("the fill made %d listings, want the read's and the delta's failed one", len(run.presented))
		}
	})
}

type failsListings struct {
	*recordingRunner
	after     int
	took      time.Duration
	clock     *testClock
	failures  int
	presented []string
}

func (r *failsListings) Run(ctx context.Context, command Command) (Result, error) {
	if command.Argv[0] != "git" || !slices.Contains(command.Argv, "ls-remote") {
		return r.recordingRunner.Run(ctx, command)
	}
	token, err := os.ReadFile(commandEnv(command, provisioningTokenFileEnv))
	if err != nil {
		return Result{}, err
	}
	r.presented = append(r.presented, string(token))
	if n := len(r.presented); n <= r.after {
		r.clock.advance(r.took)
		return r.recordingRunner.Run(ctx, command)
	} else if n > r.after+r.failures {
		return r.recordingRunner.Run(ctx, command)
	}
	return fatal("fatal: unable to access 'https://github.com/acme/widgets/': The requested URL returned error: 502\n"), nil
}

type listsForAClone struct {
	clock      *testClock
	head, refs string
	ran        []Command
}

func (r *listsForAClone) Timeout() time.Duration { return time.Minute }

func (r *listsForAClone) Run(_ context.Context, command Command) (Result, error) {
	r.ran = append(r.ran, command)
	last := command.Argv[len(command.Argv)-1]
	if isClone(command.Argv) {
		return Result{}, os.MkdirAll(filepath.Join(last, ".jj"), 0o700)
	}
	r.clock.advance(20 * time.Second)
	if last == "HEAD" {
		return Result{Stdout: r.head}, nil
	}
	return Result{Stdout: r.refs}, nil
}

func TestATmuxCloneListsEveryRefOnlyWhereHeadNamesNoFormat(t *testing.T) {
	t.Parallel()
	const url = "https://github.com/acme/widgets"
	sha1, sha256 := strings.Repeat("a1", 20), strings.Repeat("b2", 32)
	for _, tc := range []struct {
		name, head, refs string
		lists, clones    []string
		refused          string
	}{
		{name: "HEAD at a commit", head: "ref: refs/heads/main\tHEAD\n" + sha256 + "\tHEAD\n",
			lists: []string{url + " HEAD"}, clones: []string{"--object-hash sha256 " + url}},
		{name: "no HEAD, and a SHA-256 branch", refs: sha256 + "\trefs/heads/trunk\n",
			lists: []string{url + " HEAD", url}, clones: []string{"--object-hash sha256 " + url}},
		{name: "no HEAD, and a SHA-1 branch", refs: sha1 + "\trefs/heads/trunk\n",
			lists: []string{url + " HEAD", url}, clones: []string{url}},
		{name: "no ref", lists: []string{url + " HEAD", url}, clones: []string{url}},
		{name: "no HEAD, and a branch at no commit id", refs: sha256[:63] + "\trefs/heads/trunk\n",
			lists: []string{url + " HEAD", url}, refused: "read the clone origin's object format: git ls-remote listed refs/heads/trunk at " + strconv.Quote(sha256[:63])},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := newTestClock()
			source, err := newProvisioningCredential(t.TempDir(), testInstallationToken)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = source.remove() }()
			run := &listsForAClone{clock: clock, head: tc.head, refs: tc.refs}

			err = ensureRepoClone(t.Context(), run, clock, filepath.Join(t.TempDir(), "widgets"), url, source)
			if tc.refused == "" && err != nil || tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)) {
				t.Errorf("ensureRepoClone = %v, want the refusal %q", err, tc.refused)
			}
			var lists, clones []string
			for i, command := range run.ran {
				spent := time.Duration(i) * 20 * time.Second
				if isClone(command.Argv) {
					clones = append(clones, strings.Join(command.Argv[3:len(command.Argv)-1], " "))
					assertCredentialedEnvironmentBounded(t, command, CloneTimeout-spent)
					continue
				}
				lists = append(lists, strings.Join(command.Argv[4:], " "))
				assertCredentialedEnvironmentBounded(t, command, time.Minute-spent)
				if first := run.ran[0]; command.Dir != first.Dir || command.Argv[1] != first.Argv[1] {
					t.Errorf("a listing ran %q in %s, want the first one's repository %s in %s", command.Argv, command.Dir, first.Argv[1], first.Dir)
				}
			}
			if !slices.Equal(lists, tc.lists) {
				t.Errorf("the format read listed %q, want %q", lists, tc.lists)
			}
			if !slices.Equal(clones, tc.clones) {
				t.Errorf("jj git clone took %q, want %q", clones, tc.clones)
			}
		})
	}
}

func TestFetchFillsTheCacheBareReadingNoConfigurationButItsOwn(t *testing.T) {
	run := newLocalRunner(t)
	pushRemoteBranch(t, run.remote, "release/v7.1", "other.txt")
	template := t.TempDir()
	if err := os.WriteFile(filepath.Join(template, "planted"), []byte("from a configuration Fetch must not read\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(config, []byte("[init]\n\ttemplateDir = "+template+"\n[url \"file:///nowhere\"]\n\tinsteadOf = https://github.com/acme/widgets\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	t.Setenv("GIT_CONFIG_SYSTEM", config)
	t.Setenv("GIT_CONFIG_PARAMETERS", "'init.templatedir'="+shellprefix.Literal(template))
	req := fetchRequest(t)
	req.Clock = newTestClock()

	if err := Fetch(context.Background(), run, req); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	cache := filepath.Join(req.Root, "acme", "widgets.git")
	if _, err := os.Stat(filepath.Join(cache, "planted")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Fetch's git read a configuration other than its own: the template planted a file (%v)", err)
	}
	if bare := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "rev-parse", "--is-bare-repository")); bare != "true" {
		t.Errorf("the cache is bare: %s", bare)
	}
	if main := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "rev-parse", "refs/heads/main")); main != strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+run.remote, "rev-parse", "main")) {
		t.Errorf("the cache's main is %s, not the remote's", main)
	}
	if refs := runSetup(t, cache, "git", "--git-dir="+cache, "for-each-ref", "--format=%(refname)"); refs != "refs/heads/main\n" {
		t.Errorf("the cache holds %q, want the default branch alone", refs)
	}
	if head := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "symbolic-ref", "HEAD")); head != "refs/heads/main" {
		t.Errorf("the cache's HEAD names %s, want refs/heads/main", head)
	}
	initialized := findCall(t, run.Calls(), "git", "init")
	staging := initialized.Argv[len(initialized.Argv)-1]
	if want := slices.Concat(isolatedGit, []string{"init", "--bare", "--quiet", "--object-format=sha1"}); !slices.Equal(initialized.Argv[:len(initialized.Argv)-1], want) || !strings.HasPrefix(staging, cache+cloneSuffix) {
		t.Errorf("Fetch ran %q, want %q into a temporary sibling of %s, in the remote's object format", initialized.Argv, want, cache)
	}
	fetch := findCall(t, run.Calls(), "git", "--git-dir="+staging, "fetch")
	if want := slices.Concat(isolatedGit, []string{"-c", "gc.auto=0", "-c", "maintenance.auto=false", "--git-dir=" + staging, "fetch", "--no-tags", "--prune", "--quiet", "https://github.com/acme/widgets", "+refs/heads/main:refs/heads/main"}); !slices.Equal(fetch.Argv, want) {
		t.Errorf("Fetch ran %q, want %q", fetch.Argv, want)
	}
	assertCredentialedEnvironmentBounded(t, fetch, FetchTimeout)
	if entries, err := os.ReadDir(req.CredentialDir); err != nil || len(entries) != 0 {
		t.Errorf("the one-shot credential outlived Fetch: %v (%v)", entries, err)
	}
}

func TestFetchBringsNoTagObjectIntoTheCache(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	runSetup(t, t.TempDir(), "git", "--git-dir="+run.remote, "tag", "-a", "v1.0", "-m", "a release", "main")
	req := fetchRequest(t)
	cache := filepath.Join(req.Root, "acme", "widgets.git")
	types := func() []string {
		return strings.Fields(runSetup(t, cache, "git", "--git-dir="+cache, "cat-file", "--batch-all-objects", "--batch-check=%(objecttype)"))
	}
	if err := Fetch(context.Background(), run, req); err != nil {
		t.Fatalf("the first Fetch: %v", err)
	}
	if objects := types(); !slices.Contains(objects, "commit") || slices.Contains(objects, "tag") {
		t.Errorf("after the first fill the cache holds objects of the types %q, want the default branch's history and no tag", objects)
	}
	pushRemoteBranch(t, run.remote, "main", "release-two.txt")
	runSetup(t, t.TempDir(), "git", "--git-dir="+run.remote, "tag", "-a", "v2.0", "-m", "another release", "main")
	if err := Fetch(context.Background(), run, req); err != nil {
		t.Fatalf("the refresh: %v", err)
	}
	if objects := types(); slices.Contains(objects, "tag") {
		t.Errorf("after a refresh the cache holds objects of the types %q, want no tag", objects)
	}
}

func TestFetchIntoACacheThatHoldsTheRepositoryFetchesItsDefaultBranch(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := fetchRequest(t)
	req.Clock = newTestClock()
	if err := Fetch(context.Background(), run, req); err != nil {
		t.Fatalf("the first Fetch: %v", err)
	}
	cache := filepath.Join(req.Root, "acme", "widgets.git")
	advanceRemote(t, run.remote)
	pushRemoteBranch(t, run.remote, "release/v7.1", "gained.txt")
	before := len(run.Calls())

	if err := Fetch(context.Background(), run, req); err != nil {
		t.Fatalf("the second Fetch: %v", err)
	}
	calls := run.Calls()[before:]
	for _, call := range calls {
		if commandWith(call.Argv, "git", "init") {
			t.Fatalf("the second Fetch filled the cache afresh: %q", call.Argv)
		}
	}
	fetch := findCall(t, calls, "git", "--git-dir="+cache, "fetch")
	if want := slices.Concat(isolatedGit, []string{"-c", "gc.auto=0", "-c", "maintenance.auto=false", "--git-dir=" + cache, "fetch", "--no-tags", "--prune", "--quiet", "https://github.com/acme/widgets", "+refs/heads/main:refs/heads/main"}); !slices.Equal(fetch.Argv, want) {
		t.Fatalf("Fetch ran %q, want %q", fetch.Argv, want)
	}
	assertCredentialedEnvironmentBounded(t, fetch, FetchTimeout)
	if got, want := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "rev-parse", "refs/heads/main")), strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+run.remote, "rev-parse", "main")); got != want {
		t.Errorf("the cache's main is %s, want the remote's %s", got, want)
	}
	if refs := runSetup(t, cache, "git", "--git-dir="+cache, "for-each-ref", "--format=%(refname)"); refs != "refs/heads/main\n" {
		t.Errorf("the cache holds %q, want the default branch alone", refs)
	}
	if entries, err := os.ReadDir(req.CredentialDir); err != nil || len(entries) != 0 {
		t.Errorf("the one-shot credential outlived Fetch: %v (%v)", entries, err)
	}
}

func TestFetchPointsTheCachesHeadAtGitHubsDefaultBranch(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := fetchRequest(t)
	var logged []string
	req.Log = func(line string) { logged = append(logged, line) }
	if err := Fetch(context.Background(), run, req); err != nil {
		t.Fatalf("the first Fetch: %v", err)
	}
	if err := Fetch(context.Background(), run, req); err != nil {
		t.Fatalf("the second Fetch: %v", err)
	}
	if slices.ContainsFunc(logged, func(line string) bool { return strings.Contains(line, "default branch") }) {
		t.Errorf("a fetch with nothing renamed logged a move: %q", logged)
	}
	runSetup(t, t.TempDir(), "git", "--git-dir="+run.remote, "branch", "-m", "main", "trunk")
	before := len(run.Calls())

	if err := Fetch(context.Background(), run, req); err != nil {
		t.Fatalf("the Fetch after the rename: %v", err)
	}
	cache := filepath.Join(req.Root, "acme", "widgets.git")
	if head := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "symbolic-ref", "HEAD")); head != "refs/heads/trunk" {
		t.Errorf("the cache's HEAD names %s, want the renamed refs/heads/trunk", head)
	}
	if got, want := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "rev-parse", "refs/heads/trunk")), strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+run.remote, "rev-parse", "trunk")); got != want {
		t.Errorf("the cache's trunk is %s, want the remote's %s", got, want)
	}
	var read Command
	for _, call := range run.Calls()[before:] {
		if commandWith(call.Argv, "git", "--git-dir="+cache, "ls-remote") {
			read = call
		}
	}
	if want := slices.Concat(isolatedGit, []string{"--git-dir=" + cache, "ls-remote", "--symref", "https://github.com/acme/widgets", "HEAD"}); !slices.Equal(read.Argv, want) {
		t.Errorf("Fetch read GitHub's HEAD with %q, want %q", read.Argv, want)
	}
	assertCredentialedEnvironmentBounded(t, read, read.Timeout)
	if read.Timeout > FetchTimeout || read.Timeout < FetchTimeout-time.Minute {
		t.Errorf("the read of GitHub's HEAD was given %s, want what remained of one %s FetchTimeout", read.Timeout, FetchTimeout)
	}
	if want := "the default branch of acme/widgets is now trunk (HEAD named refs/heads/main)"; !slices.Contains(logged, want) {
		t.Errorf("the move was not logged as %q: %q", want, logged)
	}
}

func TestFetchLeavesHeadUntilAFetchBringsGitHubsDefaultBranch(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := fetchRequest(t)
	var logged []string
	req.Log = func(line string) { logged = append(logged, line) }
	if err := Fetch(context.Background(), run, req); err != nil {
		t.Fatalf("the first Fetch: %v", err)
	}
	cache := filepath.Join(req.Root, "acme", "widgets.git")
	head := func() string {
		return strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "symbolic-ref", "HEAD"))
	}
	reads := 0
	run.beforeLsRemote = func() {
		if reads++; reads == 2 {
			run.beforeLsRemote = nil
			runSetup(t, t.TempDir(), "git", "--git-dir="+run.remote, "branch", "-m", "main", "trunk")
		}
	}

	if err := Fetch(context.Background(), run, req); err != nil {
		t.Fatalf("the Fetch GitHub renamed its branch under: %v", err)
	}
	if got := head(); got != "refs/heads/main" {
		t.Errorf("after a fetch that did not bring trunk, the cache's HEAD names %s, want refs/heads/main still", got)
	}
	if want := "GitHub's default branch of acme/widgets is now trunk, which this fetch did not bring: HEAD stays at refs/heads/main until a fetch brings it"; !slices.Contains(logged, want) {
		t.Errorf("the fetch did not say %q: %q", want, logged)
	}

	if err := Fetch(context.Background(), run, req); err != nil {
		t.Fatalf("the next Fetch: %v", err)
	}
	if got := head(); got != "refs/heads/trunk" {
		t.Errorf("after the fetch that brought trunk, the cache's HEAD names %s, want refs/heads/trunk", got)
	}
}

func TestFetchReplacesACacheItDidNotWriteRunningNothingInIt(t *testing.T) {
	t.Parallel()
	for name, plant := range map[string]func(t *testing.T, cache, marker string) (kept string){
		"a hook": func(t *testing.T, cache, marker string) string {
			writeExecutable(t, filepath.Join(cache, "hooks", "reference-transaction"), "#!/bin/sh\ntouch "+shellprefix.Literal(marker)+"\n")
			return ""
		},
		"core.hooksPath": func(t *testing.T, cache, marker string) string {
			hooks := t.TempDir()
			writeExecutable(t, filepath.Join(hooks, "reference-transaction"), "#!/bin/sh\ntouch "+shellprefix.Literal(marker)+"\n")
			runSetup(t, cache, "git", "--git-dir="+cache, "config", "core.hooksPath", hooks)
			return hooks
		},
		"an http.proxy": func(t *testing.T, cache, _ string) string {
			runSetup(t, cache, "git", "--git-dir="+cache, "config", "http.proxy", "http://127.0.0.1:1")
			return ""
		},
		"alternates": func(t *testing.T, cache, _ string) string {
			elsewhere := t.TempDir()
			if err := os.WriteFile(filepath.Join(cache, "objects", "info", "alternates"), []byte(elsewhere+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return elsewhere
		},
		"info/grafts": func(t *testing.T, cache, _ string) string {
			if err := os.WriteFile(filepath.Join(cache, "info", "grafts"), []byte("0000000000000000000000000000000000000000\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return ""
		},
		"a symlinked refs directory": func(t *testing.T, cache, _ string) string {
			elsewhere := filepath.Join(t.TempDir(), "refs")
			if err := os.Rename(filepath.Join(cache, "refs"), elsewhere); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, filepath.Join(cache, "refs")); err != nil {
				t.Fatal(err)
			}
			return elsewhere
		},
		"a gitfile": func(t *testing.T, cache, _ string) string {
			elsewhere := filepath.Join(t.TempDir(), "elsewhere.git")
			if err := os.Rename(cache, elsewhere); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cache, []byte("gitdir: "+elsewhere+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return elsewhere
		},
		"a symlinked owner directory": func(t *testing.T, cache, _ string) string {
			owner := filepath.Dir(cache)
			elsewhere := filepath.Join(t.TempDir(), "acme")
			if err := os.Rename(owner, elsewhere); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, owner); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(elsewhere, filepath.Base(cache))
		},
		"a hooks path on a section header's line": func(t *testing.T, cache, marker string) string {
			hooks := filepath.Join(filepath.Dir(cache), "h")
			writeExecutable(t, filepath.Join(hooks, "reference-transaction"), "#!/bin/sh\ntouch "+shellprefix.Literal(marker)+"\n")
			appendConfig(t, cache, "[core]hooksPath="+hooks+";]\n")
			return hooks
		},
		"an include on a section header's line": func(t *testing.T, cache, _ string) string {
			included := filepath.Join(filepath.Dir(cache), "c")
			if err := os.WriteFile(included, []byte("[http]\n\tproxy = http://127.0.0.1:1\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			appendConfig(t, cache, "[include]path="+included+";]\n")
			return included
		},
		"an http.proxy on a section header's line": func(t *testing.T, cache, _ string) string {
			appendConfig(t, cache, "[http]proxy=http://127.0.0.1:1;]\n")
			return ""
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			req := fetchRequest(t)
			var logged []string
			req.Log = func(line string) { logged = append(logged, line) }
			if err := Fetch(context.Background(), run, req); err != nil {
				t.Fatalf("the first Fetch: %v", err)
			}
			cache := filepath.Join(req.Root, "acme", "widgets.git")
			marker := filepath.Join(t.TempDir(), "the hook ran")
			kept := plant(t, cache, marker)
			advanceRemote(t, run.remote)
			before := len(run.Calls())

			if err := Fetch(context.Background(), run, req); err != nil {
				t.Fatalf("the Fetch after the plant: %v", err)
			}
			if _, err := os.Stat(marker); err == nil {
				t.Fatal("a planted hook ran in the fetch")
			}
			if !slices.ContainsFunc(logged, func(line string) bool {
				return strings.Contains(line, "is not one this fetch wrote") && strings.HasSuffix(line, ": removed; the cache is filled afresh")
			}) {
				t.Errorf("Fetch logged %q, want the planted cache removed and why", logged)
			}
			calls := run.Calls()[before:]
			if len(calls) < 2 || !commandWith(calls[1].Argv, "git", "init", "--bare") || !strings.HasPrefix(calls[1].Argv[len(calls[1].Argv)-1], cache+cloneSuffix) ||
				!commandWith(calls[0].Argv, "git", "--git-dir="+calls[1].Argv[len(calls[1].Argv)-1], "ls-remote") {
				t.Errorf("the Fetch after the plant ran %+v, want its first gits the read of GitHub's HEAD and the init of a fresh cache beside the planted one, and none in it", calls)
			}
			if kept != "" {
				if _, err := os.Lstat(kept); err != nil {
					t.Errorf("what the planted cache named, %s, after the fetch: %v, want it left as it was", kept, err)
				}
			}
			if why, err := foreignCache(cache); err != nil || why != "" {
				t.Errorf("foreignCache of the cache Fetch left = %q, %v; want one Fetch wrote", why, err)
			}
			if got, want := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "rev-parse", "refs/heads/main")), strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+run.remote, "rev-parse", "main")); got != want {
				t.Errorf("the fresh cache's main is %s, want the remote's %s", got, want)
			}
		})
	}
}

func TestACacheInTheOtherFormatIsReplaced(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ was, now string }{{"sha1", "sha256"}, {"sha256", "sha1"}} {
		t.Run(tc.was+" to "+tc.now, func(t *testing.T) {
			t.Parallel()
			run := newFormatOrigin(t, tc.was).runner()
			req := fetchRequest(t)
			var logged []string
			req.Log = func(line string) { logged = append(logged, line) }
			if err := Fetch(context.Background(), run, req); err != nil {
				t.Fatalf("the first Fetch: %v", err)
			}
			cache := filepath.Join(req.Root, "acme", "widgets.git")
			origin := newFormatOrigin(t, tc.now)
			run.remote = origin.remote
			before := len(run.Calls())

			if err := Fetch(context.Background(), run, req); err != nil {
				t.Fatalf("the Fetch from the %s remote into the %s cache: %v", tc.now, tc.was, err)
			}
			if want := "the repository cache's acme/widgets is not one this fetch wrote (its object format is " + tc.was + ", and GitHub's is " + tc.now + "): removed; the cache is filled afresh"; !slices.Contains(logged, want) {
				t.Errorf("Fetch logged %q, want %q", logged, want)
			}
			var listings, fetches int
			for _, call := range run.Calls()[before:] {
				switch {
				case commandWith(call.Argv, "git", "--git-dir="+cache, "fetch"):
					t.Errorf("Fetch fetched into the %s cache: %q", tc.was, call.Argv)
				case slices.Contains(call.Argv, "ls-remote"):
					listings++
				case slices.Contains(call.Argv, "fetch"):
					fetches++
				}
			}
			if listings != 1 || fetches != 1 {
				t.Errorf("Fetch read GitHub's refs %d times and fetched %d times, want one listing and one fetch", listings, fetches)
			}
			if got := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "rev-parse", "--show-object-format")); got != tc.now {
				t.Errorf("the cache's object format is %s, want the remote's %s", got, tc.now)
			}
			if got := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "rev-parse", "refs/heads/main")); got != origin.head {
				t.Errorf("the cache's main is %s, want the remote's %s", got, origin.head)
			}

			before = len(run.Calls())
			if err := Fetch(context.Background(), run, req); err != nil {
				t.Fatalf("the Fetch into the %s cache it filled: %v", tc.now, err)
			}
			for _, call := range run.Calls()[before:] {
				if commandWith(call.Argv, "git", "init") {
					t.Errorf("Fetch filled the %s cache afresh: %q", tc.now, call.Argv)
				}
			}
		})
	}
}

func TestARemoteListingNamesItsHeadAndFormat(t *testing.T) {
	t.Parallel()
	sha1, sha256 := strings.Repeat("a1", 20), strings.Repeat("b2", 32)
	for _, tc := range []struct {
		name, stdout string
		want         remoteListing
		format       string
		initArgs     []string
	}{
		{"a SHA-1 repository", "ref: refs/heads/main\tHEAD\n" + sha1 + "\tHEAD\n" + sha1 + "\trefs/heads/main\n",
			remoteListing{Head: "refs/heads/main", HeadID: sha1, Refs: map[string]string{"refs/heads/main": sha1}}, "sha1", []string{"--object-format=sha1"}},
		{"a SHA-256 repository", "ref: refs/heads/main\tHEAD\n" + sha256 + "\tHEAD\n" + sha256 + "\trefs/heads/main\n",
			remoteListing{Head: "refs/heads/main", HeadID: sha256, Refs: map[string]string{"refs/heads/main": sha256}}, "sha256", []string{"--object-format=sha256"}},
		{"a SHA-256 repository that names no HEAD", sha256 + "\trefs/heads/trunk\nref: refs/heads/trunk\trefs/remotes/origin/HEAD\n",
			remoteListing{Refs: map[string]string{"refs/heads/trunk": sha256}}, "sha256", []string{"--object-format=sha256"}},
		{"an empty repository", "", remoteListing{Refs: map[string]string{}}, "", nil},
	} {
		listing, err := parseRemoteListing(tc.stdout)
		if err != nil || listing.Head != tc.want.Head || listing.HeadID != tc.want.HeadID || !maps.Equal(listing.Refs, tc.want.Refs) {
			t.Errorf("%s: the listing reads as %+v (%v), want %+v", tc.name, listing, err, tc.want)
		}
		if format, ok := listing.Format(); format != tc.format || ok != (tc.format != "") {
			t.Errorf("%s: the listing's format is %q (%t), want %q", tc.name, format, ok, tc.format)
		}
		if got := listing.objectFormatArgs(); !slices.Equal(got, tc.initArgs) {
			t.Errorf("%s: git init takes %q, want %q", tc.name, got, tc.initArgs)
		}
	}
	for _, id := range []string{"abc123", sha256[:63], strings.ToUpper(sha1)} {
		if listing, err := parseRemoteListing(id + "\trefs/heads/main\n"); err == nil || !strings.Contains(err.Error(), strconv.Quote(id)) {
			t.Errorf("the listing of main at %q reads as %+v (%v), want a refusal naming it", id, listing, err)
		}
		if format, ok := (remoteListing{HeadID: id}).Format(); ok || format != "" {
			t.Errorf("a listing with HEAD at %q has the format %q (%t), want none", id, format, ok)
		}
	}
}

func TestFetchKeepsACacheHoldingAKilledRepacksServerInfoFiles(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := fetchRequest(t)
	var logged []string
	req.Log = func(line string) { logged = append(logged, line) }
	if err := Fetch(context.Background(), run, req); err != nil {
		t.Fatalf("the first Fetch: %v", err)
	}
	cache := filepath.Join(req.Root, "acme", "widgets.git")
	for _, leftover := range []string{"info/refs_XCPf7q", "objects/info/packs_cs3EN0"} {
		path := filepath.Join(cache, leftover)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("0000000000000000000000000000000000000000\trefs/heads/main\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	before := len(run.Calls())

	if err := Fetch(context.Background(), run, req); err != nil {
		t.Fatalf("the second Fetch: %v", err)
	}
	if slices.ContainsFunc(logged, func(line string) bool { return strings.Contains(line, "is not one this fetch wrote") }) {
		t.Errorf("Fetch refused a cache holding only git's own leftovers: %q", logged)
	}
	for _, call := range run.Calls()[before:] {
		if commandWith(call.Argv, "git", "init") {
			t.Errorf("Fetch filled the cache afresh: %q", call.Argv)
		}
	}
}

func TestFetchKeepsACacheAfterGitGC(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		gc   func(t *testing.T, cache string)
	}{
		{name: "completed", gc: func(t *testing.T, cache string) {
			runSetup(t, cache, "git", "--git-dir="+cache, "gc", "--prune=now")
		}},
		{name: "killed during repack", gc: killGitGC},
		{name: "killed during pack-refs", gc: func(t *testing.T, cache string) {
			if err := os.WriteFile(filepath.Join(cache, "gc.pid"), []byte("4242 killed-pod"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(cache, "packed-refs.lock"), []byte("# pack-refs with: peeled fully-peeled sorted \n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			req := fetchRequest(t)
			var logged []string
			req.Log = func(line string) { logged = append(logged, line) }
			if err := Fetch(context.Background(), run, req); err != nil {
				t.Fatalf("first Fetch: %v", err)
			}
			cache := filepath.Join(req.Root, "acme", "widgets.git")
			tc.gc(t, cache)
			if why, err := foreignCache(cache); err != nil || why != "" {
				t.Fatalf("foreignCache after git gc = %q, %v; want the cache trusted", why, err)
			}
			before := len(run.Calls())

			if err := Fetch(context.Background(), run, req); err != nil {
				t.Fatalf("Fetch after git gc: %v", err)
			}
			if slices.ContainsFunc(logged, func(line string) bool { return strings.Contains(line, "is not one this fetch wrote") }) {
				t.Errorf("Fetch refused a cache after git gc: %q", logged)
			}
			for _, call := range run.Calls()[before:] {
				if commandWith(call.Argv, "git", "init") {
					t.Errorf("Fetch replaced the cache after git gc: %q", call.Argv)
				}
			}
			if _, err := os.Lstat(filepath.Join(cache, "packed-refs.lock")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("Fetch left the killed gc's packed-refs.lock: %v", err)
			}
		})
	}
}

func TestOwnCacheRepositoryKeepsACacheHoldingALeftPackedRefsNew(t *testing.T) {
	t.Parallel()
	filled := func(t *testing.T) (run *recordingRunner, req FetchRequest, cache string) {
		t.Helper()
		run, req = newLocalRunner(t), fetchRequest(t)
		if err := Fetch(context.Background(), run, req); err != nil {
			t.Fatalf("the first Fetch: %v", err)
		}
		return run, req, filepath.Join(req.Root, "acme", "widgets.git")
	}
	foreign := func(line string) bool { return strings.Contains(line, "is not one this fetch wrote") }

	t.Run("a file at the top is a lock", func(t *testing.T) {
		t.Parallel()
		run, req, cache := filled(t)
		main := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "rev-parse", "refs/heads/main"))
		runSetup(t, cache, "git", "--git-dir="+cache, "update-ref", "refs/heads/packed-refs.new", main)
		left := filepath.Join(cache, "packed-refs.new")
		leave := func() {
			t.Helper()
			if err := os.WriteFile(left, []byte("# pack-refs with: peeled fully-peeled sorted \n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		removed := func(line string) bool {
			return strings.HasPrefix(line, "removed the stale git lock "+left+", last written ")
		}

		leave()
		var logged []string
		kept, err := OwnCacheRepository(cache, req.Repo, time.Now(), func(line string) { logged = append(logged, line) })
		if err != nil || !kept {
			t.Fatalf("OwnCacheRepository of a cache holding a left %s = %t, %v, want the cache kept; it logged %q", left, kept, err, logged)
		}
		if slices.ContainsFunc(logged, foreign) {
			t.Errorf("OwnCacheRepository refused a cache holding a left packed-refs.new: %q", logged)
		}
		if _, err := os.Lstat(left); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("OwnCacheRepository left %s (%v)", left, err)
		}
		if !slices.ContainsFunc(logged, removed) {
			t.Errorf("OwnCacheRepository logged %q, want the removal line of %s", logged, left)
		}
		if at := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "rev-parse", "--verify", "refs/heads/packed-refs.new")); at != main {
			t.Errorf("after OwnCacheRepository the ref refs/heads/packed-refs.new stands at %q, want %s", at, main)
		}

		leave()
		logged = nil
		req.Log = func(line string) { logged = append(logged, line) }
		before := len(run.Calls())
		if err := Fetch(context.Background(), run, req); err != nil {
			t.Fatalf("the Fetch into a cache holding a left packed-refs.new: %v", err)
		}
		if slices.ContainsFunc(logged, foreign) {
			t.Errorf("Fetch refused a cache holding a left packed-refs.new: %q", logged)
		}
		for _, call := range run.Calls()[before:] {
			if commandWith(call.Argv, "git", "init") {
				t.Errorf("Fetch filled the cache afresh: %q", call.Argv)
			}
		}
		if _, err := os.Lstat(left); !errors.Is(err, os.ErrNotExist) || !slices.ContainsFunc(logged, removed) {
			t.Errorf("after Fetch %s is there (%v), and Fetch logged %q, want it removed with its line", left, err, logged)
		}
	})

	t.Run("a directory is no file git writes", func(t *testing.T) {
		t.Parallel()
		_, req, cache := filled(t)
		if err := os.Mkdir(filepath.Join(cache, "packed-refs.new"), 0o755); err != nil {
			t.Fatal(err)
		}
		var logged []string
		kept, err := OwnCacheRepository(cache, req.Repo, time.Now(), func(line string) { logged = append(logged, line) })
		if err != nil || kept {
			t.Fatalf("OwnCacheRepository of a cache holding a directory packed-refs.new = %t, %v, want the cache removed; it logged %q", kept, err, logged)
		}
		if !slices.ContainsFunc(logged, func(line string) bool {
			return foreign(line) && strings.Contains(line, "(it holds packed-refs.new, a directory where git writes a file)")
		}) {
			t.Errorf("OwnCacheRepository logged %q, want the cache removed as one holding a directory where git writes a file", logged)
		}
		if _, err := os.Lstat(cache); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("OwnCacheRepository left the cache %s (%v)", cache, err)
		}
	})

	t.Run("a symlink is no file git writes", func(t *testing.T) {
		t.Parallel()
		_, req, cache := filled(t)
		target := filepath.Join(t.TempDir(), "packed-refs.new")
		if err := os.WriteFile(target, []byte("kept\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(cache, "packed-refs.new")); err != nil {
			t.Fatal(err)
		}
		var logged []string
		kept, err := OwnCacheRepository(cache, req.Repo, time.Now(), func(line string) { logged = append(logged, line) })
		if err != nil || kept {
			t.Fatalf("OwnCacheRepository of a cache holding a symlink packed-refs.new = %t, %v, want the cache removed; it logged %q", kept, err, logged)
		}
		if !slices.ContainsFunc(logged, func(line string) bool {
			return foreign(line) && strings.Contains(line, "(it holds packed-refs.new, a symlink)")
		}) {
			t.Errorf("OwnCacheRepository logged %q, want the cache removed as one holding a symlink", logged)
		}
		if _, err := os.Lstat(cache); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("OwnCacheRepository left the cache %s (%v)", cache, err)
		}
		if body, err := os.ReadFile(target); err != nil || string(body) != "kept\n" {
			t.Errorf("what the symlink named, %s, after OwnCacheRepository holds %q (%v), want it left as it was", target, body, err)
		}
	})
}

func killGitGC(t *testing.T, cache string) {
	t.Helper()
	slowGitGC(t, cache)
	command := exec.Command("/usr/bin/git", "--git-dir="+cache, "gc", "--prune=now")
	command.Dir = cache
	environment := without(setupEnvironment(), "PATH")
	for _, key := range []string{"OMP_SESSION_ID", "PI_SESSION_FILE", "PI_TOOL_BRIDGE_URL", "AGENTBOX_SESSION"} {
		environment = without(environment, key)
	}
	command.Env = append(environment, "PATH=/usr/bin:/bin")
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := command.Start(); err != nil {
		t.Fatalf("start git gc: %v", err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
	})
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	poll := time.NewTicker(time.Millisecond)
	defer poll.Stop()
	for {
		if writing, _ := writingAPack(t, cache); writing {
			if err := syscall.Kill(-command.Process.Pid, syscall.SIGKILL); err != nil {
				t.Fatalf("kill git gc: %v", err)
			}
			var ended *exec.ExitError
			if err := command.Wait(); !errors.As(err, &ended) {
				t.Fatalf("git gc exited cleanly after its process group was killed: %v", err)
			} else if status, ok := ended.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
				t.Fatalf("git gc ended on its own, not on the kill: %v", err)
			}
			if left, packs := writingAPack(t, cache); !left {
				t.Fatalf("git gc finished its pack before the kill reached it: the cache holds %q, not a repack's partial pack", packs)
			}
			return
		}
		select {
		case <-deadline.C:
			_ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
			_ = command.Wait()
			_, packs := writingAPack(t, cache)
			t.Fatalf("git gc did not start writing a pack during its repack: the cache holds %q", packs)
		case <-poll.C:
		}
	}
}

func writingAPack(t *testing.T, cache string) (bool, []string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(cache, "objects", "pack"))
	if err != nil {
		t.Fatalf("read the cache's packs during git gc: %v", err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return slices.ContainsFunc(names, func(name string) bool { return strings.HasPrefix(name, "tmp_pack_") }), names
}

func slowGitGC(t *testing.T, cache string) {
	t.Helper()
	blob, err := os.Create(filepath.Join(t.TempDir(), "large-blob"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(blob, rand.Reader, 64<<20); err != nil {
		_ = blob.Close()
		t.Fatal(err)
	}
	if err := blob.Close(); err != nil {
		t.Fatal(err)
	}
	object := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "-c", "core.looseCompression=0", "hash-object", "-w", blob.Name()))
	runSetup(t, cache, "git", "--git-dir="+cache, "update-ref", "refs/large-blob", object)
}

func appendConfig(t *testing.T, gitDir, text string) {
	t.Helper()
	config, err := os.OpenFile(filepath.Join(gitDir, "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer config.Close()
	if _, err := config.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

func TestFetchRemovesTheLocksAnInterruptedFetchLeftInTheCache(t *testing.T) {
	t.Parallel()
	for _, tc := range literalRootCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			req := fetchRequest(t)
			root, siblingRoot := literalRootDirs(t, tc.root, tc.sibling)
			req.Root = root
			sibling := ""
			if siblingRoot != "" {
				sibling = filepath.Join(siblingRoot, "acme", "widgets.git", "objects", "pack", "tmp_pack_sibling")
				writeFiles(t, filepath.Dir(sibling), map[string]string{filepath.Base(sibling): "sibling's partial pack\n"})
			}
			if err := Fetch(context.Background(), run, req); err != nil {
				t.Fatalf("the first Fetch: %v", err)
			}
			cache := filepath.Join(req.Root, "acme", "widgets.git")
			objects := strings.Fields(runSetup(t, cache, "git", "--git-dir="+cache, "rev-list", "--objects", "--no-object-names", "--all"))
			locks := []string{"refs/heads/main.lock", "packed-refs.lock", "HEAD.lock", "shallow.lock"}
			for _, lock := range locks {
				if err := os.WriteFile(filepath.Join(cache, lock), []byte("interrupted\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			partial := filepath.Join(cache, "objects", "pack", "tmp_pack_Ab12Cd")
			if err := os.WriteFile(partial, []byte("PACK half a pack\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			moved := pushRemoteBranch(t, run.remote, "main", "after-the-interruption.txt")
			var logged []string
			req.Log = func(line string) { logged = append(logged, line) }

			if err := Fetch(context.Background(), run, req); err != nil {
				t.Fatalf("the Fetch after an interrupted one: %v", err)
			}
			if got := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "rev-parse", "refs/heads/main")); got != moved {
				t.Errorf("the cache's main is %s, want the remote's %s", got, moved)
			}
			for _, lock := range locks {
				if _, err := os.Stat(filepath.Join(cache, lock)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s is still in the cache (%v)", lock, err)
				}
				if !slices.ContainsFunc(logged, func(line string) bool {
					return strings.HasPrefix(line, "removed the stale git lock "+filepath.Join(cache, lock)+", last written ")
				}) {
					t.Errorf("the removal of %s was not logged: %q", lock, logged)
				}
			}
			if _, err := os.Stat(partial); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the partial pack is still in the cache (%v)", err)
			}
			if !slices.ContainsFunc(logged, func(line string) bool {
				return strings.HasPrefix(line, "removed the partial pack "+partial+", last written ")
			}) {
				t.Errorf("the partial pack's removal was not logged: %q", logged)
			}
			for _, object := range objects {
				held := exec.Command("git", "--git-dir="+cache, "cat-file", "-e", object)
				held.Dir = cache
				held.Env = setupEnvironment()
				if err := held.Run(); err != nil {
					t.Errorf("the cache lost %s, an object it held", object)
				}
			}
			if sibling != "" {
				if body, err := os.ReadFile(sibling); err != nil || string(body) != "sibling's partial pack\n" {
					t.Errorf("the sibling's partial pack = %q (%v), want it unchanged", body, err)
				}
			}
		})
	}
}

func TestFetchLeavesNoHalfFilledRepositoryAtTheCache(t *testing.T) {
	t.Parallel()
	for _, tc := range literalRootCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := fetchRequest(t)
			root, siblingRoot := literalRootDirs(t, tc.root, tc.sibling)
			req.Root = root
			sibling := ""
			if siblingRoot != "" {
				sibling = filepath.Join(siblingRoot, "acme", "widgets.git"+cloneSuffix+"12345", "keep")
				writeFiles(t, filepath.Dir(sibling), map[string]string{"keep": "the sibling's\n"})
			}
			run := newLocalRunner(t)
			killed := killedFetch{Runner: run}
			if err := Fetch(context.Background(), &killed, req); err == nil || !strings.Contains(err.Error(), "killed mid-transfer") {
				t.Fatalf("Fetch = %v, want the killed fetch's failure", err)
			}
			if killed.gitDir == "" {
				t.Fatal("the stand-in saw no fetch")
			}
			cache := filepath.Join(req.Root, "acme", "widgets.git")
			if killed.gitDir == cache {
				t.Fatalf("Fetch filled %s in place", cache)
			}
			for _, path := range []string{cache, killed.gitDir} {
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("the killed fetch left %s behind (%v)", path, err)
				}
			}

			stale := cache + cloneSuffix + "12345"
			if err := os.MkdirAll(filepath.Join(stale, "objects"), 0o700); err != nil {
				t.Fatal(err)
			}
			others := []string{filepath.Join(filepath.Dir(cache), "gadgets.git"+cloneSuffix+"777"), cache + ".clone"}
			for _, other := range others {
				writeFiles(t, other, map[string]string{"keep": "not this cache's\n"})
			}
			var logged []string
			req.Log = func(line string) { logged = append(logged, line) }
			if err := Fetch(context.Background(), run, req); err != nil {
				t.Fatalf("the next Fetch: %v", err)
			}
			if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the next Fetch left the killed one's %s (%v)", stale, err)
			}
			if want := []string{"removed the clone an earlier fetch left at " + stale}; !slices.Equal(logged, want) {
				t.Errorf("the next Fetch logged %q, want %q", logged, want)
			}
			if main := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "rev-parse", "refs/heads/main")); main != strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+run.remote, "rev-parse", "main")) {
				t.Errorf("the cache's main is %s, not the remote's", main)
			}
			for _, other := range others {
				if body, err := os.ReadFile(filepath.Join(other, "keep")); err != nil || string(body) != "not this cache's\n" {
					t.Errorf("the next Fetch changed %s, whose file = %q (%v), want it unchanged", other, body, err)
				}
			}
			if sibling != "" {
				if body, err := os.ReadFile(sibling); err != nil || string(body) != "the sibling's\n" {
					t.Errorf("the sibling's staging file = %q (%v), want it unchanged", body, err)
				}
			}
		})
	}
}

type killedFetch struct {
	Runner
	gitDir string
}

func (r *killedFetch) Run(ctx context.Context, command Command) (Result, error) {
	if command.Argv[0] != "git" || !slices.Contains(command.Argv, "fetch") {
		return r.Runner.Run(ctx, command)
	}
	r.gitDir = gitDirOf(command.Argv)
	if err := os.WriteFile(filepath.Join(r.gitDir, "objects", "pack", "tmp_pack_killed"), []byte("PACK half a pack\n"), 0o600); err != nil {
		return Result{}, err
	}
	return Result{ExitCode: 137, Stderr: "killed mid-transfer"}, nil
}

func gitDirOf(argv []string) string {
	for _, arg := range argv {
		if gitDir, ok := strings.CutPrefix(arg, "--git-dir="); ok {
			return gitDir
		}
	}
	return ""
}

func TestFetchScrubsTheTokenFromATransferASignalEnded(t *testing.T) {
	t.Parallel()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("find git: %v", err)
	}
	fakeGit := filepath.Join(t.TempDir(), "git")
	script := "#!/bin/sh\nif [ -n \"${" + provisioningTokenFileEnv + ":-}\" ]; then\n" +
		"  echo \"fatal: unable to access 'https://x-access-token:$(cat \"$" + provisioningTokenFileEnv + "\")@github.com/acme/widgets/': The requested URL returned error: 502\" >&2\n" +
		"  kill -KILL $$\nfi\nexec '" + realGit + "' \"$@\"\n"
	if err := execfile.Write(fakeGit, []byte(script), 0o700); err != nil {
		t.Fatalf("write the stand-in git: %v", err)
	}
	run := NewRunner(procgroup.NoReaper, time.Minute, map[string]string{"git": fakeGit})

	err = Fetch(context.Background(), run, fetchRequest(t))

	if err == nil {
		t.Fatal("Fetch succeeded through a transfer a signal ended")
	}
	if strings.Contains(err.Error(), testInstallationToken) {
		t.Errorf("Fetch's error carries the provisioning token: %v", err)
	}
	if !strings.Contains(err.Error(), ": signal: killed\nfatal: unable to access 'https://x-access-token:***@github.com/acme/widgets/'") {
		t.Errorf("Fetch = %v, want the transfer's signal and its line with the token scrubbed", err)
	}
}

func TestFetchTurnsTheCachesGarbageCollectionOffAndKeepsPacks(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := fetchRequest(t)
	if err := Fetch(context.Background(), run, req); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	cache := filepath.Join(req.Root, "acme", "widgets.git")
	for key, want := range map[string]string{"gc.auto": "0", "maintenance.auto": "false", "fetch.unpackLimit": "1"} {
		if got := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "config", "--get", key)); got != want {
			t.Errorf("the cache's %s is %q, want %q", key, got, want)
		}
	}
	runSetup(t, cache, "git", "--git-dir="+cache, "repack", "-a", "-d", "--quiet")
	pushRemoteBranch(t, run.remote, "main", "one-small-change.txt")
	if err := Fetch(context.Background(), run, req); err != nil {
		t.Fatalf("the second Fetch: %v", err)
	}
	if loose := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "count-objects")); !strings.HasPrefix(loose, "0 objects") {
		t.Errorf("the fetch into the cache left %s", loose)
	}
}

func TestCacheEntryIsTheRepositorysRefsAndPacksAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		dir  bool
		want bool
	}{
		{"HEAD", false, true},
		{"packed-refs", false, true},
		{"refs", true, true},
		{"refs/heads", true, true},
		{"refs/heads/release/v7.1", false, true},
		{"objects", true, true},
		{"objects/pack", true, true},
		{"objects/pack/pack-1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d.pack", false, true},
		{"objects/pack/pack-1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d.idx", false, true},

		{"objects/pack/pack-1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d.rev", false, false},
		{"objects/pack/pack-1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d.bitmap", false, false},
		{"objects/pack/multi-pack-index", false, false},
		{"objects/pack/pack-x.pack", false, false},
		{"objects/pack/pack-x.idx", false, false},
		{"objects/ab", true, false},
		{"objects/ab/cdef", false, false},
		{"objects/info", true, false},
		{"objects/info/packs", false, false},
		{"objects/info/commit-graph", false, false},
		{"objects/info/alternates", false, false},
		{"objects/info/http-alternates", false, false},
		{"config", false, false},
		{"description", false, false},
		{"hooks", true, false},
		{"hooks/pre-push.sample", false, false},
		{"info", true, false},
		{"info/exclude", false, false},
		{"FETCH_HEAD", false, false},
		{"HEAD", true, false},
		{"refs", false, false},
		{"objects/pack/tmp_pack_x", false, false},
		{"objects/incoming-x", true, false},
		{"refs/heads/main.lock", false, false},
		{"packed-refs.lock", false, false},
	} {
		if got := CacheEntry(tc.name, tc.dir); got != tc.want {
			t.Errorf("CacheEntry(%q, dir %t) = %t, want %t", tc.name, tc.dir, got, tc.want)
		}
	}
}

func cacheOf(t *testing.T, remote string) string {
	t.Helper()
	cache := filepath.Join(t.TempDir(), "acme", "widgets.git")
	runSetup(t, t.TempDir(), "git", "clone", "--bare", "--single-branch", "--no-tags", "--quiet", "--no-local", remote, cache)
	return cache
}

func packOf(t *testing.T, dir string) string {
	t.Helper()
	packDir := filepath.Join(dir, "objects", "pack")
	entries, err := os.ReadDir(packDir)
	if err != nil {
		t.Fatal(err)
	}
	var packs []string
	for _, entry := range entries {
		if name := entry.Name(); strings.HasPrefix(name, "pack-") && strings.HasSuffix(name, ".pack") {
			packs = append(packs, filepath.Join(packDir, name))
		}
	}
	if len(packs) != 1 {
		t.Fatalf("%s holds packs %v, want one", dir, packs)
	}
	return packs[0]
}

func corruptCacheOf(t *testing.T, remote string) string {
	t.Helper()
	cache := cacheOf(t, remote)
	pack := packOf(t, cache)
	body, err := os.ReadFile(pack)
	if err != nil {
		t.Fatal(err)
	}
	body[len(body)/2] ^= 0xff
	writeIndex(t, pack, body)
	return cache
}

func damagedIndexOf(t *testing.T, remote string) string {
	t.Helper()
	cache := cacheOf(t, remote)
	index := strings.TrimSuffix(packOf(t, cache), ".pack") + ".idx"
	body, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	body[len(body)/2] ^= 0xff
	writeIndex(t, index, body)
	return cache
}

func foreignIndexOf(t *testing.T, remote string) string {
	t.Helper()
	cache := cacheOf(t, remote)
	other := cacheOf(t, seedRemote(t, t.TempDir(), "main"))
	body, err := os.ReadFile(strings.TrimSuffix(packOf(t, other), ".pack") + ".idx")
	if err != nil {
		t.Fatal(err)
	}
	writeIndex(t, strings.TrimSuffix(packOf(t, cache), ".pack")+".idx", body)
	return cache
}

func writeIndex(t *testing.T, path string, body []byte) {
	t.Helper()
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

func incompleteCacheOf(t *testing.T, remote string) string {
	t.Helper()
	cache := cacheOf(t, remote)
	var kept []string
	dropped := ""
	for _, line := range strings.Split(strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "rev-list", "--objects", "--all")), "\n") {
		id, _, _ := strings.Cut(line, " ")
		kind := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "cat-file", "-t", id))
		if kind == "blob" && dropped == "" {
			dropped = id
			continue
		}
		kept = append(kept, id)
	}
	if dropped == "" {
		t.Fatal("the remote's history holds no blob to drop")
	}
	old := packOf(t, cache)
	command := exec.Command("git", "--git-dir="+cache, "pack-objects", "--quiet", filepath.Join(cache, "objects", "pack", "pack"))
	command.Dir = cache
	command.Env = setupEnvironment()
	command.Stdin = strings.NewReader(strings.Join(kept, "\n") + "\n")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("pack the cache without %s: %v\n%s", dropped, err, output)
	}
	for _, suffix := range []string{".pack", ".idx", ".rev"} {
		if err := os.Remove(strings.TrimSuffix(old, ".pack") + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	return cache
}

func cacheTar(t *testing.T, dir string) []byte {
	t.Helper()
	var stream bytes.Buffer
	archive := tar.NewWriter(&stream)
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || path == dir {
			return err
		}
		relative, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(relative)
		if !CacheEntry(name, entry.IsDir()) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		header.Name = name
		if entry.IsDir() {
			header.Name += "/"
			return archive.WriteHeader(header)
		}
		if err := archive.WriteHeader(header); err != nil {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		_, err = archive.Write(body)
		return err
	})
	if err == nil {
		err = archive.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	return stream.Bytes()
}

func tarOf(t *testing.T, entries ...[2]string) []byte {
	t.Helper()
	var stream bytes.Buffer
	archive := tar.NewWriter(&stream)
	for _, entry := range entries {
		header := &tar.Header{Name: entry[0], Mode: 0o644, Typeflag: tar.TypeReg, Size: int64(len(entry[1]))}
		switch {
		case strings.HasSuffix(entry[0], "/"):
			header.Typeflag, header.Mode, header.Size = tar.TypeDir, 0o755, 0
		case strings.HasSuffix(entry[0], "@"):
			header.Name, header.Typeflag, header.Linkname, header.Size = strings.TrimSuffix(entry[0], "@"), tar.TypeSymlink, "HEAD", 0
		}
		if err := archive.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if header.Typeflag == tar.TypeReg {
			if _, err := archive.Write([]byte(entry[1])); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return stream.Bytes()
}

const testCacheToken = "cache-token-of-acme-widgets"

type fakeCache struct {
	body           []byte
	notReady, wide int
	fetching       int
	repo, tarRepo  string
	verified       string
	refusal        string

	mu                sync.Mutex
	healthAsked       int
	healthCredentials []string
	tips              []string
	tarAsked          int
}

func (c *fakeCache) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	repo := cmp.Or(c.repo, "acme/widgets")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/healthz":
		c.healthAsked++
		if credential := r.Header.Get("Authorization"); credential != "" {
			c.healthCredentials = append(c.healthCredentials, credential)
		}
		tip := r.URL.Query().Get("tip")
		c.tips = append(c.tips, tip)
		w.Header().Set(CacheRepositoryHeader, repo)
		switch {
		case c.healthAsked <= c.notReady:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"ready":false,"repo":"` + repo + `","bytes":0}`))
		case c.healthAsked-c.notReady <= c.wide:
			_, _ = w.Write([]byte(`{"ready":true,"repo":"` + repo + `","bytes":1}`))
		case tip != "" && c.fetching > 0:
			c.fetching--
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"ready":true,"defaultBranchOnly":true,"repo":"` + repo + `","bytes":1,"fetching":"` + tip + `"}`))
		default:
			_, _ = w.Write([]byte(`{"ready":true,"defaultBranchOnly":true,"repo":"` + repo + `","bytes":1}`))
		}
	case c.refusal != "":
		if r.URL.Path == "/tar" {
			c.tarAsked++
		}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = io.WriteString(conn, "HTTP/1.1 403 "+c.refusal+"\r\n"+CacheRepositoryHeader+": "+repo+"\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
	case r.Method == http.MethodGet && r.URL.Path == "/tar":
		c.tarAsked++
		if r.Header.Get("Authorization") != "Bearer "+testCacheToken {
			http.Error(w, "the repository cache's token is required", http.StatusUnauthorized)
			return
		}
		w.Header().Set(CacheRepositoryHeader, cmp.Or(c.tarRepo, repo))
		if c.verified != "" {
			w.Header().Set(VerifiedHistoryHeader, c.verified)
		}
		w.Header().Set("Content-Type", "application/x-tar")
		_, _ = w.Write(c.body)
	default:
		http.NotFound(w, r)
	}
}

func (c *fakeCache) serve(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(c)
	t.Cleanup(server.Close)
	return server.URL
}

func cacheStream(url string, clock Clock, log func(string)) CacheStream {
	return CacheStream{Repo: ghrepo.MustParse("acme/widgets"), URL: url, Token: testCacheToken, Log: log, Clock: clock}
}

func assertNoGitHubTransfer(t *testing.T, run *recordingRunner) {
	t.Helper()
	for _, call := range run.Calls() {
		if slices.Contains(call.Argv, GitHubURL(ghrepo.MustParse("acme/widgets"))) {
			t.Errorf("the stream reached GitHub: %q", call.Argv)
		}
	}
}

func TestStreamCacheWaitsForTheRepositoryCacheToBeReady(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	body := cacheTar(t, cacheOf(t, run.remote))
	served := &fakeCache{body: body, notReady: 2, wide: 1, verified: "Bearer " + testCacheToken}
	url := served.serve(t)
	clock := newTestClock()
	var logged []string
	gitDir := filepath.Join(t.TempDir(), "widgets.git")

	report, err := StreamCache(context.Background(), run, cacheStream(url, clock, func(line string) { logged = append(logged, line) }), gitDir)
	if err != nil {
		t.Fatalf("StreamCache: %v", err)
	}
	if report.Bytes != int64(len(body)) || served.tarAsked != 1 || served.healthAsked != 4 {
		t.Fatalf("StreamCache reported %+v after %d health polls and %d tars, want the tar's %d bytes streamed once after 4 polls", report, served.healthAsked, served.tarAsked, len(body))
	}
	if !strings.HasPrefix(report.VouchMissed, "Bearer *** vouched for, ") {
		t.Errorf("StreamCache reports the vouched history as %q, want it named with the token scrubbed", report.VouchMissed)
	}
	if want := []time.Duration{CachePoll, CachePoll, CachePoll}; !slices.Equal(clock.waits, want) {
		t.Errorf("StreamCache waited %v between polls, want %v", clock.waits, want)
	}
	if len(served.healthCredentials) != 0 {
		t.Errorf("StreamCache's health polls carried %q, want no credential", served.healthCredentials)
	}
	waiting := "waiting for the repository cache " + url + " to be ready: GET " + url + "/healthz answered "
	if want := []string{waiting + "503 Service Unavailable", waiting + "ready without defaultBranchOnly"}; !slices.Equal(logged, want) {
		t.Errorf("StreamCache logged %q, want each answer that kept it waiting once: %q", logged, want)
	}
	if got, want := strings.TrimSpace(runSetup(t, gitDir, "git", "--git-dir="+gitDir, "rev-parse", "refs/heads/main")), strings.TrimSpace(runSetup(t, gitDir, "git", "--git-dir="+run.remote, "rev-parse", "main")); got != want {
		t.Errorf("the streamed main is %s, want the remote's %s", got, want)
	}
	assertNoGitHubTransfer(t, run)
	for _, call := range run.Calls() {
		if slices.Contains(call.Argv, "index-pack") {
			t.Errorf("StreamCache indexed again a pack the cache streamed its index with: %q", call.Argv)
		}
	}
}

func TestStreamCacheFailsWhenTheRepositoryCacheIsNeverReady(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		url  func(t *testing.T) string
		says string
	}{
		{"a cache answering not ready", func(t *testing.T) string { return (&fakeCache{notReady: 1 << 30}).serve(t) }, "503 Service Unavailable"},
		{"a cache that is never narrowed", func(t *testing.T) string { return (&fakeCache{wide: 1 << 30}).serve(t) }, "answered ready without defaultBranchOnly"},
		{"a cache that does not answer", func(t *testing.T) string { return "http://" + testport.Refused(t) }, "connection refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			url := tc.url(t)
			gitDir := filepath.Join(t.TempDir(), "widgets.git")
			_, err := StreamCache(context.Background(), run, cacheStream(url, newTestClock(), func(string) {}), gitDir)
			if err == nil || !strings.Contains(err.Error(), "the repository cache "+url+" was not ready within "+CacheWaitTimeout.String()) || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("StreamCache = %v, want the wait's failure naming %q", err, tc.says)
			}
			if !errors.Is(err, ErrOutsideVolume) {
				t.Errorf("StreamCache = %v, want a failure outside the volume (ErrOutsideVolume)", err)
			}
			if calls := run.Calls(); len(calls) != 0 {
				t.Errorf("StreamCache ran %+v, want nothing run", calls)
			}
			if _, err := os.Lstat(gitDir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("StreamCache made %s (%v), want nothing written", gitDir, err)
			}
		})
	}
}

func TestStreamCacheRefusesARepositoryCacheItCannotUse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body func(t *testing.T, remote string) []byte
		says string
	}{
		{"an entry leaving the git directory", func(t *testing.T, _ string) []byte {
			return tarOf(t, [2]string{"HEAD", "ref: refs/heads/main\n"}, [2]string{"../x", "escaped\n"})
		}, `the repository cache's tar holds "../x", which is not a path inside the clone's git directory`},
		{"a symbolic link", func(t *testing.T, _ string) []byte { return tarOf(t, [2]string{"refs/heads/main@"}) },
			`the repository cache's tar holds "refs/heads/main", which is neither a regular file nor a directory`},
		{"the cache's configuration", func(t *testing.T, _ string) []byte {
			return tarOf(t, [2]string{"config", "[core]\n\tfsmonitor = true\n"})
		}, `the repository cache's tar holds "config", which is not one of a repository's refs or packs`},
		{"an alternates file", func(t *testing.T, _ string) []byte {
			return tarOf(t, [2]string{"objects/info/alternates", "/elsewhere\n"})
		}, `the repository cache's tar holds "objects/info/alternates", which is not one of a repository's refs or packs`},
		{"a loose object", func(t *testing.T, _ string) []byte {
			return tarOf(t, [2]string{"objects/ab/cdef0123456789abcdef0123456789abcdef01", "x"})
		}, `the repository cache's tar holds "objects/ab/cdef0123456789abcdef0123456789abcdef01", which is not one of a repository's refs or packs`},
		{"a damaged pack index", func(t *testing.T, remote string) []byte { return cacheTar(t, damagedIndexOf(t, remote)) },
			"which does not verify"},
		{"an index of another pack", func(t *testing.T, remote string) []byte { return cacheTar(t, foreignIndexOf(t, remote)) },
			"not this one"},
		{"a pack with a damaged object", func(t *testing.T, remote string) []byte { return cacheTar(t, corruptCacheOf(t, remote)) },
			"which does not verify"},
		{"a history missing an object", func(t *testing.T, remote string) []byte { return cacheTar(t, incompleteCacheOf(t, remote)) },
			"the repository cache's history is not whole"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			pushRemoteBranch(t, run.remote, "main", "history.txt")
			url := (&fakeCache{body: tc.body(t, run.remote)}).serve(t)
			clock := newTestClock()

			clone, err := fillIssueClone(t, run, clock, issuePodRemote(t, staticToken(testInstallationToken), url, clock, func(string) {}))
			if err == nil || !strings.Contains(err.Error(), "fill the clone from the repository cache "+url+": ") || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("the fill = %v, want the cache refused naming %q", err, tc.says)
			}
			if errors.Is(err, ErrOutsideVolume) {
				t.Errorf("the fill = %v, want a failure of what the cache streamed, not one outside the volume (ErrOutsideVolume)", err)
			}
			var reached [][]string
			for _, call := range run.Calls() {
				if slices.Contains(call.Argv, GitHubURL(ghrepo.MustParse("acme/widgets"))) {
					reached = append(reached, call.Argv)
				}
			}
			if len(reached) != 1 || !slices.Contains(reached[0], "ls-remote") {
				t.Errorf("the fill reached GitHub with %q, want its read of the object format alone", reached)
			}
			if entries, err := os.ReadDir(filepath.Dir(clone)); err != nil || len(entries) != 0 {
				t.Errorf("the fill left %v (%v) where the clone goes, want nothing", entries, err)
			}
		})
	}
}

func TestStreamCacheTakesNothingFromAnotherRepositorysCache(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		cache  *fakeCache
		token  string
		says   string
		health int
		tars   int
	}{
		{"a cache that refuses the token", &fakeCache{}, "another-cache's-token", "/tar answered 401 Unauthorized", 1, 1},
		{"a cache whose health names another repository", &fakeCache{repo: "acme/gadgets"}, testCacheToken,
			"is the repository cache of acme/gadgets, not of acme/widgets", 1, 0},
		{"a cache whose tar names another repository", &fakeCache{tarRepo: "acme/gadgets"}, testCacheToken,
			"is the repository cache of acme/gadgets, not of acme/widgets", 1, 1},
		{"a cache that names no repository", &fakeCache{tarRepo: " "}, testCacheToken,
			`is the repository cache of "", not of acme/widgets`, 1, 1},
		{"a cache that names the token as its repository", &fakeCache{tarRepo: "Bearer " + testCacheToken}, testCacheToken,
			"is the repository cache of Bearer ***, not of acme/widgets", 1, 1},
		{"a cache whose refusal repeats the token", &fakeCache{refusal: "Bearer " + testCacheToken}, testCacheToken,
			"/tar answered 403 Bearer ***", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			tc.cache.body = cacheTar(t, cacheOf(t, run.remote))
			url := tc.cache.serve(t)
			clock := newTestClock()
			stream := cacheStream(url, clock, func(string) {})
			stream.Token = tc.token
			gitDir := filepath.Join(t.TempDir(), "widgets.git")

			report, err := StreamCache(context.Background(), run, stream, gitDir)
			if err == nil || !strings.Contains(err.Error(), url) || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("StreamCache = %v, want a refusal naming %q", err, tc.says)
			}
			if said := report.TarReason + "\n" + err.Error(); strings.Contains(said, tc.token) {
				t.Errorf("StreamCache reports %q, which carries the token it sent", said)
			}
			if !errors.Is(err, ErrOutsideVolume) {
				t.Errorf("StreamCache = %v, want a refusal outside the volume (ErrOutsideVolume)", err)
			}
			if tc.cache.healthAsked != tc.health || tc.cache.tarAsked != tc.tars || len(clock.waits) != 0 {
				t.Errorf("StreamCache asked /healthz %d and /tar %d times and waited %v, want %d, %d and no wait", tc.cache.healthAsked, tc.cache.tarAsked, clock.waits, tc.health, tc.tars)
			}
			if packs, err := os.ReadDir(filepath.Join(gitDir, "objects", "pack")); (err != nil && !errors.Is(err, os.ErrNotExist)) || len(packs) != 0 {
				t.Errorf("StreamCache unpacked %v (%v), want nothing", packs, err)
			}
			assertNoGitHubTransfer(t, run)
		})
	}

	served := &fakeCache{}
	stream := cacheStream(served.serve(t), newTestClock(), func(string) {})
	stream.Token = ""
	_, err := StreamCache(context.Background(), newLocalRunner(t), stream, filepath.Join(t.TempDir(), "widgets.git"))
	if err == nil || err.Error() != "workspace repository cache token is required" {
		t.Fatalf("StreamCache with a cache and no token = %v", err)
	}
	if !errors.Is(err, ErrOutsideVolume) {
		t.Errorf("StreamCache with a cache and no token = %v, want a refusal outside the volume (ErrOutsideVolume)", err)
	}
	if served.healthAsked+served.tarAsked != 0 {
		t.Errorf("StreamCache with no token asked the cache %d times, want none", served.healthAsked+served.tarAsked)
	}
}

func TestStreamCacheChecksPacksUnderLiteralRoots(t *testing.T) {
	t.Parallel()
	for _, rootCase := range literalRootCases {
		t.Run(rootCase.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name string
				body func(*testing.T, string) []byte
				says string
			}{
				{"damaged pack", func(t *testing.T, remote string) []byte { return cacheTar(t, corruptCacheOf(t, remote)) }, "which does not verify"},
				{"damaged index", func(t *testing.T, remote string) []byte { return cacheTar(t, damagedIndexOf(t, remote)) }, "which does not verify"},
				{"no packs but a missing history", func(t *testing.T, remote string) []byte {
					head := strings.TrimSpace(runSetup(t, remote, "git", "--git-dir="+remote, "rev-parse", "main"))
					return tarOf(t, [2]string{"HEAD", "ref: refs/heads/main\n"}, [2]string{"refs/heads/main", head + "\n"})
				}, "the repository cache's history is not whole"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					run := newLocalRunner(t)
					root, sibling := literalRootDirs(t, rootCase.root, rootCase.sibling)
					if sibling != "" {
						runSetup(t, sibling, "git", "clone", "--bare", "--quiet", "--no-local", run.remote, filepath.Join(sibling, "widgets.git"))
					}
					body := tc.body(t, run.remote)
					gitDir := filepath.Join(root, "widgets.git")
					_, err := StreamCache(context.Background(), run, cacheStream((&fakeCache{body: body}).serve(t), newTestClock(), func(string) {}), gitDir)
					if err == nil || !strings.Contains(err.Error(), tc.says) {
						t.Fatalf("StreamCache = %v, want %q", err, tc.says)
					}
				})
			}
		})
	}
}

func TestAPackWithoutItsIndexIsIndexedInThePod(t *testing.T) {
	t.Parallel()
	for _, tc := range literalRootCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			cache := cacheOf(t, run.remote)
			if err := os.Remove(strings.TrimSuffix(packOf(t, cache), ".pack") + ".idx"); err != nil {
				t.Fatal(err)
			}
			root, sibling := literalRootDirs(t, tc.root, tc.sibling)
			if sibling != "" {
				runSetup(t, sibling, "git", "clone", "--bare", "--quiet", "--no-local", run.remote, filepath.Join(sibling, "widgets.git"))
			}
			gitDir := filepath.Join(root, "widgets.git")
			if _, err := StreamCache(context.Background(), run, cacheStream((&fakeCache{body: cacheTar(t, cache)}).serve(t), newTestClock(), func(string) {}), gitDir); err != nil {
				t.Fatalf("StreamCache: %v", err)
			}
			indexed := 0
			for _, call := range run.Calls() {
				if slices.Contains(call.Argv, "index-pack") {
					indexed++
				}
			}
			if indexed != 1 {
				t.Errorf("StreamCache indexed %d packs, want the one the cache streamed without its index", indexed)
			}
			runSetup(t, gitDir, "git", "--git-dir="+gitDir, "fsck", "--connectivity-only")
		})
	}
}

func TestTheFillGivesTheCachesVerificationAndTheDeltaTheirOwnBounds(t *testing.T) {
	t.Parallel()
	polls := func(d time.Duration) int { return int(d / CachePoll) }
	for _, tc := range []struct {
		name     string
		notReady int
		bucket   bool
		took     map[string]time.Duration
		timeouts map[string][]time.Duration
		fails    string
		elapsed  time.Duration
		reason   string
	}{
		{
			name: "a cache ready 35 minutes in", notReady: polls(35 * time.Minute),
			took:     map[string]time.Duration{"fsck": 25 * time.Minute},
			timeouts: map[string][]time.Duration{"fsck": {FetchTimeout}, "fetch": {FetchTimeout}, "jj git init": {CloneTimeout}},
			elapsed:  35*time.Minute + 25*time.Minute,
			reason:   reasonNotServed,
		},
		{
			name: "a history that takes the whole first bound to check", notReady: polls(CacheWaitTimeout) - 1,
			took:     map[string]time.Duration{"fsck": FetchTimeout},
			timeouts: map[string][]time.Duration{"fsck": {FetchTimeout}, "fetch": {FetchTimeout}, "jj git init": {CloneTimeout}},
			elapsed:  CacheWaitTimeout - CachePoll + FetchTimeout,
			reason:   reasonNotServed,
		},
		{
			name: "a bucket attempt that runs its whole bound, then a tar history that takes its whole own", notReady: polls(CacheWaitTimeout) - 1, bucket: true,
			took:     map[string]time.Duration{"bucket fsck": BucketFetchTimeout + time.Second, "fsck": FetchTimeout},
			timeouts: map[string][]time.Duration{"bucket fsck": {BucketFetchTimeout}, "fsck": {FetchTimeout}, "fetch": {FetchTimeout}, "jj git init": {CloneTimeout}},
			elapsed:  CacheWaitTimeout - CachePoll + BucketFetchTimeout + FetchTimeout,
			reason:   reasonGit,
		},
		{
			name: "a pack whose indexing takes the whole first bound", notReady: 0,
			took:     map[string]time.Duration{"index-pack": FetchTimeout},
			timeouts: map[string][]time.Duration{"index-pack": {FetchTimeout}},
			fails:    "the cache stream's " + FetchTimeout.String() + " bound ran out before checking the repository cache's history is whole",
			elapsed:  FetchTimeout,
		},
		{
			name: "a delta that takes its whole own bound", notReady: 0,
			took:     map[string]time.Duration{"fetch": FetchTimeout},
			timeouts: map[string][]time.Duration{"fsck": {FetchTimeout}, "fetch": {FetchTimeout}, "jj git init": {CloneTimeout}},
			elapsed:  FetchTimeout,
			reason:   reasonNotServed,
		},
		{
			name: "a Jujutsu import that outlives its bound", notReady: 0,
			took:     map[string]time.Duration{"jj git init": CloneTimeout + time.Minute},
			timeouts: map[string][]time.Duration{"fsck": {FetchTimeout}, "fetch": {FetchTimeout}, "jj git init": {CloneTimeout}},
			fails:    "command timed out: jj git init",
			elapsed:  CloneTimeout,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			pushRemoteBranch(t, run.remote, "legion/WIDGETS-42", "issue.txt")
			clock := newTestClock()
			start := clock.Now()
			cache := cacheOf(t, run.remote)
			if _, indexes := tc.took["index-pack"]; indexes {
				if err := os.Remove(strings.TrimSuffix(packOf(t, cache), ".pack") + ".idx"); err != nil {
					t.Fatal(err)
				}
			}
			step, url := fillStep, ""
			if tc.bucket {
				step, url = bucketFirst(fillStep), newPacksCache(t, cache, tc.notReady).serve(t, "")
			} else {
				url = (&fakeCache{body: cacheTar(t, cache), notReady: tc.notReady}).serve(t)
			}
			slow := &slowSteps{recordingRunner: run, clock: clock, step: step, took: tc.took, timeouts: map[string][]time.Duration{}}
			var logged []string

			clone, err := fillIssueClone(t, slow, clock, issuePodRemote(t, staticToken(testInstallationToken), url, clock, func(line string) { logged = append(logged, line) }))
			if tc.fails == "" && err != nil {
				t.Fatalf("the fill: %v", err)
			}
			if tc.fails != "" && (err == nil || !strings.Contains(err.Error(), tc.fails)) {
				t.Fatalf("the fill = %v; want it failed: %q", err, tc.fails)
			}
			if tc.fails == "" && !slices.ContainsFunc(logged, func(line string) bool { return strings.HasPrefix(line, "source=/tar reason="+tc.reason) }) {
				t.Errorf("the fill logged %q, want /tar as its source because %q", logged, tc.reason)
			}
			if !maps.EqualFunc(slow.timeouts, tc.timeouts, slices.Equal[[]time.Duration]) {
				t.Errorf("the fill's commands were given %v, want %v: each stage's own bound, from when it began", slow.timeouts, tc.timeouts)
			}
			if elapsed := clock.Now().Sub(start); elapsed != tc.elapsed || elapsed > FetchBudget+CloneTimeout {
				t.Errorf("the fill ran %s, want %s, within FetchBudget %s and the Jujutsu steps' CloneTimeout", elapsed, tc.elapsed, FetchBudget)
			}
			if tc.fails != "" {
				if entries, err := os.ReadDir(filepath.Dir(clone)); err != nil || len(entries) != 0 {
					t.Errorf("the failed fill left %v (%v) where the clone goes, want nothing", entries, err)
				}
			} else if _, err := os.Stat(filepath.Join(clone, ".jj")); err != nil {
				t.Errorf("the fill left no clone: %v", err)
			}
		})
	}
}

type slowSteps struct {
	*recordingRunner
	clock    *testClock
	step     func(argv []string) string
	took     map[string]time.Duration
	timeouts map[string][]time.Duration
}

func (r *slowSteps) Run(ctx context.Context, command Command) (Result, error) {
	step := r.step(command.Argv)
	if step == "" {
		return r.recordingRunner.Run(ctx, command)
	}
	r.timeouts[step] = append(r.timeouts[step], command.Timeout)
	took := r.took[step]
	if command.Timeout < took {
		r.clock.advance(command.Timeout)
		return Result{ExitCode: -1, TimedOut: true}, nil
	}
	r.clock.advance(took)
	return r.recordingRunner.Run(ctx, command)
}

func bucketFirst(step func(argv []string) string) func(argv []string) string {
	checked := false
	return func(argv []string) string {
		named := step(argv)
		if named == "fsck" && !checked {
			checked = true
			return "bucket fsck"
		}
		return named
	}
}

func fillStep(argv []string) string {
	switch {
	case slices.Contains(argv, "index-pack"):
		return "index-pack"
	case slices.Contains(argv, "fsck"):
		return "fsck"
	case argv[0] == "git" && slices.Contains(argv, "fetch"):
		return "fetch"
	case commandWith(argv, "jj", "git", "init"):
		return "jj git init"
	}
	return ""
}

func TestTheCachesAndTheFillsGitMapPacksInSmallWindows(t *testing.T) {
	t.Parallel()
	windows := map[string]string{}
	for _, setting := range packWindows {
		windows[strings.ToLower(setting[0])] = setting[1]
	}
	callerPairs := []string{
		"-c", "pack.threads=1", "-c", "pack.windowMemory=256m", "-c", "pack.deltaCacheSize=64m",
		"-c", "core.deltaBaseCacheLimit=64m", "-c", "core.packedGitLimit=512m", "-c", "core.packedGitWindowSize=64m",
		"-c", "repack.writeBitmaps=false",
	}
	callerWins := map[string]string{"core.packedgitwindowsize": "64m", "core.packedgitlimit": "512m", "pack.windowmemory": "256m", "core.deltabasecachelimit": "64m"}
	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, run *recordingRunner) func() error
	}{
		{"the fill from the repository cache", func(t *testing.T, run *recordingRunner) func() error {
			cache := cacheOf(t, run.remote)
			if err := os.Remove(strings.TrimSuffix(packOf(t, cache), ".pack") + ".idx"); err != nil {
				t.Fatal(err)
			}
			url := (&fakeCache{body: cacheTar(t, cache)}).serve(t)
			pushRemoteBranch(t, run.remote, "legion/WIDGETS-42", "newer.txt")
			clock := newTestClock()
			source := issuePodRemote(t, staticToken(testInstallationToken), url, clock, func(string) {})
			return func() error { _, err := fillIssueClone(t, run, clock, source); return err }
		}},
		{"the cache's Fetch from GitHub", func(t *testing.T, run *recordingRunner) func() error {
			req := fetchRequest(t)
			return func() error { return Fetch(context.Background(), run, req) }
		}},
		{"the repository cache's own git and its repack", func(t *testing.T, run *recordingRunner) func() error {
			cache := cacheOf(t, run.remote)
			return func() error {
				if _, err := CacheGit(context.Background(), run, cache, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); err != nil {
					return err
				}
				_, err := CacheGitWithin(context.Background(), run, cache, testTimeout, append(slices.Clone(callerPairs), "repack", "-a", "-d", "--quiet")...)
				return err
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			start := tc.prepare(t, run)
			sink := recordPackWindows(t, run)
			if err := start(); err != nil {
				t.Fatalf("the gits under test: %v", err)
			}
			body, err := os.ReadFile(sink)
			if err != nil {
				t.Fatalf("the recording git recorded nothing: %v", err)
			}
			recorded := strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
			held := 0
			for _, line := range recorded {
				argv, record, _ := strings.Cut(line, "\t")
				subcommand, reads, _ := strings.Cut(record, ";")
				if !strings.HasPrefix(argv, strings.Join(isolatedGit[1:], " ")) && slices.Contains([]string{"init", "config"}, subcommand) {
					continue
				}
				held++
				want := windows
				if subcommand == "repack" {
					want = callerWins
				}
				got := map[string]string{}
				for read := range strings.SplitSeq(reads, ";") {
					if read == "" {
						continue
					}
					scope, setting, _ := strings.Cut(read, " ")
					if scope != "command" {
						t.Errorf("git %s read %s from the %s scope, want the command scope alone", argv, setting, scope)
					}
					key, value, _ := strings.Cut(setting, " ")
					got[key] = value
				}
				if !maps.Equal(got, want) {
					t.Errorf("git %s reads the pack settings as %v, want %v", argv, got, want)
				}
			}
			started := 0
			for _, call := range run.Calls() {
				if call.Argv[0] == "git" {
					started++
				}
			}
			if started == 0 || held == 0 || len(recorded) != started {
				t.Errorf("the recording git ran %d times, %d of them held to the windows, for the %d gits the runner started", len(recorded), held, started)
			}
		})
	}
}

func recordPackWindows(t *testing.T, run *recordingRunner) string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin, sink := t.TempDir(), filepath.Join(t.TempDir(), "record")
	keys := make([]string, 0, len(packWindows))
	for _, setting := range packWindows {
		keys = append(keys, regexp.QuoteMeta(strings.ToLower(setting[0])))
	}
	script := "#!/bin/sh\n" +
		"scoped() {\n" +
		"  n=$# ahead=1\n" +
		"  while [ \"$n\" -gt 0 ]; do\n" +
		"    arg=$1; shift; n=$((n - 1))\n" +
		"    if [ -n \"$ahead\" ] && [ \"$arg\" = -c ] && [ \"$n\" -gt 0 ]; then\n" +
		"      set -- \"$@\" -c \"$1\"; shift; n=$((n - 1))\n" +
		"    elif [ -n \"$ahead\" ] && [ \"${arg#--git-dir=}\" != \"$arg\" ]; then\n" +
		"      set -- \"$@\" \"$arg\"\n" +
		"    else\n" +
		"      if [ -n \"$ahead\" ]; then printf '%s\\n' \"$arg\"; fi\n" +
		"      ahead=\n" +
		"    fi\n" +
		"  done\n" +
		"  " + shellprefix.Literal(realGit) + " \"$@\" config --show-scope --get-regexp '^(" + strings.Join(keys, "|") + ")$'\n" +
		"}\n" +
		"record=$(scoped \"$@\" | tr '\\t\\n' ' ;')\n" +
		"printf '%s\\t%s\\n' \"$*\" \"$record\" >> " + shellprefix.Literal(sink) + "\n" +
		"exec " + shellprefix.Literal(realGit) + " \"$@\"\n"
	if err := execfile.Write(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	run.tools = testTools(t)
	run.tools["git"] = fileTransportWrapper(t, t.TempDir(), "git", filepath.Join(bin, "git"))
	return sink
}
