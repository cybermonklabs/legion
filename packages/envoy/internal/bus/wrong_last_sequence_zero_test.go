package bus

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestWrongLastSequenceZeroAnswersUnavailable(t *testing.T) {
	t.Parallel()
	t.Run("A2", func(t *testing.T) {
		t.Parallel()
		const role, previous, successor = "refused-handover", "ses_refused_replaced", "ses_refused_successor"
		subject := HandoverSubject(role, previous, successor)
		fixture := &writerGuardFixture{stream: Stream, subject: subject, answers: map[string][]string{
			writerStreamInfo: {writerLeaderInfo(t, Stream, subject, true), writerLeaderInfo(t, Stream, subject, false)},
			writerMessageGet: {writerMarkerAt(t, subject, 5)},
		}}
		client := writerClient(t, metrics.New(), fixture)

		err := client.WriteHandoverRecord(testwait.Context(t), subject, TakeoverRecord{Role: role, Previous: previous, ClaimedAt: 1})
		if fixture.askedFor(writerMessageGet) == 0 {
			t.Fatalf("the guard never read the marker the fixture holds, so the write was not made at its revision (answer: %v)", err)
		}
		if !errors.Is(err, ErrUnreadableSubject) || errors.Is(err, ErrSubjectExists) || IsCASConflict(err) {
			t.Fatalf("the handover record the stream refused with wrong last sequence 0 answered %v, want ErrUnreadableSubject: neither success nor another writer's record", err)
		}
		if stored := writerStoredOn(t, client, subject); stored != 0 {
			t.Fatalf("the stream holds %d messages on %s, want none", stored, subject)
		}
	})
}
