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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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

func (p *causePause) reachedBefore(t *testing.T, what string, done <-chan struct{}) bool {
	t.Helper()
	return closedFirst(t, what, p.reached, done)
}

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
