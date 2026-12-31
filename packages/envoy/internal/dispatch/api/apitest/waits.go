//go:build testhooks

package apitest

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func WaitUntil(t *testing.T, what string, condition func() bool) {
	t.Helper()
	testwait.Until(t, what, func() (bool, bool) {
		held := condition()
		return held, held
	})
}

func AwaitParked(t *testing.T, what string, id uint64, state, in string, refuted func() string) {
	t.Helper()
	parked := fmt.Sprintf("goroutine %d [%s", id, state)
	testwait.Until(t, what+" parked in "+state+" inside "+in+" (its goroutine's trace)", func() (string, bool) {
		if reason := refuted(); reason != "" {
			t.Fatal(reason)
		}
		trace := goroutineTrace(id)
		return trace, strings.HasPrefix(trace, parked) && strings.Contains(trace, in+"(")
	})
}

const WorkWaitState = "chan receive"

func WaitParkedIn(t *testing.T, what string, wait func(), in, still string) <-chan struct{} {
	t.Helper()
	ids, waited := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(waited)
		ids <- goroutinetest.ID()
		wait()
	}()
	id := testwait.Receive(t, what+"'s goroutine to start", ids)
	AwaitParked(t, what, id, WorkWaitState, in, func() string {
		select {
		case <-waited:
			return what + " returned while " + still
		default:
			return ""
		}
	})
	return waited
}

func goroutineTrace(id uint64) string {
	header := fmt.Sprintf("goroutine %d [", id)
	for _, trace := range goroutinetest.Traces() {
		if strings.HasPrefix(trace, header) {
			return trace
		}
	}
	return ""
}

const PastTheRun = 24 * time.Hour

func RunLeft(t *testing.T) time.Duration {
	t.Helper()
	if deadline, ok := t.Deadline(); ok {
		return time.Until(deadline)
	}
	return PastTheRun
}
