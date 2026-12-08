package main

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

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
	ghRelayRedirectUpstream(child, upstream)
	waits := map[string]chan struct{}{
		"repeat": make(chan struct{}), "canceled": make(chan struct{}), "deadline": make(chan struct{}),
	}
	passDeadline := make(chan func(error), 1)
	finished := make(chan string, 2)
	ghRelayWrapHandler(child, func(request *http.Request) *http.Request {
		name := request.Header.Get("X-Fixture-Request")
		if waiting := waits[name]; waiting != nil {
			ctx := request.Context()
			if name == "deadline" {
				deadline, pass, cancel := testwait.StandInDeadline(ctx)
				t.Cleanup(cancel)
				ctx = deadline
				passDeadline <- pass
			}
			request = request.WithContext(&ghLockWaitContext{Context: ctx, waiting: waiting})
		}
		return request
	}, func(request *http.Request) {
		finished <- request.Header.Get("X-Fixture-Request")
	})
	cache := ghCacheBoundary(t)
	relays.cache = cache
	finalizing := ghRelayFinalizeDeadline(t, cache)
	held := ghHoldRelayLock(t, cache.dir)
	request := func(name, path string) *http.Request {
		t.Helper()
		request := ghCacheBoundaryRequest(t, path)
		request.Header.Set("X-Fixture-Request", name)
		return request
	}
	requireAnswer := func(name string, received <-chan ghRelayAnswer, want string) {
		t.Helper()
		got := testwait.Receive(t, name+" to receive its complete HTTP answer", received)
		if got.err != nil || string(got.body) != want || got.response == nil || got.response.StatusCode != http.StatusOK {
			t.Fatalf("%s changed its HTTP answer: %d bytes, error %v, response %v", name, len(got.body), got.err, got.response)
		}
	}
	_, first := ghRelayStartRequest(t, config, request("first", uri))
	store := testwait.Receive(t, "the first completed answer to start finalization", finalizing)
	testwait.Receive(t, "the first store to wait on the held cache lock", store.waiting)
	requireAnswer("first", first, body)
	held.requireHeld(t)
	select {
	case name := <-finished:
		t.Fatalf("%s handler returned before publication", name)
	default:
	}
	for _, name := range []string{"canceled", "deadline"} {
		conn, received := ghRelayStartRequest(t, config, request(name, uri))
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
		if err := store.ctx.Err(); err != nil {
			t.Fatalf("%s waiter ended the original store: %v", name, err)
		}
		held.requireHeld(t)
	}
	if count := ghBudgetStored(t, budget).Count; count != 1 {
		t.Errorf("ended waiters retained budget reservations: count=%d, want 1", count)
	}
	_, repeat := ghRelayStartRequest(t, config, request("repeat", uri))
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
		_, received := ghRelayStartRequest(t, config, independent)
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
	tracked := &ghLockWaitContext{Context: testwait.Context(t), waiting: make(chan struct{})}
	request := ghCacheBoundaryRequest(t, uri).WithContext(tracked)
	received := make(chan *ghCacheRead, 1)
	go func() { received <- cache.request(request, nil) }()
	testwait.Receive(t, "the third lookup to wait for both publishers", tracked.waiting)
	one.store()
	one.release() // The handler's deferred release must not release the other publisher.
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
			next := ghCacheBoundaryRequest(t, "/not-stored").WithContext(testwait.Context(t))
			received := make(chan *ghCacheRead, 1)
			go func() { received <- cache.request(next, nil) }()
			miss := testwait.Receive(t, "the unstored capture to release a fresh lookup", received)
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
