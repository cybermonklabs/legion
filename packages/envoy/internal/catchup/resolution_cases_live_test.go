//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

type resolutionCase struct {
	name  string
	build func(t *testing.T, r *rig) resolutionState
}

type resolutionState struct {
	c *contextClient
	// registration is the registration request whose commit the fixture wrote, which a library
	// retries under its change id.
	registration  listenerwire.CatchupRegisterRequest
	want          contextstate.Resolution
	expireThrough uint64
	// unlanded is a fixture whose head source stays paused, so its readers' landing waits run out.
	unlanded bool
	// pairIdentity is the ENVOY_NOTIFICATIONS identity whose registration_stream want's pair names.
	pairIdentity string
	// firstRecord answers each evidence read's message get of the stream's first sequence
	// (Hooks.EvidenceFirstRecord); nil leaves the cluster's answer.
	firstRecord func(ctx context.Context, seq uint64, at *time.Time) (*time.Time, error)
	// missed is each read of the replica's pinned connection that the fixture answers "no message"
	// (missPinnedReads); nil answers none.
	missed func(bus.StreamRead) bool
}

// storedAgo answers each evidence read's message get of the stream's first sequence with a record
// stored age before the test's clock, whatever the get found.
func storedAgo(age time.Duration) func(context.Context, uint64, *time.Time) (*time.Time, error) {
	return func(context.Context, uint64, *time.Time) (*time.Time, error) {
		at := time.Now().Add(-age)
		return &at, nil
	}
}

// acceptingRegistration is unconfirmedRegistration's registration of c accepting topics: it stores
// each topic's text first, and its commit accepts and follows the topics and touches each.
func acceptingRegistration(t *testing.T, r *rig, c *contextClient, topics ...string) (listenerwire.CatchupRegisterRequest, uint64, uint64) {
	t.Helper()
	request := c.registerRequest(topics...)
	accepted := topicDigests(t, topics)
	for i, digest := range accepted {
		text, err := listenerwire.EncodeCatchupTopicText(topics[i])
		if err != nil {
			t.Fatal(err)
		}
		key, err := native.ContextTopicKey(c.sid, c.ctx, digest)
		if err != nil {
			t.Fatal(err)
		}
		r.writer.WriteKey(key, text, 0)
	}
	slices.Sort(accepted)
	touches := []listenerwire.CatchupHeadTouch{}
	for _, digest := range accepted {
		touches = append(touches, listenerwire.CatchupHeadTouch{ContextManifestTopic: native.ContextManifestTopic{Digest: digest, Follows: true}})
	}
	parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, c.projects)
	if err != nil {
		t.Fatal(err)
	}
	creation := r.writer.WriteHead(c.sid, c.ctx, listenerwire.CatchupContextCreation{Create: true}, 0)
	r.writer.Landed(c.sid, c.ctx, creation)
	for i, part := range parts {
		key, err := native.ContextAuthorityKey(c.sid, c.ctx, uint64(i))
		if err != nil {
			t.Fatal(err)
		}
		r.writer.WriteKey(key, part, 0)
	}
	identity := listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}
	value := listenerwire.CatchupContextHead{
		Status: listenerwire.CatchupStatusRegistered, StatusBefore: listenerwire.CatchupStatusUnknown,
		Registration: listenerwire.CatchupHeadRegistration{ID: request.Change, Identity: identity, Accepted: accepted, Watermark: listenerwire.CatchupHeadWatermark{MailboxStreamID: r.writer.MailboxIdentity(), ContextWatermark: native.ContextWatermark{Seq: r.writer.MailboxTail(), At: time.Now()}}},
		Follows:      accepted, Change: listenerwire.CatchupHeadChange{ID: request.Change, Identity: identity, Kind: listenerwire.CatchupChangeRegistration, Topics: touches}, Parts: uint64(len(parts)),
	}
	revision := r.writer.WriteHead(c.sid, c.ctx, value, creation)
	return request, revision, r.writer.Landed(c.sid, c.ctx, revision)
}

func (s resolutionState) expireRecords(t *testing.T, r *rig) {
	t.Helper()
	config := r.streamInfo(bus.Stream).Config
	age, duplicates := config.MaxAge, config.Duplicates
	config.MaxAge, config.Duplicates = 150*time.Millisecond, 100*time.Millisecond
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the test-written history's records to expire", func() (error, bool) {
		_, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), bus.Stream, s.expireThrough)
		return err, errors.Is(err, bus.ErrNoMessage)
	})
	config.MaxAge, config.Duplicates = age, duplicates
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	r.writer.Notification("notifications.github.acme.resolution.issue.1", []byte("after expiry"))
}

func resolutionWant(row uint64, outcome listenerwire.CatchupResolutionOutcome, seq uint64, stream string) contextstate.Resolution {
	v := contextstate.Resolution{CatchupResolutionResult: listenerwire.CatchupResolutionResult{Outcome: outcome, Row: row}}
	if outcome == listenerwire.CatchupResolutionPair {
		v.Pair = &native.ContextRetirementPair{Seq: seq, Stream: stream}
	}
	return v
}

func fillResolutionThrough(t *testing.T, r *rig, seq uint64) {
	t.Helper()
	for r.streamInfo(bus.Stream).State.LastSeq < seq {
		r.writer.Notification("notifications.github.acme.resolution.issue.1", []byte("retained history"))
	}
}

// restoreStreamFrom deletes the stream name and restores it from snapshot. A restore can answer its
// first chunk with no responders; it deletes and restores again, as cmd/listener's
// restoreNotificationStream does.
func restoreStreamFrom(t *testing.T, r *rig, name string, snapshot testnats.StreamSnapshot) {
	t.Helper()
	for attempt := 1; ; attempt++ {
		if err := r.js.DeleteStream(testnats.Context(t), name); err != nil && !errors.Is(err, jetstream.ErrStreamNotFound) {
			t.Fatal(err)
		}
		r.cluster.AwaitMetaApplied(t)
		err := testnats.RestoreStream(testnats.Context(t), r.operator, name, snapshot)
		if err == nil {
			break
		}
		if attempt == 5 {
			t.Fatalf("restore %s, attempt %d: %v", name, attempt, err)
		}
	}
	r.cluster.AwaitStreamApplied(t, testnats.CatchupStoreAccount, name)
}

// attachPausedHeadSource attaches epoch's source of the head keys from start, as
// catchuptest.AttachHeadSource does, with its consumer made paused, so it delivers nothing.
func attachPausedHeadSource(t *testing.T, r *rig, epoch, start uint64) {
	t.Helper()
	filters := []string{}
	for _, transform := range catchuptest.HeadSourceTransforms() {
		filters = append(filters, transform.Source)
	}
	until := time.Now().Add(24 * time.Hour)
	if _, err := r.js.CreatePushConsumer(testnats.Context(t), catchuptest.ContextRecordsStream, jetstream.ConsumerConfig{
		Durable: catchuptest.HeadSourceConsumer(epoch), DeliverSubject: catchuptest.HeadSourceDeliver(epoch), FilterSubjects: filters,
		DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: start, AckPolicy: jetstream.AckFlowControlPolicy, FlowControl: true,
		IdleHeartbeat: time.Second, MaxAckPending: 1024, MaxDeliver: -1, Replicas: 3, PauseUntil: &until,
	}); err != nil {
		t.Fatalf("make the paused source consumer of epoch %d: %v", epoch, err)
	}
	config := r.streamInfo(bus.Stream).Config
	config.Sources = []*jetstream.StreamSource{{
		Name: catchuptest.ContextRecordsStream, SubjectTransforms: catchuptest.HeadSourceTransforms(),
		Consumer: &jetstream.StreamConsumerSource{Name: catchuptest.HeadSourceConsumer(epoch), DeliverSubject: catchuptest.HeadSourceDeliver(epoch)},
	}}
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatalf("give %s the paused source of epoch %d: %v", bus.Stream, epoch, err)
	}
}

// testWrittenResolution writes the resolution fixture mode on a context whose registration accepts
// topics.
func testWrittenResolution(t *testing.T, r *rig, mode string, topics ...string) resolutionState {
	t.Helper()
	wantSeq := uint64(35)
	if mode == "24c first run" || mode == "24c second run" {
		wantSeq = 30
	}
	fillResolutionThrough(t, r, wantSeq-2)
	var archive testnats.StreamSnapshot
	takeArchive := func() {
		config := r.streamInfo(bus.Stream).Config
		without := config
		without.Sources = nil
		if _, err := r.js.UpdateStream(testnats.Context(t), without); err != nil {
			t.Fatal(err)
		}
		var err error
		archive, err = testnats.SnapshotStream(testnats.Context(t), r.operator, bus.Stream)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
			t.Fatal(err)
		}
	}
	if mode == "24e2 rt33" {
		takeArchive()
	}
	c := r.contextOf(1, rigSession, 0)
	request, accepted, seq := acceptingRegistration(t, r, c, topics...)
	if seq != wantSeq {
		t.Fatalf("test-written registration landed at %d, want %d", seq, wantSeq)
	}
	revision := accepted
	h := *r.writer.Head(c.sid, c.ctx).Value
	original := r.writer.NotificationsIdentity()
	old := resolutionStream(t, original)
	state := resolutionState{c: c, registration: request, expireThrough: seq, want: resolutionWant(3, listenerwire.CatchupResolutionPair, seq, old)}
	confirm := func(witness bool) {
		h.Registration.Identity.Revision, h.Change.Identity.Revision = new(accepted), new(accepted)
		h.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: seq, Stream: old}
		if witness {
			h.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: h.Registration.Identity, ContextRetirementPair: native.ContextRetirementPair{Seq: seq, Stream: old}}
		}
		revision = r.writer.WriteHead(c.sid, c.ctx, h, revision)
		state.expireThrough = r.writer.Landed(c.sid, c.ctx, revision)
	}
	restore := func(through uint64, from string) {
		r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{RecoveryID: fmt.Sprintf("test-written-resolution-%d", through), PreviousStreamID: from, StreamID: "resolution-restored", RestoredThrough: through})
	}
	dropAfter33 := func() {
		stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
		if err != nil {
			t.Fatal(err)
		}
		for n := uint64(34); n <= state.expireThrough; n++ {
			if err := stream.DeleteMsg(testnats.Context(t), n); err != nil {
				t.Fatal(err)
			}
		}
	}
	reland := func() uint64 {
		fillResolutionThrough(t, r, 36)
		if got := r.writer.Notification("notifications.github.acme.resolution.issue.2", []byte("new37 belongs to a sibling")); got != 37 {
			t.Fatalf("sibling sequence=%d, want new37", got)
		}
		if mode == "24e1" {
			fillResolutionThrough(t, r, 38)
			takeArchive()
		}
		fillResolutionThrough(t, r, 39)
		catchuptest.AttachHeadSource(t, r.cluster, 2, revision)
		return testwait.Until(t, "the next source to store new40", func() (uint64, bool) {
			for _, record := range r.writer.Records(c.sid, c.ctx) {
				if record.Revision == revision && record.Seq > 33 {
					return record.Seq, true
				}
			}
			return 0, false
		})
	}
	switch mode {
	case "24a":
		confirm(true)
		state.expireRecords(t, r)
		landSync(t, r)
		state.want = resolutionWant(1, listenerwire.CatchupResolutionPair, 35, old)
	case "24b":
		// The follow carries the registration's change id, so only the change's identity tells its
		// first record from the registration's own.
		follow := h
		follow.Registration.Identity.Revision = new(accepted)
		follow.StatusBefore = listenerwire.CatchupStatusRegistered
		follow.Change = listenerwire.CatchupHeadChange{ID: h.Registration.ID, Identity: listenerwire.CatchupHeadIdentity{Origin: h.Change.Identity.Origin}, Kind: listenerwire.CatchupChangeFollow, Topics: []listenerwire.CatchupHeadTouch{}}
		revision = r.writer.WriteHead(c.sid, c.ctx, follow, revision)
		r.writer.Landed(c.sid, c.ctx, revision)
		replay := follow
		replay.Change.Identity.Revision = new(revision)
		revision = r.writer.WriteHead(c.sid, c.ctx, replay, revision)
		state.expireThrough = r.writer.Landed(c.sid, c.ctx, revision)
	case "24c first run":
		confirm(true)
		restore(33, original)
		state.expireRecords(t, r)
		landSync(t, r)
		state.want = resolutionWant(1, listenerwire.CatchupResolutionPair, 30, old)
	case "24c second run":
		restore(33, original)
	case "24d", "24d second run", "24h unknown expired above 33", "28 first record older than the bound", "28 first record younger than the bound", "28 scan ends on no message", "28 first sequence above B + 1":
		if mode != "24d second run" {
			confirm(true)
		}
		dropAfter33()
		restore(33, original)
		landed := reland()
		if landed != 40 {
			t.Fatalf("re-landed record=%d, want new40", landed)
		}
		state.expireThrough = landed
		row := uint64(4)
		if mode == "24d second run" {
			row = 3
		}
		state.want = resolutionWant(row, listenerwire.CatchupResolutionPair, 40, r.writer.RegistrationStream())
		switch mode {
		case "24h unknown expired above 33":
			state.expireRecords(t, r)
			landSync(t, r)
			state.want = resolutionWant(5, listenerwire.CatchupResolutionUnknown, 0, "")
		case "28 first record older than the bound":
			// Older than 72 hours less S for any S, so the fourth row decides nothing though new40
			// carries the registration above B.
			state.firstRecord = storedAgo(72 * time.Hour)
			state.want = resolutionWant(6, listenerwire.CatchupResolutionUnavailable, 0, "")
		case "28 first record younger than the bound":
			state.firstRecord = storedAgo(72*time.Hour - contracts.ClockSkewBound - 10*time.Minute)
		case "28 scan ends on no message":
			subject := c.contextSubject()
			state.missed = func(read bus.StreamRead) bool {
				return read.Stream == bus.Stream && read.Subject == subject && read.Seq == 34
			}
			state.want = resolutionWant(0, listenerwire.CatchupResolutionUnavailable, 0, "")
		case "28 first sequence above B + 1":
			stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			if err := stream.Purge(testnats.Context(t), jetstream.WithPurgeSequence(34)); err != nil {
				t.Fatal(err)
			}
			if first := r.streamInfo(bus.Stream).State.FirstSeq; first <= 34 {
				t.Fatalf("the stream's first sequence is %d after the purge, want above B + 1", first)
			}
			state.want = resolutionWant(5, listenerwire.CatchupResolutionUnknown, 0, "")
		}
	case "24d witness after expiry", "24e1", "24e2 rt36", "24e2 rt33":
		confirm(true)
		if mode == "24e2 rt36" {
			takeArchive()
		}
		dropAfter33()
		restore(33, original)
		landed := reland()
		h.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: h.Registration.Identity, ContextRetirementPair: native.ContextRetirementPair{Seq: landed, Stream: r.writer.RegistrationStream()}}
		revision = r.writer.WriteHead(c.sid, c.ctx, h, revision)
		state.expireThrough = r.writer.Landed(c.sid, c.ctx, revision)
		if mode == "24d witness after expiry" {
			state.want = resolutionWant(1, listenerwire.CatchupResolutionPair, landed, r.writer.RegistrationStream())
			state.expireRecords(t, r)
			landSync(t, r)
			break
		}
		restoreStreamFrom(t, r, bus.Stream, archive)
		admin, err := r.operator.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		retirements := topology.CatchupRetirementsFixedSettings().Config
		if _, err := admin.AddConsumer(bus.Stream, &retirements, natsgo.Context(testnats.Context(t))); err != nil {
			t.Fatalf("make the restored stream's durable %s: %v", retirements.Durable, err)
		}
		through := uint64(33)
		previous := original
		if mode == "24e1" {
			through = 38
			previous = "resolution-restored"
		}
		if mode == "24e2 rt36" {
			through = 36
		}
		r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-later-restore", PreviousStreamID: previous, StreamID: "resolution-later", RestoredThrough: through})
		catchuptest.AttachHeadSource(t, r.cluster, 3, revision)
		state.expireThrough = testwait.Until(t, "the later restore's head record", func() (uint64, bool) {
			for _, record := range r.writer.Records(c.sid, c.ctx) {
				if record.Revision == revision {
					return record.Seq, true
				}
			}
			return 0, false
		})
		if mode == "24e2 rt36" {
			state.want = resolutionWant(2, listenerwire.CatchupResolutionPair, 35, old)
			break
		}
		state.want = resolutionWant(4, listenerwire.CatchupResolutionPair, state.expireThrough, r.writer.RegistrationStream())
	case "12 fourth way":
		state.expireRecords(t, r)
		key := native.ContextSyncKey
		synced := r.writer.WriteKey(key, encode(t, listenerwire.CatchupContextSync{Nonce: newChangeID()}), 0)
		testwait.Until(t, "the read-only landing proof's sync to arrive", func() (uint64, bool) {
			msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), bus.Stream, native.ContextSyncSubject)
			return msg.Sequence, err == nil && msg.Sequence != 0
		})
		if synced <= revision {
			t.Fatal("the sync does not follow the registration")
		}
		state.want = resolutionWant(5, listenerwire.CatchupResolutionUnknown, 0, "")
	case "28 fourth way", "28 empty source":
		state.expireRecords(t, r)
		state.want = resolutionWant(6, listenerwire.CatchupResolutionUnavailable, 0, "")
		if mode == "28 fourth way" {
			// A sibling's records, on another head subject, are the source's first current
			// records, each above the registration's own revision.
			unconfirmedRegistration(t, r, r.contextOf(1, rigSession, 1))
			state.want = resolutionWant(5, listenerwire.CatchupResolutionUnknown, 0, "")
		}
	case "24h unknown excluded confirmation", "24h unknown unreached confirmation", "24h unknown archive of an earlier identity":
		confirm(true)
		state.expireRecords(t, r)
		from := original
		if mode != "24h unknown excluded confirmation" {
			from = "test-written-archive"
		}
		restore(33, from)
		landSync(t, r)
		state.want = resolutionWant(5, listenerwire.CatchupResolutionUnknown, 0, "")
	case "24h witness of another identity":
		confirm(true)
		h.Registration.Witness.Identity.Revision = new(accepted + 1)
		revision = r.writer.WriteHead(c.sid, c.ctx, h, revision)
		r.writer.Landed(c.sid, c.ctx, revision)
		state.want = resolutionWant(0, listenerwire.CatchupResolutionUnavailable, 0, "")
	case "24h witness and birth pair differ":
		confirm(true)
		h.Registration.Witness.Seq = 36
		revision = r.writer.WriteHead(c.sid, c.ctx, h, revision)
		r.writer.Landed(c.sid, c.ctx, revision)
		state.want = resolutionWant(0, listenerwire.CatchupResolutionUnavailable, 0, "")
	case "24h missing identity", "24h corrupt record":
		key, err := native.ContextHeadKey(c.sid, c.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if mode == "24h corrupt record" {
			// The registration stays unconfirmed, so its resolution reaches row 3, whose scan reads
			// the corrupt record once the own record has left.
			h.Registration.Identity.Revision, h.Change.Identity.Revision = new(accepted), new(accepted)
		}
		revision = r.writer.WriteKey(key, []byte(`{"v":2,"status":"registered"}`), revision)
		if mode == "24h corrupt record" {
			corrupt := testwait.Until(t, "the corrupt sourced record to arrive", func() (uint64, bool) {
				msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), bus.Stream, c.contextSubject())
				return msg.Sequence, err == nil && msg.Sequence > state.expireThrough
			})
			revision = r.writer.WriteHead(c.sid, c.ctx, h, revision)
			testwait.Until(t, "the valid head after the corrupt record to land", func() (uint64, bool) {
				msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), bus.Stream, c.contextSubject())
				return msg.Sequence, err == nil && msg.Sequence > corrupt
			})
			stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			if err := stream.DeleteMsg(testnats.Context(t), seq); err != nil {
				t.Fatal(err)
			}
		}
		state.want = resolutionWant(0, listenerwire.CatchupResolutionUnavailable, 0, "")
	case "24h failed history read", "25i lost head with a failed history read":
		if mode == "25i lost head with a failed history read" {
			h.Lost = listenerwire.CatchupLostKept
			revision = r.writer.WriteHead(c.sid, c.ctx, h, revision)
			state.expireThrough = r.writer.Landed(c.sid, c.ctx, revision)
		}
		config := r.streamInfo(bus.Stream).Config
		config.Metadata[listenerwire.CatchupRecoveryMetadataPrefix+"invalid"] = `{"broken":true}`
		if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
			t.Fatal(err)
		}
		state.want = resolutionWant(0, listenerwire.CatchupResolutionUnavailable, 0, "")
	case "24h before the re-landed record":
		confirm(true)
		dropAfter33()
		restore(33, original)
		landSync(t, r)
		state.want = resolutionWant(6, listenerwire.CatchupResolutionUnavailable, 0, "")
	case "24h before the re-landed record, unconfirmed":
		dropAfter33()
		restore(33, original)
		attachPausedHeadSource(t, r, 2, revision)
		// With no record of the new epoch's source to anchor it, a scan of the head subject cannot
		// prove its end, so the read is incomplete before any row decides.
		state.want = resolutionWant(0, listenerwire.CatchupResolutionUnavailable, 0, "")
		state.unlanded = true
	case "24h partial head-subject read":
		state.want = resolutionWant(0, listenerwire.CatchupResolutionUnavailable, 0, "")
	case "24h restore across the reads":
		state.want = resolutionWant(6, listenerwire.CatchupResolutionUnavailable, 0, "")
	default:
		t.Fatalf("unlisted resolution fixture %q", mode)
	}
	if pair := state.want.Pair; pair != nil {
		state.pairIdentity = original
		if pair.Stream != old {
			state.pairIdentity = r.writer.NotificationsIdentity()
		}
		if resolutionStream(t, state.pairIdentity) != pair.Stream {
			t.Fatalf("the fixture %q resolves to %+v, whose stream is neither %s's nor %s's", mode, *pair, original, state.pairIdentity)
		}
	}
	return state
}

// The fixtures of testWrittenResolution, each on a context whose registration accepts alphaTopic, in
// four groups that each test reading them runs as a test of its own, so the shards of
// catchup_natslive_test share the slowest of them out; and the fixtures of (28) that answer the
// evidence read through a hook or a seam of the replica, which only the resolver's own test reads.
var (
	firstPairResolutionCases   = resolutionCasesOf("24a", "24b", "24c first run", "24c second run", "24d")
	laterPairResolutionCases   = resolutionCasesOf("24d second run", "24d witness after expiry", "24e1", "24e2 rt36", "24e2 rt33")
	unavailableResolutionCases = resolutionCasesOf("24h missing identity", "24h witness of another identity", "24h witness and birth pair differ", "24h corrupt record", "24h failed history read", "24h partial head-subject read", "24h before the re-landed record", "24h before the re-landed record, unconfirmed", "24h restore across the reads", "25i lost head with a failed history read")
	unknownResolutionCases     = resolutionCasesOf("24h unknown excluded confirmation", "24h unknown unreached confirmation", "24h unknown expired above 33", "24h unknown archive of an earlier identity", "12 fourth way", "28 first sequence above B + 1", "28 fourth way")
	laterPairEvidenceCases     = resolutionCasesOf("28 first record younger than the bound")
	unavailableEvidenceCases   = resolutionCasesOf("28 first record older than the bound", "28 scan ends on no message", "28 empty source")
)

func resolutionCasesOf(names ...string) []resolutionCase {
	rows := make([]resolutionCase, 0, len(names))
	for _, name := range names {
		rows = append(rows, resolutionCase{name: name, build: func(t *testing.T, r *rig) resolutionState { return testWrittenResolution(t, r, name, alphaTopic) }})
	}
	return rows
}
