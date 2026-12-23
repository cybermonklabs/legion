package intake

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const droppedDuplicateLine = "an intake fact was delivered again and dropped as already applied"

// Nothing else in the daemon reports a fact delivered a second time: a duplicate is dropped before
// any handler runs (ApplyFact, facts.go) and acknowledged like an applied one, so this line is the
// only place the rate of it can be read from (dispatch://INFRA-1113). A change that dropped the
// line, or that left one of its fields behind, would take that rate away with nothing else
// failing; hence a row of its own. A replay of a give-up whose fact was applied already writes the
// same line, naming the record it replays, so a reader tells it from a redelivery.
//
// The rows prove the line and nothing else. That a delivery arriving again is applied once by its
// dedupe key is TestARedeliveredGitHubDeliveryIsAppliedOnceByItsDedupeKey's claim (dedupe_test.go),
// so nothing here reads processed_events or counts a handler's writes.
func TestTheIntakeSaysSoWhenItDropsAFactDeliveredAgain(t *testing.T) {
	t.Parallel()
	const reviewSubject = "notifications.github.sjawhar.legion.pr.42.review"
	t.Run("a delivery of a fact applied already", func(t *testing.T) {
		pool := migratedPool(t)
		js, stream := testJetStream(t)
		logs := &lockedBuffer{}
		spec := consumerSpec(logs)
		spec.AckWait = testwait.Remaining(t)
		stop := startConsume(t, js, spec, pool)
		defer stop()
		recordPullRequest(t, pool, "LEGION-208", 42)

		review := capturedGitHubEnvelope(t, "review.json")
		consumer := githubConsumerName(spec.Project)
		first := publishAt(t, js, reviewSubject, review)
		waitAcknowledged(t, stream, consumer, first)
		second := publishAt(t, js, reviewSubject, review)
		waitAcknowledged(t, stream, consumer, second)

		written := logs.String()
		line := logLine(written, droppedDuplicateLine)
		if line == "" {
			t.Fatalf("no line says a fact was delivered again and dropped as already applied, and the review envelope was published twice on %s, the second of them dropped, in:\n%s",
				reviewSubject, written)
		}
		if said := strings.Count(written, droppedDuplicateLine); said != 1 {
			t.Errorf("%d lines say a fact was delivered again and dropped, want one, for the second publication alone: the delivery the daemon applied writes none, in:\n%s", said, written)
		}
		if !strings.Contains(line, "level=INFO") {
			t.Errorf("the dropped duplicate's line is not at info, the level the rate is read at: %s", line)
		}
		if said := logValue(line, "consumer"); said != consumer {
			t.Errorf("the dropped duplicate's line says consumer=%s, want %s, the GitHub durable whose share of the drops is read from it: %s", said, consumer, line)
		}
		if said := logValue(line, "delivered"); said != "1" {
			t.Errorf("the dropped duplicate's line says delivered=%s, want 1, the dropped copy's own first delivery: %s", said, line)
		}
		if said := logValue(line, "stream_seq"); said != strconv.FormatUint(second, 10) {
			t.Errorf("the dropped duplicate's line says stream_seq=%s, want %d, the second publication's own message: %s", said, second, line)
		}
		for _, field := range []string{"source=", "event_id=", "subject=", "delivery_seq="} {
			if !strings.Contains(line, field) {
				t.Errorf("the dropped duplicate's line carries no %s, which is what the rate is read by: %s", field, line)
			}
		}
		if strings.Contains(line, " replay=") {
			t.Errorf("the dropped delivery's line names a replay: %s", line)
		}
	})
	t.Run("a replay of a fact applied already", func(t *testing.T) {
		pool := migratedPool(t)
		logs := &lockedBuffer{}
		recordPullRequest(t, pool, "LEGION-208", 42)
		review := capturedGitHubEnvelope(t, "review.json")
		consumer := githubConsumerName("CAPTURE")
		applied := storedGiveUp(t, pool, consumer, reviewSubject, review, 7, 21)
		dropped := storedGiveUp(t, pool, consumer, reviewSubject, review, 8, 23)
		giveUps := giveUpsOf(t, pool, replaySpec(t, logs, capturedFeed(t)))
		for _, given := range []record.IntakeFailure{applied, dropped} {
			if _, err := giveUps.Replay(context.Background(), record.IntakeSelector{ID: given.ID}, "operator"); err != nil {
				t.Fatalf("replay give-up %d: %v", given.ID, err)
			}
		}

		written := logs.String()
		if said := strings.Count(written, droppedDuplicateLine); said != 1 {
			t.Fatalf("%d lines say a fact was dropped as already applied, want one, the second replay's, in:\n%s", said, written)
		}
		line := logLine(written, droppedDuplicateLine)
		if !strings.Contains(line, "level=INFO") {
			t.Errorf("the dropped replay's line is not at info, the level the rate is read at: %s", line)
		}
		for key, want := range map[string]string{"consumer": consumer, "delivered": "23", "stream_seq": "8", "replay": strconv.FormatInt(dropped.ID, 10)} {
			if said := logValue(line, key); said != want {
				t.Errorf("the dropped replay's line says %s=%s, want %s: %s", key, said, want, line)
			}
		}
		for _, field := range []string{"source=", "event_id=", "subject="} {
			if !strings.Contains(line, field) {
				t.Errorf("the dropped replay's line carries no %s: %s", field, line)
			}
		}
		if strings.Contains(line, "delivery_seq=") {
			t.Errorf("the dropped replay's line names a delivery sequence, and a replay has no delivery: %s", line)
		}
	})
}

func logValue(line, key string) string {
	_, after, found := strings.Cut(line, " "+key+"=")
	if !found {
		return ""
	}
	value, _, _ := strings.Cut(after, " ")
	return value
}
