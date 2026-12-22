//go:build natslive

package catchup_test

import (
	"context"
	"maps"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// staleHead answers the reads of one context's head key on a replica's pinned connection with a
// head from before a later write of it, the reads of the newest record of its head subject in
// ENVOY_NOTIFICATIONS with that head's record, and the subject index of the evidence scan and of a
// head read that answered no message with no listing of either subject, as a leader that lost its
// quorum holding that head would, from its from-th head read on, until the replica is about to
// send a read fence of the context's session (catchup.Hooks.BucketWriting); every later read goes
// to the leader. It counts every read of the head key.
type staleHead struct {
	mu             sync.Mutex
	headKey        string
	contextSubject string
	fenceSubject   string
	from           int
	answer         func() (bus.SubjectMessage, error)
	record         func() (bus.SubjectMessage, error)
	reads          int
	fencedAt       int
	fenced         bool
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
	s.headKey, s.contextSubject, s.fenceSubject = catchuptest.HeadKey(t, c.sid, c.ctx), subject, fenceSubject(t, c.sid)
	s.from, s.answer, s.record, s.reads, s.fencedAt, s.fenced = from, answer, record, 0, 0, false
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
	record := s.answer != nil && read.Stream == bus.Stream && read.Subject == s.contextSubject && read.Seq == 0
	stale := !s.fenced && s.reads >= s.from
	answer := s.answer
	if record {
		answer = s.record
	}
	s.mu.Unlock()
	if stale && (head || record) {
		return answer()
	}
	return leader()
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

// fencedThenReadAgain fails t unless a fence was sent over the stale head and the head key was read
// again after it.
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

// equalRegistration fails t unless a registration of c equal to the one in force is answered with
// its result.
func equalRegistration(t *testing.T, c *contextClient) {
	t.Helper()
	admitted(t, "the registration equal to the one in force", c.registerWith(c.registerRequest(alphaTopic)))
}

// Every unknown a reader answers from a head waits for its read fence: at each site of the
// inventory, the store seam answers the reader's head read with a head from before a later write,
// one the reader would answer unknown from, and the reader fences it under the cause unknown; the
// fence is refused, counted refused, the reader reads the head again, and it answers what the
// current head, a registration in force, gives. The rows: registration step 2 over a head that
// carries lost (row 2), one that answered no message and a creation record (row 3) and a
// retirement whose own record has left (row 6); the tail check over a registration the resolver
// gives unknown (its fifth row) and over a lost head; a change's step 2 over a registration the
// resolver gives unknown and over a head with no registration in force; a part request over a lost
// head; a follow's fenced store whose head read answered no message; and the merged view's
// registration in force over a lost head.
func TestEveryUnknownFromAHeadWaitsForItsReadFence(t *testing.T) {
	for _, row := range []struct {
		name    string
		from    int
		prepare func(t *testing.T, r *rig, c *contextClient) func() (bus.SubjectMessage, error)
		act     func(t *testing.T, r *rig, c *contextClient)
	}{
		{"row2_lost", 1, func(t *testing.T, r *rig, c *contextClient) func() (bus.SubjectMessage, error) {
			return staleMessage(lostThenRegistered(t, r, c))
		}, func(t *testing.T, _ *rig, c *contextClient) { equalRegistration(t, c) }},
		{"row3_no_message", 1, func(t *testing.T, r *rig, c *contextClient) func() (bus.SubjectMessage, error) {
			c.registered(alphaTopic)
			return staleNone
		}, func(t *testing.T, _ *rig, c *contextClient) { equalRegistration(t, c) }},
		{"row3_creation", 1, func(t *testing.T, r *rig, c *contextClient) func() (bus.SubjectMessage, error) {
			r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, listenerwire.CatchupContextCreation{Create: true}, 0))
			stale := headMessage(t, r, c)
			c.registered(alphaTopic)
			return staleMessage(stale)
		}, func(t *testing.T, _ *rig, c *contextClient) { equalRegistration(t, c) }},
		{"row6_retirement_record_gone", 1, func(t *testing.T, r *rig, c *contextClient) func() (bus.SubjectMessage, error) {
			c.registered(alphaTopic)
			c.retired()
			stale := headMessage(t, r, c)
			(resolutionState{c: c, expireThrough: r.writer.Landed(c.sid, c.ctx, stale.Sequence)}).expireRecords(t, r)
			c.registered(alphaTopic)
			return staleMessage(stale)
		}, func(t *testing.T, _ *rig, c *contextClient) { equalRegistration(t, c) }},
		{"resolver_row5", 1, func(t *testing.T, r *rig, c *contextClient) func() (bus.SubjectMessage, error) {
			return staleMessage(unresolvedThenRegistered(t, r, c))
		}, func(t *testing.T, _ *rig, c *contextClient) { registeredTail(t, "the tail check", c.tailCheck()) }},
		{"change_step2", 1, func(t *testing.T, r *rig, c *contextClient) func() (bus.SubjectMessage, error) {
			return staleMessage(unresolvedThenRegistered(t, r, c))
		}, func(t *testing.T, _ *rig, c *contextClient) { c.unfollowed(alphaTopic) }},
		{"change_unregistered", 1, func(t *testing.T, r *rig, c *contextClient) func() (bus.SubjectMessage, error) {
			return staleMessage(lostThenRegistered(t, r, c))
		}, func(t *testing.T, _ *rig, c *contextClient) { c.followed(betaTopic) }},
		{"part_request_lost", 1, func(t *testing.T, r *rig, c *contextClient) func() (bus.SubjectMessage, error) {
			return staleMessage(lostThenRegistered(t, r, c))
		}, func(t *testing.T, _ *rig, c *contextClient) {
			text, err := listenerwire.EncodeCatchupTopicText(betaTopic)
			if err != nil {
				t.Fatal(err)
			}
			collectionPart(c, listenerwire.CatchupVerbFollow, native.ContextPartRequest{Change: newChangeID(), Items: []native.ContextPartItem{{Kind: native.ContextPartTopicText, Bytes: text}}})
		}},
		{"fenced_store", 2, func(t *testing.T, r *rig, c *contextClient) func() (bus.SubjectMessage, error) {
			c.registered(alphaTopic)
			return staleNone
		}, func(t *testing.T, _ *rig, c *contextClient) { c.followed(betaTopic) }},
		{"tail_check", 1, func(t *testing.T, r *rig, c *contextClient) func() (bus.SubjectMessage, error) {
			return staleMessage(lostThenRegistered(t, r, c))
		}, func(t *testing.T, _ *rig, c *contextClient) { registeredTail(t, "the tail check", c.tailCheck()) }},
		{"in_force_lost", 1, func(t *testing.T, r *rig, c *contextClient) func() (bus.SubjectMessage, error) {
			return staleMessage(lostThenRegistered(t, r, c))
		}, func(t *testing.T, r *rig, c *contextClient) {
			r.idle(c.ctx)
			r.client(1, c.ctx).catchUpMerged(r.writer.MailboxIdentity(), 0)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			stale := &staleHead{}
			a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BucketWriting: stale.writing, EvidenceStatus: stale.status}})
			c := r.contextOf(1, rigSession, 0)
			answer := row.prepare(t, r, c)
			before := fenceCounts(t, a.service, "unknown")
			answerPinnedReads(t, a, stale.read)
			stale.arm(t, c, row.from, answer, staleRecord(t, r, c, answer))
			row.act(t, r, c)
			stale.fencedThenReadAgain(t)
			requireFenceCounts(t, a.service, "unknown", before, map[string]int64{"refused": 1})
		})
	}
}
