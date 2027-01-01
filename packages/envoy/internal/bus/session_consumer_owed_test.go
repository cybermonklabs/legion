package bus

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestANewConsumerStartsNoLaterThanTheOldestMessageItsSessionIsOwed(t *testing.T) {
	t.Parallel()
	for _, naming := range []struct {
		name string
		open func(t *testing.T) (*Client, *SessionConsumers)
	}{
		{name: "fixed names", open: sessionConsumersOnStream},
		{name: "fresh names", open: func(t *testing.T) (*Client, *SessionConsumers) {
			t.Helper()
			const noBoundary = 0
			owner, consumers, _ := freshSessionConsumersCutOverAt(t, noBoundary)
			return owner, consumers
		}},
	} {
		t.Run(naming.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers := naming.open(t)
			consumers.pastEndWait = time.Millisecond
			ctx := testwait.Context(t)
			var stored []uint64
			for range 6 {
				stored = append(stored, publishStored(t, owner, "notifications.team.owed", "old mail"))
			}
			first := stored[1]
			if err := owner.JS().PurgeStream(Stream, &natsgo.StreamPurgeRequest{Sequence: first}); err != nil {
				t.Fatalf("purge the stream below %d: %v", first, err)
			}
			id := streamIDOf(t, consumers)
			unread := errors.New("nobody knows what the session is owed")
			for _, tc := range []struct {
				name, session      string
				asked, floor, owed uint64
				want               uint64
				fails              error
			}{
				{name: "a create with no start", session: "ses_owed_no_start", owed: stored[2], want: stored[2]},
				{name: "a caller's start after it", session: "ses_owed_before_start", asked: stored[4], owed: stored[2], want: stored[2]},
				{name: "a caller's start before it", session: "ses_owed_after_start", asked: stored[2], owed: stored[3], want: stored[2]},
				{name: "a session that is owed nothing", session: "ses_owed_nothing", asked: stored[4], want: stored[4]},
				{name: "a start past the stream's end", session: "ses_owed_past_end", asked: stored[5] + 1000, owed: stored[3], want: first},
				{name: "a resume record after it", session: "ses_owed_record", floor: stored[3], owed: stored[2], want: stored[3] + 1},
				{name: "a caller's start before a resume record", session: "ses_owed_start_and_record", asked: stored[3], floor: stored[4], owed: stored[2], want: stored[3]},
				{name: "an answer that did not come", session: "ses_owed_unread", asked: stored[4], owed: stored[2], fails: unread},
			} {
				t.Run(tc.name, func(t *testing.T) {
					if tc.floor > 0 {
						record, err := json.Marshal(SessionResumeRecord{Floor: tc.floor, StreamID: id})
						if err != nil {
							t.Fatalf("marshal the resume record of %s: %v", tc.session, err)
						}
						publishStored(t, owner, SessionResumeSubject(tc.session), string(record))
					}
					consumers.SetOwed(func(_ context.Context, sessionID, streamID string, from uint64) (uint64, error) {
						if sessionID != tc.session || streamID != id || from != first {
							t.Errorf("asked what %s is owed of the stream %s from %d on, want it of %s in %s from the stream's first sequence %d on", sessionID, streamID, from, tc.session, id, first)
						}
						return tc.owed, tc.fails
					})
					start, err := consumers.Ensure(ctx, tc.session, []string{contracts.LegacyAgentSubject(tc.session)}, tc.asked)
					if tc.fails != nil {
						if !errors.Is(err, tc.fails) {
							t.Errorf("Ensure = %+v, %v, want the error %q", start, err, tc.fails)
						}
						if _, err := consumers.Info(ctx, tc.session); !errors.Is(err, ErrSessionConsumerNotFound) {
							t.Errorf("read the session's consumer: %v, want none made", err)
						}
						return
					}
					if err != nil || start.StartSeq != tc.want || start.Gap {
						t.Fatalf("Ensure with the start %d = %+v, %v, want the start %d and no gap: the oldest message that the session is owed is %d", tc.asked, start, err, tc.want, tc.owed)
					}
					requireConsumerStart(t, consumers, tc.session, tc.want, "the start that the create answered")
				})
			}
		})
	}
}
