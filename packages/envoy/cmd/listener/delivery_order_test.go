package main

import (
	"context"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	orderSessionID = "ses_order"
	orderStream    = "stream-order"
	orderSeq       = uint64(10)
	orderInbox     = "_INBOX.order"
	orderRole      = "order-role"
	orderBreaksMax = 1
)

var orderSeries = []string{
	deliveryOutcomesMetric, deliveryRefusalsMetric, deliveryExpiriesMetric, handoverReceiptsMetric,
	openReceiptsTotalMetric, openReceiptsMetric, awaitingReceiptMetric, owedOldestMetric,
}

var orderReasons = append(slices.Clone(deliveryRefusalReasons), metrics.Other)

var orderCounted = func() map[string]int {
	series := []string{
		outcomeSeries(outcomeSent), outcomeSeries(outcomeRedelivered), outcomeSeries(outcomeReceived), handoverReceiptsMetric,
		outcomeSeries(outcomeDone), outcomeSeries(outcomeNak), outcomeSeries(outcomeRefused), expirySeries(expiryStreamRemoved),
		openReceiptsTotalMetric, openReceiptsMetric, awaitingReceiptMetric, owedOldestMetric + `{recipient_state="unresponsive"}`,
	}
	for _, reason := range orderReasons {
		series = append(series, refusalSeries(reason))
	}
	at := make(map[string]int, len(series))
	for i, name := range series {
		at[name] = i
	}
	return at
}()

type orderNoticeSend struct{ fresh, wasPending bool }

type orderRelay struct {
	relays   *sessionRelays
	met      *metrics.Registry
	run      *relayRun
	runs     int
	created  time.Time
	message  orderMessage
	item     contracts.Envelope
	frames   map[int]*relayFrame
	tokens   map[orderToken]string
	opened   []bool
	notices  []orderNoticeSend
	receipts atomic.Int32
}

func newOrderRelay(message orderMessage) *orderRelay {
	met := metrics.New()
	outcomes := newDeliveryOutcomes(met)
	r := &orderRelay{
		met:     met,
		created: presenceStart.Add(-time.Hour),
		message: message,
		frames:  map[int]*relayFrame{},
		tokens:  map[orderToken]string{},
		opened:  make([]bool, len(message.copies)),
		notices: make([]orderNoticeSend, len(message.copies)),
	}
	r.item = listenerTestEnvelope(contracts.RoleTopicPrefix+orderRole, "publish.k")
	r.item.SourceSession = receiptDaemon
	r.relays = &sessionRelays{
		delivery:     &sessionDelivery{outcomes: outcomes},
		clock:        clocktest.New(presenceStart),
		logger:       logging.NewWithWriter("test", io.Discard),
		inbox:        orderInbox,
		replyPrefix:  orderInbox + ".",
		nakDelay:     relayNakDelay,
		frames:       map[string]*relayFrame{},
		noticeFrames: map[string]string{},
		cfg: listenerDeliveryHandlerConfig{publishDeadLetter: func(context.Context, string, contracts.Envelope, string) error {
			r.receipts.Add(1)
			return nil
		}},
	}
	outcomes.follow(r.relays)
	r.run = &relayRun{sessionID: orderSessionID, id: "run-0"}
	r.relays.relayFor(orderSessionID, nil, r.run, relayStartRegistration)
	start := bus.SessionConsumerStart{StreamID: orderStream, CreatedAt: r.created, LastSeq: orderSeq - 1}
	if message.withinBoundary {
		start.LastSeq = orderSeq
	}
	if message.priorDelivered {
		start.PriorDelivered = orderSeq
	}
	r.relays.relayStarted(r.run, start)
	return r
}

func (r *orderRelay) stored(delivered uint64) bus.SessionMessage {
	return bus.SessionMessage{Subject: contracts.LegacyAgentSubject(orderSessionID), StreamSeq: orderSeq, Delivered: delivered, StoredAt: presenceStart.Add(-r.message.age)}
}

func (r *orderRelay) start(recreated, priorDelivered bool) bus.SessionConsumerStart {
	start := bus.SessionConsumerStart{StreamID: orderStream, CreatedAt: r.created, Created: recreated, LastSeq: orderSeq + 5}
	if priorDelivered {
		start.PriorDelivered = orderSeq
	}
	return start
}

func (r *orderRelay) step(e orderEvent) {
	m := r.relays
	switch e.kind {
	case orderFramed:
		r.framed(e.copy, e.delivered)
	case orderPublished, orderPublishFailed:
		r.published(e.copy, e.kind == orderPublished)
	case orderAnswered:
		r.answer(e)
	case orderRestart:
		m.forget(r.run, relayForgetPullEnd)
		m.relayStarted(r.run, r.start(false, e.priorDelivered))
	case orderRestartAtFloor:
		m.forget(r.run, relayForgetOther)
		r.created = r.created.Add(time.Minute)
		m.relayStarted(r.run, r.start(true, e.priorDelivered))
	case orderHandOver:
		previous := r.run
		_, _ = m.release(previous)
		r.runs++
		r.run = &relayRun{sessionID: orderSessionID, id: "run-" + strconv.Itoa(r.runs)}
		m.relayFor(orderSessionID, previous, r.run, relayStartRegistration)
		m.relayStarted(r.run, r.start(false, e.priorDelivered))
	case orderRemoved:
		m.presenceRemoved(orderStream, orderSeq)
	case orderRelayEnd:
		m.framesMu.Lock()
		r.run.returned = true
		m.framesMu.Unlock()
		m.endRelayOf(r.run, relayCancelNotOurs)
	}
	m.lines.Wait()
}

func (r *orderRelay) framed(i int, delivered uint64) {
	m, c := r.relays, r.message.copies[i]
	msg := r.stored(delivered)
	frame := r.frames[c.frame]
	if frame == nil {
		reply := bus.SessionReplySubject(m.inbox, r.run.sessionID)
		token := m.replyToken(r.run, reply)
		frame = &relayFrame{run: r.run, acker: &countingAcker{}, sentAt: m.clk().Now(), delivered: delivered, reply: reply, subject: msg.Subject,
			streamID: orderStream, streamSeq: orderSeq, storedAt: msg.StoredAt}
		if r.message.role {
			frame.receipt, frame.item = bus.KeptReceipt{ID: "envoy.receipt." + orderRole + ".m", Key: "k", Role: orderRole}, r.item
		}
		m.framesMu.Lock()
		r.run.sentSeq++
		frame.sentSeq = r.run.sentSeq
		if r.run.outstanding == nil {
			r.run.outstanding = map[string]*relayFrame{}
		}
		r.run.outstanding[token] = frame
		r.run.unanswered = append(r.run.unanswered, frame)
		m.frames[token] = frame
		frame.relay = r.run.relay
		m.frameRecordedLocked(frame, msg)
		m.framesMu.Unlock()
		r.frames[c.frame], r.tokens[orderToken{frame: c.frame}], r.opened[i] = frame, token, true
	} else {
		m.framesMu.Lock()
		frame.sentAt, frame.again = m.clk().Now(), true
		m.framesMu.Unlock()
	}
	if c.notice {
		_, fresh, wasPending := m.noticeReply(frame.run, frame.reply, frame.streamID, msg)
		r.notices[i] = orderNoticeSend{fresh: fresh, wasPending: wasPending}
		m.framesMu.Lock()
		r.tokens[c.token()] = frame.noticeToken()
		m.framesMu.Unlock()
	}
}

func (r *orderRelay) published(i int, ok bool) {
	m, c := r.relays, r.message.copies[i]
	frame := r.frames[c.frame]
	if ok {
		m.framePublished(frame)
		return
	}
	if c.notice {
		m.noticeUnsent(frame.run, frame.reply, frame.streamID, r.stored(frame.delivered), r.notices[i].fresh, r.notices[i].wasPending)
	}
	if r.opened[i] {
		m.framePublishFailed(frame)
	}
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
	var values [32]float64
	for line := range strings.SplitSeq(string(r.met.Text(orderSeries...)), "\n") {
		at := strings.LastIndexByte(line, ' ')
		if at < 0 || line[0] == '#' {
			continue
		}
		if i, counted := orderCounted[line[:at]]; counted {
			values[i], _ = strconv.ParseFloat(line[at+1:], 64)
		}
	}
	counts := orderCounts{
		sent: int(values[0]), redelivered: int(values[1]), received: int(values[2]), handoverReceipts: int(values[3]),
		done: int(values[4]), nak: int(values[5]), refused: int(values[6]), streamRemoved: int(values[7]),
		openReceiptsTotal: int(values[8]), openReceipts: int(values[9]), awaiting: int(values[10]),
		oldestOwed:   time.Duration(values[11] * float64(time.Second)),
		roleReceipts: int(r.receipts.Load()),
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
			return "a " + kind(c.notice) + " framed again under its frame"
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
	switch o.frames[e.answer.token.frame].state {
	case orderFrameLive:
		state = "its live token"
	case orderFrameForgotten:
		state = "its forgotten token"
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

type orderFeature uint8

const (
	orderFailing orderFeature = 1 << iota
	orderBreaking
	orderRemoving
	orderWithholding
	orderClosing
	orderNaking
	orderAll = orderFailing | orderBreaking | orderRemoving | orderWithholding | orderClosing | orderNaking
)

type orderScope struct {
	copies, frames      int
	plain               bool
	firstHandling       bool
	extras              int
	features            orderFeature
	breakBeforeNewFrame bool
	roles               []bool
}

var orderScopes = []orderScope{
	{copies: 1, plain: true, firstHandling: true, extras: 3, features: orderAll, roles: []bool{true, false}},
	{copies: 2, plain: true, extras: 1, features: orderAll, roles: []bool{true}},
	{copies: 2, plain: true, extras: 2, features: orderBreaking | orderWithholding, roles: []bool{true}},
	{copies: 2, firstHandling: true, features: orderNaking, roles: []bool{true}},
	{copies: 3, plain: true, roles: []bool{true}},
	{copies: 3, frames: 2, plain: true, extras: 1, features: orderBreaking, breakBeforeNewFrame: true, roles: []bool{true}},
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
	failing    bool
	extras     int
	breaks     int
	removed    bool
	withheld   bool
	framedAny  bool
	sinceFloor uint64
	mustAct    bool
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
	if next := w.clone(); move(next) {
		next.explore(visit)
	}
}

func (w *orderWalk) spare(feature orderFeature) bool {
	return w.extras < w.scope.extras && w.scope.features&feature != 0
}

var orderWithheldAnswers = []orderEvent{
	{kind: orderAnswered, answer: orderAnswer{reply: bus.RelayReplyDone}, withheld: orderWithheldAnswer, reason: withheldProjectNotHeld},
	{kind: orderAnswered, answer: orderAnswer{reply: bus.RelayReplyDone}, withheld: orderWithheldMark},
	{kind: orderAnswered, answer: orderAnswer{reply: bus.RelayReplyNak}, withheld: orderWithheldAnswer, reason: withheldNotInProject},
	{kind: orderAnswered, answer: orderAnswer{reply: bus.RelayReplyReceived}, withheld: orderWithheldAnswer, reason: withheldNotInProject},
}

func (w *orderWalk) explore(visit func([]orderEvent)) {
	w.act(visit)
	if w.mustAct {
		return
	}
	framed := w.next == len(w.message.copies)
	if framed && !w.removed && w.spare(orderRemoving) {
		w.branch(visit, func(n *orderWalk) bool {
			n.removed, n.extras = true, n.extras+1
			return n.relay(orderEvent{kind: orderRemoved})
		})
	}
	if w.flight >= 0 {
		w.branch(visit, func(n *orderWalk) bool {
			kind := orderPublished
			if n.failing {
				kind = orderPublishFailed
			}
			i := n.flight
			n.flight = -1
			return n.relay(orderEvent{kind: kind, copy: i})
		})
		return
	}
	if !framed {
		w.branch(visit, func(n *orderWalk) bool { return n.frameNext(false) })
		if w.spare(orderFailing) {
			w.branch(visit, func(n *orderWalk) bool { return n.frameNext(true) })
		}
	}
	beforeNewFrame := !framed && w.next > 0 && w.message.copies[w.next].frame != w.message.copies[w.next-1].frame
	if w.breaks < orderBreaksMax && w.spare(orderBreaking) && (beforeNewFrame || !w.scope.breakBeforeNewFrame) {
		for _, kind := range []orderEventKind{orderRestart, orderRestartAtFloor, orderHandOver} {
			w.branch(visit, func(n *orderWalk) bool {
				n.breaks, n.extras = n.breaks+1, n.extras+1
				if kind == orderRestartAtFloor {
					n.sinceFloor = 0
				}
				return n.relay(orderEvent{kind: kind, priorDelivered: n.framedAny})
			})
		}
	}
	if framed {
		if end := w.clone(); end.relay(orderEvent{kind: orderRelayEnd}) {
			visit(end.events)
		}
	}
}

func (w *orderWalk) frameNext(fails bool) bool {
	i := w.next
	c := w.message.copies[i]
	var delivered uint64
	if i == 0 || w.message.copies[i-1].frame != c.frame {
		w.sinceFloor++
		delivered = w.sinceFloor
	}
	if !w.relay(orderEvent{kind: orderFramed, copy: i, delivered: delivered}) {
		return false
	}
	w.framedAny = true
	w.next, w.flight, w.failing = i+1, i, fails
	if fails {
		w.extras++
	} else {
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

func (w *orderWalk) act(visit func([]orderEvent)) {
	step := func(s orderClientStep) func(*orderWalk) bool {
		return func(n *orderWalk) bool { return n.answered(orderAnswerEvents(n.client.run(s))) }
	}
	publishing := w.flight >= 0
	if len(w.toClient) > 0 && (!publishing || w.toClient[0] == w.flight) {
		w.branch(visit, func(n *orderWalk) bool {
			arriving := n.message.copies[n.toClient[0]]
			n.toClient = n.toClient[1:]
			return n.answered(orderAnswerEvents(n.client.run(orderClientStep{kind: orderArrive, copy: arriving})))
		})
		if !w.withheld && w.spare(orderWithholding) {
			for _, answer := range orderWithheldAnswers {
				w.branch(visit, func(n *orderWalk) bool {
					answer.answer.token = n.message.copies[n.toClient[0]].token()
					n.toClient, n.withheld, n.extras = n.toClient[1:], true, n.extras+1
					return n.answered([]orderEvent{answer})
				})
			}
		}
	}
	entry := w.client.entry
	if entry != nil && (!publishing || slices.Contains(entry.replies, w.message.copies[w.flight].token())) {
		w.branch(visit, step(orderClientStep{kind: orderFinish}))
		if w.scope.features&orderNaking != 0 {
			w.branch(visit, step(orderClientStep{kind: orderHostNak}))
		}
		if entry.firstPending != nil {
			w.branch(visit, step(orderClientStep{kind: orderPlace}))
			w.branch(visit, step(orderClientStep{kind: orderFailureReported}))
		}
	}
	if !publishing && !w.client.closed && w.spare(orderClosing) && (entry != nil || len(w.toClient) > 0 || w.next < len(w.message.copies)) {
		w.branch(visit, func(n *orderWalk) bool {
			n.extras++
			return step(orderClientStep{kind: orderClose})(n)
		})
	}
}

func (s orderScope) layouts() [][]orderCopy {
	var layouts [][]orderCopy
	var grow func(layout []orderCopy, frame int)
	grow = func(layout []orderCopy, frame int) {
		if len(layout) == s.copies {
			if s.frames != 0 && frame != s.frames {
				return
			}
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
			return
		}
		for _, notices := range [][]bool{{false}, {true}, {false, true}, {true, false}} {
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

func walkOrders(scope orderScope, message orderMessage, visit func([]orderEvent)) error {
	oracle, err := newOrderOracle(message)
	if err != nil {
		return err
	}
	(&orderWalk{scope: scope, message: message, oracle: oracle, client: &orderClient{}, flight: -1}).explore(visit)
	return nil
}

type orderSequence struct {
	message orderMessage
	events  []orderEvent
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
	fmt.Fprintf(&b, "a %s message with copies %v fails at step %d (%s): the oracle expects %+v, the relay counts %+v\n",
		kind, orderLayoutText(f.sequence.message.copies), f.step, f.cause, f.want, f.got)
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
		{"role_receipts", want.roleReceipts, got.roleReceipts}, {"open_receipts", want.openReceipts, got.openReceipts},
		{"awaiting_receipt", want.awaiting, got.awaiting},
	}
	for _, v := range ints {
		if v.want != v.got {
			diffs = append(diffs, fmt.Sprintf("%s %+d", v.name, v.got-v.want))
		}
	}
	if want.refusal != got.refusal {
		diffs = append(diffs, fmt.Sprintf("refusal %q→%q", want.refusal, got.refusal))
	}
	if want.oldestOwed != got.oldestOwed {
		diffs = append(diffs, fmt.Sprintf("owed_oldest %v→%v", want.oldestOwed, got.oldestOwed))
	}
	return strings.Join(diffs, ", ")
}

func checkOrder(s orderSequence) (failure *orderFailure) {
	step := -1
	defer func() {
		if recovered := recover(); recovered != nil {
			failure = &orderFailure{sequence: s, step: step, cause: fmt.Sprintf("the harness panicked: %v", recovered)}
		}
	}()
	oracle, err := newOrderOracle(s.message)
	if err != nil {
		return &orderFailure{sequence: s, cause: err.Error()}
	}
	relay := newOrderRelay(s.message)
	for i, e := range s.events {
		step = i
		what := oracle.describe(e)
		if err := oracle.step(e); err != nil {
			return &orderFailure{sequence: s, step: i, cause: "the oracle refused it: " + err.Error()}
		}
		relay.step(e)
		if want, got := oracle.gauged(), relay.counts(); want != got {
			return &orderFailure{sequence: s, step: i, cause: what + ": " + orderDifferences(want, got), want: want, got: got}
		}
	}
	return nil
}

type orderGroup struct {
	count    int
	shortest orderFailure
}

// Every order, within orderScopes, of the events of one stored message at one relay: the relay
// frames up to three copies (a whole copy, a notice, or both under one frame), each publish
// succeeding or failing; the client model takes the copies in the order they were sent and
// answers them, a copy's own answers reaching the relay before its publish returns or after; the
// edge's socket can answer a copy withheld; a restart, a RestartAtFloor or a hand-over forgets the
// run's frames; the presence observer can find the message removed; and the order ends at the
// relay's end. The relay's own record functions count each order in process, with no NATS, and
// after every step each count and gauge matches the oracle. The scopes keep the run under the case
// cap: one copy with up to three of a failed publish, a forget, a removal, a withheld answer and the
// client's close, of a role message and a direct one; two copies with one of them, or with a forget
// and a withheld answer; two first-handling copies with none; three copies the host finishes; and
// three copies over two frames with a forget before the second. A failure names the step, the
// series, the oracle's value and the relay's, and the shortest order of each cause.
func TestTheRelayCountsEveryOrderOfOneMessagesAnswersAsTheOracleDoes(t *testing.T) {
	t.Parallel()
	sequences := make(chan orderSequence, 1024)
	var (
		mu     sync.Mutex
		groups = map[string]*orderGroup{}
		failed int
		wg     sync.WaitGroup
	)
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for sequence := range sequences {
				failure := checkOrder(sequence)
				if failure == nil {
					continue
				}
				mu.Lock()
				failed++
				group := groups[failure.cause]
				if group == nil {
					group = &orderGroup{shortest: *failure}
					groups[failure.cause] = group
				}
				group.count++
				if len(failure.sequence.events) < len(group.shortest.sequence.events) ||
					len(failure.sequence.events) == len(group.shortest.sequence.events) && failure.String() < group.shortest.String() {
					group.shortest = *failure
				}
				mu.Unlock()
			}
		})
	}
	total, layouts := 0, 0
	for _, scope := range orderScopes {
		for _, copies := range scope.layouts() {
			layouts++
			for _, role := range scope.roles {
				message := orderMessage{role: role, age: time.Hour, copies: copies}
				if err := walkOrders(scope, message, func(events []orderEvent) {
					total++
					sequences <- orderSequence{message: message, events: slices.Clone(events)}
				}); err != nil {
					t.Errorf("walk the orders of %s: %v", orderLayoutText(copies), err)
				}
			}
		}
	}
	close(sequences)
	wg.Wait()
	t.Logf("%d orders of %d layouts; %d fail, in %d groups", total, layouts, failed, len(groups))
	causes := make([]string, 0, len(groups))
	for cause := range groups {
		causes = append(causes, cause)
	}
	slices.SortFunc(causes, func(a, b string) int {
		if groups[a].count != groups[b].count {
			return groups[b].count - groups[a].count
		}
		return strings.Compare(a, b)
	})
	for _, cause := range causes {
		t.Errorf("%d orders fail at %s; the shortest:\n%v", groups[cause].count, cause, groups[cause].shortest)
	}
}
