//go:build testhooks

package main

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAReconnectsNewPassWritesOnlyWhatItMakes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		remade   bool
		received bool
	}{
		{"nothing unconfirmed, so the pass keeps the consumer", false, false},
		{"a message unconfirmed and another pull request waiting, so the pass makes the consumer again", true, false},
		{"a message received and not done and another pull request waiting, so the pass makes the consumer again", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newOutcomeRig(t)
			log, lines := withRelayLog(t, rig)
			waits, goesOn, bound := make(chan string, 16), make(chan struct{}), testwait.Context(t)
			rig.relays.beforeReconnectWait = func(sessionID string) {
				select {
				case waits <- sessionID:
				default:
				}
				select {
				case <-goesOn:
				case <-bound.Done():
				}
			}
			rig.relays.setOwned(endlessTerm())
			const sessionID = "ses_outcome_log_reconnect"
			client := rig.harness.client
			standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
			rig.register(t, sessionID)
			first := rig.awaitStarted(t, sessionID)
			second := rig.restartedView(t, standIn, sessionID, consumerRegistration(sessionID, "epoch-2"))
			if second.id != first.id || second.owner == first.owner {
				t.Fatalf("UNKNOWN: after the new epoch the relay is %s of run %s, want relay %s and a run other than %s", second.id, second.owner, first.id, first.owner)
			}
			awaitPulled(t, rig.consumers, []string{sessionID})
			var unconfirmed contracts.Envelope
			var unconfirmedSeq uint64
			if row.remade {
				prefix, open := "done-", 0.0
				if row.received {
					prefix, open = "open-", 1
				}
				standIn.silent.Store(!row.received)
				unconfirmed, unconfirmedSeq = storeAs(t, rig.relayRig, sessionID, prefix)
				requireFrames(t, standIn.receive(t, 1), unconfirmed)
				awaitCounts(t, rig.met, outcomeCounts{openReceiptsMetric: open})
				standIn.silent.Store(false)
				leavePullWaiting(t, client.Conn, sessionID)
			}
			awaitSessionConsumerStored(t, client.Conn, sessionID)
			created := sessionConsumerInfo(t, client, sessionID).Created
			own := map[string]any{"session_id": sessionID}
			before := len(linesIn(lines.String(), relayLogRecord, own))
			seqFrom := streamLastSeq(t, client)
			grown := outcomeCounts{
				outcomeSeries(outcomeReceived): 1, outcomeSeries(outcomeDone): 1, outcomeSeries(outcomeRedelivered): 1,
				handoverReceiptsMetric: 0, moveSeries(moveMachine): 0, moveSeries(moveBinding): 0, openReceiptsMetric: 0,
			}
			for series := range grown {
				grown[series] += seriesValue(t, rig.met, series)
			}

			if err := rig.deps.consumers.consumers.ForceReconnect(); err != nil {
				t.Fatalf("reconnect the session-consumer connection in place: %v", err)
			}
			if got := testwait.Receive(t, "the relay to lose its connection", waits); got != sessionID {
				t.Fatalf("UNKNOWN: the relay of %s lost its connection, want %s's", got, sessionID)
			}
			newPass := tapPullRequests(t, rig.url, fixedConsumerName(t, sessionID))
			close(goesOn)
			newPass.next(t, "the new pass's pull, which goes out once the pass has read the stream")
			if row.remade {
				requireFrames(t, standIn.receive(t, 1), unconfirmed)
			}
			next, _ := storeAs(t, rig.relayRig, sessionID, "done-")
			requireFrames(t, standIn.receive(t, 1), next)
			seqTo := streamLastSeq(t, client)

			if remade := !sessionConsumerInfo(t, client, sessionID).Created.Equal(created); remade != row.remade {
				t.Fatalf("UNKNOWN: the reconnect's pass made the consumer again: %t, want %t", remade, row.remade)
			}
			if view, _ := rig.relayOf(sessionID); view.id != second.id || view.owner != second.owner {
				t.Fatalf("UNKNOWN: after the reconnect the relay is %s of run %s, want still %s of run %s", view.id, view.owner, second.id, second.owner)
			}
			if row.remade {
				awaitRelayRecords(t, lines, relayEventConsumerRecreated, own, 1)
			}
			var events []string
			for _, record := range linesIn(lines.String(), relayLogRecord, own)[before:] {
				requireRecordIdentity(t, log, record)
				if record["relay_id"] != second.id || record["run_id"] != second.owner {
					t.Errorf("the reconnect's record %v, want relay %s and run %s", record, second.id, second.owner)
				}
				event := record["event"].(string)
				if event == relayEventForget {
					event += ":" + record["cause"].(string)
					if got := recordSeqs(t, record); !slices.Equal(got, []uint64{unconfirmedSeq}) {
						t.Errorf("the lost pull's forget names %v, want the unconfirmed message's sequence %d", got, unconfirmedSeq)
					}
				}
				if event == relayEventConsumerRecreated {
					if seq := recordNumber(t, record, "last_seq"); seq < seqFrom || seq > seqTo {
						t.Errorf("the reconnect's recreation names last_seq %d, want one between the reads %d and %d", seq, seqFrom, seqTo)
					}
				}
				events = append(events, event)
			}
			var want []string
			if row.remade {
				want = []string{relayEventConsumerRecreated, "forget:" + string(relayForgetPullEnd)}
			}
			if !slices.Equal(events, want) {
				t.Errorf("after the reconnect the relay wrote %q, want %q: no start and no replacement for its new pass", events, want)
			}
			if row.received {
				awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): grown[outcomeSeries(outcomeDone)]})
				requireCounts(t, rig.met, grown)
			}
		})
	}
}
