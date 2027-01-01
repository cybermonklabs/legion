package main

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

type orderToken struct {
	frame  int
	notice bool
}

func (t orderToken) String() string {
	if t.notice {
		return fmt.Sprintf("the notice of frame %d", t.frame)
	}
	return fmt.Sprintf("frame %d", t.frame)
}

type orderCopy struct {
	frame         int
	notice        bool
	firstHandling bool
}

func (c orderCopy) token() orderToken { return orderToken{frame: c.frame, notice: c.notice} }

type orderAnswer struct {
	token orderToken
	reply string
}

type orderClientStepKind int

const (
	orderArrive orderClientStepKind = iota
	orderPlace
	orderFinish
	orderHostNak
	orderFailureReported
	orderClose
	orderClientRestart
	orderProgress
)

type orderClientStep struct {
	kind orderClientStepKind
	copy orderCopy
}

type orderEntry struct {
	replies      []orderToken
	firstPending *orderToken
	placed       bool
}

type orderClient struct {
	hostless bool
	written  bool
	held     bool
	closed   bool
	entry    *orderEntry
	answers  []orderAnswer
}

func (c *orderClient) run(steps ...orderClientStep) []orderAnswer {
	c.answers = nil
	for _, step := range steps {
		switch step.kind {
		case orderArrive:
			c.arrive(step.copy)
		case orderPlace:
			c.place()
		case orderFinish:
			c.place()
			c.settle(bus.RelayReplyDone)
		case orderHostNak:
			c.settle(bus.RelayReplyNak)
		case orderFailureReported:
			c.settle(bus.RelayReplyDone)
		case orderClose:
			c.closed = true
			c.settle(bus.RelayReplyNak)
		case orderClientRestart:
			c.written, c.held, c.closed, c.entry = false, false, false, nil
		case orderProgress:
			c.progress()
		}
	}
	return c.answers
}

func (c *orderClient) send(token orderToken, reply string) {
	c.answers = append(c.answers, orderAnswer{token: token, reply: reply})
}

func (c *orderClient) arrive(arriving orderCopy) {
	token := arriving.token()
	if c.closed {
		c.send(token, bus.RelayReplyNak)
		return
	}
	if !arriving.firstHandling {
		c.send(token, bus.RelayReplyReceived)
	}
	if entry := c.entry; entry != nil {
		if entry.firstPending != nil && arriving.firstHandling {
			if !slices.Contains(entry.replies, token) {
				entry.firstPending = &token
				entry.replies = append(entry.replies, token)
			}
			return
		}
		if arriving.firstHandling {
			c.send(token, bus.RelayReplyReceived)
		}
		entry.replies = append(entry.replies, token)
		return
	}
	holds := arriving.firstHandling && !c.held && !c.written
	if arriving.firstHandling && !holds {
		c.send(token, bus.RelayReplyReceived)
	}
	if c.hostless {
		c.send(token, bus.RelayReplyDone)
		c.held, c.written = false, true
		return
	}
	c.held = true
	c.entry = &orderEntry{replies: []orderToken{token}}
	if holds {
		c.entry.firstPending = &token
	}
}

func (c *orderClient) place() {
	entry := c.entry
	if entry == nil || entry.placed {
		return
	}
	entry.placed = true
	if entry.firstPending != nil {
		c.send(*entry.firstPending, bus.RelayReplyReceived)
		entry.firstPending = nil
	}
}

func (c *orderClient) progress() {
	entry := c.entry
	if entry == nil || entry.firstPending != nil {
		return
	}
	for _, token := range entry.replies {
		c.send(token, bus.RelayReplyProgress)
	}
}

func (c *orderClient) settle(reply string) {
	entry := c.entry
	if entry == nil {
		return
	}
	c.entry = nil
	for _, token := range entry.replies {
		c.send(token, reply)
	}
	if reply == bus.RelayReplyDone {
		c.held, c.written = false, true
	}
}

type orderEventKind int

const (
	orderFramed orderEventKind = iota
	orderTooLarge
	orderPublished
	orderPublishFailed
	orderAnswered
	orderRestart
	orderRestartAtFloor
	orderRestartPastFloor
	orderHandOver
	orderProbeSettled
	orderProbeEnded
	orderRemoved
	orderRelayEnd
	orderClientReplaced
	orderClientReconnected
	orderSwept
	orderRefused
	orderAckedOutOfBand
	orderPendingFloor
	orderReceiptResult
	orderBounded
)

type orderReceiptOutcome int

const (
	orderReceiptStored orderReceiptOutcome = iota
	orderReceiptRefused
	orderReceiptUnstored
)

func (r orderReceiptOutcome) String() string {
	switch r {
	case orderReceiptStored:
		return "stored"
	case orderReceiptRefused:
		return "refused"
	}
	return "not stored, a failure that can pass"
}

type orderRoleReceipt int

const (
	orderRoleNone orderRoleReceipt = iota
	orderRoleOwed
	orderRoleInFlight
	orderRoleSent
)

type orderWithheld int

const (
	orderWithheldAnswer orderWithheld = iota + 1
	orderWithheldMark
)

type orderEvent struct {
	kind           orderEventKind
	copy           int
	delivered      uint64
	answer         orderAnswer
	withheld       orderWithheld
	reason         string
	priorDelivered bool
	acked          bool
	result         orderReceiptOutcome
}

func (e orderEvent) String() string {
	switch e.kind {
	case orderFramed:
		return fmt.Sprintf("copy %d framed at delivery %d", e.copy, e.delivered)
	case orderTooLarge:
		return fmt.Sprintf("copy %d too large whole, its notice publishing", e.copy)
	case orderPublished:
		return fmt.Sprintf("copy %d published", e.copy)
	case orderPublishFailed:
		return fmt.Sprintf("copy %d failed to publish", e.copy)
	case orderAnswered:
		switch e.withheld {
		case orderWithheldAnswer:
			return fmt.Sprintf("%s withheld for %q to %v", e.answer.reply, e.reason, e.answer.token)
		case orderWithheldMark:
			return fmt.Sprintf("%s marked withheld to %v", e.answer.reply, e.answer.token)
		}
		return fmt.Sprintf("%s to %v", e.answer.reply, e.answer.token)
	case orderRestart:
		return fmt.Sprintf("a restart that keeps the consumer, prior delivered %t", e.priorDelivered)
	case orderRestartAtFloor:
		return fmt.Sprintf("RestartAtFloor, prior delivered %t", e.priorDelivered)
	case orderRestartPastFloor:
		return fmt.Sprintf("RestartAtFloor with an ack floor past the message, prior delivered %t", e.priorDelivered)
	case orderHandOver:
		return fmt.Sprintf("a hand-over to another run, prior delivered %t", e.priorDelivered)
	case orderProbeSettled:
		return "the probe's settlement"
	case orderProbeEnded:
		return "the probe's run ending before it settles"
	case orderRemoved:
		return "a removal"
	case orderRelayEnd:
		return "the relay's end"
	case orderClientReplaced:
		return "a new client instance registers a new epoch with a new receiver"
	case orderClientReconnected:
		return "the client registers a new epoch with the same receiver"
	case orderSwept:
		return "a presence sweep whose first sequence passed the message"
	case orderRefused:
		return fmt.Sprintf("the listener withholds a copy itself for %q, its ack %s", e.reason, map[bool]string{true: "sent", false: "failed"}[e.acked])
	case orderAckedOutOfBand:
		return "the relay's ack outside a frame's answer (a takeover or an absent CI copy)"
	case orderPendingFloor:
		return "a registration's floor past the message, crossed by a later frame"
	case orderBounded:
		return "a later message acknowledged at the record's limit"
	case orderReceiptResult:
		return "the role receipt's publish result: " + e.result.String()
	}
	return fmt.Sprintf("an event of kind %d", e.kind)
}

func orderAnswerEvents(answers []orderAnswer) []orderEvent {
	events := make([]orderEvent, len(answers))
	for i, answer := range answers {
		events[i] = orderEvent{kind: orderAnswered, answer: answer}
	}
	return events
}

type orderMessage struct {
	role           bool
	withinBoundary bool
	priorDelivered bool
	age            time.Duration
	copies         []orderCopy
	receiptFails   int
	receiptSteps   bool
}

type orderCounts struct {
	sent, redelivered          int
	received, handoverReceipts int
	done, nak                  int
	refused                    int
	refusal                    string
	streamRemoved              int
	openReceiptsTotal          int
	evicted                    int
	roleReceipts               int
	receiptsRefused            int
	receiptsNotStored          int
	receiptsInFlight           int
	acks, consumerNaks         int
	inProgress                 int
	openReceipts, awaiting     int
	oldestOwed                 time.Duration
}

type orderTokenState int

const (
	orderTokenLive orderTokenState = iota
	orderTokenForgotten
	orderTokenDropped
)

type orderTokenPublish int

const (
	orderTokenInFlight orderTokenPublish = iota
	orderTokenPublished
	orderTokenUnsent
)

type orderFrame struct {
	delivered          uint64
	framed, sent       int
	published          bool
	answered, heard    bool
	retired, forgotten bool
	probed             bool
	probeReply         string
}

type orderTokenRecord struct {
	state    orderTokenState
	publish  orderTokenPublish
	answered bool
	heard    bool
	entry    int
	naked    bool
	pending  bool
}

type orderSend struct {
	framed, resolved  bool
	attempting        bool
	again, afterNak   bool
	fresh, wasPending bool
	unproven          bool
}

type orderOracle struct {
	message        orderMessage
	counts         orderCounts
	sends          []orderSend
	frames         map[int]*orderFrame
	tokens         map[orderToken]*orderTokenRecord
	forgotten      []orderToken
	sendCount      int
	probing        bool
	probe          int
	withinBoundary bool
	priorDelivered bool
	sentBefore     bool
	nakPending     bool
	acked          bool
	receipt        bool
	open           bool
	entry, entries int
	settled        bool
	settlements    int
	completed      bool
	removed        bool
	dropped        bool
	belowFloor     bool
	role           orderRoleReceipt
	claimFrame     int
	receiptFails   int
	made           bool
	ended          bool
}

func newOrderOracle(message orderMessage) *orderOracle {
	return &orderOracle{
		message:        message,
		sends:          make([]orderSend, len(message.copies)),
		frames:         map[int]*orderFrame{},
		tokens:         map[orderToken]*orderTokenRecord{},
		withinBoundary: message.withinBoundary,
		priorDelivered: message.priorDelivered,
		receiptFails:   message.receiptFails,
	}
}

func expectedOrderCounts(message orderMessage, events []orderEvent) ([]orderCounts, error) {
	o := newOrderOracle(message)
	after := make([]orderCounts, 0, len(events))
	for i, event := range events {
		if err := o.step(event); err != nil {
			return nil, fmt.Errorf("step %d, %v: %w", i, event, err)
		}
		after = append(after, o.gauged())
	}
	return after, nil
}

func (o *orderOracle) step(e orderEvent) error {
	if o.ended && e.kind != orderReceiptResult {
		return nil
	}
	switch e.kind {
	case orderFramed:
		return o.framed(e.copy, e.delivered)
	case orderTooLarge:
		return o.tooLarge(e.copy)
	case orderPublished, orderPublishFailed:
		return o.published(e.copy, e.kind == orderPublished)
	case orderAnswered:
		return o.answered(e)
	case orderRestart, orderRestartAtFloor, orderRestartPastFloor, orderHandOver:
		switch {
		case len(o.inFlight()) > 0:
			return errors.New("the relay forgets its frames only between publishes")
		case e.kind == orderRestartPastFloor && o.counts.acks == 0:
			return errors.New("an ack floor passes only an acknowledged message")
		}
		if e.kind == orderHandOver && !o.probing {
			o.handOverNaks()
		}
		o.forgetFrames(-1)
		o.probing = false
		o.priorDelivered = o.priorDelivered || e.priorDelivered
		o.withinBoundary = o.withinBoundary || e.kind == orderRestartAtFloor || e.kind == orderRestartPastFloor
		if e.kind == orderRestartPastFloor {
			o.belowFloor = true
			o.floorRead()
		}
	case orderProbeSettled:
		return o.settleProbe(true)
	case orderProbeEnded:
		return o.settleProbe(false)
	case orderRemoved:
		o.remove()
	case orderRelayEnd:
		return o.end()
	case orderClientReplaced:
		o.clientReplaced()
	case orderClientReconnected:
	case orderSwept:
		o.sweep()
	case orderRefused:
		return o.refuseCopy(e.reason, e.acked)
	case orderAckedOutOfBand:
		o.counts.acks++
		if o.made {
			o.ack()
		}
	case orderPendingFloor:
		switch {
		case len(o.inFlight()) > 0:
			return errors.New("a frame crosses a registration's floor only between publishes of this message")
		case o.counts.acks == 0:
			return errors.New("an ack floor passes only an acknowledged message")
		}
		o.belowFloor = true
		o.floorRead()
	case orderBounded:
		if o.held() && o.acked && !o.completed {
			o.counts.evicted++
			o.drop()
		}
	case orderReceiptResult:
		if !o.message.receiptSteps || o.role != orderRoleInFlight {
			return errors.New("no role receipt is in flight")
		}
		o.receiptResult(e.result)
	default:
		return errors.New("no event of the alphabet")
	}
	return nil
}

func (o *orderOracle) held() bool {
	return !o.removed && !o.dropped && !o.ended
}

func (o *orderOracle) unsent() bool {
	return !o.sentBefore && !o.settled
}

func (o *orderOracle) floorRead() {
	if !o.held() || !o.completed && (!o.settled || o.entry != 0) {
		return
	}
	if o.completed && o.role == orderRoleOwed {
		o.claim(-1)
	}
	o.drop()
}

func (o *orderOracle) clientReplaced() {
	closed := o.entry
	o.entry = 0
	if closed == 0 {
		return
	}
	for _, record := range o.tokens {
		if record.entry == closed {
			record.answered, record.entry = false, 0
		}
	}
}

func (o *orderOracle) refuseCopy(reason string, acked bool) error {
	switch {
	case len(o.inFlight()) > 0:
		return errors.New("the relay judges a delivery only between publishes")
	case o.belowFloor:
		return errors.New("no copy comes once the ack floor passed the message")
	}
	if acked {
		o.counts.acks++
	}
	if !o.held() {
		if acked {
			o.ack()
		}
		return nil
	}
	o.made = true
	if !o.settled {
		o.refuse(reason)
	}
	if acked {
		o.ack()
	}
	return nil
}

func (o *orderOracle) send(i int) (orderCopy, *orderSend, error) {
	if i < 0 || i >= len(o.message.copies) {
		return orderCopy{}, nil, fmt.Errorf("the message has no copy %d", i)
	}
	return o.message.copies[i], &o.sends[i], nil
}

func (o *orderOracle) inFlight() []orderCopy {
	var copies []orderCopy
	for i, send := range o.sends {
		if send.framed && !send.resolved {
			copies = append(copies, o.message.copies[i])
		}
	}
	return copies
}

func (o *orderOracle) framed(i int, delivered uint64) error {
	c, send, err := o.send(i)
	switch {
	case err != nil:
		return err
	case send.framed:
		return errors.New("the copy is framed twice")
	case c.notice && c.firstHandling:
		return errors.New("a notice is never a first-handling copy")
	case len(o.inFlight()) > 0:
		return errors.New("the run frames one copy at a time")
	case o.belowFloor:
		return errors.New("no copy goes out once the ack floor passed the message")
	}
	frame := o.frames[c.frame]
	o.sendCount, o.made = o.sendCount+1, true
	switch {
	case frame == nil && delivered == 0:
		return errors.New("a new frame's copy carries the delivery count the server gave it")
	case frame == nil && o.probing:
		return errors.New("a run paused on its probe frames nothing new")
	case frame == nil:
		frame = &orderFrame{delivered: delivered, framed: o.sendCount}
		o.frames[c.frame] = frame
		send.afterNak, o.nakPending = o.nakPending, false
		if c.notice {
			o.tokens[orderToken{frame: c.frame}] = &orderTokenRecord{}
		}
	case !o.probeTarget(c.frame):
		return errors.New("a copy goes out again under a frame only as the probe of the run's oldest unanswered published frame")
	case !o.probing:
		o.forgetFrames(c.frame)
		o.probing, o.probe, frame.probed = true, c.frame, true
	}
	frame.sent = o.sendCount
	send.framed = true
	send.again = !send.afterNak && (o.sentBefore || frame.delivered > 1 || o.priorDelivered || o.dropped)
	if c.notice {
		send.attempting = true
		return nil
	}
	record := o.tokens[c.token()]
	if record == nil {
		record = &orderTokenRecord{}
		o.tokens[c.token()] = record
		send.fresh = true
	}
	if record.publish == orderTokenUnsent {
		record.publish = orderTokenInFlight
	}
	send.unproven = record.publish != orderTokenPublished
	return nil
}

func (o *orderOracle) tooLarge(i int) error {
	c, send, err := o.send(i)
	switch {
	case err != nil:
		return err
	case !send.attempting:
		return errors.New("only a notice's copy, framed and not yet too large, goes out too large")
	}
	send.attempting = false
	frame := o.frames[c.frame]
	if whole := o.tokens[orderToken{frame: c.frame}]; whole != nil && whole.publish == orderTokenInFlight {
		whole.publish = orderTokenUnsent
	}
	record := o.tokens[c.token()]
	if record == nil {
		record = &orderTokenRecord{}
		o.tokens[c.token()] = record
		send.fresh = true
		if frame.retired || frame.forgotten {
			o.forgetToken(c.token())
		}
	}
	send.unproven = record.publish != orderTokenPublished
	send.wasPending = record.pending
	record.pending = true
	return nil
}

func (o *orderOracle) probeTarget(n int) bool {
	frame := o.frames[n]
	if o.probing {
		return o.probe == n && !frame.answered
	}
	oldest := -1
	for m, other := range o.frames {
		if !other.retired && !other.forgotten && !other.answered && (oldest < 0 || other.framed < o.frames[oldest].framed) {
			oldest = m
		}
	}
	return oldest == n && frame.published
}

func (o *orderOracle) published(i int, ok bool) error {
	c, send, err := o.send(i)
	switch {
	case err != nil:
		return err
	case !send.framed || send.resolved || send.attempting:
		return errors.New("a publish result needs its copy framed, not yet published, and a notice's copy too large")
	}
	send.resolved = true
	record := o.tokens[c.token()]
	if !ok {
		if send.unproven && record.publish == orderTokenPublished {
			return nil
		}
		if send.afterNak && !o.acked {
			o.nakPending = true
		}
		if c.notice && !send.wasPending {
			record.pending = false
		}
		if record.publish == orderTokenInFlight {
			record.publish = orderTokenUnsent
			if record.state == orderTokenForgotten {
				record.state = orderTokenDropped
			}
		}
		if c.notice && send.fresh {
			delete(o.tokens, c.token())
		}
		return nil
	}
	o.frames[c.frame].published = true
	proven := send.unproven && record.publish == orderTokenPublished
	o.proved(c.token(), record)
	if !proven {
		o.sent(send)
	}
	return nil
}

func (o *orderOracle) sent(send *orderSend) {
	o.sentBefore = true
	o.counts.sent++
	if send.again {
		o.counts.redelivered++
	}
}

func (o *orderOracle) proved(token orderToken, record *orderTokenRecord) {
	if record.publish == orderTokenPublished {
		return
	}
	record.publish = orderTokenPublished
	if record.state == orderTokenForgotten {
		o.forgotten = append(o.forgotten, token)
		o.bound()
	}
}

func (o *orderOracle) counting() bool {
	return o.held() && !o.completed
}

func (o *orderOracle) owing() bool {
	switch {
	case !o.held() || o.completed:
		return false
	case o.entry != 0:
		return true
	case !o.sentBefore:
		return false
	case !o.settled:
		return true
	}
	for token, record := range o.tokens {
		if !token.notice && record.publish == orderTokenPublished && !record.answered && record.state != orderTokenDropped {
			return true
		}
	}
	return false
}

func (o *orderOracle) answered(e orderEvent) error {
	token, reply := e.answer.token, e.answer.reply
	record := o.tokens[token]
	switch {
	case record == nil:
		return fmt.Errorf("no copy went out under %v", token)
	case reply != bus.RelayReplyReceived && reply != bus.RelayReplyProgress && reply != bus.RelayReplyDone && reply != bus.RelayReplyNak:
		return fmt.Errorf("the reply %q is none of received, progress, done and nak", reply)
	}
	if record.state == orderTokenDropped {
		return nil
	}
	switch record.publish {
	case orderTokenInFlight:
		for i := range o.sends {
			if send := &o.sends[i]; send.framed && !send.resolved && o.message.copies[i].token() == token {
				o.sent(send)
			}
		}
	case orderTokenUnsent:
		last := -1
		for i := range o.sends {
			if o.sends[i].framed && o.message.copies[i].token() == token {
				last = i
			}
		}
		if last >= 0 {
			o.sent(&o.sends[last])
		}
	}
	o.proved(token, record)
	frame := o.frames[token.frame]
	live := record.state == orderTokenLive
	if live {
		frame.answered = true
	}
	settling := reply == bus.RelayReplyDone || reply == bus.RelayReplyNak
	edge := e.withheld == orderWithheldAnswer || e.withheld == orderWithheldMark && settling
	switch {
	case edge && settling && (live && frame.heard || !live && record.heard):
		if refusal, refuses := orderRefusalOf(e); refuses && o.counting() {
			o.refuse(refusal)
		}
		return nil
	case edge:
	case live:
		frame.heard = true
	default:
		record.heard = true
	}
	if reply == bus.RelayReplyProgress {
		if live && !frame.probed {
			o.counts.inProgress++
		}
		return nil
	}
	if settling {
		record.pending = false
	}
	if live && settling {
		o.retire(token, frame, edge)
	}
	if edge {
		o.edgeAnswered(e, record, live)
	} else {
		o.clientAnswered(token, record, reply, live)
	}
	o.consumerAnswer(token.frame, live, reply)
	return nil
}

func (o *orderOracle) edgeAnswered(e orderEvent, record *orderTokenRecord, live bool) {
	refusal, refuses := orderRefusalOf(e)
	switch {
	case refuses:
		if o.counting() {
			o.refuse(refusal)
			if e.answer.reply == bus.RelayReplyDone {
				o.settle()
			}
		}
	case e.answer.reply == bus.RelayReplyNak && e.withheld == orderWithheldAnswer:
		o.nak(record, live)
	case e.answer.reply == bus.RelayReplyDone && e.answer.token.notice:
		if o.counting() {
			o.refuse(refusalTooLarge)
			o.settle()
		}
	}
}

func (o *orderOracle) clientAnswered(token orderToken, record *orderTokenRecord, reply string, live bool) {
	switch reply {
	case bus.RelayReplyReceived:
		record.answered = true
		o.join(record)
		if !token.notice && o.counting() {
			o.receive()
		}
	case bus.RelayReplyDone:
		if !record.answered {
			record.answered = true
			o.join(record)
		}
		if o.entry == 0 || record.entry != o.entry {
			return
		}
		o.entry = 0
		if !o.counting() {
			return
		}
		if token.notice {
			o.refuse(refusalTooLarge)
		} else {
			o.receive()
			o.counts.done++
			o.completed = true
			if o.message.role {
				o.role = orderRoleOwed
			}
		}
		o.settle()
		if o.acked && o.role == orderRoleOwed {
			o.claim(-1)
		}
	case bus.RelayReplyNak:
		o.nak(record, live)
		if o.entry != 0 && record.entry == o.entry {
			o.entry = 0
		}
	}
}

func (o *orderOracle) join(record *orderTokenRecord) {
	if o.entry == 0 {
		o.entries++
		o.entry = o.entries
		if o.settled && o.counting() && !o.acked {
			o.settled = false
		}
	}
	record.entry = o.entry
}

func (o *orderOracle) nak(record *orderTokenRecord, live bool) {
	if live || !record.naked {
		o.counts.nak++
		if !o.acked {
			o.nakPending = true
		}
	}
	if !live {
		record.naked = true
	}
}

func orderRefusalOf(e orderEvent) (string, bool) {
	switch {
	case e.answer.token.notice && e.answer.reply != bus.RelayReplyReceived:
	case e.withheld == orderWithheldAnswer && slices.Contains(deliveryRefusalReasons, e.reason):
		return e.reason, true
	case e.withheld == orderWithheldAnswer, e.withheld == orderWithheldMark && e.answer.reply == bus.RelayReplyDone:
		return metrics.Other, true
	}
	return "", false
}

func (o *orderOracle) consumerAnswer(n int, live bool, reply string) {
	switch frame := o.frames[n]; {
	case !live || reply == bus.RelayReplyReceived:
	case frame.probed:
		frame.probeReply = reply
	case reply == bus.RelayReplyNak:
		o.counts.consumerNaks++
	default:
		o.inFrameAnswer(n)
	}
}

func (o *orderOracle) inFrameAnswer(frame int) {
	if o.held() && o.completed && o.role == orderRoleOwed {
		o.claim(frame)
		return
	}
	o.counts.acks++
	o.ack()
}

func (o *orderOracle) ack() {
	o.nakPending = false
	if !o.held() {
		first := !o.acked
		o.acked = true
		if first && o.completed && o.role == orderRoleOwed {
			o.claim(-1)
		}
		return
	}
	o.acked = true
	if !o.settled {
		o.settled = true
		o.settlements++
	}
	if o.completed && o.role == orderRoleOwed {
		o.claim(-1)
	}
	if o.finished() {
		o.drop()
	}
}

func (o *orderOracle) finished() bool {
	return o.completed && o.acked && (o.role == orderRoleNone || o.role == orderRoleSent)
}

func (o *orderOracle) claim(frame int) {
	o.role, o.claimFrame = orderRoleInFlight, frame
	if o.message.receiptSteps {
		return
	}
	result := orderReceiptStored
	if o.receiptFails > 0 {
		o.receiptFails--
		result = orderReceiptUnstored
	}
	o.receiptResult(result)
}

func (o *orderOracle) receiptResult(result orderReceiptOutcome) {
	inFrame := o.claimFrame >= 0
	retry := result == orderReceiptUnstored && inFrame && o.frames[o.claimFrame].delivered < relayReceiptDeliveries
	counted := func() {
		switch result {
		case orderReceiptStored:
			o.counts.roleReceipts++
		case orderReceiptRefused:
			o.counts.receiptsRefused++
		default:
			o.counts.receiptsNotStored++
		}
	}
	switch {
	case !inFrame || o.acked:
		o.role = orderRoleSent
		counted()
		if o.held() && o.finished() {
			o.drop()
		}
	case retry && !o.removed && !o.dropped:
		o.role = orderRoleOwed
		o.counts.consumerNaks++
	default:
		o.role = orderRoleSent
		counted()
		o.counts.acks++
		o.ack()
	}
}

func (o *orderOracle) settleProbe(settles bool) error {
	switch {
	case !o.probing:
		return errors.New("no probe is running")
	case len(o.inFlight()) > 0:
		return errors.New("the probe settles only between publishes")
	}
	frame := o.frames[o.probe]
	settles = settles && frame.probeReply == bus.RelayReplyDone
	if settles && o.held() && o.completed && o.role == orderRoleOwed && (o.message.receiptSteps || o.receiptFails > 0) {
		return errors.New("the harness settles a probe that claims the role receipt in one step, its publish and a failure's retry delay included, so it walks no event during that publish, though a forgotten done or a presence sweep can land there, since onReply and presenceSweep take no delivery lock")
	}
	o.probing = false
	o.forgetFrames(-1)
	if settles {
		o.inFrameAnswer(o.probe)
	}
	return nil
}

func (o *orderOracle) handOverNaks() {
	for _, frame := range o.frames {
		if !frame.retired && !frame.forgotten {
			o.counts.consumerNaks++
		}
	}
}

func (o *orderOracle) retire(token orderToken, frame *orderFrame, edge bool) {
	frame.retired = true
	if edge {
		o.forgetToken(token)
	} else {
		o.tokens[token].state = orderTokenDropped
	}
	o.forgetToken(orderToken{frame: token.frame, notice: !token.notice})
	o.bound()
}

func (o *orderOracle) forgetFrames(keep int) {
	var frames []int
	for n, frame := range o.frames {
		if n != keep && !frame.retired && !frame.forgotten {
			frames = append(frames, n)
		}
	}
	slices.SortFunc(frames, func(a, b int) int { return o.frames[a].sent - o.frames[b].sent })
	for _, n := range frames {
		o.frames[n].forgotten = true
		o.forgetToken(orderToken{frame: n})
		o.forgetToken(orderToken{frame: n, notice: true})
	}
	o.bound()
}

func (o *orderOracle) forgetToken(token orderToken) {
	record := o.tokens[token]
	switch {
	case record == nil || record.state != orderTokenLive:
	case o.dropped || record.publish == orderTokenUnsent:
		record.state = orderTokenDropped
	default:
		record.state, record.heard = orderTokenForgotten, o.frames[token.frame].heard
		if record.publish == orderTokenPublished {
			o.forgotten = append(o.forgotten, token)
		}
	}
}

func (o *orderOracle) bound() {
	for len(o.forgotten) > relayForgottenTokensKept {
		o.tokens[o.forgotten[0]].state = orderTokenDropped
		o.forgotten = o.forgotten[1:]
	}
}

func (o *orderOracle) drop() {
	o.dropped = true
	for _, record := range o.tokens {
		if record.state == orderTokenForgotten {
			record.state = orderTokenDropped
		}
	}
	o.forgotten = nil
}

func (o *orderOracle) receive() {
	if o.receipt {
		return
	}
	o.receipt, o.open = true, true
	if o.withinBoundary {
		o.counts.handoverReceipts++
	} else {
		o.counts.received++
	}
}

func (o *orderOracle) refuse(reason string) {
	if o.counts.refused == 0 {
		o.counts.refused, o.counts.refusal = 1, reason
	}
}

func (o *orderOracle) settle() {
	o.settled = true
	o.settlements++
	if o.completed {
		o.open = false
	}
	if o.finished() {
		o.drop()
	}
}

func (o *orderOracle) remove() {
	switch {
	case !o.held():
	case o.unsent():
		o.removed = true
		o.drop()
	case o.owing() && !o.acked:
		o.counts.streamRemoved++
		o.removed = true
		o.drop()
	}
}

func (o *orderOracle) sweep() {
	owing := o.owing()
	switch {
	case !o.held():
	case o.unsent():
		o.removed = true
		o.drop()
	case owing && !o.acked:
		o.counts.streamRemoved++
		o.removed = true
		o.drop()
	case owing:
	default:
		if o.completed && o.role == orderRoleOwed {
			o.claim(-1)
		}
		o.drop()
	}
}

func (o *orderOracle) noticePending() bool {
	for _, record := range o.tokens {
		if record.pending {
			return true
		}
	}
	return false
}

func (o *orderOracle) end() error {
	if len(o.inFlight()) > 0 {
		return errors.New("the relay ends only between publishes")
	}
	if o.settlements == 0 && o.held() && o.noticePending() {
		o.refuse(refusalTooLarge)
	}
	if o.open {
		o.counts.openReceiptsTotal++
	}
	o.open, o.ended = false, true
	return nil
}

func (o *orderOracle) gauged() orderCounts {
	counts := o.counts
	owed := o.owing()
	if o.open {
		counts.openReceipts = 1
	}
	if owed && !o.receipt {
		counts.awaiting = 1
	}
	if owed {
		counts.oldestOwed = o.message.age
	}
	if o.role == orderRoleInFlight {
		counts.receiptsInFlight = 1
	}
	return counts
}

// Hand-worked orders must independently agree with the client model and oracle on which copy
// settles the entry, including a new delivery after a notice's done and unknown reply tokens, and
// that a socket's withheld answer to a copy the host has answered counts at most its refusal.
func TestTheOrderModelGivesTheRulingsCountsOnHandWorkedOrders(t *testing.T) {
	t.Parallel()
	const age = time.Hour
	arrive := func(c orderCopy) orderClientStep { return orderClientStep{kind: orderArrive, copy: c} }
	finish := orderClientStep{kind: orderFinish}
	framed := func(i int, delivered uint64) orderEvent {
		return orderEvent{kind: orderFramed, copy: i, delivered: delivered}
	}
	published := func(i int) orderEvent { return orderEvent{kind: orderPublished, copy: i} }
	tooLarge := func(i int) orderEvent { return orderEvent{kind: orderTooLarge, copy: i} }
	receivedThen := func(withheld orderEvent) []orderEvent {
		return []orderEvent{framed(0, 1), published(0), replyTo(0, false, bus.RelayReplyReceived), withheld}
	}
	for _, row := range []struct {
		name   string
		copies []orderCopy
		events func(copies []orderCopy, client *orderClient) []orderEvent
		want   orderCounts
	}{
		{
			name:   "the whole copy first",
			copies: []orderCopy{{frame: 0}, {frame: 0, notice: true}},
			events: func(copies []orderCopy, client *orderClient) []orderEvent {
				return slices.Concat(
					[]orderEvent{framed(0, 1), published(0), framed(1, 0), tooLarge(1), published(1)},
					orderAnswerEvents(client.run(arrive(copies[0]), arrive(copies[1]), finish)),
					[]orderEvent{{kind: orderProbeSettled}},
				)
			},
			want: orderCounts{sent: 2, redelivered: 1, received: 1, done: 1, roleReceipts: 1, acks: 1},
		},
		{
			name:   "the notice first",
			copies: []orderCopy{{frame: 0, notice: true}, {frame: 1}},
			events: func(copies []orderCopy, client *orderClient) []orderEvent {
				return slices.Concat(
					[]orderEvent{framed(0, 1), tooLarge(0), published(0), framed(1, 2), published(1)},
					orderAnswerEvents(client.run(arrive(copies[0]), arrive(copies[1]), finish)),
				)
			},
			want: orderCounts{sent: 2, redelivered: 1, received: 1, refused: 1, refusal: refusalTooLarge, acks: 2, openReceipts: 1},
		},
		{
			name:   "a whole copy framed after the notice's done",
			copies: []orderCopy{{frame: 0, notice: true}, {frame: 1}},
			events: func(copies []orderCopy, client *orderClient) []orderEvent {
				return slices.Concat(
					[]orderEvent{framed(0, 1), tooLarge(0), published(0)},
					orderAnswerEvents(client.run(arrive(copies[0]), finish)),
					[]orderEvent{{kind: orderRestartAtFloor, priorDelivered: true}, framed(1, 1), published(1)},
					orderAnswerEvents(client.run(arrive(copies[1]), finish)),
				)
			},
			want: orderCounts{sent: 2, redelivered: 1, handoverReceipts: 1, done: 1, refused: 1, refusal: refusalTooLarge, roleReceipts: 1, acks: 2},
		},
		{
			name:   "received, a withheld done, then the host's nak",
			copies: []orderCopy{{frame: 0}, {frame: 1}},
			events: func([]orderCopy, *orderClient) []orderEvent {
				return append(receivedThen(withheldTo(0, bus.RelayReplyDone, withheldProjectNotHeld)), replyTo(0, false, bus.RelayReplyNak), framed(1, 2), published(1))
			},
			want: orderCounts{sent: 2, received: 1, refused: 1, refusal: withheldProjectNotHeld, nak: 1, consumerNaks: 1, openReceipts: 1, oldestOwed: age},
		},
		{
			name:   "received, a withheld done, then no word of the host",
			copies: []orderCopy{{frame: 0}, {frame: 1}},
			events: func([]orderCopy, *orderClient) []orderEvent {
				return append(receivedThen(withheldTo(0, bus.RelayReplyDone, withheldProjectNotHeld)), framed(1, 2), published(1))
			},
			want: orderCounts{sent: 2, redelivered: 1, received: 1, refused: 1, refusal: withheldProjectNotHeld, openReceipts: 1, oldestOwed: age},
		},
		{
			name:   "received, a withheld done, then the host's done",
			copies: []orderCopy{{frame: 0}},
			events: func([]orderCopy, *orderClient) []orderEvent {
				return append(receivedThen(withheldTo(0, bus.RelayReplyDone, withheldProjectNotHeld)), replyTo(0, false, bus.RelayReplyDone))
			},
			want: orderCounts{sent: 1, received: 1, refused: 1, refusal: withheldProjectNotHeld, done: 1, roleReceipts: 1, acks: 1},
		},
		{
			name:   "received, a withheld nak, then the host's done",
			copies: []orderCopy{{frame: 0}},
			events: func([]orderCopy, *orderClient) []orderEvent {
				return append(receivedThen(withheldTo(0, bus.RelayReplyNak, withheldNotInProject)), replyTo(0, false, bus.RelayReplyDone))
			},
			want: orderCounts{sent: 1, received: 1, refused: 1, refusal: withheldNotInProject, done: 1, roleReceipts: 1, acks: 1},
		},
		{
			name:   "received, a nak that carries the bare mark, then the host's done",
			copies: []orderCopy{{frame: 0}},
			events: func([]orderCopy, *orderClient) []orderEvent {
				return append(receivedThen(markedTo(0, bus.RelayReplyNak)), replyTo(0, false, bus.RelayReplyDone))
			},
			want: orderCounts{sent: 1, received: 1, done: 1, roleReceipts: 1, acks: 1},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			events := row.events(row.copies, &orderClient{})
			after, err := expectedOrderCounts(orderMessage{role: true, age: age, copies: row.copies}, events)
			if err != nil {
				t.Fatalf("the oracle refused the order %q: %v", events, err)
			}
			if got := after[len(after)-1]; got != row.want {
				t.Fatalf("after %q the oracle expects %+v, want %+v", events, got, row.want)
			}
		})
	}
	stray := []orderEvent{{kind: orderAnswered, answer: orderAnswer{token: orderToken{frame: 0, notice: true}, reply: bus.RelayReplyDone}}}
	if _, err := expectedOrderCounts(orderMessage{copies: []orderCopy{{frame: 0}}}, stray); err == nil {
		t.Fatalf("the oracle took %q, a done to a token no copy went out under", stray)
	}
}
