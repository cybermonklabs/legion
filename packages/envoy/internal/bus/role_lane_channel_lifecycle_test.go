package bus

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func roleChannelRetryAndReplacementKeepOneFIFO(t *testing.T) {
	const prefix = "C-RETRY"
	seed, public := testnats.User(t)
	grant := func(queue string) string {
		return testnats.SubscribeGrantConfig(public, "_INBOX.>", contracts.RoleTopicPrefix+"> "+queue)
	}
	server, uri := testnats.StartConfig(t, grant(ListenerQueue("owned-channel")), []string{"-js"}, false)
	lookup := func(name string) (string, bool) {
		if name == "NATS_NKEY_SEED" {
			return seed, true
		}
		return "", false
	}
	entered, release := make(chan struct{}), make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	t.Cleanup(let)
	var once sync.Once
	heard := make(chan string, 16)
	r := newRoleChannelRigAt(t, uri, roleQueueSettings{}, func(msg *nats.Msg) { heard <- string(msg.Data); once.Do(func() { close(entered); <-release }) }, WithEnvironment(lookup))
	q := r.client.roleQueue.Load()
	r.send(t, 4)
	testwait.Receive(t, prefix+": initial machine fallback to deliver", entered)
	if err := server.Reload(t, testnats.SubscribeGrantConfig(public, "_INBOX.>")); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, prefix+": actual machine queue revocation", func() bool { return !r.client.CoreSubOK() })
	if err := server.Reload(t, grant(RoleLaneQueue)); err != nil {
		t.Fatal(err)
	}
	if err := r.client.ResendRefusedCore(); err != nil {
		t.Fatalf("%s: role retry: %v", prefix, err)
	}
	if !r.client.CoreSubOK() {
		t.Fatal(prefix + ": shared retry stayed refused while owned messages waited")
	}
	old := r.client.Connection()
	old.Close()
	testwait.Eventually(t, prefix+": replacement role subscription", func() bool { return r.client.Connection() != old && r.client.CoreSubOK() })
	if r.client.roleQueue.Load() != q {
		t.Fatal(prefix + ": recovery replaced the logical delivery queue")
	}
	if err := r.client.Connection().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	let()
	if err := r.publisher.Publish(contracts.RoleTopicPrefix+"owned-limits", []byte("marker")); err != nil {
		t.Fatal(err)
	}
	if err := r.publisher.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	var got []string
	for {
		value := testwait.Receive(t, prefix+": retained FIFO through marker", heard)
		if value == "marker" {
			break
		}
		got = append(got, value)
	}
	if want := []string{"0", "1", "2", "3"}; !slices.Equal(got, want) {
		t.Fatalf("%s: fallback/retry/replacement delivered %q, want %q once in FIFO order", prefix, got, want)
	}
	d := r.client.BeginRoleLaneDrain(10 * time.Second)
	testwait.Receive(t, prefix+": complete normal drain", d.CountReady)
	if n, _ := d.Untaken(); n != 0 {
		t.Fatalf("%s: completed FIFO left U=%d", prefix, n)
	}
}

func roleChannelRejectsLateBind(t *testing.T) {
	const prefix = "C-LATE"
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	r := newRoleChannelRigAt(t, hold.URL(), roleQueueSettings{}, nil)
	q := r.client.roleQueue.Load()
	r.client.subscriptionsMu.Lock()
	slot := &r.client.subscriptions[coreSubscription]
	registration := *slot
	if !q.reserveBind() {
		r.client.subscriptionsMu.Unlock()
		t.Fatal(prefix + ": reserve a real in-flight bind")
	}
	slot.binding = make(chan struct{})
	r.client.subscriptionsMu.Unlock()
	conn := r.client.Connection()
	sub, err := bind(registration, conn, r.client.js)
	if err != nil {
		_ = r.client.endBind(slot, sub, err, false)
		t.Fatalf("%s: native bind before the cut: %v", prefix, err)
	}
	finish := sync.OnceValue(func() error { return r.client.endBind(slot, sub, nil, false) })
	t.Cleanup(func() { _ = finish() })
	// Bind succeeded. Hold native cleanup only after that success, so the cut
	// races installation in endBind rather than an earlier failure in bind.
	let := hold.HoldWriteLockUnfrozen(t, conn)
	t.Cleanup(let)
	d := r.begin(t, prefix)
	r.cut(t, prefix, d)
	err = finish()
	r.client.subscriptionsMu.Lock()
	installed := slot.active == sub
	r.client.subscriptionsMu.Unlock()
	if installed {
		t.Fatal(prefix + ": endBind installed the actual late native slot after the cut")
	}
	if !errors.Is(err, errStopped) {
		t.Fatalf("%s: late bind=%v, want errStopped", prefix, err)
	}
	if n, _ := d.Untaken(); n != 0 {
		t.Fatalf("%s: late native bind changed U=%d", prefix, n)
	}
	testwait.Receive(t, prefix+": frozen worker completion", q.workerDone)
	select {
	case msg := <-r.taken:
		t.Fatalf("%s: late bind started a handler with %q", prefix, msg)
	default:
	}
	let()
}

func roleChannelKeepsNativeDropsSeparate(t *testing.T) {
	const prefix = "C-DROPS"
	held, release := make(chan struct{}), make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	t.Cleanup(let)
	var once sync.Once
	r := newRoleChannelRig(t, roleQueueSettings{afterReceive: func() { once.Do(func() { close(held); <-release }) }}, nil)
	q := r.client.roleQueue.Load()
	conn := r.client.Connection()
	callbackDone := make(chan struct{}, 16)
	callback := conn.Opts.AsyncErrorCB
	conn.SetErrorHandler(func(nc *nats.Conn, sub *nats.Subscription, err error) {
		callback(nc, sub, err)
		if errors.Is(err, nats.ErrSlowConsumer) {
			callbackDone <- struct{}{}
		}
	})
	r.client.subscriptionsMu.Lock()
	registration := r.client.subscriptions[coreSubscription]
	r.client.subscriptionsMu.Unlock()
	registration.queue = "owned-drop-attempt"
	r.client.beforeCoreSendFlush = func() {
		if err := r.publisher.Publish(contracts.RoleTopicPrefix+"owned-limits", []byte("first")); err != nil {
			t.Error(err)
			return
		}
		testwait.Receive(t, prefix+": intake-held first arrival", held)
		for i := range 70 {
			if err := r.publisher.Publish(contracts.RoleTopicPrefix+"owned-limits", []byte(fmt.Sprint(i))); err != nil {
				t.Error(err)
				return
			}
		}
		if err := r.publisher.FlushWithContext(testwait.Context(t)); err != nil {
			t.Error(err)
			return
		}
		testwait.Receive(t, prefix+": actual pre-cut slow-consumer callback", callbackDone)
	}
	sub, accepted, err := r.client.sendCore(registration, conn, r.client.js, reconnectsOf(conn))
	r.client.beforeCoreSendFlush = nil
	if sub != nil {
		t.Cleanup(func() { _ = sub.Unsubscribe() })
	}
	if err != nil || !accepted {
		t.Fatalf("%s: slow-consumer episode falsely refused a valid role bind: accepted=%t err=%v", prefix, accepted, err)
	}
	if incidents := r.client.SlowConsumers(); incidents == 0 {
		t.Fatal(prefix + ": no pre-cut incident was recorded")
	}
	d := r.begin(t, prefix)
	r.clock.Set(r.start.Add(7 * time.Second))
	testwait.Eventually(t, prefix+": worker admission to freeze before the held intake is released", func() bool {
		q.mu.Lock()
		defer q.mu.Unlock()
		return q.frozen
	})
	let()
	testwait.Receive(t, prefix+": final handoff before counting", d.CountReady)
	if n, _ := d.Untaken(); n != 65 {
		t.Fatalf("%s: U=%d, want one intake-held plus 64 retained channel messages, not native drops", prefix, n)
	}
	if q.refusals.Load() != 0 {
		t.Fatalf("%s: native drops were miscounted as owned queue refusals", prefix)
	}
}

func roleChannelCutDoesNotWaitForCredential(t *testing.T) {
	const prefix = "C-CREDENTIAL"
	seed, public := testnats.User(t)
	_, uri := testnats.StartConfig(t, testnats.SubscribeGrantConfig(public, "_INBOX.>", contracts.RoleTopicPrefix+"> "+RoleLaneQueue), []string{"-js"}, false)
	hold := testnats.StartHandshakeHold(t, uri)
	lookup := func(name string) (string, bool) {
		if name == "NATS_NKEY_SEED" {
			return seed, true
		}
		return "", false
	}
	r := newRoleChannelRigAt(t, hold.URL(), roleQueueSettings{}, nil, WithEnvironment(lookup))
	conn := r.client.Connection()
	entered, release := make(chan struct{}), make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	t.Cleanup(let)
	// Change the test connection's existing signer only while holding its native
	// lock. The actual reconnect invokes that credential callback under nc.mu.
	unlock := hold.HoldWriteLockUnfrozen(t, conn)
	sign := conn.Opts.SignatureCB
	if sign == nil {
		unlock()
		t.Fatal(prefix + ": the real NKEY connection has no signer")
	}
	var once sync.Once
	conn.Opts.SignatureCB = func(nonce []byte) ([]byte, error) { once.Do(func() { close(entered); <-release }); return sign(nonce) }
	unlock()
	if err := conn.ForceReconnect(); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, prefix+": actual credential callback holding the connection lock", entered)
	d := r.begin(t, prefix)
	r.cut(t, prefix, d)
	if n, measured := d.Untaken(); n != 0 || !measured {
		t.Fatalf("%s: CountReady reported U=%d measured=%t", prefix, n, measured)
	}
	select {
	case <-d.CleanupDone:
		t.Fatal(prefix + ": cleanup finished while the native credential callback waited")
	default:
	}
	let()
	testwait.Receive(t, prefix+": cleanup after credential release", d.CleanupDone)
}
