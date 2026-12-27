//go:build natslive

package catchup_test

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// An idle context's earlier watermark survives a registration with different topics even after
// its earlier records have expired; without that watermark the answer reports no accounted mail.
func TestARegistrationKeepsItsOwnWatermarkAfterItsEarlierRecordsExpire(t *testing.T) {
	for _, schedule := range []string{"held_position", "no_position", "lost_answer", "lost_answer_no_position"} {
		t.Run(schedule, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			a := r.start("a", 0, replicaConfig{now: clock.now})
			c := r.contextOf(1, rigSession, 0)
			r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.sid, ContextID: c.ctx})
			first, _ := confirmedRegistration(t, a, c)
			old := native.NativePosition{MailboxStreamID: first.MailboxStreamID, AccountedSeq: first.Commit.Watermark.Seq, AccountedAt: first.Commit.Watermark.At}
			if schedule != "no_position" && schedule != "lost_answer_no_position" {
				r.writer.Position(c.sid, c.ctx, old)
			}
			unread := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.sid, ContextID: c.ctx})
			mailboxes, err := r.js.Stream(testnats.Context(t), native.MailboxStream)
			if err != nil {
				t.Fatal(err)
			}
			if err := mailboxes.Purge(testnats.Context(t), jetstream.WithPurgeSequence(unread+1)); err != nil {
				t.Fatal(err)
			}
			clock.advance(73 * time.Hour)
			request := c.registerRequest(betaTopic)
			if schedule != "lost_answer" && schedule != "lost_answer_no_position" {
				ageOutThrough(t, r, r.streamInfo(bus.Stream).State.LastSeq)
			}
			answer := admitted(t, "the changed registration", c.registerWith(request))
			if schedule == "lost_answer" || schedule == "lost_answer_no_position" {
				ageOutThrough(t, r, answer.Commit.RegistrationSeq-1)
				answer = admitted(t, "the changed registration's lost-answer retry", c.registerWith(retryOf(request)))
			}
			wantSeq, wantAt := old.AccountedSeq, old.AccountedAt
			if schedule == "no_position" || schedule == "lost_answer_no_position" {
				wantSeq, wantAt = 0, time.Time{}
			}
			t.Logf("schedule=%s captured=%d/%s own=%d/%s answer=%d/%s want=%d/%s", schedule,
				answer.Commit.Watermark.Seq, answer.Commit.Watermark.At.Format(time.RFC3339Nano), old.AccountedSeq, old.AccountedAt.Format(time.RFC3339Nano),
				answer.AccountedSeq, answer.AccountedAt.Format(time.RFC3339Nano), wantSeq, wantAt.Format(time.RFC3339Nano))
			if answer.AccountedSeq != wantSeq || !answer.AccountedAt.Equal(wantAt) {
				t.Errorf("the registration forgot its own earlier watermark: got %d at %s, want %d at %s", answer.AccountedSeq, answer.AccountedAt, wantSeq, wantAt)
			}
			row := watermarkRow{t: t, r: r, sid: c.sid}
			row.adopt(c, answer)
			landedHead(t, r, c)
			result, frames := row.firstRead(c)
			row.retentionGap("the first read after the idle context registered again", result, frames, answer.AccountedSeq)
			tail := registeredTail(t, "the tail after the changed registration", c.tailCheck()).Registration
			if tail.AccountedSeq != wantSeq || !tail.AccountedAt.Equal(wantAt) {
				t.Errorf("the tail check forgot the earlier watermark: got %d at %s, want %d at %s", tail.AccountedSeq, tail.AccountedAt, wantSeq, wantAt)
			}
		})
	}
}
