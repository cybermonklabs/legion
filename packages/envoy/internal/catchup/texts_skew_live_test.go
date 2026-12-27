//go:build natslive

package catchup_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/listenerwire"
)

// A bucket clock behind the notification clock cannot cut off the lookup of a registration
// whose notification record is still within the text lookup's 72 hours.
func TestTextsLookupKeepsRecentRecordsAcrossTheBucketClockSkew(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	c.registered(betaTopic)
	key := catchuptest.HeadKey(t, c.sid, c.ctx)
	clock.advance(72*time.Hour - time.Minute)
	answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		msg, err := leader()
		if err == nil && read.Stream == catchuptest.ContextRecordsStream && read.Subject == key {
			msg.Time = msg.Time.Add(-2 * time.Minute)
		}
		return msg, err
	})
	alpha := topicDigests(t, []string{alphaTopic})
	t.Logf("RACE %d TEST asks alpha", time.Now().UnixMicro())
	if answer := textsOf(t, c, alpha...); answer.Result == nil || !slices.Equal(answer.Result.Texts, []string{alphaTopic}) {
		t.Errorf("the recent registration record under the older bucket timestamp answered %+v, refusal %+v, want alpha's text", answer, answer.Refusal)
	}
	gamma := topicDigests(t, []string{gammaTopic})
	if answer := textsOf(t, c, gamma...); answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalBadRequest {
		t.Errorf("an uncovered digest answered %+v, want bad_request", answer)
	}
	clock.advance(12 * time.Minute)
	if answer := textsOf(t, c, alpha...); answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalBadRequest {
		t.Errorf("the expired registration answered %+v, want bad_request", answer)
	}
}
