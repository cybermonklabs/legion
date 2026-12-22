//go:build natslive

package catchup_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A restore of ENVOY_NOTIFICATIONS dropped the record at which an unfollow of beta committed, and
// kept a later record that repeats the unfollow, as a confirmation or a witness record does. The
// unfollow takes effect at that later record (contextstate's reducer). The pass's clock stands 72
// hours after the head key's write of it, so that record is a commit of the last 72 hours and every
// earlier record, the follow of beta among them, is older: the pass keeps beta's text, which only
// the unfollow touched within 72 hours.
func TestCollectionKeepsTheTextOfAChangeWhoseOwnRecordARestoreDropped(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &passClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	c.followed(betaTopic)
	c.unfollowed(betaTopic)
	unfollow := landedHead(t, r, c)
	own := r.writer.Landed(c.sid, c.ctx, unfollow.Revision)

	repeat := *unfollow.Value
	named := func(id listenerwire.CatchupHeadIdentity) listenerwire.CatchupHeadIdentity {
		if id.Revision == nil {
			revision := unfollow.Revision
			id.Revision = &revision
		}
		return id
	}
	repeat.Registration.Identity, repeat.Change.Identity = named(repeat.Registration.Identity), named(repeat.Change.Identity)
	repeated := r.writer.WriteHead(c.sid, c.ctx, repeat, unfollow.Revision)
	r.writer.Landed(c.sid, c.ctx, repeated)
	stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.DeleteMsg(testnats.Context(t), own); err != nil {
		t.Fatal(err)
	}

	headKey, err := native.ContextHeadKey(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	written := collectionPresent(t, r, headKey)
	if written.Sequence != repeated {
		t.Fatalf("the head key's last write is %d, want the repeat at %d", written.Sequence, repeated)
	}
	at := written.Time.Add(72 * time.Hour)
	clock.held.Store(&at)
	attempt := collectionAttempt(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}), c.ctx)
	if err := attempt.Collect(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	collectionPresent(t, r, collectionTopic(t, c.ctx, betaTopic))
}
