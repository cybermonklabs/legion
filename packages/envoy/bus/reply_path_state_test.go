package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

const tableInbox = "_INBOX_envoy.dispatch.host-1.outbox"

var (
	probeRefusal = subscriptionRefusalOf(tableInbox + ".>")
	replyRefusal = subscriptionRefusalOf(tableInbox + ".Ab12Cd.*")
	refusedProbe = RefusedOutcome{Reason: probeRefusal.Error()}
	refusedReply = RefusedOutcome{Reason: replyRefusal.Error()}
	confirmed    = ConfirmedOutcome{}
)

func TestTheReplyPathStateTable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(h *replyHarness)
	}{
		{"no event yet", func(h *replyHarness) {
			h.expect("before any event", look(false, ReplyNotSubscribed, nil, false, true))
			h.idle("before any event")
		}},
		{"nothing sent, then a confirmation", func(h *replyHarness) {
			nc := new(nats.Conn)
			h.rp.observer.installed(nc, true)
			h.expect("once a life began", look(true, ReplyNotSubscribed, nil, false, true))
			h.current(h.pin(nc))
			h.expect("once the life is pinned and its probe not yet sent", look(true, ReplyNotSubscribed, nil, false, true))
			h.subscribe(nil)
			h.expect("once the probe is sent", look(true, ReplyPending, nil, false, false))
			h.flush(nil, false)
			h.expect("once the probe's flush answered with no refusal", look(true, ReplyConfirmed, confirmed, true, true))
		}},
		{"a refusal, then the same life's confirmation, then a resend that the grant admits", func(h *replyHarness) {
			nc := h.confirmedLife()
			h.refuse(nc, replyRefusal)
			h.expect("after the refusal of a reply subscription", look(true, ReplyRefused, refusedReply, false, true).onceConfirmed())
			h.tick()
			h.subscribe(nil)
			h.flush(nil, true)
			h.expect("after the same life's probe the grant refuses", look(true, ReplyRefused, refusedProbe, false, true).onceConfirmed())
			h.tick()
			h.subscribe(nil)
			h.expect("once the same life's next probe is sent", look(true, ReplyRefused, refusedProbe, false, true).onceConfirmed())
			h.flush(nil, false)
			h.expect("after the same life's probe the grant admits", look(true, ReplyRefused, refusedProbe, false, true).onceConfirmed().reconnecting(1))
		}},
		{"a refusal of a process never confirmed, then a confirmation, then a refusal", func(h *replyHarness) {
			nc := new(nats.Conn)
			h.rp.observer.installed(nc, true)
			h.current(h.pin(nc))
			h.subscribe(nil)
			h.flush(nil, true)
			h.expect("after the first life's refused probe", look(true, ReplyRefused, refusedProbe, false, false))
			h.refusals("after the first life's refused probe", tableInbox+".>")
			h.tick()
			h.subscribe(nil)
			h.flush(nil, true)
			h.expect("after the first life's next refused probe", look(true, ReplyRefused, refusedProbe, false, false))
			h.refusals("after the first life's next refused probe", tableInbox+".>")
			h.rp.observer.ended(nc)
			h.rp.observer.began(nc)
			h.expect("once the second life began", look(true, ReplyNotSubscribed, refusedProbe, false, false))
			h.current(h.pin(nc))
			h.subscribe(nil)
			h.flush(nil, false)
			h.expect("after the second life's confirmation", look(true, ReplyConfirmed, confirmed, true, true))
			h.refuse(nc, replyRefusal)
			h.expect("after the second life's refusal", look(true, ReplyRefused, refusedReply, false, true).onceConfirmed())
			h.refusals("after the second life's refusal", tableInbox+".>", tableInbox+".Ab12Cd.*")
		}},
		{"a refusal of a subject outside the inbox", func(h *replyHarness) {
			nc := h.confirmedLife()
			h.refuse(nc, subscriptionRefusalOf("notifications.team.granted"))
			h.expect("after the refusal of a subscription outside the inbox", look(true, ReplyConfirmed, confirmed, true, true))
		}},
		{"a flush that fails, then one that succeeds", func(h *replyHarness) {
			nc := new(nats.Conn)
			h.rp.observer.installed(nc, true)
			h.current(h.pin(nc))
			h.subscribe(nil)
			h.flush(nats.ErrConnectionReconnecting, false)
			h.expect("after a flush that failed", look(true, ReplyPending, nil, false, false))
			h.idle("after a flush that failed")
			h.tick()
			h.subscribe(nil)
			h.expect("once the next tick's probe is sent", look(true, ReplyPending, nil, false, false))
			h.flush(nil, false)
			h.expect("after a flush that succeeded", look(true, ReplyConfirmed, confirmed, true, true))
		}},
		{"a flush that times out, then the -ERR's callback", func(h *replyHarness) {
			nc := new(nats.Conn)
			h.rp.observer.installed(nc, true)
			h.current(h.pin(nc))
			h.subscribe(nil)
			h.flush(nats.ErrTimeout, false)
			h.expect("after a flush that timed out", look(true, ReplyPending, nil, false, false))
			h.refuse(nc, probeRefusal)
			h.expect("after the -ERR's callback", look(true, ReplyRefused, refusedProbe, false, false))
		}},
		{"a SubscribeSync error on a live life", func(h *replyHarness) {
			nc := new(nats.Conn)
			h.rp.observer.installed(nc, true)
			h.current(h.pin(nc))
			h.subscribe(nats.ErrConnectionDraining)
			h.expect("after a SubscribeSync error", look(true, ReplyNotSubscribed, nil, false, true))
			h.idle("after a SubscribeSync error")
			h.tick()
			h.subscribe(nil)
			h.expect("once the next tick's confirmation sent the probe", look(true, ReplyPending, nil, false, false))
			h.flush(nil, false)
			h.expect("after the next tick's confirmation", look(true, ReplyConfirmed, confirmed, true, true))
		}},
		{"the connect callback, then the install", func(h *replyHarness) {
			nc := new(nats.Conn)
			h.rp.observer.began(nc)
			h.expect("after the connect callback of a connection not yet installed", look(false, ReplyNotSubscribed, nil, false, true))
			h.idle("after the connect callback of a connection not yet installed")
			h.rp.observer.installed(nc, true)
			h.current(h.pin(nc))
			h.subscribe(nil)
			h.expect("once the install's life sent its probe", look(true, ReplyPending, nil, false, false))
			h.rp.observer.began(nc)
			h.expect("after a connect callback of the live life", look(true, ReplyPending, nil, false, false))
			h.lives(1)
		}},
		{"the install, then the connect callback", func(h *replyHarness) {
			nc := new(nats.Conn)
			h.rp.observer.installed(nc, false)
			h.expect("after the install of a connection not yet up", look(false, ReplyNotSubscribed, nil, false, true))
			h.idle("after the install of a connection not yet up")
			h.rp.observer.began(nc)
			h.current(h.pin(nc))
			h.subscribe(nil)
			h.expect("once the connect callback's life sent its probe", look(true, ReplyPending, nil, false, false))
			h.lives(1)
		}},
		{"a connection closed, then redialed and installed", func(h *replyHarness) {
			closed := h.confirmedLife()
			h.rp.observer.ended(closed)
			h.expect("after the closed callback", look(false, ReplyNotSubscribed, confirmed, false, true))
			redialed := new(nats.Conn)
			h.rp.observer.installed(redialed, true)
			h.expect("once the redialed connection is installed", look(true, ReplyNotSubscribed, confirmed, false, true))
			h.current(h.pin(redialed))
			h.subscribe(nil)
			h.expect("once the redialed connection's probe is sent", look(true, ReplyPending, confirmed, false, true))
			h.flush(nil, false)
			h.expect("after the redialed connection's first confirmation", look(true, ReplyConfirmed, confirmed, true, true))
		}},
		{"a late callback of the old connection after the new connection's life began", func(h *replyHarness) {
			old := h.confirmedLife()
			redialed := new(nats.Conn)
			h.rp.observer.installed(redialed, true)
			h.current(h.pin(redialed))
			h.subscribe(nil)
			h.flush(nil, false)
			h.expect("after the new connection's confirmation", look(true, ReplyConfirmed, confirmed, true, true))
			h.rp.observer.ended(old)
			h.expect("after the old connection's late closed callback", look(true, ReplyConfirmed, confirmed, true, true))
			h.refuse(old, replyRefusal)
			h.expect("after the old connection's late refusal", look(true, ReplyConfirmed, confirmed, true, true))
		}},
		{"an earlier life's confirmation after a newer state", func(h *replyHarness) {
			nc := new(nats.Conn)
			h.rp.observer.installed(nc, true)
			h.current(h.pin(nc))
			h.subscribe(nil)
			h.rp.observer.ended(nc)
			h.rp.observer.began(nc)
			h.expect("once the second life began", look(true, ReplyNotSubscribed, nil, false, true))
			h.flush(nil, false)
			h.expect("after the first life's confirmation", look(true, ReplyNotSubscribed, nil, false, true))
		}},
		{"an earlier life's refused probe after a newer state", func(h *replyHarness) {
			nc := new(nats.Conn)
			h.rp.observer.installed(nc, true)
			h.current(h.pin(nc))
			h.subscribe(nil)
			h.rp.observer.ended(nc)
			h.rp.observer.began(nc)
			h.flush(nil, true)
			h.expect("after the first life's refused probe", look(true, ReplyNotSubscribed, nil, false, true))
		}},
		{"an earlier life's resend after a newer state", func(h *replyHarness) {
			nc := h.confirmedLife()
			h.refuse(nc, replyRefusal)
			h.tick()
			h.subscribe(nil)
			h.rp.observer.ended(nc)
			h.rp.observer.began(nc)
			h.refuse(nc, probeRefusal)
			h.expect("once the second life is refused", look(true, ReplyRefused, refusedProbe, false, true).onceConfirmed())
			h.flush(nil, false)
			h.current(h.pin(nc))
			h.expect("after the first life's resend the grant admits", look(true, ReplyRefused, refusedProbe, false, true).onceConfirmed())
			h.next("SubscribeSync")
		}},
		{"within one life, a confirmation whose send came before a later refusal", func(h *replyHarness) {
			nc := new(nats.Conn)
			h.rp.observer.installed(nc, true)
			h.current(h.pin(nc))
			h.subscribe(nil)
			h.refuse(nc, replyRefusal)
			h.flush(nil, false)
			h.expect("after the confirmation sent before the refusal", look(true, ReplyRefused, refusedReply, false, false))
			h.idle("after the confirmation sent before the refusal")
		}},
		{"within one life, a confirmation whose send came before a later resend", func(h *replyHarness) {
			nc := new(nats.Conn)
			h.rp.observer.installed(nc, true)
			h.current(h.pin(nc))
			life, seq := h.position()
			h.subscribe(nil)
			h.flush(nil, false)
			h.expect("once the life is confirmed", look(true, ReplyConfirmed, confirmed, true, true))
			h.refuse(nc, replyRefusal)
			h.tick()
			h.subscribe(nil)
			h.flush(nil, false)
			h.expect("after the resend the grant admits", look(true, ReplyRefused, refusedReply, false, true).onceConfirmed().reconnecting(1))
			h.rp.handle(replyEvent{kind: confirmationAnswered, life: life, seq: seq, held: true, outcome: probeAdmitted})
			h.expect("after a confirmation sent before the resend", look(true, ReplyRefused, refusedReply, false, true).onceConfirmed().reconnecting(1))
		}},
		{"a probe answered once its life's drop is reported and not yet taken", func(h *replyHarness) {
			nc := new(nats.Conn)
			h.rp.observer.installed(nc, true)
			pin := h.pin(nc)
			h.current(pin)
			h.subscribe(nil)
			pin.reportDrop()
			h.flush(nil, false)
			h.expect("after the probe's answer, its life's drop reported and its callback not yet delivered", look(true, ReplyPending, nil, false, false))
		}},
		{"a confirmed life whose drop is reported and not yet taken", func(h *replyHarness) {
			nc := new(nats.Conn)
			h.rp.observer.installed(nc, true)
			pin := h.pin(nc)
			h.current(pin)
			h.subscribe(nil)
			h.flush(nil, false)
			h.expect("once the life is confirmed", look(true, ReplyConfirmed, confirmed, true, true))
			pin.reportDrop()
			h.expect("once the life's drop is reported and its callback not yet delivered", look(true, ReplyConfirmed, confirmed, false, true))
		}},
		{"a refusal that lasts, of a process never confirmed", func(h *replyHarness) {
			nc := new(nats.Conn)
			h.rp.observer.installed(nc, true)
			refused := look(true, ReplyRefused, refusedProbe, false, false)
			for life := range int32(2) {
				h.current(h.pin(nc))
				h.subscribe(nil)
				h.flush(nil, true)
				h.refusedProbes(14)
				h.expect(fmt.Sprintf("after 28 s of life %d's refusal", life+1), refused.reconnecting(life))
				h.tick()
				h.expect(fmt.Sprintf("after 30 s of life %d's refusal", life+1), refused.reconnecting(life+1))
				h.idle("once the reconnect is asked for")
				h.refusals(fmt.Sprintf("after 30 s of life %d's refusal", life+1), slices.Repeat([]string{tableInbox + ".>"}, int(life)+1)...)
				h.rp.observer.ended(nc)
				h.rp.observer.began(nc)
			}
		}},
		{"a refusal that lasts, of a process confirmed before, its connection lost in between", func(h *replyHarness) {
			nc := h.confirmedLife()
			h.refuse(nc, replyRefusal)
			h.refusedProbes(10)
			refused := look(true, ReplyRefused, refusedProbe, false, true).onceConfirmed()
			h.expect("after 20 s of the first refusal", refused)
			h.rp.observer.ended(nc)
			h.expect("while the connection is lost", look(false, ReplyNotSubscribed, refusedProbe, false, true).onceConfirmed())
			h.rp.observer.began(nc)
			h.current(h.pin(nc))
			h.subscribe(nil)
			h.expect("once the next life's probe is sent", look(true, ReplyPending, refusedProbe, false, true).onceConfirmed())
			h.flush(nil, true)
			h.refusedProbes(14)
			h.expect("after 28 s of the next life's refusal", refused)
			h.tick()
			h.expect("after 30 s of the next life's refusal", refused.reconnecting(1))
			h.rp.observer.ended(nc)
			h.rp.observer.began(nc)
			h.expect("once the reconnect's life began", look(true, ReplyNotSubscribed, refusedProbe, false, true).onceConfirmed().reconnecting(1))
			h.current(h.pin(nc))
			h.subscribe(nil)
			h.flush(nil, false)
			h.expect("after the reconnect's life is confirmed", look(true, ReplyConfirmed, confirmed, true, true).reconnecting(1))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h := startReplyHarness(t)
				h.tick = func() {
					synctest.Wait()
					time.Sleep(outboxInboxCheckEvery)
				}
				defer h.close()
				row.run(h)
			})
		})
	}
}

func TestAFlushThatReturnsBeforeTheRefusalsCallbackConfirmsNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := startReplyHarness(t)
		defer h.close()
		nc := new(nats.Conn)
		h.rp.observer.installed(nc, true)
		h.current(h.pin(nc))
		h.subscribe(nil)
		h.expect("once the probe is sent", look(true, ReplyPending, nil, false, false))
		h.flush(nil, true)
		h.expect("after a flush that returned with the probe's refusal recorded and its callback not yet delivered",
			look(true, ReplyRefused, refusedProbe, false, false))
		h.refuse(nc, probeRefusal)
		h.expect("after the refusal's callback", look(true, ReplyRefused, refusedProbe, false, false))
	})
}

func TestARefusalQueuedBeforeAReconnectCountsInItsOwnLife(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := startReplyHarness(t)
		defer h.close()
		nc := new(nats.Conn)
		h.rp.observer.installed(nc, true)
		first := h.pin(nc)
		h.current(first)
		h.subscribe(nil)
		h.flush(nil, false)
		h.expect("once life 1 is confirmed", look(true, ReplyConfirmed, confirmed, true, true))
		close(first.life)
		h.refuse(nc, replyRefusal)
		h.expect("after life 1's refusal, handled while the connection reports life 2", look(true, ReplyRefused, refusedReply, false, true).onceConfirmed())
		h.rp.observer.ended(nc)
		h.expect("after life 1's disconnect", look(false, ReplyNotSubscribed, refusedReply, false, true).onceConfirmed())
		h.rp.observer.began(nc)
		h.expect("after life 2's reconnect", look(true, ReplyNotSubscribed, refusedReply, false, true).onceConfirmed())
		h.current(h.pin(nc))
		h.subscribe(nil)
		h.expect("once life 2's probe is sent", look(true, ReplyPending, refusedReply, false, true).onceConfirmed())
		h.flush(nil, false)
		h.expect("after life 2's confirmation", look(true, ReplyConfirmed, confirmed, true, true))
	})
}

func subscriptionRefusalOf(subject string) error {
	return fmt.Errorf("%w: Permissions Violation for Subscription to %q", nats.ErrPermissionViolation, subject)
}

type replyView struct {
	status     ReplyPathStatus
	fence      bool
	ready      bool
	reconnects int32
}

func look(up bool, state ReplyPathState, settled ReplyOutcome, fence, ready bool) replyView {
	return replyView{status: ReplyPathStatus{Up: up, State: state, Settled: settled, EverConfirmed: settled == confirmed}, fence: fence, ready: ready}
}

func (v replyView) onceConfirmed() replyView {
	v.status.EverConfirmed = true
	return v
}

func (v replyView) reconnecting(n int32) replyView {
	v.reconnects = n
	return v
}

type replyHarness struct {
	t    *testing.T
	fake *fakeReplyConn
	rp   *ReplyPath
	logs *capturedLogs
	tick func()
}

func startReplyHarness(t *testing.T) *replyHarness {
	fake := &fakeReplyConn{calls: make(chan *fakeReplyCall), stopped: make(chan struct{})}
	logs := captureLogs()
	return &replyHarness{t: t, fake: fake, rp: newReplyPath(fake, tableInbox, clock.Real(), logs.logger), logs: logs}
}

func (h *replyHarness) close() {
	close(h.fake.stopped)
	h.rp.Close()
}

func (h *replyHarness) pin(nc *nats.Conn) *fakePin {
	return &fakePin{fake: h.fake, conn: nc, life: make(chan struct{})}
}

func (h *replyHarness) refuse(nc *nats.Conn, refusal error) {
	h.t.Helper()
	parsed, ok := readSubscriptionRefusal(refusal)
	if !ok {
		h.t.Fatalf("%v is no refusal of a subscription", refusal)
	}
	h.rp.observer.refused(nc, parsed.subject, refusal.Error())
}

func (h *replyHarness) confirmedLife() *nats.Conn {
	h.t.Helper()
	nc := new(nats.Conn)
	h.rp.observer.installed(nc, true)
	h.current(h.pin(nc))
	h.subscribe(nil)
	h.flush(nil, false)
	h.expect("once the life is confirmed", look(true, ReplyConfirmed, confirmed, true, true))
	return nc
}

func (h *replyHarness) expect(when string, want replyView) {
	h.t.Helper()
	synctest.Wait()
	status := h.rp.Status()
	got := replyView{status: status, fence: h.rp.Connected(), ready: status.Ready(), reconnects: h.fake.reconnects.Load()}
	if got != want {
		h.t.Fatalf("%s: the reply path reads %+v, fence %t, ready %t, %d reconnects; want %+v, fence %t, ready %t, %d reconnects",
			when, got.status, got.fence, got.ready, got.reconnects, want.status, want.fence, want.ready, want.reconnects)
	}
}

func (h *replyHarness) refusals(when string, inboxes ...string) {
	h.t.Helper()
	synctest.Wait()
	var written []string
	for _, record := range h.logs.recordsWithMsg(h.t, "dispatch outbox: the server refused the outbox's inbox") {
		inbox, _ := record["inbox"].(string)
		if reason, _ := record["reason"].(string); record["level"] != "ERROR" || !strings.Contains(reason, inbox) {
			h.t.Fatalf("%s: the line of a refusal is %v, want it at ERROR with the server's reason, which names its inbox", when, record)
		}
		written = append(written, inbox)
	}
	if !slices.Equal(written, inboxes) {
		h.t.Fatalf("%s: the lines name the refused inboxes %v, want one for each life's first refusal, %v", when, written, inboxes)
	}
}

func (h *replyHarness) idle(when string) {
	h.t.Helper()
	synctest.Wait()
	select {
	case call := <-h.fake.calls:
		h.t.Fatalf("%s: the reply path called %s, want no call", when, call.op)
	default:
	}
}

func (h *replyHarness) next(op string) *fakeReplyCall {
	h.t.Helper()
	synctest.Wait()
	select {
	case call := <-h.fake.calls:
		if call.op != op {
			h.t.Fatalf("the reply path called %s, want %s", call.op, op)
		}
		return call
	default:
		h.t.Fatalf("the reply path made no %s call", op)
		return nil
	}
}

func (h *replyHarness) current(pin *fakePin) {
	h.t.Helper()
	h.next("Current").answer <- fakeReplyAnswer{pin: pin}
}

func (h *replyHarness) subscribe(err error) {
	h.t.Helper()
	call := h.next("SubscribeSync")
	if call.subject != tableInbox+".>" {
		h.t.Fatalf("the probe subscribed %q, want the whole inbox %q", call.subject, tableInbox+".>")
	}
	call.answer <- fakeReplyAnswer{err: err}
}

func (h *replyHarness) flush(err error, refuseProbe bool) {
	h.t.Helper()
	h.next("FlushTimeout").answer <- fakeReplyAnswer{err: err, refuseProbe: refuseProbe}
}

func (h *replyHarness) refusedProbes(n int) {
	h.t.Helper()
	for range n {
		h.tick()
		h.subscribe(nil)
		h.flush(nil, true)
	}
}

func (h *replyHarness) lives(want uint64) {
	h.t.Helper()
	if life, _ := h.position(); life != want {
		h.t.Fatalf("the reply path counted %d lives, want %d", life, want)
	}
}

func (h *replyHarness) position() (life, seq uint64) {
	synctest.Wait()
	h.rp.mu.Lock()
	defer h.rp.mu.Unlock()
	return h.rp.rec.life, h.rp.rec.seq
}

type fakeReplyConn struct {
	calls      chan *fakeReplyCall
	stopped    chan struct{}
	reconnects atomic.Int32
}

type fakeReplyCall struct {
	op      string
	subject string
	answer  chan fakeReplyAnswer
}

type fakeReplyAnswer struct {
	pin         *fakePin
	err         error
	refuseProbe bool
}

var errFakeStopped = errors.New("the fake connection stopped")

func (f *fakeReplyConn) call(ctx context.Context, op, subject string) (fakeReplyAnswer, error) {
	call := &fakeReplyCall{op: op, subject: subject, answer: make(chan fakeReplyAnswer)}
	select {
	case f.calls <- call:
	case <-f.stopped:
		return fakeReplyAnswer{}, errFakeStopped
	case <-ctx.Done():
		return fakeReplyAnswer{}, ctx.Err()
	}
	select {
	case answer := <-call.answer:
		return answer, answer.err
	case <-f.stopped:
		return fakeReplyAnswer{}, errFakeStopped
	case <-ctx.Done():
		return fakeReplyAnswer{}, ctx.Err()
	}
}

func (f *fakeReplyConn) Current(ctx context.Context) (pinnedConn, error) {
	answer, err := f.call(ctx, "Current", "")
	if err != nil {
		return nil, err
	}
	return answer.pin, nil
}

type fakePin struct {
	fake    *fakeReplyConn
	conn    *nats.Conn
	life    chan struct{}
	probe   *fakeProbe
	dropped atomic.Bool
}

func (p *fakePin) reportDrop() { p.dropped.Store(true) }

func (p *fakePin) Settle() {
	if p.dropped.CompareAndSwap(true, false) {
		close(p.life)
	}
}

func (p *fakePin) Conn() *nats.Conn { return p.conn }

func (p *fakePin) Life() <-chan struct{} { return p.life }

func (p *fakePin) SubscribeSync(subject string) (probeSub, error) {
	if _, err := p.fake.call(context.Background(), "SubscribeSync", subject); err != nil {
		return nil, err
	}
	p.probe = &fakeProbe{subject: subject}
	return p.probe, nil
}

func (p *fakePin) FlushTimeout(time.Duration) error {
	answer, err := p.fake.call(context.Background(), "FlushTimeout", "")
	if answer.refuseProbe {
		p.probe.refused = true
	}
	return err
}

func (p *fakePin) ForceReconnect() error {
	p.fake.reconnects.Add(1)
	return nil
}

type fakeProbe struct {
	subject string
	refused bool
}

func (s *fakeProbe) NextMsg(time.Duration) (*nats.Msg, error) {
	if s.refused {
		return nil, subscriptionRefusalOf(s.subject)
	}
	return nil, nats.ErrTimeout
}

func (s *fakeProbe) Unsubscribe() error { return nil }
