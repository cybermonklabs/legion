//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestTwoSendsFlushOneAtATimeOnASendingConnection(t *testing.T) {
	var armed atomic.Bool
	entered := make(chan struct{}, 8)
	r := newSendingRig(t, testnats.AnswerCapped, catchup.Hooks{FlushHeld: func(context.Context, string) {
		if armed.Load() {
			entered <- struct{}{}
		}
	}}, nil)
	old := r.sender(t)
	sent := make(chan error, 2)
	for _, suffix := range []string{"serial-1", "serial-2"} {
		go func() {
			sent <- catchup.SendOnForTest(testwait.Context(t), r.p.service, old, bus.SubjectWrite{Subject: queuedReplies + "." + suffix, Data: []byte(suffix)})
		}()
	}
	for range 2 {
		if err := testwait.Receive(t, "a concurrent send", sent); err != nil {
			t.Fatal(err)
		}
	}
	pinged, release := r.wire.holdPongs()
	defer release()
	armed.Store(true)
	first := make(chan error, 1)
	go func() { first <- catchup.FlushSendingForTest(testwait.Context(t), r.p.service) }()
	testwait.Receive(t, "the first flush hook", entered)
	testwait.Receive(t, "the first flush PING", pinged)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	cancel()
	second := make(chan error, 1)
	go func() { second <- catchup.FlushSendingForTest(ctx, r.p.service) }()
	if err := testwait.Receive(t, "the canceled concurrent flush", second); !errors.Is(err, context.Canceled) {
		t.Errorf("concurrent flush answered %v, want context.Canceled", err)
	}
	select {
	case <-entered:
		t.Error("the second flush entered while the first PONG was held")
	default:
	}
	release()
	if err := testwait.Receive(t, "the first flush after concurrent cancellation", first); err == nil {
		t.Error("the canceled concurrent flush left the first flush running")
	}
	if old.Connected() {
		t.Error("the canceled concurrent flush left its connection open")
	}
}

func TestATimedOutFlushSendsNoWaitingWriteToTheRecipient(t *testing.T) {
	r := newRig(t, startCallers)
	subject := queuedReplies + ".timed-out-flush." + newRequestID()
	recipient, err := r.operator.SubscribeSync(subject)
	if err != nil {
		t.Fatal(err)
	}
	defer recipient.Unsubscribe()
	if err := r.operator.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	ingress := r.cluster.Servers[0].RecordClientPublishes(t, subject)
	r.cluster.Callout().SetSendingMode(testnats.AnswerCapped)
	r.cluster.Callout().SetSendingLife(leaseLife)
	wire := newLeaseWire(t, r.cluster.Servers[0].URL())
	entered := make(chan string, 1)
	type waitingSend struct {
		payload string
		at      time.Time
	}
	waiting := make(chan waitingSend, 2)
	var hold atomic.Bool
	p := r.launch("lease", 0, replicaConfig{hooks: catchup.Hooks{
		SendingLife:   leaseLife,
		ConfirmMargin: 2 * time.Minute,
		SendingURLs:   []string{wire.url},
		FlushHeld: func(_ context.Context, connection string) {
			if hold.Load() {
				select {
				case entered <- connection:
				default:
				}
			}
		},
		SendHeld: func(_ context.Context, msg bus.SubjectWrite) {
			if msg.Subject == subject {
				waiting <- waitingSend{string(msg.Data), time.Now()}
			}
		},
	}})
	old := testwait.Until(t, "an admitted expiry-checked sending connection", func() (*bus.Client, bool) {
		client := catchup.SendingClientForTest(p.service)
		return client, client != nil && client.Connected()
	})
	socket := old.Connection()
	clientID, err := socket.GetClientID()
	if err != nil {
		t.Fatal(err)
	}
	serverID := socket.ConnectedServerId()
	var expires time.Time
	for _, dial := range r.cluster.Callout().Requests() {
		if dial.Name == socket.Opts.Name && dial.Admitted {
			expires = dial.Expires
			break
		}
	}
	if !time.Now().Before(expires) {
		t.Fatal("the captured sender has no admitted unexpired lease")
	}
	pinged, release := wire.holdPongs()
	defer release()
	hold.Store(true)
	flushCtx, cancel := context.WithTimeout(testwait.Context(t), 350*time.Millisecond)
	defer cancel()
	deadline, _ := flushCtx.Deadline()
	flushed := make(chan error, 1)
	go func() { flushed <- catchup.FlushSendingForTest(flushCtx, p.service) }()
	connection := testwait.Receive(t, "the flush hook to run", entered)
	if catchup.ServiceName+"-send-"+connection != socket.Opts.Name {
		t.Fatal("the held flush is not on the captured old sender")
	}
	testwait.Receive(t, "the held flush's PING", pinged)
	type sendResult struct {
		payload string
		err     error
	}
	sent := make(chan sendResult, 2)
	payloads := []string{"timed-out-flush-first", "timed-out-flush-second"}
	for _, payload := range payloads {
		go func() {
			err := catchup.SendOnForTest(testwait.Context(t), p.service, old, bus.SubjectWrite{Subject: subject, Data: []byte(payload)})
			sent <- sendResult{payload, err}
		}()
	}
	held := map[string]bool{}
	for range 2 {
		send := testwait.Receive(t, "a send to enter the captured old sender", waiting)
		if held[send.payload] || !send.at.Before(deadline) {
			t.Fatalf("send %q entered at %s, want distinct sends before the held flush's deadline %s", send.payload, send.at, deadline)
		}
		held[send.payload] = true
	}
	flushErr := testwait.Receive(t, "the failed flush", flushed)
	if flushErr == nil {
		t.Error("held flush answered nil")
	}
	if !errors.Is(flushErr, context.DeadlineExceeded) || !errors.Is(flushCtx.Err(), context.DeadlineExceeded) {
		t.Fatalf("held flush answered %v with context error %v, want the planted DeadlineExceeded", flushErr, flushCtx.Err())
	}
	sendErrors := map[string]error{}
	for range 2 {
		send := testwait.Receive(t, "a send waiting behind the flush", sent)
		if !errors.Is(send.err, bus.ErrConnectionEnded) {
			t.Errorf("waiting send %q answered %v, want ErrConnectionEnded", send.payload, send.err)
		}
		sendErrors[send.payload] = send.err
	}
	hold.Store(false)
	release()
	if old.Connected() {
		t.Error("a failed flush left its connection open")
	}
	deliveryCtx, stopDelivery := context.WithDeadline(testwait.Context(t), expires)
	defer stopDelivery()
	deliveries := map[string][]time.Time{}
	for {
		msg, err := recipient.NextMsgWithContext(deliveryCtx)
		delivered := time.Now()
		if err != nil {
			if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(deliveryCtx.Err(), context.DeadlineExceeded) || delivered.Before(expires) {
				t.Errorf("recipient observation ended at %s before the old sender's expiry %s: %v", delivered, expires, err)
			}
			break
		}
		payload := string(msg.Data)
		if msg.Subject != subject || !held[payload] {
			t.Errorf("recipient received subject %q payload %q, want one of the two waiting writes on %s", msg.Subject, payload, subject)
			continue
		}
		deliveries[payload] = append(deliveries[payload], delivered)
	}
	observed := time.Now()
	publishes := ingress.Publishes(t)
	for _, payload := range payloads {
		total, oldMatches := 0, 0
		var parsed time.Time
		for _, publish := range publishes {
			if publish.Subject != subject || string(publish.Data) != payload {
				continue
			}
			total++
			if publish.Server == serverID && publish.Client == clientID {
				oldMatches++
				parsed = publish.At
			}
		}
		received := deliveries[payload]
		t.Logf("timed-out flush observation: payload=%q send_error=%v subject=%s sender=%s server=%s client=%d deadline=%s expiry=%s observed=%s recipient_count=%d old_ingress_count=%d total_ingress_count=%d", payload, sendErrors[payload], subject, socket.Opts.Name, serverID, clientID, deadline, expires, observed, len(received), oldMatches, total)
		if total != 0 {
			t.Errorf("waiting write %q entered a server after the timed-out flush: old_ingress=%d total_ingress=%d server=%s client=%d", payload, oldMatches, total, serverID, clientID)
		}
		if sendErrors[payload] == nil && (len(received) != 1 || oldMatches != 1 || total != 1) {
			t.Errorf("accepted waiting write %q has recipient_count=%d old_ingress_count=%d total_ingress_count=%d, want exactly one of each before the old lease expires", payload, len(received), oldMatches, total)
		}
		if len(received) == 0 {
			continue
		}
		if len(received) != 1 || oldMatches != 1 || total != 1 {
			t.Errorf("waiting write %q reached the recipient without unique old-sender attribution: recipient_count=%d old_ingress_count=%d total_ingress_count=%d", payload, len(received), oldMatches, total)
			continue
		}
		delivered := received[0]
		if parsed.Before(deadline) || !parsed.Before(expires) || delivered.Before(parsed) || !delivered.Before(expires) {
			t.Errorf("waiting write %q has deadline=%s ingress=%s delivered=%s expiry=%s, want old-sender ingress and delivery between the planted deadline and old expiry", payload, deadline, parsed, delivered, expires)
			continue
		}
		t.Errorf("waiting write %q reached the recipient after the old sender's timed-out flush: subject=%s sender=%s server=%s client=%d deadline=%s ingress=%s delivered=%s expiry=%s recipient_count=1 old_ingress_count=1 total_ingress_count=1", payload, subject, socket.Opts.Name, serverID, clientID, deadline, parsed, delivered, expires)
	}
	testwait.Until(t, "the replacement after a failed flush", func() (*bus.Client, bool) {
		got := catchup.SendingClientForTest(p.service)
		return got, got != nil && got != old
	})
}

// A queued request's flush of the sending connections before its answer, which holds the sending
// connection's turn when Stop begins, goes on to its PONG: the stop ends the run but not the flush
// it began, so it severs no connection, and a stored read admitted before the stop, whose answer
// waits for that turn, is answered on the connection once the flush lets it go, while the run
// hands its request back.
func TestAFlushAtAStopLeavesTheSenderToAStoredReadAdmittedBeforeIt(t *testing.T) {
	r := newRig(t, rigConfig{})
	c := r.contextOf(1, rigSession, 0)
	unconfirmedRegistration(t, r, c)
	h := r.writer.Head(c.sid, c.ctx)
	r.writer.Confirm(c.sid, c.ctx, *h.Value, h.Revision, r.writer.Landed(c.sid, c.ctx, h.Revision))
	var flushArmed, sendArmed atomic.Bool
	flushing, release := make(chan struct{}, 1), make(chan struct{})
	waiting := make(chan struct{}, 1)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{
		FlushHeld: func(ctx context.Context, _ string) {
			if flushArmed.CompareAndSwap(true, false) {
				flushing <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
				}
			}
		},
		SendHeld: func(context.Context, bus.SubjectWrite) {
			if sendArmed.CompareAndSwap(true, false) {
				waiting <- struct{}{}
			}
		},
	}})
	r.cover(a)
	flushArmed.Store(true)
	r.queue(rigSession, newContext(), own(newRequestID(), 0))
	testwait.Receive(t, "the queued request's flush before its answer to take the sending connection's turn", flushing)
	sendArmed.Store(true)
	read := askAsync[listenerwire.CatchupStoredReadAnswer](c, listenerwire.CatchupVerbRead, encode(t, readSince(alphaTopic, time.Now().Add(-time.Hour), 1)))
	testwait.Receive(t, "the stored read's answer to wait for the sending connection", waiting)
	stopped := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		stopped <- a.service.Stop(ctx)
	}()
	testwait.Until(t, "the replica to begin its stop", func() (listenerwire.Health, bool) {
		health := a.service.Health()
		return health, health.Status == listenerwire.HealthDegraded && health.Error == "the catch-up service is stopping"
	})
	close(release)
	answer, answered := testwait.Within(read, 5*time.Second)
	if !answered {
		t.Fatal("the stored read admitted before the stop went unanswered: the flush the stop ended severed the sending connection its answer waited for")
	}
	if answer.err != nil {
		t.Fatalf("the stored read admitted before the stop: %v", answer.err)
	}
	if answer.answer.Result == nil && answer.answer.Refusal == nil {
		t.Errorf("the stored read admitted before the stop was answered %+v, want a result or a refusal", answer.answer)
	}
	if err := testwait.Receive(t, "the stop", stopped); err != nil {
		t.Errorf("the stop: %v", err)
	}
}
