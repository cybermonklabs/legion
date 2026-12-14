//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const recoveryLandingWait = 500 * time.Millisecond

func recoveryReplicaConfig() replicaConfig {
	return replicaConfig{env: []string{catchup.LandingWaitSetting + "=" + recoveryLandingWait.String(), catchup.ClockSkewSetting + "=0s"}}
}

func pauseHeadSource(t *testing.T, r *rig, epoch uint64) {
	t.Helper()
	paused, err := r.js.PauseConsumer(testnats.Context(t), catchuptest.ContextRecordsStream, catchuptest.HeadSourceConsumer(epoch), time.Now().Add(24*time.Hour))
	if err != nil || !paused.Paused {
		t.Fatalf("pause head source %d: %+v, %v", epoch, paused, err)
	}
	awaitHeadSourcePaused(t, r, epoch, true)
}

func resumeHeadSource(t *testing.T, r *rig, epoch uint64) {
	t.Helper()
	resumed, err := r.js.ResumeConsumer(testnats.Context(t), catchuptest.ContextRecordsStream, catchuptest.HeadSourceConsumer(epoch))
	if err != nil || resumed.Paused {
		t.Fatalf("resume head source %d: %+v, %v", epoch, resumed, err)
	}
	awaitHeadSourcePaused(t, r, epoch, false)
}

// awaitHeadSourcePaused waits until the consumer's own leader reports the paused state. The meta
// leader answers a pause or a resume once it proposes the change, before the consumer's leader
// applies it, and a source message written in between waits for the next heartbeat.
func awaitHeadSourcePaused(t *testing.T, r *rig, epoch uint64, want bool) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("head source %d's leader to report paused %v", epoch, want), func() (bool, bool) {
		consumer, err := r.js.PushConsumer(testnats.Context(t), catchuptest.ContextRecordsStream, catchuptest.HeadSourceConsumer(epoch))
		if err != nil {
			t.Fatal(err)
		}
		info, err := consumer.Info(testnats.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		return info.Paused, info.Paused == want
	})
}

func landingSample(t *testing.T, s *catchup.Service, name string) float64 {
	t.Helper()
	out := httptest.NewRecorder()
	s.Handler().ServeHTTP(out, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for line := range strings.Lines(out.Body.String()) {
		if raw, ok := strings.CutPrefix(strings.TrimSpace(line), name+" "); ok {
			value, err := strconv.ParseFloat(raw, 64)
			if err != nil {
				t.Fatal(err)
			}
			return value
		}
	}
	return 0
}

func landingUnavailable(t *testing.T, what string, result asked[changeReply]) {
	t.Helper()
	if result.err != nil {
		t.Fatalf("%s: %v", what, result.err)
	}
	refused := result.answer.Refusal
	if result.answer.Result != nil || refused == nil || refused.Refused != native.ContextRefusalUnavailable || refused.RetryAfterMs != 1000 {
		t.Fatalf("%s = %+v, want unavailable with a 1000 ms retry", what, result.answer)
	}
}

func TestLandingWaitKeepsBothChangesUntilTheSourceResumes(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, recoveryReplicaConfig())
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	pauseHeadSource(t, r, 1)
	waits := counter(t, a.service, catchup.LandingWaitsSeries)
	seconds := landingSample(t, a.service, catchup.LandingSecondsSeries+"_sum")
	observations := counter(t, a.service, catchup.LandingSecondsSeries+"_count")
	first, second := newChangeID(), newChangeID()
	follow := listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: first, Topics: []string{"notifications.github.acme.landing.issue.1"}}
	firstAnswer := askContextAsync[native.ContextCommitAnswer](c, listenerwire.CatchupVerbFollow, encode(t, follow))
	committed := testwait.Until(t, "the follow's head write while its source is paused", func() (catchuptest.StoredHead, bool) {
		h := r.writer.Head(c.sid, c.ctx)
		return h, h.Value != nil && h.Value.Change.ID == first
	})
	unfollow := listenerwire.CatchupUnfollowRequest{RequestID: newRequestID(), Change: second, Topics: follow.Topics}
	secondAnswer := askContextAsync[native.ContextCommitAnswer](c, listenerwire.CatchupVerbUnfollow, encode(t, unfollow))
	landingUnavailable(t, "the committed follow awaiting its source", testwait.Receive(t, "the follow's unavailable answer", firstAnswer))
	landingUnavailable(t, "the unwritten second change", testwait.Receive(t, "the second change's unavailable answer", secondAnswer))
	if h := r.writer.Head(c.sid, c.ctx); h.Revision != committed.Revision || h.Value.Change.ID != first {
		t.Fatalf("the second change overwrote an unlanded head: %+v, want revision %d", h, committed.Revision)
	}
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if record.Value != nil && (record.Value.Change.ID == first || record.Value.Change.ID == second) {
			t.Fatalf("a paused source landed a pending change: %+v", record)
		}
	}
	if got := counter(t, a.service, catchup.LandingWaitsSeries) - waits; got < 2 {
		t.Fatalf("landing waits increased by %d, want both blocked waits counted", got)
	}
	if got := counter(t, a.service, catchup.LandingSecondsSeries+"_count") - observations; got < 2 {
		t.Fatalf("landing duration observations increased by %d, want both waits", got)
	}
	if got := landingSample(t, a.service, catchup.LandingSecondsSeries+"_sum") - seconds; got < 2*recoveryLandingWait.Seconds() {
		t.Fatalf("landing duration increased by %g seconds, want at least %g", got, 2*recoveryLandingWait.Seconds())
	}
	resumeHeadSource(t, r, 1)
	cut := r.writer.Landed(c.sid, c.ctx, committed.Revision)
	result, refusal := c.followAs(first, follow.Topics...)
	if got := stored(t, "the first change's retry", result, refusal); got != cut {
		t.Fatalf("the first retry answered %d, want its original sourced position %d", got, cut)
	}
	result, refusal = c.unfollowAs(second, follow.Topics...)
	secondCut := stored(t, "the second change's retry", result, refusal)
	if secondCut <= cut {
		t.Fatalf("second cut %d is not after first cut %d", secondCut, cut)
	}
	counts := map[string]int{}
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if record.Value != nil {
			counts[record.Value.Change.ID]++
		}
	}
	if counts[first] != 1 || counts[second] != 1 || len(r.writer.Head(c.sid, c.ctx).Value.Follows) != 0 {
		t.Fatalf("resumed changes = %v, want each once and the unfollow in force", counts)
	}
}

func unconfirmedRegistration(t *testing.T, r *rig, c *contextClient) (listenerwire.CatchupRegisterRequest, uint64, uint64) {
	t.Helper()
	request := c.registerRequest()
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
	value := listenerwire.CatchupContextHead{
		Status: listenerwire.CatchupStatusRegistered, StatusBefore: listenerwire.CatchupStatusUnknown,
		Registration: listenerwire.CatchupHeadRegistration{ID: request.Change, Accepted: []string{}, Watermark: listenerwire.CatchupHeadWatermark{Seq: r.writer.MailboxTail(), At: time.Now()}},
		Follows:      []string{}, Change: listenerwire.CatchupHeadChange{ID: request.Change, Kind: listenerwire.CatchupChangeRegistration, Topics: []listenerwire.CatchupHeadTouch{}}, Parts: uint64(len(parts)),
	}
	revision := r.writer.WriteHead(c.sid, c.ctx, value, creation)
	return request, revision, r.writer.Landed(c.sid, c.ctx, revision)
}

func committedBeforeReplicaLoss(t *testing.T, r *rig, c *contextClient) (listenerwire.CatchupRegisterRequest, uint64, uint64) {
	t.Helper()
	a := r.start("lost-replica", 0, recoveryReplicaConfig())
	held := a.proxy.Withhold(catchuptest.HeadKey(t, c.sid, c.ctx), `"stream":"`+r.writer.RegistrationStream()+`"`)
	defer held.Release()
	request := c.registerRequest()
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	body, subject := encode(t, request), c.subject(listenerwire.CatchupVerbRegister)
	done := make(chan error, 1)
	go func() {
		_, err := c.conn.RequestWithContext(ctx, subject, body)
		done <- err
	}()
	testwait.Receive(t, "the first replica's confirmation before its publish reaches NATS", held.Held())
	h := r.writer.Head(c.sid, c.ctx)
	if h.Value == nil || h.Value.Registration.Seq != nil || h.Value.Change.ID != request.Change {
		t.Fatalf("the first replica did not leave its committed, unconfirmed registration: %+v", h)
	}
	cut := r.writer.Landed(c.sid, c.ctx, h.Revision)
	a.proxy.Cut()
	cancel()
	testwait.Receive(t, "the library to lose the first replica's answer", done)
	return request, h.Revision, cut
}

func TestAnExpiredUnconfirmedRegistrationUsesTheProvedFirstSequence(t *testing.T) {
	r := newRig(t, rigConfig{})
	c := r.contextOf(1, rigSession, 0)
	request, _, cut := committedBeforeReplicaLoss(t, r, c)
	config := r.streamInfo(bus.Stream).Config
	// The server refuses an age below the stream's duplicates window, so the window shrinks with it.
	duplicates := config.Duplicates
	config.MaxAge, config.Duplicates = 150*time.Millisecond, 100*time.Millisecond
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the unconfirmed registration's sourced record to expire", func() (error, bool) {
		_, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), bus.Stream, cut)
		return err, errors.Is(err, bus.ErrNoMessage)
	})
	config.MaxAge, config.Duplicates = 0, duplicates
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	first := r.writer.Notification("notifications.github.acme.landing.issue.2", []byte("keeps the first retained sequence distinct from the tail"))
	r.writer.Notification("notifications.github.acme.landing.issue.3", []byte("tail"))
	a := r.start("retry", 2, recoveryReplicaConfig())
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	result := admitted(t, "the expired registration's retry", c.registerWith(retryOf(request)))
	if result.Commit.RegistrationSeq != first || result.Commit.Seq != first || result.Commit.RegistrationStream != r.writer.RegistrationStream() {
		t.Fatalf("expired confirmation = %+v, want first retained sequence %d and the captured stream identity", result.Commit, first)
	}
	h := r.writer.Head(c.sid, c.ctx)
	if h.Value.Registration.Seq == nil || *h.Value.Registration.Seq != first || h.Value.Registration.Stream != result.Commit.RegistrationStream {
		t.Fatalf("confirmation did not persist its descriptor pair: %+v", h)
	}
	sync, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, native.ContextSyncKeySubject)
	if err != nil || sync.Sequence <= before {
		t.Fatalf("quiet registration's expiration was not proved by a new sync: %+v, %v", sync, err)
	}
	landed, _, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
	if err != nil || landed == 0 {
		t.Fatalf("the confirmation itself did not land: %d, %v", landed, err)
	}
	before = r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	again := admitted(t, "the confirmed retry", c.registerWith(retryOf(request)))
	if !sameCommit(result.Commit, again.Commit) || r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq != before {
		t.Fatalf("confirmed retry changed its descriptor or wrote again: first %+v, retry %+v", result.Commit, again.Commit)
	}
}

func TestAnOwnerConfirmationWinsAConcurrentCatchupConfirmation(t *testing.T) {
	r := newRig(t, rigConfig{})
	c := r.contextOf(1, rigSession, 0)
	request, revision, cut := committedBeforeReplicaLoss(t, r, c)
	a := r.start("a", 0, recoveryReplicaConfig())
	key := catchuptest.HeadKey(t, c.sid, c.ctx)
	held := a.proxy.Withhold(key, fmt.Sprintf(`"seq":%d,"stream":`, cut))
	defer held.Release()
	answer := askContextAsync[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, encode(t, retryOf(request)))
	testwait.Receive(t, "catch-up's confirmation to reach its conditional write", held.Held())
	beforeOwner := r.writer.NotificationsIdentity()
	r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-owner-confirmation", PreviousStreamID: beforeOwner, StreamID: "owner-confirmed-stream", RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq})
	ownerStream := r.writer.RegistrationStream()
	value := *r.writer.Head(c.sid, c.ctx).Value
	r.writer.Confirm(c.sid, c.ctx, value, revision, cut)
	ownerRevision := r.writer.Head(c.sid, c.ctx).Revision
	held.Release()
	got := testwait.Receive(t, "the losing confirmer to reread the owner's descriptor", answer)
	if got.err != nil || got.answer.Result == nil {
		t.Fatalf("the losing confirmation did not reread: %+v, %v", got.answer, got.err)
	}
	if got.answer.Result.Commit.RegistrationSeq != cut || got.answer.Result.Commit.RegistrationStream != ownerStream || r.writer.Head(c.sid, c.ctx).Revision != ownerRevision {
		t.Fatalf("the owner's confirmation did not win: %+v, want pair %d/%s and head revision %d", got.answer.Result.Commit, cut, ownerStream, ownerRevision)
	}
	r.writer.SetNotificationsIdentity("a-later-notification-identity")
	for _, member := range []int{0, 2} {
		other := r.contextOf(member, rigSession, 0)
		retry := admitted(t, "retry after notification identity changed", other.registerWith(retryOf(request)))
		if retry.Commit.RegistrationSeq != cut || retry.Commit.RegistrationStream != ownerStream {
			t.Fatalf("retry used the current identity instead of the descriptor: %+v", retry.Commit)
		}
	}
}

func TestLandingIgnoresUnheaderedMessagesAndTheServerRefusesForgedSources(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, recoveryReplicaConfig())
	c := r.contextOf(1, rigSession, 0)
	_, revision, _ := unconfirmedRegistration(t, r, c)
	head := r.writer.Head(c.sid, c.ctx)
	legitimate := r.writer.Records(c.sid, c.ctx)
	header := natsgo.Header(legitimate[len(legitimate)-1].Header).Get("Nats-Stream-Source")
	pauseHeadSource(t, r, 1)
	value := *head.Value
	value.Lost = listenerwire.CatchupContextLossMark("kept")
	pending := r.writer.WriteHead(c.sid, c.ctx, value, revision)
	for _, subject := range []string{c.contextSubject(), native.ContextSyncSubject} {
		body := encode(t, value)
		if subject == native.ContextSyncSubject {
			body = encode(t, listenerwire.CatchupContextSync{Nonce: newChangeID()})
		}
		if _, err := r.js.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: subject, Header: natsgo.Header{"Nats-Stream-Source": {header}}, Data: body}); err == nil {
			t.Fatalf("the server accepted a forged source header on %s", subject)
		}
		r.writer.Notification(subject, body)
	}
	seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
	if err == nil || stale || seq != 0 {
		t.Fatalf("unheadered messages proved an unlanded head: seq %d stale %v error %v", seq, stale, err)
	}
	if r.writer.Head(c.sid, c.ctx).Revision != pending {
		t.Fatal("a landing decision rewrote the pending head")
	}
	resumeHeadSource(t, r, 1)
	want := r.writer.Landed(c.sid, c.ctx, pending)
	seq, stale, err = catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
	if err != nil || stale || seq != want {
		t.Fatalf("the genuine source did not prove landing: seq %d stale %v error %v, want %d", seq, stale, err, want)
	}
}

func TestLandingDoesNotTakeDeleteOrPurgeMarkersForRecords(t *testing.T) {
	for _, operation := range []string{"DEL", "PURGE"} {
		t.Run(operation, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			a := r.start("a", 0, recoveryReplicaConfig())
			cid := contextIDOf(t, rigSession, 0)
			revision := r.writer.WriteHead(rigSession, cid, listenerwire.CatchupContextCreation{Create: true}, 0)
			creation := r.writer.Landed(rigSession, cid, revision)
			header := map[string][]string{"KV-Operation": {operation}, "Nats-TTL": {"72h"}}
			if operation == "PURGE" {
				header["Nats-Rollup"] = []string{"sub"}
			}
			marker, err := (&bus.Client{Conn: r.operator}).PublishIfLastSubjectSequence(testnats.Context(t), catchuptest.ContextRecordsStream, bus.SubjectWrite{Subject: catchuptest.HeadKey(t, rigSession, cid), Header: header}, "", revision)
			if err != nil {
				t.Fatal(err)
			}
			r.writer.Landed(rigSession, cid, marker)
			seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, rigSession, cid)
			if err != nil || stale || seq != 0 {
				t.Fatalf("%s marker became a head record: seq %d stale %v error %v", operation, seq, stale, err)
			}
			if _, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), bus.Stream, creation); err != nil {
				t.Fatalf("%s marker removed an earlier notification: %v", operation, err)
			}
			other := contextIDOf(t, rigSession, 1)
			next := r.writer.WriteHead(rigSession, other, listenerwire.CatchupContextCreation{Create: true}, 0)
			want := r.writer.Landed(rigSession, other, next)
			seq, stale, err = catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, rigSession, other)
			if err != nil || stale || seq != want {
				t.Fatalf("a later context could not land behind %s: %d, %v, %v", operation, seq, stale, err)
			}
		})
	}
}

// A restore of ENVOY_NOTIFICATIONS alone starts the next epoch and writes no bucket recovery
// record: only ENVOY_NOTIFICATIONS's source names the new epoch's consumer, and a head written
// after the restore lands through it.
func TestAHeadLandsThroughTheEpochANotificationsRestoreStarts(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, recoveryReplicaConfig())
	before := contextIDOf(t, rigSession, 0)
	revision := r.writer.WriteHead(rigSession, before, listenerwire.CatchupContextCreation{Create: true}, 0)
	r.writer.Landed(rigSession, before, revision)
	r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{
		RecoveryID: "test-written-notifications-recovery", PreviousStreamID: r.writer.NotificationsIdentity(),
		StreamID: "notifications-after-restore", RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq,
	})
	catchuptest.AttachHeadSource(t, r.cluster, 2, revision+1)
	after := contextIDOf(t, rigSession, 1)
	next := r.writer.WriteHead(rigSession, after, listenerwire.CatchupContextCreation{Create: true}, 0)
	want := r.writer.Landed(rigSession, after, next)
	seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, rigSession, after)
	if err != nil || stale || seq != want {
		t.Fatalf("a head written in the epoch a notifications restore started did not land: seq %d stale %v error %v, want seq %d", seq, stale, err, want)
	}
}

func writeBucketRecovery(t *testing.T, r *rig, previous string, boundary, epoch uint64) {
	t.Helper()
	config := r.streamInfo(catchuptest.ContextRecordsStream).Config
	if config.Metadata == nil {
		config.Metadata = map[string]string{}
	}
	identity := fmt.Sprintf("test-written-bucket-epoch-%d", epoch)
	config.Metadata[bus.StreamIDMetadataKey] = identity
	config.Metadata[listenerwire.CatchupRecoveryMetadataPrefix+identity] = string(encode(t, listenerwire.CatchupBucketRecoveryRecord{
		RecoveryID: "test-written-bucket-recovery", PreviousStreamID: previous, StreamID: identity, RestoredThrough: boundary, Epoch: epoch, SyncCompleted: true,
	}))
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
}

func restoredHeadHistory(t *testing.T, lossMark bool) (*rig, *contextClient, uint64) {
	t.Helper()
	r := newRig(t, rigConfig{})
	c := r.contextOf(1, rigSession, 0)
	_, _, cut := unconfirmedRegistration(t, r, c)
	snapshotHead := r.writer.Head(c.sid, c.ctx)
	config := r.streamInfo(catchuptest.ContextRecordsStream).Config
	config.Metadata = map[string]string{bus.StreamIDMetadataKey: "snapshot-bucket-identity"}
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	boundary := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	snapshot, err := testnats.SnapshotStream(testnats.Context(t), r.operator, catchuptest.ContextRecordsStream)
	if err != nil {
		t.Fatal(err)
	}
	lost := *snapshotHead.Value
	lost.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Kind: listenerwire.CatchupChangeFollow, Topics: []listenerwire.CatchupHeadTouch{}}
	lostRevision := snapshotHead.Revision
	for range 5 {
		lostRevision = r.writer.WriteHead(c.sid, c.ctx, lost, lostRevision)
		r.writer.Landed(c.sid, c.ctx, lostRevision)
	}
	config = r.streamInfo(bus.Stream).Config
	config.Sources = nil
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	if err := r.js.DeleteStream(testnats.Context(t), catchuptest.ContextRecordsStream); err != nil {
		t.Fatal(err)
	}
	r.cluster.AwaitMetaApplied(t)
	if err := testnats.RestoreStream(testnats.Context(t), r.operator, catchuptest.ContextRecordsStream, snapshot); err != nil {
		t.Fatal(err)
	}
	r.cluster.AwaitStreamApplied(t, testnats.CatchupStoreAccount, catchuptest.ContextRecordsStream)
	if lossMark {
		restored := *snapshotHead.Value
		restored.Lost = listenerwire.CatchupLostKept
		r.writer.WriteHead(c.sid, c.ctx, restored, snapshotHead.Revision)
	}
	writeBucketRecovery(t, r, "snapshot-bucket-identity", boundary, 2)
	catchuptest.AttachHeadSource(t, r.cluster, 2, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq+1)
	pauseHeadSource(t, r, 2)
	return r, c, cut
}

func TestRestoredHeadsUseTheBucketBoundaryAndPreRestoreHistoryWithoutSync(t *testing.T) {
	for _, lossMark := range []bool{false, true} {
		t.Run(fmt.Sprintf("loss-mark-%t", lossMark), func(t *testing.T) {
			r, c, original := restoredHeadHistory(t, lossMark)
			a := r.start("restored", 2, recoveryReplicaConfig())
			before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
			if err != nil || stale || seq != 0 {
				t.Fatalf("restored snapshot value was not proved landed: seq %d stale %v error %v", seq, stale, err)
			}
			if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != before {
				t.Fatalf("restored value needed a sync: bucket sequence %d -> %d", before, after)
			}
			if lossMark {
				confirmed, err := catchup.ConfirmHeadForTest(testnats.Context(t), a.service, c.sid, c.ctx)
				if err != nil || confirmed.Lost != "kept" || confirmed.Registration.Seq == nil {
					t.Fatalf("restored confirmation lost the loss mark: %+v, %v", confirmed, err)
				}
				if *confirmed.Registration.Seq != original {
					t.Fatalf("retained registration was confirmed at %d, want its own pre-restore record %d", *confirmed.Registration.Seq, original)
				}
			}
		})
	}
}

func TestPreRestoreHistoryCannotLandANewRegistrationOrCollection(t *testing.T) {
	for _, collection := range []bool{false, true} {
		t.Run(fmt.Sprintf("collection-%t", collection), func(t *testing.T) {
			r, c, _ := restoredHeadHistory(t, true)
			a := r.start("a", 2, recoveryReplicaConfig())
			h := r.writer.Head(c.sid, c.ctx)
			if collection {
				value := *h.Value
				value.Collect = &listenerwire.CatchupHeadCollect{Keys: 1}
				r.writer.WriteHead(c.sid, c.ctx, value, h.Revision)
				seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
				if err == nil || stale || seq != 0 {
					t.Fatalf("old history falsely landed a new lost-head collection: seq %d stale %v error %v", seq, stale, err)
				}
			} else {
				request := c.registerRequest()
				reply := c.registerWith(request)
				if reply.Result != nil || reply.Refusal == nil || reply.Refusal.Refused != native.ContextRefusalUnavailable || reply.Refusal.RetryAfterMs != 1000 {
					t.Fatalf("old history falsely landed a new registration: %+v", reply)
				}
				current := r.writer.Head(c.sid, c.ctx)
				if current.Value.Change.ID != request.Change || current.Value.Lost != "" || current.Value.Registration.Seq != nil {
					t.Fatalf("the new registration was not left committed and unconfirmed: %+v", current)
				}
			}
			pending := r.writer.Head(c.sid, c.ctx)
			previousTail := r.streamInfo(bus.Stream).State.LastSeq
			resumeHeadSource(t, r, 2)
			want := testwait.Until(t, "the new epoch to source the pending write", func() (uint64, bool) {
				for _, record := range r.writer.Records(c.sid, c.ctx) {
					if record.Seq > previousTail && record.Revision == pending.Revision {
						return record.Seq, true
					}
				}
				return 0, false
			})
			seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
			if err != nil || stale || seq != want {
				t.Fatalf("new epoch did not land its pending write: seq %d stale %v error %v, want %d", seq, stale, err, want)
			}
		})
	}
}

func TestALateEarlierConsumerHashRemainsPreRestoreHistory(t *testing.T) {
	r := newRig(t, rigConfig{})
	c := r.contextOf(1, rigSession, 0)
	_, _, _ = unconfirmedRegistration(t, r, c)
	before := r.writer.Head(c.sid, c.ctx)
	oldSource := r.streamInfo(bus.Stream).Config.Sources[0]
	pauseHeadSource(t, r, 1)
	value := *before.Value
	value.Lost = listenerwire.CatchupContextLossMark("kept")
	revision := r.writer.WriteHead(c.sid, c.ctx, value, before.Revision)
	writeBucketRecovery(t, r, "earlier-bucket-identity", before.Revision, 2)
	config := r.streamInfo(bus.Stream).Config
	config.Sources = nil
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	catchuptest.AttachHeadSource(t, r.cluster, 2, revision+1)
	pauseHeadSource(t, r, 2)
	// Reattach the paused old consumer only to deliver its already pending history after epoch 2.
	config = r.streamInfo(bus.Stream).Config
	config.Sources = append(config.Sources, oldSource)
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	resumeHeadSource(t, r, 1)
	late := r.writer.Landed(c.sid, c.ctx, revision)
	records := r.writer.Records(c.sid, c.ctx)
	if late <= records[1].Seq || natsgo.Header(records[len(records)-1].Header).Get("Nats-Stream-Source") == "" {
		t.Fatal("the earlier consumer did not deliver a real sourced message after epoch 2 attached")
	}
	// Once it has delivered that history, the old consumer must not source later syncs as well:
	// two live sources would race to put the newest sync record.
	pauseHeadSource(t, r, 1)
	a := r.start("a", 2, recoveryReplicaConfig())
	seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
	if err == nil || stale || seq != 0 {
		t.Fatalf("late old-epoch message became a current record: seq %d stale %v error %v", seq, stale, err)
	}
	resumeHeadSource(t, r, 2)
	seq, stale, err = catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
	if err != nil || stale || seq != 0 {
		t.Fatalf("current-epoch sync did not classify the late message as pre-restore history: seq %d stale %v error %v", seq, stale, err)
	}
}

func TestLandingRequiresReadableValidBucketRecoveryMetadata(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, recoveryReplicaConfig())
	c := r.contextOf(1, rigSession, 0)
	_, _, _ = unconfirmedRegistration(t, r, c)
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	held := a.proxy.Withhold("$JS.API.STREAM.INFO."+catchuptest.ContextRecordsStream, "")
	defer held.Release()
	ctx, cancel := context.WithCancel(testnats.Context(t))
	done := make(chan error, 1)
	go func() {
		_, _, err := catchup.AwaitHeadLandingForTest(ctx, a.service, c.sid, c.ctx)
		done <- err
	}()
	testwait.Receive(t, "the bucket recovery metadata read", held.Held())
	cancel()
	if err := testwait.Receive(t, "the failed metadata read's landing error", done); err == nil {
		t.Fatal("an unread recovery state authorized landing")
	}
	held.Release()
	config := r.streamInfo(catchuptest.ContextRecordsStream).Config
	config.Metadata = map[string]string{bus.StreamIDMetadataKey: "invalid-recovery", listenerwire.CatchupRecoveryMetadataPrefix + "invalid-recovery": `{"recovery_id":"missing-bucket-facts","previous_stream_id":"previous","stream_id":"invalid-recovery","restored_through":9007199254740991}`}
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	if _, _, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx); err == nil {
		t.Fatal("invalid bucket recovery metadata authorized landing")
	}
	if got := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; got != before {
		t.Fatalf("a failed metadata read guessed a sync or a landing write: %d -> %d", before, got)
	}
}

func TestConfirmationKeepsEachLossMark(t *testing.T) {
	for _, mark := range []listenerwire.CatchupContextLossMark{"kept", "stale"} {
		t.Run(string(mark), func(t *testing.T) {
			r := newRig(t, rigConfig{})
			a := r.start("a", 0, recoveryReplicaConfig())
			c := r.contextOf(1, rigSession, 0)
			_, revision, cut := unconfirmedRegistration(t, r, c)
			value := *r.writer.Head(c.sid, c.ctx).Value
			value.Lost = mark
			marked := r.writer.WriteHead(c.sid, c.ctx, value, revision)
			r.writer.Landed(c.sid, c.ctx, marked)
			confirmed, err := catchup.ConfirmHeadForTest(testnats.Context(t), a.service, c.sid, c.ctx)
			if err != nil || confirmed.Lost != mark || confirmed.Registration.Seq == nil || *confirmed.Registration.Seq != cut {
				t.Fatalf("confirmation changed the loss mark or the original registration position: %+v, %v", confirmed, err)
			}
			stored := r.writer.Head(c.sid, c.ctx)
			if stored.Value.Lost != mark || !slices.Equal(stored.Value.Follows, value.Follows) {
				t.Fatalf("confirmation did not persist the lost head unchanged: %+v", stored)
			}
			if answer := c.tailCheck(); answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnknown {
				t.Fatalf("the confirmed lost head did not stay unknown: %+v", answer)
			}
		})
	}
}
