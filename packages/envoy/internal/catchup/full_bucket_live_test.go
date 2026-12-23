//go:build natslive

package catchup_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// contextRecordsLimit is the byte limit of the stream of envoy_context_records in a test that fills
// the bucket: room for what the rig stores before the fill, and small, so a fill is quick.
const contextRecordsLimit = 256 << 10

// fullBucketLandingWait is the landing_wait of a replica a full-bucket test starts. A write the full
// bucket refuses answers at its refusal, well inside it; a write that is read back instead answers
// only once its operation's bound, two landing waits and more, has passed.
const fullBucketLandingWait = 5 * time.Second

// limitedContextRecords gives the stream of envoy_context_records the byte limit
// contextRecordsLimit, past which it refuses a new message rather than drop a stored one, as a
// bucket's stream does (rigConfig.store).
func limitedContextRecords(store *topology.Store) {
	if store.Stream != nil && store.Stream.Name == catchuptest.ContextRecordsStream {
		store.Stream.MaxBytes = contextRecordsLimit
		store.Stream.Discard = natsgo.DiscardNew
	}
}

// fillContextRecords fills the bucket of a rig made with limitedContextRecords with keys fill.<n>,
// which no context names, until the bucket refuses every write of the service
// (testnats.FillStream), and checks that a key write then answers bus.ErrBucketFull. free purges
// those keys, so the bucket stores what it refused.
func fillContextRecords(t *testing.T, r *rig) (free func()) {
	t.Helper()
	legacy, err := r.operator.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	fill := "$KV." + native.ContextRecordsBucket + ".fill"
	testnats.FillStream(t, legacy, catchuptest.ContextRecordsStream, fill)
	if _, err := (&bus.Client{Conn: r.operator}).PutKey(testnats.Context(t), native.ContextRecordsBucket, "fill.check", []byte("x")); !errors.Is(err, bus.ErrBucketFull) {
		t.Fatalf("a key write to the filled bucket = %v, want bus.ErrBucketFull", err)
	}
	return func() {
		t.Helper()
		stream, err := r.js.Stream(testnats.Context(t), catchuptest.ContextRecordsStream)
		if err != nil {
			t.Fatalf("open %s: %v", catchuptest.ContextRecordsStream, err)
		}
		if err := stream.Purge(testnats.Context(t), jetstream.WithPurgeSubject(fill+".>")); err != nil {
			t.Fatalf("purge the fill of %s: %v", catchuptest.ContextRecordsStream, err)
		}
	}
}

// commitsOf counts the records of c's head subject that commit change: each whose newest change is
// change with its identity's revision still null, so a later write that repeats the change, such as
// its confirmation, is no commit.
func commitsOf(r *rig, c *contextClient, change string) int {
	r.t.Helper()
	n := 0
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if record.Value != nil && record.Value.Change.ID == change && record.Value.Change.Identity.Revision == nil {
			n++
		}
	}
	return n
}

// unavailableAtOnce fails t unless refusal is unavailable with the one-second retry and came within
// fullBucketLandingWait of sent.
func unavailableAtOnce(t *testing.T, what string, sent time.Time, refusal *native.ContextRefusal) {
	t.Helper()
	waited := time.Since(sent)
	if refusal == nil || refusal.Refused != native.ContextRefusalUnavailable || refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		raw, _ := json.Marshal(refusal)
		t.Errorf("%s answered %s after %s, want unavailable with its one-second retry", what, raw, waited)
		return
	}
	if waited >= fullBucketLandingWait {
		t.Errorf("%s answered unavailable after %s, want it at the bucket's refusal, before landing_wait %s", what, waited, fullBucketLandingWait)
	}
}

// Each ordinary write of envoy_context_records that the full bucket refuses answers unavailable with
// its retry and stores nothing: a follow, an unfollow, the acknowledged first registration of a new
// context, whose creation record comes first, a registration's commit over the one in force, and a
// follow whose landing wait syncs, since its head's record left ENVOY_NOTIFICATIONS. Each answers at
// the refusal, and the bucket stream's last sequence does not move. Once room frees, each retry
// commits its change once.
func TestEachOrdinaryWriteAtAFullBucketStoresNothing(t *testing.T) {
	const newSession, syncSession = "ses_full_bucket_new", "ses_full_bucket_sync"
	r := newRig(t, rigConfig{sessions: []string{newSession, syncSession}, store: limitedContextRecords})
	r.start("a", 0, replicaConfig{env: []string{catchup.LandingWaitSetting + "=" + fullBucketLandingWait.String()}})
	following := r.contextOf(1, rigSession, 0)
	following.registered(alphaTopic, betaTopic)
	following.unfollowed(betaTopic)
	unfollowing := r.contextOf(1, rigSession, 1)
	unfollowing.registered(alphaTopic, betaTopic)
	registering := r.contextOf(1, rigSession, 2)
	registering.registered(alphaTopic, betaTopic)
	syncing := r.contextOf(1, syncSession, 0)
	syncing.registered(alphaTopic, betaTopic)
	syncing.unfollowed(betaTopic)
	fresh := r.contextOf(1, newSession, 0)
	first := fresh.registerRequest(alphaTopic)
	first = acknowledging(first, challenged(t, "the first registration of a new context", fresh.registerWith(first)).Challenge)
	stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range r.writer.Records(syncing.sid, syncing.ctx) {
		if err := stream.DeleteMsg(testnats.Context(t), record.Seq); err != nil {
			t.Fatal(err)
		}
	}
	free := fillContextRecords(t, r)

	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	follow, unfollow, syncFollow := newChangeID(), newChangeID(), newChangeID()
	again := registering.registerRequest(alphaTopic)
	sent := time.Now()
	_, refusal := following.followAs(follow, betaTopic)
	unavailableAtOnce(t, "the follow", sent, refusal)
	sent = time.Now()
	_, refusal = unfollowing.unfollowAs(unfollow, betaTopic)
	unavailableAtOnce(t, "the unfollow", sent, refusal)
	sent = time.Now()
	unavailableAtOnce(t, "the acknowledged first registration", sent, fresh.registerWith(first).Refusal)
	sent = time.Now()
	unavailableAtOnce(t, "the registration again over the one in force", sent, registering.registerWith(again).Refusal)
	sent = time.Now()
	_, refusal = syncing.followAs(syncFollow, betaTopic)
	unavailableAtOnce(t, "the follow whose landing wait syncs", sent, refusal)
	if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != before {
		t.Errorf("the writes the full bucket refused moved its last sequence from %d to %d", before, after)
	}

	free()
	for _, row := range []struct {
		what   string
		c      *contextClient
		change string
		send   func() (bool, any)
	}{
		{"the follow", following, follow, func() (bool, any) {
			result, refusal := following.followAs(follow, betaTopic)
			return result != nil, refusal
		}},
		{"the unfollow", unfollowing, unfollow, func() (bool, any) {
			result, refusal := unfollowing.unfollowAs(unfollow, betaTopic)
			return result != nil, refusal
		}},
		{"the acknowledged first registration", fresh, first.Change, func() (bool, any) {
			answer := fresh.registerWith(retryOf(first))
			return answer.Result != nil, answer
		}},
		{"the registration again", registering, again.Change, func() (bool, any) {
			answer := registering.registerWith(retryOf(again))
			return answer.Result != nil, answer
		}},
		{"the follow whose landing wait syncs", syncing, syncFollow, func() (bool, any) {
			result, refusal := syncing.followAs(syncFollow, betaTopic)
			return result != nil, refusal
		}},
	} {
		if committed, answer := row.send(); !committed {
			raw, _ := json.Marshal(answer)
			t.Errorf("%s sent again once room freed was answered %s, want its commit", row.what, raw)
			continue
		}
		if n := commitsOf(r, row.c, row.change); n != 1 {
			t.Errorf("%s sent again once room freed left %d commits of its change, want one", row.what, n)
		}
	}
}
