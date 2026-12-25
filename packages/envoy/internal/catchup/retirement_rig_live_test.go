//go:build natslive

package catchup_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// retirementLandingWait is landing_wait of a retirementRig's replicas, which a pass waits out once
// while the bucket's source is stopped.
const retirementLandingWait = time.Second

// caseClock is the machine's clock moved on by the spans a test passes. A server stamps a message
// with the machine's clock alone, so on puts such a stamp on the case's clock: moved on by the spans
// that had passed when the message was stored.
type caseClock struct {
	mu    sync.Mutex
	moves []clockMove
}

// clockMove is one move of a caseClock: the machine's time it was made at, and how far ahead of the
// machine's clock the case's stands from then on.
type clockMove struct {
	at    time.Time
	ahead time.Duration
}

func (c *caseClock) now() time.Time { return c.on(time.Now()) }

func (c *caseClock) on(stamp time.Time) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, move := range slices.Backward(c.moves) {
		if !stamp.Before(move.at) {
			return stamp.Add(move.ahead)
		}
	}
	return stamp
}

func (c *caseClock) pass(span time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := len(c.moves); n > 0 {
		span += c.moves[n-1].ahead
	}
	c.moves = append(c.moves, clockMove{at: time.Now().Round(0), ahead: span})
}

// casePass marks the context of a pass the case runs itself.
type casePass struct{}

// retirementRig is the rig of (26) for the cases that date a retirement: R7's own ages, and a clock
// that the case moves on without waiting, which its replicas, ENVOY_NOTIFICATIONS's ts and every
// stored time a replica reads all keep. A case names each moment by its hour, counted from zero, T0. at
// moves the clock and drops each message of ENVOY_NOTIFICATIONS older than its MaxAge, oldest first,
// as the server does, but while expiryLags. Only the case runs a pass: each replica's own collection
// waits until the replica stops. contexts are the contexts it registered, whose heads a restore of
// the bucket compares, started every replica it started, and answer, where set, answers each stream
// message get of a replica in the leader's place, the leader's answer on the case's clock. ahead is
// how far ahead of the case's clock the own clock of each replica that starts next stands.
type retirementRig struct {
	t          *testing.T
	r          *rig
	clock      caseClock
	zero       time.Time
	ahead      time.Duration
	expiryLags bool
	contexts   []*contextClient
	replicas   []*replica
	started    []*replica
	answer     atomic.Pointer[bus.StreamReadAnswer]
}

// newRetirementRig is a retirementRig whose clock stands at hour, with replicas running replicas.
func newRetirementRig(t *testing.T, hour float64, replicas int) *retirementRig {
	t.Helper()
	s := &retirementRig{t: t, r: newRig(t, rigConfig{store: func(store *topology.Store) {
		if store.Stream != nil && store.Stream.Name == bus.Stream {
			store.Stream.MaxAge = catchup.CollectionDeleteAge
		}
	}})}
	s.zero = time.Now().Add(-caseHours(hour))
	s.start(replicas)
	return s
}

func caseHours(hours float64) time.Duration { return time.Duration(hours * float64(time.Hour)) }

// hourOf is the hour of the case at which the server stored a message it stamped stamp.
func (s *retirementRig) hourOf(stamp time.Time) float64 {
	return s.clock.on(stamp).Sub(s.zero).Hours()
}

// at moves the clock on to hour.
func (s *retirementRig) at(hour float64) {
	s.t.Helper()
	span := s.zero.Add(caseHours(hour)).Sub(s.clock.now())
	if span < 0 {
		s.t.Fatalf("the case's clock is past hour %v already, by %s", hour, -span)
	}
	s.clock.pass(span)
	if !s.expiryLags {
		s.expire()
	}
}

// expire drops each message of ENVOY_NOTIFICATIONS older than its MaxAge.
func (s *retirementRig) expire() {
	s.t.Helper()
	ctx, client := testnats.Context(s.t), s.operator()
	info := s.r.streamInfo(bus.Stream)
	keep := info.State.FirstSeq
	for keep <= info.State.LastSeq {
		msg, err := client.NextBySubject(ctx, bus.Stream, ">", keep)
		if errors.Is(err, bus.ErrNoMessage) {
			keep = info.State.LastSeq + 1
			break
		}
		if err != nil {
			s.t.Fatal(err)
		}
		if keep = msg.Sequence; s.clock.now().Sub(s.clock.on(msg.Time)) <= info.Config.MaxAge {
			break
		}
		keep++
	}
	if keep > info.State.FirstSeq {
		s.notifications(func(stream jetstream.Stream) error {
			return stream.Purge(ctx, jetstream.WithPurgeSequence(keep))
		})
	}
}

func (s *retirementRig) operator() *bus.Client { return &bus.Client{Conn: s.r.operator} }

func (s *retirementRig) notifications(change func(jetstream.Stream) error) {
	s.t.Helper()
	stream, err := s.r.js.Stream(testnats.Context(s.t), bus.Stream)
	if err == nil {
		err = change(stream)
	}
	if err != nil {
		s.t.Fatal(err)
	}
}

// start starts n replicas on the case's clock, each at a member of its own.
func (s *retirementRig) start(n int) {
	s.t.Helper()
	hooks := catchup.Hooks{PassEntered: func(ctx context.Context) {
		if ctx.Value(casePass{}) == nil {
			<-ctx.Done()
		}
	}}
	ahead := s.ahead
	configure := func(c *catchup.Config) { c.Now = func() time.Time { return s.clock.now().Add(ahead) } }
	for range n {
		member := len(s.replicas) % len(s.r.cluster.Servers)
		a := s.r.start(fmt.Sprintf("replica-%d", len(s.started)), member, replicaConfig{
			now: s.clock.now, configure: configure, hooks: hooks, env: []string{catchup.LandingWaitSetting + "=" + retirementLandingWait.String()},
		})
		s.replicas, s.started = append(s.replicas, a), append(s.started, a)
		s.watch(a)
	}
}

// stop stops every replica that runs.
func (s *retirementRig) stop() {
	s.t.Helper()
	for _, a := range s.replicas {
		stopReplica(s.t, a)
	}
	s.replicas = nil
}

// watch puts each stored time that a reads on the case's clock, on its storage connection and on the
// pinned connection it holds now.
func (s *retirementRig) watch(a *replica) {
	s.t.Helper()
	pinned, err := catchup.PinnedForTest(a.service)
	if err != nil {
		s.t.Fatalf("replica %s holds no pinned connection: %v", a.name, err)
	}
	catchup.AnswerStoreReadsForTest(a.service, s.read)
	pinned.AnswerStreamReadsForTest(s.read)
}

func (s *retirementRig) read(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
	onClock := func() (bus.SubjectMessage, error) {
		msg, err := leader()
		if err == nil {
			msg.Time = s.clock.on(msg.Time)
		}
		return msg, err
	}
	if answer := s.answer.Load(); answer != nil {
		return (*answer)(read, onClock)
	}
	return onClock()
}

// answers makes answer answer each stream message get of every replica until the function it returns
// is called.
func (s *retirementRig) answers(answer bus.StreamReadAnswer) (restore func()) {
	s.answer.Store(&answer)
	return func() { s.answer.Store(nil) }
}

// register registers the context of index index of rigSession, and returns once its confirmed head
// has landed.
func (s *retirementRig) register(index int) *contextClient {
	s.t.Helper()
	c := s.r.contextOf(1, rigSession, index)
	c.registered(alphaTopic)
	landedHead(s.t, s.r, c)
	s.contexts = append(s.contexts, c)
	return c
}

// commit writes change over c's head as the service commits it: a retirement, or the registration
// that replaces the head, in the bucket's generation now with a null revision. The service would
// first prove the head it replaces landed, by a sync where that head's own record has left.
func (s *retirementRig) commit(c *contextClient, change string, kind listenerwire.CatchupContextChangeKind) catchuptest.StoredHead {
	s.t.Helper()
	h := s.r.writer.Head(c.sid, c.ctx)
	if h.Value == nil {
		s.t.Fatalf("the head of %s holds %+v, want a value to commit over", c.ctx, h)
	}
	v := *h.Value
	contextstate.NameRevisions(&v, h.Revision)
	identity := listenerwire.CatchupHeadIdentity{Origin: s.r.writer.ContextRecordsIdentity()}
	v.StatusBefore, v.Status, v.Retirement, v.Collect = v.Status, listenerwire.CatchupStatusRetired, nil, nil
	v.Change = listenerwire.CatchupHeadChange{ID: change, Identity: identity, Kind: kind, Topics: []listenerwire.CatchupHeadTouch{}}
	if kind == listenerwire.CatchupChangeRegistration {
		v.Status, v.Lost = listenerwire.CatchupStatusRegistered, ""
		v.Registration = listenerwire.CatchupHeadRegistration{ID: change, Identity: identity, Accepted: v.Registration.Accepted, Watermark: v.Registration.Watermark}
	}
	s.r.writer.WriteHead(c.sid, c.ctx, v, h.Revision)
	return s.r.writer.Head(c.sid, c.ctx)
}

// retire commits c's retirement and returns its head, whose record the source stores unless it is
// stopped.
func (s *retirementRig) retire(c *contextClient) catchuptest.StoredHead {
	s.t.Helper()
	return s.commit(c, newChangeID(), listenerwire.CatchupChangeRetirement)
}

// retireLanded is retire, once the source has stored the retirement's record.
func (s *retirementRig) retireLanded(c *contextClient) catchuptest.StoredHead {
	s.t.Helper()
	h := s.retire(c)
	s.landed(c.contextSubject(), h.Revision)
	return h
}

// sync puts h.sync and returns its revision once the source has stored its record.
func (s *retirementRig) sync() uint64 {
	s.t.Helper()
	syncNow(s.t, s.r)
	revision := syncPut(s.t, s.r)
	s.landed(native.ContextSyncSubject, revision)
	return revision
}

// landed waits until the newest record of subject in ENVOY_NOTIFICATIONS names revision and came
// through the epoch the bucket's source reads now, and returns its sequence: a restore of the bucket
// reuses revisions that records of the epochs before it name, and the source of a new epoch stores
// its first record a while after the restore.
func (s *retirementRig) landed(subject string, revision uint64) uint64 {
	s.t.Helper()
	epoch := nextHeadEpoch(s.t, s.r.streamInfo(bus.Stream).Config.Sources) - 1
	want := contextstate.SourceOrigin{Revision: revision, ConsumerHash: contextstate.SourceHash(catchuptest.HeadSourceConsumer(epoch))}
	what := fmt.Sprintf("epoch %d's source to store the record of %s at %d", epoch, subject, revision)
	return testwait.Until(s.t, what, func() (uint64, bool) {
		msg, err := s.operator().LastBySubject(testnats.Context(s.t), bus.Stream, subject)
		if errors.Is(err, bus.ErrNoMessage) {
			return 0, false
		}
		if err != nil {
			s.t.Fatal(err)
		}
		origin, sourced := contextstate.ReadSourceOrigin(headerValueOf(msg.Header, "Nats-Stream-Source"), catchuptest.ContextRecordsStream, "")
		return msg.Sequence, sourced && origin == want
	})
}

// storeFault removes from ENVOY_NOTIFICATIONS the own record of the change change of c alone, as a
// store fault does, and returns the time the record was stored at, on the case's clock.
func (s *retirementRig) storeFault(c *contextClient, change string) time.Time {
	s.t.Helper()
	for _, record := range s.r.writer.Records(c.sid, c.ctx) {
		if record.Value == nil || record.Value.Change.ID != change || !contextstate.OwnRecord(record.Value, record.Revision) {
			continue
		}
		msg, err := s.operator().MessageAt(testnats.Context(s.t), bus.Stream, record.Seq)
		if err != nil {
			s.t.Fatal(err)
		}
		s.notifications(func(stream jetstream.Stream) error { return stream.DeleteMsg(testnats.Context(s.t), record.Seq) })
		return s.clock.on(msg.Time)
	}
	s.t.Fatalf("%s holds no own record of the change %s of %s to remove", bus.Stream, change, c.ctx)
	return time.Time{}
}

// bucketRecords are the bucket's visible recovery records, from the oldest epoch on.
func (s *retirementRig) bucketRecords() []listenerwire.CatchupBucketRecoveryRecord {
	s.t.Helper()
	var records []listenerwire.CatchupBucketRecoveryRecord
	for key, text := range s.r.streamInfo(catchuptest.ContextRecordsStream).Config.Metadata {
		if !strings.HasPrefix(key, listenerwire.CatchupRecoveryMetadataPrefix) {
			continue
		}
		record, err := listenerwire.DecodeCatchup[listenerwire.CatchupBucketRecoveryRecord]([]byte(text))
		if err != nil {
			s.t.Fatalf("the recovery record %s: %v", key, err)
		}
		records = append(records, record)
	}
	slices.SortFunc(records, func(a, b listenerwire.CatchupBucketRecoveryRecord) int { return cmp.Compare(a.Epoch, b.Epoch) })
	return records
}

// restoreForm edits the recovery record of a restore of the bucket before it is written: the record
// as storage's restore writes it over a stream that answers, with its sync failed and no
// landed_through.
type restoreForm func(*listenerwire.CatchupBucketRecoveryRecord)

func syncCompleted(record *listenerwire.CatchupBucketRecoveryRecord) { record.SyncCompleted = true }

func landedThrough(revision uint64) restoreForm {
	return func(record *listenerwire.CatchupBucketRecoveryRecord) { record.LandedThrough = &revision }
}

// cutsTheChain is the form of a restore whose replaced stream does not answer.
func cutsTheChain(record *listenerwire.CatchupBucketRecoveryRecord) {
	record.ReplacedStreamID, record.ChainCut = "", new(true)
}

// detachSource takes the bucket's source off ENVOY_NOTIFICATIONS and returns the epoch a restore
// begins.
func (s *retirementRig) detachSource() uint64 {
	s.t.Helper()
	config := s.r.streamInfo(bus.Stream).Config
	epoch := nextHeadEpoch(s.t, config.Sources)
	config.Sources = nil
	if _, err := s.r.js.UpdateStream(testnats.Context(s.t), config); err != nil {
		s.t.Fatal(err)
	}
	return epoch
}

// restoreRecord is the recovery record that a restore of the bucket writes now, of the stream
// replaced from a snapshot that held the identity previous and ended at boundary, in form.
func (s *retirementRig) restoreRecord(previous, replaced string, boundary, epoch uint64, form ...restoreForm) listenerwire.CatchupBucketRecoveryRecord {
	record := listenerwire.CatchupBucketRecoveryRecord{
		RecoveryID: fmt.Sprintf("test-written-bucket-restore-%d", epoch), PreviousStreamID: previous, StreamID: fmt.Sprintf("bucket-restored-%d", epoch),
		RestoredThrough: boundary, Epoch: epoch, ReplacedStreamID: replaced, StartedAt: s.clock.now().UTC(),
	}
	for _, edit := range form {
		edit(&record)
	}
	return record
}

// attachSource attaches epoch's source of the bucket from the revision start, in place of none, and
// returns once activity has reset its idle age. A nonnegative Active alone means setup has installed
// the subscription, not that its consumer has delivered anything; a decrease shows a message or
// heartbeat reached it. Until then a pass can wait out its landing_wait and leave a head it found due.
func (s *retirementRig) attachSource(epoch, start uint64) {
	s.t.Helper()
	catchuptest.AttachHeadSource(s.t, s.r.cluster, epoch, start)
	previous := time.Duration(-1)
	testwait.Until(s.t, fmt.Sprintf("epoch %d's source to receive a message or heartbeat", epoch), func() (time.Duration, bool) {
		sources := s.r.streamInfo(bus.Stream).Sources
		if len(sources) != 1 {
			previous = -1
			return previous, false
		}
		active := sources[0].Active
		heard := active >= 0 && previous >= 0 && active < previous
		previous = active
		return active, heard
	})
}

// restoreBucket restores the bucket from snapshot as storage's restore does, with every replica
// stopped, and returns the restore's record: the source taken off, the stream made again from the
// snapshot, a loss mark on each registered context's head that the comparison with its newest record
// does not prove unchanged (contextstate.HeadUnchanged), the restore's record beside the snapshot's
// and, unless the record cuts the chain, the replaced stream's, and the next epoch's source from the
// first write after the snapshot (attachSource). Once that source has stored each loss mark, it
// starts as many replicas as it stopped.
func (s *retirementRig) restoreBucket(snapshot bucketSnapshot, form ...restoreForm) listenerwire.CatchupBucketRecoveryRecord {
	s.t.Helper()
	running := len(s.replicas)
	s.stop()
	replaced, chain := s.r.writer.ContextRecordsIdentity(), s.bucketRecords()
	epoch := s.detachSource()
	restoreStreamFrom(s.t, s.r, catchuptest.ContextRecordsStream, snapshot.snapshot)
	s.r.cluster.AwaitStreamStored(s.t, testnats.CatchupStoreAccount, catchuptest.ContextRecordsStream, len(s.r.cluster.Servers), snapshot.boundary)
	record := s.restoreRecord(s.r.writer.ContextRecordsIdentity(), replaced, snapshot.boundary, epoch, form...)
	marks := map[string]uint64{}
	for _, c := range s.contexts {
		if revision, marked := s.markLoss(c, record.SyncCompleted); marked {
			marks[c.contextSubject()] = revision
		}
	}
	if record.ChainCut != nil && *record.ChainCut {
		chain = nil
	}
	writeBucketRecords(s.t, s.r, append(chain, record)...)
	s.attachSource(epoch, snapshot.boundary+1)
	for subject, revision := range marks {
		s.landed(subject, revision)
	}
	s.start(running)
	return record
}

// markLoss writes the loss mark of a restore whose sync completed where synced on c's restored head
// and returns its revision, unless c's newest record proves that head unchanged.
func (s *retirementRig) markLoss(c *contextClient, synced bool) (revision uint64, marked bool) {
	s.t.Helper()
	ctx := testnats.Context(s.t)
	restored, err := s.operator().LastBySubject(ctx, catchuptest.ContextRecordsStream, catchuptest.HeadKey(s.t, c.sid, c.ctx))
	if err != nil {
		s.t.Fatal(err)
	}
	if records := s.r.writer.Records(c.sid, c.ctx); len(records) != 0 {
		newest := records[len(records)-1]
		record, err := s.operator().MessageAt(ctx, bus.Stream, newest.Seq)
		if err != nil {
			s.t.Fatal(err)
		}
		unchanged, err := contextstate.HeadUnchanged(restored.Data, restored.Sequence, record.Data, newest.Revision, synced)
		if err != nil {
			s.t.Fatal(err)
		}
		if unchanged {
			return 0, false
		}
	}
	lost := *s.r.writer.Head(c.sid, c.ctx).Value
	contextstate.NameRevisions(&lost, restored.Sequence)
	lost.Lost = listenerwire.CatchupLostKept
	return s.r.writer.WriteHead(c.sid, c.ctx, lost, restored.Sequence), true
}

// restoreNotifications restores ENVOY_NOTIFICATIONS from archive with every replica stopped, the
// next epoch's source starting at the bucket's revision from (restoreNotificationsUnsourced,
// attachSource), and starts as many replicas as it stopped.
func (s *retirementRig) restoreNotifications(archive testnats.StreamSnapshot, from uint64) {
	s.t.Helper()
	running := len(s.replicas)
	s.stop()
	s.attachSource(restoreNotificationsUnsourced(s.t, s.r, archive), from)
	s.start(running)
}

// counted fails t unless the rig's replicas have counted n store faults since they started.
func (s *retirementRig) counted(n int64) {
	s.t.Helper()
	var got int64
	for _, a := range s.started {
		got += counter(s.t, a.service, catchup.RetirementRecordFaultsSeries)
	}
	if got != n {
		s.t.Fatalf("the case's passes counted %d store faults, want %d", got, n)
	}
}

// missed fails t unless the rig's replicas have counted n persisting read misses of a head subject
// since they started.
func (s *retirementRig) missed(n int64) {
	s.t.Helper()
	var got int64
	for _, a := range s.started {
		got += readMisses(s.t, a.service, catchup.ReadMissHead, catchup.ReadMissPersisting)
	}
	if got != n {
		s.t.Fatalf("the case's passes counted %d persisting read misses of a head subject, want %d", got, n)
	}
}

// pass runs a collection pass of each replica in turn, since two passes that find one head due at
// once write its collection record at one revision and the refused one holds the context.
func (s *retirementRig) pass() {
	s.t.Helper()
	for _, a := range s.replicas {
		s.watch(a)
		before := collectorWaits(s.t, a)
		if err := passCollector(a).Pass(context.WithValue(testnats.Context(s.t), casePass{}, true)); err != nil {
			s.t.Fatalf("replica %s's pass: %v", a.name, err)
		}
		waitedAtMostTwice(s.t, a, "replica "+a.name+"'s pass", before)
	}
}

// bucketLast is the last sequence of the bucket's stream.
func (s *retirementRig) bucketLast() uint64 {
	s.t.Helper()
	return s.r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
}

// decidedNothing fails t where the bucket holds a write after its sequence after other than a sync
// and the keys that no collection deletes (staysAfterCollection): what then wrote decided something
// of a head or its keys, or wrote a time.
func (s *retirementRig) decidedNothing(what string, after uint64) {
	s.t.Helper()
	for from := after + 1; ; {
		msg, err := s.operator().NextBySubject(testnats.Context(s.t), catchuptest.ContextRecordsStream, "$KV."+native.ContextRecordsBucket+".>", from)
		if errors.Is(err, bus.ErrNoMessage) {
			return
		}
		if err != nil {
			s.t.Fatal(err)
		}
		if !staysAfterCollection(msg.Subject) {
			s.t.Fatalf("%s stored %s at %d (%v, %q), want nothing decided: no write but a sync's and of the keys that no collection deletes", what, msg.Subject, msg.Sequence, msg.Header, msg.Data)
		}
		from = msg.Sequence + 1
	}
}

// keeps runs a pass at each of hours and fails t unless each decides nothing.
func (s *retirementRig) keeps(hours ...float64) {
	s.t.Helper()
	for _, hour := range hours {
		s.at(hour)
		before := s.bucketLast()
		s.pass()
		s.decidedNothing(fmt.Sprintf("the pass at hour %v", hour), before)
	}
}

// goes runs a pass at hour and fails t unless it deletes the head key of c, and with it every other
// key of c, since a head goes last.
func (s *retirementRig) goes(c *contextClient, hour float64) {
	s.t.Helper()
	s.at(hour)
	s.pass()
	if h := s.r.writer.Head(c.sid, c.ctx); !h.Marker {
		s.t.Fatalf("the pass at hour %v left the head of %s at %d (%+v), want it deleted", hour, c.ctx, h.Revision, h.Value)
	}
	headMarked(s.t, s.r, c.ctx)
}

// rolledBackRetirement is the schedule of (43m), ended after its second restore and before any pass,
// with one replica running. A context registered 100 hours before is retired at hour 0 while the
// source is stopped, and the snapshot S0 holds that retirement; the registration that replaces it
// half an hour later is the first the source stores, and S1 holds it. The bucket is restored from S1
// at hour 4, its sync completed, and from S0 at hour 5 with a failed sync over a stream that answers.
// It returns the context, whose head holds the retirement again under a loss mark, the retirement as
// it was committed and the change id of the registration that replaced it.
func rolledBackRetirement(t *testing.T) (s *retirementRig, c *contextClient, retired catchuptest.StoredHead, later string) {
	t.Helper()
	s = newRetirementRig(t, -100, 1)
	c = s.register(0)
	s.at(-1)
	pauseHeadSource(t, s.r, 1)
	s.at(0)
	retired = s.retire(c)
	s0 := snapshotBucket(t, s.r)
	s.at(0.5)
	later = newChangeID()
	replaced := s.commit(c, later, listenerwire.CatchupChangeRegistration)
	resumeHeadSource(t, s.r, 1)
	s.landed(c.contextSubject(), replaced.Revision)
	s.at(2)
	s1 := snapshotBucket(t, s.r)
	s.at(4)
	s.restoreBucket(s1, syncCompleted)
	s.sync()
	s.at(5)
	s.restoreBucket(s0)
	s.sync()
	if h := s.r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Change.ID != retired.Value.Change.ID || h.Value.Lost == "" {
		t.Fatalf("the restore from S0 left the head %+v, want the retirement %s under a loss mark", h, retired.Value.Change.ID)
	}
	return s, c, retired, later
}
