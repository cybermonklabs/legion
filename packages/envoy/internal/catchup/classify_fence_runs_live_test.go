//go:build natslive

package catchup_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// partRefused sends request, a part request of verb, on c and fails t unless it is refused with the
// native refusal word; it returns the refusal.
func partRefused(t *testing.T, c *contextClient, verb listenerwire.CatchupVerb, request native.ContextPartRequest, word string) native.ContextRefusal {
	t.Helper()
	body, err := native.EncodeContextPartRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := c.conn.RequestWithContext(testnats.Context(t), c.subject(verb), body)
	if err != nil {
		t.Fatal(err)
	}
	refused, err := native.DecodeContextRefusal(msg.Data)
	if err != nil || refused.Change != request.Change || refused.Refused != word {
		t.Fatalf("the part request %s answered %q (%v), want the refusal %s", request.Change, msg.Data, err, word)
	}
	return refused
}

// A session's own retirement against a retirement whose own record has aged out is refused
// retired (case 23, ninth run): ENVOY_NOTIFICATIONS' age limit is shortened until the retirement's
// record has aged out, and a retirement under a new change id and the retirement in force sent again
// under its own id are each refused naming retired after the landing wait, which may store h.sync
// and nothing else: a retired answer takes no read fence.
func TestASessionsOwnRetirementAgainstARetirementWhoseRecordAgedOutIsRefusedRetired(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, recoveryReplicaConfig())
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	retirement := newChangeID()
	result, refusal := c.retireAs(retirement)
	stored(t, "the retirement", result, refusal)
	ageOutNotifications(t, r, r.streamInfo(bus.Stream).State.LastSeq)
	if records := r.writer.Records(c.sid, c.ctx); len(records) != 0 {
		t.Fatalf("the head subject still holds %d records after the age-out past the retirement's record", len(records))
	}
	revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	counted := fenceCounts(t, a.service, "unknown")
	for _, row := range []struct{ name, change string }{
		{"a retirement under a new change id", newChangeID()},
		{"the retirement in force sent again under its own id", retirement},
	} {
		result, refusal := c.retireAs(row.change)
		contextRefusedAs(t, row.name+" against the retirement whose record aged out", native.ContextRefusalRetired, result, refusal)
	}
	committedNothing(t, r, c, "the retirements against the retirement whose record aged out", revision, before)
	requireFenceCounts(t, a.service, "unknown", counted, nil)
}

// A follow sent again under its own id against a head that carries lost and repeats that follow as
// its newest change, whose own record has aged out, is refused unknown after its landing wait and
// its read fence (case 23, tenth run): it writes no creation, commit, confirmation or witness, only
// the landing wait's sync and one acknowledged fence over the lost head, which ENVOY_NOTIFICATIONS
// holds no copy of.
func TestARetriedFollowOverALostHeadWhoseRecordAgedOutIsRefusedUnknownAfterItsFence(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, recoveryReplicaConfig())
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	follow := newChangeID()
	result, refusal := c.followAs(follow, betaTopic)
	stored(t, "the follow", result, refusal)
	markedLost(t, r, c, listenerwire.CatchupLostKept)
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Change.ID != follow || h.Value.Lost == "" {
		t.Fatalf("the loss mark left the head %+v, want lost over the follow %s", h, follow)
	}
	ageOutNotifications(t, r, r.streamInfo(bus.Stream).State.LastSeq)
	if records := r.writer.Records(c.sid, c.ctx); len(records) != 0 {
		t.Fatalf("the head subject still holds %d records after the age-out past the loss mark's record", len(records))
	}
	revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	counted := fenceCounts(t, a.service, "unknown")
	result, refusal = c.followAs(follow, betaTopic)
	contextRefusedAs(t, "the follow's retry over the lost head whose record aged out", native.ContextRefusalUnknown, result, refusal)
	onlyReadFences(t, r, a, c, "the follow's retry over the lost head whose record aged out", revision, before, counted, 1)
}

// A session's own retirement against a retirement with no lost member whose own record is still
// held and whose registration the resolver gives unknown, in the fourth unknown history of (24h),
// is refused unknown (case 23, eleventh run): the resolver's unknown waits for one acknowledged read
// fence over the retirement, and the retirement writes nothing else but the landing wait's sync.
func TestAnOwnRetirementOverARetirementWhoseRegistrationResolvesUnknownIsRefusedUnknown(t *testing.T) {
	r := newRig(t, rigConfig{})
	c := r.contextOf(1, rigSession, 0)
	revision := unknownRegistration(t, r, c)
	v := *r.writer.Head(c.sid, c.ctx).Value
	v.Status, v.StatusBefore = listenerwire.CatchupStatusRetired, listenerwire.CatchupStatusRegistered
	v.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
	retired := r.writer.WriteHead(c.sid, c.ctx, v, revision)
	r.writer.Landed(c.sid, c.ctx, retired)
	a := r.start("a", 0, replicaConfig{})
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	counted := fenceCounts(t, a.service, "unknown")
	result, refusal := c.retireAs(newChangeID())
	contextRefusedAs(t, "the retirement over the retirement whose registration resolves unknown", native.ContextRefusalUnknown, result, refusal)
	onlyReadFences(t, r, a, c, "the retirement over the retirement whose registration resolves unknown", retired, before, counted, 1)
}

// A part request of a follow in parts against a registered head that carries lost is refused
// unknown once its read fence over the lost head is acknowledged (case 23, twelfth run): it stores
// no text, staged part or head change, only that fence. In its stale-head variant the store seam
// answers the part request's head read with a head that carries lost from before a registration
// without lost: the fence is refused, the request reads the head again and stores the part.
func TestAPartRequestOverALostHeadIsRefusedUnknownAfterItsFence(t *testing.T) {
	text, err := listenerwire.EncodeCatchupTopicText(betaTopic)
	if err != nil {
		t.Fatal(err)
	}
	request := func() native.ContextPartRequest {
		return native.ContextPartRequest{Change: newChangeID(), Items: []native.ContextPartItem{{Kind: native.ContextPartTopicText, Bytes: text}}}
	}
	t.Run("lost", func(t *testing.T) {
		r := newRig(t, rigConfig{})
		a := r.start("a", 0, replicaConfig{})
		c := r.contextOf(1, rigSession, 0)
		c.registered(alphaTopic)
		markedLost(t, r, c, listenerwire.CatchupLostKept)
		revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
		counted := fenceCounts(t, a.service, "unknown")
		partRefused(t, c, listenerwire.CatchupVerbFollow, request(), native.ContextRefusalUnknown)
		if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != before+1 {
			t.Errorf("the part request over the lost head moved the bucket's last sequence from %d to %d, want one read fence", before, after)
		}
		onlyReadFences(t, r, a, c, "the part request over the lost head", revision, before, counted, 1)
	})
	t.Run("stale_head", func(t *testing.T) {
		r := newRig(t, rigConfig{})
		stale := &staleHead{}
		a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BucketWriting: stale.writing, EvidenceStatus: stale.status}})
		c := r.contextOf(1, rigSession, 0)
		answer := staleMessage(lostThenRegistered(t, r, c))
		counted := fenceCounts(t, a.service, "unknown")
		answerPinnedReads(t, a, stale.read)
		stale.arm(t, c, 1, answer, staleRecord(t, r, c, answer))
		collectionPart(c, listenerwire.CatchupVerbFollow, request())
		stale.fencedThenReadAgain(t)
		requireFenceCounts(t, a.service, "unknown", counted, map[string]int64{"refused": 1})
	})
}
