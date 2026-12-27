package main

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

var errOrderReceiptRefused = fmt.Errorf("the receipt store refused it: %w", bus.ErrRefused)

func (c *cellRig) claimingFrame(acker bus.SessionAcker, delivered uint64) *relayFrame {
	return &relayFrame{run: c.r.run, acker: acker, delivered: delivered, streamID: orderStream, streamSeq: orderSeq,
		relay: c.record, identity: c.identity, receipt: c.receipt, whole: &relayToken{name: "L", state: relayTokenPublished | relayTokenAnswered}}
}

func (c *cellRig) sendReceipt(frame *relayFrame) {
	c.m.lines.Add()
	go func() {
		defer c.m.lines.Done()
		c.m.settleOwedReceipt(context.Background(), orderSessionID, c.record, c.identity, c.receipt, frame)
	}()
}

func (c *cellRig) answerReceipt(t *testing.T, result error, meanwhile func(*cellRig)) {
	t.Helper()
	call := testwait.Receive(t, "the role receipt's publish", c.r.receiptCalls)
	if meanwhile != nil {
		meanwhile(c)
	}
	call.result <- result
	testwait.Until(t, "the role receipt's publish result", func() (int32, bool) {
		held := c.r.held.Load()
		return held, held == 0
	})
}

type receiptDrop struct {
	name  string
	apply func(*cellRig)
}

func (d receiptDrop) then(next receiptDrop) receiptDrop {
	return receiptDrop{d.name + ", then " + next.name, func(c *cellRig) {
		d.apply(c)
		next.apply(c)
	}}
}

// A role receipt result must use its message's current state after acknowledgement or removal,
// and a failed consumer acknowledgement must leave the completed message held.
func TestARoleReceiptsResultReadsItsMessageAtTheResult(t *testing.T) {
	t.Parallel()
	unstored, last := errOrderReceiptUnstored, uint64(relayReceiptDeliveries)
	var (
		none    = receiptDrop{name: "nothing"}
		floor   = receiptDrop{"a floor", (*cellRig).floor}
		removal = receiptDrop{"a removal", (*cellRig).sweep}
		end     = receiptDrop{"the relay's end", (*cellRig).end}
		acked   = receiptDrop{"another copy's Ack()", func(c *cellRig) {
			c.m.framesMu.Lock()
			defer c.m.framesMu.Unlock()
			c.m.acknowledgedLocked(c.record, c.identity)
		}}
		queued = receiptDrop{"a queued copy's done", func(c *cellRig) {
			c.m.framePublished(c.framed(), true)
			c.reply("F2", bus.RelayReplyDone, nil)
		}}
		retired  = receiptDrop{"a read of another stream", func(c *cellRig) { c.m.presenceSweep("stream-replacing", 1, c.m.presenceReadStarts()) }}
		withheld = receiptDrop{"a copy the relay withholds", func(c *cellRig) { c.refuse(orderAcker{relay: c.r}) }}
		absent   = receiptDrop{"an absent CI copy", func(c *cellRig) { c.ackAbsentCopy(orderAcker{relay: c.r}) }}
	)
	type resultRow struct {
		column     string
		inFrame    bool
		drop       receiptDrop
		ackFails   bool
		delivered  uint64
		result     error
		next, role string
		counts     orderCounts
	}
	rows := []resultRow{
		{"C", true, none, false, 1, nil, "G", "", orderCounts{roleReceipts: 1, acks: 1}},
		{"C", true, none, true, 1, nil, "C·c", "sent", orderCounts{roleReceipts: 1}},
		{"C", true, none, false, 1, errOrderReceiptRefused, "G", "", orderCounts{receiptsRefused: 1, acks: 1}},
		{"C", true, none, false, 1, unstored, "C·c", "owed", orderCounts{consumerNaks: 1}},
		{"C", true, none, false, last, unstored, "G", "", orderCounts{receiptsNotStored: 1, acks: 1}},
		{"F", false, none, false, 1, nil, "G", "", orderCounts{roleReceipts: 1}},
		{"F", false, none, false, 1, errOrderReceiptRefused, "G", "", orderCounts{receiptsRefused: 1}},
		{"F", false, none, false, 1, unstored, "G", "", orderCounts{receiptsNotStored: 1}},
		{"F", false, none, false, last, unstored, "G", "", orderCounts{receiptsNotStored: 1}},
		{"F", true, none, false, 1, nil, "G", "", orderCounts{roleReceipts: 1}},
		{"F", true, none, false, 1, unstored, "G", "", orderCounts{receiptsNotStored: 1}},
		{"G", false, end, false, 1, nil, "G", "", orderCounts{roleReceipts: 1}},
		{"G", false, floor, false, 1, errOrderReceiptRefused, "G", "", orderCounts{receiptsRefused: 1}},
		{"G", false, removal, false, 1, unstored, "G", "", orderCounts{receiptsNotStored: 1}},
	}
	for _, group := range []struct {
		column string
		drops  []receiptDrop
		drop   orderCounts
		answer int
		retry  bool
	}{
		{"F", []receiptDrop{floor, removal, retired, end}, orderCounts{}, 0, false},
		{"G", []receiptDrop{floor.then(acked), removal.then(acked), end.then(acked)}, orderCounts{}, 0, false},
		{"G", []receiptDrop{removal.then(queued), retired.then(queued)}, orderCounts{sent: 1, redelivered: 1, acks: 1}, 0, false},
		{"G", []receiptDrop{removal.then(withheld), removal.then(absent)}, orderCounts{acks: 1}, 0, false},
		{"G", []receiptDrop{floor, removal, retired, floor.then(end), removal.then(end)}, orderCounts{}, 1, false},
		{"G", []receiptDrop{end}, orderCounts{}, 1, true},
	} {
		for _, drop := range group.drops {
			for _, result := range []struct {
				delivered uint64
				err       error
				count     func(*orderCounts)
			}{
				{1, nil, func(c *orderCounts) { c.roleReceipts++ }},
				{1, errOrderReceiptRefused, func(c *orderCounts) { c.receiptsRefused++ }},
				{1, unstored, func(c *orderCounts) { c.receiptsNotStored++ }},
				{last, unstored, func(c *orderCounts) { c.receiptsNotStored++ }},
			} {
				counts := group.drop
				if group.retry && result.err == unstored && result.delivered < last {
					counts.consumerNaks++
				} else {
					result.count(&counts)
					counts.acks += group.answer
				}
				role := "sent"
				if counts.consumerNaks > 0 {
					role = "owed"
				}
				rows = append(rows, resultRow{group.column, true, drop, false, result.delivered, result.err, "G", role, counts})
			}
		}
	}
	for _, row := range rows {
		name := fmt.Sprintf("%s, claimed in a frame's answer %t, dropped by %s, its Ack() failing %t, at delivery %d: %v",
			row.column, row.inFrame, row.drop.name, row.ackFails, row.delivered, row.result)
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			phase := cellC
			if row.column == "F" || !row.inFrame {
				phase = cellF
			}
			c := newCellRig(t, cellState{phase: phase, receipt: relayReceiptClosed, role: relayRoleInFlight})
			var frame *relayFrame
			if row.inFrame {
				var acker bus.SessionAcker = orderAcker{relay: c.r}
				if row.ackFails {
					acker = cellRefusingAcker{orderAcker{relay: c.r}}
				}
				frame = c.claimingFrame(acker, row.delivered)
			}
			c.receipt.delivered = row.delivered
			before := cellCounted(c.r.counts())
			c.sendReceipt(frame)
			c.answerReceipt(t, row.result, row.drop.apply)
			c.r.quiet()
			if got := c.cellNow(); got != row.next {
				t.Errorf("E11 %s: next %s, want %s", name, got, row.next)
			}
			if got := cellDelta(before, cellCounted(c.r.counts())); got != row.counts {
				t.Errorf("E11 %s: counts %+v, want %+v", name, got, row.counts)
			}
			c.m.framesMu.Lock()
			role, detached := cellRoleNames[c.identity.role], c.record.receipting[cellKey] != nil
			c.m.framesMu.Unlock()
			if row.role != "" && role != row.role {
				t.Errorf("E11 %s: role receipt %s, want %s", name, role, row.role)
			}
			if want := row.next == "G" && role == "owed"; detached != want {
				t.Errorf("E11 %s: with its role receipt %s, the dropped message is still found by its sequence: %t, want %t", name, role, detached, want)
			}
		})
	}
}

type cellHeldAcker struct {
	bus.SessionAcker
	entered, release chan struct{}
}

func (a cellHeldAcker) Ack() error {
	close(a.entered)
	<-a.release
	return a.SessionAcker.Ack()
}

func TestALateAcknowledgementSendsTheReceiptAFailedWriteLeftOwed(t *testing.T) {
	t.Parallel()
	for _, end := range []struct {
		name          string
		during, after func(*cellRig)
	}{
		{"the relay's end during the publish", (*cellRig).end, nil},
		{"the relay's end after the result", nil, (*cellRig).end},
		{"no drop", nil, nil},
	} {
		for _, row := range []struct {
			result error
			counts orderCounts
		}{
			{nil, orderCounts{sent: 1, redelivered: 1, consumerNaks: 1, acks: 1, roleReceipts: 1}},
			{errOrderReceiptRefused, orderCounts{sent: 1, redelivered: 1, consumerNaks: 1, acks: 1, receiptsRefused: 1}},
			{errOrderReceiptUnstored, orderCounts{sent: 1, redelivered: 1, consumerNaks: 1, acks: 1, receiptsNotStored: 1}},
			{errCellAck, orderCounts{sent: 1, redelivered: 1, consumerNaks: 1}},
		} {
			t.Run(fmt.Sprintf("%s, then %v", end.name, row.result), func(t *testing.T) {
				t.Parallel()
				c := newCellRig(t, cellState{phase: cellC, receipt: relayReceiptClosed, role: relayRoleInFlight})
				before := cellCounted(c.r.counts())
				acker := cellHeldAcker{orderAcker{relay: c.r}, make(chan struct{}), make(chan struct{})}
				if row.result == errCellAck {
					acker.SessionAcker = cellRefusingAcker{orderAcker{relay: c.r}}
				}
				release := sync.OnceFunc(func() { close(acker.release) })
				defer release()
				second := c.framed()
				second.acker = acker
				c.m.framePublished(second, true)
				c.sendReceipt(c.claimingFrame(orderAcker{relay: c.r}, 1))
				answered := make(chan struct{})
				go func() {
					defer close(answered)
					c.reply("F2", bus.RelayReplyDone, nil)
				}()
				testwait.Receive(t, "the second copy's Ack()", acker.entered)
				c.answerReceipt(t, errOrderReceiptUnstored, end.during)
				testwait.Until(t, "the first copy's nak", func() (int32, bool) {
					naks := c.r.naks.Load()
					return naks, naks == 1
				})
				if end.after != nil {
					end.after(c)
				}
				if pending := c.m.lines.pending(); pending == 0 {
					t.Error("a shutdown's wait for the relays' work would end with an Ack() still out, and lose the receipt it then sends")
				}
				release()
				if row.result != errCellAck {
					c.answerReceipt(t, row.result, nil)
				}
				testwait.Receive(t, "the second copy's reply to end", answered)
				c.r.quiet()
				if got := cellDelta(before, cellCounted(c.r.counts())); got != row.counts {
					t.Errorf("counts %+v, want %+v", got, row.counts)
				}
			})
		}
	}
}

func TestAnAcknowledgementNamedBySequenceFindsAReceiptLeftOwedAtTheRelaysEnd(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		during, after func(*cellRig)
	}{
		{"the relay's end before the result", (*cellRig).end, nil},
		{"the relay's end after the result", nil, (*cellRig).end},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newCellRig(t, cellState{phase: cellC, receipt: relayReceiptClosed, role: relayRoleInFlight})
			before := cellCounted(c.r.counts())
			c.sendReceipt(c.claimingFrame(orderAcker{relay: c.r}, 1))
			c.answerReceipt(t, errOrderReceiptUnstored, row.during)
			c.r.quiet()
			if row.after != nil {
				row.after(c)
			}
			c.m.acknowledged(c.m.messageHeld(c.r.run, orderStream, orderSeq))
			c.answerReceipt(t, nil, nil)
			c.r.quiet()
			if got, want := cellDelta(before, cellCounted(c.r.counts())), (orderCounts{consumerNaks: 1, roleReceipts: 1}); got != want {
				t.Errorf("counts %+v, want %+v", got, want)
			}
		})
	}
}

func TestAStaleSweepLeavesTheRelaysStreamItsRetryAndItsDoneSequences(t *testing.T) {
	t.Parallel()
	c := newCellRig(t, cellState{phase: cellC, receipt: relayReceiptClosed, role: relayRoleInFlight})
	before := cellCounted(c.r.counts())
	c.sendReceipt(c.claimingFrame(orderAcker{relay: c.r}, 1))
	c.answerReceipt(t, errOrderReceiptUnstored, (*cellRig).staleSweep)
	c.r.quiet()
	if got, want := cellDelta(before, cellCounted(c.r.counts())), (orderCounts{consumerNaks: 1}); got != want || c.cellNow() != "C·c" {
		t.Fatalf("after the failed write: state %s, counts %+v, want C·c and %+v", c.cellNow(), got, want)
	}
	c.m.framesMu.Lock()
	kept := c.record.done[orderStream] != nil && c.record.done[orderStream].contains(orderSeq)
	c.m.framesMu.Unlock()
	if !kept {
		t.Error("the sweep dropped the done sequences of the stream the relay is on")
	}
	c.m.framePublished(c.framed(), true)
	c.reply("F2", bus.RelayReplyDone, nil)
	c.answerReceipt(t, nil, nil)
	c.r.quiet()
	want := orderCounts{sent: 1, redelivered: 1, consumerNaks: 1, acks: 1, roleReceipts: 1}
	if got := cellDelta(before, cellCounted(c.r.counts())); got != want || c.cellNow() != "G" {
		t.Errorf("after the next copy's done: state %s, counts %+v, want G and %+v", c.cellNow(), got, want)
	}
}
