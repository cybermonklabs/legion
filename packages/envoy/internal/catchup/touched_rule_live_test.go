//go:build natslive

package catchup_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

// The collector keeps a topic text while a commit of the last 72 hours touched it, and which record
// took effect as a commit is the shared rule of contextstate's reducer: a record whose change
// identity names its own revision, whatever change id the record before it holds. An unfollow of
// beta commits, a collection record repeats it, and more than 72 hours later by the pass's clock
// the same change id commits again under a new identity, as a retried change whose own record the
// stream no longer holds does. That second commit, younger than 72 hours, touched beta, so the pass
// keeps beta's text, though the record before it names the same change id.
func TestACommitAgainUnderTheSameChangeIDKeepsTheTextItTouched(t *testing.T) {
	const apart = 8 * time.Second
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	c.followed(betaTopic)
	c.unfollowed(betaTopic)
	unfollow := landedHead(t, r, c)
	untilWallClock(t, time.Now().Add(apart))

	repeat := *unfollow.Value
	named := func(id listenerwire.CatchupHeadIdentity) listenerwire.CatchupHeadIdentity {
		if id.Revision == nil {
			revision := unfollow.Revision
			id.Revision = &revision
		}
		return id
	}
	repeat.Registration.Identity, repeat.Change.Identity = named(repeat.Registration.Identity), named(repeat.Change.Identity)
	repeat.Collect = &listenerwire.CatchupHeadCollect{Keys: 1}
	collected := r.writer.WriteHead(c.sid, c.ctx, repeat, unfollow.Revision)
	again := repeat
	again.Collect = nil
	again.StatusBefore = again.Status
	again.Change.Identity = listenerwire.CatchupHeadIdentity{Origin: unfollow.Value.Change.Identity.Origin}
	r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, again, collected))
	clock.offset.Store(int64(72*time.Hour - apart/2))

	attempt := collectionAttempt(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}), c.ctx)
	if err := attempt.Collect(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	collectionPresent(t, r, collectionTopic(t, c.ctx, betaTopic))
}
