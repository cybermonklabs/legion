package main

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
)

const orderCopiesMax = 3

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
	orderPublished
	orderPublishFailed
	orderAnswered
	orderRestart
	orderRestartAtFloor
	orderHandOver
	orderRemoved
	orderRelayEnd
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
}

func (e orderEvent) String() string {
	switch e.kind {
	case orderFramed:
		return fmt.Sprintf("copy %d framed at delivery %d", e.copy, e.delivered)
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
	case orderHandOver:
		return fmt.Sprintf("a hand-over to another run, prior delivered %t", e.priorDelivered)
	case orderRemoved:
		return "a removal"
	case orderRelayEnd:
		return "the relay's end"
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
}

type orderCounts struct {
	sent, redelivered          int
	received, handoverReceipts int
	done, nak                  int
	refused                    int
	refusal                    string
	streamRemoved              int
	openReceiptsTotal          int
	roleReceipts               int
	openReceipts, awaiting     int
	oldestOwed                 time.Duration
}

type orderFrameState int

const (
	orderFrameLive orderFrameState = iota
	orderFrameForgotten
	orderFrameDropped
)

type orderFrame struct {
	state     orderFrameState
	delivered uint64
	published bool
	answered  bool
}

type orderTokenRecord struct {
	answered   bool
	firstAfter int
	naked      bool
	pending    bool
	published  bool
}

type orderSend struct {
	framed, resolved  bool
	again, afterNak   bool
	fresh, wasPending bool
}

type orderOracle struct {
	message        orderMessage
	counts         orderCounts
	sends          []orderSend
	frames         map[int]*orderFrame
	tokens         map[orderToken]*orderTokenRecord
	withinBoundary bool
	priorDelivered bool
	sentBefore     bool
	nakPending     bool
	receipt        bool
	open           bool
	awaiting       bool
	owed           bool
	settlements    int
	completed      bool
	removed        bool
	dropped        bool
	roleOwed       bool
	ended          bool
}

func newOrderOracle(message orderMessage) (*orderOracle, error) {
	if len(message.copies) > orderCopiesMax {
		return nil, fmt.Errorf("an order holds at most %d copies of its message, not %d", orderCopiesMax, len(message.copies))
	}
	return &orderOracle{
		message:        message,
		sends:          make([]orderSend, len(message.copies)),
		frames:         map[int]*orderFrame{},
		tokens:         map[orderToken]*orderTokenRecord{},
		withinBoundary: message.withinBoundary,
		priorDelivered: message.priorDelivered,
	}, nil
}

func expectedOrderCounts(message orderMessage, events []orderEvent) ([]orderCounts, error) {
	o, err := newOrderOracle(message)
	if err != nil {
		return nil, err
	}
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
	if o.ended {
		return nil
	}
	switch e.kind {
	case orderFramed:
		return o.framed(e.copy, e.delivered)
	case orderPublished, orderPublishFailed:
		return o.published(e.copy, e.kind == orderPublished)
	case orderAnswered:
		return o.answered(e)
	case orderRestart, orderRestartAtFloor, orderHandOver:
		if err := o.forget(); err != nil {
			return err
		}
		o.priorDelivered = o.priorDelivered || e.priorDelivered
		o.withinBoundary = o.withinBoundary || e.kind == orderRestartAtFloor
	case orderRemoved:
		o.remove()
	case orderRelayEnd:
		return o.end()
	default:
		return errors.New("no event of the alphabet")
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
	}
	frame := o.frames[c.frame]
	underFrame := func(other orderCopy) bool { return other.frame == c.frame }
	switch {
	case frame == nil && delivered == 0:
		return errors.New("a new frame's copy carries the delivery count the server gave it")
	case frame == nil:
		frame = &orderFrame{delivered: delivered}
		o.frames[c.frame] = frame
		send.afterNak, o.nakPending = o.nakPending, false
	case frame.state != orderFrameLive || !frame.published || frame.answered || slices.ContainsFunc(o.inFlight(), underFrame):
		return errors.New("a copy goes out again under a frame only while the frame is live, published, unanswered and not being published")
	}
	send.framed = true
	send.again = !send.afterNak && (o.sentBefore || frame.delivered > 1 || o.priorDelivered)
	record := o.tokens[c.token()]
	if record == nil {
		record = &orderTokenRecord{}
		o.tokens[c.token()] = record
		send.fresh = true
	}
	if c.notice {
		send.wasPending = record.pending
		record.pending = true
	}
	return nil
}

func (o *orderOracle) published(i int, ok bool) error {
	c, send, err := o.send(i)
	switch {
	case err != nil:
		return err
	case !send.framed || send.resolved:
		return errors.New("a publish result needs its copy framed and not yet published")
	}
	send.resolved = true
	record := o.tokens[c.token()]
	if !ok {
		if send.afterNak {
			o.nakPending = true
		}
		if c.notice && !send.wasPending {
			record.pending = false
		}
		if c.notice && send.fresh {
			delete(o.tokens, c.token())
		}
		return nil
	}
	o.frames[c.frame].published = true
	record.published = true
	o.sentBefore = true
	o.counts.sent++
	if send.again {
		o.counts.redelivered++
	}
	if o.opensFor(record) && (o.settlements == 0 || !c.notice) {
		o.owed = true
		o.awaiting = o.awaiting || !o.receipt
	}
	return nil
}

func (o *orderOracle) opensFor(record *orderTokenRecord) bool {
	return !o.removed && !o.completed && (!record.answered || record.firstAfter == o.settlements)
}

func (o *orderOracle) answered(e orderEvent) error {
	token, reply := e.answer.token, e.answer.reply
	record := o.tokens[token]
	switch {
	case record == nil:
		return fmt.Errorf("no copy went out under %v", token)
	case reply != bus.RelayReplyReceived && reply != bus.RelayReplyDone && reply != bus.RelayReplyNak:
		return fmt.Errorf("the reply %q is none of received, done and nak", reply)
	}
	settling := reply != bus.RelayReplyReceived
	if settling {
		record.pending = false
	}
	if !record.answered {
		record.answered, record.firstAfter = true, o.settlements
	}
	frame := o.frames[token.frame]
	if frame.state == orderFrameDropped {
		return nil
	}
	live := frame.state == orderFrameLive
	frame.answered = true
	if live && settling {
		frame.state = orderFrameDropped
	}
	if reason, refuses := orderRefusalOf(e); refuses {
		if o.opensFor(record) {
			o.refuse(reason)
			if reply == bus.RelayReplyDone {
				o.settle()
			}
		}
		if live && reply == bus.RelayReplyDone {
			o.acknowledged()
		}
		return nil
	}
	switch reply {
	case bus.RelayReplyNak:
		if live || !record.naked {
			o.counts.nak++
			o.nakPending = o.nakPending || o.opensFor(record)
		}
		record.naked = record.naked || !live
	case bus.RelayReplyReceived:
		if !token.notice && o.opensFor(record) {
			o.receive()
		}
	case bus.RelayReplyDone:
		switch {
		case !o.opensFor(record):
		case token.notice:
			o.refuse(refusalTooLarge)
			o.open = false
			o.settle()
		default:
			o.receive()
			o.counts.done++
			o.completed, o.open, o.roleOwed = true, false, o.message.role
			o.settle()
		}
		if live {
			o.acknowledged()
		}
	}
	return nil
}

func orderRefusalOf(e orderEvent) (string, bool) {
	switch {
	case e.answer.token.notice:
	case e.withheld == orderWithheldAnswer && slices.Contains(deliveryRefusalReasons, e.reason):
		return e.reason, true
	case e.withheld == orderWithheldAnswer, e.withheld == orderWithheldMark && e.answer.reply == bus.RelayReplyDone:
		return metrics.Other, true
	}
	return "", false
}

func (o *orderOracle) receive() {
	if o.receipt {
		return
	}
	o.receipt, o.open, o.awaiting = true, true, false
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
	o.settlements++
	unseen := !o.completed && o.wholeUnanswered()
	o.owed, o.awaiting = o.owed && unseen, o.awaiting && unseen
	if o.completed && !o.roleOwed {
		o.drop()
	}
}

func (o *orderOracle) wholeUnanswered() bool {
	for token, record := range o.tokens {
		if !token.notice && record.published && !record.answered {
			return true
		}
	}
	return false
}

func (o *orderOracle) acknowledged() {
	if !o.roleOwed {
		return
	}
	o.roleOwed = false
	o.counts.roleReceipts++
	o.drop()
}

func (o *orderOracle) drop() {
	o.dropped = true
	for _, frame := range o.frames {
		if frame.state == orderFrameForgotten {
			frame.state = orderFrameDropped
		}
	}
}

func (o *orderOracle) forget() error {
	if len(o.inFlight()) > 0 {
		return errors.New("the relay forgets its frames only between publishes")
	}
	for _, frame := range o.frames {
		switch {
		case frame.state != orderFrameLive:
		case frame.published && !o.dropped:
			frame.state = orderFrameForgotten
		default:
			frame.state = orderFrameDropped
		}
	}
	return nil
}

func (o *orderOracle) remove() {
	if !o.owed {
		return
	}
	o.counts.streamRemoved++
	o.removed, o.owed, o.awaiting = true, false, false
	o.drop()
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
	if o.settlements == 0 && !o.removed && o.noticePending() {
		o.refuse(refusalTooLarge)
	}
	if o.open {
		o.counts.openReceiptsTotal++
	}
	o.open, o.awaiting, o.owed, o.roleOwed, o.ended = false, false, false, false, true
	return nil
}

func (o *orderOracle) gauged() orderCounts {
	counts := o.counts
	if o.open {
		counts.openReceipts = 1
	}
	if o.awaiting {
		counts.awaiting = 1
	}
	if o.owed {
		counts.oldestOwed = o.message.age
	}
	return counts
}

// The client model and the oracle of the exhaustive order test, on three orders worked by hand
// from the rulings the oracle must agree with. A role message's whole copy reaches the client
// before the notice sent again under its frame: the whole copy's done decides, with one receipt,
// one completion, the role receipt and no refusal. Its notice reaches the client before a whole
// copy: the notice's done decides, with one too_large refusal, the whole copy's receipt closed with
// no completion, and no role receipt. A whole copy framed after a RestartAtFloor, once the notice's
// done settled the message, is a new delivery: its receipt counts after a hand-over, its done the
// completion and the role receipt, and the refusal stays one. The oracle refuses an answer to a
// token no copy went out under.
func TestTheOrderModelGivesTheRulingsCountsOnHandWorkedOrders(t *testing.T) {
	t.Parallel()
	const age = time.Hour
	arrive := func(c orderCopy) orderClientStep { return orderClientStep{kind: orderArrive, copy: c} }
	finish := orderClientStep{kind: orderFinish}
	framed := func(i int, delivered uint64) orderEvent {
		return orderEvent{kind: orderFramed, copy: i, delivered: delivered}
	}
	published := func(i int) orderEvent { return orderEvent{kind: orderPublished, copy: i} }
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
					[]orderEvent{framed(0, 1), published(0), framed(1, 0), published(1)},
					orderAnswerEvents(client.run(arrive(copies[0]), arrive(copies[1]), finish)),
				)
			},
			want: orderCounts{sent: 2, redelivered: 1, received: 1, done: 1, roleReceipts: 1},
		},
		{
			name:   "the notice first",
			copies: []orderCopy{{frame: 0, notice: true}, {frame: 1}},
			events: func(copies []orderCopy, client *orderClient) []orderEvent {
				return slices.Concat(
					[]orderEvent{framed(0, 1), published(0), framed(1, 2), published(1)},
					orderAnswerEvents(client.run(arrive(copies[0]), arrive(copies[1]), finish)),
				)
			},
			want: orderCounts{sent: 2, redelivered: 1, received: 1, refused: 1, refusal: refusalTooLarge},
		},
		{
			name:   "a whole copy framed after the notice's done",
			copies: []orderCopy{{frame: 0, notice: true}, {frame: 1}},
			events: func(copies []orderCopy, client *orderClient) []orderEvent {
				return slices.Concat(
					[]orderEvent{framed(0, 1), published(0)},
					orderAnswerEvents(client.run(arrive(copies[0]), finish)),
					[]orderEvent{{kind: orderRestartAtFloor, priorDelivered: true}, framed(1, 1), published(1)},
					orderAnswerEvents(client.run(arrive(copies[1]), finish)),
				)
			},
			want: orderCounts{sent: 2, redelivered: 1, handoverReceipts: 1, done: 1, refused: 1, refusal: refusalTooLarge, roleReceipts: 1},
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
