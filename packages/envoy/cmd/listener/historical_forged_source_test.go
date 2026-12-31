package main

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type custodyAsks struct {
	mu    sync.Mutex
	asked map[uint64]int
}

func countCustodyAsks(t *testing.T, client *bus.Client) *custodyAsks {
	t.Helper()
	ctx := testwait.Context(t)
	asks := &custodyAsks{asked: map[uint64]int{}}
	custody, err := bus.SubscribeControllerDeliveryOperation(ctx, client.Conn, bus.ControllerHistoricalMailOperation,
		func(_ context.Context, _ string, data []byte) bus.ControllerDeliveryAnswer {
			return keptDeliveryTestReply(data, func(req bus.ControllerHistoricalMailRequest) (any, error) {
				asks.mu.Lock()
				defer asks.mu.Unlock()
				asks.asked[req.Sequence]++
				return bus.ControllerHistoricalMailAnswer{Recorded: true, Created: true, Quarantined: true}, nil
			})
		})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = custody.Unsubscribe() })
	if err := client.Conn.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	return asks
}

func (a *custodyAsks) of(sequence uint64) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.asked[sequence]
}

func requireForgedCustody(t *testing.T, asks *custodyAsks, on bool, forgedAt, genuineAt uint64) {
	t.Helper()
	if asks.of(genuineAt) == 0 {
		t.Errorf("custody was never asked for the genuine classless Dispatch copy at %d, want it asked", genuineAt)
	}
	if got := asks.of(forgedAt); (got != 0) == on {
		t.Errorf("with the source rule on %t custody was asked %d times for the classless copy at %d that claims Dispatch as its source, want it asked only with the rule off", on, got, forgedAt)
	}
}

func forgedRefusalLines(harness listenerDeliveryHarness, eventID, path string) int {
	return len(linesIn(harness.logs.String(), sourceRefusedLine, map[string]any{"event_id": eventID, "path": path}))
}

// TestTheRelayRefusesAForgedDispatchSourceBeforeHistoricalCustody stores a classless copy that claims
// Dispatch as its source on a session's own agent subject, where Dispatch may not publish, and a
// genuine classless Dispatch copy on the session's Dispatch form. With the source rule on, the relay
// refuses the forged copy as forged and never asks custody for it; custody records the genuine copy.
// With the rule off, both copies go to custody.
func TestTheRelayRefusesAForgedDispatchSourceBeforeHistoricalCustody(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprintf("on=%t", on), func(t *testing.T) {
			t.Parallel()
			rig := sourceRuleRig(t, on)
			asks := countCustodyAsks(t, rig.harness.client)
			const sid = "ses_forged_history_relay"
			standIn := startSessionStandIn(t, rig.url, sid, answerDone)
			rig.register(t, sid, nil)
			forged := listenerTestEnvelope(contracts.LegacyAgentSubject(sid), "forged-history-"+id.New())
			forged.Source = "dispatch"
			forgedAt := sourceRuleStore(t, rig.harness.client, forged.Topic, forged, "")
			genuine := listenerTestEnvelope(formSubject(t, "INFRA", sid), "genuine-history-"+id.New())
			genuine.Source = "dispatch"
			genuineAt := sourceRuleStore(t, rig.harness.client, genuine.Topic, genuine, "")
			testwait.Eventually(t, "the relay to decide the copy that claims Dispatch as its source", func() bool {
				if on {
					return forgedRefusalLines(rig.harness, forged.EventID, originCopyRelay) > 0
				}
				return asks.of(forgedAt) > 0
			})
			sourceRuleMarker(t, rig, standIn, sid)
			requireForgedCustody(t, asks, on, forgedAt, genuineAt)
			if got := forgedRefusalLines(rig.harness, forged.EventID, originCopyRelay); (got != 0) != on {
				t.Errorf("with the source rule on %t the relay logged %d refusals of the forged copy, want one only with the rule on", on, got)
			}
		})
	}
}

// TestTheHandoverPassRefusesAForgedDispatchSourceBeforeCustody stores the same two copies for a
// replaced session and hands its mail over. With the source rule on, the pass refuses the forged copy
// as forged on its handover path and never asks custody for it. Neither copy reaches the successor.
func TestTheHandoverPassRefusesAForgedDispatchSourceBeforeCustody(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprintf("on=%t", on), func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarnessOn(t, sourceRuleClient(t, testnats.URL(t), on))
			cfg := harness.config
			cfg.known = openKnownSessionsOn(t, harness.client.Conn, time.Now)
			asks := countCustodyAsks(t, harness.client)
			const previous, successor, role = "ses_forged_custody_previous", "ses_forged_custody_successor", "PP.forged-custody"
			forged := listenerTestEnvelope(contracts.LegacyAgentSubject(previous), "forged-custody-"+id.New())
			forged.Source = "dispatch"
			forgedAt := sourceRuleStore(t, harness.client, forged.Topic, forged, "")
			genuine := listenerTestEnvelope(formSubject(t, "PP", previous), "genuine-custody-"+id.New())
			genuine.Source = "dispatch"
			genuineAt := sourceRuleStore(t, harness.client, genuine.Topic, genuine, "")
			handOverMail(t, harness.client, cfg, role, previous, successor)
			requireForgedCustody(t, asks, on, forgedAt, genuineAt)
			if got := forgedRefusalLines(harness, forged.EventID, originCopyHandover); (got != 0) != on {
				t.Errorf("with the source rule on %t the handover pass logged %d refusals of the forged copy, want one only with the rule on", on, got)
			}
			handed := storedEnvelopes(t, harness.client, contracts.LegacyAgentSubject(successor))
			for _, item := range []contracts.Envelope{forged, genuine} {
				if copies := copiesOf(handed, item.EventID); copies != 0 {
					t.Errorf("the successor received %d copies of the classless copy %s, want none", copies, item.EventID)
				}
			}
		})
	}
}

// TestTheKeptDrainEndsAForgedDispatchSourceBeforeCustody stores a classless copy on a controller
// role's kept lane with no publisher origin, so its Dispatch source is forged, and a genuine one whose
// origin is Dispatch's send lane. With the source rule on, the drain ends the forged copy as forged and
// never asks custody for it; custody records the genuine copy. The cursor ends both copies.
func TestTheKeptDrainEndsAForgedDispatchSourceBeforeCustody(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprintf("on=%t", on), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			harness := newListenerDeliveryHarnessOn(t, sourceRuleClient(t, testnats.URL(t), on))
			client := harness.client
			asks := countCustodyAsks(t, client)
			role := contracts.ControllerRoleToken("forged-kept")
			lane := keptLane{role: role}
			forged := historicalRoleFixture(role)
			forgedAt := sourceRuleStore(t, client, lane.subject(), forged, "")
			genuine := historicalRoleFixture(role)
			genuine.EventID, genuine.DedupeKey, genuine.SourceEventID = "dispatch-50", "dispatch-50", "50"
			genuineAt := sourceRuleStore(t, client, lane.subject(), genuine, "envoy.roles.v1.send.dispatch.caller")
			head, err := readKeptLaneHead(ctx, client, lane)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := walkKeptRole(ctx, harness.config, lane, "", session.SessionEntry{}, head, time.Now, reportsInline); err != nil {
				t.Fatalf("walk role %s's kept lane: %v", role, err)
			}
			requireForgedCustody(t, asks, on, forgedAt, genuineAt)
			if got := forgedRefusalLines(harness, forged.EventID, originCopyDrain); (got != 0) != on {
				t.Errorf("with the source rule on %t the drain logged %d refusals of the forged copy, want one only with the rule on", on, got)
			}
			cursor, err := client.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
			if err != nil {
				t.Fatal(err)
			}
			for _, at := range []uint64{forgedAt, genuineAt} {
				if !cursor.Cursor.Finished(at) {
					t.Errorf("the kept cursor %+v has not ended the copy at %d", cursor.Cursor, at)
				}
			}
		})
	}
}
