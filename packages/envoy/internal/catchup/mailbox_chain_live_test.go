//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// linkStoreRoom is the room the predecessor cases' stores need under /dev/shm: each case stores a
// few dozen records of a few hundred bytes, and the run of a refused item past an inherited page
// three copies of two fifths of a page, on each of the three members.
const linkStoreRoom = 16 << 20

// linkRig is the rig of a predecessor case: one replica, a, and the daemon of
// catchuptest.CopyProject's token, which reads its session and role mailboxes.
type linkRig struct {
	t      *testing.T
	r      *rig
	a      *replica
	daemon *daemonCase
}

// newLinkRig starts a predecessor case's rig, whose session account holds the rig session and
// sessions, and its replica a with config, which covers its rate slots so that the stored and
// daemon reads reach it.
func newLinkRig(t *testing.T, config replicaConfig, sessions ...string) *linkRig {
	t.Helper()
	r := newRig(t, rigConfig{daemonTokens: []string{infraToken}, sessions: sessions, storeRoom: linkStoreRoom})
	a := r.start("a", 0, config)
	r.cover(a)
	daemon := &daemonCase{t: t, r: r, a: a, daemons: map[string]*natsgo.Conn{infraToken: r.cluster.Connect(t, 2, r.cluster.Daemon(t, infraToken))}}
	return &linkRig{t: t, r: r, a: a, daemon: daemon}
}

// on is lr for the subtest t: its waits and failures are t's.
func (lr *linkRig) on(t *testing.T) *linkRig {
	t.Helper()
	r := lr.r.on(t)
	daemon := *lr.daemon
	daemon.t, daemon.r = t, r
	return &linkRig{t: t, r: r, a: lr.a, daemon: &daemon}
}

// named is the record at seq of ENVOY_MAILBOXES as a later session record names it in
// Envoy-Mailbox-Predecessor: its sequence and its stored time in unix milliseconds, as fan-out names
// a predecessor whose acknowledgement came within J of its publish.
func (r *rig) named(seq uint64) *native.MailboxPredecessor {
	r.t.Helper()
	return &native.MailboxPredecessor{Seq: seq, UnixMs: r.storedAt(seq).UnixMilli()}
}

// linkCopy stores a direct copy of session sid in its context ctx's mailbox naming predecessor,
// none where it is nil.
func (lr *linkRig) linkCopy(sid, ctx string, predecessor *native.MailboxPredecessor) uint64 {
	lr.t.Helper()
	return lr.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: sid, ContextID: ctx, Predecessor: predecessor})
}

// linkChain stores count direct copies of session sid in its context ctx's mailbox, each naming the
// one before it and the first naming none, and returns their sequences.
func (lr *linkRig) linkChain(sid, ctx string, count int) []uint64 {
	lr.t.Helper()
	var copies []uint64
	var predecessor *native.MailboxPredecessor
	for range count {
		seq := lr.linkCopy(sid, ctx, predecessor)
		copies = append(copies, seq)
		predecessor = lr.r.named(seq)
	}
	return copies
}

// roleChain stores count role copies on role's mailbox under catchuptest.CopyProject, each naming
// the one before it and the first naming 0, and returns their sequences.
func (lr *linkRig) roleChain(role string, count int) []uint64 {
	lr.t.Helper()
	var copies []uint64
	predecessor := uint64(0)
	for range count {
		predecessor = lr.r.writer.RoleCopy(catchuptest.CopyProject, role, predecessor)
		copies = append(copies, predecessor)
	}
	return copies
}

// remove deletes the record at seq of ENVOY_MAILBOXES at the stream's leader, as its expiry or the
// role service's sweep removes it.
func (lr *linkRig) remove(seqs ...uint64) {
	lr.t.Helper()
	for _, seq := range seqs {
		claimDelete(lr.r, native.MailboxStream, seq)
	}
}

// linkContext is a registered context n of session sid, connected as a client, whose position holds
// a watermark taken as it registered, so no read of it tells a retention gap by the watermark.
type linkContext struct {
	lr      *linkRig
	sid, n  string
	mailbox string
	c       *client
}

// context registers a fresh context of session sid and connects it.
func (lr *linkRig) context(sid string) *linkContext {
	lr.t.Helper()
	project := "Z" + strings.ToUpper(newRequestID()[:8])
	projects := []string{catchuptest.CopyProject, project}
	n := catchuptest.ContextID(lr.t, sid, projects...)
	lr.r.writer.ContextRecord(listenerwire.CatchupContextRecord{
		SessionID: sid, ContextID: n, Kind: listenerwire.CatchupContextRegistration,
		Change: newChangeID(), Scope: native.ProjectScopePerson, Projects: projects, Topics: []string{},
		MailboxStreamID: lr.r.writer.MailboxIdentity(), TailSeq: lr.r.writer.MailboxTail(), TailAt: time.Now(),
	})
	mailbox := must(native.SessionMailboxSubject(sid, n))
	lr.r.writer.Position(sid, n, native.NativePosition{MailboxStreamID: lr.r.writer.MailboxIdentity(), AccountedSeq: lr.r.writer.MailboxTail(), AccountedAt: time.Now()})
	return &linkContext{lr: lr, sid: sid, n: n, mailbox: mailbox, c: lr.r.clientOf(1, sid, n)}
}

// scopedContext registers session sid's context whose id is the hash of its scope, as a read that
// takes the context's scope from its authority parts needs, and connects it.
func (lr *linkRig) scopedContext(sid string) *linkContext {
	lr.t.Helper()
	return lr.contextOf(sid, catchuptest.ContextID(lr.t, sid, catchuptest.CopyProject))
}

// contextOf registers session sid's context n and connects it.
func (lr *linkRig) contextOf(sid, n string) *linkContext {
	lr.t.Helper()
	lr.r.register(sid, n)
	mailbox, err := native.SessionMailboxSubject(sid, n)
	if err != nil {
		lr.t.Fatalf("the mailbox of %s.%s: %v", sid, n, err)
	}
	lr.r.writer.Position(sid, n, native.NativePosition{MailboxStreamID: lr.r.writer.MailboxIdentity(), AccountedSeq: lr.r.writer.MailboxTail(), AccountedAt: time.Now()})
	return &linkContext{lr: lr, sid: sid, n: n, mailbox: mailbox, c: lr.r.clientOf(1, sid, n)}
}

// copy stores a direct copy of the context's session in its mailbox naming predecessor, none where
// it is nil.
func (lc *linkContext) copy(predecessor *native.MailboxPredecessor) uint64 {
	lc.lr.t.Helper()
	return lc.lr.linkCopy(lc.sid, lc.n, predecessor)
}

// copyValue stores a direct copy of the context's session in its mailbox whose
// Envoy-Mailbox-Predecessor is value, as written.
func (lc *linkContext) copyValue(value string) uint64 {
	lc.lr.t.Helper()
	return lc.lr.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: lc.sid, ContextID: lc.n, PredecessorValue: value})
}

// linkRead is one catch-up read of a context: its request id, its answer and the frames of the
// request that came before the answer.
type linkRead struct {
	id     string
	answer listenerwire.CatchupCatchupAnswer
	frames []native.Frame
}

// read sends the request request makes of a fresh request id and waits for its answer.
func (lc *linkContext) read(request func(id string) listenerwire.CatchupCatchupRequest) linkRead {
	lc.lr.t.Helper()
	lc.lr.r.idleOf(lc.sid, lc.n)
	id := newRequestID()
	lc.c.send(request(id))
	answer, at := lc.c.answerOf(id)
	read := linkRead{id: id, answer: answer}
	for _, d := range lc.c.framesOf(id, at) {
		read.frames = append(read.frames, d.frame)
	}
	return read
}

// own is the context's own-mailbox read from cursor.
func (lc *linkContext) own(cursor uint64) linkRead {
	lc.lr.t.Helper()
	return lc.read(func(id string) listenerwire.CatchupCatchupRequest { return own(id, cursor) })
}

// merged is the context's merged read from readSeq under ENVOY_MAILBOXES' identity now.
func (lc *linkContext) merged(readSeq uint64) linkRead {
	lc.lr.t.Helper()
	identity := lc.lr.r.writer.MailboxIdentity()
	return lc.read(func(id string) listenerwire.CatchupCatchupRequest { return merged(id, identity, readSeq) })
}

// delivered fails t unless the read answered a result after the frames want, in order, and returns
// the result.
func (lr linkRead) delivered(t *testing.T, what string, want []uint64) listenerwire.CatchupFramesResult {
	t.Helper()
	result := resultOf(t, what, lr.id, lr.answer)
	if got := sequences(lr.frames); !slices.Equal(got, want) {
		t.Errorf("%s sent the frames %v, want %v", what, got, want)
	}
	return result
}

// refused fails t unless the read answered unavailable with its retry interval after the frames
// want, and nothing past them.
func (lr linkRead) refused(t *testing.T, what string, want []uint64) {
	t.Helper()
	refusedUnavailable(t, what, lr.id, lr.answer)
	if got := sequences(lr.frames); !slices.Equal(got, want) {
		t.Errorf("%s sent the frames %v before its refusal, want %v and nothing past them", what, got, want)
	}
}

// noGap fails t unless the read's answer and its frames tell no gap.
func (lr linkRead) noGap(t *testing.T, what string) {
	t.Helper()
	if lr.answer.Result != nil && lr.answer.Result.Gap != nil {
		t.Errorf("%s answered the gap %+v, want none", what, *lr.answer.Result.Gap)
	}
	if carried := gapFrames(lr.frames); len(carried) != 0 {
		t.Errorf("%s told a retention gap on the frames %v, want none", what, carried)
	}
}

// daemonSession is the daemon's read of session sid's context ctx's mailbox from its start under
// ENVOY_MAILBOXES' identity now.
func (lr *linkRig) daemonSession(sid, ctx string) listenerwire.CatchupDaemonReadAnswer {
	lr.t.Helper()
	after := uint64(0)
	return lr.daemon.read(infraToken, listenerwire.CatchupDaemonReadRequest{RequestID: newRequestID(), SessionID: sid, ContextID: ctx, StreamID: lr.r.writer.MailboxIdentity(), AfterSeq: &after, Max: 100})
}

// daemonRole is the daemon's read of role's mailbox under catchuptest.CopyProject from its start.
func (lr *linkRig) daemonRole(role string) listenerwire.CatchupDaemonReadAnswer {
	lr.t.Helper()
	return lr.daemon.read(infraToken, lr.daemon.roleRead(catchuptest.CopyProject, role, 100))
}

// daemonPage fails t unless answer holds a page of the records want, held back none, and returns it.
func daemonPage(t *testing.T, what string, answer listenerwire.CatchupDaemonReadAnswer, want []uint64) native.StoredReadPage {
	t.Helper()
	result := resultOfDaemonRead(t, what, answer)
	if got := seqsOf(result.Page); !slices.Equal(got, want) || result.HeldBack != 0 {
		t.Errorf("%s read %v and held back %d, want %v and none", what, got, result.HeldBack, want)
	}
	return result.Page
}

// daemonRefused fails t unless answer is the unavailable refusal with its retry interval.
func daemonRefused(t *testing.T, what string, answer listenerwire.CatchupDaemonReadAnswer) {
	t.Helper()
	if refusal := answer.Refusal; refusal == nil || refusal.Code != listenerwire.CatchupRefusalUnavailable || refusal.RetryAfterMs == nil || *refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		t.Errorf("%s was answered %s, want unavailable with retry_after_ms %d", what, encoded(answer), listenerwire.CatchupUnavailableRetryAfterMs)
	}
}

// linkMisses is the mailbox reader's counts in envoy_catchup_read_misses_total, by outcome.
type linkMisses struct{ healed, told, persisting int64 }

// mailboxMisses is the mailbox reader's counts that service serves.
func mailboxMisses(t *testing.T, service *catchup.Service) linkMisses {
	t.Helper()
	return linkMisses{
		healed:     readMisses(t, service, catchup.ReadMissMailbox, catchup.ReadMissHealed),
		told:       readMisses(t, service, catchup.ReadMissMailbox, catchup.ReadMissTold),
		persisting: readMisses(t, service, catchup.ReadMissMailbox, catchup.ReadMissPersisting),
	}
}

// requireMisses fails t unless the mailbox reader's counts that service serves rose from before by
// want.
func requireMisses(t *testing.T, what string, service *catchup.Service, before, want linkMisses) {
	t.Helper()
	now := mailboxMisses(t, service)
	if got := (linkMisses{now.healed - before.healed, now.told - before.told, now.persisting - before.persisting}); got != want {
		t.Errorf("%s counted %s{reader=%q} healed %d, told %d and persisting %d, want %d, %d and %d",
			what, catchup.ReadMissesSeries, catchup.ReadMissMailbox, got.healed, got.told, got.persisting, want.healed, want.told, want.persisting)
	}
}

// passedOnce passes a record over on the first read that returns it alone, and passedEvery on
// every read that does.
func passedOnce(n int) bool { return n == 1 }
func passedEvery(int) bool  { return true }

// skipMailboxRecord makes replica a's reads of ENVOY_MAILBOXES pass over the record at seq, as a
// server whose cached lookup of the record fails does, on each read that would return it and that
// over reports true for, given which such read it is, counting from 1: a reader's pull answers its
// batch without it, and a leader read of the next record under a subject or a filter, on the
// replica's storage or pinned connection, answers the next record under it after seq, or no
// message. It answers how many reads passed over the record, and puts the reads back as t ends.
func skipMailboxRecord(t *testing.T, r *rig, a *replica, seq uint64, over func(n int) bool) *atomic.Int64 {
	t.Helper()
	operator := &bus.Client{Conn: r.operator}
	var reads, passed atomic.Int64
	pass := func() bool {
		if !over(int(reads.Add(1))) {
			return false
		}
		passed.Add(1)
		return true
	}
	stored := func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		msg, err := leader()
		if err != nil || read.Stream != native.MailboxStream || read.Seq == 0 || read.Subject == "" || msg.Sequence != seq || !pass() {
			return msg, err
		}
		return operator.NextBySubject(testnats.Context(t), native.MailboxStream, read.Subject, seq+1)
	}
	restoreStore := catchup.AnswerStoreReadsForTest(a.service, stored)
	restorePinned := answerPinnedReads(t, a, stored)
	restoreReader := catchup.AnswerReaderReadsForTest(a.service, func(read bus.ReaderRead, consumer func() ([]bus.SubjectMessage, uint64, error)) ([]bus.SubjectMessage, uint64, error) {
		batch, pending, err := consumer()
		if err != nil || read.Stream != native.MailboxStream {
			return batch, pending, err
		}
		i := slices.IndexFunc(batch, func(msg bus.SubjectMessage) bool { return msg.Sequence == seq })
		if i < 0 || !pass() {
			return batch, pending, err
		}
		return slices.Delete(slices.Clone(batch), i, i+1), pending, nil
	})
	t.Cleanup(func() {
		restoreReader()
		restorePinned()
		restoreStore()
	})
	return &passed
}

// countRereads counts replica a's leader reads of the next record of subject in ENVOY_MAILBOXES on
// its storage connection, the reads a re-read makes, answering each from the leader, until t ends.
func countRereads(t *testing.T, a *replica, subject string) *atomic.Int64 {
	t.Helper()
	var n atomic.Int64
	t.Cleanup(catchup.AnswerStoreReadsForTest(a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == native.MailboxStream && read.Subject == subject && read.Seq != 0 {
			n.Add(1)
		}
		return leader()
	}))
	return &n
}

// expiredMs is a time 73 hours before now in unix milliseconds: a predecessor named at it is past
// the 72 hours of a session copy's TTL and the session rule's margin.
func expiredMs() int64 { return time.Now().Add(-73 * time.Hour).UnixMilli() }

// A mailbox read whose read of the next record passes over a copy B once, as a server whose cached
// lookup of B fails does, finds the next copy C naming B, which is later than the last sequence it
// delivered on that subject, reads the subject again once at the leader up to C, and returns every
// copy in mailbox order, counting envoy_catchup_read_misses_total{reader="mailbox",
// outcome="healed"}. With B passed over on both reads, the read answers unavailable, counts
// outcome persisting and returns nothing past the last copy it delivered. Each mailbox reader is a
// subtest: the merged view, the own-mailbox read, the inherited read, the oldest-owed age, the
// stored read of a mailbox (the daemon's read of a session mailbox) and the daemon's trusted read
// of a role mailbox.
func TestAMailboxReadThatPassesOverACopyReadsAgain(t *testing.T) {
	sessions := map[string]map[bool]string{
		"merged":    {false: "ses_link_merged_once", true: "ses_link_merged_both"},
		"inherited": {false: "ses_link_successor_once", true: "ses_link_successor_both"},
		"owed":      {false: "ses_link_owed_once", true: "ses_link_owed_both"},
	}
	predecessors := map[bool]string{false: "ses_link_predecessor_once", true: "ses_link_predecessor_both"}
	var all []string
	for _, kind := range sessions {
		all = append(all, kind[false], kind[true])
	}
	chains := catchuptest.NewChains()
	clock := &fixedClock{}
	lines := &predecessorLog{}
	base := newLinkRig(t, replicaConfig{chain: chains, now: clock.now, logger: slog.New(lines)}, all...)
	halves := map[bool]string{false: "passed_over_once", true: "passed_over_on_both_reads"}
	over := map[bool]func(int) bool{false: passedOnce, true: passedEvery}
	paths := []struct {
		name string
		run  func(t *testing.T, lr *linkRig, both bool)
	}{
		{"merged_view", func(t *testing.T, lr *linkRig, both bool) {
			lc := lr.scopedContext(sessions["merged"][both])
			copies := lr.linkChain(lc.sid, lc.n, 4)
			passed := skipMailboxRecord(t, lr.r, lr.a, copies[1], over[both])
			before := mailboxMisses(t, lr.a.service)
			read := lc.merged(0)
			if both {
				read.refused(t, "the merged read that passed over "+fmt.Sprint(copies[1])+" twice", copies[:1])
				requireMisses(t, "the merged read", lr.a.service, before, linkMisses{persisting: 1})
			} else {
				read.delivered(t, "the merged read that passed over "+fmt.Sprint(copies[1])+" once", copies)
				read.noGap(t, "the merged read")
				requireMisses(t, "the merged read", lr.a.service, before, linkMisses{healed: 1})
			}
			requirePassed(t, passed, both)
		}},
		{"own_mailbox", func(t *testing.T, lr *linkRig, both bool) {
			lc := lr.context(rigSession)
			copies := lr.linkChain(lc.sid, lc.n, 4)
			passed := skipMailboxRecord(t, lr.r, lr.a, copies[1], over[both])
			before := mailboxMisses(t, lr.a.service)
			read := lc.own(0)
			if both {
				read.refused(t, "the own-mailbox read that passed over "+fmt.Sprint(copies[1])+" twice", copies[:1])
				requireMisses(t, "the own-mailbox read", lr.a.service, before, linkMisses{persisting: 1})
			} else {
				read.delivered(t, "the own-mailbox read that passed over "+fmt.Sprint(copies[1])+" once", copies)
				read.noGap(t, "the own-mailbox read")
				requireMisses(t, "the own-mailbox read", lr.a.service, before, linkMisses{healed: 1})
			}
			requirePassed(t, passed, both)
		}},
		{"inherited_read", func(t *testing.T, lr *linkRig, both bool) {
			predecessor, successor := predecessors[both], sessions["inherited"][both]
			chains.Set(successor, chainRows(successor, catchup.PredecessorGone, time.Now().Add(time.Hour), predecessor)...)
			lc := lr.scopedContext(successor)
			copies := lr.linkChain(predecessor, newContext(), 4)
			passed := skipMailboxRecord(t, lr.r, lr.a, copies[1], over[both])
			before := mailboxMisses(t, lr.a.service)
			answer, frames := lc.c.inherit("", nil)
			if both {
				if refusal := answer.Refusal; refusal == nil || refusal.Code != listenerwire.CatchupRefusalUnavailable || refusal.RetryAfterMs == nil {
					t.Errorf("the inherited read that passed over %d twice was answered %s, want unavailable with its retry interval", copies[1], encoded(answer))
				}
				if len(frames) != 0 {
					t.Errorf("the inherited read that passed over %d twice sent %d frames before its refusal, want none", copies[1], len(frames))
				}
				requireMisses(t, "the inherited read", lr.a.service, before, linkMisses{persisting: 1})
			} else {
				requireInherited(t, answer, frames, copies...)
				requireMisses(t, "the inherited read", lr.a.service, before, linkMisses{healed: 1})
			}
			requirePassed(t, passed, both)
		}},
		{"oldest_owed_age", func(t *testing.T, lr *linkRig, both bool) {
			lc := lr.scopedContext(sessions["owed"][both])
			first := lc.copy(nil)
			lr.r.apart(first)
			second := lc.copy(lr.r.named(first))
			lc.copy(lr.r.named(second))
			at := lr.r.storedAt(second).Add(time.Hour)
			clock.set(at)
			t.Cleanup(func() { clock.at.Store(nil) })
			passed := skipMailboxRecord(t, lr.r, lr.a, first, over[both])
			before := mailboxMisses(t, lr.a.service)
			failed := lines.count(owedReadFailed)
			lc.c.tail()
			if both {
				testwait.Until(t, "the tail check's oldest-owed observation to end", func() (int64, bool) {
					n, _ := catchup.OwedObservationsRunning(lr.a.service)
					return n, n == 0
				})
				if n := lines.count(owedReadFailed) - failed; n != 1 {
					t.Errorf("the oldest-owed read that passed over %d twice logged %q %d times, want once: its read answers unavailable", first, owedReadFailed, n)
				}
				requireMisses(t, "the oldest-owed read", lr.a.service, before, linkMisses{persisting: 1})
			} else {
				if got, want := owedAge(t, lr.a.service), ageAt(at, lr.r.storedAt(first)); got != want {
					t.Errorf("the oldest-owed read that passed over %d once read the age %d s, want %d s, that of %d; the next copy %d is %d s old",
						first, got, want, first, second, ageAt(at, lr.r.storedAt(second)))
				}
				requireMisses(t, "the oldest-owed read", lr.a.service, before, linkMisses{healed: 1})
			}
			requirePassed(t, passed, both)
		}},
		{"stored_read_of_a_session_mailbox", func(t *testing.T, lr *linkRig, both bool) {
			ctx := newContext()
			copies := lr.linkChain(rigSession, ctx, 4)
			passed := skipMailboxRecord(t, lr.r, lr.a, copies[1], over[both])
			before := mailboxMisses(t, lr.a.service)
			answer := lr.daemonSession(rigSession, ctx)
			if both {
				daemonRefused(t, "the daemon's read of a session mailbox that passed over "+fmt.Sprint(copies[1])+" twice", answer)
				requireMisses(t, "the daemon's read of a session mailbox", lr.a.service, before, linkMisses{persisting: 1})
			} else {
				daemonPage(t, "the daemon's read of a session mailbox that passed over "+fmt.Sprint(copies[1])+" once", answer, copies)
				requireMisses(t, "the daemon's read of a session mailbox", lr.a.service, before, linkMisses{healed: 1})
			}
			requirePassed(t, passed, both)
		}},
		{"daemon_read_of_a_role_mailbox", func(t *testing.T, lr *linkRig, both bool) {
			role := map[bool]string{false: "link-once", true: "link-both"}[both]
			copies := lr.roleChain(role, 4)
			passed := skipMailboxRecord(t, lr.r, lr.a, copies[1], over[both])
			before := mailboxMisses(t, lr.a.service)
			answer := lr.daemonRole(role)
			if both {
				daemonRefused(t, "the daemon's read of a role mailbox that passed over "+fmt.Sprint(copies[1])+" twice", answer)
				requireMisses(t, "the daemon's read of a role mailbox", lr.a.service, before, linkMisses{persisting: 1})
			} else {
				daemonPage(t, "the daemon's read of a role mailbox that passed over "+fmt.Sprint(copies[1])+" once", answer, copies)
				requireMisses(t, "the daemon's read of a role mailbox", lr.a.service, before, linkMisses{healed: 1})
			}
			requirePassed(t, passed, both)
		}},
	}
	for _, path := range paths {
		t.Run(path.name, func(t *testing.T) {
			for _, both := range []bool{false, true} {
				t.Run(halves[both], func(t *testing.T) { path.run(t, base.on(t), both) })
			}
		})
	}
}

// owedReadFailed is what a replica logs when a tail check's read of the oldest item its context
// owes fails.
const owedReadFailed = "catch-up could not read the oldest item a context owes at its tail check"

// requirePassed fails t unless the seam passed the record over on the read that missed it alone,
// or, where both, on that read and on the re-read.
func requirePassed(t *testing.T, passed *atomic.Int64, both bool) {
	t.Helper()
	want := int64(1)
	if both {
		want = 2
	}
	if got := passed.Load(); got != want {
		t.Errorf("the seam passed the record over on %d reads, want %d", got, want)
	}
}

// A merged read whose reader passes over a copy B of a sibling mailbox once, as a server whose
// cached lookup of B fails does, reads the context's own copy C after B and then the sibling's copy
// D, which names B: D's re-read heals B, which lies below C, and the read sends B, C and D in
// sequence order, with no gap, counting mailbox healed once. A read that sends each record as its
// check gives it sends C first, and then no frame can carry B below C.
func TestAMergedReadSendsARecordAReReadHealsBelowAnotherMailboxsRecordInOrder(t *testing.T) {
	const sid = "ses_link_merged_order"
	lr := newLinkRig(t, replicaConfig{}, sid)
	lc := lr.scopedContext(sid)
	sibling := newContext()
	healed := lr.linkCopy(sid, sibling, nil)
	own := lc.copy(nil)
	naming := lr.linkCopy(sid, sibling, lr.r.named(healed))
	passed := skipMailboxRecord(t, lr.r, lr.a, healed, passedOnce)
	before := mailboxMisses(t, lr.a.service)
	what := fmt.Sprintf("the merged read that passed over the sibling's copy %d once, below the own copy %d", healed, own)
	read := lc.merged(0)
	read.delivered(t, what, []uint64{healed, own, naming})
	read.noGap(t, what)
	requirePassed(t, passed, false)
	requireMisses(t, what, lr.a.service, before, linkMisses{healed: 1})
}

// A merged read whose check of a record fails sends no record above the last record it delivered on
// that record's mailbox: the sibling mailbox holds copy B and then copy D naming B, and the own
// mailbox holds copy C between them. With B passed over on every read, D's re-read lacks B, whose
// time is recent, so the read answers unavailable, counts persisting once and sends no frame: C lies
// above B, which may be live, and a frame of C would let the context's read_seq pass B.
func TestAMergedReadWhoseCheckFailsSendsNothingAboveTheMailboxsLastDeliveredRecord(t *testing.T) {
	const sid = "ses_link_merged_failed"
	lr := newLinkRig(t, replicaConfig{}, sid)
	lc := lr.scopedContext(sid)
	sibling := newContext()
	missed := lr.linkCopy(sid, sibling, nil)
	own := lc.copy(nil)
	lr.linkCopy(sid, sibling, lr.r.named(missed))
	passed := skipMailboxRecord(t, lr.r, lr.a, missed, passedEvery)
	before := mailboxMisses(t, lr.a.service)
	what := fmt.Sprintf("the merged read that passed over the sibling's copy %d on every read, below the own copy %d", missed, own)
	lc.merged(0).refused(t, what, nil)
	requirePassed(t, passed, true)
	requireMisses(t, what, lr.a.service, before, linkMisses{persisting: 1})
}

// A merged read's window that sends no frame keeps the retention gaps its records' checks told, and
// the next window tells each on the next copy at or above its record. The sibling mailbox holds
// copy X, passed over once, and then copy Z naming X; the own mailbox holds copy B, removed, and a
// term marker T naming B at a time past its expiry; between T and Z another sibling mailbox holds
// three copies of a project the context's scope does not take, each of two fifths of the page, so
// the first window, T and those three, fills the page and sends no frame. Z's re-read heals X below
// it. Under one identity the gap before T rides on Z's frame, never on X's. After stream_replaced,
// whose cover holds only for a gap before every frame, X is the read's first frame, so B, above X,
// is told on Z's frame too. Each run counts told once.
func TestAMergedWindowThatSentNoFrameKeepsItsGapsForTheNextWindow(t *testing.T) {
	sessions := map[bool]string{false: "ses_link_window_kept", true: "ses_link_window_replaced"}
	base := newLinkRig(t, replicaConfig{}, sessions[false], sessions[true])
	budget, err := native.StoredReadPageBudgetBytes(base.r.operator.MaxPayload())
	if err != nil {
		t.Fatalf("the page budget of the servers' max_payload: %v", err)
	}
	body := []byte(strings.Repeat("b", int(budget*2/5)))
	for _, replaced := range []bool{false, true} {
		name := map[bool]string{false: "under_one_identity", true: "after_stream_replaced"}[replaced]
		t.Run(name, func(t *testing.T) {
			lr := base.on(t)
			lc := lr.scopedContext(sessions[replaced])
			sibling, other := newContext(), newContext()
			healed := lr.linkCopy(lc.sid, sibling, nil)
			removed := lc.copy(nil)
			term := lr.r.writer.TermMarker(lc.sid, lc.n, native.MailboxPredecessor{Seq: removed, UnixMs: expiredMs()})
			for range 3 {
				lr.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: lc.sid, ContextID: other, OriginSubject: contracts.AgentSubject("OTHER", lc.sid), Data: body})
			}
			naming := lr.linkCopy(lc.sid, sibling, lr.r.named(healed))
			lr.remove(removed)
			identity := lr.r.writer.MailboxIdentity()
			if replaced {
				lr.r.writer.SetMailboxIdentity(id.New())
			}
			passed := skipMailboxRecord(t, lr.r, lr.a, healed, passedOnce)
			before := mailboxMisses(t, lr.a.service)
			what := fmt.Sprintf("the merged read %s whose full first window holds the term marker %d naming the removed %d", name, term, removed)
			read := lc.read(func(id string) listenerwire.CatchupCatchupRequest { return merged(id, identity, 0) })
			result := read.delivered(t, what, []uint64{healed, naming})
			if carried := gapFrames(read.frames); !slices.Equal(carried, []uint64{naming}) {
				t.Errorf("%s told a retention gap on the frames %v, want it on %d alone, the first copy above %d", what, carried, naming, term)
			}
			if replaced && (result.Gap == nil || result.Gap.Kind != native.GapKindStreamReplaced || result.Gap.FirstSeq != healed) {
				t.Errorf("%s answered the gap %+v, want stream_replaced from %d", what, result.Gap, healed)
			}
			if !replaced && result.Gap != nil {
				t.Errorf("%s answered the gap %+v, want none", what, *result.Gap)
			}
			requirePassed(t, passed, false)
			requireMisses(t, what, lr.a.service, before, linkMisses{healed: 1, told: 1})
		})
	}
}

// A copy whose predecessor is a marker, a gap marker or a term marker that the read delivered
// before it is read with no second read and no count: the read's leader reads of the mailbox's
// next record are none, and its frames are every copy and every marker but the term marker.
func TestAPredecessorThatNamesAMarkerNeedsNoSecondRead(t *testing.T) {
	lr := newLinkRig(t, replicaConfig{})
	lc := lr.context(rigSession)
	first := lc.copy(nil)
	rebuild := lr.r.writer.Marker(lc.sid, lc.n, native.MarkerRebuildComplete, "", "")
	afterRebuild := lc.copy(lr.r.named(rebuild))
	gap := lr.r.writer.ContextUnknownMarker(lc.sid, lc.n, newContext(), id.New()+id.New())
	afterGap := lc.copy(lr.r.named(gap))
	term := lr.r.writer.TermMarker(lc.sid, lc.n, *lr.r.named(afterGap))
	afterTerm := lc.copy(lr.r.named(term))
	rereads := countRereads(t, lr.a, lc.mailbox)
	before := mailboxMisses(t, lr.a.service)
	read := lc.own(0)
	read.delivered(t, "the read of copies that each name a marker", []uint64{first, rebuild, afterRebuild, gap, afterGap, afterTerm})
	read.noGap(t, "the read of copies that each name a marker")
	if n := rereads.Load(); n != 0 {
		t.Errorf("the read made %d leader reads of %s's next record, want none: each predecessor is a marker the read delivered", n, lc.mailbox)
	}
	requireMisses(t, "the read of copies that each name a marker", lr.a.service, before, linkMisses{})
}

// A predecessor value that the declaration does not write answers unavailable: a session value
// that names a sequence and no time, a session value whose sequence is 0, and a role value that
// names a time beside its sequence. Each names the record before it, so a reader that takes the
// value leniently delivers the copy.
func TestAMalformedPredecessorAnswersUnavailable(t *testing.T) {
	lr := newLinkRig(t, replicaConfig{})
	t.Run("a_session_sequence_with_no_time", func(t *testing.T) {
		lr := lr.on(t)
		lc := lr.context(rigSession)
		first := lc.copy(nil)
		lc.copyValue(native.FormatSequence(first))
		lc.own(0).refused(t, "the read of a copy naming a sequence with no time", []uint64{first})
	})
	t.Run("a_session_sequence_0", func(t *testing.T) {
		lr := lr.on(t)
		lc := lr.context(rigSession)
		first := lc.copy(nil)
		lc.copyValue(fmt.Sprintf("0 %d", lr.r.storedAt(first).UnixMilli()))
		lc.own(0).refused(t, "the read of a copy naming the sequence 0", []uint64{first})
	})
	t.Run("a_role_value_with_a_time", func(t *testing.T) {
		lr := lr.on(t)
		const role = "link-malformed"
		first := lr.r.writer.RoleCopy(catchuptest.CopyProject, role, 0)
		lr.r.writer.RoleCopyNaming(catchuptest.CopyProject, role, first, fmt.Sprintf("%d %d", first, lr.r.storedAt(first).UnixMilli()))
		daemonRefused(t, "the daemon's read of a role copy naming a time beside its predecessor", lr.daemonRole(role))
	})
}

func (lr *linkRig) copyNamingTwice(sid, ctx string, predecessor uint64) (uint64, []string) {
	lr.t.Helper()
	named := lr.r.named(predecessor)
	values := []string{
		must(native.FormatMailboxPredecessor(*named)),
		must(native.FormatMailboxPredecessor(native.MailboxPredecessor{Seq: named.Seq, UnixMs: named.UnixMs + 1})),
	}
	mailbox := must(native.SessionMailboxSubject(sid, ctx))
	header := natsgo.Header(must(native.BuildFanoutCopyHeader(native.FanoutCopy{
		SourceSubject: contracts.AgentSubject(catchuptest.CopyProject, sid), SourceStreamID: lr.r.writer.NotificationsIdentity(), SourceSeq: 1,
		Sender: "ses_catchup_sender", PublicationID: native.MsgIDPublicationID(id.New()),
		OriginProject: catchuptest.CopyProject, MailboxSubject: mailbox, MailboxStreamID: lr.r.writer.MailboxIdentity(),
		SessionContexts: []string{ctx}, ContextCap: catchuptest.ContextCap,
	})).Map())
	header.Del(native.HeaderNatsExpectedLastSubjectSequence)
	header.Del(native.HeaderNatsExpectedLastSubjectSequenceSubject)
	header[native.HeaderMailboxPredecessor] = values
	ack, err := lr.r.js.PublishMsg(testnats.Context(lr.t), &natsgo.Msg{Subject: mailbox, Header: header})
	if err != nil {
		lr.t.Fatalf("store a copy naming the predecessors %q on %s: %v", values, mailbox, err)
	}
	return ack.Sequence, values
}

func TestACopyNamingTwoMailboxPredecessorsIsRefusedAndCounted(t *testing.T) {
	const (
		mergedSession    = "ses_link_twice_named_merged"
		recoveredSession = "ses_link_twice_recovered_merged"
		successor        = "ses_link_twice_named_successor"
		predecessor      = "ses_link_twice_named_predecessor"
		series           = "envoy_catchup_copies_refused_total"
	)
	chains := catchuptest.NewChains()
	log := &refusalLog{}
	base := newLinkRig(t, replicaConfig{chain: chains, logger: slog.New(log)}, mergedSession, recoveredSession, successor)
	refusals := func(t *testing.T, lr *linkRig) func(what string, refused uint64, values []string, want linkMisses) {
		t.Helper()
		misses, copies := mailboxMisses(t, lr.a.service), counter(t, lr.a.service, series)
		return func(what string, refused uint64, values []string, want linkMisses) {
			t.Helper()
			requireMisses(t, what, lr.a.service, misses, want)
			if got := counter(t, lr.a.service, series) - copies; got != want.persisting {
				t.Errorf("%s counted %s %d times, want %d", what, series, got, want.persisting)
			}
			if !log.names(refused, native.HeaderMailboxPredecessor, native.RefusalDuplicateHeader) {
				t.Errorf("%s logged no line naming %s, the sequence %d and the %s refusal for %s", what, native.MailboxStream, refused, native.RefusalDuplicateHeader, native.HeaderMailboxPredecessor)
			}
			if got := log.headerValues(refused, native.HeaderMailboxPredecessor); !slices.Equal(got, values) {
				t.Errorf("%s logged %s as %q, want both its values, %q", what, native.HeaderMailboxPredecessor, got, values)
			}
		}
	}
	t.Run("own_mailbox_delivered", func(t *testing.T) {
		lr := base.on(t)
		lc := lr.context(rigSession)
		first := lc.copy(nil)
		refused, values := lr.copyNamingTwice(lc.sid, lc.n, first)
		lc.copy(lr.r.named(refused))
		counted := refusals(t, lr)
		what := fmt.Sprintf("the own-mailbox read of the copy %d, the copy %d naming it twice and a copy after it", first, refused)
		lc.own(0).refused(t, what, []uint64{first})
		counted(what, refused, values, linkMisses{persisting: 1})
		next := "the read from the last frame of " + what
		lc.own(first).refused(t, next, nil)
		counted(next, refused, values, linkMisses{persisting: 2})
	})
	t.Run("own_mailbox_recovered_by_a_re-read", func(t *testing.T) {
		lr := base.on(t)
		lc := lr.context(rigSession)
		first := lc.copy(nil)
		refused, values := lr.copyNamingTwice(lc.sid, lc.n, first)
		naming := lc.copy(lr.r.named(refused))
		passed := skipMailboxRecord(t, lr.r, lr.a, refused, passedOnce)
		counted := refusals(t, lr)
		what := fmt.Sprintf("the own-mailbox read that passed over the copy %d naming %d twice, which the re-read of %d recovers", refused, first, naming)
		lc.own(0).refused(t, what, []uint64{first})
		requirePassed(t, passed, false)
		counted(what, refused, values, linkMisses{healed: 1, persisting: 1})
	})
	t.Run("merged_view", func(t *testing.T) {
		lr := base.on(t)
		lc := lr.scopedContext(mergedSession)
		sibling := newContext()
		before := []uint64{lc.copy(nil), lr.linkCopy(lc.sid, sibling, nil)}
		between := lc.copy(nil)
		refused, values := lr.copyNamingTwice(lc.sid, sibling, before[1])
		lc.copy(nil)
		counted := refusals(t, lr)
		what := fmt.Sprintf("the merged read of %v, the own copy %d and the sibling's copy %d naming %d twice", before, between, refused, before[1])
		lc.merged(0).refused(t, what, append(before, between))
		counted(what, refused, values, linkMisses{persisting: 1})
	})
	t.Run("a_merged_read_recovers_a_copy_before_the_refused_record", func(t *testing.T) {
		lr := base.on(t)
		lc := lr.scopedContext(recoveredSession)
		sibling := newContext()
		first := lr.linkCopy(lc.sid, sibling, nil)
		hidden := lr.linkCopy(lc.sid, sibling, lr.r.named(first))
		own := lc.copy(nil)
		refused, values := lr.copyNamingTwice(lc.sid, sibling, hidden)
		passed := skipMailboxRecord(t, lr.r, lr.a, hidden, passedOnce)
		counted := refusals(t, lr)
		what := "the merged read whose first pass misses a live copy before a record with two predecessor values"
		lc.merged(0).refused(t, what, []uint64{first, hidden, own})
		requirePassed(t, passed, false)
		counted(what, refused, values, linkMisses{healed: 1, persisting: 1})
	})
	t.Run("inherited_read", func(t *testing.T) {
		lr := base.on(t)
		chains.Set(successor, chainRows(successor, catchup.PredecessorGone, time.Now().Add(time.Hour), predecessor)...)
		lc := lr.scopedContext(successor)
		mailbox := newContext()
		first := lr.linkCopy(predecessor, mailbox, nil)
		refused, values := lr.copyNamingTwice(predecessor, mailbox, first)
		lr.linkCopy(predecessor, mailbox, lr.r.named(refused))
		counted := refusals(t, lr)
		what := fmt.Sprintf("the inherited read of %s's copy %d and its copy %d naming that one twice", predecessor, first, refused)
		answer, frames := lc.c.inherit("", nil)
		if refusal := answer.Refusal; refusal == nil || refusal.Code != listenerwire.CatchupRefusalUnavailable || refusal.RetryAfterMs == nil || *refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
			t.Errorf("%s was answered %s, want unavailable with retry_after_ms %d", what, encoded(answer), listenerwire.CatchupUnavailableRetryAfterMs)
		}
		if sent := sequences(framesOfDeliveries(frames)); !slices.Equal(sent, []uint64{first}) {
			t.Errorf("%s sent the frames %v, want only the copy %d before the refused record", what, sent, first)
		}
		counted(what, refused, values, linkMisses{persisting: 1})
	})
	t.Run("a_tail_check_at_the_first_predecessor_record", func(t *testing.T) {
		const tailPredecessor = "ses_link_twice_tail_predecessor"
		lr := base.on(t)
		chains.Set(successor, chainRows(successor, catchup.PredecessorGone, time.Now().Add(time.Hour), tailPredecessor)...)
		lc := lr.scopedContext(successor)
		mailbox := newContext()
		below := lr.linkCopy(tailPredecessor, mailbox, nil)
		lr.r.writer.Position(tailPredecessor, mailbox, native.NativePosition{MailboxStreamID: lr.r.writer.MailboxIdentity(), MailboxSeq: below})
		refused, values := lr.copyNamingTwice(tailPredecessor, mailbox, below)
		lr.r.putPredecessorProgress(successor, lc.n, tailPredecessor, listenerwire.CatchupPredecessorProgress{MailboxStreamID: lr.r.writer.MailboxIdentity(), Progress: below, SentThrough: below})
		counted := refusals(t, lr)
		beforeTail, beforeCopies := mailboxMisses(t, lr.a.service), counter(t, lr.a.service, series)
		what := "the tail check at a predecessor's first unread record with two predecessor headers"
		requirePredecessorMail(t, lc.c.tailProgress(nil), true)
		requireMisses(t, what, lr.a.service, beforeTail, linkMisses{})
		if got := counter(t, lr.a.service, series) - beforeCopies; got != 0 {
			t.Errorf("%s counted %s %d times, want none before a content read", what, series, got)
		}
		answer, frames := lc.c.inherit("", nil)
		if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || len(frames) != 0 {
			t.Errorf("the inherited read after the tail check sent %v and answered %+v, want unavailable before the first record", sequences(framesOfDeliveries(frames)), answer)
		}
		counted("the inherited read after the tail check", refused, values, linkMisses{persisting: 1})
	})
	t.Run("a_daemon_page_refuses_the_record", func(t *testing.T) {
		lr := base.on(t)
		ctx := newContext()
		first := lr.linkCopy(rigSession, ctx, nil)
		refused, values := lr.copyNamingTwice(rigSession, ctx, first)
		counted := refusals(t, lr)
		daemonRefused(t, "the daemon page of a record naming two predecessors", lr.daemon.read(infraToken, listenerwire.CatchupDaemonReadRequest{
			RequestID: newRequestID(), SessionID: rigSession, ContextID: ctx,
			StreamID: lr.r.writer.MailboxIdentity(), AfterSeq: &first, Max: 100,
		}))
		counted("the daemon page", refused, values, linkMisses{persisting: 1})
	})
	t.Run("a_daemon_page_ignores_a_refused_record_above_its_capture", func(t *testing.T) {
		var lr *linkRig
		var armed atomic.Bool
		var inserted atomic.Uint64
		ctx := newContext()
		var first uint64
		lr = newLinkRig(t, replicaConfig{hooks: catchup.Hooks{StreamStatus: func(_ context.Context, stream string, status bus.StreamStatus) (bus.StreamStatus, error) {
			if stream == native.MailboxStream && armed.CompareAndSwap(true, false) {
				refused, _ := lr.copyNamingTwice(rigSession, ctx, first)
				inserted.Store(refused)
			}
			return status, nil
		}}})
		first = lr.linkCopy(rigSession, ctx, nil)
		captured := lr.linkCopy(rigSession, newContext(), nil)
		before := mailboxMisses(t, lr.a.service)
		armed.Store(true)
		page := daemonPage(t, "the daemon page captured before the refused record was stored", lr.daemon.read(infraToken, listenerwire.CatchupDaemonReadRequest{
			RequestID: newRequestID(), SessionID: rigSession, ContextID: ctx,
			StreamID: lr.r.writer.MailboxIdentity(), AfterSeq: &first, Max: 100,
		}), nil)
		if refused := inserted.Load(); refused <= captured {
			t.Fatalf("the concurrent record was %d, want above captured tail %d", refused, captured)
		}
		if page.NextSeq != first {
			t.Errorf("the daemon page cursor is %d, want %d before the concurrent refused record", page.NextSeq, first)
		}
		requireMisses(t, "the daemon page before the concurrent refused record", lr.a.service, before, linkMisses{})
	})
}

// A session record with no Envoy-Mailbox-Predecessor and a role record whose
// Envoy-Role-Predecessor is 0 each start their chain: a read whose cursor lies below a removed
// record delivers each, with no second read, no count and no refusal.
func TestAChainStartsAtNoHeaderOrZero(t *testing.T) {
	lr := newLinkRig(t, replicaConfig{})
	t.Run("a_session_record_with_no_header", func(t *testing.T) {
		lr := lr.on(t)
		lc := lr.context(rigSession)
		removed := lc.copy(nil)
		first := lc.copy(nil)
		second := lc.copy(lr.r.named(first))
		lr.remove(removed)
		rereads := countRereads(t, lr.a, lc.mailbox)
		before := mailboxMisses(t, lr.a.service)
		read := lc.own(0)
		read.delivered(t, "the read of a chain that starts at a record with no header", []uint64{first, second})
		read.noGap(t, "the read of a chain that starts at a record with no header")
		if n := rereads.Load(); n != 0 {
			t.Errorf("the read made %d leader reads of %s's next record, want none", n, lc.mailbox)
		}
		requireMisses(t, "the read of a chain that starts at a record with no header", lr.a.service, before, linkMisses{})
	})
	t.Run("a_role_record_whose_value_is_0", func(t *testing.T) {
		lr := lr.on(t)
		const role = "link-starts"
		lr.remove(lr.r.writer.RoleCopy(catchuptest.CopyProject, role, 0))
		first := lr.r.writer.RoleCopy(catchuptest.CopyProject, role, 0)
		second := lr.r.writer.RoleCopy(catchuptest.CopyProject, role, first)
		before := mailboxMisses(t, lr.a.service)
		daemonPage(t, "the daemon's read of a role chain that starts at 0", lr.daemonRole(role), []uint64{first, second})
		requireMisses(t, "the daemon's read of a role chain that starts at 0", lr.a.service, before, linkMisses{})
	})
}

// After stream_replaced the read discards the earlier identity's cursor and checks the first
// record it returns like every later one. A restored history whose tip B is followed by a term
// marker M naming B and a copy C naming M, read with B passed over once, returns M first: the read
// delivers B before C. A sound restored history delivers every retained copy, and its first
// record's predecessor, removed and named at a time past its expiry, tells no gap beside
// stream_replaced.
func TestAfterStreamReplacedTheFirstRecordsPredecessorIsChecked(t *testing.T) {
	lr := newLinkRig(t, replicaConfig{})
	// restored writes, under the identity now, a context's history whose first retained record names
	// a removed predecessor past its expiry and holds records more, and the context's position at
	// its last record; gives the stream a new identity, as a restore does; and writes after it the
	// term marker naming the restored tip and a copy naming the marker. It returns the restored
	// records and that copy.
	restored := func(lr *linkRig, lc *linkContext, more int) (history []uint64, after uint64) {
		removed := lc.copy(nil)
		history = append(history, lc.copy(&native.MailboxPredecessor{Seq: removed, UnixMs: expiredMs()}))
		for range more {
			history = append(history, lc.copy(lr.r.named(history[len(history)-1])))
		}
		lr.remove(removed)
		tip := history[len(history)-1]
		lr.r.writer.Position(lc.sid, lc.n, native.NativePosition{MailboxStreamID: lr.r.writer.MailboxIdentity(), MailboxSeq: tip, AccountedSeq: tip, AccountedAt: time.Now()})
		lr.r.writer.SetMailboxIdentity(id.New())
		term := lr.r.writer.TermMarker(lc.sid, lc.n, *lr.r.named(tip))
		return history, lc.copy(lr.r.named(term))
	}
	replacedAt := func(t *testing.T, what string, result listenerwire.CatchupFramesResult, first uint64) {
		t.Helper()
		if gap := result.Gap; gap == nil || gap.Kind != native.GapKindStreamReplaced || gap.FirstSeq != first {
			t.Errorf("%s answered the gap %+v, want stream_replaced from %d", what, gap, first)
		}
	}
	t.Run("a_tip_passed_over_once", func(t *testing.T) {
		lr := lr.on(t)
		lc := lr.context(rigSession)
		history, after := restored(lr, lc, 0)
		tip := history[0]
		passed := skipMailboxRecord(t, lr.r, lr.a, tip, passedOnce)
		before := mailboxMisses(t, lr.a.service)
		read := lc.own(tip)
		result := read.delivered(t, "the read after the restore that passed over the tip once", []uint64{tip, after})
		replacedAt(t, "the read after the restore that passed over the tip once", result, tip)
		if carried := gapFrames(read.frames); len(carried) != 0 {
			t.Errorf("the read after the restore told a retention gap on the frames %v beside stream_replaced, want none", carried)
		}
		requirePassed(t, passed, false)
		requireMisses(t, "the read after the restore that passed over the tip once", lr.a.service, before, linkMisses{healed: 1})
	})
	t.Run("a_sound_restored_history", func(t *testing.T) {
		lr := lr.on(t)
		lc := lr.context(rigSession)
		history, after := restored(lr, lc, 1)
		before := mailboxMisses(t, lr.a.service)
		read := lc.own(history[len(history)-1])
		result := read.delivered(t, "the read of a sound restored history", append(slices.Clone(history), after))
		replacedAt(t, "the read of a sound restored history", result, history[0])
		if carried := gapFrames(read.frames); len(carried) != 0 {
			t.Errorf("the read of a sound restored history told a retention gap on the frames %v beside stream_replaced, want none", carried)
		}
		if now := mailboxMisses(t, lr.a.service); now.persisting != before.persisting {
			t.Errorf("the read of a sound restored history counted %d persisting, want none", now.persisting-before.persisting)
		}
	})
}

// After stream_replaced, a gap that the predecessor check tells above the read's first frame is
// told, though a re-read delivered that frame's record after the record whose check told the gap.
// The restored history holds copies A, B and C: A names a removed copy past its expiry, B names A,
// and C names B at a time past its expiry, B removed. With A passed over once, the read returns C
// first, whose re-read heals A: stream_replaced covers the removed copy before A, the first frame,
// and B's gap rides on C's frame, counted told once.
func TestAfterStreamReplacedAGapAboveTheFirstFrameIsTold(t *testing.T) {
	lr := newLinkRig(t, replicaConfig{})
	lc := lr.context(rigSession)
	removed := lc.copy(nil)
	first := lc.copy(&native.MailboxPredecessor{Seq: removed, UnixMs: expiredMs()})
	middle := lc.copy(lr.r.named(first))
	last := lc.copy(&native.MailboxPredecessor{Seq: middle, UnixMs: expiredMs()})
	lr.remove(removed, middle)
	lr.r.writer.Position(lc.sid, lc.n, native.NativePosition{MailboxStreamID: lr.r.writer.MailboxIdentity(), MailboxSeq: last, AccountedSeq: last, AccountedAt: time.Now()})
	lr.r.writer.SetMailboxIdentity(id.New())
	passed := skipMailboxRecord(t, lr.r, lr.a, first, passedOnce)
	before := mailboxMisses(t, lr.a.service)
	what := fmt.Sprintf("the read after the restore that passed over %d once, with %d removed", first, middle)
	read := lc.own(last)
	result := read.delivered(t, what, []uint64{first, last})
	if gap := result.Gap; gap == nil || gap.Kind != native.GapKindStreamReplaced || gap.FirstSeq != first {
		t.Errorf("%s answered the gap %+v, want stream_replaced from %d", what, gap, first)
	}
	if carried := gapFrames(read.frames); !slices.Equal(carried, []uint64{last}) {
		t.Errorf("%s told a retention gap on the frames %v, want it on %d alone", what, carried, last)
	}
	requirePassed(t, passed, false)
	requireMisses(t, what, lr.a.service, before, linkMisses{told: 1})
}

// The daemon's page after stream_replaced judges its records' gaps by the lowest record its check
// delivered, the page's first item, though a re-read delivered it after the record whose check told
// the gap: copies A, B and C of a session mailbox, A naming a removed copy past its expiry, C
// naming B at a time past its expiry, B removed, and A passed over once. The first page holds A
// with stream_replaced from A and stops before C; the next page, under the identity it names,
// holds C with the retention gap at C, counted told once.
func TestADaemonPageAfterStreamReplacedTellsAGapAboveItsFirstItem(t *testing.T) {
	lr := newLinkRig(t, replicaConfig{})
	ctx := newContext()
	removed := lr.linkCopy(rigSession, ctx, nil)
	first := lr.linkCopy(rigSession, ctx, &native.MailboxPredecessor{Seq: removed, UnixMs: expiredMs()})
	middle := lr.linkCopy(rigSession, ctx, lr.r.named(first))
	last := lr.linkCopy(rigSession, ctx, &native.MailboxPredecessor{Seq: middle, UnixMs: expiredMs()})
	lr.remove(removed, middle)
	earlier := lr.r.writer.MailboxIdentity()
	lr.r.writer.SetMailboxIdentity(id.New())
	passed := skipMailboxRecord(t, lr.r, lr.a, first, passedOnce)
	before := mailboxMisses(t, lr.a.service)
	what := fmt.Sprintf("the daemon's page after the restore that passed over %d once, with %d removed", first, middle)
	page := daemonPage(t, what, lr.daemon.read(infraToken, listenerwire.CatchupDaemonReadRequest{RequestID: newRequestID(), SessionID: rigSession, ContextID: ctx, StreamID: earlier, AfterSeq: &last, Max: 100}), []uint64{first})
	if gap := page.Gap; gap == nil || gap.Kind != native.GapKindStreamReplaced || gap.FirstSeq != first {
		t.Errorf("%s answered the gap %+v, want stream_replaced from %d", what, gap, first)
	}
	requirePassed(t, passed, false)
	requireMisses(t, what, lr.a.service, before, linkMisses{})
	next := page.NextSeq
	what = fmt.Sprintf("the daemon's next page, after %d under %s", next, page.StreamID)
	page = daemonPage(t, what, lr.daemon.read(infraToken, listenerwire.CatchupDaemonReadRequest{RequestID: newRequestID(), SessionID: rigSession, ContextID: ctx, StreamID: page.StreamID, AfterSeq: &next, Max: 100}), []uint64{last})
	if gap := page.Gap; gap == nil || gap.Kind != native.GapKindRetention || gap.FirstSeq != last {
		t.Errorf("%s answered the gap %+v, want retention from %d", what, gap, last)
	}
	requireMisses(t, "the daemon's two pages", lr.a.service, before, linkMisses{told: 1})
}

// A read after stream_replaced whose predecessor check tells a retention gap above its first frame
// before an item R that cannot carry it, naming the removed copy B at a time past its expiry, ends
// before R: it sends only the frames below B and answers stream_replaced with bound_ended. A client
// that applies the answer, taking its identity and asking again from its last frame, gets the
// retention gap before R in the answer and told counts it once. In the own-mailbox read, copy A
// comes before B and R is a rebuild marker, whose frame the second read sends. In the merged view, R
// is a term marker, which gives no frame, and the last item of the read; copy A, a sibling
// mailbox's copy X, B, another sibling's copy D and R lie in that order, and the first read sends A
// and X, and holds D back, whose frame would carry the read past B, for the second to send.
func TestAReadAfterStreamReplacedEndsBeforeAGapItCannotCarry(t *testing.T) {
	const mergedSession = "ses_link_replaced_merged"
	base := newLinkRig(t, replicaConfig{}, mergedSession)
	replacedAt := func(t *testing.T, what string, result listenerwire.CatchupFramesResult, first uint64) {
		t.Helper()
		if gap := result.Gap; gap == nil || gap.Kind != native.GapKindStreamReplaced || gap.FirstSeq != first || !result.BoundEnded {
			t.Errorf("%s answered the gap %+v with bound_ended %t, want stream_replaced from %d with bound_ended", what, gap, result.BoundEnded, first)
		}
	}
	toldInAnswer := func(t *testing.T, what string, read linkRead, result listenerwire.CatchupFramesResult, tail uint64) {
		t.Helper()
		if gap := result.Gap; gap == nil || gap.Kind != native.GapKindRetention || gap.FirstSeq != tail+1 || result.BoundEnded {
			t.Errorf("%s answered the gap %+v with bound_ended %t, want retention from %d", what, gap, result.BoundEnded, tail+1)
		}
		if carried := gapFrames(read.frames); len(carried) != 0 {
			t.Errorf("%s told a retention gap on the frames %v, want it in the answer alone", what, carried)
		}
	}
	t.Run("own_mailbox", func(t *testing.T) {
		lr := base.on(t)
		lc := lr.context(rigSession)
		first := lc.copy(nil)
		removed := lc.copy(lr.r.named(first))
		marker := lc.rebuildMarkerNaming(native.MailboxPredecessor{Seq: removed, UnixMs: expiredMs()})
		lr.remove(removed)
		lr.r.writer.Position(lc.sid, lc.n, native.NativePosition{MailboxStreamID: lr.r.writer.MailboxIdentity(), MailboxSeq: marker, AccountedSeq: marker, AccountedAt: time.Now()})
		lr.r.writer.SetMailboxIdentity(id.New())
		before := mailboxMisses(t, lr.a.service)
		what := fmt.Sprintf("the own-mailbox read after the restore of %d, the removed %d and the marker %d", first, removed, marker)
		result := lc.own(marker).delivered(t, what, []uint64{first})
		replacedAt(t, what, result, first)
		requireMisses(t, what, lr.a.service, before, linkMisses{})
		lr.r.writer.Position(lc.sid, lc.n, native.NativePosition{MailboxStreamID: result.MailboxStreamID, MailboxSeq: result.LastFrameSeq, AccountedSeq: result.TailSeq, AccountedAt: time.Now()})
		what = fmt.Sprintf("the own-mailbox read again from %d under %s", result.LastFrameSeq, result.MailboxStreamID)
		again := lc.own(result.LastFrameSeq)
		toldInAnswer(t, what, again, again.delivered(t, what, []uint64{marker}), marker)
		requireMisses(t, what, lr.a.service, before, linkMisses{told: 1})
	})
	t.Run("merged_view", func(t *testing.T) {
		lr := base.on(t)
		lc := lr.scopedContext(mergedSession)
		first := lc.copy(nil)
		below := lr.linkCopy(lc.sid, newContext(), nil)
		removed := lc.copy(lr.r.named(first))
		between := lr.linkCopy(lc.sid, newContext(), nil)
		marker := lr.r.writer.TermMarker(lc.sid, lc.n, native.MailboxPredecessor{Seq: removed, UnixMs: expiredMs()})
		lr.remove(removed)
		earlier := lr.r.writer.MailboxIdentity()
		lr.r.writer.SetMailboxIdentity(id.New())
		before := mailboxMisses(t, lr.a.service)
		what := fmt.Sprintf("the merged read after the restore of %d, a sibling's %d, the removed %d, a sibling's %d and the term marker %d", first, below, removed, between, marker)
		result := lc.read(func(id string) listenerwire.CatchupCatchupRequest { return merged(id, earlier, 0) }).delivered(t, what, []uint64{first, below})
		replacedAt(t, what, result, first)
		requireMisses(t, what, lr.a.service, before, linkMisses{})
		lr.r.writer.Position(lc.sid, lc.n, native.NativePosition{MailboxStreamID: result.MailboxStreamID, ReadSeq: result.LastFrameSeq, AccountedSeq: result.TailSeq, AccountedAt: time.Now()})
		what = fmt.Sprintf("the merged read again from %d under %s", result.LastFrameSeq, result.MailboxStreamID)
		again := lc.read(func(id string) listenerwire.CatchupCatchupRequest {
			return merged(id, result.MailboxStreamID, result.LastFrameSeq)
		})
		toldInAnswer(t, what, again, again.delivered(t, what, []uint64{between}), marker)
		requireMisses(t, what, lr.a.service, before, linkMisses{told: 1})
	})
}

func (lc *linkContext) rebuildMarkerNaming(predecessor native.MailboxPredecessor) uint64 {
	lc.lr.t.Helper()
	value, err := native.FormatMailboxPredecessor(predecessor)
	if err != nil {
		lc.lr.t.Fatalf("the predecessor %+v of a rebuild marker: %v", predecessor, err)
	}
	header := natsgo.Header{}
	header.Set(native.HeaderNatsTTL, native.FanoutCopyTTL)
	header.Set(native.HeaderNatsMsgID, native.FanoutMsgIDPrefix+"marker-"+id.New())
	header.Set(native.HeaderMailboxStreamID, lc.lr.r.writer.MailboxIdentity())
	header.Set(native.HeaderMarker, native.MarkerRebuildComplete)
	header.Set(native.HeaderMailboxPredecessor, value)
	ack, err := lc.lr.r.js.PublishMsg(testnats.Context(lc.lr.t), &natsgo.Msg{Subject: lc.mailbox, Header: header})
	if err != nil {
		lc.lr.t.Fatalf("store a rebuild marker on %s naming %+v: %v", lc.mailbox, predecessor, err)
	}
	return ack.Sequence
}

// On a role mailbox after a restore, the first role copy C under the new identity names the
// subject's highest retained role copy B. A daemon read from the earlier identity's cursor, with B
// passed over once so that C is the first record it returns, delivers B before C, with the
// stream_replaced gap.
func TestARoleChainAfterARestoreDeliversTheTipFirst(t *testing.T) {
	lr := newLinkRig(t, replicaConfig{})
	const role = "link-restored"
	tip := lr.r.writer.RoleCopy(catchuptest.CopyProject, role, 0)
	earlier := lr.r.writer.MailboxIdentity()
	lr.r.writer.SetMailboxIdentity(id.New())
	next := lr.r.writer.RoleCopy(catchuptest.CopyProject, role, tip)
	passed := skipMailboxRecord(t, lr.r, lr.a, tip, passedOnce)
	before := mailboxMisses(t, lr.a.service)
	request := lr.daemon.roleRead(catchuptest.CopyProject, role, 100)
	request.StreamID, request.AfterSeq = earlier, &tip
	page := daemonPage(t, "the daemon's read of the role after the restore", lr.daemon.read(infraToken, request), []uint64{tip, next})
	if gap := page.Gap; gap == nil || gap.Kind != native.GapKindStreamReplaced || gap.FirstSeq != tip {
		t.Errorf("the daemon's read of the role after the restore answered the gap %+v, want stream_replaced from %d", gap, tip)
	}
	requirePassed(t, passed, false)
	requireMisses(t, "the daemon's read of the role after the restore", lr.a.service, before, linkMisses{healed: 1})
}

// A daemon read of a role mailbox after a restore, from the earlier identity's cursor, checks the
// first record it returns like every later one, though that record's predecessor lies below the
// cursor the stream's first sequence gives: role copies A, B naming A and C naming B, with every
// record below B purged. A sweep watermark at A explains A, and the read returns B and C with the
// stream_replaced gap and no count; a watermark below A, or a failed answer, leaves A unexplained,
// so the read answers unavailable and counts persisting once.
func TestADaemonReadAfterARestoreChecksItsFirstRecordsPredecessor(t *testing.T) {
	watermarks := catchuptest.NewSweepWatermarks()
	base := newLinkRig(t, replicaConfig{sweepWatermarks: watermarks})
	refused := errors.New("the role service refused the sweep-watermark request")
	for _, c := range []struct {
		name, role string
		answer     func(subject string, removed uint64)
		explained  bool
	}{
		{"a_watermark_at_the_purged_copy", "link-replaced-at", func(subject string, removed uint64) { watermarks.Set(subject, removed) }, true},
		{"a_watermark_below_it", "link-replaced-below", func(subject string, removed uint64) { watermarks.Set(subject, removed-1) }, false},
		{"a_failed_answer", "link-replaced-failed", func(subject string, _ uint64) { watermarks.Fail(subject, refused) }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			lr := base.on(t)
			copies := lr.roleChain(c.role, 3)
			stream, err := lr.r.js.Stream(testnats.Context(t), native.MailboxStream)
			if err != nil {
				t.Fatalf("open %s: %v", native.MailboxStream, err)
			}
			if err := stream.Purge(testnats.Context(t), jetstream.WithPurgeSequence(copies[1])); err != nil {
				t.Fatalf("purge %s below %d: %v", native.MailboxStream, copies[1], err)
			}
			earlier := lr.r.writer.MailboxIdentity()
			lr.r.writer.SetMailboxIdentity(id.New())
			c.answer(roleMailbox(t, c.role), copies[0])
			before := mailboxMisses(t, lr.a.service)
			request := lr.daemon.roleRead(catchuptest.CopyProject, c.role, 100)
			request.StreamID, request.AfterSeq = earlier, &copies[2]
			answer := lr.daemon.read(infraToken, request)
			what := fmt.Sprintf("the daemon's read of the role after the restore, whose first record %d names the purged %d", copies[1], copies[0])
			if !c.explained {
				daemonRefused(t, what, answer)
				requireMisses(t, what, lr.a.service, before, linkMisses{persisting: 1})
				return
			}
			page := daemonPage(t, what, answer, copies[1:])
			if gap := page.Gap; gap == nil || gap.Kind != native.GapKindStreamReplaced || gap.FirstSeq != copies[1] {
				t.Errorf("%s answered the gap %+v, want stream_replaced from %d", what, gap, copies[1])
			}
			requireMisses(t, what, lr.a.service, before, linkMisses{})
		})
	}
}

// A re-read that does not reach the copy C it was made for counts for nothing: answered from an
// older state that holds neither C nor its predecessor B, as a deposed leader answers it and the
// read of the newest copy that shows its end, it is made once more, and a second that reaches C and
// returns B heals the gap. C names B at a time past its expiry, so a reader that takes the short
// re-read as proof that B is gone passes B over. A second re-read that falls short too answers
// unavailable and counts outcome persisting.
func TestAReReadThatDoesNotReachTheCopyIsMadeOnceMore(t *testing.T) {
	lr := newLinkRig(t, replicaConfig{})
	for _, short := range []int64{1, 2} {
		t.Run(fmt.Sprintf("%d_short_re-reads", short), func(t *testing.T) {
			lr := lr.on(t)
			lc := lr.context(rigSession)
			first := lc.copy(nil)
			skipped := lc.copy(lr.r.named(first))
			last := lc.copy(&native.MailboxPredecessor{Seq: skipped, UnixMs: expiredMs()})
			var dropped atomic.Bool
			t.Cleanup(catchup.AnswerReaderReadsForTest(lr.a.service, func(read bus.ReaderRead, consumer func() ([]bus.SubjectMessage, uint64, error)) ([]bus.SubjectMessage, uint64, error) {
				batch, pending, err := consumer()
				i := slices.IndexFunc(batch, func(msg bus.SubjectMessage) bool { return msg.Sequence == skipped })
				if err != nil || i < 0 || dropped.Swap(true) {
					return batch, pending, err
				}
				return slices.Delete(slices.Clone(batch), i, i+1), pending, nil
			}))
			newest, err := (&bus.Client{Conn: lr.r.operator}).MessageAt(testnats.Context(t), native.MailboxStream, first)
			if err != nil {
				t.Fatal(err)
			}
			var rereads atomic.Int64
			var older atomic.Bool
			t.Cleanup(catchup.AnswerStoreReadsForTest(lr.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				switch {
				case read.Stream != native.MailboxStream || read.Subject != lc.mailbox:
				case read.Seq == first+1 && rereads.Add(1) <= short:
					older.Store(true)
					return bus.SubjectMessage{}, bus.ErrNoMessage
				case read.Seq == 0 && older.Swap(false):
					return newest, nil
				}
				return leader()
			}))
			before := mailboxMisses(t, lr.a.service)
			read := lc.own(0)
			if short == 1 {
				read.delivered(t, "the read whose first re-read fell short", []uint64{first, skipped, last})
				read.noGap(t, "the read whose first re-read fell short")
				requireMisses(t, "the read whose first re-read fell short", lr.a.service, before, linkMisses{healed: 1})
			} else {
				read.refused(t, "the read whose two re-reads fell short", []uint64{first})
				requireMisses(t, "the read whose two re-reads fell short", lr.a.service, before, linkMisses{persisting: 1})
			}
			if n := rereads.Load(); n != 2 {
				t.Errorf("the read began %d re-reads of %s after %d, want 2", n, lc.mailbox, first)
			}
		})
	}
}

// A session copy C whose Envoy-Mailbox-Predecessor names B at the time 0, fan-out's word for a B it
// found removed at the leader, with B missing there and in the re-read, is told at once as a
// retention gap at C, counted told, with no persisting.
func TestAZeroTimePredecessorIsToldAtOnce(t *testing.T) {
	lr := newLinkRig(t, replicaConfig{})
	lc := lr.context(rigSession)
	first := lc.copy(nil)
	removed := lc.copy(lr.r.named(first))
	last := lc.copy(&native.MailboxPredecessor{Seq: removed, UnixMs: 0})
	lr.remove(removed)
	before := mailboxMisses(t, lr.a.service)
	read := lc.own(0)
	result := read.delivered(t, "the read of a copy naming a removed predecessor at the time 0", []uint64{first, last})
	if carried := gapFrames(read.frames); !slices.Equal(carried, []uint64{last}) || result.Gap != nil {
		t.Errorf("the read told a retention gap on the frames %v and in its answer %+v, want it on the frame of %d alone", carried, result.Gap, last)
	}
	requireMisses(t, "the read of a copy naming a removed predecessor at the time 0", lr.a.service, before, linkMisses{told: 1})
}

// A term marker of fan-out's format between two session copies names the copy before it, is named
// by the copy after it, and is checked like a copy: with the previous term's last copy passed over
// once, the marker's own predecessor heals it. The marker gives no frame.
func TestATermMarkerIsCheckedAndGivesNoFrame(t *testing.T) {
	lr := newLinkRig(t, replicaConfig{})
	for _, skip := range []bool{false, true} {
		name := "a_sound_term"
		if skip {
			name = "the_previous_terms_last_copy_passed_over_once"
		}
		t.Run(name, func(t *testing.T) {
			lr := lr.on(t)
			lc := lr.context(rigSession)
			first := lc.copy(nil)
			tip := lc.copy(lr.r.named(first))
			term := lr.r.writer.TermMarker(lc.sid, lc.n, *lr.r.named(tip))
			last := lc.copy(lr.r.named(term))
			want := linkMisses{}
			if skip {
				skipMailboxRecord(t, lr.r, lr.a, tip, passedOnce)
				want.healed = 1
			}
			before := mailboxMisses(t, lr.a.service)
			read := lc.own(0)
			read.delivered(t, "the read of a term marker between two copies", []uint64{first, tip, last})
			read.noGap(t, "the read of a term marker between two copies")
			requireMisses(t, "the read of a term marker between two copies", lr.a.service, before, want)
		})
	}
}

// A record whose Envoy-Marker names term and then a kind no build knows is no term marker the
// frame builder frames: the builder refuses it for its header named twice, so the own-mailbox read
// ends before it as before any item the builder refuses. With copy A, the record naming A and copy C
// naming the record, the read sends A, answers unavailable, counts mailbox persisting once and logs
// the record's sequence with both values of its header.
func TestARecordNamingTermAndAnotherMarkerIsRefusedByTheBuilder(t *testing.T) {
	log := &refusalLog{}
	lr := newLinkRig(t, replicaConfig{logger: slog.New(log)})
	lc := lr.context(rigSession)
	first := lc.copy(nil)
	headers, err := native.BuildFanoutMarkerHeader(native.FanoutMarker{Kind: native.MarkerTerm, MailboxSubject: lc.mailbox, MailboxStreamID: lr.r.writer.MailboxIdentity(), ExpectedSeq: first, Nonce: id.New()})
	if err != nil {
		t.Fatalf("the header of a term marker: %v", err)
	}
	predecessor, err := native.FormatMailboxPredecessor(*lr.r.named(first))
	if err != nil {
		t.Fatalf("the predecessor %d of a term marker: %v", first, err)
	}
	header := natsgo.Header(headers.Map())
	header.Del(native.HeaderNatsExpectedLastSubjectSequence)
	header.Del(native.HeaderNatsExpectedLastSubjectSequenceSubject)
	header.Set(native.HeaderMailboxPredecessor, predecessor)
	header.Add(native.HeaderMarker, unknownMarker)
	ack, err := lr.r.js.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: lc.mailbox, Header: header})
	if err != nil {
		t.Fatalf("store the record naming %s and %s on %s: %v", native.MarkerTerm, unknownMarker, lc.mailbox, err)
	}
	refused := ack.Sequence
	lc.copy(lr.r.named(refused))
	before := mailboxMisses(t, lr.a.service)
	what := fmt.Sprintf("the read of the copy %d and the record %d naming %s and then %s", first, refused, native.MarkerTerm, unknownMarker)
	lc.own(0).refused(t, what, []uint64{first})
	requireMisses(t, what, lr.a.service, before, linkMisses{persisting: 1})
	if !log.names(refused, native.HeaderMarker, native.RefusalDuplicateHeader) {
		t.Errorf("%s logged no line naming %s, the sequence %d and the builder's %s refusal for %s", what, native.MailboxStream, refused, native.RefusalDuplicateHeader, native.HeaderMarker)
	}
	if got, want := log.headerValues(refused, native.HeaderMarker), []string{native.MarkerTerm, unknownMarker}; !slices.Equal(got, want) {
		t.Errorf("%s logged %s as %q, want %q", what, native.HeaderMarker, got, want)
	}
}

// The daemon's read of a session mailbox checks a term marker like a copy and holds it back, since
// it names no project: with copies A and B, the term marker naming B and copy C naming the marker,
// and B passed over once, the marker's own predecessor heals B, the page holds A, B and C, and the
// answer counts the marker held back.
func TestADaemonReadChecksATermMarkerAndHoldsItBack(t *testing.T) {
	lr := newLinkRig(t, replicaConfig{})
	ctx := newContext()
	first := lr.linkCopy(rigSession, ctx, nil)
	tip := lr.linkCopy(rigSession, ctx, lr.r.named(first))
	term := lr.r.writer.TermMarker(rigSession, ctx, *lr.r.named(tip))
	last := lr.linkCopy(rigSession, ctx, lr.r.named(term))
	passed := skipMailboxRecord(t, lr.r, lr.a, tip, passedOnce)
	before := mailboxMisses(t, lr.a.service)
	what := fmt.Sprintf("the daemon's read of a session mailbox with the term marker %d, its predecessor %d passed over once", term, tip)
	result := resultOfDaemonRead(t, what, lr.daemonSession(rigSession, ctx))
	if got, want := seqsOf(result.Page), []uint64{first, tip, last}; !slices.Equal(got, want) || result.HeldBack != 1 {
		t.Errorf("%s read %v and held back %d, want %v and the marker alone", what, got, result.HeldBack, want)
	}
	requirePassed(t, passed, false)
	requireMisses(t, what, lr.a.service, before, linkMisses{healed: 1})
}

// A missing session predecessor that a re-read reaching the copy still lacks is told as a
// retention gap at the copy, counted told, once the ts of a STREAM.INFO reply read after the re-read
// is past its named time, rounded up to the next second, plus 72 hours less 3S plus 60 seconds;
// before that it answers unavailable and counts persisting. With copies one a minute and the cursor
// behind the expiry front, the read returns the oldest live copy with its gap. With B stored while
// a server whose clock runs S behind fan-out's leads, gone from the server S ahead that answers
// the re-read for 2 seconds, and the deposed server S behind, its own clock stepped back 60
// seconds, answering STREAM.INFO, B is told and never counted persisting. A predecessor whose
// time is recent answers unavailable.
func TestAMissingSessionPredecessorPastItsExpiryIsTold(t *testing.T) {
	var serverTime atomic.Pointer[func(subject string) (time.Time, bool)]
	lr := newLinkRig(t, replicaConfig{hooks: catchup.Hooks{EvidenceStatus: func(_ context.Context, subject string, status bus.StreamStatus) (bus.StreamStatus, error) {
		if answer := serverTime.Load(); answer != nil {
			if ts, ok := (*answer)(subject); ok {
				status.ServerTime = ts
			}
		}
		return status, nil
	}}})
	t.Run("copies_one_a_minute_behind_the_expiry_front", func(t *testing.T) {
		lr := lr.on(t)
		lc := lr.context(rigSession)
		front := time.Now().Add(-72*time.Hour - 6*time.Minute)
		var copies []uint64
		for i := range 6 {
			var predecessor *native.MailboxPredecessor
			if i > 0 {
				predecessor = &native.MailboxPredecessor{Seq: copies[i-1], UnixMs: front.Add(time.Duration(i-1) * time.Minute).UnixMilli()}
			}
			copies = append(copies, lc.copy(predecessor))
		}
		lr.remove(copies[:3]...)
		before := mailboxMisses(t, lr.a.service)
		read := lc.own(0)
		result := read.delivered(t, "the read behind the expiry front", copies[3:])
		if carried := gapFrames(read.frames); !slices.Equal(carried, copies[3:4]) || result.Gap != nil {
			t.Errorf("the read behind the expiry front told a retention gap on the frames %v and in its answer %+v, want it on the oldest live copy %d alone", carried, result.Gap, copies[3])
		}
		requireMisses(t, "the read behind the expiry front", lr.a.service, before, linkMisses{told: 1})
	})
	t.Run("three_clocks", func(t *testing.T) {
		lr := lr.on(t)
		lc := lr.context(rigSession)
		first := lc.copy(nil)
		removed := lc.copy(lr.r.named(first))
		named := time.Now().Truncate(time.Second).Add(567 * time.Millisecond)
		last := lc.copy(&native.MailboxPredecessor{Seq: removed, UnixMs: named.UnixMilli()})
		lr.remove(removed)
		s := contracts.ClockSkewBound
		// The server S ahead of fan-out expires B 2S before fan-out's clock reaches its named time
		// plus 72 hours, and has done so 2 seconds before the read; the deposed server S behind
		// answers STREAM.INFO with its own clock stepped back 60 seconds.
		gone := named.Add(72*time.Hour - 2*s + 2*time.Second)
		answer := func(subject string) (time.Time, bool) { return gone.Add(-s - time.Minute), subject == lc.mailbox }
		serverTime.Store(&answer)
		t.Cleanup(func() { serverTime.Store(nil) })
		before := mailboxMisses(t, lr.a.service)
		read := lc.own(0)
		result := read.delivered(t, "the read of a predecessor gone 2 seconds from the server S ahead", []uint64{first, last})
		if carried := gapFrames(read.frames); !slices.Equal(carried, []uint64{last}) || result.Gap != nil {
			t.Errorf("the read told a retention gap on the frames %v and in its answer %+v, want it on the frame of %d alone", carried, result.Gap, last)
		}
		requireMisses(t, "the read of a predecessor gone 2 seconds from the server S ahead", lr.a.service, before, linkMisses{told: 1})
	})
	t.Run("a_recent_time", func(t *testing.T) {
		lr := lr.on(t)
		lc := lr.context(rigSession)
		first := lc.copy(nil)
		removed := lc.copy(lr.r.named(first))
		lc.copy(lr.r.named(removed))
		lr.remove(removed)
		before := mailboxMisses(t, lr.a.service)
		lc.own(0).refused(t, "the read of a removed predecessor whose time is recent", []uint64{first})
		requireMisses(t, "the read of a removed predecessor whose time is recent", lr.a.service, before, linkMisses{persisting: 1})
	})
}

// A daemon page counts a gap it tells once, as it tells it: with copies A and C, C naming B at a
// time past its expiry and B removed, the first page holds A and stops before C, counting nothing,
// and the second page, from A, tells the retention gap at C and counts mailbox told once.
func TestADaemonPageCountsAGapToldOnceAsItTellsIt(t *testing.T) {
	lr := newLinkRig(t, replicaConfig{})
	ctx := newContext()
	first := lr.linkCopy(rigSession, ctx, nil)
	removed := lr.linkCopy(rigSession, ctx, lr.r.named(first))
	last := lr.linkCopy(rigSession, ctx, &native.MailboxPredecessor{Seq: removed, UnixMs: expiredMs()})
	lr.remove(removed)
	before := mailboxMisses(t, lr.a.service)
	what := fmt.Sprintf("the daemon's first page of %d and %d, which names the removed %d past its expiry", first, last, removed)
	page := daemonPage(t, what, lr.daemonSession(rigSession, ctx), []uint64{first})
	if page.Gap != nil {
		t.Errorf("%s answered the gap %+v, want none", what, *page.Gap)
	}
	requireMisses(t, what, lr.a.service, before, linkMisses{})
	next := page.NextSeq
	answer := lr.daemon.read(infraToken, listenerwire.CatchupDaemonReadRequest{RequestID: newRequestID(), SessionID: rigSession, ContextID: ctx, StreamID: page.StreamID, AfterSeq: &next, Max: 100})
	what = fmt.Sprintf("the daemon's second page, after %d", next)
	page = daemonPage(t, what, answer, []uint64{last})
	if gap := page.Gap; gap == nil || gap.Kind != native.GapKindRetention || gap.FirstSeq != last {
		t.Errorf("%s answered the gap %+v, want retention from %d", what, gap, last)
	}
	requireMisses(t, "the daemon's two pages", lr.a.service, before, linkMisses{told: 1})
}

// A tail check's oldest-owed age reads past a gap that its predecessor check tells and counts no
// gap told, since nothing tells the gap: with copy A naming a removed copy past its expiry, the age
// is A's and envoy_catchup_read_misses_total{reader="mailbox"} counts nothing.
func TestTheOldestOwedAgeCountsNoGapTold(t *testing.T) {
	const sid = "ses_link_owed_told"
	clock := &fixedClock{}
	lr := newLinkRig(t, replicaConfig{chain: catchuptest.NewChains(), now: clock.now}, sid)
	lc := lr.scopedContext(sid)
	removed := lc.copy(nil)
	first := lc.copy(&native.MailboxPredecessor{Seq: removed, UnixMs: expiredMs()})
	lr.remove(removed)
	at := lr.r.storedAt(first).Add(time.Hour)
	clock.set(at)
	before := mailboxMisses(t, lr.a.service)
	lc.c.tail()
	what := fmt.Sprintf("the oldest-owed read of %d, which names the removed %d past its expiry", first, removed)
	if got, want := owedAge(t, lr.a.service), ageAt(at, lr.r.storedAt(first)); got != want {
		t.Errorf("%s read the age %d s, want %d s, that of %d", what, got, want, first)
	}
	requireMisses(t, what, lr.a.service, before, linkMisses{})
}

// A role predecessor B that a re-read reaching its copy still lacks is explained when the role
// service's sweep watermark of the subject, which the stand-in answers, is at or above B: the read
// delivers the copies around it with no count. An answer below B, or a failed one, answers
// unavailable and counts persisting.
func TestARolePredecessorIsExplainedByTheSweepWatermark(t *testing.T) {
	watermarks := catchuptest.NewSweepWatermarks()
	lr := newLinkRig(t, replicaConfig{sweepWatermarks: watermarks})
	const role = "link-swept"
	subject := roleMailbox(t, role)
	copies := lr.roleChain(role, 3)
	lr.remove(copies[1])
	refused := errors.New("the role service refused the sweep-watermark request")
	for _, c := range []struct {
		name      string
		answer    func()
		explained bool
	}{
		{"a_watermark_at_the_predecessor", func() { watermarks.Set(subject, copies[1]) }, true},
		{"a_watermark_above_it", func() { watermarks.Set(subject, copies[2]) }, true},
		{"a_watermark_below_it", func() { watermarks.Set(subject, copies[1]-1) }, false},
		{"a_failed_answer", func() { watermarks.Fail(subject, refused) }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			lr := lr.on(t)
			c.answer()
			before := mailboxMisses(t, lr.a.service)
			answer := lr.daemonRole(role)
			if c.explained {
				daemonPage(t, "the daemon's read of a swept role predecessor", answer, []uint64{copies[0], copies[2]})
				requireMisses(t, "the daemon's read of a swept role predecessor", lr.a.service, before, linkMisses{})
			} else {
				daemonRefused(t, "the daemon's read of a role predecessor the watermark does not explain", answer)
				requireMisses(t, "the daemon's read of a role predecessor the watermark does not explain", lr.a.service, before, linkMisses{persisting: 1})
			}
		})
	}
}

// A retention gap that a predecessor P's chain tells in an inherited read before a copy C, for its
// missing copy B, is the successor N's when P is not live, B is above the floor of C's context and
// B's time is 0 or before the link's effective end plus J and S: it is judged by B, never by C.
// Where C is for N, an N's gap rides on C's own frame. Where C is not for N, wherever it is stored,
// the read sends a gap item at C's own subject and sequence, Envoy-Marker: gap with
// Envoy-Gap-Kind: retention, none of C's Envoy- headers and an empty body, and counts it sent: its
// answer names C as P's last sequence, while N's progress passes it only once a report names it.
// Until then a tail check answers predecessor_mail and the next read sends the item again; after
// it the tail check answers no and the next read sends P's next copy D alone. A D already stored
// goes in the same read with no gap on its frame. A gap whose B is at or below its context's
// floor, or whose time is past the end plus J and S, and a live P's gap, give no item. The servers'
// clock answers 80 hours ahead, so each time a copy names, near its predecessor's storing, is past
// its expiry at the read and R1's chain rule tells its gap.
func TestAnInheritedGapBeforeACopyNotForTheSuccessorIsToldByAGapItem(t *testing.T) {
	runs := []string{"for", "not_for", "then_for", "not_ours", "past_end", "past_end_zero", "past_end_acked", "live", "below_progress", "at_floor", "between", "between_for",
		"marker_for", "marker_run_for", "marker_past_end", "marker_run_past_end", "marker_time_within", "marker_two_c3", "marker_two_c4", "marker_reported",
		"marker_progress", "marker_floor", "marker_time"}
	successors := make([]string, len(runs))
	for i, run := range runs {
		successors[i] = "ses_gap_" + run + "_successor"
	}
	chains := catchuptest.NewChains()
	ahead := func(_ context.Context, _ string, status bus.StreamStatus) (bus.StreamStatus, error) {
		status.ServerTime = time.Now().Add(80 * time.Hour)
		return status, nil
	}
	base := newLinkRig(t, replicaConfig{chain: chains, hooks: catchup.Hooks{EvidenceStatus: ahead}}, successors...)
	other := contracts.AgentSubject(catchuptest.CopyProject, "ses_gap_other")
	// register links run's successor to its predecessor P in state until end, registers the
	// successor's context and answers it and P.
	register := func(lr *linkRig, run string, state catchup.PredecessorState, end time.Time) (*linkContext, string) {
		successor, p := "ses_gap_"+run+"_successor", "ses_gap_"+run+"_predecessor"
		chains.Set(successor, chainRows(successor, state, end, p)...)
		return lr.scopedContext(successor), p
	}
	// naming stores in P's context mailbox a copy whose origin is origin (P's direct subject where
	// empty) and that names the removed copy at the time unixMs.
	naming := func(lr *linkRig, p, mailbox, origin string, removed uint64, unixMs int64) uint64 {
		return lr.r.writer.SessionCopy(catchuptest.SessionCopy{
			SessionID: p, ContextID: mailbox, OriginSubject: origin,
			Predecessor: &native.MailboxPredecessor{Seq: removed, UnixMs: unixMs},
		})
	}
	// link makes run's predecessor P gone for an hour more and stores A, B, which names A, and C,
	// whose origin is origin, which names B at its stored time, in a context of P, then removes B.
	// It answers the successor's context, P, P's context, A and C.
	link := func(lr *linkRig, run, origin string) (lc *linkContext, p, mailbox string, first, told uint64) {
		lc, p = register(lr, run, catchup.PredecessorGone, time.Now().Add(time.Hour))
		mailbox = newContext()
		first = lr.linkCopy(p, mailbox, nil)
		removed := lr.linkCopy(p, mailbox, lr.r.named(first))
		told = naming(lr, p, mailbox, origin, removed, lr.r.named(removed).UnixMs)
		lr.remove(removed)
		return lc, p, mailbox, first, told
	}
	// requireItem fails t unless d is a retention gap item at sequence told of P's context
	// mailbox, with no copy and no body.
	requireItem := func(t *testing.T, d delivery, p, mailbox string, told uint64) {
		t.Helper()
		subject, err := native.SessionMailboxSubject(p, mailbox)
		if err != nil {
			t.Fatal(err)
		}
		f := d.frame
		if gap := f.Item.Gap; f.Sequence != told || f.Subject != subject || f.Item.Type != native.ItemTypeGap || f.Item.Copy != nil || gap == nil || gap.Kind != native.GapKindRetention || f.GapBefore != nil || len(d.msg.Data) != 0 {
			t.Errorf("the inherited read sent at %d of %s the item %+v, gap before %+v, with a body of %d bytes, want a retention gap item at %d of %s with an empty body in the place of the copy not for the successor", f.Sequence, f.Subject, f.Item, f.GapBefore, len(d.msg.Data), told, subject)
		}
	}
	t.Run("a_copy_for_the_successor", func(t *testing.T) {
		lr := base.on(t)
		lc, _, _, first, told := link(lr, "for", "")
		answer, frames := lc.c.inherit("", nil)
		requireInherited(t, answer, frames, first, told)
		if carried := gapFrames(framesOfDeliveries(frames)); !slices.Equal(carried, []uint64{told}) {
			t.Errorf("the inherited read told a retention gap on the frames %v, want it on %d, the copy for the successor it comes before", carried, told)
		}
	})
	t.Run("a_copy_not_for_the_successor", func(t *testing.T) {
		lr := base.on(t)
		lc, predecessor, mailbox, first, told := link(lr, "not_for", other)
		answer, frames := lc.c.inherit("", nil)
		result := requireInherited(t, answer, frames, first, told)
		requireItem(t, frames[1], predecessor, mailbox, told)
		if covered := coveredThrough(result, predecessor); covered != told {
			t.Errorf("the inherited read answered %s's last sequence %d, want %d, the gap item's", predecessor, covered, told)
		}
		if sent := lr.r.predecessorProgress(lc.sid, lc.n, predecessor).SentThrough; sent != told {
			t.Errorf("the inherited read raised sent_through of %s to %d, want %d, the gap item's", predecessor, sent, told)
		}
		requirePredecessorMail(t, lc.c.tailProgress(native.ProgressReport{{Session: predecessor, LastSeq: first}}), true)
		answer, frames = lc.c.inherit("", nil)
		requireInherited(t, answer, frames, told)
		requireItem(t, frames[0], predecessor, mailbox, told)
		requirePredecessorMail(t, lc.c.tailProgress(native.ProgressReport{{Session: predecessor, LastSeq: told}}), false)
		later := lr.linkCopy(predecessor, mailbox, lr.r.named(told))
		answer, frames = lc.c.inherit("", nil)
		requireInherited(t, answer, frames, later)
		if carried := gapFrames(framesOfDeliveries(frames)); len(carried) != 0 {
			t.Errorf("the read after progress through the gap item told a retention gap on the frames %v, want none", carried)
		}
	})
	t.Run("a_copy_not_for_the_successor_then_one_for_it", func(t *testing.T) {
		lr := base.on(t)
		lc, predecessor, mailbox, first, told := link(lr, "then_for", other)
		later := lr.linkCopy(predecessor, mailbox, lr.r.named(told))
		answer, frames := lc.c.inherit("", nil)
		requireInherited(t, answer, frames, first, told, later)
		requireItem(t, frames[1], predecessor, mailbox, told)
		if carried := gapFrames(framesOfDeliveries(frames)); len(carried) != 0 {
			t.Errorf("the inherited read told a retention gap on the frames %v beside the gap item at %d, want none: the copy %d after it goes with no gap", carried, told, later)
		}
	})
	// js is J plus S, the most after a copy's stored time that fan-out's clock may name it.
	js := contracts.PublishAckWindow + contracts.ClockSkewBound
	firstRun := func(lr *linkRig, lc *linkContext, p string, end time.Time) (low string, c1, c2 uint64) {
		low, high := newContext(), newContext()
		within := end.Add(time.Minute).UnixMilli()
		e := lr.linkCopy(p, low, nil)
		c1Missing := lr.linkCopy(p, low, nil)
		gMissing := lr.linkCopy(p, high, nil)
		c1 = naming(lr, p, low, other, c1Missing, within)
		naming(lr, p, high, other, gMissing, within)
		c2Missing := lr.linkCopy(p, low, nil)
		floor := lr.linkCopy(p, high, nil)
		c2 = naming(lr, p, low, other, c2Missing, within)
		fMissing := lr.linkCopy(p, low, nil)
		naming(lr, p, low, other, fMissing, end.Add(js).UnixMilli())
		lr.remove(c1Missing, gMissing, c2Missing, fMissing)
		lr.r.writer.Position(p, high, native.NativePosition{MailboxStreamID: lr.r.writer.MailboxIdentity(), MailboxSeq: floor})
		// N's progress through P and the floor of C's and F's context are E, below every missing
		// copy: only G's context's floor and F's named time keep their gaps from N.
		lr.r.writer.Position(p, low, native.NativePosition{MailboxStreamID: lr.r.writer.MailboxIdentity(), MailboxSeq: e})
		lr.r.putPredecessorProgress(lc.sid, lc.n, p, listenerwire.CatchupPredecessorProgress{MailboxStreamID: lr.r.writer.MailboxIdentity(), Progress: e, SentThrough: e})
		return low, c1, c2
	}
	// Run 1: the link ended 10 minutes ago, so no copy is for N. The missing copies of C1 and C2,
	// in a context whose floor is 0, are N's: each is above that floor, though at or below the floor
	// of G's context, H, and is named a minute after the end, within J and S. C1 is judged before G
	// and C2 after it, so judging every context by the lowest or the highest floor read so far tells
	// G's gap or loses C2's. E names no predecessor; G's missing copy is at or below its own
	// context's floor; F's missing copy is named at exactly the end plus J and S. C1 and C2 alone
	// get items, in each of two reads, and envoy_catchup_read_misses_total{reader="mailbox",
	// outcome="told"} counts their two gaps once for each read that sends them; no outcome counts the
	// tail check, or the gaps of G and F, which are not N's.
	t.Run("gaps_that_are_not_the_successors", func(t *testing.T) {
		lr := base.on(t)
		end := time.Now().Add(-10 * time.Minute).Truncate(time.Millisecond)
		lc, p := register(lr, "not_ours", catchup.PredecessorGone, end)
		low, c1, c2 := firstRun(lr, lc, p, end)
		before := mailboxMisses(t, lr.a.service)
		requirePredecessorMail(t, lc.c.tailProgress(native.ProgressReport{}), true)
		for range 2 {
			answer, frames := lc.c.inherit("", nil)
			requireInherited(t, answer, frames, c1, c2)
			requireItem(t, frames[0], p, low, c1)
			requireItem(t, frames[1], p, low, c2)
		}
		requireMisses(t, "the tail check and two inherited reads of gaps that are not the successor's", lr.a.service, before, linkMisses{told: 4})
	})
	// Run 7: P, gone, holds only B, a copy for N since removed, in its context A, a term marker M
	// that names B, in the two-marker form a term marker M2 that names M, a copy X in another
	// context, and the next copy C3 of A, which names the last marker. The gap before M is judged by
	// B, with the floor of A and the time M names, and is carried through M2 to C3, never to X,
	// whose mailbox is not A's. Where C3 is for N, M, X and C3 are stored before the link's end: X
	// is sent with no gap and the gap rides on C3's frame. In the item forms M, X and C3 are stored
	// past the end plus J and S, and only the time M names puts B before the end, or within J and S
	// after it, 1 millisecond short: X gets no item, and the item goes in C3's place, never in a
	// marker's. While the last marker is A's last record the tail check answers yes only for X, a
	// read sends X alone, with no gap, and told does not change; once C3 is stored the tail check
	// answers yes, and told counts the gap once for each read that sends it. Where B is at N's
	// progress or at A's floor, or M names it at exactly the end plus J and S, whole milliseconds
	// within which B was stored, with M and C3, not for N, above, no read tells a gap and the tail
	// check answers no.
	// markers stores B and count term markers after it in A, the first naming B as named gives and
	// each later one the marker before it, then removes B; it answers B and the last marker.
	markers := func(lr *linkRig, p, mailbox string, count int, named func(removed uint64) native.MailboxPredecessor) (removed, last uint64) {
		removed = lr.linkCopy(p, mailbox, nil)
		last = lr.r.writer.TermMarker(p, mailbox, named(removed))
		for range count - 1 {
			last = lr.r.writer.TermMarker(p, mailbox, *lr.r.named(last))
		}
		lr.remove(removed)
		return removed, last
	}
	// named gives how M names B. A run registers its link to end an hour on; named may end the link
	// anew, from B's stored time where it needs to.
	type named func(lr *linkRig, lc *linkContext, p string) func(removed uint64) native.MailboxPredecessor
	atStoredTime := named(func(lr *linkRig, _ *linkContext, _ string) func(uint64) native.MailboxPredecessor {
		return func(removed uint64) native.MailboxPredecessor { return *lr.r.named(removed) }
	})
	// beforeAPastEnd ends the link 10 minutes ago, before M and C3, and names B a minute before it,
	// as run 3 names B′: the server stamps B now, so that time stands for B's stored time before the
	// end, which M names.
	beforeAPastEnd := named(func(lr *linkRig, lc *linkContext, p string) func(uint64) native.MailboxPredecessor {
		end := time.Now().Add(-10 * time.Minute)
		chains.Set(lc.sid, chainRows(lc.sid, catchup.PredecessorGone, end, p)...)
		return func(removed uint64) native.MailboxPredecessor {
			return native.MailboxPredecessor{Seq: removed, UnixMs: end.Add(-time.Minute).UnixMilli()}
		}
	})
	// atTheEndPlusJS names B with its stored time in whole milliseconds, as fan-out does, and ends
	// the link so that time is the end plus J and S less less; B is stored within that millisecond.
	// It returns once the end plus J and S has passed, so M and C3 are stored after it.
	atTheEndPlusJS := func(less time.Duration) named {
		return func(lr *linkRig, lc *linkContext, p string) func(uint64) native.MailboxPredecessor {
			return func(removed uint64) native.MailboxPredecessor {
				stored := *lr.r.named(removed)
				end := time.UnixMilli(stored.UnixMs).Add(less - js)
				chains.Set(lc.sid, chainRows(lc.sid, catchup.PredecessorGone, end, p)...)
				testwait.Span(lr.t, time.Until(end.Add(js+time.Millisecond)), "the next marker must receive a server-stored time past the missing copy's millisecond; no local clock steps the server's timestamp")
				return stored
			}
		}
	}
	// carried stores X, then runs the reads of run 7 before and after C3, a copy of P's own, which
	// names the last marker, is stored: X and C3 for N where item is false, and neither for N, with an
	// item in C3's place, where it is true.
	carried := func(t *testing.T, lr *linkRig, lc *linkContext, p, mailbox string, last uint64, item bool) {
		t.Helper()
		x := lr.linkCopy(p, newContext(), nil)
		sent := func(seqs ...uint64) []uint64 {
			if item {
				return seqs
			}
			return append([]uint64{x}, seqs...)
		}
		before := mailboxMisses(t, lr.a.service)
		requirePredecessorMail(t, lc.c.tailProgress(native.ProgressReport{}), !item)
		answer, frames := lc.c.inherit("", nil)
		requireInherited(t, answer, frames, sent()...)
		if gaps := gapFrames(framesOfDeliveries(frames)); len(gaps) != 0 {
			t.Errorf("the inherited read before C3 told a retention gap on the frames %v, want none: X, at %d, is in another mailbox than the marker's", gaps, x)
		}
		requireMisses(t, "the tail check and the inherited read while the marker is its mailbox's last record", lr.a.service, before, linkMisses{})
		told := naming(lr, p, mailbox, "", last, lr.r.named(last).UnixMs)
		requirePredecessorMail(t, lc.c.tailProgress(native.ProgressReport{}), true)
		before = mailboxMisses(t, lr.a.service)
		for range 2 {
			answer, frames := lc.c.inherit("", nil)
			requireInherited(t, answer, frames, sent(told)...)
			if item {
				requireItem(t, frames[0], p, mailbox, told)
			} else if gaps := gapFrames(framesOfDeliveries(frames)); !slices.Equal(gaps, []uint64{told}) {
				t.Errorf("the inherited read told a retention gap on the frames %v, want it on %d, the copy after the markers, and not on X at %d", gaps, told, x)
			}
		}
		requireMisses(t, "two inherited reads of a gap before the markers", lr.a.service, before, linkMisses{told: 2})
	}
	for _, c := range []struct {
		name, run string
		count     int
		named     named
		item      bool
	}{
		{"a_marker_then_a_copy_for_the_successor", "marker_for", 1, atStoredTime, false},
		{"a_marker_run_then_a_copy_for_the_successor", "marker_run_for", 2, atStoredTime, false},
		{"a_marker_then_a_copy_past_the_end", "marker_past_end", 1, beforeAPastEnd, true},
		{"a_marker_run_then_a_copy_past_the_end", "marker_run_past_end", 2, beforeAPastEnd, true},
		{"a_marker_naming_its_missing_copy_1_ms_before_the_end_plus_j_and_s", "marker_time_within", 1, atTheEndPlusJS(time.Millisecond), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			lr := base.on(t)
			lc, p := register(lr, c.run, catchup.PredecessorGone, time.Now().Add(time.Hour))
			mailbox := newContext()
			_, last := markers(lr, p, mailbox, c.count, c.named(lr, lc, p))
			carried(t, lr, lc, p, mailbox, last, c.item)
		})
	}
	// Two of P's mailboxes wait at once, in the item form: B and M, which names B, in context A, and
	// B4 and M4, which names B4, in another, stored B, B4, M, M4. C3, which names M, and C4, which
	// names M4, are stored in either order. No read reports progress: N's progress through P is one
	// key for all of P's contexts, and a report naming the earlier carrier would put B4 at or below
	// it. Once the earlier carrier is stored the tail check answers yes, a read sends its item
	// alone, and told counts it once; once the later one is stored a read sends both items, and
	// told counts both.
	for _, c := range []struct {
		name, run string
		c3First   bool
	}{
		{"two_mailboxes_waiting_at_once_c3_first", "marker_two_c3", true},
		{"two_mailboxes_waiting_at_once_c4_first", "marker_two_c4", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			lr := base.on(t)
			lc, p := register(lr, c.run, catchup.PredecessorGone, time.Now().Add(time.Hour))
			a, a4 := newContext(), newContext()
			names := beforeAPastEnd(lr, lc, p)
			b := lr.linkCopy(p, a, nil)
			b4 := lr.linkCopy(p, a4, nil)
			m := lr.r.writer.TermMarker(p, a, names(b))
			m4 := lr.r.writer.TermMarker(p, a4, names(b4))
			lr.remove(b, b4)
			before := mailboxMisses(t, lr.a.service)
			requirePredecessorMail(t, lc.c.tailProgress(native.ProgressReport{}), false)
			answer, frames := lc.c.inherit("", nil)
			requireInherited(t, answer, frames)
			requireMisses(t, "the tail check and the inherited read while each marker is its mailbox's last record", lr.a.service, before, linkMisses{})
			type carrier struct {
				mailbox string
				marker  uint64
			}
			order := []carrier{{a, m}, {a4, m4}}
			if !c.c3First {
				order[0], order[1] = order[1], order[0]
			}
			earlier := naming(lr, p, order[0].mailbox, "", order[0].marker, lr.r.named(order[0].marker).UnixMs)
			requirePredecessorMail(t, lc.c.tailProgress(native.ProgressReport{}), true)
			before = mailboxMisses(t, lr.a.service)
			answer, frames = lc.c.inherit("", nil)
			requireInherited(t, answer, frames, earlier)
			requireItem(t, frames[0], p, order[0].mailbox, earlier)
			requireMisses(t, "the inherited read of the earlier carrier's gap", lr.a.service, before, linkMisses{told: 1})
			later := naming(lr, p, order[1].mailbox, "", order[1].marker, lr.r.named(order[1].marker).UnixMs)
			before = mailboxMisses(t, lr.a.service)
			answer, frames = lc.c.inherit("", nil)
			requireInherited(t, answer, frames, earlier, later)
			requireItem(t, frames[0], p, order[0].mailbox, earlier)
			requireItem(t, frames[1], p, order[1].mailbox, later)
			requireMisses(t, "the inherited read of both carriers' gaps", lr.a.service, before, linkMisses{told: 2})
		})
	}
	// Staged: X, a copy for N in another context, is stored after B and M, before the end, and a
	// read sends X alone while M waits. The next request's report names X, so N's progress passes
	// B, and only then is C3 stored, not for N by its origin, another session's subject, since X
	// before the end and C3 past the end plus J and S would be stored 310 seconds apart. The waiting
	// gap is judged against N's stored progress when C3 is read, not when M was first seen: no read
	// sends an item, the tail check answers no, and no read-miss outcome changes.
	t.Run("a_report_past_the_missing_copy_before_the_carrier_is_stored", func(t *testing.T) {
		lr := base.on(t)
		lc, p := register(lr, "marker_reported", catchup.PredecessorGone, time.Now().Add(time.Hour))
		mailbox := newContext()
		before := mailboxMisses(t, lr.a.service)
		_, m := markers(lr, p, mailbox, 1, atStoredTime(lr, lc, p))
		x := lr.linkCopy(p, newContext(), nil)
		answer, frames := lc.c.inherit("", nil)
		requireInherited(t, answer, frames, x)
		answer, frames = lc.c.inherit("", native.ProgressReport{{Session: p, LastSeq: x}})
		requireInherited(t, answer, frames)
		naming(lr, p, mailbox, other, m, lr.r.named(m).UnixMs)
		requirePredecessorMail(t, lc.c.tailProgress(native.ProgressReport{}), false)
		answer, frames = lc.c.inherit("", nil)
		requireInherited(t, answer, frames)
		requireMisses(t, "the reads of a gap whose missing copy a report passed before its carrier was stored", lr.a.service, before, linkMisses{})
	})
	for _, c := range []struct {
		name, run string
		named     named
		below     func(lr *linkRig, lc *linkContext, p, mailbox string, removed uint64)
	}{
		{"a_marker_whose_missing_copy_is_at_the_successors_progress", "marker_progress", atStoredTime,
			func(lr *linkRig, lc *linkContext, p, _ string, removed uint64) {
				lr.r.putPredecessorProgress(lc.sid, lc.n, p, listenerwire.CatchupPredecessorProgress{MailboxStreamID: lr.r.writer.MailboxIdentity(), Progress: removed, SentThrough: removed})
			}},
		{"a_marker_whose_missing_copy_is_at_its_floor", "marker_floor", atStoredTime,
			func(lr *linkRig, _ *linkContext, p, mailbox string, removed uint64) {
				lr.r.writer.Position(p, mailbox, native.NativePosition{MailboxStreamID: lr.r.writer.MailboxIdentity(), MailboxSeq: removed})
			}},
		{"a_marker_naming_its_missing_copy_at_the_end_plus_j_and_s", "marker_time", atTheEndPlusJS(0),
			func(*linkRig, *linkContext, string, string, uint64) {}},
	} {
		t.Run(c.name, func(t *testing.T) {
			lr := base.on(t)
			lc, p := register(lr, c.run, catchup.PredecessorGone, time.Now().Add(time.Hour))
			mailbox := newContext()
			removed, last := markers(lr, p, mailbox, 1, c.named(lr, lc, p))
			naming(lr, p, mailbox, other, last, lr.r.named(last).UnixMs)
			c.below(lr, lc, p, mailbox, removed)
			before := mailboxMisses(t, lr.a.service)
			requirePredecessorMail(t, lc.c.tailProgress(native.ProgressReport{}), false)
			answer, frames := lc.c.inherit("", nil)
			requireInherited(t, answer, frames)
			requireMisses(t, "the tail check and the inherited read of a gap that is not the successor's", lr.a.service, before, linkMisses{})
		})
	}
	// Run 3: the link ended 10 minutes ago. F′, a copy of P's stored past the end, names its removed
	// predecessor B′ at a time before the end, as fan-out names a copy stored before it; at time 0;
	// or 1 millisecond before the end plus J and S, as it may name a copy stored just before the
	// end and acknowledged after it. The item goes in F′'s place.
	for _, c := range []struct {
		name, run string
		named     func(end time.Time) int64
	}{
		{"a_copy_past_the_end_naming_a_copy_before_it", "past_end", func(end time.Time) int64 { return end.Add(-time.Minute).UnixMilli() }},
		{"a_copy_past_the_end_naming_a_copy_at_time_0", "past_end_zero", func(time.Time) int64 { return 0 }},
		{"a_copy_past_the_end_naming_a_copy_acknowledged_just_after_it", "past_end_acked", func(end time.Time) int64 { return end.Add(js - time.Millisecond).UnixMilli() }},
	} {
		t.Run(c.name, func(t *testing.T) {
			lr := base.on(t)
			end := time.Now().Add(-10 * time.Minute).Truncate(time.Millisecond)
			lc, p := register(lr, c.run, catchup.PredecessorGone, end)
			mailbox := newContext()
			removed := lr.linkCopy(p, mailbox, nil)
			told := naming(lr, p, mailbox, "", removed, c.named(end))
			lr.remove(removed)
			answer, frames := lc.c.inherit("", nil)
			requireInherited(t, answer, frames, told)
			requireItem(t, frames[0], p, mailbox, told)
		})
	}
	// Run 4: a live P's gap is not N's.
	t.Run("a_live_predecessor", func(t *testing.T) {
		lr := base.on(t)
		lc, p := register(lr, "live", catchup.PredecessorLive, time.Now().Add(time.Hour))
		firstRun(lr, lc, p, time.Now().Add(-10*time.Minute).Truncate(time.Millisecond))
		requirePredecessorMail(t, lc.c.tailProgress(native.ProgressReport{}), false)
		answer, frames := lc.c.inherit("", nil)
		requireInherited(t, answer, frames)
	})
	// Run 5: N's progress through P is at C's missing copy, below C: the gap is not N's.
	t.Run("a_missing_copy_at_the_successors_progress", func(t *testing.T) {
		lr := base.on(t)
		lc, p := register(lr, "below_progress", catchup.PredecessorGone, time.Now().Add(time.Hour))
		mailbox := newContext()
		removed := lr.linkCopy(p, mailbox, nil)
		naming(lr, p, mailbox, other, removed, lr.r.named(removed).UnixMs)
		lr.remove(removed)
		lr.r.putPredecessorProgress(lc.sid, lc.n, p, listenerwire.CatchupPredecessorProgress{MailboxStreamID: lr.r.writer.MailboxIdentity(), Progress: removed, SentThrough: removed})
		requirePredecessorMail(t, lc.c.tailProgress(native.ProgressReport{}), false)
		answer, frames := lc.c.inherit("", nil)
		requireInherited(t, answer, frames)
	})
	// The gap on a copy C for N follows the same rule: where C's missing copy is at the floor of
	// C's context, which C is above, C goes with no gap on its frame.
	t.Run("a_copy_for_the_successor_whose_missing_copy_is_at_its_floor", func(t *testing.T) {
		lr := base.on(t)
		lc, p := register(lr, "at_floor", catchup.PredecessorGone, time.Now().Add(time.Hour))
		mailbox := newContext()
		removed := lr.linkCopy(p, mailbox, nil)
		told := naming(lr, p, mailbox, "", removed, lr.r.named(removed).UnixMs)
		lr.remove(removed)
		lr.r.writer.Position(p, mailbox, native.NativePosition{MailboxStreamID: lr.r.writer.MailboxIdentity(), MailboxSeq: removed})
		answer, frames := lc.c.inherit("", nil)
		requireInherited(t, answer, frames, told)
		if carried := gapFrames(framesOfDeliveries(frames)); len(carried) != 0 {
			t.Errorf("the inherited read told a retention gap on the frames %v, want none: the missing copy %d is at the floor of its context", carried, removed)
		}
	})
	// A copy D for N, of another context of P, lies between C's missing copy and C, and the read
	// sends it first: the missing copy is judged against N's stored progress, below it, never
	// against D, the last copy the read sent. Where C is not for N the item goes in its place; where
	// it is for N the gap rides on its frame.
	for _, c := range []struct {
		name, run, origin string
	}{
		{"a_copy_not_for_the_successor_after_another_contexts_copy_for_it", "between", other},
		{"a_copy_for_the_successor_after_another_contexts_copy_for_it", "between_for", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			lr := base.on(t)
			lc, p := register(lr, c.run, catchup.PredecessorGone, time.Now().Add(time.Hour))
			mailbox, another := newContext(), newContext()
			removed := lr.linkCopy(p, mailbox, nil)
			between := lr.linkCopy(p, another, nil)
			told := naming(lr, p, mailbox, c.origin, removed, lr.r.named(removed).UnixMs)
			lr.remove(removed)
			answer, frames := lc.c.inherit("", nil)
			requireInherited(t, answer, frames, between, told)
			if c.origin != "" {
				requireItem(t, frames[1], p, mailbox, told)
			} else if carried := gapFrames(framesOfDeliveries(frames)); !slices.Equal(carried, []uint64{told}) {
				t.Errorf("the inherited read told a retention gap on the frames %v, want it on %d alone", carried, told)
			}
		})
	}
}

// After a marker, each context of a predecessor P is judged by its own floor. In context A, whose
// floor is a copy E, B is above it; in context A4, whose floor is B4, B4 is at it. B and B4, copies
// for N, are removed; term markers M and M4 name them with their stored times, and C3 and C4,
// copies for N, name M and M4. The read tells the gap on C3's frame alone and sends C4 with none,
// and told counts it once. The runs store M and M4, then C3 and C4, in either order: a build that
// judges a marker's gap by the lowest floor read so far tells B4's gap, and one that takes the
// highest loses B's.
func TestAfterAMarkerEachContextOfAPredecessorIsJudgedByItsOwnFloor(t *testing.T) {
	chains := catchuptest.NewChains()
	ahead := func(_ context.Context, _ string, status bus.StreamStatus) (bus.StreamStatus, error) {
		status.ServerTime = time.Now().Add(80 * time.Hour)
		return status, nil
	}
	base := newLinkRig(t, replicaConfig{chain: chains, hooks: catchup.Hooks{EvidenceStatus: ahead}}, "ses_marker_floors_low_first_successor", "ses_marker_floors_high_first_successor")
	for _, c := range []struct {
		name, run string
		lowFirst  bool
	}{
		{"the_low_floors_marker_first", "low_first", true},
		{"the_high_floors_marker_first", "high_first", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			lr := base.on(t)
			successor, p := "ses_marker_floors_"+c.run+"_successor", "ses_marker_floors_"+c.run+"_predecessor"
			chains.Set(successor, chainRows(successor, catchup.PredecessorGone, time.Now().Add(time.Hour), p)...)
			lc := lr.scopedContext(successor)
			a, a4 := newContext(), newContext()
			e := lr.linkCopy(p, a, nil)
			b := lr.linkCopy(p, a, nil)
			b4 := lr.linkCopy(p, a4, nil)
			type mailbox struct {
				ctx     string
				removed uint64
			}
			order := []mailbox{{a, b}, {a4, b4}}
			if !c.lowFirst {
				order[0], order[1] = order[1], order[0]
			}
			markers := map[string]uint64{}
			for _, m := range order {
				markers[m.ctx] = lr.r.writer.TermMarker(p, m.ctx, *lr.r.named(m.removed))
			}
			lr.remove(b, b4)
			lr.r.writer.Position(p, a, native.NativePosition{MailboxStreamID: lr.r.writer.MailboxIdentity(), MailboxSeq: e})
			lr.r.writer.Position(p, a4, native.NativePosition{MailboxStreamID: lr.r.writer.MailboxIdentity(), MailboxSeq: b4})
			copies := map[string]uint64{}
			var sent []uint64
			for _, m := range order {
				copies[m.ctx] = lr.linkCopy(p, m.ctx, lr.r.named(markers[m.ctx]))
				sent = append(sent, copies[m.ctx])
			}
			before := mailboxMisses(t, lr.a.service)
			answer, frames := lc.c.inherit("", nil)
			requireInherited(t, answer, frames, sent...)
			if gaps := gapFrames(framesOfDeliveries(frames)); !slices.Equal(gaps, []uint64{copies[a]}) {
				t.Errorf("the inherited read told a retention gap on the frames %v, want it on C3 at %d alone: B at %d is above A's floor %d, and B4 at A4's floor %d", gaps, copies[a], b, e, b4)
			}
			requireMisses(t, "the inherited read of B's gap", lr.a.service, before, linkMisses{told: 1})
		})
	}
}

// framesOfDeliveries is the frame of each delivery.
func framesOfDeliveries(deliveries []delivery) []native.Frame {
	frames := make([]native.Frame, 0, len(deliveries))
	for _, d := range deliveries {
		frames = append(frames, d.frame)
	}
	return frames
}

// coveredThrough is the last sequence an inherited answer names for predecessor, 0 for none.
func coveredThrough(answer native.InheritedReadAnswer, predecessor string) uint64 {
	for _, covered := range answer.Covered {
		if covered.Session == predecessor {
			return covered.LastSeq
		}
	}
	return 0
}
