package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestCallerBudgetRejectsAnUnusableSuppliedDeadline(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	for _, written := range []string{"word", "-1", "99999999999999999999", strconv.FormatInt(now.UnixMilli(), 10), strconv.FormatInt(now.Add(-time.Second).UnixMilli(), 10)} {
		t.Run(written, func(t *testing.T) {
			t.Parallel()
			_, given, err := ghCallerBudget(map[string]string{ghDeadlineVar: written}, now)
			if !given || err == nil {
				t.Fatalf("supplied deadline %q: given=%v, error=%v", written, given, err)
			}
		})
	}
	future := now.Add(time.Minute)
	deadline, given, err := ghCallerBudget(map[string]string{ghDeadlineVar: strconv.FormatInt(future.UnixMilli(), 10)}, now)
	if err != nil || !given || !deadline.Equal(future) {
		t.Fatalf("live budget = %v, %v, %v; want %v", deadline, given, err, future)
	}
	_, given, err = ghCallerBudget(map[string]string{}, now)
	if given || err != nil {
		t.Fatalf("no supplied budget: given=%v, error=%v", given, err)
	}
}

func TestCooperativeReadRefusesBeforeStartingAChild(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithDeadline(context.Background(), time.Unix(1, 0))
	defer cancel()
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	err := ghroute.RunWaited(ghroute.Cooperative(ctx), "the local read", cmd)
	var notStarted *ghroute.NotStarted
	if !errors.As(err, &notStarted) || !errors.Is(notStarted.Cause, context.DeadlineExceeded) || cmd.Process != nil {
		t.Fatalf("expired read: error=%v, process=%v", err, cmd.Process)
	}
	if !strings.Contains(err.Error(), "deadline passed before the local read could start") {
		t.Fatalf("expired read refusal = %q", err)
	}
	stopped, stop := context.WithCancelCause(context.Background())
	stop(errors.New("interrupt signal received"))
	cmd = exec.Command("/bin/sh", "-c", "exit 0")
	cmd.Dir = t.TempDir()
	err = ghroute.RunWaited(ghroute.Cooperative(stopped), "the local read", cmd)
	if !errors.As(err, &notStarted) || !strings.Contains(err.Error(), "stopped (interrupt signal received) before the local read could start") || cmd.Process != nil {
		t.Fatalf("stopped read: error=%v, process=%v", err, cmd.Process)
	}
}

func TestCooperativeReadWaitsForItsStartedChildAfterTheDeadline(t *testing.T) {
	t.Parallel()
	input, send, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer send.Close()
	output, receive, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	defer receive.Close()
	deadline := newPassedDeadline()
	defer deadline.pass()
	cmd := exec.Command("/bin/sh", "-c", `printf 'ready\n'; IFS= read -r answer; printf '%s\n' "$answer"`)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = input, receive, io.Discard
	cmd.WaitDelay = procgroup.WaitDelayNow()
	ended := make(chan error, 1)
	go func() { ended <- ghroute.RunWaited(ghroute.Cooperative(deadline), "the local read", cmd) }()
	reader := bufio.NewReader(output)
	var line string
	testwait.Returns(t, "the child to announce it started", func() { line, err = reader.ReadString('\n') })
	if err != nil || line != "ready\n" {
		t.Fatalf("child ready = %q, %v", line, err)
	}
	deadline.pass()
	if _, err := fmt.Fprintln(send, "complete answer"); err != nil {
		t.Fatal(err)
	}
	testwait.Returns(t, "the child to print its complete answer", func() { line, err = reader.ReadString('\n') })
	if err != nil || line != "complete answer\n" {
		t.Fatalf("child answer = %q, %v", line, err)
	}
	if err := testwait.Receive(t, "the already-started child to answer normally", ended); err != nil {
		t.Fatal(err)
	}
	if cmd.ProcessState == nil || !cmd.ProcessState.Exited() {
		t.Fatalf("the read returned before its child ended: %v", cmd.ProcessState)
	}
	if cmd.SysProcAttr != nil || cmd.Cancel != nil || !reflect.ValueOf(cmd).Elem().FieldByName("ctx").IsNil() {
		t.Fatalf("cooperative child gained process control: attributes=%v cancel=%v", cmd.SysProcAttr, cmd.Cancel != nil)
	}
}

func standInWaitingForRelease(t *testing.T, dir, name, answer string) (started, release string) {
	t.Helper()
	releaseDir := t.TempDir()
	started, release = filepath.Join(t.TempDir(), name+".started"), filepath.Join(releaseDir, name+".release")
	t.Cleanup(func() {
		if err := os.WriteFile(release, nil, 0o600); err != nil {
			t.Error(err)
		}
		if pid, ok := standInPID(started); ok {
			testwait.Eventually(t, "the released stand-in "+name+" to exit before deleting its files", func() bool {
				return !standInRuns(pid, filepath.Join(dir, name))
			})
		}
	})
	script := "#!/bin/sh\nprintf '%s\\n' $$ > " + shellprefix.Literal(started) +
		"\nwhile [ ! -e " + shellprefix.Literal(release) + " ] && [ -d " + shellprefix.Literal(releaseDir) + " ]; do sleep 0.05; done\nprintf '%s' " + shellprefix.Literal(answer) + "\n"
	if err := execfile.Write(filepath.Join(dir, name), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return started, release
}

func TestCooperativeLocalReadsAnswerAfterTheDeadlinePassedWhileTheyRan(t *testing.T) {
	// Not parallel: t.Setenv changes PATH for the stand-in git and gh.
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, tc := range []struct {
		name, program, answer string
		read                  func(context.Context) error
		nextRefused           bool
	}{
		{"the remotes read consumes its answer and refuses the configuration read", "git", "", func(ctx context.Context) error {
			_, err := ghroute.ReadGitRemotes(ctx, os.Environ())
			return err
		}, true},
		{"the branch read", "git", "refs/heads/main\n", func(ctx context.Context) error {
			branch, err := ghroute.ReadGitBranch(ctx, os.Environ())
			if err == nil && branch != "main" {
				err = fmt.Errorf("branch %q", branch)
			}
			return err
		}, false},
		{"the configuration read", "git", "", func(ctx context.Context) error { return ghRepoGitConfigRefusal(ctx, os.Environ()) }, false},
		{"the help read", "gh", "Usage: gh api <endpoint> [flags]\n", func(ctx context.Context) error {
			_, err := ghroute.ReadHelp(ctx, filepath.Join(bin, "gh"), os.Environ(), []string{"api"})
			return err
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started, release := standInWaitingForRelease(t, bin, tc.program, tc.answer)
			deadline := newPassedDeadline()
			defer deadline.pass()
			answered := make(chan error, 1)
			joined := false
			t.Cleanup(func() {
				_ = os.WriteFile(release, nil, 0o600)
				if !joined {
					testwait.Receive(t, "the released local read to join before deleting its files", answered)
				}
			})
			go func() { answered <- tc.read(ghroute.Cooperative(deadline)) }()
			var pidText []byte
			testwait.Eventually(t, "the stand-in "+tc.program+" to start", func() bool {
				pidText, _ = os.ReadFile(started)
				return strings.TrimSpace(string(pidText)) != ""
			})
			pid, parseErr := strconv.Atoi(strings.TrimSpace(string(pidText)))
			if parseErr != nil {
				t.Fatal(parseErr)
			}
			if group, err := syscall.Getpgid(pid); err != nil || group != syscall.Getpgrp() {
				t.Fatalf("cooperative %s process group = %d, %v; want the caller's %d", tc.program, group, err, syscall.Getpgrp())
			}
			deadline.pass()
			if err := os.WriteFile(release, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			err := testwait.Receive(t, tc.name+" whose deadline passed while its child ran", answered)
			joined = true
			if tc.nextRefused {
				var notStarted *ghroute.NotStarted
				if !errors.As(err, &notStarted) || notStarted.What != "git config" {
					t.Fatalf("%s = %v, want the next read refused before git config starts", tc.name, err)
				}
			} else if err != nil {
				t.Fatalf("%s = %v, want the child's own answer", tc.name, err)
			}
		})
	}
}

func TestCooperativeBranchReadRefusesWithoutStartingGitOnceTheDeadlinePassed(t *testing.T) {
	// Not parallel: t.Setenv changes PATH for the stand-in git.
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	started, release := standInWaitingForRelease(t, bin, "git", "refs/heads/main\n")
	deadline := newPassedDeadline()
	deadline.pass()
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	answered := make(chan error, 1)
	go func() {
		_, err := ghroute.ReadGitBranch(ghroute.Cooperative(deadline), os.Environ())
		answered <- err
	}()
	err := testwait.Receive(t, "the expired branch read to refuse", answered)
	if !errors.As(err, new(*ghroute.NotStarted)) {
		t.Fatalf("branch read after the deadline = %v, want the not-started refusal", err)
	}
	if _, statErr := os.Stat(started); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("git started after the deadline had passed: %v", statErr)
	}
}

func TestRelayBaseContextCarriesTheCallersDeadline(t *testing.T) {
	t.Parallel()
	free, cancel := ghRelayBase(time.Time{})
	defer cancel()
	if _, ok := free.Deadline(); ok {
		t.Fatal("a relay with no budget has a deadline")
	}
	budget := time.Now().Add(time.Hour)
	bounded, cancel := ghRelayBase(budget)
	defer cancel()
	if got, ok := bounded.Deadline(); !ok || !got.Equal(budget) {
		t.Fatalf("relay deadline = %v, %v; want %v", got, ok, budget)
	}
}

func TestRelayReportsOnlyAResponseItsBudgetCut(t *testing.T) {
	t.Parallel()
	deadline := time.Unix(1, 0)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	read := httptest.NewRequest("GET", "https://api.github.com/repos/example/project", nil).WithContext(ctx)
	relays := &ghRelays{deadline: deadline}
	relays.noteSpent(read, true)
	if len(relays.failures) != 0 {
		t.Fatalf("an answered request was reported as cut: %v", relays.failures)
	}
	relays.noteSpent(read, false)
	relays.noteSpent(read, false)
	if len(relays.failures) != 1 || !strings.Contains(relays.failures[0], "answer is incomplete") || strings.Contains(relays.failures[0], "write") {
		t.Fatalf("cut read reports = %v", relays.failures)
	}
	for _, tc := range []struct {
		method, path, description string
	}{
		{"HEAD", "/repos/example/project", "a read"},
		{"POST", "/graphql", "a GraphQL request; if it was a mutation it may or may not have taken effect"},
		{"POST", "/repos/example/project/issues", "a write"},
		{"PATCH", "/repos/example/project/issues/1", "a write"},
	} {
		request := httptest.NewRequest(tc.method, "https://api.github.com"+tc.path, nil).WithContext(ctx)
		relays = &ghRelays{deadline: deadline}
		relays.noteSpent(request, false)
		if len(relays.failures) != 1 || !strings.Contains(relays.failures[0], tc.description) {
			t.Fatalf("cut %s %s reports = %v, want %q", tc.method, tc.path, relays.failures, tc.description)
		}
	}
	cancelled, stop := context.WithCancel(context.Background())
	stop()
	relays = &ghRelays{deadline: time.Now().Add(time.Hour)}
	relays.noteSpent(read.WithContext(cancelled), false)
	if len(relays.failures) != 0 {
		t.Fatalf("a cancelled request was reported as a spent budget: %v", relays.failures)
	}
	relays = &ghRelays{deadline: deadline}
	relays.noteSpent(read.WithContext(cancelled), false)
	if len(relays.failures) != 1 {
		t.Fatalf("cancellation without observed earlier provenance hid an incomplete answer at the deadline: %v", relays.failures)
	}
}

func TestRelayChildUsesTheCallersDeadline(t *testing.T) {
	t.Parallel()
	relays := ghCallForTest(t, nil).relays
	relays.deadline = time.Now().Add(time.Hour)
	if _, err := relays.child(nil, ghKindRun); err != nil {
		t.Fatal(err)
	}
	ctx := relays.children[0].server.BaseContext(nil)
	if got, ok := ctx.Deadline(); !ok || !got.Equal(relays.deadline) {
		t.Fatalf("child relay deadline = %v, %v; want %v", got, ok, relays.deadline)
	}
}

func TestRelayHandlerReportsTheRequestItsBudgetCut(t *testing.T) {
	t.Parallel()
	for _, bodyStarted := range []bool{false, true} {
		t.Run(fmt.Sprintf("body-started=%t", bodyStarted), func(t *testing.T) {
			t.Parallel()
			deadline := newPassedDeadline()
			defer deadline.pass()
			reached := make(chan struct{}, 1)
			upstream, roots := ghRelayUpstream(t, func(w http.ResponseWriter, request *http.Request) {
				if bodyStarted {
					w.Header().Set("Content-Length", "20")
					_, _ = io.WriteString(w, "partial")
					w.(http.Flusher).Flush()
				} else {
					reached <- struct{}{}
				}
				<-request.Context().Done()
			})
			relays, _ := ghRelayPeer(t, roots)
			relays.deadline = time.Now().Add(time.Hour)
			relay := relays.children[0]
			ghRelayRedirectUpstream(relay, upstream)
			request := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/example/project", nil).WithContext(deadline)
			writer := &ghBudgetBodyResponse{ghBudgetDeadlineResponse: ghBudgetResponse(), wrote: reached}
			ended := make(chan any, 1)
			go func() {
				defer func() { ended <- recover() }()
				relay.ServeHTTP(writer, request)
			}()
			testwait.Receive(t, "the relay's request or partial answer to start", reached)
			deadline.pass()
			if cause := testwait.Receive(t, "the cut relay handler to end", ended); cause != http.ErrAbortHandler {
				t.Fatalf("handler ended with %v, want http.ErrAbortHandler", cause)
			}
			if len(relays.failures) != 1 || !strings.Contains(relays.failures[0], ghDeadlineVar) {
				t.Fatalf("cut handler reports = %v, want one spent-budget report", relays.failures)
			}
		})
	}
}

type ghBudgetBodyResponse struct {
	*ghBudgetDeadlineResponse
	wrote chan<- struct{}
}

func (w *ghBudgetBodyResponse) Write(p []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(p)
	select {
	case w.wrote <- struct{}{}:
	default:
	}
	return n, err
}

func TestRelayHandlerDoesNotReportAnAnswerCompletedBeforeFinalization(t *testing.T) {
	t.Parallel()
	deadline := newPassedDeadline()
	defer deadline.pass()
	upstream, roots := ghRelayUpstream(t, func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Content-Length", "15")
		w.Header().Set("ETag", ghRelayETag)
		_, _ = io.WriteString(w, "complete answer")
	})
	relays, _ := ghRelayPeer(t, roots)
	relays.deadline = time.Now().Add(time.Hour)
	cache := ghCacheBoundary(t)
	cache.finalizeContext = func(parent context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
		deadline.pass()
		return context.WithTimeout(parent, bound)
	}
	relays.cache = cache
	relay := relays.children[0]
	ghRelayRedirectUpstream(relay, upstream)
	request := ghCacheBoundaryRequest(t, "/repos/acme/widgets/complete").WithContext(deadline)
	writer := ghBudgetResponse()
	relay.ServeHTTP(writer, request)
	if deadline.Err() == nil {
		t.Fatal("the answer never reached cache finalization")
	}
	if writer.Body.String() != "complete answer" || len(relays.failures) != 0 {
		t.Fatalf("completed answer = %q, reports = %v", writer.Body.String(), relays.failures)
	}
}

func TestRelayJournalSettlementDoesNotReportAnAnsweredRequest(t *testing.T) {
	t.Parallel()
	for _, recovered := range []bool{false, true} {
		t.Run(fmt.Sprintf("recovered=%t", recovered), func(t *testing.T) {
			t.Parallel()
			deadline := newPassedDeadline()
			defer deadline.pass()
			owners, _ := gitCredentialBundle(t)
			call := ghCallForTest(t, map[string]string{
				"DISPATCH_HOST":        "omp",
				"DISPATCH_SESSION_ID":  "budget-journal",
				"XDG_STATE_HOME":       t.TempDir(),
				"LEGION_GH_OWNERS_DIR": owners,
			})
			relays := call.relays
			relays.deadline = time.Now().Add(time.Hour)
			const target = "https://api.github.com/repos/acme/widgets/issues/7/comments"
			const body = `{"body":"a comment"}`
			var marker atomic.Value
			upstream, roots := ghRelayUpstream(t, func(w http.ResponseWriter, request *http.Request) {
				answer := `{"id":42}`
				if recovered {
					shown, _ := marker.Load().(string)
					answer = fmt.Sprintf(`[{"id":42,"body":%q}]`, "a comment"+shown)
				}
				w.Header().Set("Content-Length", strconv.Itoa(len(answer)))
				if !recovered {
					w.WriteHeader(http.StatusCreated)
				}
				_, _ = io.WriteString(w, answer)
			})
			if _, err := relays.child([]string{"SSL_CERT_FILE=" + roots}, ghKindRun); err != nil {
				t.Fatal(err)
			}
			relay := relays.children[0]
			relay.transport.TLSClientConfig.ServerName = "example.com"
			ghRelayRedirectUpstream(relay, upstream)
			if recovered {
				prior := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
				if err := ghRelayReplayable(prior); err != nil {
					t.Fatal(err)
				}
				write := relays.writes.prepare(relay, prior)
				if write == nil {
					t.Fatal("the first attempt was not journaled")
				}
				marker.Store(write.marker())
				write.done()
				now := time.Now().Add(ghKeyedSettle + time.Second)
				relays.writes.now = func() time.Time { return now }
			}
			writer := &ghBudgetFlushedResponse{ghBudgetDeadlineResponse: ghBudgetResponse(), pass: deadline.pass}
			request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body)).WithContext(deadline)
			relay.ServeHTTP(writer, request)
			if writer.Code != http.StatusCreated || !strings.Contains(writer.Body.String(), `"id":42`) || deadline.Err() == nil {
				t.Fatalf("journaled answer = %d %q, deadline = %v", writer.Code, writer.Body.String(), deadline.Err())
			}
			if len(relays.failures) != 0 {
				t.Fatalf("completed journaled answer reported as cut: %v", relays.failures)
			}
			if _, attempts := ghBudgetJournalAttempts(t, relays.writes); len(attempts) != 1 || !attempts[0].Answered {
				t.Fatalf("completed journaled attempts = %+v, want one answered attempt", attempts)
			}
		})
	}
}

type ghBudgetFlushedResponse struct {
	*ghBudgetDeadlineResponse
	pass func()
}

func (w *ghBudgetFlushedResponse) Flush() {
	w.ghBudgetDeadlineResponse.Flush()
	w.pass()
}

func TestRelayReportsOnlyOnceWhenItsBudgetEndsTheJournalLockWait(t *testing.T) {
	t.Parallel()
	deadline := newPassedDeadline()
	defer deadline.pass()
	owners, _ := gitCredentialBundle(t)
	call := ghCallForTest(t, map[string]string{
		"DISPATCH_HOST":        "omp",
		"DISPATCH_SESSION_ID":  "budget-lock",
		"XDG_STATE_HOME":       t.TempDir(),
		"LEGION_GH_OWNERS_DIR": owners,
	})
	relays := call.relays
	relays.deadline = time.Now().Add(time.Hour)
	var stderr bytes.Buffer
	relays.stderr, relays.writes.stderr = &stderr, &stderr
	held := ghHoldRelayLock(t, relays.writes.dir)
	defer held.release()
	tracked := &ghLockWaitContext{Context: deadline, waiting: make(chan struct{})}
	relay := &ghRelay{owner: relays}
	request := httptest.NewRequest(http.MethodPost, "https://api.github.com/repos/acme/widgets/issues/7/comments", strings.NewReader(`{"body":"a comment"}`)).WithContext(tracked)
	ended := make(chan any, 1)
	go func() {
		defer func() { ended <- recover() }()
		relay.ServeHTTP(ghBudgetResponse(), request)
	}()
	testwait.Receive(t, "the write to wait for the journal lock", tracked.waiting)
	deadline.pass()
	if cause := testwait.Receive(t, "the journal lock wait to end with the budget", ended); cause != http.ErrAbortHandler {
		t.Fatalf("handler ended with %v, want http.ErrAbortHandler", cause)
	}
	relays.reportFailures()
	if text := stderr.String(); strings.Count(text, "\n") != 1 || !strings.Contains(text, ghDeadlineVar) {
		t.Fatalf("journal lock deadline printed %q, want one budget line", text)
	}
}

//nolint:paralleltest // it replaces the TLS recorder's curl, stamp directory and bound.
func TestRelaySkipsBothOptionalDiagnosticProbesUnderABudget(t *testing.T) {
	call := ghCallForTest(t, nil)
	curlRecord := filepath.Join(t.TempDir(), "curl-started")
	curl := filepath.Join(t.TempDir(), "curl")
	if err := execfile.Write(curl, []byte("#!/bin/sh\necho started > "+shellprefix.Literal(curlRecord)+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	oldCurl, oldStamps, oldBound := clicmd.TLSTimeoutCurl, clicmd.TLSTimeoutStampDir, clicmd.TLSTimeoutBound
	clicmd.TLSTimeoutCurl, clicmd.TLSTimeoutStampDir, clicmd.TLSTimeoutBound = curl, filepath.Join(t.TempDir(), "stamps"), time.Second
	t.Cleanup(func() {
		clicmd.TLSTimeoutCurl, clicmd.TLSTimeoutStampDir, clicmd.TLSTimeoutBound = oldCurl, oldStamps, oldBound
	})
	relays := call.relays
	relays.deadline = time.Now().Add(time.Hour)
	var stderr bytes.Buffer
	relays.stderr = &stderr
	relay := &ghRelay{owner: relays, kind: ghKindRun}
	request := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/example/project", nil)
	dials := make(chan struct{}, 8)
	tlsServer := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	tlsServer.TLS = &tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
		dials <- struct{}{}
		return nil, errors.New("the optional TLS probe reached its destination")
	}}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	_ = tlsServer.Listener.Close()
	tlsServer.Listener = listener
	tlsServer.StartTLS()
	t.Cleanup(tlsServer.Close)
	request.URL.Host = listener.Addr().String()
	relay.failed(request, errors.New("net/http: TLS handshake timeout"))
	if !strings.Contains(stderr.String(), "neither optional diagnostic probe was run under the caller's cooperative budget") {
		t.Fatalf("budgeted TLS timeout stderr = %q", stderr.String())
	}
	select {
	case <-dials:
		t.Fatal("the optional Go TLS probe reached its destination")
	default:
	}
	if _, err := os.Stat(curlRecord); !os.IsNotExist(err) {
		t.Fatalf("the optional curl probe started: %v", err)
	}
	if _, err := os.Stat(clicmd.TLSTimeoutStampDir); !os.IsNotExist(err) {
		t.Fatalf("the optional diagnostic recorder initialized its stamps: %v", err)
	}
	if len(relays.failures) != 1 || !strings.Contains(relays.failures[0], "net/http: TLS handshake timeout") {
		t.Fatalf("original TLS request failure = %v", relays.failures)
	}
}

type ghBudgetDeadlineResponse struct {
	*httptest.ResponseRecorder
	readDeadline, writeDeadline time.Time
}

func ghBudgetResponse() *ghBudgetDeadlineResponse {
	return &ghBudgetDeadlineResponse{ResponseRecorder: httptest.NewRecorder()}
}

func (w *ghBudgetDeadlineResponse) SetReadDeadline(deadline time.Time) error {
	w.readDeadline = deadline
	return nil
}

func (w *ghBudgetDeadlineResponse) SetWriteDeadline(deadline time.Time) error {
	w.writeDeadline = deadline
	return nil
}

type ghBudgetIOResponse struct {
	*ghBudgetDeadlineResponse
	input, output net.Conn
}

func (w *ghBudgetIOResponse) SetReadDeadline(deadline time.Time) error {
	w.readDeadline = deadline
	if w.input != nil {
		return w.input.SetReadDeadline(deadline)
	}
	return nil
}

func (w *ghBudgetIOResponse) SetWriteDeadline(deadline time.Time) error {
	w.writeDeadline = deadline
	if w.output != nil {
		return w.output.SetWriteDeadline(deadline)
	}
	return nil
}

func (w *ghBudgetIOResponse) Write(body []byte) (int, error) {
	if w.output != nil {
		return w.output.Write(body)
	}
	return w.ghBudgetDeadlineResponse.Write(body)
}

func TestRelayDeadlineEndsABlockedUploadBeforeAnyUpstreamRequest(t *testing.T) {
	t.Parallel()
	input, send := net.Pipe()
	defer input.Close()
	defer send.Close()
	relays := ghCallForTest(t, nil).relays
	relays.deadline = time.Unix(1, 0)
	relay := &ghRelay{owner: relays}
	request := httptest.NewRequest(http.MethodPost, "https://api.github.com/repos/example/project/issues", input)
	request.ContentLength = 32
	writer := &ghBudgetIOResponse{ghBudgetDeadlineResponse: ghBudgetResponse(), input: input}
	ended := make(chan any, 1)
	go func() {
		defer func() { ended <- recover() }()
		relay.ServeHTTP(writer, request)
	}()
	if cause := testwait.Receive(t, "the incoming upload read to end at its deadline", ended); cause != http.ErrAbortHandler {
		t.Fatalf("blocked upload ended with %v, want http.ErrAbortHandler before any transport exists", cause)
	}
	if !writer.readDeadline.Equal(relays.deadline) || !writer.writeDeadline.Equal(relays.deadline) {
		t.Fatalf("upload deadlines = %v, %v; want %v", writer.readDeadline, writer.writeDeadline, relays.deadline)
	}
	if len(relays.failures) == 0 || !strings.Contains(relays.failures[len(relays.failures)-1], ghDeadlineVar) {
		t.Fatalf("blocked upload reports = %v, want spent-budget report", relays.failures)
	}
}

func TestRelayDeadlineEndsABlockedConsumerAfterTheUpstreamAnswers(t *testing.T) {
	t.Parallel()
	upstreamReached := make(chan struct{}, 1)
	upstream, roots := ghRelayUpstream(t, func(w http.ResponseWriter, request *http.Request) {
		upstreamReached <- struct{}{}
		w.Header().Set("Content-Length", "15")
		_, _ = io.WriteString(w, "complete answer")
	})
	relays, _ := ghRelayPeer(t, roots)
	relays.deadline = time.Unix(1, 0)
	relay := relays.children[0]
	ghRelayRedirectUpstream(relay, upstream)
	output, receive := net.Pipe()
	defer output.Close()
	defer receive.Close()
	writer := &ghBudgetIOResponse{ghBudgetDeadlineResponse: ghBudgetResponse(), output: output}
	request := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/example/project", nil).WithContext(testwait.Context(t))
	ended := make(chan any, 1)
	go func() {
		defer func() { ended <- recover() }()
		relay.ServeHTTP(writer, request)
	}()
	testwait.Receive(t, "the upstream to answer before testing the blocked consumer", upstreamReached)
	if cause := testwait.Receive(t, "the downstream response write to end at its deadline", ended); cause != http.ErrAbortHandler {
		t.Fatalf("blocked consumer ended with %v, want http.ErrAbortHandler", cause)
	}
	if !writer.writeDeadline.Equal(relays.deadline) {
		t.Fatalf("consumer write deadline = %v, want %v", writer.writeDeadline, relays.deadline)
	}
	if len(relays.failures) != 1 || !strings.Contains(relays.failures[0], ghDeadlineVar) {
		t.Fatalf("blocked consumer reports = %v, want one spent-budget report", relays.failures)
	}
}

func TestRelayFinalizationKeepsTheOriginalBudgetWithoutAFreshTimeout(t *testing.T) {
	t.Parallel()
	want := time.Unix(1, 0)
	relays := ghCallForTest(t, nil).relays
	relays.setBudget(want)
	ctx, stop := relays.cache.finalizeContext(context.Background(), ghCacheFinalizeBound)
	defer stop()
	if got, _ := ctx.Deadline(); !got.Equal(want) {
		t.Fatalf("cache finalization deadline = %v, want original %v", got, want)
	}
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("cache finalization lost the original deadline: %v", ctx.Err())
	}
}

type ghBudgetFinalFlushResponse struct {
	*ghBudgetDeadlineResponse
	flushed bool
}

func (w *ghBudgetFinalFlushResponse) FlushError() error {
	w.flushed = true
	return os.ErrDeadlineExceeded
}

func TestRelayDoesNotMarkABufferedAnswerCompleteBeforeItsFinalFlush(t *testing.T) {
	t.Parallel()
	upstream, roots := ghRelayUpstream(t, func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Content-Length", "15")
		_, _ = io.WriteString(w, "complete answer")
	})
	relays, _ := ghRelayPeer(t, roots)
	relays.deadline = time.Unix(1, 0)
	relay := relays.children[0]
	ghRelayRedirectUpstream(relay, upstream)
	writer := &ghBudgetFinalFlushResponse{ghBudgetDeadlineResponse: ghBudgetResponse()}
	request := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/example/project", nil)
	ended := make(chan any, 1)
	go func() {
		defer func() { ended <- recover() }()
		relay.ServeHTTP(writer, request)
	}()
	if cause := testwait.Receive(t, "the final buffered write to refuse its failed flush", ended); cause != http.ErrAbortHandler {
		t.Fatalf("final flush ended with %v, want http.ErrAbortHandler", cause)
	}
	if !writer.flushed || len(relays.failures) != 1 || !strings.Contains(relays.failures[0], ghDeadlineVar) {
		t.Fatalf("final flush = %t, reports = %v; want one cut-answer report", writer.flushed, relays.failures)
	}
}

func ghBudgetPeer(t *testing.T, deadline time.Time, handler http.HandlerFunc) (*ghRelays, string) {
	t.Helper()
	upstream, roots := ghRelayUpstream(t, handler)
	_, routed := gitCredentialBundle(t)
	relays := ghCallForTest(t, nil).relays
	relays.setBudget(deadline)
	environ, err := relays.child([]string{"GH_CONFIG_DIR=" + routed, "SSL_CERT_FILE=" + roots}, ghKindRun)
	if err != nil {
		t.Fatal(err)
	}
	relay := relays.children[0]
	relay.transport.TLSClientConfig.ServerName = "example.com"
	ghRelayRedirectUpstream(relay, upstream)
	return relays, envValue(environ, "GH_CONFIG_DIR")
}

func TestRelayBudgetReportsRealBodylessRequests(t *testing.T) {
	t.Parallel()
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodDelete, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			reached := make(chan struct{}, 1)
			relays, config := ghBudgetPeer(t, time.Now().Add(2*time.Second), func(w http.ResponseWriter, request *http.Request) {
				reached <- struct{}{}
				<-request.Context().Done()
			})
			request := httptest.NewRequest(method, "http://api.github.com/repos/example/project", nil)
			_, received := ghRelayStartRequest(t, config, request)
			testwait.Receive(t, "the bodyless request to reach the upstream", reached)
			answer := testwait.Receive(t, "the real relay to end the bodyless request at its budget", received)
			if answer.err == nil {
				t.Fatal("an unanswered request returned complete evidence")
			}
			relays.close()
			if len(relays.failures) != 1 || !strings.Contains(relays.failures[0], ghDeadlineVar) {
				t.Fatalf("bodyless %s reports = %v, want one budget notice", method, relays.failures)
			}
			write := method != http.MethodGet && method != http.MethodHead
			if strings.Contains(relays.failures[0], "may or may not have taken effect") != write {
				t.Fatalf("bodyless %s outcome = %q", method, relays.failures[0])
			}
		})
	}
}

func TestRelayBudgetReportsRealBackgroundReadTimeoutAtTheDeadline(t *testing.T) {
	t.Parallel()
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodDelete, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			relays, _ := ghBudgetPeer(t, time.Unix(1, 0), func(w http.ResponseWriter, request *http.Request) {
				<-request.Context().Done()
			})
			relay := relays.children[0]
			ctxErr := make(chan error, 1)
			observed := make(chan *ghRelayConn, 1)
			closed := make(chan struct{}, 1)
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				defer func() {
					ctxErr <- request.Context().Err()
					observed <- request.Context().Value(ghRelayConnKey{}).(*ghRelayConn)
				}()
				relay.ServeHTTP(w, request)
			}))
			server.Listener = ghRelayListener{Listener: server.Listener}
			server.Config.BaseContext = func(net.Listener) context.Context { return testwait.Context(t) }
			server.Config.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
				return context.WithValue(ctx, ghRelayConnKey{}, conn.(*ghRelayConn))
			}
			server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateClosed {
					closed <- struct{}{}
				}
			}
			server.Start()
			t.Cleanup(server.Close)
			request, err := http.NewRequestWithContext(testwait.Context(t), method, server.URL+"/repos/example/project", nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Host = "api.github.com"
			request.Close = true
			response, err := server.Client().Do(request)
			if response != nil {
				_ = response.Body.Close()
			}
			if err == nil {
				t.Fatal("a read-timeout aborted request returned a response")
			}
			gotErr := testwait.Receive(t, "the background read timeout to cancel the request context", ctxErr)
			conn := testwait.Receive(t, "the relay connection after handler abort", observed)
			testwait.Receive(t, "the aborted server connection to close", closed)
			server.Close()
			if !errors.Is(gotErr, context.Canceled) {
				t.Fatalf("background read timeout context error = %v, want context.Canceled", gotErr)
			}
			conn.mu.Lock()
			cancelled := conn.cancelled
			conn.mu.Unlock()
			if !cancelled.IsZero() {
				t.Fatalf("read deadline timeout was recorded as client cancellation at %v", cancelled)
			}
			if len(relays.failures) != 1 || !strings.Contains(relays.failures[0], ghDeadlineVar) {
				t.Fatalf("background-read-timeout %s reports = %v, want one budget notice", method, relays.failures)
			}
			write := method != http.MethodGet && method != http.MethodHead
			if strings.Contains(relays.failures[0], "may or may not have taken effect") != write {
				t.Fatalf("background-read-timeout %s outcome = %q", method, relays.failures[0])
			}
		})
	}
}

func TestRelayBudgetKeepsEarlierCancellationAndDeliberateCloseProvenance(t *testing.T) {
	t.Parallel()
	for _, closeRelay := range []bool{false, true} {
		t.Run(fmt.Sprintf("relay-close=%t", closeRelay), func(t *testing.T) {
			t.Parallel()
			reached := make(chan struct{}, 1)
			relays, config := ghBudgetPeer(t, time.Now().Add(time.Hour), func(w http.ResponseWriter, request *http.Request) {
				reached <- struct{}{}
				<-request.Context().Done()
			})
			observed := make(chan *http.Request, 1)
			ghRelayWrapHandler(relays.children[0], nil, func(request *http.Request) { observed <- request })
			request := httptest.NewRequest(http.MethodDelete, "http://api.github.com/repos/example/project", nil)
			conn, received := ghRelayStartRequest(t, config, request)
			testwait.Receive(t, "the request to start before the earlier cancellation", reached)
			if closeRelay {
				relays.close()
			} else if err := conn.Close(); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the earlier cancellation to end the downstream read", received)
			original := testwait.Receive(t, "the earlier cancellation to end the handler", observed)
			testwait.Returns(t, "the cancelled server connection to close before inspecting provenance", relays.children[0].conns.Wait)
			observedConn := original.Context().Value(ghRelayConnKey{}).(*ghRelayConn)
			observedConn.mu.Lock()
			original = observedConn.delivery.request
			cancelled := observedConn.cancelled
			observedConn.mu.Unlock()
			if closeRelay {
				relays.deadline = relays.closedAt.Add(time.Nanosecond)
			} else {
				if cancelled.IsZero() {
					t.Fatal("the client cancellation was not observed")
				}
				relays.deadline = cancelled.Add(time.Nanosecond)
			}
			relays.noteSpent(original, false)
			relays.close()
			if len(relays.failures) != 0 {
				t.Fatalf("earlier cancellation was relabelled as budget expiry: %v", relays.failures)
			}
		})
	}
}

type ghBudgetFinalizingConn struct {
	net.Conn
	finalizing bool
	failFinal  bool
}

func (c *ghBudgetFinalizingConn) Write(p []byte) (int, error) {
	if c.finalizing && c.failFinal {
		return 0, os.ErrDeadlineExceeded
	}
	return c.Conn.Write(p)
}

type ghBudgetFinalizingListener struct {
	net.Listener
	failFinal bool
}

func (l ghBudgetFinalizingListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &ghBudgetFinalizingConn{Conn: conn, failFinal: l.failFinal}, nil
}

func TestRelayObservesServerOwnedChunkAndTrailerFinalization(t *testing.T) {
	t.Parallel()
	for _, failFinal := range []bool{false, true} {
		t.Run(fmt.Sprintf("final-write-fails=%t", failFinal), func(t *testing.T) {
			t.Parallel()
			relays, _ := ghBudgetPeer(t, time.Now().Add(time.Hour), func(w http.ResponseWriter, request *http.Request) {
				w.Header().Set("Trailer", "X-Complete")
				_, _ = io.WriteString(w, "complete body")
				w.Header().Set("X-Complete", "yes")
			})
			relay := relays.children[0]
			served := make(chan *ghRelayConn, 1)
			closed := make(chan struct{}, 1)
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				relay.ServeHTTP(w, request)
				conn := request.Context().Value(ghRelayConnKey{}).(*ghRelayConn)
				conn.Conn.(*ghBudgetFinalizingConn).finalizing = true
				if failFinal {
					relays.deadline = time.Now()
				}
				served <- conn
			}))
			server.Listener = ghRelayListener{Listener: ghBudgetFinalizingListener{Listener: server.Listener, failFinal: failFinal}}
			server.Config.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
				return context.WithValue(ctx, ghRelayConnKey{}, conn.(*ghRelayConn))
			}
			server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateClosed {
					closed <- struct{}{}
				}
			}
			server.Start()
			t.Cleanup(server.Close)
			request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, server.URL+"/repos/example/project", nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Host = "api.github.com"
			request.Close = true
			response, err := server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			body, readErr := io.ReadAll(response.Body)
			_ = response.Body.Close()
			testwait.Receive(t, "the server-owned framing to finish and its connection to close", closed)
			conn := testwait.Receive(t, "the relay handler to return before final framing", served)
			server.Close()
			if string(body) != "complete body" || (readErr != nil) != failFinal {
				t.Fatalf("chunked body = %q, %v, final failure=%t", body, readErr, failFinal)
			}
			if failFinal {
				if len(relays.failures) != 1 || !strings.Contains(relays.failures[0], ghDeadlineVar) {
					t.Fatalf("server-owned final write reports = %v", relays.failures)
				}
			} else {
				conn.mu.Lock()
				delivery := conn.delivery
				completed := delivery.completed
				conn.mu.Unlock()
				if completed.IsZero() {
					t.Fatal("the server-owned final chunk and trailer were not observed complete")
				}
				relays.deadline = completed.Add(time.Nanosecond)
				relays.noteSpent(delivery.request, false)
				if response.Trailer.Get("X-Complete") != "yes" || len(relays.failures) != 0 {
					t.Fatalf("complete trailer = %q, reports = %v", response.Trailer.Get("X-Complete"), relays.failures)
				}
			}
		})
	}
}

func TestRelayJournalSettlementUsesTheOriginalBudget(t *testing.T) {
	t.Parallel()
	owners, _ := gitCredentialBundle(t)
	call := ghCallForTest(t, map[string]string{
		"DISPATCH_HOST":        "omp",
		"DISPATCH_SESSION_ID":  "budget-settlement",
		"XDG_STATE_HOME":       t.TempDir(),
		"LEGION_GH_OWNERS_DIR": owners,
	})
	relays := call.relays
	if relays.writes == nil {
		t.Fatal("the settlement control has no journal")
	}
	var stderr testlog.Buffer
	relays.writes.stderr = &stderr
	request := httptest.NewRequest(http.MethodPost, "https://api.github.com/repos/acme/widgets/issues/7/comments", strings.NewReader(`{"body":"a comment"}`))
	if err := ghRelayReplayable(request); err != nil {
		t.Fatal(err)
	}
	write := relays.writes.prepare(&ghRelay{owner: relays}, request)
	if write == nil {
		t.Fatal("the settlement control did not journal an attempt")
	}
	defer write.done()
	held := ghHoldRelayLock(t, relays.writes.dir)
	defer held.release()
	want := time.Unix(1, 0)
	relays.setBudget(want)
	finished := make(chan struct{})
	t.Cleanup(func() {
		held.release()
		testwait.Receive(t, "settlement to join before deleting its journal", finished)
	})
	go func() {
		write.settle(context.Background())
		close(finished)
	}()
	testwait.ReceiveWithin(t, time.Second, "settlement to keep its original deadline", "a fresh 10-second settlement timeout must not survive", finished)
	data, err := os.ReadFile(filepath.Join(relays.writes.dir, relays.writes.session+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var journal ghKeyedJournal
	if err := json.Unmarshal(data, &journal); err != nil {
		t.Fatal(err)
	}
	if entries := journal.Writes[write.key]; len(entries) != 1 || entries[0].Answered || !strings.Contains(stderr.String(), "answer could not be journaled") {
		t.Fatalf("failed settlement = %+v, stderr=%q; want retained unanswered attempt", entries, stderr.String())
	}
}

func TestRelayRealDownstreamDeadlineReportsAnIncompleteContentLengthAnswer(t *testing.T) {
	t.Parallel()
	reached := make(chan struct{}, 1)
	body := strings.Repeat("x", 4<<20)
	relays, config := ghBudgetPeer(t, time.Now().Add(2*time.Second), func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		reached <- struct{}{}
		_, _ = io.WriteString(w, body)
	})
	conn, err := net.Dial("unix", ghRelaySocket(t, config))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "GET /repos/example/project HTTP/1.1\r\nHost: api.github.com\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the upstream to start its Content-Length answer", reached)
	testwait.Returns(t, "the unread real socket to end at its write deadline", func() { relays.children[0].conns.Wait() })
	relays.close()
	if len(relays.failures) != 1 || !strings.Contains(relays.failures[0], ghDeadlineVar) || strings.Contains(relays.failures[0], "may or may not have taken effect") {
		t.Fatalf("blocked real downstream reports = %v, want one incomplete-read budget notice", relays.failures)
	}
}

func TestRelayRealContentLengthCompletionIsNotRelabelledAtALaterDeadline(t *testing.T) {
	t.Parallel()
	relays, config := ghBudgetPeer(t, time.Now().Add(time.Hour), func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Content-Length", "15")
		_, _ = io.WriteString(w, "complete answer")
	})
	finished := make(chan *http.Request, 1)
	ghRelayWrapHandler(relays.children[0], nil, func(request *http.Request) { finished <- request })
	request := httptest.NewRequest(http.MethodGet, "http://api.github.com/repos/example/project", nil)
	_, received := ghRelayStartRequest(t, config, request)
	answer := testwait.Receive(t, "the real Content-Length body to be read completely", received)
	if answer.err != nil || string(answer.body) != "complete answer" {
		t.Fatalf("complete Content-Length answer = %q, %v", answer.body, answer.err)
	}
	original := testwait.Receive(t, "the complete Content-Length handler to return", finished)
	testwait.Returns(t, "the complete Content-Length connection to finish", relays.children[0].conns.Wait)
	conn := original.Context().Value(ghRelayConnKey{}).(*ghRelayConn)
	conn.mu.Lock()
	delivery := conn.delivery
	original = delivery.request
	completed := delivery.completed
	conn.mu.Unlock()
	if completed.IsZero() {
		t.Fatal("no complete Content-Length delivery was observed")
	}
	relays.deadline = completed.Add(time.Nanosecond)
	relays.noteSpent(original, false)
	if len(relays.failures) != 0 {
		t.Fatalf("a later deadline relabelled completed delivery: %v", relays.failures)
	}
}

func ghBudgetJournalAttempts(t *testing.T, writes *ghKeyedWrites) (string, []ghKeyedAttempt) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(writes.dir, writes.session+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var journal ghKeyedJournal
	if err := json.Unmarshal(data, &journal); err != nil {
		t.Fatal(err)
	}
	if len(journal.Writes) != 1 {
		t.Fatalf("journal keys = %d, want 1", len(journal.Writes))
	}
	for key, attempts := range journal.Writes {
		return key, attempts
	}
	return "", nil
}

func TestRelayLeavesKeyedWriteOpenForReconciliationWhenDownstreamFlushFails(t *testing.T) {
	t.Parallel()
	owners, _ := gitCredentialBundle(t)
	call := ghCallForTest(t, map[string]string{
		"DISPATCH_HOST":        "omp",
		"DISPATCH_SESSION_ID":  "budget-flush-fail",
		"XDG_STATE_HOME":       t.TempDir(),
		"LEGION_GH_OWNERS_DIR": owners,
	})
	relays := call.relays
	relays.setBudget(time.Now().Add(time.Hour))
	upstream, roots := ghRelayUpstream(t, func(w http.ResponseWriter, request *http.Request) {
		const answer = `{"id":42}`
		w.Header().Set("Content-Length", strconv.Itoa(len(answer)))
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, answer)
	})
	if _, err := relays.child([]string{"SSL_CERT_FILE=" + roots}, ghKindRun); err != nil {
		t.Fatal(err)
	}
	relay := relays.children[0]
	relay.transport.TLSClientConfig.ServerName = "example.com"
	ghRelayRedirectUpstream(relay, upstream)
	request := httptest.NewRequest(http.MethodPost, "https://api.github.com/repos/acme/widgets/issues/7/comments", strings.NewReader(`{"body":"a comment"}`))
	writer := &ghBudgetFinalFlushResponse{ghBudgetDeadlineResponse: ghBudgetResponse()}
	var cause any
	func() {
		defer func() { cause = recover() }()
		relay.ServeHTTP(writer, request)
	}()
	if cause != http.ErrAbortHandler || !writer.flushed {
		t.Fatalf("failed downstream delivery = %v, flushed=%t", cause, writer.flushed)
	}
	key, attempts := ghBudgetJournalAttempts(t, relays.writes)
	if len(attempts) != 1 || attempts[0].Answered {
		t.Fatalf("failed flush journal attempts = %+v, want one open attempt", attempts)
	}
	reused, earlier, sending, err := relays.writes.begin(testwait.Context(t), key)
	if err != nil {
		t.Fatal(err)
	}
	defer (&ghKeyedWrite{sending: sending}).done()
	if !earlier || reused.ID != attempts[0].ID {
		t.Fatalf("rerun begin = %s (earlier=%t), want earlier attempt %s", reused.ID, earlier, attempts[0].ID)
	}
}

func TestRelayLeavesBudgetedChunkedOrTrailerKeyedAnswerOpenBeforeFinalFraming(t *testing.T) {
	t.Parallel()
	for _, withTrailer := range []bool{false, true} {
		name := "chunked"
		if withTrailer {
			name = "trailer"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			owners, _ := gitCredentialBundle(t)
			call := ghCallForTest(t, map[string]string{
				"DISPATCH_HOST":        "omp",
				"DISPATCH_SESSION_ID":  "budget-framing-" + name,
				"XDG_STATE_HOME":       t.TempDir(),
				"LEGION_GH_OWNERS_DIR": owners,
			})
			relays := call.relays
			relays.setBudget(time.Now().Add(time.Hour))
			upstream, roots := ghRelayUpstream(t, func(w http.ResponseWriter, request *http.Request) {
				if withTrailer {
					w.Header().Set("Trailer", "X-Complete")
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(w, `{"id":42}`)
				w.(http.Flusher).Flush()
				if withTrailer {
					w.Header().Set("X-Complete", "yes")
				}
			})
			if _, err := relays.child([]string{"SSL_CERT_FILE=" + roots}, ghKindRun); err != nil {
				t.Fatal(err)
			}
			relay := relays.children[0]
			relay.transport.TLSClientConfig.ServerName = "example.com"
			ghRelayRedirectUpstream(relay, upstream)
			request := httptest.NewRequest(http.MethodPost, "https://api.github.com/repos/acme/widgets/issues/7/comments", strings.NewReader(`{"body":"a comment"}`))
			writer := ghBudgetResponse()
			relay.ServeHTTP(writer, request)
			if writer.Code != http.StatusCreated || writer.Body.String() != `{"id":42}` {
				t.Fatalf("keyed %s response = %d %q", name, writer.Code, writer.Body.String())
			}
			key, attempts := ghBudgetJournalAttempts(t, relays.writes)
			if len(attempts) != 1 || attempts[0].Answered {
				t.Fatalf("budgeted %s keyed answer settled before final framing: %+v", name, attempts)
			}
			reused, earlier, sending, err := relays.writes.begin(testwait.Context(t), key)
			if err != nil {
				t.Fatal(err)
			}
			defer (&ghKeyedWrite{sending: sending}).done()
			if !earlier || reused.ID != attempts[0].ID {
				t.Fatalf("rerun begin after %s answer = %s (earlier=%t), want earlier %s", name, reused.ID, earlier, attempts[0].ID)
			}
		})
	}
}

func TestRelayRecoverLeavesKeyedWriteOpenWhenDownstreamFlushFails(t *testing.T) {
	t.Parallel()
	t.Run("comment", func(t *testing.T) {
		t.Parallel()
		owners, _ := gitCredentialBundle(t)
		call := ghCallForTest(t, map[string]string{
			"DISPATCH_HOST":        "omp",
			"DISPATCH_SESSION_ID":  "budget-recover-comment",
			"XDG_STATE_HOME":       t.TempDir(),
			"LEGION_GH_OWNERS_DIR": owners,
		})
		relays := call.relays
		relays.setBudget(time.Now().Add(time.Hour))
		const target = "https://api.github.com/repos/acme/widgets/issues/7/comments"
		const body = `{"body":"a comment"}`
		var marker atomic.Value
		upstream, roots := ghRelayUpstream(t, func(w http.ResponseWriter, request *http.Request) {
			shown, _ := marker.Load().(string)
			answer := fmt.Sprintf(`[{"id":42,"body":%q}]`, "a comment"+shown)
			w.Header().Set("Content-Length", strconv.Itoa(len(answer)))
			_, _ = io.WriteString(w, answer)
		})
		if _, err := relays.child([]string{"SSL_CERT_FILE=" + roots}, ghKindRun); err != nil {
			t.Fatal(err)
		}
		relay := relays.children[0]
		relay.transport.TLSClientConfig.ServerName = "example.com"
		ghRelayRedirectUpstream(relay, upstream)
		prior := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
		if err := ghRelayReplayable(prior); err != nil {
			t.Fatal(err)
		}
		first := relays.writes.prepare(relay, prior)
		if first == nil {
			t.Fatal("the first attempt was not journaled")
		}
		marker.Store(first.marker())
		first.done()
		later := time.Now().Add(ghKeyedSettle + time.Second)
		relays.writes.now = func() time.Time { return later }
		request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
		writer := &ghBudgetFinalFlushResponse{ghBudgetDeadlineResponse: ghBudgetResponse()}
		var cause any
		func() {
			defer func() { cause = recover() }()
			relay.ServeHTTP(writer, request)
		}()
		if cause != http.ErrAbortHandler || !writer.flushed {
			t.Fatalf("failed recovered-comment flush = %v, flushed=%t", cause, writer.flushed)
		}
		key, attempts := ghBudgetJournalAttempts(t, relays.writes)
		if len(attempts) != 1 || attempts[0].ID != first.attempt.ID || attempts[0].Answered {
			t.Fatalf("recovered-comment failed flush journal = %+v, want open attempt %s", attempts, first.attempt.ID)
		}
		reused, earlier, sending, err := relays.writes.begin(testwait.Context(t), key)
		if err != nil {
			t.Fatal(err)
		}
		defer (&ghKeyedWrite{sending: sending}).done()
		if !earlier || reused.ID != first.attempt.ID {
			t.Fatalf("rerun begin after recovered-comment flush failure = %s (earlier=%t), want earlier %s", reused.ID, earlier, first.attempt.ID)
		}
	})
	t.Run("unfound-dispatch", func(t *testing.T) {
		t.Parallel()
		owners, _ := gitCredentialBundle(t)
		call := ghCallForTest(t, map[string]string{
			"DISPATCH_HOST":        "omp",
			"DISPATCH_SESSION_ID":  "budget-recover-dispatch",
			"XDG_STATE_HOME":       t.TempDir(),
			"LEGION_GH_OWNERS_DIR": owners,
		})
		relays := call.relays
		relays.setBudget(time.Now().Add(time.Hour))
		upstream, roots := ghRelayUpstream(t, func(w http.ResponseWriter, request *http.Request) {
			const answer = `{"workflow_runs":[]}`
			w.Header().Set("Content-Length", strconv.Itoa(len(answer)))
			_, _ = io.WriteString(w, answer)
		})
		if _, err := relays.child([]string{"SSL_CERT_FILE=" + roots}, ghKindRun); err != nil {
			t.Fatal(err)
		}
		relay := relays.children[0]
		relay.transport.TLSClientConfig.ServerName = "example.com"
		ghRelayRedirectUpstream(relay, upstream)
		baseNow := time.Now()
		relays.writes.now = func() time.Time { return baseNow }
		const key = "dispatch-key"
		first, _, firstSending, err := relays.writes.begin(testwait.Context(t), key)
		if err != nil {
			t.Fatal(err)
		}
		(&ghKeyedWrite{sending: firstSending}).done()
		later := baseNow.Add(ghKeyedLag + time.Second)
		relays.writes.now = func() time.Time { return later }
		attempt, earlier, sending, err := relays.writes.begin(testwait.Context(t), key)
		if err != nil || !earlier || attempt.ID != first.ID {
			t.Fatalf("second begin = %+v, earlier=%t, err=%v; want %s", attempt, earlier, err, first.ID)
		}
		write := &ghKeyedWrite{
			writes:   relays.writes,
			key:      key,
			attempt:  attempt,
			earlier:  true,
			sending:  sending,
			dispatch: &ghDispatch{repo: "/repos/acme/widgets", workflow: "deploy.yml", ref: "main"},
		}
		request := httptest.NewRequest(http.MethodPost, "https://api.github.com/repos/acme/widgets/actions/workflows/deploy.yml/dispatches", nil)
		writer := &ghBudgetFinalFlushResponse{ghBudgetDeadlineResponse: ghBudgetResponse()}
		responseWritten := false
		var cause any
		func() {
			defer write.done()
			defer func() { cause = recover() }()
			write.recover(relay, writer, request, &responseWritten)
		}()
		if cause != http.ErrAbortHandler || !writer.flushed || responseWritten {
			t.Fatalf("failed unfound-dispatch flush = %v, flushed=%t, written=%t", cause, writer.flushed, responseWritten)
		}
		gotKey, attempts := ghBudgetJournalAttempts(t, relays.writes)
		if gotKey != key || len(attempts) != 1 || attempts[0].ID != first.ID || attempts[0].Answered {
			t.Fatalf("unfound-dispatch failed flush journal = %q %+v, want open attempt %s", gotKey, attempts, first.ID)
		}
		reused, reusedEarlier, reusedSending, err := relays.writes.begin(testwait.Context(t), key)
		if err != nil {
			t.Fatal(err)
		}
		defer (&ghKeyedWrite{sending: reusedSending}).done()
		if !reusedEarlier || reused.ID != first.ID {
			t.Fatalf("rerun begin after unfound-dispatch flush failure = %s (earlier=%t), want earlier %s", reused.ID, reusedEarlier, first.ID)
		}
	})
}
