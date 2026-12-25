package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// cellState is one state of a message in the transition table (INFRA-8516's transition-table-md,
// section 2): its phase or its absence (G), whether a client entry is open, its receipt mark and
// its role receipt. seen means its whole token was answered under an entry that has closed, so it
// holds no unseen token.
type cellState struct {
	phase    relayPhase
	gone     bool
	inDone   bool
	open     bool
	receipt  relayReceiptMark
	role     relayRoleState
	direct   bool
	seen     bool
	afterNak bool
}

const (
	cellU = relayPhaseUnsent
	cellS = relayPhaseSent
	cellD = relayPhaseSettled
	cellA = relayPhaseAcknowledged
	cellC = relayPhaseCompleted
	cellF = relayPhaseFinished
)

// cellStates are the table's eleven states, with the receipt and role receipt variants its cells
// tell apart. A name's suffix names the variant: +r an open receipt, -r none counted, /none a
// direct message (no role receipt), /flight and /sent the role receipt's state, /seen no unseen
// token, /done for G the done ranges holding the sequence.
var cellStates = []struct {
	name, base string
	state      cellState
	optional   bool
}{
	{"U", "U", cellState{phase: cellU}, false},
	{"S·c", "S·c", cellState{phase: cellS}, false},
	{"S·c+r", "S·c", cellState{phase: cellS, receipt: relayReceiptOpen}, false},
	{"S·o", "S·o", cellState{phase: cellS, open: true, receipt: relayReceiptOpen}, false},
	{"S·o-r", "S·o", cellState{phase: cellS, open: true}, false},
	{"D·c", "D·c", cellState{phase: cellD, receipt: relayReceiptClosed}, false},
	{"D·c-r", "D·c", cellState{phase: cellD}, false},
	{"D·c/seen", "D·c", cellState{phase: cellD, receipt: relayReceiptClosed, seen: true}, true},
	{"D·o", "D·o", cellState{phase: cellD, open: true, receipt: relayReceiptClosed}, false},
	{"D·o+r", "D·o", cellState{phase: cellD, open: true, receipt: relayReceiptOpen}, false},
	{"A·c", "A·c", cellState{phase: cellA, receipt: relayReceiptClosed}, false},
	{"A·c-r", "A·c", cellState{phase: cellA}, false},
	{"A·c/seen", "A·c", cellState{phase: cellA, receipt: relayReceiptClosed, seen: true}, true},
	{"S·c/seen", "S·c", cellState{phase: cellS, receipt: relayReceiptOpen, seen: true}, true},
	{"C·c/seen", "C·c", cellState{phase: cellC, receipt: relayReceiptClosed, role: relayRoleOwed, seen: true}, true},
	{"F/seen", "F", cellState{phase: cellF, receipt: relayReceiptClosed, role: relayRoleInFlight, seen: true}, true},
	{"A·o", "A·o", cellState{phase: cellA, open: true, receipt: relayReceiptClosed}, false},
	{"C·c", "C·c", cellState{phase: cellC, receipt: relayReceiptClosed, role: relayRoleOwed}, false},
	{"C·c/none", "C·c", cellState{phase: cellC, receipt: relayReceiptClosed, direct: true}, false},
	{"C·c/flight", "C·c", cellState{phase: cellC, receipt: relayReceiptClosed, role: relayRoleInFlight}, false},
	{"C·c/sent", "C·c", cellState{phase: cellC, receipt: relayReceiptClosed, role: relayRoleSent}, false},
	{"C·o", "C·o", cellState{phase: cellC, open: true, receipt: relayReceiptClosed, role: relayRoleOwed}, false},
	{"F", "F", cellState{phase: cellF, receipt: relayReceiptClosed, role: relayRoleInFlight}, false},
	{"F·o", "F·o", cellState{phase: cellF, open: true, receipt: relayReceiptClosed, role: relayRoleInFlight}, false},
	{"G/done", "G", cellState{gone: true, inDone: true}, false},
	{"G", "G", cellState{gone: true}, false},
}

// cellReadings is section 2.8's table: whether a message in each state is owed ("unseen": while an
// unseen token is held) and whether a floor at or below its ack floor drops it.
var cellReadings = map[string]struct {
	owed  string
	drops bool
}{
	"U": {"no", false}, "S·c": {"yes", false}, "S·o": {"yes", false},
	"D·c": {"unseen", true}, "D·o": {"yes", false}, "A·c": {"unseen", true}, "A·o": {"yes", false},
	"C·c": {"no", true}, "C·o": {"no", true}, "F": {"no", true}, "F·o": {"no", true},
}

// cannotOccur says why the table's section 2.7 rules a state out, or "" for a state that can occur.
// Acknowledged but not settled, and completed but not settled, have no phase to build.
func (s cellState) cannotOccur() string {
	switch {
	case s.gone:
		return ""
	case s.phase == cellU && (s.open || s.receipt != relayReceiptNone):
		return "U with an open entry or a counted receipt"
	case s.role != relayRoleNone && !s.phase.completed():
		return "a role receipt before the completion"
	case s.phase == cellF && s.role != relayRoleInFlight:
		return "F at rest with its role receipt not in flight"
	case s.receipt == relayReceiptOpen && (s.phase == cellA || s.phase.completed()):
		return "an open receipt in A, C or F"
	case s.afterNak && s.phase.acknowledged():
		return "the after-nak mark in A or F"
	}
	return ""
}

type cellRig struct {
	r        *orderRelay
	m        *sessionRelays
	state    cellState
	record   *relayRecord
	identity *relayIdentity
	receipt  *relayRoleReceipt
	live     *relayFrame
	fresh    *relayFrame
}

var cellKey = relayIdentityKey{streamID: orderStream, seq: orderSeq}

func cellRoleReceipt(storedAt time.Time) *relayRoleReceipt {
	var item contracts.Envelope
	if err := json.Unmarshal(orderData(), &item); err != nil {
		panic(err)
	}
	return &relayRoleReceipt{owed: bus.KeptReceipt{ID: "envoy.receipt." + orderRole + ".m", Key: "k", Role: orderRole},
		item: roleReceiptItem(item), storedAt: storedAt, delivered: 1}
}

// newCellRig builds a relay whose record holds one message in state s, beside the tokens the
// events answer through: W, an unanswered whole token, and N, an unanswered notice token, both
// published (pending in U) and kept forgotten, and, while an entry is open, E, the token that
// opened it. A G message has no identity: W and N are its live frame's pending tokens, a folded
// frame's when the done ranges hold the sequence and otherwise a frame of an identity the record
// dropped.
func newCellRig(t *testing.T, s cellState) *cellRig {
	t.Helper()
	if why := s.cannotOccur(); why != "" {
		t.Fatalf("the builder makes no state that cannot occur: %s", why)
	}
	r := newOrderRelay(orderMessage{role: true, age: time.Hour, receiptSteps: true, copies: []orderCopy{{frame: 0}}})
	t.Cleanup(func() { close(r.abandoned) })
	c := &cellRig{r: r, m: r.relays, state: s, record: r.run.relay, receipt: cellRoleReceipt(r.stored)}
	m, record := c.m, c.record
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if s.gone {
		c.live = &relayFrame{run: r.run, acker: orderAcker{relay: r}, delivered: 2, streamID: orderStream, streamSeq: orderSeq,
			relay: record, receipt: c.receipt, noticeReply: "N",
			whole: &relayToken{name: "W", again: s.inDone}, notice: &relayToken{name: "N", notice: true, again: s.inDone}}
		if s.inDone {
			record.done = map[string]*seqRanges{orderStream: {{first: orderSeq, last: orderSeq}}}
			c.live.folded = true
		} else {
			c.live.identity = &relayIdentity{key: cellKey, storedAt: r.stored, phase: cellS, sends: 1}
		}
		m.frames["W"], m.noticeFrames["N"] = c.live, "W"
		return c
	}
	identity := &relayIdentity{key: cellKey, storedAt: r.stored, phase: s.phase, receipt: s.receipt, role: s.role, nakPending: s.afterNak,
		refused: s.phase == cellD || s.phase == cellA}
	if s.phase != cellU {
		identity.sends = 1
	}
	if !s.direct {
		identity.roleReceipt = c.receipt
	}
	if !s.phase.settled() {
		identity.notices = []string{"N"}
	} else {
		record.done = map[string]*seqRanges{orderStream: {{first: orderSeq, last: orderSeq}}}
	}
	if s.receipt == relayReceiptOpen {
		record.open++
		m.openReceipts++
	}
	published := relayTokenPublished
	if s.phase == cellU {
		published = 0
	}
	tokens := []*relayToken{{name: "W", state: published}, {name: "N", notice: true, state: published}}
	if s.seen {
		identity.entries = 1
		tokens[0].state, tokens[0].entry = published|relayTokenAnswered, 1
	}
	if s.open {
		identity.entries, identity.entry = 1, 1
		tokens = append(tokens, &relayToken{name: "E", notice: s.receipt == relayReceiptNone, state: published | relayTokenAnswered, entry: 1})
	}
	if m.forgotten == nil {
		m.forgotten = map[string]*relayToken{}
	}
	for _, token := range tokens {
		token.sessionID, token.relay, token.identity = orderSessionID, record, identity
		m.forgotten[token.name] = token
		identity.forgotten = append(identity.forgotten, token)
	}
	record.identities = map[relayIdentityKey]*relayIdentity{cellKey: identity}
	c.identity = identity
	return c
}

func (c *cellRig) reply(token, reply string, header natsgo.Header) {
	c.m.onReply(&natsgo.Msg{Subject: c.m.replyPrefix + orderSessionID + "." + token, Data: []byte(reply), Header: header})
}

func withheldHeader(reason string) natsgo.Header {
	header := natsgo.Header{}
	header.Set(relayHeaderAnswer, relayAnswerWithheld)
	header.Set(relayHeaderAnswerReason, reason)
	return header
}

func markedHeader() natsgo.Header {
	header := natsgo.Header{}
	header.Set(relayHeaderWithheld, "true")
	return header
}

// framed records a new frame of the message (E1) whose copy is its first delivery.
func (c *cellRig) framed() *relayFrame {
	m := c.m
	frame := &relayFrame{run: c.r.run, acker: orderAcker{relay: c.r}, delivered: 1, streamID: orderStream, streamSeq: orderSeq,
		relay: c.record, receipt: c.receipt, reply: orderInbox + "." + orderSessionID + ".F2", whole: &relayToken{name: "F2"}}
	m.framesMu.Lock()
	m.frames["F2"] = frame
	m.frameRecordedLocked(frame, bus.SessionMessage{StreamSeq: orderSeq, Delivered: 1, StoredAt: c.r.stored})
	m.framesMu.Unlock()
	c.fresh = frame
	return frame
}

// inFrame answers a live frame after a done (E8): the frame's role receipt check, then the receipt's
// publish, whose result answers the frame, or the frame's ack.
func (c *cellRig) inFrame() {
	m := c.m
	frame := &relayFrame{run: c.r.run, acker: orderAcker{relay: c.r}, delivered: 1, streamID: orderStream, streamSeq: orderSeq,
		relay: c.record, identity: c.identity, receipt: c.receipt, whole: &relayToken{name: "L", state: relayTokenPublished | relayTokenAnswered}}
	if c.live != nil {
		frame.identity, frame.folded = c.live.identity, c.live.folded
	}
	m.framesMu.Lock()
	owed := m.receiptInFrameLocked(frame, false, false)
	m.framesMu.Unlock()
	if owed == nil {
		m.ackFrame(frame)
		return
	}
	m.lines.Add()
	go func() {
		defer m.lines.Done()
		m.settleOwedReceipt(context.Background(), orderSessionID, frame.relay, frame.identity, owed, frame)
	}()
}

type cellEvent struct {
	name  string
	apply func(c *cellRig)
	// answersW: the event gives W its first answer; provesW: it publishes W if pending; unseen: it
	// leaves a new published whole token no answer has seen; only: the event covers only the
	// states its rows name.
	answersW, provesW, unseen, only bool
	rows                            []cellRow
}

type cellRow struct {
	from string
	want cellWant
}

// cellWant is a cell: the next state ("" the same), the counts it adds, the receipt mark and the
// role receipt after it ("" the same), whether the event started a role receipt's publish, for E12
// whether the forgotten token is kept (1) or dropped (-1), for E2e whether the notice's pending
// mark is set (1) or not (-1), and whether W joined the open entry.
type cellWant struct {
	next, receipt, role string
	counts              orderCounts
	claims, joins       bool
	kept, pending       int8
}

const cellReason = withheldProjectNotHeld

// cellReceivedRows are E3's cells for a whole copy, which E7e (the bare-marked received) shares.
var cellReceivedRows = []cellRow{
	{"U", cellWant{next: "S·o", receipt: "open", counts: orderCounts{sent: 1, received: 1}}},
	{"S·c", cellWant{next: "S·o", receipt: "open", counts: orderCounts{received: 1}}},
	{"S·c+r", cellWant{next: "S·o"}},
	{"S·o D·o D·o+r A·o C·o F·o", cellWant{}},
	{"S·o-r", cellWant{receipt: "open", counts: orderCounts{received: 1}}},
	{"D·c", cellWant{next: "S·o"}},
	{"D·c-r", cellWant{next: "S·o", receipt: "open", counts: orderCounts{received: 1}}},
	{"A·c", cellWant{next: "A·o"}},
	{"A·c-r", cellWant{next: "A·o", receipt: "closed", counts: orderCounts{received: 1}}},
	{"C·c C·c/none C·c/flight C·c/sent", cellWant{next: "C·o"}},
	{"F", cellWant{next: "F·o"}},
	{"G/done", cellWant{counts: orderCounts{sent: 1, redelivered: 1}}},
	{"G", cellWant{counts: orderCounts{sent: 1}}},
}

// cellNothing is E17's one row: no state moves and nothing counts.
var cellNothing = []cellRow{{"*", cellWant{}}}

// cellEvents holds the cells of the table's section 5, written from its rows, event by event. A
// row's states share its cell; "*" covers each state no other row of the event names.
var cellEvents = []cellEvent{
	{name: "E1 copy framed", apply: func(c *cellRig) { c.framed() }, rows: []cellRow{
		{"G/done", cellWant{}},
		{"G", cellWant{next: "U"}},
		{"*", cellWant{}},
	}},
	{name: "E2a publish result, success", unseen: true, apply: func(c *cellRig) { c.m.framePublished(c.framed(), true) }, rows: []cellRow{
		{"U", cellWant{next: "S·c", counts: orderCounts{sent: 1}}},
		{"G", cellWant{next: "S·c", counts: orderCounts{sent: 1}}},
		{"*", cellWant{counts: orderCounts{sent: 1, redelivered: 1}}},
	}},
	{name: "E2b publish result, success after an answer", unseen: true, apply: func(c *cellRig) {
		frame := c.framed()
		c.reply("F2", bus.RelayReplyProgress, nil)
		c.m.framePublished(frame, true)
	}, rows: []cellRow{
		{"U", cellWant{next: "S·c", counts: orderCounts{sent: 1, inProgress: 1}}},
		{"G", cellWant{next: "S·c", counts: orderCounts{sent: 1, inProgress: 1}}},
		{"*", cellWant{counts: orderCounts{sent: 1, redelivered: 1, inProgress: 1}}},
	}},
	{name: "E2c publish result, failure", apply: func(c *cellRig) { c.m.framePublishFailed(c.framed()) }, rows: []cellRow{
		{"G", cellWant{next: "U"}},
		{"*", cellWant{}},
	}},
	{name: "E2d publish result, failure after an answer", unseen: true, apply: func(c *cellRig) {
		frame := c.framed()
		c.reply("F2", bus.RelayReplyProgress, nil)
		c.m.framePublishFailed(frame)
	}, rows: []cellRow{
		{"U", cellWant{next: "S·c", counts: orderCounts{sent: 1, inProgress: 1}}},
		{"G", cellWant{next: "S·c", counts: orderCounts{sent: 1, inProgress: 1}}},
		{"*", cellWant{counts: orderCounts{sent: 1, redelivered: 1, inProgress: 1}}},
	}},
	{name: "E2e publish result, the whole copy too large", apply: func(c *cellRig) {
		c.m.noticeReply(c.r.run, c.framed(), bus.SessionMessage{StreamSeq: orderSeq, Delivered: 1, StoredAt: c.r.stored})
	}, rows: []cellRow{
		{"U S·c S·c+r S·o S·o-r", cellWant{pending: 1}},
		{"G", cellWant{next: "U", pending: 1}},
		{"G/done", cellWant{}},
		{"*", cellWant{pending: -1}},
	}},
	{name: "E3 received, a whole copy", answersW: true, provesW: true, apply: func(c *cellRig) { c.reply("W", bus.RelayReplyReceived, nil) }, rows: cellReceivedRows},
	{name: "E3 received, a notice", apply: func(c *cellRig) { c.reply("N", bus.RelayReplyReceived, nil) }, rows: []cellRow{
		{"U", cellWant{next: "S·o", counts: orderCounts{sent: 1}}},
		{"S·c S·c+r D·c D·c-r", cellWant{next: "S·o"}},
		{"A·c A·c-r", cellWant{next: "A·o"}},
		{"C·c C·c/none C·c/flight C·c/sent", cellWant{next: "C·o"}},
		{"F", cellWant{next: "F·o"}},
		{"G/done", cellWant{counts: orderCounts{sent: 1, redelivered: 1}}},
		{"G", cellWant{counts: orderCounts{sent: 1}}},
		{"*", cellWant{}},
	}},
	{name: "E3 received through an answered token whose entry closed", only: true, apply: func(c *cellRig) { c.reply("W", bus.RelayReplyReceived, nil) }, rows: []cellRow{
		{"S·c/seen D·c/seen", cellWant{next: "S·o", joins: true}},
		{"A·c/seen", cellWant{next: "A·o", joins: true}},
		{"C·c/seen", cellWant{next: "C·o", joins: true}},
		{"F/seen", cellWant{next: "F·o", joins: true}},
	}},
	{name: "E3 received through an answered token of the open entry", only: true, apply: func(c *cellRig) { c.reply("E", bus.RelayReplyReceived, nil) }, rows: []cellRow{
		{"S·o S·o-r D·o D·o+r A·o C·o F·o", cellWant{}},
	}},
	{name: "E4 progress", provesW: true, apply: func(c *cellRig) { c.reply("W", bus.RelayReplyProgress, nil) }, rows: []cellRow{
		{"U", cellWant{next: "S·c", counts: orderCounts{sent: 1}}},
		{"G/done", cellWant{counts: orderCounts{sent: 1, redelivered: 1, inProgress: 1}}},
		{"G", cellWant{counts: orderCounts{sent: 1, inProgress: 1}}},
		{"*", cellWant{}},
	}},
	{name: "E5w done, a whole copy", answersW: true, provesW: true, apply: func(c *cellRig) { c.reply("W", bus.RelayReplyDone, nil) }, rows: []cellRow{
		{"U", cellWant{next: "C·c", receipt: "closed", role: "owed", counts: orderCounts{sent: 1, received: 1, done: 1}}},
		{"S·c S·o-r D·c-r", cellWant{next: "C·c", receipt: "closed", role: "owed", counts: orderCounts{received: 1, done: 1}}},
		{"S·c+r S·o D·c D·o D·o+r", cellWant{next: "C·c", receipt: "closed", role: "owed", counts: orderCounts{done: 1}}},
		{"A·c A·o", cellWant{next: "F", role: "in flight", claims: true, counts: orderCounts{done: 1}}},
		{"A·c-r", cellWant{next: "F", receipt: "closed", role: "in flight", claims: true, counts: orderCounts{received: 1, done: 1}}},
		{"C·c C·c/none C·c/flight C·c/sent F", cellWant{}},
		{"C·o", cellWant{next: "C·c"}},
		{"F·o", cellWant{next: "F"}},
		{"G/done", cellWant{counts: orderCounts{sent: 1, redelivered: 1, acks: 1}}},
		{"G", cellWant{counts: orderCounts{sent: 1, acks: 1}}},
	}},
	{name: "E5n done, a notice", apply: func(c *cellRig) { c.reply("N", bus.RelayReplyDone, nil) }, rows: []cellRow{
		{"U", cellWant{next: "D·c", counts: orderCounts{sent: 1, refused: 1, refusal: refusalTooLarge}}},
		{"S·c S·o-r", cellWant{next: "D·c", counts: orderCounts{refused: 1, refusal: refusalTooLarge}}},
		{"S·c+r S·o", cellWant{next: "D·c", receipt: "closed", counts: orderCounts{refused: 1, refusal: refusalTooLarge}}},
		{"D·c D·c-r A·c A·c-r C·c C·c/none C·c/flight C·c/sent F", cellWant{}},
		{"D·o", cellWant{next: "D·c"}},
		{"D·o+r", cellWant{next: "D·c", receipt: "closed"}},
		{"A·o", cellWant{next: "A·c"}},
		{"C·o", cellWant{next: "C·c"}},
		{"F·o", cellWant{next: "F"}},
		{"G/done", cellWant{counts: orderCounts{sent: 1, redelivered: 1, acks: 1}}},
		{"G", cellWant{counts: orderCounts{sent: 1, acks: 1}}},
	}},
	{name: "E6 nak", apply: func(c *cellRig) {
		token := "W"
		if c.state.open {
			token = "E"
		}
		c.reply(token, bus.RelayReplyNak, nil)
	}, rows: []cellRow{
		{"U", cellWant{next: "S·c", counts: orderCounts{sent: 1, nak: 1}}},
		{"S·o S·o-r", cellWant{next: "S·c", counts: orderCounts{nak: 1}}},
		{"D·o D·o+r", cellWant{next: "D·c", counts: orderCounts{nak: 1}}},
		{"A·o", cellWant{next: "A·c", counts: orderCounts{nak: 1}}},
		{"C·o", cellWant{next: "C·c", counts: orderCounts{nak: 1}}},
		{"F·o", cellWant{next: "F", counts: orderCounts{nak: 1}}},
		{"G/done", cellWant{counts: orderCounts{sent: 1, redelivered: 1, nak: 1, consumerNaks: 1}}},
		{"G", cellWant{counts: orderCounts{sent: 1, nak: 1, consumerNaks: 1}}},
		{"*", cellWant{counts: orderCounts{nak: 1}}},
	}},
	{name: "E7a the edge's withheld done", provesW: true, apply: func(c *cellRig) { c.reply("W", bus.RelayReplyDone, withheldHeader(cellReason)) }, rows: []cellRow{
		{"U", cellWant{next: "D·c", counts: orderCounts{sent: 1, refused: 1, refusal: cellReason}}},
		{"S·c", cellWant{next: "D·c", counts: orderCounts{refused: 1, refusal: cellReason}}},
		{"S·c+r", cellWant{next: "D·c", receipt: "closed", counts: orderCounts{refused: 1, refusal: cellReason}}},
		{"S·o", cellWant{next: "D·o", receipt: "closed", counts: orderCounts{refused: 1, refusal: cellReason}}},
		{"S·o-r", cellWant{next: "D·o", counts: orderCounts{refused: 1, refusal: cellReason}}},
		{"D·o+r", cellWant{receipt: "closed"}},
		{"G/done", cellWant{counts: orderCounts{sent: 1, redelivered: 1, acks: 1}}},
		{"G", cellWant{counts: orderCounts{sent: 1, acks: 1}}},
		{"*", cellWant{}},
	}},
	{name: "E7b the edge's withheld done to a notice", apply: func(c *cellRig) { c.reply("N", bus.RelayReplyDone, withheldHeader(cellReason)) }, rows: []cellRow{
		{"U", cellWant{next: "D·c", counts: orderCounts{sent: 1, refused: 1, refusal: refusalTooLarge}}},
		{"S·c", cellWant{next: "D·c", counts: orderCounts{refused: 1, refusal: refusalTooLarge}}},
		{"S·c+r", cellWant{next: "D·c", receipt: "closed", counts: orderCounts{refused: 1, refusal: refusalTooLarge}}},
		{"S·o", cellWant{next: "D·o", receipt: "closed", counts: orderCounts{refused: 1, refusal: refusalTooLarge}}},
		{"S·o-r", cellWant{next: "D·o", counts: orderCounts{refused: 1, refusal: refusalTooLarge}}},
		{"D·o+r", cellWant{receipt: "closed"}},
		{"G/done", cellWant{counts: orderCounts{sent: 1, redelivered: 1, acks: 1}}},
		{"G", cellWant{counts: orderCounts{sent: 1, acks: 1}}},
		{"*", cellWant{}},
	}},
	{name: "E7c the edge's withheld nak", provesW: true, apply: func(c *cellRig) { c.reply("W", bus.RelayReplyNak, withheldHeader(cellReason)) }, rows: []cellRow{
		{"U", cellWant{next: "S·c", counts: orderCounts{sent: 1, refused: 1, refusal: cellReason}}},
		{"S·c S·c+r S·o S·o-r", cellWant{counts: orderCounts{refused: 1, refusal: cellReason}}},
		{"G/done", cellWant{counts: orderCounts{sent: 1, redelivered: 1, consumerNaks: 1}}},
		{"G", cellWant{counts: orderCounts{sent: 1, consumerNaks: 1}}},
		{"*", cellWant{}},
	}},
	{name: "E7d the bare-marked nak", provesW: true, apply: func(c *cellRig) { c.reply("W", bus.RelayReplyNak, markedHeader()) }, rows: []cellRow{
		{"U", cellWant{next: "S·c", counts: orderCounts{sent: 1, nak: 1}}},
		{"G/done", cellWant{counts: orderCounts{sent: 1, redelivered: 1, nak: 1, consumerNaks: 1}}},
		{"G", cellWant{counts: orderCounts{sent: 1, nak: 1, consumerNaks: 1}}},
		{"*", cellWant{counts: orderCounts{nak: 1}}},
	}},
	{name: "E7d the edge's withheld nak to a notice", apply: func(c *cellRig) { c.reply("N", bus.RelayReplyNak, withheldHeader(cellReason)) }, rows: []cellRow{
		{"U", cellWant{next: "S·c", counts: orderCounts{sent: 1, nak: 1}}},
		{"G/done", cellWant{counts: orderCounts{sent: 1, redelivered: 1, nak: 1, consumerNaks: 1}}},
		{"G", cellWant{counts: orderCounts{sent: 1, nak: 1, consumerNaks: 1}}},
		{"*", cellWant{counts: orderCounts{nak: 1}}},
	}},
	{name: "E7e the bare-marked received", answersW: true, provesW: true, apply: func(c *cellRig) { c.reply("W", bus.RelayReplyReceived, markedHeader()) }, rows: cellReceivedRows},
	{name: "E7f the edge's withheld received", provesW: true, apply: func(c *cellRig) { c.reply("W", bus.RelayReplyReceived, withheldHeader(cellReason)) }, rows: []cellRow{
		{"U", cellWant{next: "S·c", counts: orderCounts{sent: 1, refused: 1, refusal: cellReason}}},
		{"S·c S·c+r S·o S·o-r", cellWant{counts: orderCounts{refused: 1, refusal: cellReason}}},
		{"G/done", cellWant{counts: orderCounts{sent: 1, redelivered: 1}}},
		{"G", cellWant{counts: orderCounts{sent: 1}}},
		{"*", cellWant{}},
	}},
	{name: "E17 the client's refused class", apply: func(c *cellRig) { c.reply("W", relayRefusedClassPrefix+"busy", nil) }, rows: cellNothing},
	{name: "E17 the client's refusal summary", apply: func(c *cellRig) { c.reply("W", relayRefusalSummaryPrefix+"taken:10:5:1:busy", nil) }, rows: cellNothing},
	{name: "E17 an answer naming another session", apply: func(c *cellRig) {
		c.m.onReply(&natsgo.Msg{Subject: c.m.replyPrefix + "ses_other.W", Data: []byte(bus.RelayReplyDone)})
	}, rows: cellNothing},
	{name: "E8 in-frame ack", apply: (*cellRig).inFrame, rows: []cellRow{
		{"S·c D·c D·c-r", cellWant{next: "A·c", counts: orderCounts{acks: 1}}},
		{"S·c+r", cellWant{next: "A·c", receipt: "closed", counts: orderCounts{acks: 1}}},
		{"S·o-r D·o", cellWant{next: "A·o", counts: orderCounts{acks: 1}}},
		{"S·o D·o+r", cellWant{next: "A·o", receipt: "closed", counts: orderCounts{acks: 1}}},
		{"A·c A·c-r A·o F F·o G/done G", cellWant{counts: orderCounts{acks: 1}}},
		{"C·c C·o", cellWant{role: "in flight", claims: true}},
		{"C·c/none C·c/sent", cellWant{next: "G", counts: orderCounts{acks: 1}}},
		{"C·c/flight", cellWant{next: "F", counts: orderCounts{acks: 1}}},
	}},
	{name: "E9 out-of-band ack", apply: func(c *cellRig) { c.m.acknowledgedOf(c.r.run, orderStream, orderSeq) }, rows: []cellRow{
		{"U S·c D·c D·c-r", cellWant{next: "A·c"}},
		{"S·c+r", cellWant{next: "A·c", receipt: "closed"}},
		{"S·o-r D·o", cellWant{next: "A·o"}},
		{"S·o D·o+r", cellWant{next: "A·o", receipt: "closed"}},
		{"C·c", cellWant{next: "F", role: "in flight", claims: true}},
		{"C·o", cellWant{next: "F·o", role: "in flight", claims: true}},
		{"C·c/none C·c/sent", cellWant{next: "G"}},
		{"C·c/flight", cellWant{next: "F"}},
		{"*", cellWant{}},
	}},
	{name: "E10 refuse, its ack sent", apply: func(c *cellRig) { c.refuse(true) }, rows: []cellRow{
		{"U S·c", cellWant{next: "A·c", counts: orderCounts{refused: 1, refusal: cellReason}}},
		{"S·c+r", cellWant{next: "A·c", receipt: "closed", counts: orderCounts{refused: 1, refusal: cellReason}}},
		{"S·o", cellWant{next: "A·o", receipt: "closed", counts: orderCounts{refused: 1, refusal: cellReason}}},
		{"S·o-r", cellWant{next: "A·o", counts: orderCounts{refused: 1, refusal: cellReason}}},
		{"D·c D·c-r", cellWant{next: "A·c"}},
		{"D·o", cellWant{next: "A·o"}},
		{"D·o+r", cellWant{next: "A·o", receipt: "closed"}},
		{"C·c", cellWant{next: "F", role: "in flight", claims: true}},
		{"C·o", cellWant{next: "F·o", role: "in flight", claims: true}},
		{"C·c/none C·c/sent", cellWant{next: "G"}},
		{"C·c/flight", cellWant{next: "F"}},
		{"G", cellWant{next: "A·c", counts: orderCounts{refused: 1, refusal: cellReason}}},
		{"*", cellWant{}},
	}},
	{name: "E10 refuse, its ack failed", apply: func(c *cellRig) { c.refuse(false) }, rows: []cellRow{
		{"U S·c S·c+r S·o S·o-r", cellWant{counts: orderCounts{refused: 1, refusal: cellReason}}},
		{"G", cellWant{next: "U", counts: orderCounts{refused: 1, refusal: cellReason}}},
		{"*", cellWant{}},
	}},
	{name: "E12 frames forgotten", apply: (*cellRig).forget, rows: []cellRow{
		{"G/done G", cellWant{kept: -1}},
		{"*", cellWant{kept: 1}},
	}},
	{name: "E13 receiver change", apply: func(c *cellRig) {
		c.m.framesMu.Lock()
		c.m.receiverSeenLocked(c.record, bus.FirstHandlingEpochPrefix+"new")
		c.m.framesMu.Unlock()
	}, rows: []cellRow{
		{"S·o S·o-r", cellWant{next: "S·c"}},
		{"D·o D·o+r", cellWant{next: "D·c"}},
		{"A·o", cellWant{next: "A·c"}},
		{"C·o", cellWant{next: "C·c"}},
		{"F·o", cellWant{next: "F"}},
		{"*", cellWant{}},
	}},
	{name: "E14a removal, an exact read", apply: func(c *cellRig) { c.m.presenceRemoved(orderStream, orderSeq) }, rows: []cellRow{
		{"U", cellWant{next: "G"}},
		{"S·c S·c+r S·o S·o-r D·c D·c-r D·o D·o+r", cellWant{next: "G", counts: orderCounts{streamRemoved: 1}}},
		{"D·c/seen A·c/seen", cellWant{}},
		{"*", cellWant{}},
	}},
	{name: "E14b removal, below the first sequence", apply: func(c *cellRig) { c.m.presenceSweep(orderStream, orderSeq+1) }, rows: []cellRow{
		{"U D·c/seen A·c/seen C·c/none C·c/flight C·c/sent F F·o", cellWant{next: "G"}},
		{"S·c S·c+r S·o S·o-r D·c D·c-r D·o D·o+r", cellWant{next: "G", counts: orderCounts{streamRemoved: 1}}},
		{"C·c C·o", cellWant{next: "G", claims: true}},
		{"*", cellWant{}},
	}},
	{name: "E14c removal, another stream", apply: func(c *cellRig) { c.m.presenceSweep("stream-other", 1) }, rows: []cellRow{
		{"C·c C·o", cellWant{next: "G", claims: true}},
		{"G/done G", cellWant{}},
		{"*", cellWant{next: "G"}},
	}},
	{name: "E15 floor read", apply: func(c *cellRig) {
		c.m.relayStarted(c.r.run, bus.SessionConsumerStart{StreamID: orderStream, CreatedAt: c.r.created, LastSeq: orderSeq, AckFloor: orderSeq})
	}, rows: []cellRow{
		{"D·c D·c-r D·c/seen A·c A·c-r A·c/seen C·c/none C·c/flight C·c/sent F F·o", cellWant{next: "G"}},
		{"C·c C·o", cellWant{next: "G", claims: true}},
		{"*", cellWant{}},
	}},
	{name: "E16 relay end", apply: func(c *cellRig) {
		c.m.framesMu.Lock()
		c.r.run.returned = true
		c.m.framesMu.Unlock()
		c.m.endRelayOf(c.r.run, relayCancelNotOurs)
	}, rows: []cellRow{
		{"U S·c S·o-r", cellWant{next: "G", counts: orderCounts{refused: 1, refusal: refusalTooLarge}}},
		{"S·c+r S·o", cellWant{next: "G", counts: orderCounts{refused: 1, refusal: refusalTooLarge, openReceiptsTotal: 1}}},
		{"D·o+r", cellWant{next: "G", counts: orderCounts{openReceiptsTotal: 1}}},
		{"G/done G", cellWant{}},
		{"*", cellWant{next: "G"}},
	}},
}

func (c *cellRig) refuse(acked bool) {
	c.m.refuse(c.r.run, orderStream, bus.SessionMessage{StreamSeq: orderSeq, Delivered: 2, StoredAt: c.r.stored}, cellReason, acked)
}

// forget forgets a live frame of the message (E12): for a held message a new frame whose
// published token no answer has seen, for G its live frame.
func (c *cellRig) forget() {
	m := c.m
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if c.live != nil {
		m.forgetFrameLocked("W", c.live)
		return
	}
	frame := &relayFrame{run: c.r.run, acker: orderAcker{relay: c.r}, delivered: 1, streamID: orderStream, streamSeq: orderSeq,
		relay: c.record, identity: c.identity, whole: &relayToken{name: "L", state: relayTokenPublished}}
	m.frames["L"] = frame
	m.forgetFrameLocked("L", frame)
}

// cellNow reads the message's state: its phase and entry, or G.
func (c *cellRig) cellNow() string {
	c.m.framesMu.Lock()
	defer c.m.framesMu.Unlock()
	identity := c.record.identities[cellKey]
	if identity == nil {
		return "G"
	}
	name := [...]string{"U", "S", "D", "A", "C", "F"}[identity.phase]
	switch {
	case identity.phase == cellU && identity.entry == 0:
		return name
	case identity.phase == cellF && identity.entry == 0:
		return name
	case identity.entry != 0:
		return name + "·o"
	}
	return name + "·c"
}

var cellReceiptNames = map[relayReceiptMark]string{relayReceiptNone: "none", relayReceiptOpen: "open", relayReceiptClosed: "closed"}

var cellRoleNames = map[relayRoleState]string{relayRoleNone: "none", relayRoleOwed: "owed", relayRoleInFlight: "in flight", relayRoleSent: "sent"}

func cellCounted(counts orderCounts) orderCounts {
	counts.openReceipts, counts.awaiting, counts.oldestOwed = 0, 0, 0
	return counts
}

func cellDelta(before, after orderCounts) orderCounts {
	return orderCounts{
		sent: after.sent - before.sent, redelivered: after.redelivered - before.redelivered, received: after.received - before.received,
		handoverReceipts: after.handoverReceipts - before.handoverReceipts, done: after.done - before.done, nak: after.nak - before.nak,
		refused: after.refused - before.refused, refusal: strings.TrimPrefix(after.refusal, before.refusal),
		streamRemoved: after.streamRemoved - before.streamRemoved, openReceiptsTotal: after.openReceiptsTotal - before.openReceiptsTotal,
		roleReceipts: after.roleReceipts - before.roleReceipts, receiptsRefused: after.receiptsRefused - before.receiptsRefused,
		receiptsNotStored: after.receiptsNotStored - before.receiptsNotStored,
		acks:              after.acks - before.acks, consumerNaks: after.consumerNaks - before.consumerNaks, inProgress: after.inProgress - before.inProgress,
	}
}

// cellWrong applies one event to one state and returns what the relay does differently from the
// cell, or "".
func cellWrong(t *testing.T, event cellEvent, from string, s cellState, want cellWant) string {
	c := newCellRig(t, s)
	before := cellCounted(c.r.counts())
	event.apply(c)
	c.r.quiet()
	next := want.next
	if next == "" {
		next = cellBase(from)
	}
	var wrong []string
	if got := c.cellNow(); got != next {
		wrong = append(wrong, fmt.Sprintf("next %s, want %s", got, next))
	}
	if got := cellDelta(before, cellCounted(c.r.counts())); got != want.counts {
		wrong = append(wrong, fmt.Sprintf("counts %+v, want %+v", got, want.counts))
	}
	if claims := c.r.held.Load() > 0; claims != want.claims {
		wrong = append(wrong, fmt.Sprintf("a role receipt's publish started: %t, want %t", claims, want.claims))
	}
	c.m.framesMu.Lock()
	defer c.m.framesMu.Unlock()
	if want.kept != 0 {
		token := "L"
		if c.live != nil {
			token = "W"
		}
		if kept := c.m.forgotten[token] != nil; kept != (want.kept > 0) {
			wrong = append(wrong, fmt.Sprintf("the forgotten token kept: %t, want %t", kept, want.kept > 0))
		}
	}
	identity := c.record.identities[cellKey]
	if identity == nil {
		return strings.Join(wrong, "; ")
	}
	if want.pending != 0 {
		if pending := slices.Contains(identity.notices, c.fresh.noticeToken()); pending != (want.pending > 0) {
			wrong = append(wrong, fmt.Sprintf("the notice's pending mark set: %t, want %t", pending, want.pending > 0))
		}
	}
	if want.joins {
		if w := c.m.forgotten["W"]; w == nil || !w.is(relayTokenAnswered) || identity.entry == 0 || w.entry != identity.entry {
			wrong = append(wrong, "W did not join the open entry")
		}
	}
	receipt, role := want.receipt, want.role
	if receipt == "" {
		receipt = cellReceiptNames[s.receipt]
	}
	if role == "" {
		role = cellRoleNames[s.role]
	}
	if got := cellReceiptNames[identity.receipt]; got != receipt {
		wrong = append(wrong, fmt.Sprintf("receipt mark %s, want %s", got, receipt))
	}
	if got := cellRoleNames[identity.role]; got != role {
		wrong = append(wrong, fmt.Sprintf("role receipt %s, want %s", got, role))
	}
	readings := cellReadings[next]
	owed := readings.owed == "yes"
	if readings.owed == "unseen" {
		owed = event.unseen || !s.seen && !event.answersW && (s.phase != cellU || event.provesW)
	}
	if got := owedNow(identity, c.m.unseenLocked()); got != owed {
		wrong = append(wrong, fmt.Sprintf("owed %t, want %t", got, owed))
	}
	if got := floorDrops(identity); got != readings.drops {
		wrong = append(wrong, fmt.Sprintf("a floor drops it: %t, want %t", got, readings.drops))
	}
	return strings.Join(wrong, "; ")
}

func cellBase(name string) string {
	for _, state := range cellStates {
		if state.name == name {
			return state.base
		}
	}
	return name
}

// The relay moves a message as the transition table's cells say: for each state of the table and
// each event, a message built in that state (newCellRig) goes to the cell's next state with the
// cell's counts, receipt mark, role receipt, consumer answers, owed reading and floor reading. The
// cells are written from the table, not read from the relay. The builder refuses every state the
// table's section 2.7 says cannot occur. Control: an Ack transition that does not settle leaves
// E8, E9 and E10's U, S and D rows in their phase, and the test names each such cell.
func TestTheRelayMovesAMessageAsTheTransitionTablesCellsSay(t *testing.T) {
	t.Parallel()
	for _, event := range cellEvents {
		cells := map[string]cellWant{}
		var rest *cellWant
		for _, row := range event.rows {
			if row.from == "*" {
				rest = &row.want
				continue
			}
			for name := range strings.FieldsSeq(row.from) {
				if _, twice := cells[name]; twice {
					t.Fatalf("%s names %s in two rows", event.name, name)
				}
				cells[name] = row.want
			}
		}
		for _, state := range cellStates {
			_, named := cells[state.name]
			switch {
			case named:
			case rest != nil && !state.optional:
				cells[state.name] = *rest
			case !state.optional && !event.only && !(event.name == "E8 in-frame ack" && state.name == "U"):
				t.Fatalf("%s has no cell for %s", event.name, state.name)
			}
		}
		for _, state := range cellStates {
			want, ok := cells[state.name]
			if !ok {
				continue
			}
			t.Run(event.name+" from "+state.name, func(t *testing.T) {
				t.Parallel()
				if wrong := cellWrong(t, event, state.name, state.state, want); wrong != "" {
					t.Errorf("%s from %s: %s", event.name, state.name, wrong)
				}
			})
		}
	}
	for _, event := range cellEvents {
		if !strings.HasPrefix(event.name, "E5") && !strings.HasPrefix(event.name, "E7a") {
			continue
		}
		for _, row := range event.rows {
			if strings.Contains(" "+row.from+" ", " U ") && row.want.next == "" {
				t.Errorf("%s leaves U, so E8 from U, which the table says cannot occur, would be reachable", event.name)
			}
		}
	}
}

// Each state the table's section 2.7 rules out is one the cell builder refuses to make.
func TestTheCellBuilderRefusesEveryStateThatCannotOccur(t *testing.T) {
	t.Parallel()
	for _, s := range []cellState{
		{phase: cellU, open: true},
		{phase: cellU, receipt: relayReceiptOpen},
		{phase: cellU, receipt: relayReceiptClosed},
		{phase: cellS, role: relayRoleOwed},
		{phase: cellD, role: relayRoleInFlight},
		{phase: cellA, role: relayRoleSent},
		{phase: cellF, receipt: relayReceiptClosed},
		{phase: cellF, receipt: relayReceiptClosed, role: relayRoleOwed},
		{phase: cellF, receipt: relayReceiptClosed, role: relayRoleSent},
		{phase: cellA, receipt: relayReceiptOpen},
		{phase: cellC, receipt: relayReceiptOpen, role: relayRoleOwed},
		{phase: cellF, receipt: relayReceiptOpen, role: relayRoleInFlight},
		{phase: cellA, afterNak: true},
		{phase: cellF, role: relayRoleInFlight, afterNak: true},
	} {
		if s.cannotOccur() == "" {
			t.Errorf("the builder makes %+v, a state the table says cannot occur", s)
		}
	}
	for _, state := range cellStates {
		if why := state.state.cannotOccur(); why != "" {
			t.Errorf("the table's state %s is refused: %s", state.name, why)
		}
	}
}

// A role receipt's publish result (E11) reads its message as it stands at the result: claimed in a
// frame's answer while the message is completed and not acknowledged (C), acknowledged when the
// result comes (F), whether another path acknowledged it while the publish ran or the claim came
// after the acknowledgement with no frame to answer, or dropped while it ran (G, claimed in a
// frame's answer or not). Each cell gives the count, the next state and the consumer's answer.
// Control: a result that reads the message as it stood at the claim naks the frame of a message
// acknowledged meanwhile.
func TestARoleReceiptsResultReadsItsMessageAtTheResult(t *testing.T) {
	t.Parallel()
	refused := fmt.Errorf("the receipt store refused it: %w", bus.ErrRefused)
	for _, row := range []struct {
		column    string
		state     cellState
		inFrame   bool
		dropped   bool
		delivered uint64
		result    error
		next      string
		role      string
		counts    orderCounts
	}{
		{"C", cellState{phase: cellC, receipt: relayReceiptClosed, role: relayRoleInFlight}, true, false, 1, nil, "G", "", orderCounts{roleReceipts: 1, acks: 1}},
		{"C", cellState{phase: cellC, receipt: relayReceiptClosed, role: relayRoleInFlight}, true, false, 1, refused, "G", "", orderCounts{receiptsRefused: 1, acks: 1}},
		{"C", cellState{phase: cellC, receipt: relayReceiptClosed, role: relayRoleInFlight}, true, false, 1, errOrderReceiptUnstored, "C·c", "owed", orderCounts{consumerNaks: 1}},
		{"C", cellState{phase: cellC, receipt: relayReceiptClosed, role: relayRoleInFlight}, true, false, relayReceiptDeliveries, errOrderReceiptUnstored, "G", "", orderCounts{receiptsNotStored: 1, acks: 1}},
		{"F", cellState{phase: cellF, receipt: relayReceiptClosed, role: relayRoleInFlight}, false, false, 1, nil, "G", "", orderCounts{roleReceipts: 1}},
		{"F", cellState{phase: cellF, receipt: relayReceiptClosed, role: relayRoleInFlight}, false, false, 1, refused, "G", "", orderCounts{receiptsRefused: 1}},
		{"F", cellState{phase: cellF, receipt: relayReceiptClosed, role: relayRoleInFlight}, false, false, 1, errOrderReceiptUnstored, "G", "", orderCounts{receiptsNotStored: 1}},
		{"F", cellState{phase: cellF, receipt: relayReceiptClosed, role: relayRoleInFlight}, false, false, relayReceiptDeliveries, errOrderReceiptUnstored, "G", "", orderCounts{receiptsNotStored: 1}},
		{"F", cellState{phase: cellF, receipt: relayReceiptClosed, role: relayRoleInFlight}, true, false, 1, nil, "G", "", orderCounts{roleReceipts: 1}},
		{"F", cellState{phase: cellF, receipt: relayReceiptClosed, role: relayRoleInFlight}, true, false, 1, errOrderReceiptUnstored, "G", "", orderCounts{receiptsNotStored: 1}},
		{"G", cellState{phase: cellC, receipt: relayReceiptClosed, role: relayRoleInFlight}, true, true, 1, nil, "G", "", orderCounts{roleReceipts: 1, acks: 1}},
		{"G", cellState{phase: cellC, receipt: relayReceiptClosed, role: relayRoleInFlight}, true, true, 1, refused, "G", "", orderCounts{receiptsRefused: 1, acks: 1}},
		{"G", cellState{phase: cellC, receipt: relayReceiptClosed, role: relayRoleInFlight}, true, true, 1, errOrderReceiptUnstored, "G", "", orderCounts{consumerNaks: 1}},
		{"G", cellState{phase: cellC, receipt: relayReceiptClosed, role: relayRoleInFlight}, true, true, relayReceiptDeliveries, errOrderReceiptUnstored, "G", "", orderCounts{receiptsNotStored: 1, acks: 1}},
		{"G", cellState{phase: cellF, receipt: relayReceiptClosed, role: relayRoleInFlight}, false, true, 1, nil, "G", "", orderCounts{roleReceipts: 1}},
		{"G", cellState{phase: cellF, receipt: relayReceiptClosed, role: relayRoleInFlight}, false, true, 1, refused, "G", "", orderCounts{receiptsRefused: 1}},
		{"G", cellState{phase: cellF, receipt: relayReceiptClosed, role: relayRoleInFlight}, false, true, 1, errOrderReceiptUnstored, "G", "", orderCounts{receiptsNotStored: 1}},
	} {
		name := fmt.Sprintf("%s, claimed in a frame's answer %t, at delivery %d: %v", row.column, row.inFrame, row.delivered, row.result)
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCellRig(t, row.state)
			m := c.m
			var frame *relayFrame
			if row.inFrame {
				frame = &relayFrame{run: c.r.run, acker: orderAcker{relay: c.r}, delivered: row.delivered, streamID: orderStream, streamSeq: orderSeq,
					relay: c.record, identity: c.identity, receipt: c.receipt, whole: &relayToken{name: "L", state: relayTokenPublished | relayTokenAnswered}}
			}
			c.receipt.delivered = row.delivered
			if row.dropped {
				m.framesMu.Lock()
				m.dropIdentityLocked(c.record, c.identity)
				m.framesMu.Unlock()
			}
			before := cellCounted(c.r.counts())
			m.lines.Add()
			go func() {
				defer m.lines.Done()
				m.settleOwedReceipt(context.Background(), orderSessionID, c.record, c.identity, c.receipt, frame)
			}()
			call := <-c.r.receiptCalls
			call.result <- row.result
			for c.r.held.Load() > 0 {
				time.Sleep(time.Millisecond)
			}
			c.r.quiet()
			if got := c.cellNow(); got != row.next {
				t.Errorf("E11 %s: next %s, want %s", name, got, row.next)
			}
			if got := cellDelta(before, cellCounted(c.r.counts())); got != row.counts {
				t.Errorf("E11 %s: counts %+v, want %+v", name, got, row.counts)
			}
			if row.role != "" {
				m.framesMu.Lock()
				got := cellRoleNames[c.identity.role]
				m.framesMu.Unlock()
				if got != row.role {
					t.Errorf("E11 %s: role receipt %s, want %s", name, got, row.role)
				}
			}
		})
	}
}

// requireRecordAfter runs the relay through the first n events of s and fails unless its record
// holds held messages.
func requireRecordAfter(t *testing.T, s orderSequence, n, held int) {
	t.Helper()
	if got, _ := recordAfter(t, s, n); got != held {
		t.Fatalf("after %d events the record holds %d messages, want %d", n, got, held)
	}
}

// S1 (the table's section 6.2): the session answers received, a restart forgets its token, and
// the listener withholds the next copy itself and acknowledges it, which is the one Ack
// transition: the message is settled and acknowledged and the entry stays open, so the session's
// done through the forgotten token counts the completion and the record drops the finished
// message, a role message's once its receipt is stored; its nak instead counts one nak, leaves the
// message unowed (the token was answered) and a floor past the message drops it. Control: a
// refuse whose ack drops the message's identity leaves the done counting nothing.
func TestAClientsAnswerAfterRefusesAcknowledgementCountsAsTheTableSays(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		role  bool
		reply string
		want  orderCounts
	}{
		{"done", false, bus.RelayReplyDone, orderCounts{sent: 1, received: 1, refused: 1, refusal: withheldProjectNotHeld, done: 1, acks: 1}},
		{"done to a role message", true, bus.RelayReplyDone, orderCounts{sent: 1, received: 1, refused: 1, refusal: withheldProjectNotHeld, done: 1, roleReceipts: 1, acks: 1}},
		{"nak", false, bus.RelayReplyNak, orderCounts{sent: 1, received: 1, refused: 1, refusal: withheldProjectNotHeld, nak: 1, acks: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := orderSequence{message: orderMessage{role: row.role, age: time.Hour, copies: []orderCopy{{frame: 0}}}, events: []orderEvent{
				frameCopy(0, 1), publishCopy(0),
				replyTo(0, false, bus.RelayReplyReceived),
				{kind: orderRestart, priorDelivered: true},
				{kind: orderRefused, reason: withheldProjectNotHeld, acked: true},
				replyTo(0, false, row.reply),
				{kind: orderRestartPastFloor, priorDelivered: true},
				{kind: orderRelayEnd},
			}}
			requireOrderAt(t, s, 5, row.want)
			requireOrderAt(t, s, 7, row.want)
			requireRecordAfter(t, s, 7, 0)
		})
	}
}

// S2: the edge withholds the copy with a live withheld done, which settles the message and whose
// frame's ack acknowledges it, keeping its token forgotten; the client's received through that
// token counts the receipt and opens an entry and the message stays acknowledged. The client's
// nak then closes the entry (one nak); or the client is replaced, so the token loses its first
// answer and the message is owed again; or the edge withholds the probe's resend and the probe's
// settlement acknowledges it. Either way a floor past the message drops it. Control: a first
// answer that unsettles an acknowledged message keeps it past the floor.
func TestAClientsAnswerAfterTheEdgesSettlementCountsAsTheTableSays(t *testing.T) {
	t.Parallel()
	withheld := withheldTo(0, bus.RelayReplyDone, withheldProjectNotHeld)
	received := replyTo(0, false, bus.RelayReplyReceived)
	floor := orderEvent{kind: orderRestartPastFloor, priorDelivered: true}
	end := orderEvent{kind: orderRelayEnd}
	one := []orderCopy{{frame: 0}}
	for _, row := range []struct {
		name   string
		copies []orderCopy
		events []orderEvent
		at     int
		want   orderCounts
	}{
		{"the client's nak", one, []orderEvent{frameCopy(0, 1), publishCopy(0), withheld, received, replyTo(0, false, bus.RelayReplyNak), floor, end},
			4, orderCounts{sent: 1, refused: 1, refusal: withheldProjectNotHeld, received: 1, nak: 1, acks: 1}},
		{"the client replaced", one, []orderEvent{frameCopy(0, 1), publishCopy(0), withheld, received, {kind: orderClientReplaced}, floor, end},
			4, orderCounts{sent: 1, refused: 1, refusal: withheldProjectNotHeld, received: 1, acks: 1, oldestOwed: time.Hour}},
		{"through the probe", []orderCopy{{frame: 0}, {frame: 0}}, []orderEvent{
			frameCopy(0, 1), publishCopy(0), frameCopy(1, 0), publishCopy(1), withheld, {kind: orderProbeSettled},
			received, replyTo(0, false, bus.RelayReplyNak), floor, end},
			7, orderCounts{sent: 2, redelivered: 1, refused: 1, refusal: withheldProjectNotHeld, received: 1, nak: 1, acks: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := orderSequence{message: orderMessage{age: time.Hour, copies: row.copies}, events: row.events}
			requireOrderAt(t, s, row.at, row.want)
			last := len(s.events) - 1
			row.want.oldestOwed = 0
			requireOrderAt(t, s, last, row.want)
			requireRecordAfter(t, s, last, 0)
		})
	}
}

// S3(a): the session's done through a forgotten token completes a role message the relay has not
// acknowledged, so no receipt is claimed and no consumer is answered; the role takeover's ack of
// the redelivered copy is the Ack transition, whose receipt check claims the owed receipt once
// and publishes it with no consumer answer. Through the probe, the forgotten done lands before the
// probe's settlement, whose in-frame check claims the receipt and acknowledges after its result,
// or after it, when the completion's own check claims it: one receipt either way. Control: an
// acknowledgement outside a frame's answer that runs no receipt check sends none.
func TestACompletionThroughAForgottenTokenSendsOneReceiptAsTheTableSays(t *testing.T) {
	t.Parallel()
	probeCopies := []orderCopy{{frame: 0}, {frame: 1}, {frame: 1}}
	probing := []orderEvent{frameCopy(0, 1), publishCopy(0), replyTo(0, false, bus.RelayReplyReceived), frameCopy(1, 2), publishCopy(1), frameCopy(2, 0), publishCopy(2)}
	withheld := withheldTo(1, bus.RelayReplyDone, withheldProjectNotHeld)
	forgottenDone := replyTo(0, false, bus.RelayReplyDone)
	end := orderEvent{kind: orderRelayEnd}
	for _, row := range []struct {
		name   string
		copies []orderCopy
		events []orderEvent
		want   orderCounts
	}{
		{"the role takeover's ack", []orderCopy{{frame: 0}}, []orderEvent{
			frameCopy(0, 1), publishCopy(0), replyTo(0, false, bus.RelayReplyReceived),
			{kind: orderRestart, priorDelivered: true}, forgottenDone, {kind: orderAckedOutOfBand}, end},
			orderCounts{sent: 1, received: 1, done: 1, roleReceipts: 1, acks: 1}},
		{"the probe, the done before its settlement", probeCopies, append(slices.Clone(probing), forgottenDone, withheld, orderEvent{kind: orderProbeSettled}, end),
			orderCounts{sent: 3, redelivered: 2, received: 1, done: 1, roleReceipts: 1, acks: 1}},
		{"the probe, the done after its settlement", probeCopies, append(slices.Clone(probing), withheld, orderEvent{kind: orderProbeSettled}, forgottenDone, end),
			orderCounts{sent: 3, redelivered: 2, received: 1, refused: 1, refusal: withheldProjectNotHeld, done: 1, roleReceipts: 1, acks: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := orderSequence{message: orderMessage{role: true, age: time.Hour, copies: row.copies}, events: row.events}
			last := len(s.events) - 1
			requireOrderAt(t, s, last-1, row.want)
			requireRecordAfter(t, s, last, 0)
		})
	}
}

// S3(b): a role message settled by the edge's withheld done to the probe's resend and acknowledged
// by the probe's settlement gets a copy again after a RestartAtFloor; the client's received joins
// the entry, its done through the forgotten first token completes the acknowledged message, whose
// receipt check claims the receipt, and while that receipt is in flight its done through the live
// copy counts nothing and acknowledges at once with no second claim. One receipt, two acks.
// Control: a claim that marks no receipt in flight claims it again at the second done.
func TestASecondDoneWhileTheReceiptIsInFlightSendsNoSecondReceipt(t *testing.T) {
	t.Parallel()
	s := orderSequence{message: orderMessage{role: true, age: time.Hour, receiptSteps: true, copies: []orderCopy{{frame: 0}, {frame: 0}, {frame: 1}}}, events: []orderEvent{
		frameCopy(0, 1), publishCopy(0),
		frameCopy(1, 0), publishCopy(1),
		replyTo(0, false, bus.RelayReplyReceived),
		withheldTo(0, bus.RelayReplyDone, withheldProjectNotHeld),
		{kind: orderProbeSettled},
		{kind: orderRestartAtFloor, priorDelivered: true},
		frameCopy(2, 3), publishCopy(2),
		replyTo(1, false, bus.RelayReplyReceived),
		replyTo(0, false, bus.RelayReplyDone),
		replyTo(1, false, bus.RelayReplyDone),
		{kind: orderReceiptResult, result: orderReceiptStored},
		{kind: orderRelayEnd},
	}}
	requireOrderAt(t, s, 13, orderCounts{sent: 3, redelivered: 2, received: 1, refused: 1, refusal: withheldProjectNotHeld, done: 1, roleReceipts: 1, acks: 2})
	requireRecordAfter(t, s, 14, 0)
}

// S7, pi-envoy's order: the new client instance answers received through a live token before its
// registration names its new receiver, which closes the entry and clears the token's first answer,
// so its done through the token is a new entry's first answer and settling answer: one completion,
// acknowledged in the frame's answer. When the registration's restart forgets the token first, the
// done through the forgotten token counts the same completion and acknowledges nothing, so the
// next copy is a redelivery whose done counts nothing and acknowledges it. Control: a receiver
// change that keeps the tokens' first answers leaves the done counting nothing.
func TestPiEnvoysOrderCountsOneCompletion(t *testing.T) {
	t.Parallel()
	answered := []orderEvent{frameCopy(0, 1), publishCopy(0), replyTo(0, false, bus.RelayReplyReceived), {kind: orderClientReplaced}}
	for _, row := range []struct {
		name   string
		copies []orderCopy
		events []orderEvent
		want   orderCounts
	}{
		{"through the live token", []orderCopy{{frame: 0}}, append(slices.Clone(answered), replyTo(0, false, bus.RelayReplyDone), orderEvent{kind: orderRelayEnd}),
			orderCounts{sent: 1, received: 1, done: 1, acks: 1}},
		{"through the forgotten token", []orderCopy{{frame: 0}, {frame: 1}}, append(slices.Clone(answered),
			orderEvent{kind: orderRestart, priorDelivered: true}, replyTo(0, false, bus.RelayReplyDone),
			frameCopy(1, 2), publishCopy(1), replyTo(1, false, bus.RelayReplyDone), orderEvent{kind: orderRelayEnd}),
			orderCounts{sent: 2, redelivered: 1, received: 1, done: 1, acks: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := orderSequence{message: orderMessage{age: time.Hour, copies: row.copies}, events: row.events}
			last := len(s.events) - 1
			requireOrderAt(t, s, last-1, row.want)
			requireRecordAfter(t, s, last, 0)
		})
	}
}

// A pause probe resends a copy under token T before the client answers. The client's received
// through T opens its entry and its nak closes it; the probe's copy reaches the client after that,
// so the client answers it received through T, an answered token whose entry closed, which opens a
// new entry T joins, and its done through T is that entry's settling answer: one completion. A
// RestartAtFloor forgets T after the probe's resend, since the session's live nak through T would
// retire it. Control: a received through an answered token that changes nothing leaves the done
// counting nothing.
func TestAProbeCopyAnsweredAfterItsTokensEntryClosedCountsOneCompletion(t *testing.T) {
	t.Parallel()
	s := orderSequence{message: orderMessage{age: time.Hour, copies: []orderCopy{{frame: 0}, {frame: 0}}}, events: []orderEvent{
		frameCopy(0, 1), publishCopy(0),
		frameCopy(1, 0), publishCopy(1),
		{kind: orderRestartAtFloor, priorDelivered: true},
		replyTo(0, false, bus.RelayReplyReceived),
		replyTo(0, false, bus.RelayReplyNak),
		replyTo(0, false, bus.RelayReplyReceived),
		replyTo(0, false, bus.RelayReplyDone),
		{kind: orderRelayEnd},
	}}
	requireOrderAt(t, s, 8, orderCounts{sent: 2, redelivered: 1, handoverReceipts: 1, nak: 1, done: 1})
}
