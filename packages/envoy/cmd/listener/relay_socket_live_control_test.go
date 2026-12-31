//go:build natslive

package main

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func socketLifecycleEvent(event listenertest.Event) bool {
	switch event.Kind {
	case listenertest.EventSocketCheckArmed, listenertest.EventSocketCheckCompleted, listenertest.EventSocketWatchExited:
		return true
	default:
		return false
	}
}

func (r *relayLiveRig) takeOperation(t *testing.T) {
	t.Helper()
	if !r.operation.TryLock() {
		t.Fatal("a live lifecycle operation is already in flight")
	}
}

func (r *relayLiveRig) signedCall(t *testing.T) func() {
	t.Helper()
	r.takeOperation(t)
	ready := false
	defer func() {
		if !ready {
			r.driver.stop(errors.New("signed call could not begin at a settled boundary"))
			r.operation.Unlock()
		}
	}()
	r.collect(t)
	if err := r.driver.beginCall(); err != nil {
		t.Fatal(err)
	}
	ready = true
	return func() {
		defer r.operation.Unlock()
		r.driver.calling = false
		if t.Failed() {
			r.driver.stop(errors.New("signed call failed"))
			return
		}
		if err := testwait.Context(t).Err(); err != nil {
			r.driver.stop(err)
		}
		r.collect(t)
	}
}

func (r *relayLiveRig) collect(t *testing.T) {
	t.Helper()
	for _, event := range r.controlA.Events(t, r.seqA) {
		r.seqA = event.Seq
		if socketLifecycleEvent(event) {
			r.driver.stop(fmt.Errorf("A owns an unexpected socket instance %d", event.SocketID))
			t.Fatalf("the live rig's sockets must all be on B: A recorded %+v", event)
		}
	}
	for _, event := range r.controlB.Events(t, r.seqB) {
		r.consume(t, event, "")
	}
}

func (r *relayLiveRig) consume(t *testing.T, event listenertest.Event, opening string) {
	t.Helper()
	r.seqB = event.Seq
	var err error
	if event.Kind == listenertest.EventSocketCheckArmed && r.driver.sockets[event.SocketID] == nil && opening != "" && event.SessionID == opening {
		err = r.driver.add(event)
	} else {
		err = r.driver.observe(event)
	}
	if err != nil {
		r.driver.stop(err)
		t.Fatal(err)
	}
}

func (r *relayLiveRig) await(t *testing.T, what, opening string, done func(listenertest.Event) bool) {
	t.Helper()
	_, found := r.controlB.AwaitWithin(t, testwait.Context(t), r.seqB, what, func(event listenertest.Event) bool {
		r.consume(t, event, opening)
		return done(event)
	})
	if !found {
		r.driver.stop(fmt.Errorf("missing %s before the shared give-up", what))
		t.Fatalf("the socket watcher supplied no %s before the shared give-up", what)
	}
}

func (r *relayLiveRig) awaitOpen(t *testing.T, session string, client *relaySocketClient) {
	t.Helper()
	r.await(t, "first arm of "+session, session, func(event listenertest.Event) bool {
		if event.Kind != listenertest.EventSocketCheckArmed || event.SessionID != session {
			return false
		}
		r.instances[client] = event.SocketID
		return true
	})
}

func (r *relayLiveRig) settle(t *testing.T) {
	t.Helper()
	if len(r.driver.pending) == 0 {
		return
	}
	r.await(t, "every due check's completion and rearm or watch exit", "", func(listenertest.Event) bool {
		return len(r.driver.pending) == 0
	})
}

func (r *relayLiveRig) step(t *testing.T) {
	t.Helper()
	r.takeOperation(t)
	finished := false
	defer func() {
		if !finished {
			r.driver.stop(errors.New("lifecycle step did not settle"))
		}
		r.operation.Unlock()
	}()
	r.collect(t)
	if err := testwait.Context(t).Err(); err != nil {
		r.driver.stop(err)
	}
	if err := r.driver.beginStep(); err != nil {
		t.Fatal(err)
	}
	at := r.driver.now.Add(time.Second)
	if err := r.driver.phase(at, true); err != nil {
		t.Fatal(err)
	}
	r.lifecycle.Set(at)
	r.controlA.SetNamedClock(t, "token-lifecycle", at)
	r.controlB.SetNamedClock(t, "token-lifecycle", at)
	r.settle(t)
	if r.driver.terminal == nil {
		if err := r.driver.phase(at, false); err != nil {
			t.Fatal(err)
		}
		r.controlB.SetNamedClock(t, "socket-check", at)
		r.settle(t)
	}
	r.driver.endStep(at)
	finished = true
}

func (r *relayLiveRig) stillOpen(t *testing.T, client *relaySocketClient, window time.Duration, what string) {
	t.Helper()
	until := r.lifecycle.Now().Add(window)
	socket := r.driver.sockets[r.instances[client]]
	for {
		if socket.exited || socket.result != nil {
			t.Fatalf("%s: the socket's watcher closed within %s, want it open", what, window)
		}
		select {
		case err := <-client.closed:
			r.driver.stop(err)
			t.Fatalf("%s: the socket closed within %s (%v), want it open", what, window, err)
		default:
		}
		if !r.lifecycle.Now().Before(until) {
			return
		}
		r.step(t)
	}
}

func (r *relayLiveRig) awaitClientExit(t *testing.T, client *relaySocketClient) {
	t.Helper()
	r.takeOperation(t)
	defer r.operation.Unlock()
	socket := r.driver.sockets[r.instances[client]]
	socket.expectExit = true
	if !socket.exited {
		r.await(t, "the client-closed socket's watch exit", "", func(listenertest.Event) bool { return socket.exited })
	}
}
