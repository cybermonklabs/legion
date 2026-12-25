//go:build natslive

package catchup_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// contextGap is one gap a session's host reports for a context: its kind, and the position of the
// retirement it names, nil for a gap with no position.
type contextGap struct {
	kind     string
	position *native.ContextRetirementPair
}

// gapHost is a session's library with its host, over one context: the library takes the challenge
// that catch-up answers the context, has the host report the gap it stands for, and registers the
// context again only after that report.
type gapHost struct {
	*contextClient
	gaps []contextGap
}

// report is the host's report of the gap that challenge stands for: context_unknown for an unknown
// challenge, with the position the challenge binds.
func (h *gapHost) report(challenge native.ContextChallenge) {
	h.t.Helper()
	if challenge.Challenge.Reason != native.ContextChallengeUnknown {
		h.t.Fatalf("the host was asked to report %+v, want an unknown challenge", challenge.Challenge)
	}
	h.gaps = append(h.gaps, contextGap{kind: native.GapKindContextUnknown, position: challenge.Challenge.Retirement})
}

// toldOfTheGap registers c again after its head, which last held collected, went early, from a
// process of the session that knows nothing of the context, and fails t unless that client is told
// of the loss: its registration and its tail check are each answered the unknown challenge that
// binds the head's deletion marker, its host reports one context_unknown with no position, and the
// context registers only then, by a registration that acknowledges the tail check's challenge. The
// tail check after it names the new registration, never the collected head's.
func (s *retirementRig) toldOfTheGap(c *contextClient, collected catchuptest.StoredHead) {
	s.t.Helper()
	h := &gapHost{contextClient: s.r.contextClient(2, c.sid, c.scope, c.projects...)}
	request := h.registerRequest(alphaTopic)
	answer := h.registerWith(request)
	if answer.Challenge == nil || answer.Challenge.Challenge.Reason != native.ContextChallengeUnknown {
		raw, _ := json.Marshal(answer)
		s.t.Fatalf("the registration of a context whose head was collected early was answered %s, want the unknown challenge", raw)
	}
	bindsHead(s.t, s.r, h.contextClient, "the registration's challenge", *answer.Challenge)
	tail := tailChallenge(s.t, "the tail check of a context whose head was collected early", native.ContextChallengeUnknown, h.tailCheck())
	bindsHead(s.t, s.r, h.contextClient, "the tail check's challenge", tail)
	h.report(tail)
	if want := []contextGap{{kind: native.GapKindContextUnknown}}; !reflect.DeepEqual(h.gaps, want) {
		s.t.Fatalf("the host reported %+v before the context registered again, want one %s with no position", h.gaps, native.GapKindContextUnknown)
	}
	answer, request = h.admit(acknowledging(request, tail.Challenge))
	for range unavailableRetries {
		if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalUnavailable {
			break
		}
		answer, request = h.admit(request)
	}
	replacedBy(s.t, s.r, h.contextClient, "the registration after the host's report", request, admitted(s.t, "the registration after the host's report", answer))
	registered := registeredTail(s.t, "the tail check after the context registered again", h.tailCheck()).Registration
	if registered.Change != request.Change || registered.Change == collected.Value.Registration.ID {
		s.t.Errorf("the tail check after the context registered again names the registration %s, want %s and never the collected head's, %s", registered.Change, request.Change, collected.Value.Registration.ID)
	}
}

// otherKeys is each key of c that holds a value beside its head, hold and budget keys, with the
// hour it was stored at.
func (s *retirementRig) otherKeys(c *contextClient) map[string]float64 {
	s.t.Helper()
	ckey, err := native.ContextCkey(c.sid, c.ctx)
	if err != nil {
		s.t.Fatal(err)
	}
	prefix := "$KV." + native.ContextRecordsBucket + "."
	keys := map[string]float64{}
	for _, filter := range []string{ckey + ".>", listenerwire.CatchupPatternIndexKeyToken + "." + ckey + ".>", listenerwire.CatchupFollowerIndexKeyToken + ".*." + ckey} {
		status, err := s.operator().StreamStatus(testnats.Context(s.t), catchuptest.ContextRecordsStream, prefix+filter)
		if err != nil {
			s.t.Fatal(err)
		}
		for subject := range status.Subjects {
			key := strings.TrimPrefix(subject, prefix)
			if key == ckey+".hold" || key == ckey+".budget" {
				continue
			}
			if msg, held := collectionKey(s.t, s.r, key); held && len(msg.Header["KV-Operation"]) == 0 {
				keys[key] = s.hourOf(msg.Time)
			}
		}
	}
	return keys
}

// goesEarly runs the pass at hour, which must find the head of c due, and fails t unless every other
// key of c, an authority part among them, was stored more than 72 hours before it, the pass deletes
// them all and the head, and it does so less than 72 hours after took, when the record that a store
// fault removed was stored: the early collection that the residual and the remainder name. Neither
// can be told from an age-out, so no pass of the case counts a fault.
func (s *retirementRig) goesEarly(c *contextClient, hour float64, took time.Time) {
	s.t.Helper()
	authority, err := native.ContextAuthorityKey(c.sid, c.ctx, 0)
	if err != nil {
		s.t.Fatal(err)
	}
	keys := s.otherKeys(c)
	if _, held := keys[authority]; !held {
		s.t.Fatalf("the context %s holds the keys %v, want its authority part %s among them", c.ctx, keys, authority)
	}
	for key, stored := range keys {
		if hour-stored <= catchup.CollectionDeleteAge.Hours() {
			s.t.Fatalf("the key %s was stored at hour %.2f, want it more than 72 hours old at hour %v", key, stored, hour)
		}
	}
	s.goes(c, hour)
	for key := range keys {
		collectionDeleted(s.t, s.r, key, "72h")
	}
	if age := s.clock.now().Sub(took); age >= catchup.CollectionDeleteAge {
		s.t.Fatalf("the head went %s after the removed record was stored, want it collected early", age)
	}
	s.counted(0)
}

// noSourcedRecord fails t while ENVOY_NOTIFICATIONS holds a record of the bucket's source.
func (s *retirementRig) noSourcedRecord() {
	s.t.Helper()
	msg, err := s.operator().NextBySubject(testnats.Context(s.t), bus.Stream, native.ContextPrefix+">", 1)
	if !errors.Is(err, bus.ErrNoMessage) {
		s.t.Fatalf("%s holds %+v, %v, want no record of the bucket's source", bus.Stream, msg, err)
	}
}

// retireUnsourced stops the bucket's source while ENVOY_NOTIFICATIONS holds no record of it, and
// commits the retirement of c.
func (s *retirementRig) retireUnsourced(c *contextClient) catchuptest.StoredHead {
	s.t.Helper()
	s.noSourcedRecord()
	pauseHeadSource(s.t, s.r, 1)
	return s.retire(c)
}

// losesItsRecord lands, at hour, the record of retired, the retirement of c that the stopped source
// has not stored, lands a later record, and removes the retirement's as a store fault does. It
// returns when the removed record was stored.
func (s *retirementRig) losesItsRecord(c *contextClient, retired catchuptest.StoredHead, hour float64) time.Time {
	s.t.Helper()
	s.at(hour)
	resumeHeadSource(s.t, s.r, 1)
	s.landed(c.contextSubject(), retired.Revision)
	s.sync()
	return s.storeFault(c, retired.Value.Change.ID)
}

// The gap after an early collection on the record in force, on the schedule of the model's
// resCommit with the source stopped until the head key's own last message is more than 72 hours old,
// since an empty listing of the head's subject proves nothing before. A context registered 96 hours
// before, whose records have all left, is retired at hour 0; its record lands at hour 72.5, a later
// record lands, and a store fault removes the retirement's. The first record held is then past the
// retirement's position, so the pass minutes later finds the head due and deletes it, its other keys
// being older than 72 hours. A client of the session that registers the context again is told
// context_unknown first.
func TestAnEarlyCollectionReportsTheGap44a(t *testing.T) {
	s := newRetirementRig(t, -96, 1)
	c := s.register(0)
	s.at(0)
	retired := s.retireUnsourced(c)
	storedAt := s.losesItsRecord(c, retired, 72.5)
	s.goesEarly(c, 72.6, storedAt)
	s.toldOfTheGap(c, retired)
}

// The gap after an early collection on a copy that landed again, on the schedule of the model's f5:
// ENVOY_NOTIFICATIONS is restored at hour 0 from an archive taken before the retirement's record,
// and stores its first message after the restore at once; the source is held for a day, then lands
// the retirement's copy, which a store fault removes. The approved hold keeps the head while that
// first message is held, and the head goes in the first pass after it has left, a day before the
// copy is 72 hours old.
func TestAnEarlyCollectionReportsTheGap44b(t *testing.T) {
	s := newRetirementRig(t, -1, 1)
	c := s.register(0)
	archive := notificationsArchive(t, s.r)
	s.at(0)
	retired := s.retireLanded(c)
	s.stop()
	epoch := restoreNotificationsUnsourced(t, s.r, archive)
	attachPausedHeadSource(t, s.r, epoch, retired.Revision)
	s.r.writer.Notification("notifications.github.acme.collect.after.restore", []byte("the first message after the restore"))
	s.start(1)
	s.keeps(0.1)
	s.at(24)
	resumeHeadSource(t, s.r, epoch)
	s.landed(c.contextSubject(), retired.Revision)
	s.landed(native.ContextSyncSubject, syncPut(t, s.r))
	copiedAt := s.storeFault(c, retired.Value.Change.ID)
	s.keeps(24.1, 48, 71.9)
	s.goesEarly(c, 72.1, copiedAt)
	s.toldOfTheGap(c, retired)
}

// The gap after an early collection on the record of a later change that the decision's second case
// reads, on the schedule of (43m), the model's r3F2 (rolledBackRetirement), with a store fault on the
// record of the registration that replaced the retirement. That record alone showed that the source
// skipped the retirement, so the next pass takes the first restore's completed sync as proof that it
// landed, finds the first record held past its position and deletes the head at once.
func TestAnEarlyCollectionReportsTheGap44c(t *testing.T) {
	s, c, retired, later := rolledBackRetirement(t)
	storedAt := s.storeFault(c, later)
	s.goesEarly(c, 5.1, storedAt)
	s.toldOfTheGap(c, retired)
}

// The gap after an early collection of the remainder, on the schedule of the model's fBd: a day after
// the registration, with the source held, a retirement commits at hour 0, and the bucket is restored
// from a snapshot that holds it, the sync failed. At hour 24 the first epoch's source stores the
// retirement's record late, a second restore from that snapshot finds the head unchanged by it, and a
// store fault removes it. Nothing then shows the retirement landed, so the named exception dates the
// head from the first restore's started_at, and it goes 72 hours after that, a day before the late
// record is 72 hours old.
func TestAnEarlyCollectionReportsTheGap44d(t *testing.T) {
	s := newRetirementRig(t, -24, 1)
	c := s.register(0)
	registered := s.r.writer.Head(c.sid, c.ctx)
	pauseHeadSource(t, s.r, 1)
	s.at(0)
	retired := s.retire(c)
	snapshot := snapshotBucket(t, s.r)
	s.restoreBucket(snapshot, landedThrough(registered.Revision))
	s.keeps(0.1)
	s.at(24)
	s.sync()
	s.restoreBucket(snapshot, syncCompleted, s.afterALateStore(c, retired.Revision))
	if h := s.r.writer.Head(c.sid, c.ctx); h.Revision != retired.Revision {
		t.Fatalf("the second restore left the head %+v, want the retirement with no loss mark at %d", h, retired.Revision)
	}
	lateAt := s.storeFault(c, retired.Value.Change.ID)
	s.keeps(24.1, 48, 71.9)
	s.goesEarly(c, 72.1, lateAt)
	s.toldOfTheGap(c, retired)
}

// afterALateStore is the form of a restore of the bucket that starts once the source of the first
// epoch, which an earlier restore ended, has stored the record of c's head at revision. A source
// stores such a record from a message in flight when it is taken off, which no test can hold, so the
// first epoch's consumer delivers it again from the stream that this restore makes, before the
// restore writes anything there.
func (s *retirementRig) afterALateStore(c *contextClient, revision uint64) restoreForm {
	return func(record *listenerwire.CatchupBucketRecoveryRecord) {
		s.t.Helper()
		catchuptest.AttachHeadSource(s.t, s.r.cluster, 1, revision)
		s.landed(c.contextSubject(), revision)
		s.detachSource()
		if err := s.r.js.DeleteConsumer(testnats.Context(s.t), catchuptest.ContextRecordsStream, catchuptest.HeadSourceConsumer(1)); err != nil {
			s.t.Fatal(err)
		}
		record.StartedAt = s.clock.now().UTC()
	}
}

// A due head that a young authority part keeps, on the schedule of (44a), with the context's
// authority part stored again at hour 10, as a registration that never commits stores it. The pass
// after the store fault finds the head due and writes its collection record, but keeps it, and the
// context answers a retired or an unknown challenge. The head goes in the first pass after the part
// is 72 hours old, and a client that then reads the context is told context_unknown.
func TestAnEarlyCollectionReportsTheGap44e(t *testing.T) {
	s := newRetirementRig(t, -96, 1)
	c := s.register(0)
	s.at(0)
	retired := s.retireUnsourced(c)
	s.at(10)
	authority, err := native.ContextAuthorityKey(c.sid, c.ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	part := collectionPresent(t, s.r, authority)
	s.r.writer.WriteKey(authority, part.Data, part.Sequence)
	s.losesItsRecord(c, retired, 72.5)
	s.at(72.6)
	s.pass()
	h, held := s.r.writer.Head(c.sid, c.ctx), s.otherKeys(c)
	if _, kept := held[authority]; h.Value == nil || h.Value.Collect == nil || !kept {
		t.Fatalf("the pass at hour 72.6 left the head %+v and the keys %v, want the head found due and kept with its collection record beside the authority part stored at hour 10", h, held)
	}
	what := "the tail check of a due head that a young authority part keeps"
	answer := c.tailCheck()
	if answer.Challenge == nil {
		raw, _ := json.Marshal(answer)
		t.Fatalf("%s was answered %s, want a retired or an unknown challenge", what, raw)
	}
	bindsHead(t, s.r, c, what, answer.Challenge.ContextChallenge)
	s.keeps(76, 81.9)
	s.goes(c, 82.1)
	s.counted(0)
	s.toldOfTheGap(c, retired)
}

// A retirement whose record lands at once and is lost to a store fault, with no earlier record of
// the source held, on the schedule of the model's resCommit. The head key's own last message is
// younger than 72 hours, so the empty listing of its subject shows the fault and dates nothing: the
// first pass counts one fault and keeps the head, and a second pass of the same replica counts none
// more. The head goes once that message is 72 hours old. A restore of ENVOY_NOTIFICATIONS an hour
// before the retirement changes none of this, since a message stored between the two shows that the
// head came after it. A second retirement of the context, whose record is lost too, counts a fault of
// its own.
func TestALostRetirementRecordUnderAYoungHeadKeyIsCountedOnceAndKeepsTheHead(t *testing.T) {
	lost := func(t *testing.T, restored bool) (*retirementRig, *contextClient) {
		s := newRetirementRig(t, -96, 1)
		c := s.register(0)
		if restored {
			s.at(-1)
			s.restoreNotifications(notificationsArchive(t, s.r), s.bucketLast()+1)
			s.r.writer.Notification("notifications.github.acme.collect.after.restore", []byte("the first message after the restore"))
		}
		s.at(0)
		s.noSourcedRecord()
		retired := s.retireLanded(c)
		s.at(1)
		s.sync()
		s.storeFault(c, retired.Value.Change.ID)
		s.counted(0)
		s.keeps(1.1)
		s.counted(1)
		s.keeps(2.1)
		s.counted(1)
		return s, c
	}
	for _, restored := range []bool{false, true} {
		t.Run(fmt.Sprintf("ENVOY_NOTIFICATIONS restored before it %t", restored), func(t *testing.T) {
			s, c := lost(t, restored)
			s.keeps(71.9)
			s.goes(c, 72.1)
			s.counted(1)
		})
	}
	t.Run("a second retirement of the context", func(t *testing.T) {
		s, c := lost(t, false)
		s.at(3)
		registered := s.commit(c, newChangeID(), listenerwire.CatchupChangeRegistration)
		s.landed(c.contextSubject(), registered.Revision)
		retired := s.retireLanded(c)
		s.at(3.1)
		s.sync()
		s.storeFault(c, retired.Value.Change.ID)
		s.keeps(3.2)
		s.counted(2)
		s.keeps(4.2)
		s.counted(2)
	})
}

// A retirement that the stopped source has not stored, of a context whose other records have left: its
// head subject lists nothing under a young head key, which dates nothing and counts no fault, and the
// head joins the pass's fallback sync by its keys older than 72 hours, as each unproved context does.
// Once the source runs again the retirement's record dates the head.
func TestAYoungHeadThatNoRecordShowsJoinsTheFallbackByItsOldKeys(t *testing.T) {
	s := newRetirementRig(t, -96, 1)
	c := s.register(0)
	s.at(0)
	retired := s.retireUnsourced(c)
	before := syncPut(t, s.r)
	s.keeps(1)
	if syncPut(t, s.r) == before {
		t.Fatalf("the pass left h.sync at %d, want a sync put for the unproved head, whose keys are 97 hours old", before)
	}
	resumeHeadSource(t, s.r, 1)
	s.landed(c.contextSubject(), retired.Revision)
	s.keeps(72.9)
	s.goes(c, 73.1)
	s.counted(0)
}

// A retirement that the stopped source had not stored when a restore of the bucket ended its epoch.
// The next epoch's source starts above the retirement's revision and passes it, so the head's subject
// lists nothing under a young head key though no store fault took a record: a pass that meets the
// head before the restore's loss mark counts none, and nor does one that meets the mark.
func TestARetirementRestoredBeforeItsRecordLandsCountsNoStoreFault(t *testing.T) {
	s := newRetirementRig(t, -96, 1)
	c := s.register(0)
	s.at(0)
	retired := s.retireUnsourced(c)
	s.at(1)
	identity, boundary, epoch := s.r.writer.ContextRecordsIdentity(), s.bucketLast(), s.detachSource()
	writeBucketRecords(t, s.r, s.restoreRecord(identity, identity, boundary, epoch))
	catchuptest.AttachHeadSource(t, s.r.cluster, epoch, boundary+1)
	if passed := s.sync(); passed <= retired.Revision {
		t.Fatalf("the restored epoch's source stands at %d, want it past the retirement at %d", passed, retired.Revision)
	}
	if records := s.r.writer.Records(c.sid, c.ctx); len(records) != 0 {
		t.Fatalf("%s holds the records %+v of the retired head, want none", bus.Stream, records)
	}
	s.keeps(1.1)
	s.counted(0)
	mark, _ := s.markLoss(c, false)
	s.landed(c.contextSubject(), mark)
	s.keeps(2.1)
	s.counted(0)
}
