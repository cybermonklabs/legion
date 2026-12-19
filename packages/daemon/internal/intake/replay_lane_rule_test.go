package intake

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/laneaccept"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
)

// A give-up kept from before the lane's rule holds its message whole, the header block among it,
// and a replay judges it by that rule as a live delivery is judged. A forged copy, a direct get's
// answer stored on an issue's subject and given up there, is not applied: the replay answers it
// failed with the rule's refusal, and its record stays open for the operator to discard. A genuine
// copy given up the same way, published on its own topic under Dispatch's Nats-Msg-Id, is applied.
// Each names an event the fake Dispatch stores, so the read-back would apply either.
func TestAReplayAppliesAGenuineGiveUpAndNotAForgedOne(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	feed := newDispatchFeed()
	dispatch := dispatchConsumerName("CAPTURE")
	given := func(message *nats.Msg, seq uint64) record.IntakeFailure {
		return storedGiveUpOf(t, pool, record.IntakeMessage{Project: "CAPTURE", Consumer: dispatch, Subject: message.Subject, StreamSeq: seq,
			StoredAt: replayNow.Add(-2 * time.Hour), Headers: record.IntakeHeaders(message.Header), Payload: message.Data}, 21)
	}
	forgedSubject := replayIssueSubject("CAPTURE-4")
	forged := given(&nats.Msg{Subject: forgedSubject, Data: testnats.LaneMessage(forgedSubject, replayIssueEnvelope(t, feed, "CAPTURE-4", 7104)).Data,
		Header: nats.Header{"Nats-Stream": {"KV_forged"}, "Nats-Subject": {"$KV.forged.key"}, "Nats-Sequence": {"1"},
			"Nats-Time-Stamp": {"2026-11-20T09:00:00Z"}}}, 8)
	genuine := given(testnats.LaneMessage(replayIssueSubject("CAPTURE-3"), replayIssueEnvelope(t, feed, "CAPTURE-3", 7103)), 7)
	if len(forged.Headers) == 0 || len(genuine.Headers) == 0 {
		t.Fatalf("the records keep the header blocks %q and %q, want both kept", forged.Headers, genuine.Headers)
	}

	giveUps := giveUpsOf(t, pool, replaySpec(t, &lockedBuffer{}, feed), &keysHandler{})
	replay := func(id int64) ReplayedGiveUp {
		answer, err := giveUps.Replay(context.Background(), record.IntakeSelector{ID: id}, "operator")
		if err != nil || len(answer.Replayed) != 1 {
			t.Fatalf("replay give-up %d = %+v, %v; want one record replayed", id, answer, err)
		}
		return answer.Replayed[0]
	}
	if got := replay(forged.ID); got.Outcome != ReplayFailed || !strings.Contains(got.Error, string(laneaccept.DirectGetHeader)) {
		t.Fatalf("the replay of the forged copy = %+v, want it failed by the lane's rule as %s", got, laneaccept.DirectGetHeader)
	}
	if kept := replayedRecord(t, pool, forged.ID); !kept.ClosedAt.IsZero() {
		t.Fatalf("the forged copy's record = %+v, want it open, for the operator to discard", kept)
	}
	if got := replay(genuine.ID); got.Outcome != ReplayApplied {
		t.Fatalf("the replay of the genuine copy = %+v, want it applied", got)
	}
	if got, want := processedIDs(t, pool, "dispatch"), []string{"dispatch-7103"}; !slices.Equal(got, want) {
		t.Fatalf("processed_events holds %q of dispatch, want %q: the genuine copy's event alone", got, want)
	}
}
