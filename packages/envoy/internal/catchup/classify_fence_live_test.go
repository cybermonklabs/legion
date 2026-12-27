//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"maps"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// staleHead serves a replica, on its pinned connection, one context's head from before a later
// write of it, as a leader that lost its quorum holding that head would, from the reader's from-th
// read of the head key on until the replica's read fence of the context: until the replica is about
// to send a read fence of the context's session (catchup.Hooks.BucketWriting) or, over a head read
// as no message, to write the fence through the guard on the head key (catchup.Hooks.GuardWriting).
// Until the fence it answers every read of the head key with that head, and every read of the head
// subject's newest record in ENVOY_NOTIFICATIONS, the landing check's read, with the newest record
// at or below that head's revision: the head's own record where the stream still holds it, so the
// landing check finds that head landed and never reads a later one. A forward read of the head
// subject goes to the leader, and so does the newest read that shows its end
// (bus.Client.NextBySubject). Its subject index lists neither the head subject's later records nor,
// after a head read that answered no message, the head key. From the fence on every read goes to the
// leader. It counts the head key's reads, and records each class a reader decides of the context
// (catchup.Hooks.Classified) and each read fence the guard writes over its head key.
type staleHead struct {
	mu             sync.Mutex
	sid, cid       string
	headKey        string
	contextSubject string
	fenceSubject   string
	from           int
	answer         func() (bus.SubjectMessage, error)
	record         func() (bus.SubjectMessage, error)
	reads          int
	fencedAt       int
	fenced         bool
	// scanEnded is whether the leader answered the last read of the head subject, a forward one, "no
	// message", so that the next read of its newest record shows that read's end.
	scanEnded bool
	classes   []decidedClass
	guarded   bool
}

// decidedClass is a class a reader decided from the head at revision, and whether it decided it
// after the fence.
type decidedClass struct {
	revision uint64
	class    catchup.Class
	fenced   bool
}

// hooks are the replica hooks the seam reads the replica's work through.
func (s *staleHead) hooks() catchup.Hooks {
	return catchup.Hooks{BucketWriting: s.writing, EvidenceStatus: s.status, Classified: s.classified, GuardWriting: s.guarding}
}

// arm answers c's head-key reads from the from-th on with answer, and the reads of its head
// subject's newest record with record, until c's session's next fence.
func (s *staleHead) arm(t *testing.T, c *contextClient, from int, answer, record func() (bus.SubjectMessage, error)) {
	t.Helper()
	subject, err := native.ContextSubject(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sid, s.cid = c.sid, c.ctx
	s.headKey, s.contextSubject, s.fenceSubject = catchuptest.HeadKey(t, c.sid, c.ctx), subject, fenceSubject(t, c.sid)
	s.from, s.answer, s.record, s.reads, s.fencedAt, s.fenced = from, answer, record, 0, 0, false
	s.scanEnded, s.classes, s.guarded = false, nil, false
}

// writing is the replica's BucketWriting hook: a fence of the armed session's key ends the stale
// answers.
func (s *staleHead) writing(_ context.Context, subject string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.answer != nil && subject == s.fenceSubject && !s.fenced {
		s.fenced, s.fencedAt = true, s.reads
	}
}

func (s *staleHead) read(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
	s.mu.Lock()
	head := s.answer != nil && read.Stream == catchuptest.ContextRecordsStream && read.Subject == s.headKey && read.Seq == 0
	if head {
		s.reads++
	}
	subject := s.answer != nil && read.Stream == bus.Stream && read.Subject == s.contextSubject
	record := subject && read.Seq == 0 && !s.scanEnded
	if subject {
		s.scanEnded = false
	}
	stale := !s.fenced && s.reads >= s.from
	answer := s.answer
	if record {
		answer = s.record
	}
	s.mu.Unlock()
	if stale && (head || record) {
		return answer()
	}
	msg, err := leader()
	if subject && read.Seq != 0 && errors.Is(err, bus.ErrNoMessage) {
		s.mu.Lock()
		s.scanEnded = true
		s.mu.Unlock()
	}
	return msg, err
}

// status is the replica's EvidenceStatus hook: while the stale answers last, the subject index
// holds none of the head subject's later records and, after a head read that answered no message,
// no head key, neither of which the stale leader holds.
func (s *staleHead) status(_ context.Context, subject string, status bus.StreamStatus) (bus.StreamStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.answer == nil || s.fenced || s.reads < s.from || subject != s.contextSubject && subject != s.headKey {
		return status, nil
	}
	status.Subjects = maps.Clone(status.Subjects)
	delete(status.Subjects, subject)
	return status, nil
}

// classified is the replica's Classified hook.
func (s *staleHead) classified(_ context.Context, sid, cid string, revision uint64, class catchup.Class) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.answer != nil && sid == s.sid && cid == s.cid {
		s.classes = append(s.classes, decidedClass{revision: revision, class: class, fenced: s.fenced})
	}
}

// guarding is the replica's GuardWriting hook: a read fence through the guard on the armed head key
// is the fence over a head read as no message, and it ends the stale answers here, since where the
// guard's reads that follow find the leader's head they refuse the fence before any send, which
// BucketWriting never sees.
func (s *staleHead) guarding(_ context.Context, kind, subject string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.answer != nil && kind == "read-fence" && subject == s.headKey {
		s.guarded = true
		if !s.fenced {
			s.fenced, s.fencedAt = true, s.reads
		}
	}
}

// tookFence fails t now unless the reader reached row with the run's head, the head the seam serves,
// before its fence, and only then reads the fence: the last class decided before the fence, or in
// the whole run where no fence came, is row's of that head, by the resolver's row resolver where
// resolver is not 0, and the fence came once the reader had read that head. A reader sent back to
// read the head again decides no class, so one that loops on the head fails at the row, as one that
// reaches another row does. Row 0 is a site that decides from its own head read with no class, so
// no class of the run's head comes before its fence. A fence over a head read as no message goes
// through the guard.
func (s *staleHead) tookFence(t *testing.T, row int, resolver uint64) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	revision := s.runRevision()
	var before []decidedClass
	for _, d := range s.classes {
		if !d.fenced {
			before = append(before, d)
		}
	}
	switch {
	case row == 0:
		for _, d := range before {
			if d.revision == revision {
				t.Fatalf("a reader classified the run's head at %d by row %d before the fence, want the site's own head read to take it", revision, d.class.Row)
			}
		}
	case len(before) == 0:
		t.Fatalf("no reader classified the context before the fence (fenced %v, %d head reads), want row %d, the resolver's row %d, of the run's head at %d", s.fenced, s.reads, row, resolver, revision)
	default:
		last := before[len(before)-1]
		if last.revision != revision || last.class.Row != row || resolver != 0 && last.class.Resolution.Row != resolver {
			t.Fatalf("the class before the fence is row %d, the resolver's row %d, of the head at %d, want row %d, the resolver's row %d, of the run's head at %d",
				last.class.Row, last.class.Resolution.Row, last.revision, row, resolver, revision)
		}
	}
	if !s.fenced || s.fencedAt < s.from {
		t.Fatalf("the reader fenced %v after %d head reads, want a fence once it had read the run's head at %d, its read %d", s.fenced, s.fencedAt, revision, s.from)
	}
	if revision == 0 && !s.guarded {
		t.Fatalf("the fence over the head read as no message made no read-fence write through the guard on %s", s.headKey)
	}
}

// firstClassIs fails t now unless the first class a reader decided of the context in the run is row
// of the run's head, by the resolver's row resolver where resolver is not 0, and came before the
// fence. tookFence reads only the last class before the fence, which a reader can reach after first
// deciding another row, writing over the head and reading it again.
func (s *staleHead) firstClassIs(t *testing.T, row int, resolver uint64) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	revision := s.runRevision()
	if len(s.classes) == 0 {
		t.Fatalf("no reader classified the context in the run (fenced %v, %d head reads), want row %d, the resolver's row %d, of the run's head at %d first", s.fenced, s.reads, row, resolver, revision)
	}
	first := s.classes[0]
	if first.fenced || first.revision != revision || first.class.Row != row || resolver != 0 && first.class.Resolution.Row != resolver {
		t.Fatalf("the first class in the run is row %d, the resolver's row %d, of the head at %d (after the fence %v), want row %d, the resolver's row %d, of the run's head at %d before the fence",
			first.class.Row, first.class.Resolution.Row, first.revision, first.fenced, row, resolver, revision)
	}
}

// runRevision is the revision of the run's head, the head the seam serves, 0 for a head read as no
// message. The caller holds s.mu.
func (s *staleHead) runRevision() uint64 {
	msg, err := s.answer()
	if err != nil {
		return 0
	}
	return msg.Sequence
}

// currentAfterFence fails t now unless a reader classified the context after the fence and each
// class it decided there is of a head at or past current, so no read after the fence saw the stale
// head, and answers the last of them.
func (s *staleHead) currentAfterFence(t *testing.T, current uint64) decidedClass {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var last *decidedClass
	for _, d := range s.classes {
		if !d.fenced {
			continue
		}
		if d.revision < current {
			t.Fatalf("a reader classified the head at %d by row %d after the fence, want each class after it of a head at or past %d", d.revision, d.class.Row, current)
		}
		last = &d
	}
	if last == nil {
		t.Fatal("no reader classified the context after the fence")
	}
	return *last
}

// staleRecord answers the newest record of c's head subject in ENVOY_NOTIFICATIONS whose revision is
// at most that of head, the stale head answer gives, or no message where none is held.
func staleRecord(t *testing.T, r *rig, c *contextClient, head func() (bus.SubjectMessage, error)) func() (bus.SubjectMessage, error) {
	t.Helper()
	msg, err := head()
	if err != nil {
		return staleNone
	}
	var seq uint64
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if record.Revision <= msg.Sequence && record.Seq > seq {
			seq = record.Seq
		}
	}
	if seq == 0 {
		return staleNone
	}
	held, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), bus.Stream, seq)
	if err != nil {
		t.Fatalf("read the record of %s.%s at %d: %v", c.sid, c.ctx, seq, err)
	}
	return staleMessage(held)
}

// fencedThenReadAgain fails t unless the reader fenced the stale head and read the head key again
// after the fence.
func (s *staleHead) fencedThenReadAgain(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.fenced || s.reads <= s.fencedAt {
		t.Errorf("the reader fenced %v after %d head reads and read the head %d times in all, want a fence and a read of the head after it", s.fenced, s.fencedAt, s.reads)
	}
}

// staleMessage answers with msg.
func staleMessage(msg bus.SubjectMessage) func() (bus.SubjectMessage, error) {
	return func() (bus.SubjectMessage, error) { return msg, nil }
}

// staleNone answers no message.
func staleNone() (bus.SubjectMessage, error) { return bus.SubjectMessage{}, noMessage }

// lostThenRegistered registers c, writes a head over it that carries lost, and registers c again
// over that head, and answers the lost head's message.
func lostThenRegistered(t *testing.T, r *rig, c *contextClient) bus.SubjectMessage {
	t.Helper()
	c.registered(alphaTopic)
	h := r.writer.Head(c.sid, c.ctx)
	lost := *h.Value
	lost.Lost = listenerwire.CatchupLostKept
	r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, lost, h.Revision))
	stale := headMessage(t, r, c)
	c.registered(alphaTopic)
	return stale
}

// unresolvedThenRegistered gives c a registration that the resolver gives unknown, registers c again
// over it with the challenge acknowledged, and answers the unresolved head's message.
func unresolvedThenRegistered(t *testing.T, r *rig, c *contextClient) bus.SubjectMessage {
	t.Helper()
	unresolvedRegistration(t, r, c)
	stale := headMessage(t, r, c)
	request := c.registerRequest(alphaTopic)
	challenge := challenged(t, "the registration over an unresolved registration", c.registerWith(request))
	admitted(t, "the acknowledged registration", c.registerWith(acknowledging(request, challenge.Challenge)))
	return stale
}

func TestEveryUnknownFromAHeadWaitsForItsReadFencePart1Of3(t *testing.T) {
	everyUnknownWaitsForItsReadFence(t, 1, 3)
}

func TestEveryUnknownFromAHeadWaitsForItsReadFencePart2Of3(t *testing.T) {
	everyUnknownWaitsForItsReadFence(t, 2, 3)
}

func TestEveryUnknownFromAHeadWaitsForItsReadFencePart3Of3(t *testing.T) {
	everyUnknownWaitsForItsReadFence(t, 3, 3)
}

// Every unknown a reader answers from a head waits for its read fence: at each site of the
// inventory, the store seam (staleHead) serves the reader a head from before a later write, one the
// reader would answer unknown from, until the reader writes its fence. The landing check's read of
// the head subject's newest record is answered with that head's own record where the stream holds
// it; where the row's head has none, its records having left as the row asks, the read answers none
// and the reader proves the landing without it: the tail check by the bucket's last sourced
// revision, which its reads find past that head, and step 2 by its landing wait's sync. Each run
// asserts first the row that took the fence, with the run's head; then the reader's answer, which
// the current head, a registration in force, gives; then that the fence was refused, counted refused
// under the cause unknown, and followed by a read of the head. The rows: registration step 2 over a
// head that carries lost (row 2), one that answered no message and a creation record (row 3) and a
// retirement whose own record has left (row 6); the tail check over a registration the resolver
// gives unknown (its fifth row) and over a lost head; a change's step 2 over a registration the
// resolver gives unknown and over a head with no registration in force; a part request over a lost
// head; a follow's fenced store, whose first send of beta's batch the replica refuses once as a write
// in flight on the head subject would (bus.ErrSubjectInFlight), so the store reads the head itself
// before it sends again (fencedHead), a read that answers no message, which the follow fences before
// it answers the store's refusal (answerNoLiveHead); and the merged view's registration in force
// over a lost head.
func everyUnknownWaitsForItsReadFence(t *testing.T, part, parts int) {
	registerEqual := func(t *testing.T, _ *rig, c *contextClient) func() {
		answer := c.registerWith(c.registerRequest(alphaTopic))
		return func() { admitted(t, "the registration equal to the one in force", answer) }
	}
	tailCheck := func(t *testing.T, _ *rig, c *contextClient) func() {
		answer := c.tailCheck()
		return func() { registeredTail(t, "the tail check", answer) }
	}
	follow := func(t *testing.T, _ *rig, c *contextClient) func() {
		result, refusal := c.followAs(newChangeID(), betaTopic)
		return func() { stored(t, "the follow", result, refusal) }
	}
	lost := func(t *testing.T, r *rig, c *contextClient) func() (bus.SubjectMessage, error) {
		return staleMessage(lostThenRegistered(t, r, c))
	}
	unresolved := func(t *testing.T, r *rig, c *contextClient) func() (bus.SubjectMessage, error) {
		return staleMessage(unresolvedThenRegistered(t, r, c))
	}
	for i, row := range []struct {
		name string
		from int
		// row is the class the reader decides of the run's head before its fence, and resolver the
		// resolver's row behind it; row 0 is a site that decides from its own head read.
		row      int
		resolver uint64
		prepare  func(t *testing.T, r *rig, c *contextClient) func() (bus.SubjectMessage, error)
		// act sends the reader's request and answers the check of its answer.
		act func(t *testing.T, r *rig, c *contextClient) func()
		// inFlight is the topic whose text's first batch send the replica refuses once, "" for none.
		inFlight string
	}{
		{"row2_lost", 1, 2, 0, lost, registerEqual, ""},
		{"row3_no_message", 1, 3, 0, func(t *testing.T, r *rig, c *contextClient) func() (bus.SubjectMessage, error) {
			c.registered(alphaTopic)
			return staleNone
		}, registerEqual, ""},
		{"row3_creation", 1, 3, 0, func(t *testing.T, r *rig, c *contextClient) func() (bus.SubjectMessage, error) {
			r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, listenerwire.CatchupContextCreation{Create: true}, 0))
			stale := headMessage(t, r, c)
			c.registered(alphaTopic)
			return staleMessage(stale)
		}, registerEqual, ""},
		{"row6_retirement_record_gone", 1, 6, 0, func(t *testing.T, r *rig, c *contextClient) func() (bus.SubjectMessage, error) {
			c.registered(alphaTopic)
			c.retired()
			stale := headMessage(t, r, c)
			(resolutionState{c: c, expireThrough: r.writer.Landed(c.sid, c.ctx, stale.Sequence)}).expireRecords(t, r)
			c.registered(alphaTopic)
			return staleMessage(stale)
		}, registerEqual, ""},
		{"resolver_row5", 1, 4, 5, unresolved, tailCheck, ""},
		{"change_step2", 1, 4, 5, unresolved, func(t *testing.T, _ *rig, c *contextClient) func() {
			result, refusal := c.unfollowAs(newChangeID(), alphaTopic)
			return func() { stored(t, "the unfollow", result, refusal) }
		}, ""},
		{"change_unregistered", 1, 0, 0, lost, follow, ""},
		{"part_request_lost", 1, 0, 0, lost, func(t *testing.T, _ *rig, c *contextClient) func() {
			text, err := listenerwire.EncodeCatchupTopicText(betaTopic)
			if err != nil {
				t.Fatal(err)
			}
			request := native.ContextPartRequest{Change: newChangeID(), Items: []native.ContextPartItem{{Kind: native.ContextPartTopicText, Bytes: text}}}
			body, err := native.EncodeContextPartRequest(request)
			if err != nil {
				t.Fatal(err)
			}
			msg, sent := c.conn.RequestWithContext(testnats.Context(t), c.subject(listenerwire.CatchupVerbFollow), body)
			return func() {
				if sent != nil {
					t.Fatalf("the part request: %v", sent)
				}
				answer, err := native.DecodeContextPartAnswer(msg.Data)
				if err != nil || answer.Change != request.Change || answer.Stored != 1 {
					t.Fatalf("the part request was answered %q = %+v, %v, want its part stored", msg.Data, answer, err)
				}
			}
		}, ""},
		{"fenced_store", 2, 0, 0, func(t *testing.T, r *rig, c *contextClient) func() (bus.SubjectMessage, error) {
			c.registered(alphaTopic)
			return staleNone
		}, follow, betaTopic},
		{"tail_check", 1, 2, 0, lost, tailCheck, ""},
		{"in_force_lost", 1, 2, 0, lost, func(t *testing.T, r *rig, c *contextClient) func() {
			r.idle(c.ctx)
			caught := r.client(1, c.ctx).catchUpMerged(r.writer.MailboxIdentity(), 0)
			return func() {
				if len(caught.attempts) != 1 {
					t.Errorf("the merged read took %d attempts, want its first answered", len(caught.attempts))
				}
			}
		}, ""},
	} {
		if i%parts != part-1 {
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			stale := &staleHead{}
			config := replicaConfig{hooks: stale.hooks()}
			refused := &atomic.Bool{}
			if row.inFlight != "" {
				text := "$KV." + native.ContextRecordsBucket + "." + collectionTopic(t, contextIDOf(t, rigSession, 0), row.inFlight)
				config.hooks.BucketSending = func(_ context.Context, subject string, batch bool) error {
					if batch && subject == text && refused.CompareAndSwap(false, true) {
						return bus.ErrSubjectInFlight
					}
					return nil
				}
			}
			a := r.start("a", 0, config)
			c := r.contextOf(1, rigSession, 0)
			answer := row.prepare(t, r, c)
			before := fenceCounts(t, a.service, "unknown")
			answerPinnedReads(t, a, stale.read)
			stale.arm(t, c, row.from, answer, staleRecord(t, r, c, answer))
			answered := row.act(t, r, c)
			if row.inFlight != "" && !refused.Load() {
				t.Fatal("the replica never refused the fenced store's first send, so the store read no head of its own")
			}
			stale.tookFence(t, row.row, row.resolver)
			answered()
			stale.fencedThenReadAgain(t)
			requireFenceCounts(t, a.service, "unknown", before, map[string]int64{"refused": 1})
		})
	}
}
