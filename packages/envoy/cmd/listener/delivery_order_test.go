package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	orderSessionID = "ses_order"
	orderStream    = "stream-order"
	orderSeq       = uint64(10)
	orderInbox     = bus.RelayReplyPrefix + "order.n"
	orderRole      = "order-role"
)

var orderData = sync.OnceValue(func() []byte {
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+orderRole, "publish.k")
	item.SourceSession = receiptDaemon
	item.Payload = `{"pad":"` + strings.Repeat("p", 640) + `"}`
	data, _ := json.Marshal(item)
	return data
})

var errOrderUnsent = errors.New("the order's publish failed")

var errOrderReceiptUnstored = errors.New("the order's receipt store did not answer")

var orderSeries = []string{
	deliveryOutcomesMetric, deliveryRefusalsMetric, deliveryExpiriesMetric, handoverReceiptsMetric,
	openReceiptsTotalMetric, openReceiptsMetric, awaitingReceiptMetric, owedOldestMetric, orderRoleReceiptsMetric,
	historyEvictedMetric,
}

const orderRoleReceiptsMetric = "envoy_role_receipts_total"

var orderReceiptResults = []string{"stored", "refused", "not_stored"}

var orderReasons = append(slices.Clone(deliveryRefusalReasons), metrics.Other)

var orderWaitDone = sync.OnceValue(func() <-chan struct{} {
	end, bounded := testwait.MainGiveUpAt()
	if !bounded {
		return nil
	}
	done := make(chan struct{})
	time.AfterFunc(time.Until(end), func() { close(done) })
	return done
})

var orderCounted = func() map[string]int {
	series := []string{
		outcomeSeries(outcomeSent), outcomeSeries(outcomeRedelivered), outcomeSeries(outcomeReceived), handoverReceiptsMetric,
		outcomeSeries(outcomeDone), outcomeSeries(outcomeNak), outcomeSeries(outcomeRefused), expirySeries(expiryStreamRemoved),
		openReceiptsTotalMetric, openReceiptsMetric, awaitingReceiptMetric, owedOldestMetric + `{recipient_state="unresponsive"}`,
	}
	for _, reason := range orderReasons {
		series = append(series, refusalSeries(reason))
	}
	for _, result := range orderReceiptResults {
		series = append(series, orderRoleReceiptsMetric+`{result="`+result+`"}`)
	}
	series = append(series, historyEvictedMetric)
	at := make(map[string]int, len(series))
	for i, name := range series {
		at[name] = i
	}
	return at
}()

type orderPublishCall struct {
	msg    *natsgo.Msg
	result chan error
}

type orderReceiptCall struct {
	result chan error
}

type orderFlight struct {
	attempt orderPublishCall
	done    chan error
	frame   int
}

type orderFixture struct {
	met          *metrics.Registry
	outcomes     *deliveryOutcomes
	roleReceipts *metrics.Counter
	logger       *logging.Logger
	baseline     []float64
	reusable     bool
}

type orderRelay struct {
	relays                         *sessionRelays
	met                            *metrics.Registry
	baseline, observed             []float64
	clock                          *clocktest.Fake
	run                            *relayRun
	runs                           int
	created, stored                time.Time
	message                        orderMessage
	data                           []byte
	header                         natsgo.Header
	frames                         map[int]*relayFrame
	tokens                         map[orderToken]string
	publishes                      chan orderPublishCall
	abandoned                      chan struct{}
	wait                           <-chan struct{}
	flight                         orderFlight
	receipts, acks, naks, progress atomic.Int32
	receiptFails                   atomic.Int32
	receiptCalls                   chan orderReceiptCall
	held                           atomic.Int32
	publishing                     atomic.Int32
	receivers                      int
}

type orderAcker struct{ relay *orderRelay }

func (a orderAcker) Ack() error                       { a.relay.acks.Add(1); return nil }
func (a orderAcker) InProgress() error                { a.relay.progress.Add(1); return nil }
func (a orderAcker) NakWithDelay(time.Duration) error { a.relay.naks.Add(1); return nil }

type orderPull struct{}

func (orderPull) Detach(context.Context) error                            { return nil }
func (orderPull) Release(context.Context, bus.ConsumerBound) (int, error) { return 0, nil }
func (orderPull) MayLeaveRequest() bool                                   { return false }

func newOrderFixture() *orderFixture {
	met := metrics.New()
	return &orderFixture{
		met:          met,
		outcomes:     newDeliveryOutcomes(met),
		roleReceipts: met.NewCounter(orderRoleReceiptsMetric, "The order test's role receipts, by result."),
		logger:       logging.NewWithWriter("test", io.Discard),
		baseline:     make([]float64, len(orderCounted)),
	}
}

func newOrderRelay(message orderMessage) *orderRelay {
	return newOrderFixture().relay(message)
}

func (f *orderFixture) relay(message orderMessage) *orderRelay {
	r := &orderRelay{
		met:          f.met,
		baseline:     f.baseline,
		clock:        clocktest.New(presenceStart),
		created:      presenceStart.Add(-time.Hour),
		stored:       presenceStart.Add(-message.age),
		message:      message,
		data:         orderData(),
		frames:       map[int]*relayFrame{},
		tokens:       map[orderToken]string{},
		publishes:    make(chan orderPublishCall),
		abandoned:    make(chan struct{}),
		wait:         orderWaitDone(),
		receiptCalls: make(chan orderReceiptCall, 1),
		header:       natsgo.Header{},
	}
	if message.role {
		r.header.Set(receiptsWire, "true")
		r.header.Set(receiptIDWire, "envoy.receipt."+orderRole+".m")
		r.header.Set(receiptKeyWire, "k")
		r.header.Set(receiptRoleWire, orderRole)
	}
	r.relays = &sessionRelays{
		delivery:       &sessionDelivery{outcomes: f.outcomes, relayPublish: r.publish},
		clock:          r.clock,
		logger:         f.logger,
		inbox:          orderInbox,
		replyPrefix:    orderInbox + ".",
		handOverCtx:    context.Background(),
		nakDelay:       relayNakDelay,
		frames:         map[string]*relayFrame{},
		noticeFrames:   map[string]string{},
		repositoryGaps: map[string]string{orderSessionID: ""},
		cfg: listenerDeliveryHandlerConfig{publishDeadLetter: r.publishReceipt,
			roleReceipts: f.roleReceipts},
		wantedRead: func(string) (bool, relayCancelReason, uint64) { return true, relayCancelUnknown, 0 },
		probeIncarnationRead: func(context.Context, *relayRun, *relayFrame) (*jetstream.ConsumerInfo, *bus.StreamValue, probeIncarnation) {
			return nil, nil, probeMatches
		},
	}
	r.relays.owned.Store(true)
	r.receiptFails.Store(int32(message.receiptFails))
	f.outcomes.follow(r.relays)
	r.run = r.newRun()
	r.relays.relayFor(orderSessionID, nil, r.run, relayStartRegistration)
	start := bus.SessionConsumerStart{StreamID: orderStream, CreatedAt: r.created, LastSeq: orderSeq - 1}
	if message.withinBoundary {
		start.LastSeq = orderSeq
	}
	if message.priorDelivered {
		start.PriorDelivered = orderSeq
	}
	r.relays.relayStarted(r.run, start)
	r.registered()
	return r
}

func (r *orderRelay) publishReceipt(context.Context, string, contracts.Envelope, string) error {
	err := r.receiptResult()
	if err == nil {
		r.receipts.Add(1)
	}
	return err
}

func (r *orderRelay) receiptResult() error {
	if !r.message.receiptSteps {
		if r.receiptFails.Add(-1) >= 0 {
			return errOrderReceiptUnstored
		}
		return nil
	}
	call := orderReceiptCall{result: make(chan error, 1)}
	r.held.Add(1)
	defer r.held.Add(-1)
	select {
	case r.receiptCalls <- call:
	case <-r.abandoned:
		return errOrderUnsent
	case <-r.wait:
		return errors.New("timed out waiting for the role receipt's publish to start")
	}
	select {
	case err := <-call.result:
		return err
	case <-r.abandoned:
		return errOrderUnsent
	case <-r.wait:
		return errors.New("timed out waiting for the role receipt's publish result")
	}
}

func (f *inflight) pending() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.n
}

func (r *orderRelay) quiet() {
	for r.relays.lines.pending() > int(r.held.Load()) {
		select {
		case <-r.wait:
			panic(fmt.Sprintf("timed out waiting for the relay's in-flight work to become quiet: %d pending, %d role receipts held",
				r.relays.lines.pending(), r.held.Load()))
		default:
		}
		runtime.Gosched()
	}
}

func (r *orderRelay) drain() bool {
	close(r.abandoned)
	for r.publishing.Load() > 0 || r.relays.lines.pending() > 0 {
		select {
		case <-r.wait:
			return false
		default:
		}
		runtime.Gosched()
	}
	return true
}

func (r *orderRelay) registered() {
	r.relays.framesMu.Lock()
	r.relays.receiverSeenLocked(r.run.relay, bus.FirstHandlingEpochPrefix+strconv.Itoa(r.receivers))
	r.relays.framesMu.Unlock()
}

func (r *orderRelay) bound(neighbour uint64) {
	m, record := r.relays, r.run.relay
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	key := relayIdentityKey{streamID: orderStream, seq: neighbour}
	if record.identities == nil {
		record.identities = map[relayIdentityKey]*relayIdentity{}
	}
	record.identities[key] = &relayIdentity{key: key, phase: relayPhaseAcknowledged}
	m.acknowledgedKept = 1
	m.boundAcknowledgedLocked(record)
	m.acknowledgedKept = 0
	delete(record.identities, key)
}

func (r *orderRelay) newRun() *relayRun {
	r.runs++
	return &relayRun{sessionID: orderSessionID, id: "run-" + strconv.Itoa(r.runs), consumerCreated: r.created}
}

func (r *orderRelay) publish(_ context.Context, msg *natsgo.Msg) error {
	call := orderPublishCall{msg: msg, result: make(chan error, 1)}
	select {
	case r.publishes <- call:
	case <-r.abandoned:
		return errOrderUnsent
	}
	select {
	case err := <-call.result:
		return err
	case <-r.abandoned:
		return errOrderUnsent
	}
}

func (r *orderRelay) storedMessage(delivered uint64) bus.SessionMessage {
	return bus.SessionMessage{Subject: contracts.LegacyAgentSubject(orderSessionID), Header: r.header, Data: r.data, StreamSeq: orderSeq,
		Delivered: delivered, StoredAt: r.stored, SessionAcker: orderAcker{relay: r}}
}

func (r *orderRelay) start(priorDelivered bool) bus.SessionConsumerStart {
	start := bus.SessionConsumerStart{StreamID: orderStream, CreatedAt: r.created, LastSeq: orderSeq + 5}
	if priorDelivered {
		start.PriorDelivered = orderSeq
	}
	return start
}

func (r *orderRelay) age() time.Duration { return r.clock.Now().Sub(r.stored) }

func (r *orderRelay) step(e orderEvent) {
	m := r.relays
	switch e.kind {
	case orderFramed:
		r.framed(e.copy, e.delivered)
	case orderTooLarge:
		size := int64(bus.MessageBytes(r.flight.attempt.msg))
		r.flight.attempt.result <- &bus.MessageTooLargeError{Size: size, MaxPayload: size - 1}
		r.flight.attempt = r.attempt(r.flight.done)
		r.learn(r.flight.frame, r.flight.attempt, true)
	case orderPublished:
		r.flight.attempt.result <- nil
		<-r.flight.done
		r.flight = orderFlight{}
	case orderPublishFailed:
		r.flight.attempt.result <- errOrderUnsent
		<-r.flight.done
		r.flight = orderFlight{}
	case orderAnswered:
		r.answer(e)
	case orderRestart:
		m.forget(r.run, relayForgetPullEnd)
		m.relayStarted(r.run, r.start(e.priorDelivered))
	case orderRestartAtFloor, orderRestartPastFloor:
		m.forget(r.run, relayForgetOther)
		r.created = r.created.Add(time.Minute)
		r.run.consumerCreated = r.created
		start := r.start(e.priorDelivered)
		if e.kind == orderRestartPastFloor {
			start.AckFloor = orderSeq
		}
		makes(m, r.run, start)
	case orderHandOver:
		previous := r.run
		ended, cancel := context.WithCancelCause(context.Background())
		cancel(relayCancelNewEpoch)
		m.framesMu.Lock()
		paused := previous.probe != nil
		m.framesMu.Unlock()
		if !paused {
			m.handOver(previous, orderPull{}, previous.endCause(ended))
		}
		m.relayReturned(ended, previous)
		r.run = r.newRun()
		m.relayFor(orderSessionID, previous, r.run, relayStartRegistration)
		m.relayStarted(r.run, r.start(e.priorDelivered))
	case orderProbeSettled:
		r.settleProbe()
	case orderProbeEnded:
		ended, cancel := context.WithCancel(context.Background())
		cancel()
		m.settleProbeBeforeRewind(ended, r.run)
	case orderRemoved:
		m.presenceRemoved(orderStream, orderSeq)
	case orderSwept:
		m.presenceSweep(orderStream, orderSeq+1, m.presenceReadStarts())
	case orderRelayEnd:
		m.framesMu.Lock()
		r.run.returned = true
		m.framesMu.Unlock()
		m.endRelayOf(r.run, relayCancelNotOurs)
	case orderClientReplaced:
		r.receivers++
		r.registered()
	case orderClientReconnected:
		r.registered()
	case orderRefused:
		held := m.messageHeld(r.run, orderStream, orderSeq)
		if e.acked {
			_ = orderAcker{relay: r}.Ack()
		}
		m.refuse(r.run, orderStream, r.storedMessage(2), "", e.reason, e.acked, held)
	case orderAckedOutOfBand:
		held := m.messageHeld(r.run, orderStream, orderSeq)
		_ = orderAcker{relay: r}.Ack()
		m.acknowledged(held)
	case orderPendingFloor:
		m.floorOffered(r.run, relayConsumerFloor{streamID: orderStream, created: r.created, ackFloor: orderSeq, delivered: orderSeq})
		m.framesMu.Lock()
		m.floorPassedLocked(r.run.relay, relayIdentityKey{streamID: orderStream, seq: orderSeq + 1})
		m.framesMu.Unlock()
	case orderBounded:
		r.bound(orderSeq + 1)
	case orderReceiptResult:
		held := r.held.Load()
		if held == 0 {
			break
		}
		var call orderReceiptCall
		select {
		case call = <-r.receiptCalls:
		case <-r.wait:
			panic("timed out waiting for the role receipt's publish to start")
		}
		call.result <- orderReceiptErrors[e.result]
		for r.held.Load() >= held {
			select {
			case <-r.wait:
				panic("timed out waiting for the role receipt's publish result")
			default:
			}
			runtime.Gosched()
		}
	}
	r.quiet()
}

var orderReceiptErrors = map[orderReceiptOutcome]error{
	orderReceiptStored:   nil,
	orderReceiptRefused:  fmt.Errorf("the order's receipt store refused it: %w", bus.ErrRefused),
	orderReceiptUnstored: errOrderReceiptUnstored,
}

func (r *orderRelay) framed(i int, delivered uint64) {
	m, c, run := r.relays, r.message.copies[i], r.run
	ctx := context.Background()
	done := make(chan error, 1)
	if frame := r.frames[c.frame]; frame == nil {
		msg := r.storedMessage(delivered)
		r.publishing.Add(1)
		go func() {
			defer r.publishing.Add(-1)
			_, err := m.publishFrame(ctx, run, msg, frameSource{streamID: orderStream}, false, bus.RelayGapRetention, "", nil, nil)
			done <- err
		}()
	} else {
		m.framesMu.Lock()
		probing := run.probe != nil
		m.framesMu.Unlock()
		if !probing {
			if _, sent, waits := m.receiptDeadline(run); !waits || !m.rememberProbe(run, sent) {
				panic(fmt.Sprintf("the probe of frame %d did not start", c.frame))
			}
		}
		msg := r.storedMessage(frame.delivered)
		r.publishing.Add(1)
		go func() {
			defer r.publishing.Add(-1)
			if _, err := m.sendProbe(ctx, ctx, run, frame, msg, framePasses()); err != nil {
				done <- errOrderUnsent
				return
			}
			done <- nil
		}()
	}
	attempt := r.attempt(done)
	r.learn(c.frame, attempt, false)
	r.flight = orderFlight{attempt: attempt, done: done, frame: c.frame}
}

func (r *orderRelay) attempt(done chan error) orderPublishCall {
	select {
	case call := <-r.publishes:
		return call
	case err := <-done:
		panic(fmt.Sprintf("the copy's publish returned before it published: %v", err))
	}
}

func (r *orderRelay) learn(frame int, attempt orderPublishCall, notice bool) {
	m := r.relays
	token := m.replyToken(r.run, attempt.msg.Reply)
	r.tokens[orderToken{frame: frame, notice: notice}] = token
	if !notice {
		m.framesMu.Lock()
		r.frames[frame] = m.frames[token]
		m.framesMu.Unlock()
	}
}

func (r *orderRelay) settleProbe() {
	m := r.relays
	m.framesMu.Lock()
	var until time.Time
	if r.run.probe != nil {
		until = r.run.probe.nakUntil
	}
	m.framesMu.Unlock()
	if until.After(r.clock.Now()) {
		r.clock.Set(until)
	}
	m.settleProbeBeforeRewind(context.Background(), r.run)
}

func (r *orderRelay) answer(e orderEvent) {
	msg := &natsgo.Msg{Subject: r.relays.replyPrefix + orderSessionID + "." + r.tokens[e.answer.token], Data: []byte(e.answer.reply)}
	switch e.withheld {
	case orderWithheldAnswer:
		msg.Header = natsgo.Header{}
		msg.Header.Set(relayHeaderAnswer, relayAnswerWithheld)
		msg.Header.Set(relayHeaderAnswerReason, e.reason)
	case orderWithheldMark:
		msg.Header = natsgo.Header{}
		msg.Header.Set(relayHeaderWithheld, "true")
	}
	r.relays.onReply(msg)
}

func (r *orderRelay) counts() orderCounts {
	values := make([]float64, len(orderCounted))
	for line := range strings.SplitSeq(string(r.met.Text(orderSeries...)), "\n") {
		at := strings.LastIndexByte(line, ' ')
		if at < 0 || line[0] == '#' {
			continue
		}
		if i, counted := orderCounted[line[:at]]; counted {
			values[i], _ = strconv.ParseFloat(line[at+1:], 64)
		}
	}
	r.observed = slices.Clone(values)
	for i := range values {
		if i < 9 || i >= 12 {
			values[i] -= r.baseline[i]
		}
	}
	counts := orderCounts{
		sent: int(values[0]), redelivered: int(values[1]), received: int(values[2]), handoverReceipts: int(values[3]),
		done: int(values[4]), nak: int(values[5]), refused: int(values[6]), streamRemoved: int(values[7]),
		openReceiptsTotal: int(values[8]), openReceipts: int(values[9]), awaiting: int(values[10]),
		oldestOwed:        time.Duration(values[11] * float64(time.Second)),
		roleReceipts:      int(values[12+len(orderReasons)]),
		receiptsRefused:   int(values[13+len(orderReasons)]),
		receiptsNotStored: int(values[14+len(orderReasons)]),
		evicted:           int(values[15+len(orderReasons)]),
		receiptsInFlight:  int(r.held.Load()),
		acks:              int(r.acks.Load()), consumerNaks: int(r.naks.Load()), inProgress: int(r.progress.Load()),
	}
	var reasons []string
	for i, reason := range orderReasons {
		switch v := int(values[12+i]); {
		case v == 1:
			reasons = append(reasons, reason)
		case v > 1:
			reasons = append(reasons, fmt.Sprintf("%s×%d", reason, v))
		}
	}
	counts.refusal = strings.Join(reasons, "+")
	return counts
}

func (o *orderOracle) clone() *orderOracle {
	c := *o
	c.sends = slices.Clone(o.sends)
	c.forgotten = slices.Clone(o.forgotten)
	c.frames = make(map[int]*orderFrame, len(o.frames))
	for n, frame := range o.frames {
		copied := *frame
		c.frames[n] = &copied
	}
	c.tokens = make(map[orderToken]*orderTokenRecord, len(o.tokens))
	for token, record := range o.tokens {
		copied := *record
		c.tokens[token] = &copied
	}
	return &c
}

func (o *orderOracle) describe(e orderEvent) string {
	kind := func(notice bool) string {
		if notice {
			return "notice"
		}
		return "whole copy"
	}
	switch e.kind {
	case orderFramed:
		c := o.message.copies[e.copy]
		if o.frames[c.frame] != nil {
			return "a " + kind(c.notice) + " sent again by the frame's probe"
		}
		return "a " + kind(c.notice) + " framed"
	case orderPublished:
		return "a " + kind(o.message.copies[e.copy].notice) + " published"
	case orderPublishFailed:
		return "a " + kind(o.message.copies[e.copy].notice) + " that failed to publish"
	case orderAnswered:
	default:
		return e.String()
	}
	state := "a token the relay does not hold"
	if record := o.tokens[e.answer.token]; record != nil {
		switch {
		case record.state == orderTokenLive && o.frames[e.answer.token.frame].probed:
			state = "its live probed token"
		case record.state == orderTokenLive:
			state = "its live token"
		case record.state == orderTokenForgotten:
			state = "its forgotten token"
		}
	}
	reply := e.answer.reply
	switch e.withheld {
	case orderWithheldAnswer:
		reply += " withheld by Envoy-Relay-Answer"
	case orderWithheldMark:
		reply += " marked by Envoy-Relay-Withheld alone"
	}
	return fmt.Sprintf("%s to a %s, through %s", reply, kind(e.answer.token.notice), state)
}

func (c *orderClient) clone() *orderClient {
	copied := *c
	copied.answers = nil
	if c.entry != nil {
		entry := *c.entry
		entry.replies = slices.Clone(c.entry.replies)
		if c.entry.firstPending != nil {
			pending := *c.entry.firstPending
			entry.firstPending = &pending
		}
		copied.entry = &entry
	}
	return &copied
}

type orderFeature uint16

const (
	orderFailing orderFeature = 1 << iota
	orderRemoving
	orderClosing
	orderRestartingClient
	orderFailingHost
	orderProgressing
	orderRefusing
	orderAckingOutOfBand
	orderFloorReading
	orderSweeping
	orderReplacing
	orderReconnecting
	orderFailingReached
	orderBounding
	orderAll           = orderFailing | orderRemoving | orderClosing | orderRestartingClient | orderFailingHost | orderProgressing
	orderAcknowledging = orderRefusing | orderAckingOutOfBand | orderFloorReading
	orderClientChanges = orderSweeping | orderRestartingClient | orderReplacing | orderReconnecting | orderFailingReached
)

type orderScope struct {
	copies, frames int
	chosen         [][]orderCopy
	wholeProbes    bool
	plain          bool
	firstHandling  bool
	hostless       bool
	extras, breaks int
	forgets        []orderEventKind
	features       orderFeature
	withholdings   []orderEvent
	roles          []bool
	receiptFails   int
	receiptSteps   bool
	deliveredFrom  uint64
	onlyEvicted    bool
	pulled         bool
}

type orderWalk struct {
	scope      orderScope
	message    orderMessage
	events     []orderEvent
	oracle     *orderOracle
	client     *orderClient
	toClient   []int
	next       int
	flight     int
	attempting bool
	failing    bool
	extras     int
	breaks     int
	removed    bool
	withheld   bool
	framedAny  bool
	sinceFloor uint64
	restarted  bool
	mustAct    bool
	mustBreak  bool
}

func (w *orderWalk) clone() *orderWalk {
	c := *w
	c.events, c.toClient = slices.Clone(w.events), slices.Clone(w.toClient)
	c.oracle, c.client = w.oracle.clone(), w.client.clone()
	return &c
}

func (w *orderWalk) relay(e orderEvent) bool {
	if w.oracle.step(e) != nil {
		return false
	}
	w.events = append(w.events, e)
	return true
}

func (w *orderWalk) branch(visit func([]orderEvent), move func(*orderWalk) bool) {
	next := w.clone()
	if !move(next) || w.scope.onlyEvicted && next.cannotEvict() {
		return
	}
	next.explore(visit)
}

func (w *orderWalk) cannotEvict() bool {
	return w.oracle.counts.evicted == 0 && w.extras == w.scope.extras
}

func (w *orderWalk) spare(feature orderFeature) bool {
	return w.extras < w.scope.extras && w.scope.features&feature != 0
}

var orderEdgeNaks = []orderEvent{
	{kind: orderAnswered, answer: orderAnswer{reply: bus.RelayReplyNak}, withheld: orderWithheldAnswer, reason: withheldNotInProject},
	{kind: orderAnswered, answer: orderAnswer{reply: bus.RelayReplyNak}, withheld: orderWithheldMark},
}

var orderWithheldAnswers = []orderEvent{
	{kind: orderAnswered, answer: orderAnswer{reply: bus.RelayReplyDone}, withheld: orderWithheldAnswer, reason: withheldProjectNotHeld},
	{kind: orderAnswered, answer: orderAnswer{reply: bus.RelayReplyDone}, withheld: orderWithheldMark},
	{kind: orderAnswered, answer: orderAnswer{reply: bus.RelayReplyNak}, withheld: orderWithheldAnswer, reason: withheldNotInProject},
	{kind: orderAnswered, answer: orderAnswer{reply: bus.RelayReplyReceived}, withheld: orderWithheldAnswer, reason: withheldNotInProject},
	{kind: orderAnswered, answer: orderAnswer{reply: bus.RelayReplyNak}, withheld: orderWithheldMark},
}

var orderReceiptOutcomes = []orderReceiptOutcome{orderReceiptStored, orderReceiptRefused, orderReceiptUnstored}

func (w *orderWalk) explore(visit func([]orderEvent)) {
	w.act(visit)
	if w.mustAct {
		return
	}
	if w.message.receiptSteps && w.oracle.role == orderRoleInFlight {
		for _, result := range orderReceiptOutcomes {
			w.branch(visit, func(n *orderWalk) bool { return n.relay(orderEvent{kind: orderReceiptResult, result: result}) })
		}
	}
	framed := w.next == len(w.message.copies)
	if (framed || w.scope.pulled && w.next > 0) && !w.removed {
		for _, removal := range []struct {
			feature orderFeature
			kind    orderEventKind
		}{{orderRemoving, orderRemoved}, {orderSweeping, orderSwept}} {
			if w.spare(removal.feature) {
				w.branch(visit, func(n *orderWalk) bool {
					n.removed, n.extras = true, n.extras+1
					return n.relay(orderEvent{kind: removal.kind})
				})
			}
		}
	}
	if w.flight >= 0 {
		w.branch(visit, func(n *orderWalk) bool {
			i := n.flight
			if n.attempting {
				n.attempting = false
				return n.relay(orderEvent{kind: orderTooLarge, copy: i})
			}
			kind := orderPublished
			if n.failing {
				kind = orderPublishFailed
			}
			n.flight = -1
			return n.relay(orderEvent{kind: kind, copy: i})
		})
		return
	}
	if !framed && !w.mustBreak {
		w.branch(visit, func(n *orderWalk) bool { return n.frameNext(false, false) })
		if w.spare(orderFailing) {
			w.branch(visit, func(n *orderWalk) bool { return n.frameNext(true, false) })
		}
		if w.spare(orderFailingReached) && !w.message.copies[w.next].notice {
			w.branch(visit, func(n *orderWalk) bool { return n.frameNext(true, true) })
		}
	}
	w.acknowledge(visit)
	if w.oracle.probing {
		w.branch(visit, func(n *orderWalk) bool {
			n.mustBreak = true
			return n.relay(orderEvent{kind: orderProbeSettled})
		})
		if w.extras < w.scope.extras {
			w.branch(visit, func(n *orderWalk) bool {
				n.mustBreak, n.extras = true, n.extras+1
				return n.relay(orderEvent{kind: orderProbeEnded})
			})
		}
	}
	if w.mustBreak || w.breaks < w.scope.breaks && w.extras < w.scope.extras {
		forgets := w.scope.forgets
		if forgets == nil {
			forgets = []orderEventKind{orderRestart, orderRestartAtFloor, orderHandOver}
		}
		for _, kind := range forgets {
			w.branch(visit, func(n *orderWalk) bool {
				if !n.mustBreak {
					n.breaks, n.extras = n.breaks+1, n.extras+1
				}
				n.mustBreak = false
				if kind == orderRestartAtFloor || kind == orderRestartPastFloor {
					n.sinceFloor = 0
				}
				return n.relay(orderEvent{kind: kind, priorDelivered: n.framedAny})
			})
		}
	}
	if framed {
		w.end(visit)
	}
}

func (w *orderWalk) acknowledge(visit func([]orderEvent)) {
	if w.removed || w.mustBreak || w.oracle.probing {
		return
	}
	if w.spare(orderRefusing) {
		for _, acked := range []bool{true, false} {
			w.branch(visit, func(n *orderWalk) bool {
				n.extras++
				return n.relay(orderEvent{kind: orderRefused, reason: withheldProjectNotHeld, acked: acked})
			})
		}
	}
	if w.oracle.made && w.spare(orderAckingOutOfBand) {
		w.branch(visit, func(n *orderWalk) bool {
			n.extras++
			return n.relay(orderEvent{kind: orderAckedOutOfBand})
		})
	}
	if w.spare(orderFloorReading) && w.oracle.counts.acks > 0 && !w.oracle.belowFloor {
		w.branch(visit, func(n *orderWalk) bool {
			n.extras++
			return n.relay(orderEvent{kind: orderPendingFloor})
		})
	}
	if w.spare(orderBounding) && w.oracle.held() && w.oracle.acked && !w.oracle.completed {
		w.branch(visit, func(n *orderWalk) bool {
			n.extras++
			return n.relay(orderEvent{kind: orderBounded})
		})
	}
}

func (w *orderWalk) end(visit func([]orderEvent)) {
	end := w.clone()
	if w.scope.onlyEvicted && w.oracle.counts.evicted == 0 || !end.relay(orderEvent{kind: orderRelayEnd}) {
		return
	}
	if !end.message.receiptSteps || end.oracle.role != orderRoleInFlight {
		visit(end.events)
		return
	}
	for _, result := range orderReceiptOutcomes {
		if settled := end.clone(); settled.relay(orderEvent{kind: orderReceiptResult, result: result}) {
			visit(settled.events)
		}
	}
}

func (w *orderWalk) frameNext(fails, reaches bool) bool {
	i := w.next
	c := w.message.copies[i]
	var delivered uint64
	if i == 0 || w.message.copies[i-1].frame != c.frame {
		w.sinceFloor++
		delivered = w.scope.deliveredFrom + w.sinceFloor
	}
	if !w.relay(orderEvent{kind: orderFramed, copy: i, delivered: delivered}) {
		return false
	}
	w.framedAny = true
	w.next, w.flight, w.failing, w.attempting = i+1, i, fails, c.notice
	if fails {
		w.extras++
	}
	if !fails || reaches {
		w.toClient = append(w.toClient, i)
	}
	return true
}

func (w *orderWalk) answered(answers []orderEvent) bool {
	for _, answer := range answers {
		if !w.relay(answer) {
			return false
		}
	}
	w.mustAct = len(answers) == 0
	return true
}

func (w *orderWalk) answerable(token orderToken) bool {
	if w.flight < 0 {
		return true
	}
	flying := w.message.copies[w.flight]
	if token == flying.token() {
		return !w.attempting
	}
	return token.frame == flying.frame
}

func (w *orderWalk) act(visit func([]orderEvent)) {
	step := func(s orderClientStep) func(*orderWalk) bool {
		return func(n *orderWalk) bool { return n.answered(orderAnswerEvents(n.client.run(s))) }
	}
	extra := func(s orderClientStep) func(*orderWalk) bool {
		return func(n *orderWalk) bool {
			n.extras++
			return step(s)(n)
		}
	}
	publishing := w.flight >= 0
	if len(w.toClient) > 0 && w.answerable(w.message.copies[w.toClient[0]].token()) {
		w.branch(visit, func(n *orderWalk) bool {
			arriving := n.message.copies[n.toClient[0]]
			n.toClient = n.toClient[1:]
			return n.answered(orderAnswerEvents(n.client.run(orderClientStep{kind: orderArrive, copy: arriving})))
		})
		if !w.withheld && w.extras < w.scope.extras {
			for _, answer := range w.scope.withholdings {
				w.branch(visit, func(n *orderWalk) bool {
					answer.answer.token = n.message.copies[n.toClient[0]].token()
					n.toClient, n.withheld, n.extras = n.toClient[1:], true, n.extras+1
					return n.answered([]orderEvent{answer})
				})
			}
		}
	}
	entry := w.client.entry
	if entry != nil && slices.ContainsFunc(entry.replies, w.answerable) {
		w.branch(visit, step(orderClientStep{kind: orderFinish}))
		if entry.firstPending != nil {
			w.branch(visit, step(orderClientStep{kind: orderPlace}))
		}
		if entry.firstPending == nil && w.spare(orderProgressing) {
			w.branch(visit, extra(orderClientStep{kind: orderProgress}))
		}
		if w.spare(orderFailingHost) {
			w.branch(visit, extra(orderClientStep{kind: orderHostNak}))
			if entry.firstPending != nil {
				w.branch(visit, extra(orderClientStep{kind: orderFailureReported}))
			}
		}
	}
	if w.restarted && w.spare(orderReplacing) {
		w.branch(visit, func(n *orderWalk) bool {
			n.restarted, n.extras = false, n.extras+1
			return n.relay(orderEvent{kind: orderClientReplaced})
		})
	}
	if w.spare(orderReconnecting) {
		w.branch(visit, func(n *orderWalk) bool {
			n.extras++
			return n.relay(orderEvent{kind: orderClientReconnected})
		})
	}
	if publishing {
		return
	}
	later := len(w.toClient) > 0 || w.next < len(w.message.copies)
	if !w.client.closed && w.spare(orderClosing) && (entry != nil || later) {
		w.branch(visit, extra(orderClientStep{kind: orderClose}))
	}
	if w.spare(orderRestartingClient) && later {
		w.branch(visit, func(n *orderWalk) bool {
			n.restarted = true
			return extra(orderClientStep{kind: orderClientRestart})(n)
		})
	}
}

func (s orderScope) layouts() [][]orderCopy {
	var layouts [][]orderCopy
	add := func(layout []orderCopy) {
		if s.plain {
			layouts = append(layouts, layout)
		}
		if s.firstHandling && slices.ContainsFunc(layout, func(c orderCopy) bool { return !c.notice }) {
			handled := slices.Clone(layout)
			for i := range handled {
				handled[i].firstHandling = !handled[i].notice
			}
			layouts = append(layouts, handled)
		}
	}
	for _, layout := range s.chosen {
		add(layout)
	}
	if s.chosen != nil {
		return layouts
	}
	var grow func(layout []orderCopy, frame int)
	grow = func(layout []orderCopy, frame int) {
		if len(layout) == s.copies {
			if s.frames == 0 || frame == s.frames {
				add(layout)
			}
			return
		}
		patterns := [][]bool{{false}, {true}, {false, true}, {true, false}}
		if s.wholeProbes {
			patterns = append(patterns, []bool{false, false})
		}
		for _, notices := range patterns {
			if len(layout)+len(notices) > s.copies {
				continue
			}
			next := slices.Clone(layout)
			for _, notice := range notices {
				next = append(next, orderCopy{frame: frame, notice: notice})
			}
			grow(next, frame+1)
		}
	}
	grow(nil, 0)
	return layouts
}

func (s orderScope) onlyLayouts(indices ...int) orderScope {
	layouts := s.layouts()
	s.chosen = make([][]orderCopy, len(indices))
	for i, index := range indices {
		s.chosen[i] = layouts[index]
	}
	s.plain, s.firstHandling = true, false
	return s
}

func walkOrders(scope orderScope, message orderMessage, visit func([]orderEvent)) {
	(&orderWalk{scope: scope, message: message, oracle: newOrderOracle(message), client: &orderClient{hostless: scope.hostless}, flight: -1}).explore(visit)
}

type orderSequence struct {
	message  orderMessage
	hostless bool
	events   []orderEvent
}

func (s orderSequence) key() uint64 {
	var b []byte
	for _, c := range s.message.copies {
		b = append(b, byte(c.frame), orderBit(c.notice), orderBit(c.firstHandling))
	}
	b = append(b, orderBit(s.message.role), orderBit(s.message.withinBoundary), orderBit(s.message.priorDelivered), orderBit(s.message.receiptSteps))
	for _, e := range s.events {
		b = append(b, 0xff, byte(e.kind), byte(e.copy), byte(e.delivered), byte(e.answer.token.frame), orderBit(e.answer.token.notice),
			byte(e.withheld), orderBit(e.priorDelivered), orderBit(e.acked), byte(e.result))
		b = append(b, e.answer.reply...)
		b = append(b, 0)
		b = append(b, e.reason...)
	}
	h := fnv.New64a()
	_, _ = h.Write(b)
	return h.Sum64()
}

func orderBit(b bool) byte {
	if b {
		return 1
	}
	return 0
}

type orderFailure struct {
	sequence orderSequence
	step     int
	cause    string
	want     orderCounts
	got      orderCounts
}

func (f orderFailure) String() string {
	var b strings.Builder
	kind := "direct"
	if f.sequence.message.role {
		kind = "role"
	}
	client := ""
	if f.sequence.hostless {
		client = ", to a client that settles it without its host,"
	}
	if n := f.sequence.message.receiptFails; n > 0 {
		client += fmt.Sprintf(", whose first %d role receipt publishes fail,", n)
	}
	fmt.Fprintf(&b, "a %s message with copies %v%s fails at step %d (%s): the oracle expects %+v, the relay counts %+v\n",
		kind, orderLayoutText(f.sequence.message.copies), client, f.step, f.cause, f.want, f.got)
	for i, e := range f.sequence.events {
		mark := "  "
		if i == f.step {
			mark = "=>"
		}
		fmt.Fprintf(&b, "    %s %2d. %v\n", mark, i, e)
	}
	return b.String()
}

func orderLayoutText(copies []orderCopy) string {
	parts := make([]string, len(copies))
	for i, c := range copies {
		parts[i] = fmt.Sprintf("%d:%v", i, c.token())
		if c.firstHandling {
			parts[i] += " first-handling"
		}
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func orderDifferences(want, got orderCounts) string {
	var diffs []string
	ints := []struct {
		name      string
		want, got int
	}{
		{"sent", want.sent, got.sent}, {"redelivered", want.redelivered, got.redelivered},
		{"received", want.received, got.received}, {"handover_receipts", want.handoverReceipts, got.handoverReceipts},
		{"done", want.done, got.done}, {"nak", want.nak, got.nak}, {"refused", want.refused, got.refused},
		{"stream_removed", want.streamRemoved, got.streamRemoved}, {"open_receipts_total", want.openReceiptsTotal, got.openReceiptsTotal},
		{"history_evicted", want.evicted, got.evicted},
		{"role_receipts", want.roleReceipts, got.roleReceipts}, {"role_receipts_refused", want.receiptsRefused, got.receiptsRefused},
		{"role_receipts_not_stored", want.receiptsNotStored, got.receiptsNotStored}, {"role_receipts_in_flight", want.receiptsInFlight, got.receiptsInFlight},
		{"acks", want.acks, got.acks},
		{"consumer_naks", want.consumerNaks, got.consumerNaks}, {"in_progress", want.inProgress, got.inProgress},
		{"open_receipts", want.openReceipts, got.openReceipts}, {"awaiting_receipt", want.awaiting, got.awaiting},
	}
	for _, v := range ints {
		if v.want != v.got {
			diffs = append(diffs, fmt.Sprintf("%s %+d", v.name, v.got-v.want))
		}
	}
	if want.refusal != got.refusal {
		diffs = append(diffs, fmt.Sprintf("refusal %q→%q", want.refusal, got.refusal))
	}
	if (want.oldestOwed == 0) != (got.oldestOwed == 0) || want.oldestOwed != got.oldestOwed {
		diffs = append(diffs, fmt.Sprintf("owed_oldest %v→%v", want.oldestOwed, got.oldestOwed))
	}
	return strings.Join(diffs, ", ")
}

func checkOrder(s orderSequence, from int) *orderFailure {
	return newOrderFixture().check(s, from)
}

func (f *orderFixture) check(s orderSequence, from int) (failure *orderFailure) {
	f.reusable = false
	step := -1
	observedDrained := false
	relay := f.relay(s.message)
	defer func() {
		if recovered := recover(); recovered != nil {
			failure = &orderFailure{sequence: s, step: step, cause: fmt.Sprintf("the harness panicked: %v", recovered)}
		}
		if !relay.drain() {
			if failure == nil {
				failure = &orderFailure{sequence: s, step: step, cause: "timed out waiting for the order's outstanding work to drain"}
			}
			return
		}
		if failure == nil && observedDrained {
			f.baseline, f.reusable = relay.observed, true
		}
	}()
	oracle := newOrderOracle(s.message)
	for i, e := range s.events {
		step = i
		if err := oracle.step(e); err != nil {
			return &orderFailure{sequence: s, step: i, cause: "the oracle refused it: " + err.Error()}
		}
		relay.step(e)
		if i < from {
			continue
		}
		if i == len(s.events)-1 {
			observedDrained = relay.flight.done == nil && relay.held.Load() == 0 && relay.relays.lines.pending() == 0
		}
		want, got := oracle.gauged(), relay.counts()
		if want.oldestOwed != 0 {
			want.oldestOwed = relay.age()
		}
		if want != got {
			before := newOrderOracle(s.message)
			for _, preceding := range s.events[:i] {
				_ = before.step(preceding)
			}
			return &orderFailure{sequence: s, step: i, cause: before.describe(e) + ": " + orderDifferences(want, got), want: want, got: got}
		}
	}
	return nil
}

type orderGroup struct {
	count    int
	shortest orderFailure
}

type orderRun struct {
	mu     sync.Mutex
	groups map[string]*orderGroup
	failed int
	played int
}

func (r *orderRun) record(failure *orderFailure) {
	if failure == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failed++
	group := r.groups[failure.cause]
	if group == nil {
		r.groups[failure.cause] = &orderGroup{count: 1, shortest: *failure}
		return
	}
	group.count++
	if len(failure.sequence.events) < len(group.shortest.sequence.events) ||
		len(failure.sequence.events) == len(group.shortest.sequence.events) && failure.String() < group.shortest.String() {
		group.shortest = *failure
	}
}

func (r *orderRun) check(sequences []orderSequence) {
	var previous []orderEvent
	var failure *orderFailure
	var fixture *orderFixture
	played := 0
	for _, s := range sequences {
		shared := 0
		for shared < min(len(previous), len(s.events)) && previous[shared] == s.events[shared] {
			shared++
		}
		if failure != nil && failure.step < shared {
			repeated := *failure
			repeated.sequence = s
			failure = &repeated
		} else {
			if fixture == nil {
				fixture = newOrderFixture()
			}
			failure = fixture.check(s, shared)
			if !fixture.reusable {
				fixture = nil
			}
		}
		previous = s.events
		r.record(failure)
		played++
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.played += played
}

const (
	orderRunLength = 128
	orderWorkers   = 4
)

func checkOrderScope(t *testing.T, scope orderScope, floor int) {
	t.Helper()
	playOrders(t, scope, floor, 0, 1)
}

type orderSplit struct {
	tests []func(*testing.T)
	scope orderScope
	floor int
}

func checkOrderPart(t *testing.T) {
	t.Helper()
	var split orderSplit
	place, listed := 0, 0
	for _, s := range orderSplits() {
		for i, test := range s.tests {
			if strings.HasSuffix(runtime.FuncForPC(reflect.ValueOf(test).Pointer()).Name(), "."+t.Name()) {
				split, place, listed = s, i, listed+1
			}
		}
	}
	if listed != 1 {
		t.Fatalf("orderSplits lists %s %d times, want once", t.Name(), listed)
	}
	playOrders(t, split.scope, split.floor, place, len(split.tests))
}

func playOrders(t *testing.T, scope orderScope, floor, place, parts int) {
	t.Helper()
	workers := min(runtime.GOMAXPROCS(0), orderWorkers)
	runs := make(chan []orderSequence, workers)
	run := &orderRun{groups: map[string]*orderGroup{}}
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for sequences := range runs {
				run.check(sequences)
			}
		})
	}
	seen := map[uint64]bool{}
	digest := fnv.New64a()
	block, dealt := 0, 0
	deal := func(sequences []orderSequence) {
		if block%parts == place {
			dealt += len(sequences)
			runs <- sequences
		}
		block++
	}
	layouts := scope.layouts()
	for _, copies := range layouts {
		roles := scope.roles
		if slices.ContainsFunc(copies, func(c orderCopy) bool { return c.firstHandling }) {
			roles = []bool{false}
		}
		for _, role := range roles {
			message := orderMessage{role: role, age: time.Hour, copies: copies}
			if role {
				message.receiptFails, message.receiptSteps = scope.receiptFails, scope.receiptSteps
			}
			var sequences []orderSequence
			walkOrders(scope, message, func(events []orderEvent) {
				s := orderSequence{message: message, hostless: scope.hostless, events: slices.Clone(events)}
				if key := s.key(); !seen[key] {
					seen[key] = true
					_, _ = digest.Write(binary.BigEndian.AppendUint64(nil, key))
					if sequences = append(sequences, s); len(sequences) == orderRunLength {
						deal(sequences)
						sequences = nil
					}
				}
			})
			if len(sequences) > 0 {
				deal(sequences)
			}
		}
	}
	close(runs)
	wg.Wait()
	t.Logf("%d orders of %d layouts; %d fail, in %d groups", len(seen), len(layouts), run.failed, len(run.groups))
	if len(seen) < floor {
		t.Errorf("the walk made %d orders, want at least %d", len(seen), floor)
	}
	if parts > 1 {
		t.Logf("part %d of %d plays %d orders; the list's digest is %016x", place+1, parts, run.played, digest.Sum64())
	}
	if share := floor/parts - orderRunLength; run.played != dealt || run.played < share {
		t.Errorf("part %d of %d played %d orders, want the %d dealt to it and at least %d", place+1, parts, run.played, dealt, share)
	}
	causes := make([]string, 0, len(run.groups))
	for cause := range run.groups {
		causes = append(causes, cause)
	}
	slices.SortFunc(causes, func(a, b string) int {
		if run.groups[a].count != run.groups[b].count {
			return run.groups[b].count - run.groups[a].count
		}
		return strings.Compare(a, b)
	})
	for _, cause := range causes {
		t.Errorf("%d orders fail at %s; the shortest:\n%v", run.groups[cause].count, cause, run.groups[cause].shortest)
	}
}

// Every generated order of one copy must match the oracle after each step, including counts,
// gauges, consumer answers and role receipt publishes in flight. A shortened walk fails its
// order-count floor. The multi-copy tests use cuts under -race or -short; full scopes run with
// go test -count=1 -timeout 30m -run '^TestTheRelayCountsEveryOrderOf' ./cmd/listener.
func TestTheRelayCountsEveryOrderOfOneCopyAsTheOracleDoes(t *testing.T) {
	t.Parallel()
	checkOrderScope(t, orderScope{copies: 1, plain: true, firstHandling: true, extras: 3, breaks: 2, features: orderAll,
		withholdings: orderWithheldAnswers, roles: []bool{true, false},
		forgets: []orderEventKind{orderRestart, orderRestartAtFloor, orderRestartPastFloor, orderHandOver}}, 24_900)
}

func twoCopiesUnderOneFrameScope() orderScope {
	return orderScope{copies: 2, frames: 1, wholeProbes: true, plain: true, firstHandling: true, extras: 2, breaks: 2, features: orderAll,
		withholdings: orderWithheldAnswers, roles: []bool{true}, forgets: []orderEventKind{orderRestart, orderRestartAtFloor, orderRestartPastFloor, orderHandOver}}
}

// Two copies under one frame, including its pause probe, must match the oracle after each step.
func TestTheRelayCountsEveryOrderOfTwoCopiesUnderOneFrameAsTheOracleDoes(t *testing.T) {
	t.Parallel()
	if !raceEnabled && !testing.Short() {
		checkOrderPart(t)
		return
	}
	scope := twoCopiesUnderOneFrameScope()
	scope.extras, scope.breaks, scope.forgets = 1, 1, []orderEventKind{orderRestartAtFloor, orderRestartPastFloor}
	checkOrderScope(t, scope, 34_340)
}

// Two copies under separate frames must match the oracle after each step.
func TestTheRelayCountsEveryOrderOfTwoCopiesUnderTwoFramesAsTheOracleDoes(t *testing.T) {
	t.Parallel()
	scope, floor := orderScope{copies: 2, frames: 2, plain: true, firstHandling: true, extras: 2, breaks: 2, features: orderAll,
		withholdings: orderWithheldAnswers, roles: []bool{true}}, 123_900
	if raceEnabled || testing.Short() {
		scope.firstHandling, scope.breaks, scope.features, scope.forgets, floor = false, 1, orderRemoving, []orderEventKind{orderRestartAtFloor}, 11_900
	}
	checkOrderScope(t, scope, floor)
}

// Copies settled without the client's host, including done without received, must match the oracle.
func TestTheRelayCountsEveryOrderOfTwoCopiesToAClientWithoutItsHostAsTheOracleDoes(t *testing.T) {
	t.Parallel()
	checkOrderScope(t, orderScope{copies: 2, firstHandling: true, hostless: true, extras: 2, breaks: 2,
		features: orderRemoving | orderRestartingClient | orderClosing, roles: []bool{true}}, 21_700)
}

func playThreeFramesOrders(t *testing.T, cut bool, place, parts int) {
	t.Helper()
	scope, floor := orderScope{copies: 3, frames: 3, plain: true, firstHandling: true, extras: 1, breaks: 1, features: orderRemoving,
		roles: []bool{true}}, 136_000
	if cut {
		scope.chosen, scope.firstHandling, floor = [][]orderCopy{
			{{frame: 0, notice: true}, {frame: 1, notice: true}, {frame: 2, notice: true}},
			{{frame: 0, notice: true}, {frame: 1}, {frame: 2, notice: true}},
		}, false, 18_000
	}
	playOrders(t, scope, floor, place, parts)
}

// Three copies under separate frames must match the oracle, including forgotten notice tokens.
func TestTheRelayCountsEveryOrderOfThreeCopiesUnderThreeFramesAsTheOracleDoes(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		playThreeFramesOrders(t, true, 0, 1)
		return
	}
	playThreeFramesOrders(t, raceEnabled, 0, 2)
}

func TestTheRelayCountsEveryOrderOfThreeCopiesUnderThreeFramesPartTwoAsTheOracleDoes(t *testing.T) {
	if testing.Short() {
		t.Skip("the original case checks the complete short scope")
	}
	t.Parallel()
	playThreeFramesOrders(t, raceEnabled, 1, 2)
}

// A copy the relay's run had pulled when a removal or a sweep dropped its message must match the
// oracle.
func TestTheRelayCountsEveryOrderOfPulledCopiesAsTheOracleDoes(t *testing.T) {
	t.Parallel()
	pulled := orderScope{copies: 2, chosen: [][]orderCopy{{{frame: 0}, {frame: 1}}, {{frame: 0, notice: true}, {frame: 1}}}, plain: true, pulled: true, extras: 2, breaks: 1,
		features: orderRemoving | orderSweeping | orderFailingHost, withholdings: orderEdgeNaks, forgets: []orderEventKind{orderRestart}, roles: []bool{true}}
	checkOrderScope(t, pulled, 13_200)
	if !raceEnabled && !testing.Short() {
		pulled.copies, pulled.chosen, pulled.features, pulled.withholdings = 3, [][]orderCopy{{{frame: 0}, {frame: 1}, {frame: 2}}}, orderSweeping|orderFailingHost, nil
		checkOrderScope(t, pulled, 44_000)
	}
}

func threeCopyFailureScopes() []orderScope {
	every := orderFailing | orderClosing | orderFailingHost | orderProgressing
	full := func(layout []orderCopy) orderScope {
		return orderScope{copies: 3, chosen: [][]orderCopy{layout}, plain: true, extras: 2, breaks: 1, features: every,
			withholdings: orderWithheldAnswers, roles: []bool{true}}
	}
	receiptFailing := full([]orderCopy{{frame: 0}, {frame: 1}, {frame: 2}})
	receiptFailing.receiptFails = 1
	return []orderScope{
		full([]orderCopy{{frame: 0, notice: true}, {frame: 1}, {frame: 2}}),
		full([]orderCopy{{frame: 0, firstHandling: true}, {frame: 1, firstHandling: true}, {frame: 2, firstHandling: true}}),
		full([]orderCopy{{frame: 0}, {frame: 1}, {frame: 2, notice: true}}),
		receiptFailing,
		{copies: 3, frames: 3, plain: true, firstHandling: true, extras: 1, breaks: 1, features: every,
			withholdings: orderWithheldAnswers, roles: []bool{true}},
	}
}

type orderCut struct {
	scope orderScope
	floor int
}

func threeCopyFailureCuts() []orderCut {
	edge := []orderEvent{
		{kind: orderAnswered, answer: orderAnswer{reply: bus.RelayReplyDone}, withheld: orderWithheldAnswer, reason: withheldProjectNotHeld},
		{kind: orderAnswered, answer: orderAnswer{reply: bus.RelayReplyNak}, withheld: orderWithheldAnswer, reason: withheldNotInProject},
		{kind: orderAnswered, answer: orderAnswer{reply: bus.RelayReplyNak}, withheld: orderWithheldMark},
	}
	atFloor := []orderEventKind{orderRestartAtFloor}
	cut := func(layout []orderCopy, extras, breaks int, features orderFeature, withholdings []orderEvent) orderScope {
		return orderScope{copies: 3, chosen: [][]orderCopy{layout}, plain: true, extras: extras, breaks: breaks, forgets: atFloor,
			features: features, withholdings: withholdings, roles: []bool{true}}
	}
	noticeFirst := []orderCopy{{frame: 0, notice: true}, {frame: 1}, {frame: 2}}
	handled := []orderCopy{{frame: 0, firstHandling: true}, {frame: 1, firstHandling: true}, {frame: 2, firstHandling: true}}
	noticeLast := []orderCopy{{frame: 0}, {frame: 1}, {frame: 2, notice: true}}
	whole := []orderCopy{{frame: 0}, {frame: 1}, {frame: 2}}
	receiptFailing := cut(whole, 2, 0, orderFailingHost, nil)
	receiptFailing.receiptFails = 1
	return []orderCut{
		{cut(noticeFirst, 2, 1, orderClosing, edge), 17_500},
		{cut(handled, 2, 0, orderProgressing, edge[:1]), 7_700},
		{cut(noticeLast, 1, 1, orderFailing, edge[:1]), 3_300},
		{receiptFailing, 1_200},
	}
}

func checkOrderCuts(t *testing.T, cuts []orderCut) {
	t.Helper()
	for _, cut := range cuts {
		checkOrderScope(t, cut.scope, cut.floor)
	}
}

// Three-copy orders with naks, withheld answers, failed publishes and progress must match the oracle.
func TestTheRelayCountsEveryOrderOfThreeCopiesWithNaksWithheldAnswersAndFailedPublishesAsTheOracleDoes(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		checkOrderCuts(t, threeCopyFailureCuts())
		return
	}
	if raceEnabled {
		checkOrderCuts(t, threeCopyFailureCuts()[:1])
		return
	}
	checkOrderScope(t, threeCopyFailureScopes()[0], 130_300)
}

func threeCopiesUnderTwoFramesScope() orderScope {
	return orderScope{copies: 3, frames: 2, plain: true, extras: 1, breaks: 1, features: orderRemoving, roles: []bool{true}}
}

// Three role-message copies under two frames must match the oracle after each step.
func TestTheRelayCountsEveryOrderOfThreeCopiesUnderTwoFramesAsTheOracleDoes(t *testing.T) {
	t.Parallel()
	scope, floor := threeCopiesUnderTwoFramesScope(), 190_400
	if raceEnabled || testing.Short() {
		scope.chosen, scope.features, scope.forgets, floor = [][]orderCopy{{{frame: 0}, {frame: 0, notice: true}, {frame: 1}}}, 0, []orderEventKind{orderRestartAtFloor}, 8_700
	} else {
		scope = scope.onlyLayouts(0, 6)
	}
	checkOrderScope(t, scope, floor)
}

func threeFirstHandlingCopiesUnderTwoFramesScope() orderScope {
	return orderScope{copies: 3, frames: 2, firstHandling: true, extras: 1, breaks: 1, features: orderRemoving, roles: []bool{true}}
}

// Three first-handling copies under two frames must match the oracle after each step.
func TestTheRelayCountsEveryOrderOfThreeFirstHandlingCopiesUnderTwoFramesAsTheOracleDoes(t *testing.T) {
	t.Parallel()
	scope, floor := threeFirstHandlingCopiesUnderTwoFramesScope(), 191_170
	if raceEnabled || testing.Short() {
		scope.chosen, scope.features, scope.forgets, floor = [][]orderCopy{{{frame: 0, notice: true}, {frame: 0}, {frame: 1}}}, 0, []orderEventKind{orderRestartAtFloor}, 5_400
	} else {
		scope = scope.onlyLayouts(0, 6)
	}
	checkOrderScope(t, scope, floor)
}

// Relay acknowledgements and asynchronous role receipt results must match the oracle, including
// results after acknowledgement or removal and the final delivery allowed for a retry.
func TestTheRelayCountsEveryOrderOfTheRelaysOwnAcknowledgementsAsTheOracleDoes(t *testing.T) {
	t.Parallel()
	scope := orderScope{copies: 1, plain: true, firstHandling: true, extras: 3, breaks: 1,
		features:     orderAcknowledging | orderRemoving | orderSweeping | orderFailingHost,
		withholdings: orderWithheldAnswers[:2], roles: []bool{true, false}, receiptSteps: true,
		forgets: []orderEventKind{orderRestartAtFloor, orderRestartPastFloor, orderHandOver}}
	late := scope
	late.deliveredFrom, late.roles, late.firstHandling = relayReceiptDeliveries-1, []bool{true}, false
	floor, lateFloor := 108_700, 64_700
	if raceEnabled || testing.Short() {
		scope.extras, late.extras, floor, lateFloor = 2, 1, 13_000, 635
	}
	checkOrderScope(t, scope, floor)
	checkOrderScope(t, late, lateFloor)
}

func recordsLimitScope(extras int) orderScope {
	return orderScope{copies: 2, chosen: [][]orderCopy{{{frame: 0}, {frame: 1}}}, plain: true, extras: extras, breaks: 1,
		features: orderAckingOutOfBand | orderBounding, withholdings: orderWithheldAnswers[:1], roles: []bool{true}, receiptSteps: true,
		forgets: []orderEventKind{orderRestartAtFloor}}
}

func playRecordsLimitOrders(t *testing.T, cut bool, place, parts int) {
	t.Helper()
	extras, floor := 3, 152_000
	if cut {
		extras, floor = 2, 43_000
	}
	playOrders(t, recordsLimitScope(extras), floor, place, parts)
}

// Answers to and copies of an acknowledged message that left the record at its limit must match the
// oracle.
func TestTheRelayCountsEveryOrderOfItsOwnAcknowledgementsAtTheRecordsLimitAsTheOracleDoes(t *testing.T) {
	t.Parallel()
	if raceEnabled || testing.Short() {
		evicted := recordsLimitScope(3)
		evicted.onlyEvicted = true
		checkOrderScope(t, evicted, 2_500)
	}
	if testing.Short() {
		playRecordsLimitOrders(t, true, 0, 1)
		return
	}
	playRecordsLimitOrders(t, raceEnabled, 0, 2)
}

func TestTheRelayCountsEveryOrderOfItsOwnAcknowledgementsAtTheRecordsLimitPartTwoAsTheOracleDoes(t *testing.T) {
	if testing.Short() {
		t.Skip("the original case checks the complete short scope")
	}
	t.Parallel()
	playRecordsLimitOrders(t, raceEnabled, 1, 2)
}

// Two whole copies must match the oracle through client replacement, reconnect, sweep and close.
func TestTheRelayCountsEveryOrderOfAClientThatChangesAfterTwoWholeCopiesAsTheOracleDoes(t *testing.T) {
	t.Parallel()
	layouts := [][]orderCopy{{{frame: 0}, {frame: 1}}}
	extras, floor := 2, 181_000
	if raceEnabled || testing.Short() {
		extras, floor = 1, 15_500
	}
	checkOrderScope(t, changedClient(layouts, nil, extras), floor)
	if raceEnabled || testing.Short() {
		checkOrderScope(t, replacedClient(layouts, nil), 7_100)
	}
}

// Copies that include a notice must match the oracle through client replacement and reconnect.
func TestTheRelayCountsEveryOrderOfAClientThatChangesAfterANoticeAsTheOracleDoes(t *testing.T) {
	t.Parallel()
	if !raceEnabled && !testing.Short() {
		checkOrderPart(t)
		return
	}
	checkOrderScope(t, changedClient(noticeLayouts(), nil, 1), 22_400)
}

func noticeLayouts() [][]orderCopy {
	return [][]orderCopy{
		{{frame: 0}, {frame: 1, notice: true}}, {{frame: 0, notice: true}, {frame: 1}}, {{frame: 0, notice: true}, {frame: 1, notice: true}},
	}
}

// Probe copies must match the oracle when a withheld settlement, sweep or replacement changes
// the message while the client holds an open entry or an unanswered copy.
func TestTheRelayCountsEveryOrderOfAClientThatChangesAfterAProbeAsTheOracleDoes(t *testing.T) {
	t.Parallel()
	if !raceEnabled && !testing.Short() {
		checkOrderPart(t)
		return
	}
	checkOrderScope(t, replacedClient(probeLayouts()[:1], orderWithheldAnswers[:1]), 12_650)
}

func probeLayouts() [][]orderCopy {
	return [][]orderCopy{{{frame: 0}, {frame: 0}}, {{frame: 0}, {frame: 0, notice: true}}}
}

func changedClient(layouts [][]orderCopy, withholdings []orderEvent, extras int) orderScope {
	return orderScope{copies: 2, chosen: layouts, plain: true, extras: extras, breaks: 1, features: orderClientChanges | orderClosing,
		withholdings: withholdings, roles: []bool{true}, receiptSteps: true, forgets: []orderEventKind{orderRestartAtFloor}}
}

func replacedClient(layouts [][]orderCopy, withholdings []orderEvent) orderScope {
	return orderScope{copies: 2, chosen: layouts, plain: true, extras: 2, features: orderSweeping | orderRestartingClient | orderReplacing,
		withholdings: withholdings, roles: []bool{true}, receiptSteps: true, forgets: []orderEventKind{orderRestartAtFloor}}
}
