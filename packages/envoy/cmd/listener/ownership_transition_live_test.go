package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The real self-health tick and pull expiry are both 30 s. This evidence deadline allows two
// whole pull expiries plus scheduling and the local server's replies; it is only a hang guard.
const ownershipEvidenceWait = 65 * time.Second

// A loss followed by a gain before the relay loop drains still ends the lost binding's relays.
// The package rows cover returned runs and repeated callbacks. The executable row holds the loop
// while both real health/rebound callers run, with the relay log on; its per-run request trace is
// checked against an independent core subscription, including an empty renewal and a canceled
// initial request, and its relay log records against the metrics and the trace: each old relay
// ends once naming binding_lost, and the new relay's start carries the rebind's bind id.
func TestOwnershipLossThenGainBeforeLoopDrainEndsTheOldRelay(t *testing.T) {
	t.Parallel()
	t.Run("package timing rows", ownershipTimingRows)
	t.Run("live loss and gain before one drain", ownershipLossBeforeDrain)
}

type ownershipPullEvents struct{ requests chan bus.PullRequest }

func (*ownershipPullEvents) BeforeRequest(context.Context, bus.PullRequest) {}
func (o *ownershipPullEvents) RequestSent(request bus.PullRequest, _ error) {
	o.requests <- request
}

// These rows have their own short evidence deadline so the no-latch copy reports every failure
// instead of waiting at the first missing new relay until the test binary's deadline.
func ownershipTimingRows(t *testing.T) {
	for _, row := range []struct {
		name     string
		returned bool
		flips    []bool
		trueLogs int
		falses   int
	}{
		{name: "live run", flips: []bool{false, true}, trueLogs: 2, falses: 1},
		{name: "returned run", returned: true, flips: []bool{false, true}, trueLogs: 2, falses: 1},
		{name: "repeated transitions", flips: []bool{false, true, false, true}, trueLogs: 3, falses: 2},
		{name: "repeated booleans", flips: []bool{true, false, false, true, true}, trueLogs: 2, falses: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newOutcomeRig(t)
			requests := &ownershipPullEvents{requests: make(chan bus.PullRequest, 64)}
			rig.deps.consumers.consumers.SetPullObserver(requests)
			gate := newLoopGate(t, rig.relays)
			rig.relays.setOwned(false)
			if rig.relays.ownershipLost || ownershipLines(rig, false) != 0 {
				t.Error("a repeated false while unowned latched a loss or logged a transition")
			}
			rig.relays.setOwned(true)
			const sessionID = "ses_ownership_timing"
			standIn, open := rig.openReceipt(t, sessionID)
			old, _ := rig.relayOf(sessionID)
			run := rig.runOf(t, open)
			if row.returned {
				returnRun(t, relayEndCase{rig: rig, sessionID: sessionID, standIn: standIn, open: open})
				// returnRun removes the consumer to end the run. Restore it without a registration,
				// so only the gain can start a new relay and publish the request this row observes.
				if _, err := rig.consumers.Ensure(testwait.Context(t), sessionID, []string{contracts.LegacyAgentSubject(sessionID)}, 0); err != nil {
					t.Fatal(err)
				}
			}
			// The gain may redeliver the message immediately. Withhold its receipt so the gauge
			// measures retirement of the old contribution, not a receipt opened by the new relay.
			standIn.silent.Store(true)
			gate.holdLoop(t, rig.relays)
			for _, owned := range row.flips {
				rig.relays.setOwned(owned)
			}
			rig.relays.eventsMu.Lock()
			lost := rig.relays.ownershipLost
			rig.relays.eventsMu.Unlock()
			if !lost {
				t.Error("the later gain erased the pending loss")
			}
			gate.release()
			ctx, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
			defer cancel()
			newRelay := false
			for !newRelay && ctx.Err() == nil {
				select {
				case request := <-requests.requests:
					newRelay = request.Origin.RelayID != old.id
				case <-ctx.Done():
				}
			}
			if !newRelay {
				t.Error("missing new relay start after the coalesced transitions")
			}
			select {
			case <-run.done:
			case <-ctx.Done():
				t.Error("missing old run exit after the coalesced transitions")
			}
			if wrong := (outcomeCounts{openReceiptsTotalMetric: 1, openReceiptsMetric: 0}).mismatches(t, rig.met); wrong != "" {
				t.Error(wrong)
			}
			if ownershipLines(rig, true) != row.trueLogs || ownershipLines(rig, false) != row.falses {
				t.Errorf("ownership transition logs: true=%d false=%d, want %d and %d",
					ownershipLines(rig, true), ownershipLines(rig, false), row.trueLogs, row.falses)
			}
		})
	}
}

func ownershipLossBeforeDrain(t *testing.T) {
	uri := testnats.URL(t)
	const machine, sessionID, initialSession = "ownership-coalesced", "ses_ownership_coalesced", "ses_ownership_initial"
	listener := startMoveListener(t, uri, machine, false, config.RelayLogEnvVar+"=1")
	control := listener.Control
	health := control.Arm(t, barrierListenerBeforeHealthCheck, listenertest.Selector{})
	publisher := connectPublisher(t, uri)
	consumer, _ := bus.SessionConsumerName(sessionID)
	tap := tapPullRequests(t, uri, consumer)
	var complete atomic.Bool
	standIn := listenertest.StartStandIn(t, testnats.Connect(t, uri), sessionID, func(frame listenertest.Frame) []string {
		if complete.Load() {
			return listenertest.Done(frame)
		}
		return listenertest.Received(frame)
	})
	registerMoveSession(t, listener, sessionID)
	keepRegistered(t, &listenerProcess{Process: listener.Process, port: listener.Port}, sessionID)
	first := control.Await(t, 0, "the old relay's first request", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventPullRequest && event.SessionID == sessionID
	})
	if first.RelayID == "" || first.RunID == "" || first.Request == nil || first.Request.Ordinal != 1 {
		t.Fatalf("the first request has no real relay/run identity: %+v", first)
	}
	wire := []*natsgo.Msg{tap.next(t, "the old run's first actual request")}
	if wire[0].Reply != first.Request.Inbox {
		t.Fatalf("the first actual request answers on %s, want %s", wire[0].Reply, first.Request.Inbox)
	}
	requireFrameOf(t, standIn, publisher, sessionID, "an open receipt before the ownership loss")
	waitProcessSeries(t, listener, openReceiptsMetric, 1)
	before := processSeries(t, listener, openReceiptsTotalMetric)

	// A second old relay has completed its consumer start but has never sent its initial pull.
	// Its hold is released after the loop pass even in the no-latch control.
	initialHold := control.Arm(t, barrierRelayAfterRestartBeforePull, listenertest.Selector{SessionID: initialSession})
	registerMoveSession(t, listener, initialSession)
	initial := control.AwaitReached(t, 0, initialHold)
	if initial.RelayID == "" || initial.RunID == "" {
		t.Fatalf("the held initial run has no identity: %+v", initial)
	}

	drain := control.Arm(t, barrierListenerBeforeOwnershipDrain, listenertest.Selector{})
	seq := control.Seq(t)
	registerMoveSession(t, listener, sessionID) // same epoch: a harmless wake, not a run replacement
	control.AwaitReached(t, seq, drain)
	if err := publisher.JS().DeleteConsumer(bus.Stream, bus.ListenerDurable(machine), natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatal(err)
	}
	control.AwaitReached(t, 0, health)
	control.Release(t, health.ID)
	awaitRelaying(t, listener, []bool{true, false, true})
	// These are setup facts from the unchanged production callers, not latch-dependent waits.
	listener.WaitForOutput(t, `"msg":"self-health recovered"`)

	renewal := control.Await(t, seq, "an empty renewal published by the old run while the loop is held", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventPullRequest && event.RunID == first.RunID && event.Request != nil && event.Request.Kind == "renewal"
	})
	for uint64(len(wire)) < renewal.Request.Ordinal {
		wire = append(wire, tap.next(t, "the old run's actual empty renewal"))
	}
	if renewal.Request.Error != "" || wire[len(wire)-1].Reply != renewal.Request.Inbox {
		t.Fatalf("renewal observer %+v disagrees with actual request %+v", renewal, wire[len(wire)-1])
	}
	var request struct {
		Expires time.Duration `json:"expires"`
	}
	if err := json.Unmarshal(wire[len(wire)-1].Data, &request); err != nil || request.Expires != 30*time.Second {
		t.Fatalf("actual renewal %s has expiry %s, %v; want the production 30 s", wire[len(wire)-1].Data, request.Expires, err)
	}
	oldHold := control.Arm(t, barrierRelayBeforePull, listenertest.Selector{RelayID: first.RelayID})
	held := control.AwaitReached(t, renewal.Seq, oldHold)
	if held.RunID != first.RunID || held.Request == nil || held.Request.Ordinal <= renewal.Request.Ordinal {
		t.Fatalf("the next old request was not held after the actual renewal: %+v", held)
	}
	waitProcessSeries(t, listener, openReceiptsMetric, 1)

	seq = control.Seq(t)
	control.Release(t, drain.ID)
	released := control.Await(t, seq, "the loop-release marker", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventReleased && event.Hold == drain.ID
	})
	pass := control.Await(t, released.Seq, "the held loop pass to complete, with or without the latch", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventLoopPass
	})
	// Never leave an old request held as a substitute for ownership cancellation. Correct runs
	// have been canceled; mutant runs are free to publish their held request now.
	control.Release(t, oldHold.ID)
	control.Release(t, initialHold.ID)

	// The record stage reads, after the release, the old relays' relay_end records and the gain's
	// bind record joined to the new relay's start; the metrics and requests below stand alone.
	var newFirst listenertest.Event
	oldExited, initialExited, newRenewed := false, false, false
	ctx, cancel := context.WithTimeout(testwait.Context(t), ownershipEvidenceWait)
	control.AwaitWithin(t, ctx, released.Seq, "old run exits and the new relay's renewal", func(event listenertest.Event) bool {
		if event.Kind == listenertest.EventRunExit {
			if event.RelayID == first.RelayID {
				oldExited = event.Reason == relayCancelBindingLost.String()
			}
			if event.RunID == initial.RunID {
				initialExited = event.Reason == relayCancelBindingLost.String()
			}
		}
		if event.Kind == listenertest.EventPullRequest && event.SessionID == sessionID && event.RelayID != first.RelayID && event.Request != nil {
			if event.Request.Ordinal == 1 {
				newFirst = event
			}
			if newFirst.RunID == event.RunID && event.Request.Kind == "renewal" {
				newRenewed = true
			}
		}
		return oldExited && initialExited && newRenewed
	})
	cancel()
	ended := processSeries(t, listener, openReceiptsTotalMetric)
	if ended != before+1 {
		t.Errorf("old receipt end count = %g, want %g (+1); unchanged open-receipt end count means the old relay was not retired", ended, before+1)
	}
	if !oldExited {
		t.Errorf("missing old run exit for relay %s, run %s", first.RelayID, first.RunID)
	}
	if !initialExited {
		t.Errorf("missing canceled-initial old run exit for relay %s, run %s", initial.RelayID, initial.RunID)
	}
	if newFirst.Seq == 0 {
		t.Errorf("missing new relay start for %s after loop release %d", sessionID, released.Seq)
	}
	if !newRenewed {
		t.Errorf("missing new-run renewal after loop release %d", released.Seq)
	}
	if !oldExited && processSeries(t, listener, openReceiptsMetric) != 0 {
		t.Errorf("the old receipt's gauge contribution was not retired after the loop pass")
	}
	requireOwnershipRecords(t, listener, ownershipRecordIDs{
		sessionID: sessionID, oldRelay: first.RelayID, oldRun: first.RunID,
		initialRelay: initial.RelayID, initialRun: initial.RunID,
		openEnded: int(ended - before), newStart: newFirst,
	})

	// Complete every outstanding copy after measuring retirement, then prove a new message is
	// delivered. In the mutant this still works through the old run and must not hide the failures.
	complete.Store(true)
	marker := "a new message after the coalesced ownership drain"
	publish(t, publisher, newEnvelope("agent", contracts.LegacyAgentSubject(sessionID), marker))
	for {
		frame := standIn.Next(t)
		standIn.Reply(frame, bus.RelayReplyDone)
		if strings.Contains(string(frame.Msg.Data), marker) {
			break
		}
	}
	if err := standIn.Flush(testwait.Context(t)); err != nil {
		t.Error(err)
	}
	waitProcessSeries(t, listener, openReceiptsMetric, 0)

	events := control.Events(t, 0)
	stopSeq, gainSeq := uint64(0), uint64(0)
	oldRuns := map[string]bool{first.RunID: true, initial.RunID: true}
	for _, event := range events {
		if event.RelayID == first.RelayID || event.RelayID == initial.RelayID {
			oldRuns[event.RunID] = true
		}
	}
	var published []listenertest.Event
	for _, event := range events {
		if event.Seq > released.Seq {
			if event.Kind == listenertest.EventStopAll && event.Reason == relayCancelBindingLost.String() && stopSeq == 0 {
				stopSeq = event.Seq
			}
			if event.Kind == listenertest.EventGainStart && gainSeq == 0 {
				gainSeq = event.Seq
			}
			if event.Kind == listenertest.EventPullRequest && oldRuns[event.RunID] {
				t.Errorf("continued old-run request after release %d: %+v request %+v", released.Seq, event, event.Request)
			}
		}
		if event.Kind == listenertest.EventPullRequest && event.SessionID == sessionID && event.Request != nil && event.Request.Error == "" {
			published = append(published, event)
		}
		if event.Kind == listenertest.EventPullRequest && event.RunID == initial.RunID {
			t.Errorf("the canceled initial run published a request: %+v", event)
		}
	}
	if stopSeq == 0 || gainSeq == 0 || stopSeq >= gainSeq || gainSeq >= pass.Seq || (newFirst.Seq != 0 && gainSeq >= newFirst.Seq) {
		t.Errorf("stopAll(binding_lost) did not complete before gain relays started: release=%d stopAll=%d gain=%d pass=%d new request=%d", released.Seq, stopSeq, gainSeq, pass.Seq, newFirst.Seq)
	}
	// Match every successful observer publish with an actual core request, in wire order. The
	// observer also retains failed attempts, which the old-run check above rejects after release.
	ctx, cancel = context.WithTimeout(testwait.Context(t), ownershipEvidenceWait)
	defer cancel()
	for len(wire) < len(published) {
		msg, err := tap.sub.NextMsgWithContext(ctx)
		if err != nil {
			t.Errorf("actual requests ended at %d, observer published %d: %v", len(wire), len(published), err)
			break
		}
		wire = append(wire, msg)
	}
	for i, msg := range wire {
		if i >= len(published) || msg.Reply != published[i].Request.Inbox {
			t.Errorf("actual request %d replies on %s, observer requests: %+v", i+1, msg.Reply, published)
		}
		t.Logf("actual request %d: subject=%s reply=%s body=%s", i+1, msg.Subject, msg.Reply, msg.Data)
	}
	raw, err := json.MarshalIndent(events, "", "  ")
	if err != nil {
		t.Fatal(fmt.Errorf("encode the complete event trace: %w", err))
	}
	t.Logf("complete ownership event trace (release %d, pass %d):\n%s", released.Seq, pass.Seq, raw)
}

// ownershipRecordIDs is what the live loss-and-gain row knows of the relays its relay log records
// name: the old relay of the session and its run, the old relay held before its first pull and its
// run, the open receipts /metrics added at the old relay's end, and the first request of the new
// relay, as the pull observer named it (zero when none came).
type ownershipRecordIDs struct {
	sessionID                string
	oldRelay, oldRun         string
	initialRelay, initialRun string
	openEnded                int
	newStart                 listenertest.Event
}

// requireOwnershipRecords collects, without stopping at the first, every relay log record the
// loss and gain before one loop drain must leave: one relay_end of each old relay naming
// binding_lost, the old session's naming the open receipt /metrics counted at its end; the bind
// record of the rebind, branch same; and the new relay's relay_start, of the run the observer
// named, carrying that bind's id, as the observer's request does. Each wait is bounded, so the
// no-latch copy reports each missing record.
func requireOwnershipRecords(t *testing.T, listener *listenertest.Listener, ids ownershipRecordIDs) {
	t.Helper()
	ctx, cancel := context.WithTimeout(testwait.Context(t), ownershipEvidenceWait)
	defer cancel()
	records := func(event string, where map[string]any, n int) []map[string]any {
		var found []map[string]any
		for {
			found = relayRecordsIn(listener.Output.String(), event, where)
			if len(found) >= n {
				return found
			}
			select {
			case <-ctx.Done():
				return found
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	for _, old := range []struct {
		what, relay, run string
		open             int
	}{
		{"the old relay", ids.oldRelay, ids.oldRun, ids.openEnded},
		{"the old relay held before its first pull", ids.initialRelay, ids.initialRun, 0},
	} {
		ends := records(relayEventEnd, map[string]any{"relay_id": old.relay}, 1)
		switch {
		case len(ends) == 0:
			t.Errorf("missing old end: %s %s wrote no relay_end record", old.what, old.relay)
		case len(ends) > 1:
			t.Errorf("%s %s ended %d times: %v", old.what, old.relay, len(ends), ends)
		default:
			end := ends[0]
			if end["cause"] != "binding_lost" || end["run_id"] != old.run || end["open_receipts"] != float64(old.open) {
				t.Errorf("%s's relay_end %v, want binding_lost, run %s and the %d open receipt(s) /metrics counted at its end", old.what, end, old.run, old.open)
			}
		}
	}
	binds := records(relayEventBind, nil, 2)
	if len(binds) != 2 {
		t.Errorf("bind records %v, want the first bind's and the rebind's", binds)
		return
	}
	rebind := binds[1]
	if rebind["branch"] != bindBranchSame || rebind["read_at_source"] != bindReadStreamInfo {
		t.Errorf("the rebind's record %v, want branch same, read after the deleted durable's not-found from the stream info answer", rebind)
	}
	if ids.newStart.Seq == 0 {
		t.Errorf("missing new relay start: no request of a new relay of %s to join to its record", ids.sessionID)
		return
	}
	starts := records(relayEventStart, map[string]any{"relay_id": ids.newStart.RelayID}, 1)
	if len(starts) != 1 {
		t.Errorf("missing new relay start record of relay %s: %v", ids.newStart.RelayID, starts)
		return
	}
	start := starts[0]
	if start["session_id"] != ids.sessionID || start["run_id"] != ids.newStart.RunID || start["cause"] != string(relayStartBinding) || start["bind_id"] != rebind["bind_id"] || start["move_counted"] != false {
		t.Errorf("the new relay's start %v, want session %s, run %s, made by the gain of the rebind %v with no move", start, ids.sessionID, ids.newStart.RunID, rebind["bind_id"])
	}
	if ids.newStart.BindID != rebind["bind_id"] {
		t.Errorf("the observer names the new relay's request with bind %q, want the rebind's %v", ids.newStart.BindID, rebind["bind_id"])
	}
}

func processSeries(t *testing.T, listener *listenertest.Listener, series string) float64 {
	t.Helper()
	return seriesIn(t, listener, processMetrics(listener.Port)(t), series)
}

// seriesIn is series's value in body, the /metrics listener serves; a body without it fails the
// test.
func seriesIn(t *testing.T, listener *listenertest.Listener, body, series string) float64 {
	t.Helper()
	value, exists := bodySeriesValue(body, series)
	if !exists {
		t.Fatalf("listener on port %d serves no %s", listener.Port, series)
	}
	return value
}

func waitProcessSeries(t *testing.T, listener *listenertest.Listener, series string, want float64) {
	t.Helper()
	untilMetrics(t, listener.Port, fmt.Sprintf("%s to read %g", series, want), func(body string) (float64, bool) {
		got := seriesIn(t, listener, body, series)
		return got, got == want
	})
}
