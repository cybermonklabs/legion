package main

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func stopRig(t *testing.T, prefix string, setup func(*sessionRelays)) (*relayRig, *testnats.Server, string, *flushEnds) {
	t.Helper()
	srv, url := testnats.Start(t)
	rig := newRelayRigUnownedOn(t, relayRigClient(t, url), url, relayPauseFirst, relayPauseMax)
	rig.relays.receiptWait = 10 * relayReceiptWait
	ends := &flushEnds{}
	rig.deps.consumers.consumers.SetFlushObserver(ends.add)
	setup(rig.relays)
	rig.relays.setOwned(endlessTerm())
	sessionID := prefix + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	stored, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frame := testwait.Receive(t, "the relay to hand the session its frame", standIn.frames)
	requireFrames(t, []relayedFrame{frame}, stored)
	return rig, srv, sessionID, ends
}

type flushEnds struct {
	mu   sync.Mutex
	ends []bus.SessionPullFlushEnd
}

func (f *flushEnds) add(end bus.SessionPullFlushEnd) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ends = append(f.ends, end)
}

func (f *flushEnds) require(t *testing.T, want bus.SessionPullFlushEnd) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.ends) != 1 || f.ends[0] != want {
		t.Fatalf("the hand-over's flushes ended %v, want one, %s", f.ends, want)
	}
}

func (f *flushEnds) requireEach(t *testing.T, want bus.SessionPullFlushEnd, most int) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.ends) == 0 || len(f.ends) > most || slices.ContainsFunc(f.ends, func(end bus.SessionPullFlushEnd) bool { return end != want }) {
		t.Fatalf("the pull's flushes ended %v, want from one to %d, each %s", f.ends, most, want)
	}
}

func stopRelays(t *testing.T, rig *relayRig) {
	t.Helper()
	testwait.Returns(t, "the relays' stop to return", func() { rig.relays.stop(context.Background()) })
}

func requireStopEndedHandOver(t *testing.T, rig *relayRig, sessionID string, reason relayCancelReason) {
	t.Helper()
	_, failed := relayHandOverLines(reason)
	logs := rig.harness.logs.String()
	record := handOverLineNaming(t, logs, sessionID)
	failure, _ := record["error"].(string)
	if record["msg"] != failed || record["level"] != "WARN" || record["reason"] != reason.String() ||
		!strings.Contains(failure, "had not confirmed the end of the inbox subscription") ||
		!strings.Contains(failure, "when its caller stopped waiting (the listener's stop gave its relays' hand-overs 1s)") {
		t.Fatalf("the hand-over line of session %s is %v; want a WARN for %s whose error says the server had not confirmed the drain when the stop's wait ended", sessionID, record, reason)
	}
}

func TestAStopOnASilentHubEndsItsHandOversAtTheStopsWait(t *testing.T) {
	t.Parallel()
	rig, srv, sessionID, ends := stopRig(t, "ses_stop_silent_", func(*sessionRelays) {})
	t.Cleanup(srv.Freeze(t))
	stopRelays(t, rig)
	ends.require(t, bus.SessionPullFlushEndedByCaller)
	requireStopEndedHandOver(t, rig, sessionID, relayCancelListenerStopping)
}

func TestAStopEndsAHandOverAnotherCancellationBegan(t *testing.T) {
	t.Parallel()
	began := make(chan string, 1)
	rig, srv, sessionID, ends := stopRig(t, "ses_stop_under_way_", func(relays *sessionRelays) {
		relays.handOverBegins = func(sessionID string, reason relayCancelReason) {
			if reason == relayCancelTermEnded {
				began <- sessionID
			}
		}
	})
	t.Cleanup(srv.Freeze(t))
	rig.relays.clearOwned(nil)
	if got := testwait.Receive(t, "the hand-over the ended receive term began", began); got != sessionID {
		t.Fatalf("the ended receive term began the hand-over of session %s, want %s", got, sessionID)
	}
	stopRelays(t, rig)
	ends.requireEach(t, bus.SessionPullFlushEndedByCaller, 2)
	requireStopEndedHandOver(t, rig, sessionID, relayCancelTermEnded)
}

func TestAStopOnALiveHubConfirmsItsHandOvers(t *testing.T) {
	t.Parallel()
	rig, _, sessionID, ends := stopRig(t, "ses_stop_live_", func(relays *sessionRelays) { relays.handOverWait = 24 * time.Hour })
	stopRelays(t, rig)
	ends.require(t, bus.SessionPullFlushAnswered)

	whole, _ := relayHandOverLines(relayCancelListenerStopping)
	logs := rig.harness.logs.String()
	record := handOverLineNaming(t, logs, sessionID)
	if record["msg"] != whole || record["reason"] != "listener_stopping" || record["returned"] != float64(1) {
		t.Fatalf("the hand-over line of session %s is %v; want it for listener_stopping with the one message the relay held returned", sessionID, record)
	}
}
