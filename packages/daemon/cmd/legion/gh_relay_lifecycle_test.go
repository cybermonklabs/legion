package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Done signals a wait after the code finds a held flock or a pending publication.
// These tests arrange no earlier Done call, so the signal needs no clock or sleep.
type ghLockWaitContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (c *ghLockWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

// A separate process holds the real flock until its stdin closes. The parent also tries the
// lock itself, so a kernel that did not exclude another process cannot pass these tests.
func TestTheCacheAndBudgetLockHolder(t *testing.T) {
	t.Parallel()
	path := os.Getenv("TEST_GH_RELAY_LOCK_PATH")
	if path == "" {
		t.Skip("only runs as the held-lock fixture's child")
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(os.Stdout, "held")
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}

type ghHeldRelayLock struct {
	path    string
	release func()
}

func ghHoldRelayLock(t *testing.T, dir string) ghHeldRelayLock {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".lock")
	cmd := exec.CommandContext(testwait.Context(t), os.Args[0], "-test.run=^TestTheCacheAndBudgetLockHolder$")
	cmd.Env = append(os.Environ(), "GOMAXPROCS=1", "TEST_GH_RELAY_LOCK_PATH="+path)
	var stderr testlog.Buffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	var released sync.Once
	release := func() {
		released.Do(func() {
			_ = stdin.Close()
			if err := testwait.Receive(t, "the lock holder to exit", exited); err != nil {
				t.Errorf("lock holder: %v: %s", err, stderr.String())
			}
		})
	}
	t.Cleanup(release)
	ready := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(stdout).ReadString('\n')
		ready <- line
	}()
	if line := testwait.Receive(t, "the other process to hold the lock", ready); line != "held\n" {
		t.Fatalf("lock holder said %q: %s", line, stderr.String())
	}
	held := ghHeldRelayLock{path: path, release: release}
	held.requireHeld(t)
	return held
}

func (h ghHeldRelayLock) requireHeld(t *testing.T) {
	t.Helper()
	file, err := os.Open(h.path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		t.Fatal("the other process no longer excludes a lock taker")
	}
	if !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatalf("probe the held lock: %v", err)
	}
}

func TestTheBudgetReservationWaitEndsWithItsRequest(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"cancel", "deadline", "release without cancellation"} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			budget, _, _ := ghBudgetRig(t, 1)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			stop := cancel
			wantError := context.Canceled
			var base context.Context = ctx
			if end == "deadline" {
				deadline, pass, cleanup := testwait.StandInDeadline(ctx)
				defer cleanup()
				base = deadline
				stop = func() { pass(context.DeadlineExceeded) }
				wantError = context.DeadlineExceeded
			}
			tracked := &ghLockWaitContext{Context: base, waiting: make(chan struct{})}
			held := ghHoldRelayLock(t, budget.dir)
			request := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/acme/widgets", nil).WithContext(tracked)
			type result struct {
				reservation *ghBudgetReservation
				err         error
			}
			answered := make(chan result, 1)
			go func() {
				reservation, err := budget.reserve(request)
				answered <- result{reservation, err}
			}()
			testwait.Receive(t, "the reservation to find the other process's lock held", tracked.waiting)
			select {
			case got := <-answered:
				t.Fatalf("reservation passed a held lock: %+v", got)
			default:
			}
			if end == "release without cancellation" {
				// Negative control: the same wait must admit a reserved request after release.
				held.release()
				got := testwait.Receive(t, "the released lock to permit reservation", answered)
				if got.err != nil || got.reservation == nil {
					t.Fatalf("released lock refused reservation: %+v", got)
				}
			} else {
				stop()
				got := testwait.Receive(t, "the ended request to stop its reservation wait", answered)
				if !errors.Is(got.err, wantError) || got.reservation != nil {
					t.Fatalf("ended request reserved allowance: %+v", got)
				}
				held.requireHeld(t)
				if _, err := os.Stat(filepath.Join(budget.dir, budget.session+".json")); !os.IsNotExist(err) {
					t.Fatalf("canceled lock wait wrote a reservation: %v", err)
				}
				held.release()
				if _, err := budget.reserve(request.WithContext(testwait.Context(t))); err != nil {
					t.Fatal(err)
				}
			}
			if state := ghBudgetStored(t, budget); state.Count != 1 {
				t.Errorf("persisted allowance = %+v, want exactly one reservation", state)
			}
		})
	}
}

func TestTheBudgetRefundStopsWaitingWhenItsRequestEnds(t *testing.T) {
	t.Parallel()
	for _, status := range []int{0, http.StatusNotModified} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()
			budget, now, stderr := ghBudgetRig(t, 2)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			tracked := &ghLockWaitContext{Context: ctx, waiting: make(chan struct{})}
			request := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/acme/widgets", nil)
			reservation, err := budget.reserve(request.WithContext(tracked))
			if err != nil {
				t.Fatal(err)
			}
			other, err := budget.reserve(request)
			if err != nil {
				t.Fatal(err)
			}
			other.finish(http.StatusOK)
			held := ghHoldRelayLock(t, budget.dir)
			finished := make(chan struct{})
			go func() { reservation.finish(status); close(finished) }()
			testwait.Receive(t, "the refund to find the other process's lock held", tracked.waiting)
			cancel()
			testwait.Receive(t, "the canceled request to stop its refund wait", finished)
			held.requireHeld(t)
			if strings.Count(stderr.String(), "legion gh: could not refund ") != 1 ||
				strings.Contains(stderr.String(), "refus") {
				t.Errorf("canceled refund was mislabeled as a refusal: %q", stderr.String())
			}
			held.release()
			reservation.finish(status)
			if state := ghBudgetStored(t, budget); state.Count != 2 {
				t.Fatalf("interrupted refund changed or retried its charge: %+v", state)
			}
			if _, err := budget.reserve(request); err == nil {
				t.Fatal("an interrupted refund invented allowance")
			}
			if strings.Count(stderr.String(), "legion gh: this session's budget") != 1 {
				t.Errorf("refund failure consumed the real refusal diagnostic: %q", stderr.String())
			}
			*now = now.Add(time.Second)
			if _, err := budget.reserve(request); err != nil {
				t.Fatal(err)
			}
			reservation.finish(status)
			if state := ghBudgetStored(t, budget); state.Count != 1 {
				t.Fatalf("an old interrupted refund changed the new hour: %+v", state)
			}
		})
	}
}

func TestTheBudgetRefundAfterCancellationRunsOnlyOnce(t *testing.T) {
	t.Parallel()
	for _, status := range []int{0, http.StatusNotModified, http.StatusOK} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()
			budget, _, _ := ghBudgetRig(t, 2)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			request := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/acme/widgets", nil)
			reservation, err := budget.reserve(request.WithContext(ctx))
			if err != nil {
				t.Fatal(err)
			}
			cancel()
			reservation.finish(status)
			if _, err := budget.reserve(request); err != nil {
				t.Fatal(err)
			}
			reservation.finish(0)
			want := 1
			if status == http.StatusOK {
				want = 2
			}
			if state := ghBudgetStored(t, budget); state.Count != want {
				t.Errorf("duplicate completion refunded another request: %+v, want count %d", state, want)
			}
		})
	}
}

func TestCurlRequestHookStopsAtItsDeadlineWhileTheBudgetLockIsHeld(t *testing.T) {
	t.Parallel()
	for _, expired := range []bool{true, false} {
		t.Run(strconv.FormatBool(expired), func(t *testing.T) {
			t.Parallel()
			budget, _, _ := ghBudgetRig(t, 1)
			call := ghCallForTest(t, nil)
			call.budget = budget
			bounded, stopBound := context.WithTimeout(testwait.Context(t), time.Hour)
			defer stopBound()
			deadline, pass, cancel := testwait.StandInDeadline(bounded)
			defer cancel()
			ctx := &ghLockWaitContext{Context: deadline, waiting: make(chan struct{})}
			started := filepath.Join(t.TempDir(), "started")
			curl := filepath.Join(t.TempDir(), "curl")
			if err := execfile.Write(curl, []byte("#!/bin/sh\nprintf started > "+shellWord(started)+"\nprintf 'HTTP/2 200\\r\\n\\r\\n{}'\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			guard := leakguard.New(leakguard.Options{Curl: curl, Env: fixtureenv.Isolated(t.TempDir()), BeforeCurl: call.curlRead(ghKindGuardRead)})
			held := ghHoldRelayLock(t, budget.dir)
			answered := make(chan error, 1)
			go func() {
				_, err := guard.CurlGet(ctx, "repos/acme/widgets", "fixture-token", leakguard.DirectoryToken)
				answered <- err
			}()
			testwait.Receive(t, "curl's hook to wait for the held budget lock", ctx.waiting)
			if _, err := os.Stat(started); !os.IsNotExist(err) {
				t.Fatalf("curl started before persisting a reservation: %v", err)
			}
			if expired {
				pass(context.DeadlineExceeded)
				if err := testwait.Receive(t, "curl's deadline to end its reservation wait", answered); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("curl deadline: %v", err)
				}
				held.requireHeld(t)
				if _, err := os.Stat(started); !os.IsNotExist(err) {
					t.Fatalf("expired curl hook started a child: %v", err)
				}
				ghRelayWantTotals(t, []map[string]any{ghReportLine(t, call, true)}, 0, 0, 0)
			} else {
				// Negative control: releasing the same lock starts curl and charges its 200.
				held.release()
				if err := testwait.Receive(t, "the reserved curl child to finish", answered); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(started); err != nil {
					t.Fatal(err)
				}
				if state := ghBudgetStored(t, budget); state.Count != 1 {
					t.Errorf("curl's answer has no reservation: %+v", state)
				}
				ghRelayWantTotals(t, []map[string]any{ghReportLine(t, call, true)}, 1, 0, 0)
			}
		})
	}
}

func TestCanceledRequestsDoNotConsumeTheBudgetRefusalDiagnostic(t *testing.T) {
	t.Parallel()
	for _, hook := range []string{"relay", "curl"} {
		for _, end := range []string{"cancellation", "deadline"} {
			for _, when := range []string{"before reservation", "during lock wait"} {
				for _, refusal := range []string{"spent", "unsafe state"} {
					t.Run(hook+"/"+end+"/"+when+"/"+refusal, func(t *testing.T) {
						t.Parallel()
						budget, _, stderr := ghBudgetRig(t, 1)
						request := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/acme/widgets", nil)
						if _, err := budget.reserve(request); err != nil {
							t.Fatal(err)
						}
						call := ghCallForTest(t, nil)
						call.budget = budget
						relay := &ghRelay{owner: &ghRelays{call: call}}
						attempt := func(ctx context.Context) (status int, err error) {
							if hook == "curl" {
								finish, err := call.curlRead(ghKindGuardRead)(ctx, "repos/acme/widgets")
								if finish != nil {
									t.Error("a canceled or refused curl read received a completion")
								}
								return 0, err
							}
							response := httptest.NewRecorder()
							response.Code = 0
							defer func() {
								status = response.Code
								if cause := recover(); cause != nil {
									if cause != http.ErrAbortHandler {
										panic(cause)
									}
									err = ctx.Err()
								}
							}()
							relay.ServeHTTP(response, request.WithContext(ctx))
							return response.Code, nil
						}
						ctx, cancel := context.WithCancel(testwait.Context(t))
						defer cancel()
						var ended context.Context = ctx
						stop, wantError := cancel, context.Canceled
						if end == "deadline" {
							deadline, pass, cleanup := testwait.StandInDeadline(ctx)
							defer cleanup()
							ended = deadline
							stop = func() { pass(context.DeadlineExceeded) }
							wantError = context.DeadlineExceeded
						}
						tracked := &ghLockWaitContext{Context: ended, waiting: make(chan struct{})}
						var held ghHeldRelayLock
						if when == "before reservation" {
							stop()
						} else {
							held = ghHoldRelayLock(t, budget.dir)
						}
						type result struct {
							status int
							err    error
						}
						answered := make(chan result, 1)
						go func() {
							status, err := attempt(tracked)
							answered <- result{status, err}
						}()
						if when == "during lock wait" {
							testwait.Receive(t, "the request to wait for the budget lock", tracked.waiting)
							stop()
						}
						got := testwait.Receive(t, "the canceled request to end without a refusal", answered)
						if got.status != 0 || !errors.Is(got.err, wantError) || errors.Is(got.err, errGhBudgetState) {
							t.Fatalf("cancellation became an HTTP or state refusal: %+v", got)
						}
						if when == "during lock wait" {
							held.requireHeld(t)
							held.release()
						}
						ghRelayWantTotals(t, []map[string]any{ghReportLine(t, call, true)}, 0, 0, 0)
						if stderr.Len() != 0 {
							t.Fatalf("canceled request printed a budget refusal: %q", stderr.String())
						}
						wantStatus, diagnostic := http.StatusTooManyRequests, "this session's budget"
						if refusal == "unsafe state" {
							path := filepath.Join(budget.dir, budget.session+".json")
							if err := os.Remove(path); err != nil {
								t.Fatal(err)
							}
							if err := os.Mkdir(path, 0o700); err != nil {
								t.Fatal(err)
							}
							wantStatus, diagnostic = http.StatusServiceUnavailable, "the session REST budget state"
						}
						status, err := attempt(testwait.Context(t))
						if hook == "relay" {
							if status != wantStatus || err != nil {
								t.Errorf("real relay refusal = %d, %v", status, err)
							}
						} else if !ghBudgetRefused(err) {
							t.Errorf("real curl refusal was not returned: %v", err)
						}
						ghRelayWantTotals(t, []map[string]any{ghReportLine(t, call, true)}, 0, 0, 1)
						if strings.Count(stderr.String(), "legion gh: "+diagnostic) != 1 {
							t.Errorf("cancellation consumed the real refusal's diagnostic: %q", stderr.String())
						}
					})
				}
			}
		}
	}
}

func TestJoinedCancellationIsNotABudgetRefusal(t *testing.T) {
	t.Parallel()
	for _, cancellation := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(cancellation.Error(), func(t *testing.T) {
			t.Parallel()
			budget, _, stderr := ghBudgetRig(t, 1)
			err := errors.Join(errGhBudgetState, cancellation)
			budget.report(err)
			if ghBudgetRefused(err) || stderr.Len() != 0 {
				t.Fatalf("joined cancellation consumed a refusal: refused=%t stderr=%q", ghBudgetRefused(err), stderr.String())
			}
			request := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/acme/widgets", nil)
			if _, err := budget.reserve(request); err != nil {
				t.Fatal(err)
			}
			if _, err := budget.reserve(request); !ghBudgetRefused(err) {
				t.Fatalf("spent budget was not refused: %v", err)
			}
			if strings.Count(stderr.String(), "legion gh: this session's budget") != 1 {
				t.Errorf("joined cancellation consumed the real refusal diagnostic: %q", stderr.String())
			}
		})
	}
}

func TestTheCacheLockWaitEndsWithItsRequest(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"touch", "invalidate", "corrupt", "expire"} {
		for _, canceled := range []bool{true, false} {
			t.Run(operation+"/canceled="+strconv.FormatBool(canceled), func(t *testing.T) {
				t.Parallel()
				cache := ghCacheBoundary(t)
				path := ghCacheBoundaryStore(t, cache, "/locked", ghRelayBody)
				if operation == "corrupt" {
					if err := os.WriteFile(path, []byte("broken"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if operation == "expire" {
					now := cache.now().Add(ghCacheLifetime)
					cache.now = func() time.Time { return now }
				}
				before, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(testwait.Context(t))
				defer cancel()
				tracked := &ghLockWaitContext{Context: ctx, waiting: make(chan struct{})}
				held := ghHoldRelayLock(t, cache.dir)
				var cacheErrors int
				finished := make(chan struct{})
				go func() {
					defer close(finished)
					read := cache.request(ghCacheBoundaryRequest(t, "/locked").WithContext(tracked), func() { cacheErrors++ })
					switch operation {
					case "touch":
						_, _ = read.response(&http.Response{StatusCode: http.StatusNotModified, Header: http.Header{}, Body: http.NoBody})
					case "invalidate":
						_, _ = read.response(&http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{}, Body: http.NoBody})
					}
				}()
				testwait.Receive(t, "the cache mutation to wait for the other process's lock", tracked.waiting)
				select {
				case <-finished:
					t.Fatal("cache mutation passed a held lock")
				default:
				}
				if canceled {
					cancel()
					testwait.Receive(t, "the canceled cache mutation to return", finished)
					held.requireHeld(t)
					if cacheErrors == 0 {
						t.Error("the skipped cache mutation was not counted")
					}
					if after, err := os.ReadFile(path); err != nil || string(after) != string(before) {
						t.Errorf("canceled cache mutation changed the held writer's entry: %v", err)
					}
				} else {
					// Negative control: each mutation completes after the holder releases.
					held.release()
					testwait.Receive(t, "the released cache mutation to finish", finished)
					if operation != "corrupt" && cacheErrors != 0 {
						t.Errorf("released cache mutation failed: %d errors", cacheErrors)
					}
					if operation != "touch" {
						if _, err := os.Stat(path); !os.IsNotExist(err) {
							t.Errorf("released mutation kept an invalid entry: %v", err)
						}
					}
				}
			})
		}
	}
}

func TestTheRelayFlushesACompleteKnownLengthAnswerBeforeCacheFinalization(t *testing.T) {
	t.Parallel()
	body := `{"pad":"` + strings.Repeat("x", 256<<10) + `"}`
	var attempts atomic.Int32
	upstream, roots := ghRelayUpstream(t, func(w http.ResponseWriter, request *http.Request) {
		switch attempt := attempts.Add(1); attempt {
		case 1:
			if validator := request.Header.Get("If-None-Match"); validator != "" {
				t.Errorf("first request supplied a validator: %q", validator)
			}
			w.Header().Set("ETag", ghRelayETag)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			_, _ = io.WriteString(w, body)
		case 2:
			if validator := request.Header.Get("If-None-Match"); validator != ghRelayETag {
				t.Errorf("repeated request supplied validator %q, want %q", validator, ghRelayETag)
			}
			w.WriteHeader(http.StatusNotModified)
		default:
			t.Errorf("unexpected upstream request %d", attempt)
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	relays, config := ghRelayPeer(t, roots)
	child := relays.children[0]
	finished := make(chan struct{}, 2)
	child.server.Handler = http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		child.ServeHTTP(w, request)
		finished <- struct{}{}
	})
	child.transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
	}
	cache := ghCacheBoundary(t)
	relays.cache = cache
	waiting := make(chan struct{})
	cache.finalizeContext = func(parent context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
		if bound != ghCacheFinalizeBound {
			t.Errorf("finalization bound = %s, want %s", bound, ghCacheFinalizeBound)
		}
		deadline, _, cancel := testwait.StandInDeadline(parent)
		t.Cleanup(cancel)
		return &ghLockWaitContext{Context: deadline, waiting: waiting}, cancel
	}
	held := ghHoldRelayLock(t, cache.dir)
	conn, err := net.Dial("unix", ghRelaySocket(t, config))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	request := ghCacheBoundaryRequest(t, "/repos/acme/widgets/big/262144")
	reader := bufio.NewReader(conn)
	for attempt := range 2 {
		if err := request.Write(conn); err != nil {
			t.Fatal(err)
		}
		type answer struct {
			response *http.Response
			body     []byte
			err      error
		}
		received := make(chan answer, 1)
		go func() {
			response, err := http.ReadResponse(reader, request)
			if err != nil {
				received <- answer{err: err}
				return
			}
			defer response.Body.Close()
			data, err := io.ReadAll(response.Body)
			received <- answer{response, data, err}
		}()
		if attempt == 0 {
			testwait.Receive(t, "the completed store to find the cache lock held", waiting)
		}
		got := testwait.Receive(t, "the HTTP client to receive the complete known-length answer", received)
		if got.err != nil || string(got.body) != body {
			t.Fatalf("answer %d has %d bytes, want %d: %v", attempt+1, len(got.body), len(body), got.err)
		}
		if got.response.StatusCode != http.StatusOK ||
			got.response.Header.Get("ETag") != ghRelayETag ||
			got.response.Header.Get("Content-Type") != "application/json" ||
			got.response.ContentLength != int64(len(body)) {
			t.Fatalf("answer %d changed status or headers: %d %v", attempt+1, got.response.StatusCode, got.response.Header)
		}
		if attempt == 0 {
			held.requireHeld(t)
			select {
			case <-finished:
				t.Fatal("handler returned before the cache lock was released")
			default:
			}
			held.release()
		}
		testwait.Receive(t, "the handler to finish cache finalization", finished)
	}
	if count := attempts.Load(); count != 2 {
		t.Errorf("made %d upstream requests, want one initial request and one revalidation", count)
	}
	line := ghReportLine(t, relays.call, true)
	ghRelayWantTotals(t, []map[string]any{line}, 1, 1, 0)
	if line["cache_errors"] != float64(0) {
		t.Errorf("cache finalization failed after lock release: %v", line)
	}
}

func TestTheRelayWaitsForSameKeyPublicationWithoutBlockingOtherRequests(t *testing.T) {
	t.Parallel()
	const uri = "/repos/acme/widgets/pulls"
	body := strings.Repeat("opaque\x00answer\r\n", 8192)
	var attempts atomic.Int32
	upstream, roots := ghRelayUpstream(t, func(w http.ResponseWriter, request *http.Request) {
		switch name := request.Header.Get("X-Fixture-Request"); name {
		case "first":
			attempts.Add(1)
			if validator := request.Header.Get("If-None-Match"); validator != "" {
				t.Errorf("cold request supplied validator %q", validator)
			}
			w.Header().Set("ETag", ghRelayETag)
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			_, _ = io.WriteString(w, body)
		case "repeat":
			attempts.Add(1)
			if validator := request.Header.Get("If-None-Match"); validator != ghRelayETag {
				t.Errorf("repeat supplied validator %q, want %q", validator, ghRelayETag)
			}
			w.WriteHeader(http.StatusNotModified)
		case "canceled", "deadline":
			t.Errorf("ended publication waiter reached upstream: %s", name)
			w.WriteHeader(http.StatusInternalServerError)
		default:
			if name == "caller validator" && request.Header.Get("If-None-Match") != `"caller"` {
				t.Error("relay changed the caller's validator")
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(name)))
			_, _ = io.WriteString(w, name)
		}
	})
	relays, config := ghRelayPeer(t, roots)
	budget, _, stderr := ghBudgetRig(t, 20)
	relays.call.budget = budget
	child := relays.children[0]
	child.transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
	}
	waits := map[string]chan struct{}{
		"repeat": make(chan struct{}), "canceled": make(chan struct{}), "deadline": make(chan struct{}),
	}
	passDeadline := make(chan func(error), 1)
	finished := make(chan string, 2)
	child.server.Handler = http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		name := request.Header.Get("X-Fixture-Request")
		defer func() { finished <- name }()
		if waiting := waits[name]; waiting != nil {
			ctx := request.Context()
			if name == "deadline" {
				deadline, pass, cancel := testwait.StandInDeadline(ctx)
				defer cancel()
				ctx = deadline
				passDeadline <- pass
			}
			request = request.WithContext(&ghLockWaitContext{Context: ctx, waiting: waiting})
		}
		child.ServeHTTP(w, request)
	})
	cache := ghCacheBoundary(t)
	relays.cache = cache
	storeWaiting := make(chan struct{})
	finalizing := make(chan context.Context, 1)
	cache.finalizeContext = func(parent context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
		if bound != ghCacheFinalizeBound {
			t.Errorf("finalization bound = %s, want %s", bound, ghCacheFinalizeBound)
		}
		deadline, _, cancel := testwait.StandInDeadline(parent)
		t.Cleanup(cancel)
		finalizing <- deadline
		return &ghLockWaitContext{Context: deadline, waiting: storeWaiting}, cancel
	}
	held := ghHoldRelayLock(t, cache.dir)
	type answer struct {
		response *http.Response
		body     []byte
		err      error
	}
	start := func(request *http.Request) (net.Conn, <-chan answer) {
		t.Helper()
		conn, err := net.Dial("unix", ghRelaySocket(t, config))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		request.Close = true
		if err := request.Write(conn); err != nil {
			t.Fatal(err)
		}
		received := make(chan answer, 1)
		go func() {
			defer conn.Close()
			response, err := http.ReadResponse(bufio.NewReader(conn), request)
			if err != nil {
				received <- answer{err: err}
				return
			}
			defer response.Body.Close()
			data, err := io.ReadAll(response.Body)
			received <- answer{response, data, err}
		}()
		return conn, received
	}
	request := func(name, path string) *http.Request {
		t.Helper()
		request := ghCacheBoundaryRequest(t, path)
		request.Header.Set("X-Fixture-Request", name)
		return request
	}
	requireAnswer := func(name string, received <-chan answer, want string) {
		t.Helper()
		got := testwait.Receive(t, name+" to receive its complete HTTP answer", received)
		if got.err != nil || string(got.body) != want || got.response == nil || got.response.StatusCode != http.StatusOK {
			t.Fatalf("%s changed its HTTP answer: %d bytes, error %v, response %v", name, len(got.body), got.err, got.response)
		}
	}
	_, first := start(request("first", uri))
	storeContext := testwait.Receive(t, "the first completed answer to start finalization", finalizing)
	testwait.Receive(t, "the first store to wait on the held cache lock", storeWaiting)
	requireAnswer("first", first, body)
	held.requireHeld(t)
	select {
	case name := <-finished:
		t.Fatalf("%s handler returned before publication", name)
	default:
	}
	for _, name := range []string{"canceled", "deadline"} {
		conn, received := start(request(name, uri))
		testwait.Receive(t, name+" lookup to wait for the same-key publication", waits[name])
		if name == "canceled" {
			_ = conn.Close()
		} else {
			testwait.Receive(t, "the waiter to install its request deadline", passDeadline)(context.DeadlineExceeded)
		}
		if got := testwait.Receive(t, name+" HTTP request to end", received); got.err == nil {
			t.Fatalf("%s waiter received an HTTP answer", name)
		}
		if got := testwait.Receive(t, name+" handler to return before publication", finished); got != name {
			t.Fatalf("handler %s returned while waiting for %s", got, name)
		}
		if err := storeContext.Err(); err != nil {
			t.Fatalf("%s waiter ended the original store: %v", name, err)
		}
		held.requireHeld(t)
	}
	if count := ghBudgetStored(t, budget).Count; count != 1 {
		t.Errorf("ended waiters retained budget reservations: count=%d, want 1", count)
	}
	_, repeat := start(request("repeat", uri))
	testwait.Receive(t, "the repeat lookup to wait before sending upstream", waits["repeat"])
	for _, row := range []struct {
		name, path, header, value string
	}{
		{name: "other key", path: uri + "/1"},
		{name: "other identity", path: uri, header: "Authorization", value: "token another-fixture-token"},
		{name: "caller validator", path: uri, header: "If-None-Match", value: `"caller"`},
		{name: "no store", path: uri, header: "Cache-Control", value: "no-store"},
		{name: "rate limit", path: "/rate_limit"},
		{name: "graphql", path: "/graphql"},
	} {
		independent := request(row.name, row.path)
		if row.header != "" {
			independent.Header.Set(row.header, row.value)
		}
		_, received := start(independent)
		requireAnswer(row.name, received, row.name)
		if got := testwait.Receive(t, row.name+" handler to finish while publication waits", finished); got != row.name {
			t.Fatalf("handler %s returned before the independent request %s", got, row.name)
		}
	}
	if count := attempts.Load(); count != 1 {
		t.Errorf("same-key repeat reached upstream before publication: attempts=%d", count)
	}
	held.requireHeld(t)
	held.release()
	requireAnswer("repeat", repeat, body)
	for range 2 {
		testwait.Receive(t, "the original and repeated handlers to finish", finished)
	}
	if count := attempts.Load(); count != 2 {
		t.Errorf("made %d same-key upstream requests, want one cold read and one revalidation", count)
	}
	line := ghReportLine(t, relays.call, true)
	ghRelayWantTotals(t, []map[string]any{line}, 5, 1, 0)
	if line["cache_errors"] != float64(0) || stderr.Len() != 0 {
		t.Errorf("publication waits produced an error or refusal: counts=%v, stderr=%q", line, stderr.String())
	}
	cache.mu.Lock()
	pending := len(cache.pending)
	cache.mu.Unlock()
	if pending != 0 {
		t.Errorf("%d publication entries survived their publishers", pending)
	}
}

func TestTheCacheWaitsForEveryPublisherOfTheSameKey(t *testing.T) {
	t.Parallel()
	cache := ghCacheBoundary(t)
	const uri = "/two-cold-misses"
	// Both lookups precede either response, so these remain two independent upstream reads.
	first := cache.request(ghCacheBoundaryRequest(t, uri), nil)
	second := cache.request(ghCacheBoundaryRequest(t, uri), nil)
	capture := func(read *ghCacheRead, body string) *ghCacheCapture {
		t.Helper()
		_, capture := read.response(&http.Response{StatusCode: http.StatusOK, Header: ghRelayOK().Headers,
			ContentLength: int64(len(body)), Body: http.NoBody})
		if capture == nil {
			t.Fatal("eligible cold response has no capture")
		}
		_, _ = capture.Write([]byte(body))
		return capture
	}
	one := capture(first, "first answer")
	two := capture(second, "second answer")
	defer one.release()
	defer two.release()
	publication := one.publication
	tracked := &ghLockWaitContext{Context: testwait.Context(t), waiting: make(chan struct{})}
	request := ghCacheBoundaryRequest(t, uri).WithContext(tracked)
	received := make(chan *ghCacheRead, 1)
	go func() { received <- cache.request(request, nil) }()
	testwait.Receive(t, "the third lookup to wait for both publishers", tracked.waiting)
	one.store()
	one.release() // The handler's deferred release must not release the other publisher.
	select {
	case <-publication.done:
		t.Fatal("the first store released a second publisher that is still running")
	default:
	}
	select {
	case <-received:
		t.Fatal("the lookup returned before every publisher finished")
	default:
	}
	two.store()
	read := testwait.Receive(t, "the lookup to read the last published answer", received)
	if read == nil || read.entry == nil || string(read.entry.body) != "second answer" ||
		request.Header.Get("If-None-Match") != ghRelayETag {
		t.Fatal("the lookup missed or read the answer before the last publisher finished")
	}
	cache.mu.Lock()
	pending := len(cache.pending)
	cache.mu.Unlock()
	if pending != 0 {
		t.Errorf("%d publication entries survived their publishers", pending)
	}
}

func TestTheCacheReleasesPublicationWhenNoAnswerIsStored(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"abort", "body bound", "trailer bound", "store error"} {
		t.Run(outcome, func(t *testing.T) {
			t.Parallel()
			cache := ghCacheBoundary(t)
			cache.answerBound = 4 << 10
			var cacheErrors int
			request := ghCacheBoundaryRequest(t, "/not-stored")
			read := cache.request(request, func() { cacheErrors++ })
			response := &http.Response{StatusCode: http.StatusOK, Header: ghRelayOK().Headers,
				Trailer: make(http.Header), ContentLength: -1, Body: http.NoBody}
			_, capture := read.response(response)
			if capture == nil {
				t.Fatal("eligible response has no capture")
			}
			defer capture.release()
			publication := capture.publication
			switch outcome {
			case "abort":
				capture.release()
			case "body bound":
				_, _ = capture.Write([]byte(strings.Repeat("x", int(cache.answerBound))))
				capture.store()
			case "trailer bound":
				_, _ = capture.Write([]byte(ghRelayBody))
				response.Trailer.Set("X-Large", strings.Repeat("x", ghCacheMetadataBound))
				capture.store()
			case "store error":
				cache.finalizeContext = func(parent context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
					ctx, cancel := context.WithCancel(parent)
					cancel()
					return ctx, cancel
				}
				_, _ = capture.Write([]byte(ghRelayBody))
				capture.store()
			}
			select {
			case <-publication.done:
			default:
				t.Fatal("a capture that stored no answer retained its publication")
			}
			cache.mu.Lock()
			pending := len(cache.pending)
			cache.mu.Unlock()
			if pending != 0 {
				t.Fatalf("%d publication entries survived their publishers", pending)
			}
			next := ghCacheBoundaryRequest(t, "/not-stored")
			miss := cache.request(next, nil)
			if miss == nil || miss.entry != nil || next.Header.Get("If-None-Match") != "" {
				t.Fatal("an unstored capture supplied a validator")
			}
			wantErrors := 0
			if outcome == "store error" {
				wantErrors = 1
			}
			if cacheErrors != wantErrors {
				t.Errorf("cache errors = %d, want %d", cacheErrors, wantErrors)
			}
		})
	}
}

func TestWrapperCancellationKeepsTheRelayRequestAliveUntilDisconnectOrClose(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name string
		kind ghCallKind
	}{
		{"gh", ghKindRun},
		{"guard and shared check", ghKindGuardRead},
	} {
		for _, relayClose := range []bool{false, true} {
			t.Run(route.name+"/relay-close="+strconv.FormatBool(relayClose), func(t *testing.T) {
				t.Parallel()
				resume, canceled := make(chan struct{}), make(chan struct{})
				upstream, roots := ghRelayUpstream(t, func(w http.ResponseWriter, request *http.Request) {
					defer close(canceled)
					_, _ = io.WriteString(w, "before\n")
					w.(http.Flusher).Flush()
					select {
					case <-resume:
					case <-request.Context().Done():
						return
					}
					_, _ = io.WriteString(w, "after\n")
					w.(http.Flusher).Flush()
					<-request.Context().Done()
				})
				type contextKey struct{}
				ctx, cancel := context.WithCancel(context.WithValue(testwait.Context(t), contextKey{}, "retained"))
				t.Cleanup(cancel)
				call, err := newGhCall(ctx, nil, &testlog.Buffer{})
				if err != nil {
					t.Fatal(err)
				}
				relays := call.relays
				t.Cleanup(relays.close)
				_, routed := gitCredentialBundle(t)
				environ, err := relays.child([]string{"GH_CONFIG_DIR=" + routed, "SSL_CERT_FILE=" + roots}, route.kind)
				if err != nil {
					t.Fatal(err)
				}
				child := relays.children[0]
				child.transport.TLSClientConfig.ServerName = "example.com"
				requestContext := make(chan context.Context, 1)
				child.server.Handler = http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
					requestContext <- request.Context()
					child.ServeHTTP(w, request)
				})
				conn, err := net.Dial("unix", ghRelaySocket(t, envValue(environ, "GH_CONFIG_DIR")))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = conn.Close() })
				if deadline, ok := testwait.Context(t).Deadline(); ok {
					_ = conn.SetDeadline(deadline)
				}
				request, err := http.NewRequest(http.MethodGet, upstream.URL+"/pending", nil)
				if err != nil {
					t.Fatal(err)
				}
				if err := request.Write(conn); err != nil {
					t.Fatal(err)
				}
				response, err := http.ReadResponse(bufio.NewReader(conn), request)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					_ = conn.Close()
					_ = response.Body.Close()
				})
				before := make([]byte, len("before\n"))
				if _, err := io.ReadFull(response.Body, before); err != nil || string(before) != "before\n" {
					t.Fatalf("the outstanding request did not stream before cancellation: %q, %v", before, err)
				}
				requestCtx := testwait.Receive(t, "the active relay request's context", requestContext)
				cancel()
				// WithCancel propagates cancellation synchronously. Reading Err here makes the
				// old ownership fail even if its transport has not yet closed gh's socket.
				if err := requestCtx.Err(); err != nil {
					t.Fatalf("wrapper cancellation ended gh's outstanding relay request: %v", err)
				}
				if got := requestCtx.Value(contextKey{}); got != "retained" {
					t.Fatalf("the relay lost the wrapper's context value: %v", got)
				}
				close(resume)
				after := make([]byte, len("after\n"))
				if _, err := io.ReadFull(response.Body, after); err != nil || string(after) != "after\n" {
					t.Fatalf("gh could not keep reading after wrapper cancellation: %q, %v", after, err)
				}
				ended := make(chan error, 1)
				go func() {
					_, err := io.ReadAll(response.Body)
					ended <- err
				}()
				closed := make(chan struct{})
				closeRelay := func() { relays.close(); close(closed) }
				if relayClose {
					go closeRelay()
				} else {
					_ = conn.Close()
				}
				testwait.Receive(t, "disconnect or relay close to cancel the upstream request", canceled)
				if err := testwait.Receive(t, "gh's unfinished response to end", ended); err == nil {
					t.Error("gh received a complete response after its unfinished request was canceled")
				}
				testwait.Receive(t, "disconnect or relay close to cancel the relay request", requestCtx.Done())
				if !relayClose {
					go closeRelay()
				}
				testwait.Receive(t, "relay teardown to finish", closed)
			})
		}
	}
}

func TestRelayShutdownWaitsForCompletedCacheFinalization(t *testing.T) {
	t.Parallel()
	for _, expired := range []bool{false, true} {
		t.Run("deadline="+strconv.FormatBool(expired), func(t *testing.T) {
			t.Parallel()
			body := strings.Repeat("x", 256<<10)
			upstream, roots := ghRelayUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("ETag", ghRelayETag)
				w.Header().Set("Content-Length", strconv.Itoa(len(body)))
				// Flush the last bytes before the handler waits to store them.
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, body)
			})
			relays, config := ghRelayPeer(t, roots)
			call := relays.call
			requestContext := make(chan context.Context, 1)
			child := relays.children[0]
			child.server.Handler = http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				requestContext <- request.Context()
				child.ServeHTTP(w, request)
			})
			child.transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
			}
			cache := ghCacheBoundary(t)
			relays.cache = cache
			waiting := make(chan struct{})
			type finalization struct {
				ctx  context.Context
				pass func(error)
			}
			started := make(chan finalization, 1)
			cache.finalizeContext = func(parent context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
				if bound != ghCacheFinalizeBound {
					t.Errorf("finalization bound = %s, want %s", bound, ghCacheFinalizeBound)
				}
				if _, hasDeadline := parent.Deadline(); hasDeadline || parent.Done() != nil || parent.Err() != nil {
					t.Error("completed store inherited the HTTP request's cancellation or deadline")
				}
				deadline, pass, cancel := testwait.StandInDeadline(parent)
				t.Cleanup(cancel)
				started <- finalization{deadline, pass}
				return &ghLockWaitContext{Context: deadline, waiting: waiting}, cancel
			}
			held := ghHoldRelayLock(t, cache.dir)
			conn, err := net.Dial("unix", ghRelaySocket(t, config))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			request := ghCacheBoundaryRequest(t, "/repos/acme/widgets/pulls")
			request.Close = true
			if err := request.Write(conn); err != nil {
				t.Fatal(err)
			}
			type answer struct {
				body []byte
				err  error
			}
			received := make(chan answer, 1)
			go func() {
				response, err := http.ReadResponse(bufio.NewReader(conn), request)
				if err != nil {
					received <- answer{err: err}
					return
				}
				defer response.Body.Close()
				data, err := io.ReadAll(response.Body)
				received <- answer{data, err}
			}()
			finalizing := testwait.Receive(t, "the completed answer to start finalization", started)
			testwait.Receive(t, "the completed store to find the other process's lock held", waiting)
			got := testwait.Receive(t, "gh to receive the complete answer while its store waits", received)
			if got.err != nil || string(got.body) != body {
				t.Fatalf("streamed answer has %d bytes, want %d: %v", len(got.body), len(body), got.err)
			}
			ctx := testwait.Receive(t, "the observed upstream request's context", requestContext)
			closed := make(chan struct{})
			go func() { relays.close(); close(closed) }()
			testwait.Receive(t, "relay shutdown to cancel its HTTP request", ctx.Done())
			if err := finalizing.ctx.Err(); err != nil {
				t.Fatalf("HTTP cancellation ended completed-body finalization: %v", err)
			}
			select {
			case <-closed:
				t.Fatal("relay shutdown returned before completed-body finalization")
			default:
			}
			if _, err := os.Stat(relays.dir); err != nil {
				t.Fatalf("relay directory removed before finalization: %v", err)
			}
			wantErrors := float64(0)
			if expired {
				finalizing.pass(context.DeadlineExceeded)
				wantErrors = 1
			} else {
				// Negative control: the same held lock permits storage before the deadline.
				held.release()
			}
			testwait.Receive(t, "finalization to finish before relay shutdown returns", closed)
			line := ghReportLine(t, call, true)
			if line["cache_errors"] != wantErrors {
				t.Errorf("final counts lost the cache-store outcome: %v", line)
			}
			ghRelayWantTotals(t, []map[string]any{line}, 1, 0, 0)
			if _, err := os.Stat(relays.dir); !os.IsNotExist(err) {
				t.Errorf("relay directory survived finalization and shutdown: %v", err)
			}
			if expired {
				held.requireHeld(t)
				if !errors.Is(finalizing.ctx.Err(), context.DeadlineExceeded) {
					t.Errorf("finalization ended without its deadline: %v", finalizing.ctx.Err())
				}
				if _, err := os.Stat(filepath.Join(cache.dir, ghCacheKey(request))); !os.IsNotExist(err) {
					t.Errorf("expired finalization stored an answer: %v", err)
				}
			} else {
				if !errors.Is(finalizing.ctx.Err(), context.Canceled) {
					t.Errorf("successful finalization did not release its context: %v", finalizing.ctx.Err())
				}
				ghCacheBoundaryHit(t, cache, request.URL.RequestURI(), body)
			}
		})
	}
}

func TestTheBudgetAndCacheLocksPermitRelayShutdown(t *testing.T) {
	// Not parallel: it replaces ghOpenAt to observe the exact request's lock open.
	for _, kind := range []string{"budget reservation", "budget refund", "cache invalidation"} {
		t.Run(kind, func(t *testing.T) {
			var sent atomic.Int32
			started, answer := make(chan struct{}), make(chan struct{})
			var answered sync.Once
			releaseAnswer := func() { answered.Do(func() { close(answer) }) }
			upstream, roots := ghRelayUpstream(t, func(w http.ResponseWriter, request *http.Request) {
				sent.Add(1)
				if kind == "budget refund" {
					close(started)
					<-answer
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.WriteHeader(http.StatusOK)
			})
			t.Cleanup(releaseAnswer)
			relays, config := ghRelayPeer(t, roots)
			child := relays.children[0]
			child.transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
			}
			var lockDir string
			if kind != "cache invalidation" {
				budget, _, _ := ghBudgetRig(t, 1)
				relays.call.budget, relays.cache, lockDir = budget, nil, budget.dir
			} else {
				cache := ghCacheBoundary(t)
				path := ghCacheBoundaryStore(t, cache, "/pending", ghRelayBody)
				if err := os.WriteFile(path, []byte("broken"), 0o600); err != nil {
					t.Fatal(err)
				}
				relays.cache, lockDir = cache, cache.dir
			}
			var held ghHeldRelayLock
			if kind != "budget refund" {
				held = ghHoldRelayLock(t, lockDir)
			}
			waiting := make(chan struct{})
			openAt := ghOpenAt
			var opens atomic.Int32
			wantOpen := int32(1)
			if kind == "budget refund" {
				wantOpen = 2
			}
			ghOpenAt = func(parent int, name string) (int, error) {
				fd, err := openAt(parent, name)
				if err == nil && name == ".lock" && opens.Add(1) == wantOpen {
					close(waiting)
				}
				return fd, err
			}
			t.Cleanup(func() { ghOpenAt = openAt })
			conn, err := net.Dial("unix", ghRelaySocket(t, config))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			request := ghCacheBoundaryRequest(t, "/pending")
			if err := request.Write(conn); err != nil {
				t.Fatal(err)
			}
			wantSent := int32(0)
			if kind == "budget refund" {
				testwait.Receive(t, "the reserved request to reach the upstream", started)
				held = ghHoldRelayLock(t, lockDir)
				releaseAnswer()
				wantSent = 1
			}
			testwait.Receive(t, "the relay request to open the held lock", waiting)
			closed := make(chan struct{})
			go func() { relays.close(); close(closed) }()
			testwait.Receive(t, "relay shutdown while the other process still holds its lock", closed)
			held.requireHeld(t)
			if got := sent.Load(); got != wantSent {
				t.Errorf("upstream received %d requests, want %d", got, wantSent)
			}
			if kind == "budget refund" {
				held.release()
				if state := ghBudgetStored(t, relays.call.budget); state.Count != 1 {
					t.Errorf("an interrupted refund did not retain its charge: %+v", state)
				}
			}
		})
	}
}

func TestTheCacheRecoversInterruptedWritesBeforeTheNextStore(t *testing.T) {
	t.Parallel()
	cache := ghCacheBoundary(t)
	cache.totalBound = 16 << 10
	ghCacheBoundaryStore(t, cache, "/keep", ghRelayBody)
	lockBefore, err := os.Stat(filepath.Join(cache.dir, ".lock"))
	if err != nil {
		t.Fatal(err)
	}
	for cycle := range 3 {
		// These are the files a process death leaves after creating .writing and while
		// ghReplaceFile is writing either temporary. Even a plausible .size must be recounted.
		entryTemp := filepath.Join(cache.dir, ".entry-"+strconv.Itoa(cycle))
		sizeTemp := filepath.Join(cache.dir, ".size-"+strconv.Itoa(cycle))
		for path, data := range map[string][]byte{
			filepath.Join(cache.dir, ".writing"): nil,
			entryTemp:                            []byte(strings.Repeat("x", 32<<10)),
			sizeTemp:                             []byte("uncommitted total"),
			filepath.Join(cache.dir, ".size"):    []byte("0"),
		} {
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// Negative control: an ordinary revalidated hit neither scans nor reclaims orphans.
		ghCacheBoundaryHit(t, cache, "/keep", ghRelayBody)
		for _, path := range []string{entryTemp, sizeTemp} {
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("a normal hit reclaimed an orphan: %v", err)
			}
		}
		ghCacheBoundaryStore(t, cache, "/next", ghRelayBody)
		for _, path := range []string{entryTemp, sizeTemp, filepath.Join(cache.dir, ".writing")} {
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Errorf("interrupted write survived recovery: %s: %v", path, err)
			}
		}
		ghCacheBoundaryTotal(t, cache)
		ghCacheBoundaryHit(t, cache, "/keep", ghRelayBody)
	}
	lockAfter, err := os.Stat(filepath.Join(cache.dir, ".lock"))
	if err != nil || !os.SameFile(lockBefore, lockAfter) {
		t.Errorf("recovery replaced the stable lock: %v", err)
	}
}

func TestTheCacheRecoveryPreservesActiveWritersAndUnrelatedFiles(t *testing.T) {
	t.Parallel()
	cache := ghCacheBoundary(t)
	ghCacheBoundaryStore(t, cache, "/keep", ghRelayBody)
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".entry-not-a-temporary", ".size-settings", ".entry-", ".unrelated"} {
		if err := os.WriteFile(filepath.Join(cache.dir, name), []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(cache.dir, ".entry-901")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(cache.dir, ".size-902"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache.dir, ".entry-903"), []byte("not private"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(cache.dir, ".entry-903"), 0o644); err != nil {
		t.Fatal(err)
	}
	held := ghHoldRelayLock(t, cache.dir)
	for _, name := range []string{".writing", ".entry-904", ".size-905"} {
		if err := os.WriteFile(filepath.Join(cache.dir, name), []byte("active writer"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := &ghLockWaitContext{Context: testwait.Context(t), waiting: make(chan struct{})}
	finished := make(chan error, 1)
	go func() {
		data, err := os.ReadFile(filepath.Join(cache.dir, ghCacheKey(ghCacheBoundaryRequest(t, "/keep"))))
		if err == nil {
			err = cache.store(ctx, ghCacheKey(ghCacheBoundaryRequest(t, "/next")), data)
		}
		finished <- err
	}()
	testwait.Receive(t, "recovery to wait for the active writer", ctx.waiting)
	for _, name := range []string{".writing", ".entry-904", ".size-905"} {
		if _, err := os.Stat(filepath.Join(cache.dir, name)); err != nil {
			t.Fatalf("recovery touched an active writer's file: %s: %v", name, err)
		}
	}
	held.requireHeld(t)
	held.release()
	if err := testwait.Receive(t, "recovery after the writer releases its lock", finished); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".writing", ".entry-904", ".size-905"} {
		if _, err := os.Lstat(filepath.Join(cache.dir, name)); !os.IsNotExist(err) {
			t.Errorf("orphan survived the writer's end: %s: %v", name, err)
		}
	}
	for _, name := range []string{".entry-not-a-temporary", ".size-settings", ".entry-", ".unrelated", ".entry-901", ".size-902", ".entry-903"} {
		if _, err := os.Lstat(filepath.Join(cache.dir, name)); err != nil {
			t.Errorf("recovery removed an unrelated or unsafe file: %s: %v", name, err)
		}
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "outside" {
		t.Errorf("recovery followed a symbolic link: %q, %v", data, err)
	}
	ghCacheBoundaryTotal(t, cache)
}

func TestTheCacheMarksAWriteBeforeCreatingItsTemporaries(t *testing.T) {
	t.Parallel()
	cache := ghCacheBoundary(t)
	path := ghCacheBoundaryStore(t, cache, "/keep", ghRelayBody)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sizePath := filepath.Join(cache.dir, ".size")
	if err := os.Remove(sizePath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(sizePath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := cache.store(testwait.Context(t), filepath.Base(path), data); err == nil {
		t.Fatal("the obstructed write unexpectedly succeeded")
	}
	if _, err := os.Stat(filepath.Join(cache.dir, ".writing")); err != nil {
		t.Fatalf("a failed write left no recovery marker: %v", err)
	}
	if err := os.Remove(sizePath); err != nil {
		t.Fatal(err)
	}
	if err := cache.store(testwait.Context(t), filepath.Base(path), data); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cache.dir, ".writing")); !os.IsNotExist(err) {
		t.Errorf("a completed write kept its recovery marker: %v", err)
	}
	ghCacheBoundaryTotal(t, cache)
}
