package main

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"weak"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

func (c *cellRig) answerReceipt(t testing.TB, result error, meanwhile func(*cellRig)) {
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
		retired  = receiptDrop{"a read of another stream", (*cellRig).retire}
		withheld = receiptDrop{"a copy the relay withholds", func(c *cellRig) { c.refuse(orderAcker{relay: c.r}) }}
		replaced = receiptDrop{"the relay's end, its stream replaced before it finished", func(c *cellRig) {
			c.m.framesMu.Lock()
			c.record.streamRetired = true
			c.m.framesMu.Unlock()
			c.end()
		}}
		left = receiptDrop{"the relay's end, on another stream since before it finished", func(c *cellRig) {
			c.m.framesMu.Lock()
			c.record.stream = "stream-other"
			c.m.framesMu.Unlock()
			c.end()
		}}
		foldedLate = receiptDrop{"the relay's end, then a folded copy's Ack()", func(c *cellRig) {
			folded := c.framed()
			c.m.framePublished(folded, true)
			c.end()
			c.m.ackFrame(folded)
		}}
		absent = receiptDrop{"an absent CI copy", func(c *cellRig) { c.ackAbsentCopy(orderAcker{relay: c.r}) }}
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
		{"G", []receiptDrop{floor.then(foldedLate), removal.then(foldedLate)}, orderCounts{sent: 1, redelivered: 1, acks: 1}, 0, false},
		{"G", []receiptDrop{removal.then(withheld), removal.then(absent)}, orderCounts{acks: 1}, 0, false},
		{"G", []receiptDrop{floor, removal, retired, floor.then(end), removal.then(end), replaced, left}, orderCounts{}, 1, false},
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
			if detached {
				t.Errorf("E11 %s: with its role receipt %s, the dropped message is still found by its sequence after the result", name, role)
			}
		})
	}
}

// An anonymous outbox message names its proved project only in the receipt it owes. A floor claims
// that receipt with no frame, and it must still reach the project's report subject.
func TestAnAnonymousMessagesReceiptClaimedAtAFloorReachesItsProvedProject(t *testing.T) {
	t.Parallel()
	c := newCellRig(t, cellState{phase: cellC, receipt: relayReceiptClosed, role: relayRoleOwed})
	c.receipt.owed.Project, c.receipt.item.SourceSession = "EXAMPLE", ""
	var published []string
	c.m.cfg.publishDeadLetter = func(_ context.Context, topic string, _ contracts.Envelope, msgID string) error {
		published = append(published, topic+" as "+msgID)
		return nil
	}
	before := cellCounted(c.r.counts())
	c.floor()
	if !c.m.lines.wait(testwait.Context(t)) {
		t.Fatal("the floor's receipt did not end")
	}
	if want := []string{bus.LegionReportSubject("EXAMPLE") + " as " + c.receipt.owed.ID}; !slices.Equal(published, want) {
		t.Errorf("the floor published %q, want %q", published, want)
	}
	if got, want := cellDelta(before, cellCounted(c.r.counts())), (orderCounts{roleReceipts: 1}); got != want {
		t.Errorf("the floor counted %+v, want %+v", got, want)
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

func inBubble(t *testing.T, run func(testing.TB, *cellRig)) {
	t.Helper()
	orderWaitDone()
	testwait.Bubble(t, func(t testing.TB) {
		c := newCellRig(t, cellState{phase: cellC, receipt: relayReceiptClosed, role: relayRoleInFlight})
		c.r.wait = nil
		run(t, c)
	})
}

func (c *cellRig) stop() *atomic.Bool {
	c.m.stopChange, c.m.handOverEnd, c.m.cancel = func() {}, func(error) {}, func(error) {}
	c.m.loopDone = make(chan struct{})
	close(c.m.loopDone)
	stopped := &atomic.Bool{}
	go func() {
		c.m.stop(c.ctx)
		stopped.Store(true)
	}()
	return stopped
}

// The listener's stop joins an acknowledgement still before its transition, and the role receipt
// that the transition sends again, to that receipt's counted result.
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
				inBubble(t, func(t testing.TB, c *cellRig) {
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
					go c.reply("F2", bus.RelayReplyDone, nil)
					<-acker.entered
					stopped := c.stop()
					waits := func(what string) {
						t.Helper()
						synctest.Wait()
						if stopped.Load() {
							t.Fatalf("the listener's stop returned with %s", what)
						}
					}
					waits("the first receipt's publish out")
					c.answerReceipt(t, errOrderReceiptUnstored, end.during)
					waits("an Ack() before its transition")
					if naks := c.r.naks.Load(); naks != 1 {
						t.Fatalf("the first copy was naked %d times after its receipt's failed write, want once", naks)
					}
					if end.after != nil {
						end.after(c)
					}
					release()
					if row.result != errCellAck {
						waits("the receipt sent again still out")
						c.answerReceipt(t, row.result, nil)
					}
					synctest.Wait()
					if !stopped.Load() {
						t.Fatal("the listener's stop still waits with no work out")
					}
					if got := cellDelta(before, cellCounted(c.r.counts())); got != row.counts {
						t.Errorf("counts %+v, want %+v", got, row.counts)
					}
					c.m.framesMu.Lock()
					detached := len(c.record.receipting)
					c.m.framesMu.Unlock()
					if detached != 0 {
						t.Errorf("the record still names %d dropped messages after the acknowledgement and every receipt ended, want none", detached)
					}
				})
			})
		}
	}
}

func TestAStopWithNoAcknowledgementOutWaitsForTheReceiptBeingSent(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t testing.TB, c *cellRig) {
		before := cellCounted(c.r.counts())
		c.sendReceipt(c.claimingFrame(orderAcker{relay: c.r}, 1))
		stopped := c.stop()
		synctest.Wait()
		if stopped.Load() {
			t.Fatal("the listener's stop returned with the receipt's publish out")
		}
		c.answerReceipt(t, nil, (*cellRig).end)
		synctest.Wait()
		if got, want := cellDelta(before, cellCounted(c.r.counts())), (orderCounts{acks: 1, roleReceipts: 1}); !stopped.Load() || got != want {
			t.Errorf("the listener's stop returned %t with counts %+v, want true with %+v", stopped.Load(), got, want)
		}
	})
}

func endedRecordOfAReturnedRun(m *sessionRelays, run *relayRun) weak.Pointer[relayRecord] {
	m.relays = map[string]*relayRun{orderSessionID: run}
	record := weak.Make(run.relay)
	m.runExited(run, relayCancelNotOurs)
	return record
}

// A run that ended because its session moved away, and whose session came back before the loop saw
// the move, stays the session's run until a registration. It keeps none of its ended record.
func TestAReturnedRunKeepsNothingOfItsEndedRelay(t *testing.T) {
	t.Parallel()
	c := newCellRig(t, cellState{phase: cellC, receipt: relayReceiptClosed, role: relayRoleOwed})
	m := c.m
	record := endedRecordOfAReturnedRun(m, c.r.run)
	c = nil
	runtime.GC()
	if record.Value() != nil {
		t.Error("the ended relay's record is still reachable, so the receipt it owed and its message stay with it")
	}
	next := &relayRun{sessionID: orderSessionID}
	if started, joined := m.relayFor(orderSessionID, m.relays[orderSessionID], next, relayStartRegistration); joined || started.sessionID != orderSessionID {
		t.Errorf("the session's next run took relay %+v, joined %t, want a relay of its own", started, joined)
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
	kept := c.record.done[orderStream] != nil && c.record.done[orderStream].all.contains(orderSeq)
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
