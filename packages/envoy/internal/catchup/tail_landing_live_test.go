//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// tailLandingWait is the landing_wait of a replica in the tail check's landing tests: a tail check
// that answers from its reads, or at once, answers well inside it.
const tailLandingWait = 4 * time.Second

// tailLandingConfig is a replica at tailLandingWait with hooks.
func tailLandingConfig(hooks catchup.Hooks) replicaConfig {
	hooks.ClockSkew = new(time.Duration)
	return replicaConfig{hooks: hooks, env: []string{catchup.LandingWaitSetting + "=" + tailLandingWait.String()}}
}

// shortRetention gives ENVOY_NOTIFICATIONS an age limit of a few seconds, so every record of the
// bucket's source leaves it soon after it lands.
func shortRetention(store *topology.Store) {
	if store.Stream != nil && store.Stream.Name == bus.Stream {
		store.Stream.MaxAge = 3 * time.Second
	}
}

// syncPuts counts the puts of h.sync the replicas sent so far, on all their connections.
func syncPuts(t *testing.T, replicas ...*replica) int {
	t.Helper()
	n := 0
	for _, a := range replicas {
		n += a.count(t, native.ContextSyncKeySubject)
	}
	return n
}

// wildcardEmpty waits until ENVOY_NOTIFICATIONS holds no record of the bucket's source.
func wildcardEmpty(t *testing.T, r *rig) {
	t.Helper()
	testwait.Until(t, "every record of the bucket's source to leave "+bus.Stream, func() (uint64, bool) {
		msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), bus.Stream, native.ContextPrefix+">")
		if errors.Is(err, bus.ErrNoMessage) {
			return 0, true
		}
		if err != nil {
			t.Fatal(err)
		}
		return msg.Sequence, false
	})
}

// landingReads is a replica's hook of its landing reads: it tells reads of the armed subject for
// the armed revision.
type landingReads struct {
	armed atomic.Pointer[landingArmed]
	read  chan struct{}
}

type landingArmed struct {
	subject  string
	revision uint64
}

func newLandingReads() *landingReads { return &landingReads{read: make(chan struct{}, 1)} }

func (l *landingReads) reading(_ context.Context, subject string, revision uint64) {
	if armed := l.armed.Load(); armed != nil && armed.subject == subject && armed.revision == revision {
		select {
		case l.read <- struct{}{}:
		default:
		}
	}
}

// tailLanding runs the tail check's landing decision of c's head on a's pinned connection, off the
// test's goroutine.
func tailLanding(t *testing.T, a *replica, c *contextClient) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := catchup.TailLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
		done <- err
	}()
	return done
}

// The tail check proves landing by reads. A landed head's ten tail checks put no h.sync. After one
// head write with the source held, two tail checks on two replicas at once read again, put no sync,
// and answer once the source resumes and sources the head. With the source held past landing_wait,
// a tail check answers unavailable with its retry at landing_wait and puts no sync, and once the
// source resumes its retry answers from the read. After a restore, a head at or below
// restored_through is landed with no wait and no sync.
func TestTailCheckLandingByReads(t *testing.T) {
	t.Run("held source", func(t *testing.T) {
		r := newRig(t, rigConfig{})
		readsA, readsB := newLandingReads(), newLandingReads()
		a := r.start("a", 0, tailLandingConfig(catchup.Hooks{LandingReading: readsA.reading}))
		b := r.start("b", 2, tailLandingConfig(catchup.Hooks{LandingReading: readsB.reading}))
		c := r.contextOf(1, rigSession, 0)
		c.registered(alphaTopic)
		landedHead(t, r, c)
		puts := syncPuts(t, a, b)
		for range 10 {
			registeredTail(t, "a tail check of a landed head", c.tailCheck())
		}
		if n := syncPuts(t, a, b) - puts; n != 0 {
			t.Errorf("ten tail checks of a landed head put %d syncs, want none", n)
		}

		pauseHeadSource(t, r, 1)
		h := r.writer.Head(c.sid, c.ctx)
		revision := r.writer.WriteHead(c.sid, c.ctx, *h.Value, h.Revision)
		for _, reads := range []*landingReads{readsA, readsB} {
			reads.armed.Store(&landingArmed{subject: c.contextSubject(), revision: revision})
		}
		first, second := tailLanding(t, a, c), tailLanding(t, b, c)
		testwait.Receive(t, "replica a's tail check to read the held head", readsA.read)
		testwait.Receive(t, "replica b's tail check to read the held head", readsB.read)
		resumeHeadSource(t, r, 1)
		for name, done := range map[string]<-chan error{"a": first, "b": second} {
			if err := testwait.Receive(t, "replica "+name+"'s tail check", done); err != nil {
				t.Errorf("replica %s's tail check of the head the source held and then sourced: %v", name, err)
			}
		}
		if n := syncPuts(t, a, b) - puts; n != 0 {
			t.Errorf("the tail checks of the held head put %d syncs, want none", n)
		}

		pauseHeadSource(t, r, 1)
		h = r.writer.Head(c.sid, c.ctx)
		r.writer.WriteHead(c.sid, c.ctx, *h.Value, h.Revision)
		sent := time.Now()
		tailUnavailable(t, "the tail check of a head held past landing_wait", c.tailCheck())
		if waited := time.Since(sent); waited < tailLandingWait {
			t.Errorf("the tail check of a head held past landing_wait answered after %s, before landing_wait %s", waited, tailLandingWait)
		}
		if n := syncPuts(t, a, b) - puts; n != 0 {
			t.Errorf("the tail check of a head held past landing_wait put %d syncs, want none", n)
		}
		resumeHeadSource(t, r, 1)
		registeredTail(t, "the retry once the source resumed", c.tailCheck())
		if n := syncPuts(t, a, b) - puts; n != 0 {
			t.Errorf("the retry put %d syncs, want none", n)
		}
	})
	t.Run("restored", func(t *testing.T) {
		r := newRig(t, rigConfig{})
		a := r.start("a", 0, tailLandingConfig(catchup.Hooks{}))
		c := r.contextOf(1, rigSession, 0)
		c.registered(alphaTopic)
		h := landedHead(t, r, c)
		writeBucketRecovery(t, r, r.writer.ContextRecordsIdentity(), h.Revision, 2)
		catchuptest.AttachHeadSource(t, r.cluster, 2, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq+1)
		pauseHeadSource(t, r, 2)
		puts := syncPuts(t, a)
		sent := time.Now()
		if _, err := catchup.TailLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx); err != nil {
			t.Fatalf("the tail check of a head at restored_through %d: %v", h.Revision, err)
		}
		if waited := time.Since(sent); waited >= tailLandingWait {
			t.Errorf("the tail check of a head at restored_through answered after %s, want no wait", waited)
		}
		if n := syncPuts(t, a) - puts; n != 0 {
			t.Errorf("the tail check of a head at restored_through put %d syncs, want none", n)
		}
	})
}

// With retention shortened, every record of the bucket's source leaves ENVOY_NOTIFICATIONS after a
// head lands, and no other write follows: the first tail check answers unavailable at once and its
// replica puts one sync, and once that sync's record lands the retry answers from the read.
func TestTailCheckLandedAndLeft(t *testing.T) {
	r := newRig(t, rigConfig{store: shortRetention})
	a := r.start("a", 0, tailLandingConfig(catchup.Hooks{}))
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	wildcardEmpty(t, r)
	puts := syncPuts(t, a)
	sent := time.Now()
	tailUnavailable(t, "the first tail check once every record left", c.tailCheck())
	if waited := time.Since(sent); waited >= tailLandingWait {
		t.Errorf("the first tail check once every record left answered after %s, want at once, before landing_wait %s", waited, tailLandingWait)
	}
	if n := syncPuts(t, a) - puts; n != 1 {
		t.Fatalf("the first tail check once every record left put %d syncs, want one", n)
	}
	synced, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, native.ContextSyncKeySubject)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the sync's record to land", func() (uint64, bool) {
		sourced := sourcedSync(t, r)
		return sourced, sourced >= synced.Sequence
	})
	registeredTail(t, "the retry once the sync's record landed", c.tailCheck())
}

// Forty tail checks over two replicas, with the source held and every record of the bucket's source
// gone, meet the empty wildcard: each answers unavailable at once, and each replica puts at most one
// sync. A further run restores the bucket while a record of the earlier epoch names a revision above
// a head written after the restore, with no current-epoch record yet: the replica puts its one sync
// and answers unavailable, and so does its retry.
func TestManyTailChecksShareOneSync(t *testing.T) {
	t.Run("empty wildcard", func(t *testing.T) {
		r := newRig(t, rigConfig{store: shortRetention})
		a := r.start("a", 0, tailLandingConfig(catchup.Hooks{}))
		b := r.start("b", 2, tailLandingConfig(catchup.Hooks{}))
		var contexts []*contextClient
		for index := range catchuptest.ContextCap {
			c := r.contextOf(1, rigSession, index)
			c.registered(alphaTopic)
			contexts = append(contexts, c)
		}
		wildcardEmpty(t, r)
		pauseHeadSource(t, r, 1)
		putsA, putsB := syncPuts(t, a), syncPuts(t, b)
		sent := time.Now()
		var answers []<-chan asked[listenerwire.CatchupTailAnswer]
		for n := range 40 {
			c := contexts[n%len(contexts)]
			answers = append(answers, askAsync[listenerwire.CatchupTailAnswer](c, listenerwire.CatchupVerbTail, encode(t, listenerwire.CatchupTailRequest{RequestID: newRequestID()})))
		}
		for _, answer := range answers {
			got := testwait.Receive(t, "a tail check's answer", answer)
			if got.err != nil {
				t.Fatal(got.err)
			}
			tailUnavailable(t, "a tail check that met the empty wildcard", got.answer)
		}
		if waited := time.Since(sent); waited >= tailLandingWait {
			t.Errorf("the forty tail checks answered within %s, want each at once, before landing_wait %s", waited, tailLandingWait)
		}
		if na, nb := syncPuts(t, a)-putsA, syncPuts(t, b)-putsB; na > 1 || nb > 1 {
			t.Errorf("the forty tail checks put %d syncs on replica a and %d on b within landing_wait, want at most one each", na, nb)
		}
	})
	t.Run("an earlier epoch's record above a head written after the restore", func(t *testing.T) {
		r, c := restoredHeadHistory(t, false)
		h := r.writer.Head(c.sid, c.ctx)
		confirmation := *h.Value
		cut := uint64(0)
		for _, record := range r.writer.Records(c.sid, c.ctx) {
			if record.Revision == h.Revision && cut == 0 {
				cut = record.Seq
			}
		}
		stream := r.writer.RegistrationStream()
		confirmation.Registration.Identity.Revision, confirmation.Change.Identity.Revision = new(h.Revision), new(h.Revision)
		confirmation.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: cut, Stream: stream}
		confirmation.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: confirmation.Registration.Identity, ContextRetirementPair: native.ContextRetirementPair{Seq: cut, Stream: stream}}
		r.writer.WriteHead(c.sid, c.ctx, confirmation, h.Revision)
		a := r.start("a", 2, tailLandingConfig(catchup.Hooks{}))
		puts := syncPuts(t, a)
		sent := time.Now()
		tailUnavailable(t, "the tail check over an earlier epoch's records", c.tailCheck())
		if waited := time.Since(sent); waited >= tailLandingWait {
			t.Errorf("the tail check over an earlier epoch's records answered after %s, want at once", waited)
		}
		if n := syncPuts(t, a) - puts; n != 1 {
			t.Errorf("the tail check over an earlier epoch's records put %d syncs, want its replica's one", n)
		}
		tailUnavailable(t, "the retry while the source stays paused", c.tailCheck())
		if n := syncPuts(t, a) - puts; n != 1 {
			t.Errorf("the retry while the source stays paused left %d syncs put, want the one", n)
		}
	})
}

func TestTailChecksDoNotRetryAnUnacknowledgedSharedSync(t *testing.T) {
	for _, committed := range []bool{false, true} {
		name := "dropped_before_commit"
		if committed {
			name = "lost_acknowledgement"
		}
		t.Run(name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			a := r.start("a", 0, tailLandingConfig(catchup.Hooks{}))
			c := r.contextOf(1, rigSession, 0)
			c.registered(alphaTopic)
			ageOutThrough(t, r, r.streamInfo(bus.Stream).State.LastSeq)
			pauseHeadSource(t, r, 1)
			var sent atomic.Int64
			restore := catchup.PinnedClientForTest(a.service).AnswerStoresForTest(func(write bus.StoredWrite, stream func() (bus.StoredAck, error)) (bus.StoredAck, error) {
				if write.Subject != native.ContextSyncKeySubject {
					return stream()
				}
				n := sent.Add(1)
				if n <= 2 {
					if committed {
						if _, err := stream(); err != nil {
							return bus.StoredAck{}, err
						}
					}
					return bus.StoredAck{}, bus.ErrUnacknowledged
				}
				return stream()
			})
			defer restore()
			puts := syncPuts(t, a)
			tailUnavailable(t, "the tail check whose shared sync got no acknowledgement", c.tailCheck())
			tailUnavailable(t, "the next tail check in the same shared window", c.tailCheck())
			if n := sent.Load(); n != 1 {
				t.Errorf("the shared landing window sent %d syncs after a lost acknowledgement, want one", n)
			}
			want := 0
			if committed {
				want = 1
			}
			if n := syncPuts(t, a) - puts; n != want {
				t.Errorf("the proxy recorded %d shared sync sends, want %d", n, want)
			}
		})
	}
}
