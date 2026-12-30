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

const ownershipEvidenceWait = pacedSessionAckWait + 5*time.Second

// The latch must retain a receive-term loss even if the next term takes ownership before the
// relay loop drains. The package rows cover returned runs and repeated callbacks. The live row
// checks the old runs' requests against the broker and joins the new run to the next term's bind.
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
				if _, err := rig.consumers.Ensure(testwait.Context(t), sessionID, []string{contracts.LegacyAgentSubject(sessionID)}, 0); err != nil {
					t.Fatal(err)
				}
			}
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
	listener := startMoveListenerOf(t, pacedMoveListenerBinary(t), uri, machine, false, config.RelayLogEnvVar+"=1")
	control := listener.Control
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

	initialHold := control.Arm(t, barrierRelayAfterRestartBeforePull, listenertest.Selector{SessionID: initialSession})
	registerMoveSession(t, listener, initialSession)
	initial := control.AwaitReached(t, 0, initialHold)
	if initial.RelayID == "" || initial.RunID == "" {
		t.Fatalf("the held initial run has no identity: %+v", initial)
	}

	drain := control.Arm(t, barrierListenerBeforeOwnershipDrain, listenertest.Selector{})
	seq := control.Seq(t)
	registerMoveSession(t, listener, sessionID)
	control.AwaitReached(t, seq, drain)
	rebind := control.Arm(t, barrierListenerBeforeBind, listenertest.Selector{})
	state, err := publisher.JS().KeyValue(bus.ListenerStateBucket)
	if err != nil {
		t.Fatalf("open the listener state bucket: %v", err)
	}
	leaseKey := bus.ListenerLeaseKey(machine)
	if err := state.Delete(leaseKey); err != nil {
		t.Fatalf("delete the receive lease record: %v", err)
	}
	control.AwaitReached(t, seq, rebind)
	awaitRelaying(t, listener, []bool{true, false})
	control.Release(t, rebind.ID)
	awaitRelaying(t, listener, []bool{true, false, true})
	terms := linesIn(listener.Output.String(), "listener lease acquired", map[string]any{"lease": leaseKey})
	if len(terms) != 2 || terms[0]["term"] != float64(1) || terms[1]["term"] != float64(2) {
		t.Fatalf("lease acquisitions = %v, want receive terms 1 and 2 before the relay loop drains", terms)
	}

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
	if err := json.Unmarshal(wire[len(wire)-1].Data, &request); err != nil || request.Expires != pacedPullExpires {
		t.Fatalf("actual renewal %s has expiry %s, %v; want the paced build's %s", wire[len(wire)-1].Data, request.Expires, err, pacedPullExpires)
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
	if pass.Owned == nil || !*pass.Owned {
		t.Errorf("the held loop pass = %+v, want it to see the new term's ownership", pass)
	}
	control.Release(t, oldHold.ID)
	control.Release(t, initialHold.ID)

	var newFirst listenertest.Event
	oldExited, initialExited, newRenewed := false, false, false
	ctx, cancel := context.WithTimeout(testwait.Context(t), ownershipEvidenceWait)
	control.AwaitWithin(t, ctx, released.Seq, "old run exits and the new relay's renewal", func(event listenertest.Event) bool {
		if event.Kind == listenertest.EventRunExit {
			if event.RelayID == first.RelayID && event.RunID == first.RunID {
				oldExited = event.Reason == relayCancelTermEnded.String()
			}
			if event.RelayID == initial.RelayID && event.RunID == initial.RunID {
				initialExited = event.Reason == relayCancelTermEnded.String()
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
	if err := standIn.Flush(testnats.Context(t)); err != nil {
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
			if event.Kind == listenertest.EventStopAll && event.Reason == relayCancelTermEnded.String() && stopSeq == 0 {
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
		t.Errorf("stopAll(term_ended) did not complete before gain relays started: release=%d stopAll=%d gain=%d pass=%d new request=%d", released.Seq, stopSeq, gainSeq, pass.Seq, newFirst.Seq)
	}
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

type ownershipRecordIDs struct {
	sessionID                string
	oldRelay, oldRun         string
	initialRelay, initialRun string
	openEnded                int
	newStart                 listenertest.Event
}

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
	if rebind["branch"] != bindBranchSame || rebind["read_at_source"] != bindReadConsumerInfo ||
		rebind["deliver_subject"] != binds[0]["deliver_subject"] || rebind["bind_id"] == binds[0]["bind_id"] {
		t.Errorf("the next term's bind %v, want a distinct bind ID for the same durable read from consumer info (first bind %v)", rebind, binds[0])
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
	ctx, cancel := liveRequestContext(t)
	defer cancel()
	value, err := readSeries(ctx, listener, series)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func readSeries(ctx context.Context, listener *listenertest.Listener, series string) (float64, error) {
	text, err := readMetrics(ctx, listener.Port)
	if err != nil {
		return 0, err
	}
	value, exists := bodySeriesValue(text, series)
	if !exists {
		return 0, fmt.Errorf("listener on port %d serves no %s", listener.Port, series)
	}
	return value, nil
}

type seriesReading struct {
	Value float64
	Err   error
}

func awaitSeries(t *testing.T, listener *listenertest.Listener, series, what string, holds func(float64) bool) float64 {
	t.Helper()
	ctx := testwait.ReadingContext(t)
	return testwait.Until(t, what, func() (seriesReading, bool) {
		value, err := readSeries(ctx, listener, series)
		return seriesReading{Value: value, Err: err}, err == nil && holds(value)
	}).Value
}

func waitProcessSeries(t *testing.T, listener *listenertest.Listener, series string, want float64) {
	t.Helper()
	awaitSeries(t, listener, series, fmt.Sprintf("%s to read %g", series, want), func(got float64) bool { return got == want })
}
