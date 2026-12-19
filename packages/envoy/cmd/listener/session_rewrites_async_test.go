//go:build testhooks

package main

import (
	"context"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// causePause holds a hook the first time it runs for one session, until the row releases it. A
// hook runs on whatever goroutine the code under test runs it on, so the pause calls nothing that
// ends the test: the row does what the moment needs on its own goroutine (a registration on the
// other listener, a freeze, a read) and then releases it. A hook that names no session calls it
// with "", which a pause made for "" takes.
type causePause struct {
	sessionID        string
	bound            context.Context
	reached, resumed chan struct{}
	reach, resume    sync.Once
}

func newCausePause(t *testing.T, sessionID string) *causePause {
	t.Helper()
	p := &causePause{sessionID: sessionID, bound: testwait.Context(t), reached: make(chan struct{}), resumed: make(chan struct{})}
	t.Cleanup(p.release)
	return p
}

// hold is the hook.
func (p *causePause) hold(sessionID string) {
	if sessionID != p.sessionID {
		return
	}
	first := false
	p.reach.Do(func() {
		close(p.reached)
		first = true
	})
	if !first {
		return
	}
	select {
	case <-p.resumed:
	case <-p.bound.Done():
	}
}

func (p *causePause) release() { p.resume.Do(func() { close(p.resumed) }) }

// reachedBefore waits until the hook holds, or until done closes because the work the hook is part
// of ended without it, and answers whether it holds.
func (p *causePause) reachedBefore(t *testing.T, what string, done <-chan struct{}) bool {
	t.Helper()
	return closedFirst(t, what, p.reached, done)
}

// closedFirst waits until want or done closes, and answers whether want did; want wins where both
// have.
func closedFirst(t *testing.T, what string, want, done <-chan struct{}) bool {
	t.Helper()
	var came bool
	testwait.Until(t, what, func() (string, bool) {
		select {
		case <-want:
			came = true
			return "it came", true
		default:
		}
		select {
		case <-done:
			return "the work it is part of returned first", true
		default:
		}
		return "neither has come", false
	})
	return came
}

// awaitInBackground runs the rewrites' await on a goroutine of its own, on the test's bound, and
// answers the channel its return closes: at once where the rewrites hold nothing, else once every
// rewrite they hold has ended. A row that waits for a rewrite's line or timer waits for that
// channel beside it, so a rewrite never asked for ends the wait.
func awaitInBackground(t *testing.T, rewrites *sessionRewrites) <-chan struct{} {
	t.Helper()
	ctx := testwait.Context(t)
	idle := make(chan struct{})
	go func() {
		defer close(idle)
		rewrites.await(ctx)
	}()
	return idle
}

// awaitWarnedOrIdle waits until warned counts more than before, or idle closes, and answers whether
// the count rose.
func awaitWarnedOrIdle(t *testing.T, what string, warned func() int, before int, idle <-chan struct{}) bool {
	t.Helper()
	var came bool
	testwait.Until(t, what, func() (string, bool) {
		if n := warned(); n > before {
			came = true
			return fmt.Sprintf("%d lines", n), true
		}
		select {
		case <-idle:
			return "the rewrites hold nothing", true
		default:
		}
		return "no line yet", false
	})
	return came || warned() > before
}

// armedOrIdle waits until n timers due at at are armed on fake, or idle closes, and answers whether
// the timers came.
func armedOrIdle(t *testing.T, what string, fake *clocktest.Fake, at time.Time, n int, idle <-chan struct{}) bool {
	t.Helper()
	var came bool
	testwait.Until(t, what, func() (string, bool) {
		armed := fake.Armed()
		if len(slices.DeleteFunc(slices.Clone(armed), func(due time.Time) bool { return !due.Equal(at) })) >= n {
			came = true
			return fmt.Sprintf("armed %v", armed), true
		}
		select {
		case <-idle:
			return fmt.Sprintf("the work returned, armed %v", armed), true
		default:
		}
		return fmt.Sprintf("armed %v", armed), false
	})
	return came
}

// routeCall is a request a row serves on a rig's routes on a goroutine of its own, so a hook can
// hold it: done closes once it is answered, and recorder holds the answer then.
type routeCall struct {
	done     chan struct{}
	recorder *httptest.ResponseRecorder
}

func sendAsync(rig *causeRig, method, path, body string) *routeCall {
	call := &routeCall{done: make(chan struct{})}
	go func() {
		defer close(call.done)
		call.recorder = rig.send(method, path, body, nil)
	}()
	return call
}

// httpCall is a request a row sends through a real HTTP server on a goroutine of its own: done
// closes once it is answered, and status and err hold its answer then.
type httpCall struct {
	done   chan struct{}
	status int
	err    error
}

func postThrough(server *httptest.Server, path, body string) *httpCall {
	call := &httpCall{done: make(chan struct{})}
	go func() {
		defer close(call.done)
		response, err := server.Client().Post(server.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			call.err = err
			return
		}
		_ = response.Body.Close()
		call.status = response.StatusCode
	}()
	return call
}
