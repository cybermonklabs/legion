package main

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func answeringRoleService(t *testing.T, machine string, answered func(error)) (*roleService, *natsgo.Conn) {
	t.Helper()
	url := testnats.URL(t)
	conn, responder := testnats.Connect(t, url), testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	t.Cleanup(responder.Close)
	service, err := newRoleService(func() *natsgo.Conn { return conn }, machine, nil)
	if err != nil {
		t.Fatal(err)
	}
	subject, err := native.RoleServiceSubject(native.RoleSendVerb, native.RoleCallerListener, service.identity, service.contextID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := responder.Subscribe(subject, func(msg *natsgo.Msg) {
		answered(errors.Join(msg.Respond([]byte("answered")), responder.Flush()))
	}); err != nil {
		t.Fatalf("serve the role service's subject: %v", err)
	}
	if err := responder.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the responder's subscription: %v", err)
	}
	return service, conn
}

//nolint:paralleltest // it counts the bytes the process allocated per call (runtime.ReadMemStats around them), which a test beside it would be counted into.
func TestACallToTheRoleServiceAllocatesNoSubscriptionChannelOfTheDefaultSize(t *testing.T) {
	service, _ := answeringRoleService(t, "role-call-bytes", func(error) {})
	ctx := testwait.Context(t)
	const calls = 64
	var before, after runtime.MemStats
	for call := range calls + 1 {
		if call == 1 {
			runtime.GC()
			runtime.ReadMemStats(&before)
		}
		if answer, err := service.ask(ctx, native.RoleSendVerb, nil, nil); err != nil || string(answer) != "answered" {
			t.Fatalf("call %d = %q, %v", call, answer, err)
		}
	}
	runtime.ReadMemStats(&after)
	if size := (after.TotalAlloc - before.TotalAlloc) / calls; size > 64<<10 {
		t.Fatalf("a call to the role service allocated %d bytes, want at most 64 KiB", size)
	}
}

type drainedOnceSent struct {
	context.Context
	sent  func() bool
	drain func()
}

func (c drainedOnceSent) Err() error {
	if c.sent() {
		c.drain()
	}
	return c.Context.Err()
}

func TestACallToTheRoleServiceReadsTheAnswerThatADrainLeftUnread(t *testing.T) {
	t.Parallel()
	responded := make(chan error, 1)
	service, conn := answeringRoleService(t, "role-call-drained", func(err error) { responded <- err })
	before := conn.Stats().OutMsgs
	drain := sync.OnceFunc(func() {
		if err := testwait.Receive(t, "the answer to reach the server", responded); err != nil {
			t.Fatalf("answer the call: %v", err)
		}
		if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("flush the connection before its drain: %v", err)
		}
		if err := conn.Drain(); err != nil {
			t.Fatalf("drain the connection: %v", err)
		}
		testwait.Until(t, "the drain to close the connection (the last read is its status)", func() (natsgo.Status, bool) {
			status := conn.Status()
			return status, status == natsgo.CLOSED
		})
	})
	ctx := drainedOnceSent{testwait.Context(t), func() bool { return conn.Stats().OutMsgs > before }, drain}
	if answer, err := service.ask(ctx, native.RoleSendVerb, nil, nil); err != nil || string(answer) != "answered" {
		t.Fatalf("the call = %q, %v; want the answer that waited", answer, err)
	}
}
