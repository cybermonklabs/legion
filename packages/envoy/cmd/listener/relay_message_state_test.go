package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// cellState is one state of a message as the transition table defines it: its phase or its
// absence (G), whether a client entry is open, its receipt mark, its role receipt, whether a
// refusal is counted, and its after-nak mark. seen means its whole token was answered under an
// entry that has closed, so it holds no unseen token; naked means its whole token carries the mark
// of a nak counted through it while it was forgotten.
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
	refused  bool
	naked    bool
}

const (
	cellU = relayPhaseUnsent
	cellS = relayPhaseSent
	cellD = relayPhaseSettled
	cellA = relayPhaseAcknowledged
	cellC = relayPhaseCompleted
	cellF = relayPhaseFinished
)

const cellClosedEntry = 1

// cellStates are the table's eleven states, with the variants its cells tell apart. A name's
// suffix names the variant: +r an open receipt, -r none counted, /none a direct message (no role
// receipt), /flight and /sent the role receipt's state, /seen no unseen token, /done for G the
// done ranges holding the sequence, /refused a refusal counted before any settlement, /unrefused
// an acknowledgement with no refusal counted, /nak the after-nak mark set, /naked a nak mark on
// the whole token. A D state, and an A state but /unrefused, counted its refusal when it settled.
var cellStates = []struct {
	name, base string
	state      cellState
	optional   bool
}{
	{"U", "U", cellState{phase: cellU}, false},
	{"U/refused", "U", cellState{phase: cellU, refused: true}, true},
	{"S·c", "S·c", cellState{phase: cellS}, false},
	{"S·c+r", "S·c", cellState{phase: cellS, receipt: relayReceiptOpen}, false},
	{"S·c/refused", "S·c", cellState{phase: cellS, refused: true}, true},
	{"S·c/nak", "S·c", cellState{phase: cellS, afterNak: true}, true},
	{"S·c/naked", "S·c", cellState{phase: cellS, naked: true}, true},
	{"S·o", "S·o", cellState{phase: cellS, open: true, receipt: relayReceiptOpen}, false},
	{"S·o-r", "S·o", cellState{phase: cellS, open: true}, false},
	{"S·o/refused", "S·o", cellState{phase: cellS, open: true, receipt: relayReceiptOpen, refused: true}, true},
	{"S·o/seen", "S·o", cellState{phase: cellS, open: true, receipt: relayReceiptOpen, seen: true}, true},
	{"D·c", "D·c", cellState{phase: cellD, receipt: relayReceiptClosed, refused: true}, false},
	{"D·c-r", "D·c", cellState{phase: cellD, refused: true}, false},
	{"D·c+r", "D·c", cellState{phase: cellD, receipt: relayReceiptOpen, refused: true}, true},
	{"D·c/seen", "D·c", cellState{phase: cellD, receipt: relayReceiptClosed, refused: true, seen: true}, true},
	{"D·o", "D·o", cellState{phase: cellD, open: true, receipt: relayReceiptClosed, refused: true}, false},
	{"D·o+r", "D·o", cellState{phase: cellD, open: true, receipt: relayReceiptOpen, refused: true}, false},
	{"D·o/seen", "D·o", cellState{phase: cellD, open: true, receipt: relayReceiptClosed, refused: true, seen: true}, true},
	{"A·c", "A·c", cellState{phase: cellA, receipt: relayReceiptClosed, refused: true}, false},
	{"A·c-r", "A·c", cellState{phase: cellA, refused: true}, false},
	{"A·c/seen", "A·c", cellState{phase: cellA, receipt: relayReceiptClosed, refused: true, seen: true}, true},
	{"A·c/unrefused", "A·c", cellState{phase: cellA, receipt: relayReceiptClosed}, true},
	{"S·c/seen", "S·c", cellState{phase: cellS, receipt: relayReceiptOpen, seen: true}, true},
	{"C·c/seen", "C·c", cellState{phase: cellC, receipt: relayReceiptClosed, role: relayRoleOwed, seen: true}, true},
	{"F/seen", "F", cellState{phase: cellF, receipt: relayReceiptClosed, role: relayRoleInFlight, seen: true}, true},
	{"A·o", "A·o", cellState{phase: cellA, open: true, receipt: relayReceiptClosed, refused: true}, false},
	{"A·o/seen", "A·o", cellState{phase: cellA, open: true, receipt: relayReceiptClosed, refused: true, seen: true}, true},
	{"C·c", "C·c", cellState{phase: cellC, receipt: relayReceiptClosed, role: relayRoleOwed}, false},
	{"C·c/none", "C·c", cellState{phase: cellC, receipt: relayReceiptClosed, direct: true}, false},
	{"C·c/flight", "C·c", cellState{phase: cellC, receipt: relayReceiptClosed, role: relayRoleInFlight}, false},
	{"C·c/sent", "C·c", cellState{phase: cellC, receipt: relayReceiptClosed, role: relayRoleSent}, false},
	{"C·o", "C·o", cellState{phase: cellC, open: true, receipt: relayReceiptClosed, role: relayRoleOwed}, false},
	{"C·o/seen", "C·o", cellState{phase: cellC, open: true, receipt: relayReceiptClosed, role: relayRoleOwed, seen: true}, true},
	{"F", "F", cellState{phase: cellF, receipt: relayReceiptClosed, role: relayRoleInFlight}, false},
	{"F·o", "F·o", cellState{phase: cellF, open: true, receipt: relayReceiptClosed, role: relayRoleInFlight}, false},
	{"F·o/seen", "F·o", cellState{phase: cellF, open: true, receipt: relayReceiptClosed, role: relayRoleInFlight, seen: true}, true},
	{"G/done", "G", cellState{gone: true, inDone: true}, false},
	{"G", "G", cellState{gone: true}, false},
}

// cellReadings are the readings the table derives from each state: whether a message in it is
// owed ("unseen": while an unseen token is held) and whether a floor at or below its ack floor
// drops it.
var cellReadings = map[string]struct {
	owed  string
	drops bool
}{
	"U": {"no", false}, "S·c": {"yes", false}, "S·o": {"yes", false},
	"D·c": {"unseen", true}, "D·o": {"yes", false}, "A·c": {"unseen", true}, "A·o": {"yes", false},
	"C·c": {"no", true}, "C·o": {"no", true}, "F": {"no", true}, "F·o": {"no", true},
}

// cannotOccur says why the table rules out a state, or "" for a state that can occur. Acknowledged
// but not settled, and completed but not settled, have no phase to build. G's whole token is live,
// and U's tokens are not published.
func (s cellState) cannotOccur() string {
	switch {
	case s.gone && s.naked:
		return "a nak mark on a live token"
	case s.gone:
		return ""
	case s.phase == cellU && (s.open || s.receipt != relayReceiptNone):
		return "U with an open entry or a counted receipt"
	case s.phase == cellU && s.seen:
		return "an answered token that is not published"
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
	ctx      context.Context
	state    cellState
	record   *relayRecord
	identity *relayIdentity
	receipt  *relayRoleReceipt
	live     *relayFrame
	fresh    *relayFrame
}

var cellKey = relayIdentityKey{streamID: orderStream, seq: orderSeq}

var errCellAck = errors.New("the consumer did not take the acknowledgement")

type cellRefusingAcker struct{ orderAcker }

func (cellRefusingAcker) Ack() error { return errCellAck }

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
// opened it. A held message past U has had an entry that has closed, under which a seen W was
// answered, so an open entry is a later one. A G message has no identity: W and N are its live
// frame's pending tokens, a folded frame's when the done ranges hold the sequence and otherwise a
// frame of an identity the record dropped.
func newCellRig(t *testing.T, s cellState) *cellRig {
	t.Helper()
	if why := s.cannotOccur(); why != "" {
		t.Fatalf("the builder makes no state that cannot occur: %s", why)
	}
	r := newOrderRelay(orderMessage{role: true, age: time.Hour, receiptSteps: true, copies: []orderCopy{{frame: 0}}})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		close(r.abandoned)
	})
	c := &cellRig{r: r, m: r.relays, ctx: ctx, state: s, record: r.run.relay, receipt: cellRoleReceipt(r.stored)}
	m, record := c.m, c.record
	m.framesMu.Lock()
	defer func() {
		m.framesMu.Unlock()
		if s.refused && !s.phase.settled() {
			c.refuse(cellRefusingAcker{orderAcker{relay: r}})
		}
	}()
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
	identity := &relayIdentity{key: cellKey, storedAt: r.stored, phase: s.phase, receipt: s.receipt, role: s.role, nakPending: s.afterNak, refused: s.refused && s.phase.settled()}
	if s.phase != cellU {
		identity.sends, identity.entries = 1, cellClosedEntry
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
		tokens[0].state, tokens[0].entry = published|relayTokenAnswered, cellClosedEntry
	}
	if s.naked {
		tokens[0].state |= relayTokenSettled
	}
	if s.open {
		identity.entries++
		identity.entry = identity.entries
		tokens = append(tokens, &relayToken{name: "E", notice: s.receipt == relayReceiptNone, state: published | relayTokenAnswered, entry: identity.entry})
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

// framed records a new frame of the message, before its publish, whose copy is its first delivery.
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

func (c *cellRig) liveDone(probed bool) {
	frame := &relayFrame{run: c.r.run, acker: orderAcker{relay: c.r}, delivered: 1, streamID: orderStream, streamSeq: orderSeq,
		relay: c.record, identity: c.identity, receipt: c.receipt, probed: probed, noticeReply: "LN",
		whole:  &relayToken{name: "L", state: relayTokenUnsent},
		notice: &relayToken{name: "LN", notice: true, state: relayTokenPublished | relayTokenAnswered, entry: cellClosedEntry}}
	if c.live != nil {
		frame.identity, frame.folded = c.live.identity, c.live.folded
	}
	c.m.framesMu.Lock()
	c.m.frames["L"], c.m.noticeFrames["LN"] = frame, "L"
	if probed {
		c.r.run.probe = frame
	}
	c.m.framesMu.Unlock()
	c.reply("LN", bus.RelayReplyDone, nil)
}

func (c *cellRig) probeSettled() {
	c.liveDone(true)
	c.m.lines.Add()
	go func() {
		defer c.m.lines.Done()
		c.m.settleProbeBeforeRewind(c.ctx, c.r.run)
	}()
}

type cellEvent struct {
	name  string
	apply func(c *cellRig)
	// answersW: the event gives W its first answer; provesW: it publishes W if pending; unseen: it
	// leaves a new published whole token no answer has seen; only: the event covers only the
	// states its rows name; done: it is a done, after whose live answer the in-frame ack runs, so
	// its U cell leaves U; afterDone: it runs after a done, which proved the copy, so it has no U.
	answersW, provesW, unseen, only, done, afterDone bool
	rows                                             []cellRow
}

type cellRow struct {
	from string
	want cellWant
}

// cellWant is a cell: the next state ("" the same), the counts it adds, the receipt mark and the
// role receipt after it ("" the same), whether the event started a role receipt's publish, for a
// forget whether the forgotten token is kept (1) or dropped (-1), for a whole copy too large
// whether the notice's pending mark is set (1) or not (-1), whether the after-nak mark is set (1)
// or not (-1) after it, and whether W joined the open entry.
type cellWant struct {
	next, receipt, role     string
	counts                  orderCounts
	claims, joins           bool
	kept, pending, afterNak int8
}

const cellReason = withheldProjectNotHeld

var cellAck = orderCounts{acks: 1}

// cellReceivedRows are the cells of the session's received through a whole copy's unanswered
// token, which the bare-marked received shares.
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

var cellWithheldReceivedRows = []cellRow{
	{"U", cellWant{next: "S·c", counts: orderCounts{sent: 1, refused: 1, refusal: cellReason}}},
	{"S·c S·c+r S·o S·o-r A·c/unrefused", cellWant{counts: orderCounts{refused: 1, refusal: cellReason}}},
	{"G/done", cellWant{counts: orderCounts{sent: 1, redelivered: 1}}},
	{"G", cellWant{counts: orderCounts{sent: 1}}},
	{"*", cellWant{}},
}

var cellInFrameRows = []cellRow{
	{"S·c D·c D·c-r", cellWant{next: "A·c", counts: cellAck}},
	{"S·c/nak", cellWant{next: "A·c", afterNak: -1, counts: cellAck}},
	{"S·c+r D·c+r", cellWant{next: "A·c", receipt: "closed", counts: cellAck}},
	{"S·o-r D·o", cellWant{next: "A·o", counts: cellAck}},
	{"S·o D·o+r", cellWant{next: "A·o", receipt: "closed", counts: cellAck}},
	{"A·c A·c-r A·o F F·o G/done G", cellWant{counts: cellAck}},
	{"C·c C·o", cellWant{role: "in flight", claims: true}},
	{"C·c/none C·c/sent", cellWant{next: "G", counts: cellAck}},
	{"C·c/flight", cellWant{next: "F", counts: cellAck}},
}

var cellFloorRows = []cellRow{
	{"D·c D·c-r D·c+r D·c/seen A·c A·c-r A·c/seen C·c/none C·c/flight C·c/sent F F·o", cellWant{next: "G"}},
	{"C·c C·o", cellWant{next: "G", claims: true}},
	{"*", cellWant{}},
}

var cellProvenRows = []cellRow{
	{"U", cellWant{next: "S·c", counts: orderCounts{sent: 1, inProgress: 1}}},
	{"G", cellWant{next: "S·c", counts: orderCounts{sent: 1, inProgress: 1}}},
	{"*", cellWant{counts: orderCounts{sent: 1, redelivered: 1, inProgress: 1}}},
}

var cellSessionNakRows = []cellRow{
	{"U", cellWant{next: "S·c", counts: orderCounts{sent: 1, nak: 1}}},
	{"G/done", cellWant{counts: orderCounts{sent: 1, redelivered: 1, nak: 1, consumerNaks: 1}}},
	{"G", cellWant{counts: orderCounts{sent: 1, nak: 1, consumerNaks: 1}}},
	{"*", cellWant{counts: orderCounts{nak: 1}}},
}

// cellNothing is the one row of the answers and actions that move nothing: no state moves and
// nothing counts.
var cellNothing = []cellRow{{"*", cellWant{}}}

// cellEvents holds the table's cells, written from its rows, event by event. A row's states share
// its cell; "*" covers each state no other row of the event names.
var cellEvents = []cellEvent{
	{name: "E1 copy framed", apply: func(c *cellRig) { c.framed() }, rows: []cellRow{
		{"G/done", cellWant{}},
		{"G", cellWant{next: "U"}},
		{"S·c/nak", cellWant{afterNak: -1}},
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
	}, rows: cellProvenRows},
	{name: "E2c publish result, failure", apply: func(c *cellRig) { c.m.framePublishFailed(c.framed()) }, rows: []cellRow{
		{"G", cellWant{next: "U"}},
		{"*", cellWant{}},
	}},
	{name: "E2d publish result, failure after an answer", unseen: true, apply: func(c *cellRig) {
		frame := c.framed()
		c.reply("F2", bus.RelayReplyProgress, nil)
		c.m.framePublishFailed(frame)
	}, rows: cellProvenRows},
	{name: "E2e publish result, the whole copy too large", apply: func(c *cellRig) {
		c.m.noticeReply(c.r.run, c.framed())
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
		{"S·o/seen D·o/seen A·o/seen C·o/seen F·o/seen", cellWant{joins: true}},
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
	{name: "E5w done, a whole copy", answersW: true, provesW: true, done: true, apply: func(c *cellRig) { c.reply("W", bus.RelayReplyDone, nil) }, rows: []cellRow{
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
	{name: "E5n done, a notice", done: true, apply: func(c *cellRig) { c.reply("N", bus.RelayReplyDone, nil) }, rows: []cellRow{
		{"U", cellWant{next: "D·c", counts: orderCounts{sent: 1, refused: 1, refusal: refusalTooLarge}}},
		{"S·c S·o-r", cellWant{next: "D·c", counts: orderCounts{refused: 1, refusal: refusalTooLarge}}},
		{"S·c+r S·o", cellWant{next: "D·c", receipt: "closed", counts: orderCounts{refused: 1, refusal: refusalTooLarge}}},
		{"D·c D·c-r A·c A·c-r C·c C·c/none C·c/flight C·c/sent F", cellWant{}},
		{"A·c/unrefused", cellWant{counts: orderCounts{refused: 1, refusal: refusalTooLarge}}},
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
		{"S·c/naked", cellWant{afterNak: -1}},
		{"G/done", cellWant{counts: orderCounts{sent: 1, redelivered: 1, nak: 1, consumerNaks: 1}}},
		{"G", cellWant{counts: orderCounts{sent: 1, nak: 1, consumerNaks: 1}}},
		{"*", cellWant{counts: orderCounts{nak: 1}}},
	}},
	{name: "E6 nak through a token not of the open entry", only: true, apply: func(c *cellRig) { c.reply("W", bus.RelayReplyNak, nil) }, rows: []cellRow{
		{"S·o S·o-r D·o D·o+r A·o C·o F·o S·o/seen D·o/seen A·o/seen C·o/seen F·o/seen", cellWant{counts: orderCounts{nak: 1}}},
	}},
	{name: "E7a the edge's withheld done", provesW: true, done: true, apply: func(c *cellRig) { c.reply("W", bus.RelayReplyDone, withheldHeader(cellReason)) }, rows: []cellRow{
		{"U", cellWant{next: "D·c", counts: orderCounts{sent: 1, refused: 1, refusal: cellReason}}},
		{"S·c", cellWant{next: "D·c", counts: orderCounts{refused: 1, refusal: cellReason}}},
		{"S·c+r", cellWant{next: "D·c", receipt: "closed", counts: orderCounts{refused: 1, refusal: cellReason}}},
		{"S·o", cellWant{next: "D·o", receipt: "closed", counts: orderCounts{refused: 1, refusal: cellReason}}},
		{"S·o-r", cellWant{next: "D·o", counts: orderCounts{refused: 1, refusal: cellReason}}},
		{"D·o+r", cellWant{receipt: "closed"}},
		{"A·c/unrefused", cellWant{counts: orderCounts{refused: 1, refusal: cellReason}}},
		{"G/done", cellWant{counts: orderCounts{sent: 1, redelivered: 1, acks: 1}}},
		{"G", cellWant{counts: orderCounts{sent: 1, acks: 1}}},
		{"*", cellWant{}},
	}},
	{name: "E7b the edge's withheld done to a notice", done: true, apply: func(c *cellRig) { c.reply("N", bus.RelayReplyDone, withheldHeader(cellReason)) }, rows: []cellRow{
		{"U", cellWant{next: "D·c", counts: orderCounts{sent: 1, refused: 1, refusal: refusalTooLarge}}},
		{"S·c", cellWant{next: "D·c", counts: orderCounts{refused: 1, refusal: refusalTooLarge}}},
		{"S·c+r", cellWant{next: "D·c", receipt: "closed", counts: orderCounts{refused: 1, refusal: refusalTooLarge}}},
		{"S·o", cellWant{next: "D·o", receipt: "closed", counts: orderCounts{refused: 1, refusal: refusalTooLarge}}},
		{"S·o-r", cellWant{next: "D·o", counts: orderCounts{refused: 1, refusal: refusalTooLarge}}},
		{"D·o+r", cellWant{receipt: "closed"}},
		{"A·c/unrefused", cellWant{counts: orderCounts{refused: 1, refusal: refusalTooLarge}}},
		{"G/done", cellWant{counts: orderCounts{sent: 1, redelivered: 1, acks: 1}}},
		{"G", cellWant{counts: orderCounts{sent: 1, acks: 1}}},
		{"*", cellWant{}},
	}},
	{name: "E7c the edge's withheld nak", provesW: true, apply: func(c *cellRig) { c.reply("W", bus.RelayReplyNak, withheldHeader(cellReason)) }, rows: []cellRow{
		{"U", cellWant{next: "S·c", counts: orderCounts{sent: 1, refused: 1, refusal: cellReason}}},
		{"S·c S·c+r S·o S·o-r A·c/unrefused", cellWant{counts: orderCounts{refused: 1, refusal: cellReason}}},
		{"G/done", cellWant{counts: orderCounts{sent: 1, redelivered: 1, consumerNaks: 1}}},
		{"G", cellWant{counts: orderCounts{sent: 1, consumerNaks: 1}}},
		{"*", cellWant{}},
	}},
	{name: "E7d the bare-marked nak", provesW: true, apply: func(c *cellRig) { c.reply("W", bus.RelayReplyNak, markedHeader()) }, rows: cellSessionNakRows},
	{name: "E7d the edge's withheld nak to a notice", apply: func(c *cellRig) { c.reply("N", bus.RelayReplyNak, withheldHeader(cellReason)) }, rows: cellSessionNakRows},
	{name: "E7e the bare-marked received", answersW: true, provesW: true, apply: func(c *cellRig) { c.reply("W", bus.RelayReplyReceived, markedHeader()) }, rows: cellReceivedRows},
	{name: "E7f the edge's withheld received", provesW: true, apply: func(c *cellRig) { c.reply("W", bus.RelayReplyReceived, withheldHeader(cellReason)) }, rows: cellWithheldReceivedRows},
	{name: "E7f the edge's withheld received to a notice", apply: func(c *cellRig) { c.reply("N", bus.RelayReplyReceived, withheldHeader(cellReason)) }, rows: cellWithheldReceivedRows},
	{name: "E17 the client's refused class", apply: func(c *cellRig) { c.reply("W", relayRefusedClassPrefix+"busy", nil) }, rows: cellNothing},
	{name: "E17 the client's refusal summary", apply: func(c *cellRig) { c.reply("W", relayRefusalSummaryPrefix+"taken:10:5:1:busy", nil) }, rows: cellNothing},
	{name: "E17 an answer naming another session", apply: func(c *cellRig) {
		c.m.onReply(&natsgo.Msg{Subject: c.m.replyPrefix + "ses_other.W", Data: []byte(bus.RelayReplyDone)})
	}, rows: cellNothing},
	{name: "E8 in-frame ack", afterDone: true, apply: func(c *cellRig) { c.liveDone(false) }, rows: cellInFrameRows},
	{name: "E8 in-frame ack, the probe's settlement", afterDone: true, apply: (*cellRig).probeSettled, rows: cellInFrameRows},
	{name: "E9 out-of-band ack", apply: func(c *cellRig) { c.ackAbsentCopy(orderAcker{relay: c.r}) }, rows: []cellRow{
		{"U S·c D·c D·c-r", cellWant{next: "A·c", counts: cellAck}},
		{"S·c/nak", cellWant{next: "A·c", afterNak: -1, counts: cellAck}},
		{"S·c+r D·c+r", cellWant{next: "A·c", receipt: "closed", counts: cellAck}},
		{"S·o-r D·o", cellWant{next: "A·o", counts: cellAck}},
		{"S·o D·o+r", cellWant{next: "A·o", receipt: "closed", counts: cellAck}},
		{"C·c", cellWant{next: "F", role: "in flight", claims: true, counts: cellAck}},
		{"C·o", cellWant{next: "F·o", role: "in flight", claims: true, counts: cellAck}},
		{"C·c/none C·c/sent", cellWant{next: "G", counts: cellAck}},
		{"C·c/flight", cellWant{next: "F", counts: cellAck}},
		{"*", cellWant{counts: cellAck}},
	}},
	{name: "E9 out-of-band ack, its Ack() failed", apply: func(c *cellRig) { c.ackAbsentCopy(cellRefusingAcker{orderAcker{relay: c.r}}) }, rows: []cellRow{
		{"S·c/nak", cellWant{afterNak: 1}},
		{"*", cellWant{}},
	}},
	{name: "E10 refuse, its ack sent", apply: func(c *cellRig) { c.refuse(orderAcker{relay: c.r}) }, rows: []cellRow{
		{"U S·c", cellWant{next: "A·c", counts: orderCounts{refused: 1, refusal: cellReason, acks: 1}}},
		{"S·c/nak", cellWant{next: "A·c", afterNak: -1, counts: orderCounts{refused: 1, refusal: cellReason, acks: 1}}},
		{"S·c+r", cellWant{next: "A·c", receipt: "closed", counts: orderCounts{refused: 1, refusal: cellReason, acks: 1}}},
		{"S·o", cellWant{next: "A·o", receipt: "closed", counts: orderCounts{refused: 1, refusal: cellReason, acks: 1}}},
		{"S·o-r", cellWant{next: "A·o", counts: orderCounts{refused: 1, refusal: cellReason, acks: 1}}},
		{"U/refused S·c/refused D·c D·c-r", cellWant{next: "A·c", counts: cellAck}},
		{"S·o/refused D·o+r", cellWant{next: "A·o", receipt: "closed", counts: cellAck}},
		{"D·c+r", cellWant{next: "A·c", receipt: "closed", counts: cellAck}},
		{"D·o", cellWant{next: "A·o", counts: cellAck}},
		{"C·c", cellWant{next: "F", role: "in flight", claims: true, counts: cellAck}},
		{"C·o", cellWant{next: "F·o", role: "in flight", claims: true, counts: cellAck}},
		{"C·c/none C·c/sent", cellWant{next: "G", counts: cellAck}},
		{"C·c/flight", cellWant{next: "F", counts: cellAck}},
		{"G", cellWant{next: "A·c", counts: orderCounts{refused: 1, refusal: cellReason, acks: 1}}},
		{"A·c/unrefused", cellWant{counts: cellAck}},
		{"*", cellWant{counts: cellAck}},
	}},
	{name: "E10 refuse, its ack failed", apply: func(c *cellRig) { c.refuse(cellRefusingAcker{orderAcker{relay: c.r}}) }, rows: []cellRow{
		{"U S·c S·c+r S·o S·o-r", cellWant{counts: orderCounts{refused: 1, refusal: cellReason}}},
		{"S·c/nak", cellWant{afterNak: 1, counts: orderCounts{refused: 1, refusal: cellReason}}},
		{"G", cellWant{next: "U", counts: orderCounts{refused: 1, refusal: cellReason}}},
		{"U/refused S·c/refused S·o/refused D·c+r A·c/unrefused", cellWant{}},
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
	{name: "E14b removal, below the first sequence", apply: (*cellRig).sweep, rows: []cellRow{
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
	{name: "E15 floor read, the start floor", apply: (*cellRig).floor, rows: cellFloorRows},
	{name: "E15 floor read, the start floor of another stream", apply: func(c *cellRig) {
		c.m.relayStarted(c.r.run, bus.SessionConsumerStart{StreamID: "stream-other", CreatedAt: c.r.created})
	}, rows: cellFloorRows},
	{name: "E15 floor read, the pending floor", apply: func(c *cellRig) {
		c.m.floorOffered(c.r.run, relayConsumerFloor{streamID: orderStream, created: c.r.created, ackFloor: orderSeq, delivered: orderSeq})
		c.m.framesMu.Lock()
		c.m.floorPassedLocked(c.record, relayIdentityKey{streamID: orderStream, seq: orderSeq + 1})
		c.m.framesMu.Unlock()
	}, rows: cellFloorRows},
	{name: "E16 relay end", apply: (*cellRig).end, rows: []cellRow{
		{"U S·c S·o-r", cellWant{next: "G", counts: orderCounts{refused: 1, refusal: refusalTooLarge}}},
		{"S·c+r S·o", cellWant{next: "G", counts: orderCounts{refused: 1, refusal: refusalTooLarge, openReceiptsTotal: 1}}},
		{"D·o+r D·c+r S·o/refused", cellWant{next: "G", counts: orderCounts{openReceiptsTotal: 1}}},
		{"U/refused S·c/refused", cellWant{next: "G"}},
		{"G/done G", cellWant{}},
		{"*", cellWant{next: "G"}},
	}},
}

func (c *cellRig) refuse(acker bus.SessionAcker) {
	msg := bus.SessionMessage{StreamSeq: orderSeq, Delivered: 2, StoredAt: c.r.stored, SessionAcker: acker}
	c.m.refuse(c.r.run, orderStream, msg, cellReason, c.m.acknowledgeWithheld(orderSessionID, orderStream, msg, cellReason))
}

func (c *cellRig) ackAbsentCopy(acker bus.SessionAcker) {
	msg := bus.SessionMessage{StreamSeq: orderSeq, Delivered: 2, StoredAt: c.r.stored, SessionAcker: acker}
	if c.m.acknowledgeWithheld(orderSessionID, orderStream, msg, "ci_copy_absent") {
		c.m.acknowledgedOf(c.r.run, orderStream, orderSeq)
	}
}

func (c *cellRig) sweep() { c.m.presenceSweep(orderStream, orderSeq+1) }

func (c *cellRig) floor() {
	c.m.relayStarted(c.r.run, bus.SessionConsumerStart{StreamID: orderStream, CreatedAt: c.r.created, LastSeq: orderSeq, AckFloor: orderSeq})
}

func (c *cellRig) end() {
	c.m.framesMu.Lock()
	c.r.run.returned = true
	c.m.framesMu.Unlock()
	c.m.endRelayOf(c.r.run, relayCancelNotOurs)
}

// forget forgets a live frame of the message: for a held message a new frame whose published
// token no answer has seen, for G its live frame.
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
	if want.afterNak != 0 && identity.nakPending != (want.afterNak > 0) {
		wrong = append(wrong, fmt.Sprintf("the after-nak mark set: %t, want %t", identity.nakPending, want.afterNak > 0))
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
// cell's counts, receipt mark, role receipt, after-nak mark, consumer answers, owed reading and
// floor reading. The cells are written from the table, not read from the relay. The in-frame ack
// answers, through onReply or the probe's settlement, a live frame's done that counts nothing; the
// out-of-band ack and the refuse acknowledge a withheld copy, and a failed Ack() changes nothing.
// The builder refuses every state the table says cannot occur. Controls: an Ack transition that
// does not settle leaves the U, S and D cells of the three acks in their phase; a nak through any
// token that closes the open entry fails the nak through a token not of that entry; a live done
// that always acknowledges fails the in-frame ack from C.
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
			case !state.optional && !event.only && !(event.afterDone && state.name == "U"):
				t.Fatalf("%s has no cell for %s", event.name, state.name)
			}
		}
		if want, ok := cells["U"]; event.done && ok && want.next == "" {
			t.Errorf("%s leaves U, so E8 from U, which the table says cannot occur, would be reachable", event.name)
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
}

// Each state the table rules out as one that cannot occur is one the cell builder refuses to make.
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
		{phase: cellU, seen: true},
		{gone: true, naked: true},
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

// A role receipt's publish result reads its message as it stands at the result: claimed in a
// frame's answer while the message is completed and not acknowledged (C), acknowledged when the
// result comes (F), whether another path acknowledged it while the publish ran or the claim came
// after the acknowledgement with no frame to answer, or dropped while it ran by a floor, a removal
// or the relay's end (G, claimed in a frame's answer or not). Each cell gives the count, the next
// state and the consumer's answer; a stored result whose Ack() fails leaves the message completed
// with its receipt sent. Controls: a result that reads the message as it stood at the claim naks
// the frame of a message acknowledged meanwhile; an Ack transition taken whatever Ack() returned
// leaves no completed message after the failed Ack().
func TestARoleReceiptsResultReadsItsMessageAtTheResult(t *testing.T) {
	t.Parallel()
	refused := fmt.Errorf("the receipt store refused it: %w", bus.ErrRefused)
	unstored, last := errOrderReceiptUnstored, uint64(relayReceiptDeliveries)
	drops := map[string]func(c *cellRig){"a floor": (*cellRig).floor, "a removal": (*cellRig).sweep, "the relay's end": (*cellRig).end}
	for _, row := range []struct {
		column     string
		inFrame    bool
		drop       string
		ackFails   bool
		delivered  uint64
		result     error
		next, role string
		counts     orderCounts
	}{
		{"C", true, "", false, 1, nil, "G", "", orderCounts{roleReceipts: 1, acks: 1}},
		{"C", true, "", true, 1, nil, "C·c", "sent", orderCounts{roleReceipts: 1}},
		{"C", true, "", false, 1, refused, "G", "", orderCounts{receiptsRefused: 1, acks: 1}},
		{"C", true, "", false, 1, unstored, "C·c", "owed", orderCounts{consumerNaks: 1}},
		{"C", true, "", false, last, unstored, "G", "", orderCounts{receiptsNotStored: 1, acks: 1}},
		{"F", false, "", false, 1, nil, "G", "", orderCounts{roleReceipts: 1}},
		{"F", false, "", false, 1, refused, "G", "", orderCounts{receiptsRefused: 1}},
		{"F", false, "", false, 1, unstored, "G", "", orderCounts{receiptsNotStored: 1}},
		{"F", false, "", false, last, unstored, "G", "", orderCounts{receiptsNotStored: 1}},
		{"F", true, "", false, 1, nil, "G", "", orderCounts{roleReceipts: 1}},
		{"F", true, "", false, 1, unstored, "G", "", orderCounts{receiptsNotStored: 1}},
		{"G", true, "a floor", false, 1, nil, "G", "", orderCounts{roleReceipts: 1, acks: 1}},
		{"G", true, "a removal", false, 1, refused, "G", "", orderCounts{receiptsRefused: 1, acks: 1}},
		{"G", true, "a floor", false, 1, unstored, "G", "", orderCounts{consumerNaks: 1}},
		{"G", true, "a removal", false, 1, unstored, "G", "", orderCounts{consumerNaks: 1}},
		{"G", true, "the relay's end", false, 1, unstored, "G", "", orderCounts{consumerNaks: 1}},
		{"G", true, "the relay's end", false, last, unstored, "G", "", orderCounts{receiptsNotStored: 1, acks: 1}},
		{"G", false, "the relay's end", false, 1, nil, "G", "", orderCounts{roleReceipts: 1}},
		{"G", false, "a floor", false, 1, refused, "G", "", orderCounts{receiptsRefused: 1}},
		{"G", false, "a removal", false, 1, unstored, "G", "", orderCounts{receiptsNotStored: 1}},
	} {
		name := fmt.Sprintf("%s, claimed in a frame's answer %t, dropped by %q, its Ack() failing %t, at delivery %d: %v",
			row.column, row.inFrame, row.drop, row.ackFails, row.delivered, row.result)
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			phase := cellC
			if row.column == "F" || !row.inFrame {
				phase = cellF
			}
			c := newCellRig(t, cellState{phase: phase, receipt: relayReceiptClosed, role: relayRoleInFlight})
			m := c.m
			var frame *relayFrame
			if row.inFrame {
				var acker bus.SessionAcker = orderAcker{relay: c.r}
				if row.ackFails {
					acker = cellRefusingAcker{orderAcker{relay: c.r}}
				}
				frame = &relayFrame{run: c.r.run, acker: acker, delivered: row.delivered, streamID: orderStream, streamSeq: orderSeq,
					relay: c.record, identity: c.identity, receipt: c.receipt, whole: &relayToken{name: "L", state: relayTokenPublished | relayTokenAnswered}}
			}
			c.receipt.delivered = row.delivered
			before := cellCounted(c.r.counts())
			m.lines.Add()
			go func() {
				defer m.lines.Done()
				m.settleOwedReceipt(context.Background(), orderSessionID, c.record, c.identity, c.receipt, frame)
			}()
			call := testwait.Receive(t, "the role receipt's publish", c.r.receiptCalls)
			if drop := drops[row.drop]; drop != nil {
				drop(c)
			}
			call.result <- row.result
			testwait.Until(t, "the role receipt's publish result", func() (int32, bool) {
				held := c.r.held.Load()
				return held, held == 0
			})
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
