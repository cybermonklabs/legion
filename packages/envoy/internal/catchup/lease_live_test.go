//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsversion"
)

const leaseLife = 3 * time.Second

const sendingRetryPause = time.Second
const sendingDialTimeout = 5 * time.Second
const sendingRouteAllowance = time.Second
const sendingRetryObservation = sendingRetryPause + sendingDialTimeout + sendingRouteAllowance

// sendingRecoveryObservation covers an in-flight refused try, the next retry pause, an admitted dial
// and its own-user expiry read, which waits at most leaseLife.
const sendingRecoveryObservation = sendingDialTimeout + sendingRetryPause + sendingDialTimeout + leaseLife + sendingRouteAllowance

// sendingAttemptObservation covers one refused dialSending, whose bus connect makes one try of at
// most a dial timeout, then the dialer's own retry pause.
const sendingAttemptObservation = sendingDialTimeout + sendingRetryPause + sendingRouteAllowance

type leaseSocket struct {
	connection string
	at         time.Time
}

type sendingRig struct {
	*rig
	p          *replica
	closed     *recorder[leaseSocket]
	chains     *catchuptest.Chains
	slotWrites *recorder[string]
	wire       *leaseWire
}

func newSendingRig(t *testing.T, mode testnats.CatchupAnswerMode, hooks catchup.Hooks, gate bus.HubGateMaker) *sendingRig {
	return newSendingRigLife(t, mode, hooks, gate, leaseLife)
}

func newSendingRigLife(t *testing.T, mode testnats.CatchupAnswerMode, hooks catchup.Hooks, gate bus.HubGateMaker, life time.Duration) *sendingRig {
	t.Helper()
	return newSendingRigLogged(t, mode, hooks, gate, life, nil)
}

// newSendingRigLogged is newSendingRigLife with the replica's lines going to logger, slog.Default()
// when nil.
func newSendingRigLogged(t *testing.T, mode testnats.CatchupAnswerMode, hooks catchup.Hooks, gate bus.HubGateMaker, life time.Duration, logger *slog.Logger) *sendingRig {
	t.Helper()
	r := newRig(t, startCallers)
	r.cluster.Callout().SetSendingMode(mode)
	r.cluster.Callout().SetSendingLife(life)
	closed := &recorder[leaseSocket]{}
	hooks.SendingLife = life
	hooks.ConfirmMargin = 2 * time.Minute
	hooks.SocketClosed = func(connection string, at time.Time) { closed.add(leaseSocket{connection, at}) }
	wire := newLeaseWire(t, r.cluster.Servers[0].URL())
	hooks.SendingURLs = []string{wire.url}
	chains := catchuptest.NewChains()
	slotWrites := &recorder[string]{}
	p := r.launch("lease", 0, replicaConfig{logger: logger, hooks: hooks, hubGate: gate, chain: chains, slots: catchup.SlotHooks{Written: func(_ int, kind, outcome string) { slotWrites.add(kind + ":" + outcome) }}})
	return &sendingRig{rig: r, p: p, closed: closed, wire: wire, chains: chains, slotWrites: slotWrites}
}

func leaseServes(t *testing.T, r *sendingRig) {
	t.Helper()
	testwait.Until(t, "the replica to serve", func() (bool, bool) { got := catchup.ServingForTest(r.p.service); return got, got })
	for _, subject := range catchuptest.EndpointSubjects() {
		r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, subject)
	}
}

func (r *sendingRig) sender(t *testing.T) *bus.Client {
	t.Helper()
	return testwait.Until(t, "an admitted expiry-checked sending connection", func() (*bus.Client, bool) {
		client := catchup.SendingClientForTest(r.p.service)
		return client, client != nil && client.Connected()
	})
}

func (r *sendingRig) dials() []testnats.CatchupCalloutRequest {
	var requests []testnats.CatchupCalloutRequest
	for _, request := range r.cluster.Callout().Requests() {
		if strings.HasPrefix(request.Name, catchup.ServiceName+"-send") {
			requests = append(requests, request)
		}
	}
	return requests
}

// A dial that the bus tried again would keep its connection name, so the callout's count of requests
// alone does not show a new dial.
func (r *sendingRig) sendingAttempts() int {
	connections := map[string]bool{}
	for _, dial := range r.dials() {
		connections[dial.Connection] = true
	}
	return len(connections)
}

func (r *sendingRig) requireStopped(t *testing.T) {
	t.Helper()
	if catchup.ServingForTest(r.p.service) {
		t.Fatal("the replica serves with no usable sender")
	}
	before := len(r.slotWrites.all())
	r.p.slotRun.Step(t, 5*time.Second)
	if writes := r.slotWrites.all(); len(writes) != before {
		t.Errorf("stopped replica wrote slots: %v", writes[before:])
	}
	if got := counter(t, r.p.service, catchup.SlotsHeldSeries); got != 0 {
		t.Fatalf("with no usable sender, slots held = %d, want 0", got)
	}
	if got := counter(t, r.p.service, catchup.StartWaitingSeries); got != 0 {
		t.Errorf("after the start wait, start_waiting = %d, want 0", got)
	}
	requireNoAnswer(t, r.rig, "with no usable sender")
	answersNoRequest(t, r.rig, "with no usable sender")
}

func TestServingStopsWhenTheLastSendingConnectionCloses(t *testing.T) {
	t.Run("control_full", confirmationControlFull)
}

// With ENVOY_NOTIFICATIONS held full while ENVOY_CONTROL has room, serving goes on across renewals,
// each new witness landing in ENVOY_CONTROL (confirmationNotificationsFull).
func TestServingGoesOnWhileTheNotificationsStreamIsFull(t *testing.T) {
	t.Run("notifications_full", confirmationNotificationsFull)
}

// With the callout silent past L, serving stops once the replica closes its last sending
// connection, each before its user's exp, while the replica keeps dialing; once the callout answers
// again, the replica dials an admitted sending connection and serves with no restart.
func TestServingStopsWhileTheSendingCalloutIsSilentAndResumesOnceItAnswers(t *testing.T) {
	servingStopsUntilTheCalloutAnswers(t, testnats.AnswerSilent)
}

// With the callout refusing every sending dial after the replica's start wait, the replica holds no
// usable sending connection and serves nothing while it keeps dialing, a new connection after each
// refused try; once the callout answers, it serves with no restart.
func TestServingStopsWhileTheSendingCalloutRefusesAndResumesOnceItAnswers(t *testing.T) {
	servingStopsUntilTheCalloutAnswers(t, testnats.AnswerRefused)
}

// Once the replica has read a confirmation record it cannot take, it dials no sending connection
// again: with the callout refusing every sending dial, the replica dials one after another until it
// reads the record, and in the four retry pauses after that the callout sees at most the dial under
// way then.
func TestNoSendingDialFollowsABadConfirmationRecord(t *testing.T) {
	r := newSendingRig(t, testnats.AnswerRefused, catchup.Hooks{}, nil)
	testwait.Until(t, "the replica's second refused sending dial", func() (int, bool) {
		n := len(r.dials())
		return n, n >= 2
	})
	if _, err := r.js.Publish(testnats.Context(t), native.CatchupVisibilitySubject, []byte(`{"form":4,"stream_id":"control","confirmed":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := catchup.ConfirmationTryForTest(testnats.Context(t), r.p.service); err != nil {
		t.Fatal(err)
	}
	if n := counter(t, r.p.service, catchup.RecordFormRefusedSeries); n != 1 {
		t.Fatalf("%s counts %d after the replica's read of the record, want 1", catchup.RecordFormRefusedSeries, n)
	}
	before := len(r.dials())
	testwait.Span(t, 4*sendingRetryPause, "a sending dial that does not come shows only as its absence")
	if n := len(r.dials()) - before; n > 1 {
		t.Errorf("the replica made %d sending dials after it read a confirmation record it cannot take, want at most the one under way then", n)
	}
}

func holdsWithin(t *testing.T, bound time.Duration, what string, holds func() bool) {
	t.Helper()
	began := time.Now()
	testwait.Until(t, what, func() (bool, bool) {
		held := holds()
		return held, held || time.Since(began) > bound
	})
}

func servingStopsUntilTheCalloutAnswers(t *testing.T, mode testnats.CatchupAnswerMode) {
	initial := testnats.AnswerCapped
	if mode == testnats.AnswerRefused {
		initial = mode
	}
	logs := &logtest.Buffer{}
	r := newSendingRigLogged(t, initial, catchup.Hooks{}, nil, leaseLife, slog.New(slog.NewJSONHandler(logs, nil)))
	if mode == testnats.AnswerSilent {
		r.sender(t)
		testwait.Until(t, "the replica to serve", func() (bool, bool) { got := catchup.ServingForTest(r.p.service); return got, got })
		r.cover(r.p)
		r.cluster.Callout().SetSendingMode(mode)
	}
	testwait.Until(t, "the sender's start wait to end", func() (bool, bool) {
		passed := catchup.SendingStartPassedForTest(r.p.service)
		return passed, passed
	})
	holdsWithin(t, sendingRetryObservation, "two sending dials with the replica stopped, or the end of one sending retry interval plus the NATS dial timeout and fixture routing allowance", func() bool {
		return len(r.dials()) >= 2 && !catchup.ServingForTest(r.p.service)
	})
	if n := len(r.dials()); n < 2 {
		t.Fatalf("sending retry made %d dials in %s after the start wait, want at least two", n, sendingRetryObservation)
	}
	if catchup.ServingForTest(r.p.service) {
		t.Fatal("the replica serves with no usable sending connection")
	}
	r.requireStopped(t)
	before := len(r.dials())
	holdsWithin(t, sendingRetryObservation, "a sending retry of the stopped replica, or the end of the sending retry interval plus the NATS dial timeout and fixture routing allowance", func() bool {
		return len(r.dials()) > before
	})
	if n := len(r.dials()); n <= before {
		t.Fatalf("stopped replica made no sending retry in %s: dials stayed at %d", sendingRetryObservation, n)
	}
	if mode == testnats.AnswerRefused {
		attempts := r.sendingAttempts()
		holdsWithin(t, sendingAttemptObservation, "a new sending connection after refused dials, or the end of one try up to its dial timeout and the dialer's retry pause", func() bool {
			return r.sendingAttempts() > attempts
		})
		if n := r.sendingAttempts(); n <= attempts {
			t.Fatalf("the dialer started no new sending connection in %s after refused dials: attempts stayed at %d", sendingAttemptObservation, n)
		}
	}
	if mode == testnats.AnswerSilent {
		closedBeforeExp := func(dial testnats.CatchupCalloutRequest) bool {
			for _, socket := range r.closed.all() {
				if socket.connection == dial.Connection && socket.at.Before(dial.Expires) {
					return true
				}
			}
			return false
		}
		testwait.Until(t, "a local socket close before exp of each admitted sender, or the end of the last one's exp", func() (bool, bool) {
			closed, passed := true, true
			for _, dial := range r.dials() {
				if dial.Admitted && !closedBeforeExp(dial) {
					closed = false
					passed = passed && time.Now().After(dial.Expires.Add(sendingRouteAllowance))
				}
			}
			return closed, closed || passed
		})
		for _, dial := range r.dials() {
			if dial.Admitted && !closedBeforeExp(dial) {
				t.Errorf("admitted sender %s has no local socket close before exp %s", dial.Connection, dial.Expires)
			}
		}
		loggedEnd := func() bool {
			for _, line := range logtest.JSONLines(t, logs.String()) {
				if line["msg"] != "catch-up's sending connection in use ended" {
					continue
				}
				conn, _ := line["connection"].(string)
				_, hasErr := line["last_error"]
				if conn != "" && line["reason"] == "its planned end came" && hasErr {
					return true
				}
			}
			return false
		}
		if !testwait.Holds(2*time.Second, 20*time.Millisecond, loggedEnd) {
			t.Errorf("the replica did not log why its sending connection in use ended:\n%s", logs.String())
		}
	}
	restored := len(r.dials())
	r.cluster.Callout().SetSendingMode(testnats.AnswerCapped)
	admitted := func() bool {
		for _, dial := range r.dials()[restored:] {
			if dial.Admitted {
				return true
			}
		}
		return false
	}
	holdsWithin(t, sendingRecoveryObservation, "an admitted sending dial, or the end of one in-flight try, a retry pause, a dial and an expiry read", admitted)
	if !admitted() {
		t.Fatalf("no admitted sending dial within %s after the callout answered again", sendingRecoveryObservation)
	}
	r.sender(t)
	testwait.Until(t, "serving to recover without restart", func() (bool, bool) { got := catchup.ServingForTest(r.p.service); return got, got })
	r.cover(r.p)
	if got := counter(t, r.p.service, catchup.SlotsHeldSeries); got == 0 {
		t.Error("recovered replica holds no slot")
	}
	for _, close := range r.closed.all() {
		for _, dial := range r.dials() {
			if dial.Admitted && dial.Connection == close.connection && !close.at.Before(dial.Expires) {
				t.Errorf("socket %s closed at %s, not before exp %s", close.connection, close.at, dial.Expires)
			}
		}
	}
}

func TestASendingConnectionWithAnUncappedUserNeverSends(t *testing.T) {
	for _, mode := range []testnats.CatchupAnswerMode{testnats.AnswerNoExpiry, testnats.AnswerLongExpiry} {
		t.Run(map[testnats.CatchupAnswerMode]string{testnats.AnswerNoExpiry: "missing", testnats.AnswerLongExpiry: "long"}[mode], func(t *testing.T) {
			r := newSendingRig(t, mode, catchup.Hooks{}, nil)
			testwait.Until(t, "two expiry refusals", func() (int64, bool) {
				n := counter(t, r.p.service, catchup.LeaseEventsSeries+`{event="expiry_refused"}`)
				return n, n >= 2 || catchup.ServingForTest(r.p.service)
			})
			if n := counter(t, r.p.service, catchup.LeaseEventsSeries+`{event="expiry_refused"}`); n < 2 {
				t.Fatalf("uncapped sending connections served with %d expiry refusals", n)
			}
			r.requireStopped(t)
			for _, dial := range r.dials() {
				if dial.User != natscred.CatchupAnswerUser {
					t.Errorf("sending dial uses %s", dial.User)
				}
			}
			reads := 0
			for _, send := range r.wire.sent() {
				if send.subject == "$SYS.REQ.USER.INFO" {
					reads++
				} else {
					t.Errorf("uncapped connection handed content to NATS: %+v", send)
				}
			}
			if reads < 2 {
				t.Errorf("expiry-refused dials made %d expiry reads, want at least two", reads)
			}
			r.cluster.Callout().SetSendingMode(testnats.AnswerCapped)
			r.sender(t)
			testwait.Until(t, "the capped connection to serve", func() (bool, bool) { got := catchup.ServingForTest(r.p.service); return got, got })
			ctx, _ := r.registerContext(rigSession)
			seq := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx, Data: []byte("capped")})
			c := r.client(1, ctx)
			got := c.catchUp(0)
			if len(got.handled) != 1 || got.handled[0] != seq {
				t.Errorf("capped connection delivered %+v", got)
			}
		})
	}
}

func TestOnlyCatchupAnswerConnectionsSendFramesAndAnswers(t *testing.T) {
	r := newSendingRig(t, testnats.AnswerCapped, catchup.Hooks{}, nil)
	r.sender(t)
	testwait.Until(t, "the replica to serve", func() (bool, bool) { got := catchup.ServingForTest(r.p.service); return got, got })
	r.cover(r.p)
	ctx, _ := r.registerContext(rigSession, alphaTopic)
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx, Data: []byte("frame")})
	c := r.client(1, ctx)
	attempt := newRequestID()
	c.send(own(attempt, 0))
	ownAnswer, _ := c.answerOf(attempt)
	if frames := c.framesOf(attempt, -1); ownAnswer.Result == nil || len(frames) != 1 {
		t.Fatalf("catch-up answered %+v with %d frames, want one frame and a result", ownAnswer, len(frames))
	}
	r.writer.Notification(alphaTopic, []byte("source"))
	read := c.storedRead(readAfter(alphaTopic, r.writer.NotificationsIdentity(), 0, 1))
	if read.Result == nil {
		t.Fatalf("the slot subscription's stored read answered %+v", read)
	}
	if len(read.Result.Messages) != 1 {
		t.Fatalf("stored read delivered %d items, want one", len(read.Result.Messages))
	}
	d := &daemonCase{t: t, r: r.rig, a: r.p, x: ctx, daemons: map[string]*natsgo.Conn{infraToken: r.cluster.Connect(t, 2, r.cluster.Daemon(t, infraToken))}}
	if answer := d.read(infraToken, d.sessionRead(0, 1)); answer.Result == nil {
		t.Fatalf("daemon read refused %+v", answer.Refusal)
	}
	r.idle(ctx)
	pred, predContext := "ses_lease_predecessor", newContext()
	r.chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorUnresponsive, time.Now().Add(time.Hour), pred)...)
	inherited := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: predContext})
	answer, frames := c.inherit("", nil)
	requireInherited(t, answer, frames, inherited)
	r.idle(ctx)
	replayID := newRequestID()
	replaySubject, err := listenerwire.CatchupReplaySubject("lease-test")
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := r.operator.RequestWithContext(testnats.Context(t), replaySubject, encode(t, listenerwire.CatchupReplayRequest{RequestID: replayID, SessionID: rigSession, ContextID: ctx}))
	if err != nil {
		t.Fatal(err)
	}
	replayAnswer, err := listenerwire.DecodeCatchup[listenerwire.CatchupReplayAnswer](replayed.Data)
	if err != nil || replayAnswer.Result == nil {
		t.Fatalf("replay answered %+v (%v)", replayAnswer, err)
	}
	if err := catchup.FlushSendingForTest(testwait.Context(t), r.p.service); err != nil {
		t.Fatal(err)
	}
	framesSent, answersSent := 0, 0
	for _, send := range r.wire.sent() {
		if strings.HasPrefix(send.subject, native.SessionLivePrefix) || strings.HasPrefix(send.subject, "_R_.") || strings.HasPrefix(send.subject, "_INBOX_envoy.") {
			if send.user != natscred.CatchupAnswerUser || !strings.HasPrefix(send.name, catchup.ServiceName+"-send-") {
				t.Errorf("content sent by %s as %s", send.name, send.user)
			}
			admitted := false
			for _, dial := range r.dials() {
				if dial.Name == send.name && dial.Admitted && dial.Expires.After(send.at) {
					admitted = true
				}
			}
			if !admitted {
				t.Errorf("content on %s has no admitted unexpired callout user: %+v", send.subject, send)
			}
			if strings.HasPrefix(send.subject, native.SessionLivePrefix) {
				framesSent++
			} else {
				answersSent++
			}
		}
	}
	if framesSent < 3 || answersSent < 2 {
		t.Errorf("sending wire saw %d frames and %d stored/daemon answers, want at least 3 and 2", framesSent, answersSent)
	}
	for _, send := range r.p.subjects(t) {
		if strings.HasPrefix(send, native.SessionLivePrefix) {
			t.Errorf("frame sent off the sending connection: %s", send)
		}
	}
	storage := r.cluster.ConnectCatchup(t, 0, natscred.CatchupStoreUser)
	live, err := native.SessionLiveSubject(rigSession, ctx)
	if err != nil {
		t.Fatal(err)
	}
	requirePublishRefused(t, storage, live, []byte("forbidden"))
	for _, conn := range r.cluster.Servers[0].Connections(t) {
		if strings.HasPrefix(conn.Name, catchup.ServiceName+"-send") {
			if conn.InMsgs == 0 {
				continue
			}
			if conn.NumSubs != 0 {
				t.Errorf("sending connection %d keeps %d subscriptions", conn.Cid, conn.NumSubs)
			}
		}
	}
}

func TestAFailedFlushEndsTheSendingConnection(t *testing.T) {
	for _, cancelFlush := range []bool{false, true} {
		t.Run(map[bool]string{false: "timeout", true: "cancel"}[cancelFlush], func(t *testing.T) {
			entered := make(chan struct{}, 1)
			var hold atomic.Bool
			r := newSendingRig(t, testnats.AnswerCapped, catchup.Hooks{FlushHeld: func(ctx context.Context, _ string) {
				if hold.Load() {
					select {
					case entered <- struct{}{}:
					default:
					}
				}
			}}, nil)
			old := r.sender(t)
			pinged, release := r.wire.holdPongs()
			defer release()
			hold.Store(true)
			flushCtx, cancel := context.WithTimeout(testwait.Context(t), 350*time.Millisecond)
			defer cancel()
			flushed := make(chan error, 1)
			go func() { flushed <- catchup.FlushSendingForTest(flushCtx, r.p.service) }()
			testwait.Receive(t, "the flush hook to run", entered)
			testwait.Receive(t, "the flush's PING to reach its server", pinged)
			sent := make(chan error, 2)
			for range 2 {
				go func() {
					sent <- catchup.SendOnForTest(testwait.Context(t), r.p.service, old, bus.SubjectWrite{Subject: queuedReplies + ".failed", Data: []byte("must not send")})
				}()
			}
			if cancelFlush {
				cancel()
			}
			if err := testwait.Receive(t, "the failed flush", flushed); err == nil {
				t.Error("held flush answered nil")
			}
			for range 2 {
				if err := testwait.Receive(t, "a send waiting behind the flush", sent); !errors.Is(err, bus.ErrConnectionEnded) {
					t.Errorf("waiting send answered %v, want ErrConnectionEnded", err)
				}
			}
			hold.Store(false)
			release()
			if old.Connected() {
				t.Error("a failed flush left its connection open")
			}
			testwait.Until(t, "the replacement after a failed flush", func() (*bus.Client, bool) {
				got := catchup.SendingClientForTest(r.p.service)
				return got, got != nil && got != old
			})
		})
	}
}

// sendingHubChecks is each run of a sending dial's hub check that logs holds, in order: each line of
// the hub check that names the sending connection.
func sendingHubChecks(t *testing.T, logs *logtest.Buffer) []map[string]any {
	t.Helper()
	var checks []map[string]any
	for _, line := range logtest.JSONLines(t, logs.String()) {
		if _, sending := line["sending"]; sending && line["msg"] == catchup.HubCheckLine {
			checks = append(checks, line)
		}
	}
	return checks
}

// Each run of a sending dial's hub check logs the sending connection's server build, its version
// and git_commit, and the verdict, as the replica's own hub check logs its connections: the hub
// seam refuses the first sending dials, each logged with its refusal before the replica closes it,
// and then admits one, logged as passing.
func TestEachSendingDialLogsItsServersBuildAndTheVerdict(t *testing.T) {
	var refuse atomic.Bool
	refuse.Store(true)
	gate := func(service natsversion.Service, clients ...*bus.Client) *bus.HubGate {
		rule := natsversion.HubRule{}
		if len(clients) == 1 && refuse.Load() {
			rule = natsversion.HubRule{General: true, Patched: []natsversion.HubBuild{{Version: "0.0.0", GitCommit: "not-this-build"}}}
		}
		return bus.NewHubGateForTest(t, service, rule, clients...)
	}
	logs := &logtest.Buffer{}
	r := newSendingRigLogged(t, testnats.AnswerCapped, catchup.Hooks{}, gate, 20*time.Second, slog.New(slog.NewJSONHandler(logs, nil)))
	line := func(passes bool) map[string]any {
		for _, check := range sendingHubChecks(t, logs) {
			if (verdict(check) == catchup.HubCheckPasses) == passes {
				return check
			}
		}
		return nil
	}
	testwait.Until(t, "two refused sending dials, the first logged before the replica closed it and dialed again", func() (int, bool) {
		n := len(r.dials())
		return n, n >= 2
	})
	refused := line(false)
	if refused == nil {
		t.Fatalf("the replica's log holds no hub check of a refused sending dial after %d dials:\n%s", len(r.dials()), logs.String())
	}
	refuse.Store(false)
	r.sender(t)
	admitted := line(true)
	if admitted == nil {
		t.Fatalf("the replica's log holds no hub check of the admitted sending dial that stands:\n%s", logs.String())
	}
	for name, check := range map[string]map[string]any{"refused": refused, "admitted": admitted} {
		build, unreadable, logged := read(check, "sending")
		group, _ := check["sending"].(map[string]any)
		_, commit := group["git_commit"]
		if !logged || unreadable || !commit || build.Version != natsserver.VERSION {
			t.Errorf("the %s sending dial's hub check logged of its server %+v (unreadable %t, logged %t, git_commit named %t), want version %s and its git_commit: %v", name, build, unreadable, logged, commit, natsserver.VERSION, check)
		}
	}
}

func TestARefusedSendingDialNeverJoinsTheCheck(t *testing.T) {
	var refuse atomic.Bool
	refuse.Store(true)
	gate := func(service natsversion.Service, clients ...*bus.Client) *bus.HubGate {
		rule := natsversion.HubRule{}
		if len(clients) == 1 && refuse.Load() {
			rule = natsversion.HubRule{General: true, Patched: []natsversion.HubBuild{{Version: "0.0.0", GitCommit: "not-this-build"}}}
		}
		return bus.NewHubGateForTest(t, service, rule, clients...)
	}
	r := newSendingRigLife(t, testnats.AnswerCapped, catchup.Hooks{}, gate, 20*time.Second)
	testwait.Until(t, "two refused sending hub gates", func() (int, bool) {
		n := len(r.dials())
		return n, n >= 2 || catchup.ServingForTest(r.p.service)
	})
	if catchup.ServingForTest(r.p.service) {
		t.Fatal("hub-refused sending connection made the replica serve")
	}
	r.requireStopped(t)
	closed := r.closed.all()
	for _, dial := range r.dials() {
		found := false
		for _, socket := range closed {
			if socket.connection == dial.Connection {
				found = true
			}
		}
		if !found {
			t.Errorf("hub-refused sender %s was left open", dial.Connection)
		}
	}
	requireHealthAnswers(t, r.p.service, listenerwire.Health{Status: listenerwire.HealthHealthy}, http.StatusOK, http.StatusOK)
	refuse.Store(false)
	r.sender(t)
	testwait.Until(t, "the admitted sender to serve", func() (bool, bool) { got := catchup.ServingForTest(r.p.service); return got, got })
	r.cover(r.p)
	old := r.sender(t)
	refuse.Store(true)
	before := len(r.dials())
	renewal := testwait.Until(t, "the refused renewal dial", func() (string, bool) {
		dials := r.dials()
		if len(dials) <= before {
			return "", false
		}
		return dials[len(dials)-1].Connection, true
	})
	testwait.Until(t, "the refused renewal to close or replace the sender", func() (bool, bool) {
		for _, socket := range r.closed.all() {
			if socket.connection == renewal {
				return true, true
			}
		}
		return false, catchup.SendingClientForTest(r.p.service) != old
	})
	if catchup.SendingClientForTest(r.p.service) != old {
		t.Fatal("a hub-refused renewal replaced the still-usable sender")
	}
	if !old.Connected() || !catchup.ServingForTest(r.p.service) {
		t.Fatal("a refused renewal stopped the still-usable sender")
	}
	if held := counter(t, r.p.service, catchup.SlotsHeldSeries); held == 0 {
		t.Fatal("a refused renewal dropped every rate slot")
	}
	beforeWrites := len(r.slotWrites.all())
	r.p.slotRun.Step(t, 5*time.Second)
	writes := r.slotWrites.all()
	renewed := false
	for _, write := range writes[beforeWrites:] {
		if write == "renewal:acknowledged" {
			renewed = true
		}
	}
	if !renewed {
		t.Fatalf("refused sending dial stopped acknowledged slot renewals: %v", writes[beforeWrites:])
	}
	ctx, _ := r.registerContext(rigSession, alphaTopic)
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx})
	r.writer.Notification(alphaTopic, []byte("renewing"))
	c := r.client(1, ctx)
	attempt := newRequestID()
	c.send(own(attempt, 0))
	answer, _ := c.answerOf(attempt)
	if answer.Result == nil || len(c.framesOf(attempt, -1)) != 1 {
		t.Fatalf("refused renewal lost frames: %+v", answer)
	}
	if read := c.storedRead(readAfter(alphaTopic, r.writer.NotificationsIdentity(), 0, 1)); read.Result == nil {
		t.Fatalf("refused renewal made stored reads unavailable: %+v", read.Refusal)
	}
	requireHealthAnswers(t, r.p.service, listenerwire.Health{Status: listenerwire.HealthHealthy}, http.StatusOK, http.StatusOK)
	if catchup.SendingClientForTest(r.p.service) != old || !old.Connected() {
		t.Error("refused renewal replaced the remaining sending connection")
	}
	refuse.Store(false)
}

func TestAPausedSendingClientIsClosedAtItsExpiry(t *testing.T) {
	r := newSendingRigLife(t, testnats.AnswerCapped, catchup.Hooks{}, nil, 6*time.Second)
	old := r.sender(t)
	conn := old.Connection()
	pinned, err := catchup.PinnedForTest(r.p.service)
	if err != nil {
		t.Fatal(err)
	}
	pin := pinned.Connection()
	r.cluster.RenewToken(t)
	if old.Connection() != conn || pinned.Connection() != pin || conn.Stats().Reconnects != 0 || pin.Stats().Reconnects != 0 {
		t.Fatal("token renewal replaced a sending or pinned socket")
	}
	replacement := testwait.Until(t, "the L/2 sending renewal", func() (*bus.Client, bool) {
		got := catchup.SendingClientForTest(r.p.service)
		return got, got != nil && got != old
	})
	var firstDial, nextDial time.Time
	for _, dial := range r.dials() {
		if dial.Name == conn.Opts.Name {
			firstDial = dial.IssuedAt
		}
		if dial.Name == replacement.Connection().Opts.Name {
			nextDial = dial.IssuedAt
		}
	}
	if span := nextDial.Sub(firstDial); span < 2*time.Second || span > 4*time.Second {
		t.Errorf("L/2 renewal's server iat span = %s, want 3s within whole-second precision", span)
	}
	if n := counter(t, r.p.service, catchup.LeaseEventsSeries+`{event="renewal"}`); n == 0 {
		t.Error("L/2 replacement counted no renewal")
	}
	testwait.Until(t, "the replaced sender to close", func() (bool, bool) { got := old.Connected(); return got, !got })
	if conn.Stats().Reconnects != 0 {
		t.Errorf("sending socket reconnected %d times", conn.Stats().Reconnects)
	}
	if err := old.Send(bus.SubjectWrite{Subject: queuedReplies + ".expired", Data: []byte("late")}); !errors.Is(err, bus.ErrConnectionEnded) {
		t.Errorf("expired sender answered %v", err)
	}
	t.Run("the server expires a stopped client", func(t *testing.T) {
		cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold, Callout: &testnats.CatchupCallout{AnswerLife: leaseLife}})
		live, err := native.SessionLiveSubject(rigSession, newContext())
		if err != nil {
			t.Fatal(err)
		}
		operator := cluster.Connect(t, 0, cluster.Operator)
		sub, err := operator.SubscribeSync(live)
		if err != nil {
			t.Fatal(err)
		}
		if err := operator.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
		process, ready := testnats.StartProcess(t, os.Args[0], "TestLeasePausedClientHelper",
			"ENVOY_LEASE_HELPER=1", "ENVOY_LEASE_URL="+cluster.Servers[0].URL(), "ENVOY_LEASE_TOKEN_FILE="+cluster.TokenFile(), "ENVOY_LEASE_LIVE="+live)
		pid, err := strconv.Atoi(strings.TrimSpace(ready))
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGCONT) })
		var reason string
		testwait.Until(t, "the server to expire the paused sending socket", func() (string, bool) {
			for _, c := range cluster.Servers[0].Connections(t) {
				if c.Name == "lease-paused-client" && c.Stop != nil {
					reason = c.Reason
					return reason, true
				}
			}
			return "", false
		})
		if reason != "Authentication Expired" {
			t.Errorf("server closed paused socket with %q, want Authentication Expired", reason)
		}
		if err := syscall.Kill(pid, syscall.SIGCONT); err != nil {
			t.Fatal(err)
		}
		process.Stop(t)
		if err := operator.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
		if pending, _, err := sub.Pending(); err != nil || pending != 0 {
			t.Errorf("publish after server expiry delivered %d messages (%v)", pending, err)
		}
	})
}

func TestLeasePausedClientHelper(t *testing.T) {
	if os.Getenv("ENVOY_LEASE_HELPER") != "1" {
		return
	}
	token, err := os.ReadFile(os.Getenv("ENVOY_LEASE_TOKEN_FILE"))
	if err != nil {
		t.Fatal(err)
	}
	conn, reader, err := leaseRawConnect(testwait.Context(t), os.Getenv("ENVOY_LEASE_URL"), strings.TrimSpace(string(token)), "lease-paused-client")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Printf("%s%d\n", testnats.ProcessReady, os.Getpid())
	testnats.AwaitStop()
	subject := os.Getenv("ENVOY_LEASE_LIVE")
	_, _ = fmt.Fprintf(conn, "PUB %s 4\r\nlate\r\nPING\r\n", subject)
	line, err := leaseReadExpiryClose(testwait.Context(t), conn, reader)
	if err != nil || !strings.Contains(line, "Authentication Expired") {
		t.Errorf("resumed client read %q (%v), want Authentication Expired", line, err)
	}
}
