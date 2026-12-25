//go:build natslive

package catchup_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// A replica's next pinned client keeps the places of the atomic batches its pinned client before
// left open (R2: each replica keeps at most 2 batches open on the bucket at once): the commit
// batches of two sessions' registrations are held open on the pinned connection, the head of each
// withheld once sent, and the connection is cut, so the stream keeps both batches open until its
// batch timeout passes. Once the replica has dialled its next pinned client, a third session's
// registration, sent again until its batch goes out and acknowledging the challenge of each
// creation record an attempt before left, sends that batch's first message, its slot record, only
// 10 seconds or more after the cut.
func TestAReplicasNextPinnedClientKeepsThePlacesOfTheBatchesTheOneBeforeLeftOpen(t *testing.T) {
	sessions := []string{"ses_handover_0", "ses_handover_1", "ses_handover_2"}
	r := newRig(t, rigConfig{sessions: sessions})
	a := r.start("a", 0, replicaConfig{})
	third := r.contextOf(1, sessions[2], 0)
	request := acknowledged(t, third)
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	var holds []*testnats.Withheld
	var lost []chan error
	for _, sid := range sessions[:2] {
		c := r.contextOf(1, sid, 0)
		held := acknowledged(t, c)
		hold := a.pinned.Withhold(catchuptest.HeadKey(t, c.sid, c.ctx), "Nats-Batch-Commit")
		holds = append(holds, hold)
		done := make(chan error, 1)
		go func() {
			_, err := c.conn.RequestWithContext(ctx, c.subject(listenerwire.CatchupVerbRegister), encode(t, held))
			done <- err
		}()
		testwait.Receive(t, "the commit batch of "+sid+" to reach its head", hold.Held())
		lost = append(lost, done)
	}
	before := catchup.PinnedClientForTest(a.service)
	cut := time.Now()
	a.pinned.Cut()
	cancel()
	for _, done := range lost {
		testwait.Receive(t, "the library to lose a cut registration's answer", done)
	}
	for _, hold := range holds {
		hold.Drop()
	}
	a.pinned.Restore()
	testwait.Until(t, "the replica's next pinned client", func() (bool, bool) {
		now := catchup.PinnedClientForTest(a.service)
		dialled := now != nil && now != before && now.Connected()
		return dialled, dialled
	})
	slot := slotSubject(t, sessions[2])
	sentAt := func() (time.Time, bool) {
		if slices.Contains(a.pinnedSubjects(t), slot) {
			return time.Now(), true
		}
		return time.Time{}, false
	}
	var sent time.Time
	for deadline := time.Now().Add(time.Minute); sent.IsZero(); {
		if time.Now().After(deadline) {
			t.Fatalf("a minute after the next pinned client stood, no registration of %s had sent its slot record", third.ctx)
		}
		answer := askContextAsync[listenerwire.CatchupRegisterResult](third, listenerwire.CatchupVerbRegister, encode(t, request))
	waiting:
		for {
			if at, ok := sentAt(); ok {
				sent = at
				break
			}
			select {
			case got := <-answer:
				if at, ok := sentAt(); ok {
					sent = at
				} else if got.err == nil && got.answer.Challenge != nil {
					request = acknowledging(request, got.answer.Challenge.Challenge)
				}
				break waiting
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	if after := sent.Sub(cut); after < 10*time.Second {
		t.Errorf("the registration on the next pinned client sent its batch %s after the cut, want 10 seconds or more, once the stream dropped the two batches the pinned client before left open", after)
	}
}
