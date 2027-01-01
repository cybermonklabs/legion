package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestNormalIdleCapturesThePrivateProjectsConnectionAfterItsWritersActualReturn(t *testing.T) {
	t.Parallel()
	stopped, captured := make(chan struct{}), make(chan struct{})
	state := &startupState{privateProjectsStopped: stopped, privateProjectsCaptured: func() { close(captured) }}
	continuation := state.normalIdleContinuation()
	ids, done := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(done)
		ids <- goroutinetest.ID()
		continuation.normalIdle()
	}()
	id := testwait.Receive(t, "the normal-idle continuation to start", ids)
	testwait.Until(t, "the normal-idle continuation to wait for the private-projects writer", func() (string, bool) {
		select {
		case <-done:
			t.Fatal("the normal-idle continuation returned while the private-projects writer had not returned")
		case <-captured:
			t.Fatal("the normal-idle continuation captured the private-projects connection while its writer had not returned")
		default:
		}
		trace, live := goroutinetest.Trace(id)
		header, _, _ := strings.Cut(trace, "\n")
		return trace, live && strings.Contains(header, "[chan receive") && strings.Contains(trace, ".normalIdleContinuation.func1(")
	})
	close(stopped)
	testwait.Receive(t, "the private-projects connection's capture after the writer's actual return", captured)
	testwait.Receive(t, "the normal-idle continuation after the private-projects capture", done)
}
