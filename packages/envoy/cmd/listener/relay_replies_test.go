package main

import (
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// These rows count the replies the test sends, never frames a consumer may deliver again.
// The stand-ins answer no frame automatically, and the relay's clock moves only in the test.
func TestRelayRepliesAreCountedByWord(t *testing.T) {
	t.Parallel()
	for _, word := range []string{bus.RelayReplyReceived, bus.RelayReplyProgress, bus.RelayReplyDone, bus.RelayReplyNak, "word_of_another_release"} {
		t.Run(word, func(t *testing.T) {
			t.Parallel()
			rig, standIn, frame := sentFrame(t)
			standIn.reply(frame, " \t"+word+"\n")
			label := word
			if word == "word_of_another_release" {
				label = metrics.Other
			}
			awaitRelayReplyCounts(t, rig.met, map[string]float64{label: 1})
		})
	}

	t.Run("a reply in a live record", func(t *testing.T) {
		t.Parallel()
		rig, standIn, frame := sentFrame(t)
		run := rig.runOf(t, frame)
		// Repeated replies are traffic even where the delivery outcome counts one receipt.
		standIn.reply(frame, bus.RelayReplyReceived)
		standIn.reply(frame, bus.RelayReplyReceived)
		standIn.reply(frame, bus.RelayReplyProgress)
		awaitRelayReplyCounts(t, rig.met, map[string]float64{bus.RelayReplyReceived: 2, bus.RelayReplyProgress: 1})
		rig.relays.framesMu.Lock()
		_, held := rig.relays.records[run.relay]
		open := run.relay.open
		rig.relays.framesMu.Unlock()
		if !held || open != 1 {
			t.Fatalf("the live relay's record is held %t with %d open receipts, want held with one", held, open)
		}
		requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 1, outcomeSeries(outcomeDone): 0})
	})

	t.Run("a reply after the finisher dropped its relay", func(t *testing.T) {
		t.Parallel()
		rig, standIn, frame := sentFrame(t)
		endReplyRelay(t, rig, frame)
		standIn.reply(frame, bus.RelayReplyDone)
		awaitRelayReplyCounts(t, rig.met, map[string]float64{bus.RelayReplyDone: 1})
		requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 0, outcomeSeries(outcomeDone): 0})
	})

	t.Run("the first relay's token after a second relay started", func(t *testing.T) {
		t.Parallel()
		rig, standIn, first := sentFrame(t)
		firstRun := rig.runOf(t, first)
		endReplyRelay(t, rig, first)
		rig.relays.setOwned(true)
		second := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{second}, first.item)
		secondRun := rig.runOf(t, second)
		if firstRun.relay == secondRun.relay || first.msg.Reply == second.msg.Reply {
			t.Fatal("the second relay reused the first relay's record or reply token")
		}
		standIn.reply(first, bus.RelayReplyDone)
		awaitRelayReplyCounts(t, rig.met, map[string]float64{bus.RelayReplyDone: 1})
		rig.relays.framesMu.Lock()
		token := second.msg.Reply[strings.LastIndexByte(second.msg.Reply, '.')+1:]
		held := rig.relays.frames[token]
		open, awaiting := secondRun.relay.open, secondRun.relay.awaiting
		rig.relays.framesMu.Unlock()
		if held == nil || held.run != secondRun || held.answered || open != 0 || awaiting != 1 {
			t.Fatalf("the first relay's reply changed the second relay: frame %+v, open %d, awaiting %d", held, open, awaiting)
		}
		requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 0, outcomeSeries(outcomeDone): 0})
		standIn.reply(second, bus.RelayReplyDone)
		awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 1})
		awaitRelayReplyCounts(t, rig.met, map[string]float64{bus.RelayReplyDone: 2})
	})

	t.Run("the socket's marked withheld answer", func(t *testing.T) {
		t.Parallel()
		for _, word := range []string{bus.RelayReplyDone, bus.RelayReplyNak} {
			t.Run(word, func(t *testing.T) {
				t.Parallel()
				rig, _, frame := sentFrame(t)
				// withhold itself writes the mark; no session stand-in sends this answer.
				if word == bus.RelayReplyNak {
					frame.msg.Header.Set(relayHeaderGap, "true")
				}
				socket := socketOver(t, rig.relayRig, "ses_outcome_source", []string{"PRIV"})
				socket.withhold(frame.msg, frame.msg.Header.Get(relayHeaderSubject), frameDrops(withheldProjectNotHeld))
				awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeRefused): 1})
				requireRelayReplyCounts(t, rig.met, nil)
				requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 0, outcomeSeries(outcomeDone): 0, outcomeSeries(outcomeNak): 0})
			})
		}
	})

	t.Run("a reply naming another session", func(t *testing.T) {
		t.Parallel()
		rig, standIn, frame := sentFrame(t)
		run := rig.runOf(t, frame)
		token := frame.msg.Reply[strings.LastIndexByte(frame.msg.Reply, '.')+1:]
		forged := relayedFrame{msg: &natsgo.Msg{Reply: rig.relays.replyPrefix + "ses_someone_else." + token}}
		standIn.reply(forged, bus.RelayReplyDone)
		testwait.Until(t, "the relay to refuse the reply naming another session", func() (string, bool) {
			logs := rig.harness.logs.String()
			return logs, strings.Contains(logs, relayRefusedReplyLine)
		})
		requireRelayReplyCounts(t, rig.met, map[string]float64{bus.RelayReplyDone: 1})
		rig.relays.framesMu.Lock()
		held := rig.relays.frames[token]
		unchanged := held != nil && held.run == run && run.outstanding[token] == held && !held.answered && !run.answered.Load()
		rig.relays.framesMu.Unlock()
		if !unchanged {
			t.Fatal("the refused reply changed the frame or its run's answer state")
		}
		requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 0, outcomeSeries(outcomeDone): 0})
	})
}

// endReplyRelay waits for the real finisher, not just the run's return, and proves that neither
// lookup on the reply's token can find a record before the row sends its late reply.
func endReplyRelay(t *testing.T, rig *outcomeRig, frame relayedFrame) {
	t.Helper()
	run := rig.runOf(t, frame)
	rig.relays.setOwned(false)
	awaitEnded(t, run)
	testwait.Until(t, "the relay finisher to drop the reply's record and token", func() (bool, bool) {
		rig.relays.framesMu.Lock()
		defer rig.relays.framesMu.Unlock()
		token := frame.msg.Reply[strings.LastIndexByte(frame.msg.Reply, '.')+1:]
		_, recorded := rig.relays.records[run.relay]
		_, live := rig.relays.frames[token]
		_, forgotten := rig.relays.forgotten[token]
		dropped := !recorded && !live && !forgotten && run.relay.ended
		return dropped, dropped
	})
}

func relayReplyCounts(want map[string]float64) outcomeCounts {
	counts := outcomeCounts{}
	for _, word := range []string{bus.RelayReplyReceived, bus.RelayReplyProgress, bus.RelayReplyDone, bus.RelayReplyNak, metrics.Other} {
		counts[`envoy_relay_replies_total{word="`+word+`"}`] = want[word]
	}
	return counts
}

func awaitRelayReplyCounts(t *testing.T, met *metrics.Registry, want map[string]float64) {
	t.Helper()
	awaitCounts(t, met, relayReplyCounts(want))
}

func requireRelayReplyCounts(t *testing.T, met *metrics.Registry, want map[string]float64) {
	t.Helper()
	requireCounts(t, met, relayReplyCounts(want))
}
