package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
)

// The CodeGraph role reads the committed due chains (a scan pass) at its first pass and after each
// wake of DueChannel, never at a poll: a push, a gap or one of the role's own events wakes it, and
// no timer reads due chains (ruling 213 item 1). Its hub sends the wake again after each
// subscription and each resubscription of its LISTEN, so a mark committed while the role was not
// listening is read by the scan that follows the subscription (ruling 213 item 6): here a
// notification sent while the listener's connection is down is lost, and the resubscription's
// scan still comes.
//
// Fails where a poll pass scans due chains (the 30-second due scan), and where a resubscription
// sends no wake (the scan after the subscription never comes).
func TestCodegraphRoleScansDueChainsOnlyAfterItListensAndAtEachWake(t *testing.T) {
	pool := storetest.Open(t).Pool
	ctx, cancel := context.WithCancel(t.Context())
	var listenerPID atomic.Uint32
	hub := &pglisten.Hub{Owner: "codegraph wake test", Dial: func(dial context.Context) (*pgx.Conn, error) {
		conn, err := pool.Listener(dial)
		if err == nil {
			listenerPID.Store(conn.PgConn().PID())
		}
		return conn, err
	}}
	wake := hub.Wake(codegraphsched.DueChannel)
	poll := make(chan time.Time)
	passes := make(chan bool, 16)
	pass := func(_ context.Context, _ func(context.Context) error, scan bool) (<-chan struct{}, bool) {
		passes <- scan
		return nil, true
	}
	lease := func(_ time.Time, body func(context.Context, func(context.Context) error) time.Time) {
		body(ctx, func(context.Context) error { return ctx.Err() })
	}
	hubDone, loopDone := make(chan struct{}), make(chan struct{})
	go func() { defer close(hubDone); hub.Run(ctx) }()
	go func() { defer close(loopDone); codegraphPasses(ctx, lease, pass, wake, poll) }()
	t.Cleanup(func() { cancel(); <-loopDone; <-hubDone })

	next := func(event string, want bool) {
		t.Helper()
		select {
		case scan := <-passes:
			if scan != want {
				t.Fatalf("%s: a pass with scan=%t, want scan=%t", event, scan, want)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("%s: no pass in 30s", event)
		}
	}
	next("the role's first pass", true)
	next("the hub's first subscription", true)
	for i := range 3 {
		poll <- time.Now()
		next("poll "+string(rune('1'+i)), false)
	}

	if _, err := pool.Exec(ctx, `select pg_notify($1, '')`, codegraphsched.DueChannel); err != nil {
		t.Fatal(err)
	}
	next("a committed due mark's notification", true)

	pid := listenerPID.Load()
	if pid == 0 {
		t.Fatal("the hub dialled no listener connection")
	}
	var terminated bool
	if err := pool.QueryRow(ctx, `select pg_terminate_backend($1)`, int32(pid)).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("terminate the listener's backend %d: %t, %v", pid, terminated, err)
	}
	if _, err := pool.Exec(ctx, `select pg_notify($1, '')`, codegraphsched.DueChannel); err != nil {
		t.Fatal(err)
	}
	next("the resubscription after the listener's connection was lost", true)
	if listenerPID.Load() == pid {
		t.Fatalf("the hub still reports the terminated backend %d: the resubscription was not observed", pid)
	}
	poll <- time.Now()
	next("a poll after the resubscription", false)
}
