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
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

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
func TestTheCacheLockHolder(t *testing.T) {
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
	cmd := exec.CommandContext(testwait.Context(t), os.Args[0], "-test.run=^TestTheCacheLockHolder$")
	// The parent belongs to a shard, but the explicitly named lock holder
	// can be in any shard of the same test binary.
	env := slices.DeleteFunc(cmd.Environ(), func(entry string) bool {
		switch name, _, _ := strings.Cut(entry, "="); name {
		case "TEST_TOTAL_SHARDS", "TEST_SHARD_INDEX", "TEST_SHARD_STATUS_FILE":
			return true
		}
		return false
	})
	cmd.Env = append(env, "GOMAXPROCS=1", "TEST_GH_RELAY_LOCK_PATH="+path)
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

// A relay request whose context ended before the relay sent it reaches no upstream: the relay
// aborts it with no HTTP status and counts nothing.
func TestARelayRequestThatEndedBeforeItWasSentIsNeitherSentNorCounted(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"cancellation", "deadline"} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			call := ghCallForTest(t, nil)
			relay := &ghRelay{owner: &ghRelays{call: call}, transport: &http.Transport{}}
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			var ended context.Context = ctx
			wantError := context.Canceled
			if end == "deadline" {
				deadline, pass, cleanup := testwait.StandInDeadline(ctx)
				defer cleanup()
				pass(context.DeadlineExceeded)
				ended, wantError = deadline, context.DeadlineExceeded
			} else {
				cancel()
			}
			if err := ended.Err(); !errors.Is(err, wantError) {
				t.Fatalf("the request's context ended with %v, want %v", err, wantError)
			}
			response := httptest.NewRecorder()
			response.Code = 0
			request := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/acme/widgets", nil).WithContext(ended)
			func() {
				defer func() {
					if cause := recover(); cause != http.ErrAbortHandler {
						t.Errorf("the ended request's handler ended with %v, want http.ErrAbortHandler", cause)
					}
				}()
				relay.ServeHTTP(response, request)
			}()
			if response.Code != 0 {
				t.Errorf("the ended request was answered with HTTP %d, want no answer", response.Code)
			}
			line := ghReportLine(t, call, true)
			if number(line, "rest") != 0 {
				t.Errorf("the ended request was counted as an upstream attempt: %v", line)
			}
			ghRelayWantTotals(t, []map[string]any{line}, 0, 0)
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

func TestTheRelayStreamsUntilDisconnectOrClose(t *testing.T) {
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
				// The upstream aborts its response once its request is cancelled, as an upstream does
				// whose client went away: a handler that returned would end the chunked body cleanly, and
				// the relay could read that end and pass gh a complete response before it closes.
				upstream, roots := ghRelayUpstream(t, func(w http.ResponseWriter, request *http.Request) {
					defer close(canceled)
					_, _ = io.WriteString(w, "before\n")
					w.(http.Flusher).Flush()
					select {
					case <-resume:
					case <-request.Context().Done():
						panic(http.ErrAbortHandler)
					}
					_, _ = io.WriteString(w, "after\n")
					w.(http.Flusher).Flush()
					<-request.Context().Done()
					panic(http.ErrAbortHandler)
				})
				call := ghCallForTest(t, nil)
				relays := call.relays
				_, routed := gitCredentialBundle(t)
				environ, err := relays.child([]string{"GH_CONFIG_DIR=" + routed, "SSL_CERT_FILE=" + roots}, route.kind)
				if err != nil {
					t.Fatal(err)
				}
				child := relays.children[0]
				child.transport.TLSClientConfig.ServerName = "example.com"
				requestContext := make(chan context.Context, 1)
				ghRelayWrapHandler(child, func(request *http.Request) *http.Request {
					requestContext <- request.Context()
					return request
				}, nil)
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
					t.Fatalf("the outstanding request did not stream its first bytes: %q, %v", before, err)
				}
				requestCtx := testwait.Receive(t, "the active relay request's context", requestContext)
				close(resume)
				after := make([]byte, len("after\n"))
				if _, err := io.ReadFull(response.Body, after); err != nil || string(after) != "after\n" {
					t.Fatalf("gh could not keep reading its outstanding request: %q, %v", after, err)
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
	for _, outcome := range []string{"revalidate", "shutdown", "deadline"} {
		t.Run(outcome, func(t *testing.T) {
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
			requestContext := make(chan context.Context, 2)
			finished := make(chan struct{}, 1)
			child := relays.children[0]
			ghRelayWrapHandler(child, func(request *http.Request) *http.Request {
				requestContext <- request.Context()
				return request
			}, func(*http.Request) { finished <- struct{}{} })
			ghRelayRedirectUpstream(child, upstream)
			cache := ghCacheBoundary(t)
			relays.cache = cache
			started := ghRelayFinalizeDeadline(t, cache)
			held := ghHoldRelayLock(t, cache.dir)
			request := ghCacheBoundaryRequest(t, "/repos/acme/widgets/big/262144")
			requireAnswer := func(received <-chan ghRelayAnswer) {
				t.Helper()
				got := testwait.Receive(t, "gh to receive the complete known-length answer", received)
				if got.err != nil || string(got.body) != body {
					t.Fatalf("answer has %d bytes, want %d: %v", len(got.body), len(body), got.err)
				}
				if got.response.StatusCode != http.StatusOK ||
					got.response.Header.Get("ETag") != ghRelayETag ||
					got.response.Header.Get("Content-Type") != "application/json" ||
					got.response.ContentLength != int64(len(body)) {
					t.Fatalf("answer changed status or headers: %d %v", got.response.StatusCode, got.response.Header)
				}
			}
			_, received := ghRelayStartRequest(t, config, request)
			finalizing := testwait.Receive(t, "the completed answer to start finalization", started)
			testwait.Receive(t, "the completed store to find the other process's lock held", finalizing.waiting)
			requireAnswer(received)
			held.requireHeld(t)
			select {
			case <-finished:
				t.Fatal("handler returned before the cache lock was released")
			default:
			}
			if outcome == "revalidate" {
				held.release()
				testwait.Receive(t, "the handler to finish cache finalization", finished)
				_, repeated := ghRelayStartRequest(t, config, request)
				requireAnswer(repeated)
				testwait.Receive(t, "the revalidation handler to finish", finished)
				if count := attempts.Load(); count != 2 {
					t.Errorf("made %d upstream requests, want one initial request and one revalidation", count)
				}
				line := ghReportLine(t, relays.call, true)
				ghRelayWantTotals(t, []map[string]any{line}, 1, 1)
				if line["cache_errors"] != float64(0) {
					t.Errorf("cache finalization failed after lock release: %v", line)
				}
				return
			}
			ctx := testwait.Receive(t, "the observed relay request's context", requestContext)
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
			if outcome == "deadline" {
				finalizing.pass(context.DeadlineExceeded)
				wantErrors = 1
			} else {
				// Negative control: the same held lock permits storage before the deadline.
				held.release()
			}
			testwait.Receive(t, "the handler to finish cache finalization", finished)
			testwait.Receive(t, "finalization to finish before relay shutdown returns", closed)
			line := ghReportLine(t, relays.call, true)
			if line["cache_errors"] != wantErrors {
				t.Errorf("final counts lost the cache-store outcome: %v", line)
			}
			ghRelayWantTotals(t, []map[string]any{line}, 1, 0)
			if _, err := os.Stat(relays.dir); !os.IsNotExist(err) {
				t.Errorf("relay directory survived finalization and shutdown: %v", err)
			}
			if outcome == "deadline" {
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

//nolint:paralleltest // it replaces ghOpenAt to observe the exact request's lock open.
func TestTheCacheLockPermitsRelayShutdown(t *testing.T) {
	var sent atomic.Int32
	upstream, roots := ghRelayUpstream(t, func(w http.ResponseWriter, request *http.Request) {
		sent.Add(1)
		w.WriteHeader(http.StatusOK)
	})
	relays, config := ghRelayPeer(t, roots)
	child := relays.children[0]
	ghRelayRedirectUpstream(child, upstream)
	cache := ghCacheBoundary(t)
	path := ghCacheBoundaryStore(t, cache, "/pending", ghRelayBody)
	if err := os.WriteFile(path, []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	relays.cache = cache
	held := ghHoldRelayLock(t, cache.dir)
	waiting := make(chan struct{})
	openAt := ghOpenAt
	var opens atomic.Int32
	ghOpenAt = func(parent int, name string) (int, error) {
		fd, err := openAt(parent, name)
		if err == nil && name == ".lock" && opens.Add(1) == 1 {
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
	testwait.Receive(t, "the relay request to open the held lock", waiting)
	closed := make(chan struct{})
	go func() { relays.close(); close(closed) }()
	testwait.Receive(t, "relay shutdown while the other process still holds its lock", closed)
	held.requireHeld(t)
	if got := sent.Load(); got != 0 {
		t.Errorf("upstream received %d requests, want 0", got)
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
		// ghReplaceFile is writing a temporary, the record of finished reads' among them. Even a
		// plausible .size must be recounted.
		entryTemp := filepath.Join(cache.dir, ".entry-"+strconv.Itoa(cycle))
		sizeTemp := filepath.Join(cache.dir, ".size-"+strconv.Itoa(cycle))
		readsTemp := filepath.Join(cache.dir, ghCacheReadsFile+"-"+strconv.Itoa(cycle))
		for path, data := range map[string][]byte{
			filepath.Join(cache.dir, ".writing"): nil,
			entryTemp:                            []byte(strings.Repeat("x", 32<<10)),
			sizeTemp:                             []byte("uncommitted total"),
			readsTemp:                            []byte(strings.Repeat("r", 64)),
			filepath.Join(cache.dir, ".size"):    []byte("0"),
		} {
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// Negative control: an ordinary revalidated hit neither scans nor reclaims orphans.
		ghCacheBoundaryHit(t, cache, "/keep", ghRelayBody)
		for _, path := range []string{entryTemp, sizeTemp, readsTemp} {
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("a normal hit reclaimed an orphan: %v", err)
			}
		}
		ghCacheBoundaryStore(t, cache, "/next", ghRelayBody)
		for _, path := range []string{entryTemp, sizeTemp, readsTemp, filepath.Join(cache.dir, ".writing")} {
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
	for _, name := range []string{".entry-not-a-temporary", ".size-settings", ".entry-", ".unrelated", ghCacheReadsFile} {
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
	for _, name := range []string{".entry-not-a-temporary", ".size-settings", ".entry-", ".unrelated", ghCacheReadsFile, ".entry-901", ".size-902", ".entry-903"} {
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

// A `legion gh` killed while it writes the pod's record of finished reads leaves the record's
// temporary and the cache's write marker, and the next store reclaims both. A write of the record
// that finishes leaves no marker, so the store after it needs no scan.
func TestTheNextStoreReclaimsAKilledWriteOfTheRecordOfFinishedReads(t *testing.T) {
	t.Parallel()
	cache := ghCacheBoundary(t)
	ghCacheBoundaryStore(t, cache, "/keep", ghRelayBody)
	marker := filepath.Join(cache.dir, ".writing")
	ghFinishedRead(t, ghCallInPod(t, cache.dir), "actions/jobs/6/logs", http.StatusFound)
	if _, err := os.Lstat(marker); !os.IsNotExist(err) {
		t.Fatalf("a finished write of the record kept a recovery marker: %v", err)
	}
	killed := ghCallInPod(t, cache.dir)
	var leftover string
	killed.relays.cache.replaceRecord = func(path, prefix string, data []byte) error {
		temporary, err := os.CreateTemp(filepath.Dir(path), prefix)
		if err != nil {
			return err
		}
		leftover = temporary.Name()
		_, err = temporary.Write(data)
		return errors.Join(err, temporary.Close(), errors.New("killed before its rename"))
	}
	ghFinishedRead(t, killed, "actions/jobs/7/logs", http.StatusFound)
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("a killed write of the record left no recovery marker: %v", err)
	}
	ghCacheBoundaryStore(t, cache, "/next", ghRelayBody)
	for _, path := range []string{leftover, marker} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("the killed write's leftover survived the next store: %s: %v", path, err)
		}
	}
	ghCacheBoundaryTotal(t, cache)
}

// A marker an earlier writer left is that writer's: a write of the record that finishes keeps it,
// so the next store still reclaims that writer's temporary.
func TestAWriteOfTheRecordOfFinishedReadsKeepsAnEarlierWritersMarker(t *testing.T) {
	t.Parallel()
	cache := ghCacheBoundary(t)
	ghCacheBoundaryStore(t, cache, "/keep", ghRelayBody)
	marker := filepath.Join(cache.dir, ".writing")
	orphan := filepath.Join(cache.dir, ".entry-7")
	for _, path := range []string{marker, orphan} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	call := ghCallInPod(t, cache.dir)
	ghFinishedRead(t, call, "actions/jobs/7/logs", http.StatusFound)
	wantRoute(t, ghReportLine(t, call, true), "actions/jobs/*/logs", map[string]int{"charged": 1, "first": 1})
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("a write of the record removed an earlier writer's marker: %v", err)
	}
	ghCacheBoundaryStore(t, cache, "/next", ghRelayBody)
	for _, path := range []string{orphan, marker} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("the earlier writer's leftover survived the next store: %s: %v", path, err)
		}
	}
	ghCacheBoundaryTotal(t, cache)
}
