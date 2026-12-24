//go:build natslive

package catchup_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
)

func TestAFollowersReadFindsARefollowWhoseIndexWasMissing(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	c := d.r.contextOf(1, rigSession, 0)
	topic := followsForms[0] + ".>"
	c.registered(topic)
	follower, _ := indexKeysOf(t, c, topic, false)
	loseKey(t, d.r, follower)
	if got := followsPage(t, followers(t, d, followsRequest(followsForms...))); len(got.Followers) != 0 {
		t.Fatalf("lost index still listed %+v", got)
	}
	c.followed(topic)
	got := followsPage(t, followers(t, d, followsRequest(followsForms...)))
	if len(got.Followers) != 1 || got.Followers[0].SessionID != rigSession || !got.Followers[0].Removable {
		t.Fatalf("refollow with repaired index = %+v, want session once and removable", got)
	}
}

func TestAFollowersReadSkipsAnAcceptedTopicWhoseFollowWasCollected(t *testing.T) {
	clock := &collectionClock{}
	d := newDispatchCase(t, rigConfig{}, replicaConfig{now: clock.now})
	c := d.r.contextOf(1, rigSession, 0)
	topic := followsForms[0] + ".>"
	c.registered(topic)
	c.unfollowed(topic)
	clock.advance(73 * time.Hour)
	collector := catchup.NewCollectorForTest(d.a.service, catchup.CollectionAgesForTest{})
	collectionPass(t, collector)
	follower, _ := indexKeysOf(t, c, topic, false)
	marker := collectionDeleted(t, d.r, follower, "72h")
	text := collectionPresent(t, d.r, collectionTopic(t, c.ctx, topic))
	clock.advance(49 * time.Hour)
	collectionPass(t, collector)
	if after := collectionPresent(t, d.r, collectionTopic(t, c.ctx, topic)); after.Sequence <= text.Sequence {
		t.Fatalf("accepted topic text was not stored again: %d -> %d", text.Sequence, after.Sequence)
	}
	if after := collectionDeleted(t, d.r, follower, "72h"); after.Sequence != marker.Sequence {
		t.Fatalf("text refresh rewrote the collected follower index: %d -> %d", marker.Sequence, after.Sequence)
	}
	page := followsPage(t, followers(t, d, followsRequest(followsForms...)))
	if len(page.Followers) != 0 {
		t.Fatalf("accepted but unfollowed topic listed %+v", page)
	}
}
