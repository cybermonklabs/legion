package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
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
	started, release = filepath.Join(t.TempDir(), name+".started"), filepath.Join(t.TempDir(), name+".release")
	t.Cleanup(func() {
		if err := os.WriteFile(release, nil, 0o600); err != nil {
			t.Error(err)
		}
	})
	script := "#!/bin/sh\nprintf '%s\\n' $$ > " + shellprefix.Literal(started) + "\nwhile [ ! -e " + shellprefix.Literal(release) + " ]; do sleep 0.05; done\nprintf '%s' " + shellprefix.Literal(answer) + "\n"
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
	relays = &ghRelays{deadline: deadline}
	relays.noteSpent(read.WithContext(cancelled), false)
	if len(relays.failures) != 0 {
		t.Fatalf("a cancelled request was reported as a spent budget: %v", relays.failures)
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
				select {
				case <-request.Context().Done():
				case <-deadline.Done():
				}
			})
			relays, _ := ghRelayPeer(t, roots)
			relays.deadline = time.Now().Add(time.Hour)
			relay := relays.children[0]
			ghRelayRedirectUpstream(relay, upstream)
			request := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/example/project", nil).WithContext(deadline)
			writer := &ghBudgetBodyResponse{ResponseRecorder: httptest.NewRecorder(), wrote: reached}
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
	*httptest.ResponseRecorder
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
	writer := httptest.NewRecorder()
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
				"DISPATCH_SESSION_ID": "budget-journal",
				"XDG_STATE_HOME":      t.TempDir(),
				"LEGION_GH_OWNERS_DIR": owners,
			})
			relays := call.relays
			relays.deadline = time.Now().Add(time.Hour)
			const target = "https://api.github.com/repos/acme/widgets/issues/7/comments"
			const body = `{"body":"a comment"}`
			var marker string
			upstream, roots := ghRelayUpstream(t, func(w http.ResponseWriter, request *http.Request) {
				answer := `{"id":42}`
				if recovered {
					answer = fmt.Sprintf(`[{"id":42,"body":%q}]`, "a comment"+marker)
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
				marker = write.marker()
				write.done()
				now := time.Now().Add(ghKeyedSettle + time.Second)
				relays.writes.now = func() time.Time { return now }
			}
			writer := &ghBudgetFlushedResponse{ResponseRecorder: httptest.NewRecorder(), pass: deadline.pass}
			request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body)).WithContext(deadline)
			relay.ServeHTTP(writer, request)
			if writer.Code != http.StatusCreated || !strings.Contains(writer.Body.String(), `"id":42`) || deadline.Err() == nil {
				t.Fatalf("journaled answer = %d %q, deadline = %v", writer.Code, writer.Body.String(), deadline.Err())
			}
			if len(relays.failures) != 0 {
				t.Fatalf("completed journaled answer reported as cut: %v", relays.failures)
			}
		})
	}
}

type ghBudgetFlushedResponse struct {
	*httptest.ResponseRecorder
	pass func()
}

func (w *ghBudgetFlushedResponse) Flush() {
	w.ResponseRecorder.Flush()
	w.pass()
}

func TestRelayReportsOnlyOnceWhenItsBudgetEndsTheJournalLockWait(t *testing.T) {
	t.Parallel()
	deadline := newPassedDeadline()
	defer deadline.pass()
	owners, _ := gitCredentialBundle(t)
	call := ghCallForTest(t, map[string]string{
		"DISPATCH_SESSION_ID": "budget-lock",
		"XDG_STATE_HOME":      t.TempDir(),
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
		relay.ServeHTTP(httptest.NewRecorder(), request)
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
