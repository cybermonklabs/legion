package bus

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestDrainCountsOnlyTheMessagesNoHandlerTook(t *testing.T) {
	// Not parallel: the lifecycle rows reload their own server's credential grants.
	t.Run("C-DONE", func(t *testing.T) {
		r := newRoleChannelRig(t, roleQueueSettings{}, nil)
		r.send(t, 4)
		for i := range 4 {
			if got := testwait.Receive(t, "C-DONE: FIFO delivery", r.taken); got != fmt.Sprint(i) {
				t.Fatalf("C-DONE: delivery %d = %q", i, got)
			}
		}
		d := r.client.BeginRoleLaneDrain(10 * time.Second)
		testwait.Receive(t, "C-DONE: own work and native sources to complete without moving the share clock", d.CountReady)
		if n, measured := d.Untaken(); !measured || n != 0 {
			t.Fatalf("C-DONE: U=%d measured=%t, want a measured zero", n, measured)
		}
	})
	for _, name := range []string{"C-EARLY", "C-BLOCKED", "C-RETURNED"} {
		t.Run(name, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			let := sync.OnceFunc(func() { close(release) })
			t.Cleanup(let)
			settings := roleQueueSettings{}
			handler := func(*nats.Msg) { close(entered); <-release }
			if name == "C-RETURNED" {
				handler = func(*nats.Msg) {}
				settings.beforeLeave = func() { close(entered); <-release }
			}
			r := newRoleChannelRig(t, settings, handler)
			messages := 4
			if name == "C-RETURNED" {
				messages = 1
			}
			r.send(t, messages)
			testwait.Receive(t, name+": the callback ownership boundary", entered)
			d := r.begin(t, name)
			select {
			case <-d.CountReady:
				t.Fatal(name + ": native drain completion bypassed owned callback or FIFO work")
			default:
			}
			r.cut(t, name, d)
			if n, measured := d.Untaken(); !measured || n != messages-1 {
				t.Fatalf("%s: U=%d measured=%t, want %d excluding the worker-owned message", name, n, measured, messages-1)
			}
			if got := r.entries.Load(); got != 1 {
				t.Fatalf("%s: outer pending ownership=%d, want one callback", name, got)
			}
			let()
			testwait.Receive(t, name+": worker to finish after the outer leave", r.client.roleQueue.Load().workerDone)
			if got := r.entries.Load(); got != 0 {
				t.Fatalf("%s: outer pending ownership leaked %d", name, got)
			}
		})
	}
	t.Run("C-TRANSIT", func(t *testing.T) {
		held, release := make(chan struct{}), make(chan struct{})
		let := sync.OnceFunc(func() { close(release) })
		t.Cleanup(let)
		var once sync.Once
		r := newRoleChannelRig(t, roleQueueSettings{afterReceive: func() { once.Do(func() { close(held); <-release }) }}, nil)
		r.send(t, 1)
		testwait.Receive(t, "C-TRANSIT: receive before append", held)
		d := r.begin(t, "C-TRANSIT")
		r.clock.Set(r.start.Add(7 * time.Second))
		q := r.client.roleQueue.Load()
		testwait.Eventually(t, "C-TRANSIT: worker admission to freeze", func() bool { q.mu.Lock(); defer q.mu.Unlock(); return q.frozen })
		select {
		case <-d.CountReady:
			t.Fatal("C-TRANSIT: CountReady preceded the received-message handoff")
		default:
		}
		let()
		testwait.Receive(t, "C-TRANSIT: settled handoff and CountReady", d.CountReady)
		if n, _ := d.Untaken(); n != 1 {
			t.Fatalf("C-TRANSIT: U=%d, want the one received-but-not-appended message", n)
		}
	})
	t.Run("C-SELECTED", func(t *testing.T) {
		held, release := make(chan struct{}), make(chan struct{})
		let := sync.OnceFunc(func() { close(release) })
		t.Cleanup(let)
		var once sync.Once
		r := newRoleChannelRig(t, roleQueueSettings{beforeTake: func() { once.Do(func() { close(held); <-release }) }}, nil)
		r.send(t, 1)
		testwait.Receive(t, "C-SELECTED: worker before pop and enter", held)
		d := r.begin(t, "C-SELECTED")
		r.cut(t, "C-SELECTED", d)
		if n, _ := d.Untaken(); n != 1 {
			t.Fatalf("C-SELECTED: U=%d, want the still-queued message", n)
		}
		let()
		testwait.Receive(t, "C-SELECTED: frozen worker exit", r.client.roleQueue.Load().workerDone)
		select {
		case value := <-r.taken:
			t.Fatalf("C-SELECTED: handler started after freeze with %q", value)
		default:
		}
	})
	for _, name := range []string{"C-LOCK", "C-POSTCUT", "C-BARRIER"} {
		t.Run(name, func(t *testing.T) { roleChannelNativeLockCut(t, name) })
	}
	t.Run("C-PONG", func(t *testing.T) {
		proxy := testnats.StartProxy(t, testnats.URL(t))
		r := newRoleChannelRigAt(t, proxy.URL(), roleQueueSettings{}, nil)
		proxy.FreezeServerReplies()
		t.Cleanup(proxy.Restore)
		d := r.begin(t, "C-PONG")
		r.cut(t, "C-PONG", d)
		if n, measured := d.Untaken(); !measured || n != 0 {
			t.Fatalf("C-PONG: U=%d measured=%t", n, measured)
		}
		proxy.Restore()
	})
	for _, name := range []string{"C-BYTES", "C-HEADERS", "C-MESSAGES"} {
		t.Run(name, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			let := sync.OnceFunc(func() { close(release) })
			t.Cleanup(let)
			msg := &nats.Msg{Subject: contracts.RoleTopicPrefix + "owned-limits", Data: []byte("a"), Header: nats.Header{"X-Weight": {"encoded"}}}
			weight := msg.Size() - len(msg.Subject) - len(msg.Reply)
			settings := roleQueueSettings{messages: 4, bytes: 2 * weight}
			if name == "C-MESSAGES" {
				settings.messages, settings.bytes = 2, RoleLanePendingBytes
			}
			if name == "C-HEADERS" {
				settings.bytes = 2*weight - 1
			}
			var once sync.Once
			r := newRoleChannelRig(t, settings, func(*nats.Msg) { once.Do(func() { close(entered) }); <-release })
			q := r.client.roleQueue.Load()
			publish := func() {
				t.Helper()
				if err := r.publisher.PublishMsg(msg); err != nil {
					t.Fatal(err)
				}
				if err := r.publisher.FlushWithContext(testwait.Context(t)); err != nil {
					t.Fatal(err)
				}
			}
			publish()
			testwait.Receive(t, name+": first charged running callback", entered)
			publish()
			wantRefused := uint64(0)
			if name == "C-HEADERS" {
				wantRefused = 1
			}
			testwait.Eventually(t, name+": second envelope intake", func() bool { return q.received.Load() == 2 })
			if got := q.refusals.Load(); got != wantRefused {
				t.Fatalf("%s: exact boundary/header refusal count=%d, want %d", name, got, wantRefused)
			}
			if name != "C-HEADERS" {
				publish()
				wantRefused = 1
			}
			testwait.Eventually(t, name+": exact one-over refusal", func() bool { return q.refusals.Load() == wantRefused })
			q.mu.Lock()
			charged := q.chargedMessages
			q.mu.Unlock()
			wantCharged := 2
			if name == "C-HEADERS" {
				wantCharged = 1
			}
			if charged != wantCharged {
				t.Fatalf("%s: charged messages=%d, want %d including the running callback", name, charged, wantCharged)
			}
			d := r.begin(t, name)
			r.cut(t, name, d)
			if n, _ := d.Untaken(); n != wantCharged-1 {
				t.Fatalf("%s: U=%d includes a refusal or callback, want %d", name, n, wantCharged-1)
			}
			let()
		})
	}
	t.Run("C-RETRY", roleChannelRetryAndReplacementKeepOneFIFO)
	t.Run("C-LATE", roleChannelRejectsLateBind)
	t.Run("C-DROPS", roleChannelKeepsNativeDropsSeparate)
	t.Run("C-CREDENTIAL", roleChannelCutDoesNotWaitForCredential)
	t.Run("C-EXITS", func(t *testing.T) {
		r := newRoleChannelRig(t, roleQueueSettings{}, nil)
		d := r.client.BeginRoleLaneDrain(10 * time.Second)
		r.client.Close()
		testwait.Receive(t, "C-EXITS: close's memoized terminal count", d.CountReady)
		for range 2 {
			if again := r.client.BeginRoleLaneDrain(time.Second); again != d {
				t.Fatal("C-EXITS: a repeated terminal drain created another handle")
			}
			if n, measured := d.Untaken(); n != 0 || !measured {
				t.Fatalf("C-EXITS: terminal U changed: %d %t", n, measured)
			}
		}
		testwait.Receive(t, "C-EXITS: intake exit", r.client.roleQueue.Load().intakeDone)
		testwait.Receive(t, "C-EXITS: worker exit", r.client.roleQueue.Load().workerDone)
	})
	t.Run("C-CORE", func(t *testing.T) {
		r := newRoleChannelRig(t, roleQueueSettings{}, nil)
		core, err := Connect([]string{r.publisher.ConnectedUrl()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(core.Close)
		entered, release := make(chan struct{}), make(chan struct{})
		let := sync.OnceFunc(func() { close(release) })
		t.Cleanup(let)
		var once sync.Once
		sub, err := core.SubscribeCore("notifications.team.ordinary", func(*nats.Msg) { once.Do(func() { close(entered) }); <-release })
		if err != nil {
			t.Fatal(err)
		}
		if err := core.Connection().FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			if err := r.publisher.Publish("notifications.team.ordinary", nil); err != nil {
				t.Fatal(err)
			}
		}
		testwait.Receive(t, "C-CORE: ordinary callback entry", entered)
		if err := r.publisher.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		if err := core.Connection().FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		if count, _, err := sub.Pending(); err != nil || count != 3 {
			t.Fatalf("C-CORE: native Pending=%d %v, want the callback plus two queued", count, err)
		}
		let()
		// The real durable-consumer isolation assertions use the existing session fixture.
		t.Run("session_consumer", TestASessionConsumerFiltersOnBothFormsOfEachTopic)
	})
}

type roleChannelRig struct {
	client    *Client
	publisher *nats.Conn
	clock     *clocktest.Fake
	start     time.Time
	taken     chan string
	entries   atomic.Int64
}

func newRoleChannelRig(t *testing.T, settings roleQueueSettings, handler nats.MsgHandler) *roleChannelRig {
	t.Helper()
	return newRoleChannelRigAt(t, testnats.URL(t), settings, handler)
}

func newRoleChannelRigAt(t *testing.T, uri string, settings roleQueueSettings, handler nats.MsgHandler, options ...ConnectOption) *roleChannelRig {
	t.Helper()
	r := &roleChannelRig{start: time.Now(), taken: make(chan string, 256)}
	r.clock = clocktest.New(r.start)
	if handler == nil {
		handler = func(msg *nats.Msg) { r.taken <- string(msg.Data) }
	}
	settings.enter = func() { r.entries.Add(1) }
	settings.leave = func() { r.entries.Add(-1) }
	options = append(options, WithClock(r.clock), clientOption(func(opts *connectOpts) { opts.roleQueue = settings }))
	client, _, err := ConnectRoleLane([]string{uri}, "owned-channel", handler, options...)
	if err != nil {
		t.Fatal(err)
	}
	r.client = client
	t.Cleanup(client.Close)
	lookup := parseConnectOptions(options).environment
	if lookup == nil {
		lookup = os.LookupEnv
	}
	r.publisher, err = Dial("role-channel-test-publisher", []string{uri}, lookup)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.publisher.Close)
	return r
}

func (r *roleChannelRig) send(t *testing.T, n int) {
	t.Helper()
	for i := range n {
		if err := r.publisher.Publish(contracts.RoleTopicPrefix+"owned-limits", []byte(fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.publisher.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if err := r.client.Connection().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
}

func (r *roleChannelRig) begin(t *testing.T, prefix string) *RoleLaneDrain {
	t.Helper()
	d := r.client.BeginRoleLaneDrain(10 * time.Second)
	r.clock.AwaitArmedAt(t, prefix+": share timer armed before native drain prologue", r.start.Add(7*time.Second))
	return d
}

func (r *roleChannelRig) cut(t *testing.T, prefix string, d *RoleLaneDrain) {
	t.Helper()
	r.clock.Set(r.start.Add(7 * time.Second))
	testwait.Receive(t, prefix+": final CountReady", d.CountReady)
}

func roleChannelNativeLockCut(t *testing.T, prefix string) {
	t.Helper()
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	entered, releaseHandler := make(chan struct{}), make(chan struct{})
	letHandler := sync.OnceFunc(func() { close(releaseHandler) })
	t.Cleanup(letHandler)
	var once sync.Once
	logs := captureLogs()
	r := newRoleChannelRigAt(t, hold.URL(), roleQueueSettings{}, func(*nats.Msg) { once.Do(func() { close(entered) }); <-releaseHandler }, WithLogger(logs.logger))
	r.send(t, 4)
	testwait.Receive(t, prefix+": first callback entry", entered)
	conn := r.client.Connection()
	callbackDone := make(chan struct{}, 64)
	callback := conn.Opts.AsyncErrorCB
	conn.SetErrorHandler(func(nc *nats.Conn, sub *nats.Subscription, err error) {
		callback(nc, sub, err)
		if errors.Is(err, nats.ErrSlowConsumer) {
			callbackDone <- struct{}{}
		}
	})
	r.client.subscriptionsMu.Lock()
	sub := r.client.subscriptions[coreSubscription].active
	r.client.subscriptionsMu.Unlock()
	letNative := hold.HoldWriteLockUnfrozen(t, conn)
	t.Cleanup(letNative)
	d := r.begin(t, prefix)
	r.cut(t, prefix, d)
	if n, measured := d.Untaken(); n != 3 || !measured {
		t.Fatalf("%s: U=%d measured=%t, want three queued messages before native release", prefix, n, measured)
	}
	select {
	case <-d.CleanupDone:
		t.Fatal(prefix + ": native cleanup completed while its lock was held")
	default:
	}
	before := r.client.SlowConsumers()
	beforeLogs := len(logs.recordsWithMsg(t, "envoy nats async error"))
	if err := r.publisher.Publish(contracts.RoleTopicPrefix+"owned-limits", []byte("after-cut")); err != nil {
		t.Fatal(err)
	}
	if err := r.publisher.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, prefix+": actual native slow-consumer callback completion", callbackDone)
	if dropped, err := sub.Dropped(); err != nil || dropped < 1 {
		t.Fatalf("%s: real post-cut native drop=%d %v", prefix, dropped, err)
	}
	if n, _ := d.Untaken(); n != 3 {
		t.Fatalf("%s: post-cut arrival changed U to %d", prefix, n)
	}
	if got := r.client.SlowConsumers(); got != before {
		t.Fatalf("%s: post-cut callback changed incident count from %d to %d", prefix, before, got)
	}
	if got := len(logs.recordsWithMsg(t, "envoy nats async error")); got != beforeLogs {
		t.Fatalf("%s: post-cut callback emitted a false ERROR: %d to %d", prefix, beforeLogs, got)
	}
	q := r.client.roleQueue.Load()
	if got := len(q.incoming); got != 64 {
		t.Fatalf("%s: terminal barrier retained %d channel slots, want 64", prefix, got)
	}
	letNative()
	letHandler()
	testwait.Receive(t, prefix+": native cleanup after release", d.CleanupDone)
}
