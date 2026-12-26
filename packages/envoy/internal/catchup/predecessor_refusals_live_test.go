//go:build natslive

package catchup_test

import (
	"bytes"
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The service sends N a copy of public closingP, closingP turns private, and N refuses the copy: the
// refusal is recorded, since the service sent N the copy.
func TestARefusalOfACopySentBeforeItsProjectTurnedPrivateIsRecorded(t *testing.T) {
	c := newUnsentCase(t, "ses_ranges_turned", catchup.Hooks{})
	c.visibility(native.ProjectVisibilityPublic)
	sent := c.copyOf(closingP)
	c.read(0, sent)
	c.visibility(native.ProjectVisibilityPrivate)
	c.requireRefused(sent, "")
}

// Once N's progress passes P's copies, a refusal of one answers the dead letter stored before it, and
// copy_not_found where there is none: for a copy N handled, and for one the service passed over
// while closingP was private, whose range the progress dropped.
func TestARefusalAtOrBelowTheProgressAnswersOnlyAStoredDeadLetter(t *testing.T) {
	c := newUnsentCase(t, "ses_ranges_passed", catchup.Hooks{})
	skipped := c.copyOf(closingP)
	refused, handled := c.copyOf(closingListed), c.copyOf(closingListed)
	c.read(0, refused, handled)
	first := c.n.refuseCopy(refused)
	if first.Result == nil {
		t.Fatalf("the refusal of the sent copy %d was answered %+v, want it recorded", refused, first.Refusal)
	}
	c.n.tailProgress(native.ProgressReport{{Session: c.pred, LastSeq: handled}})
	c.requireProgress(handled, handled)
	c.visibility(native.ProjectVisibilityPublic)
	if again := c.n.refuseCopy(refused); again.Result == nil || again.Result.RecordSeq != first.Result.RecordSeq {
		t.Fatalf("the refusal of %d sent again past the progress was answered %+v, refusal %+v, want the record at %d", refused, again.Result, again.Refusal, first.Result.RecordSeq)
	}
	c.requireRefused(handled, listenerwire.CatchupRefusalCopyNotFound)
	c.requireRefused(skipped, listenerwire.CatchupRefusalCopyNotFound)
	if letters := c.r.messagesOn(must(native.DeadLetterSubject(rigSession, c.n.ctx))); len(letters) != 1 {
		t.Fatalf("N's dead-letter subject holds %d records, want the one of %d", len(letters), refused)
	}
}

// The service sends N a copy, P's session comes back, live again in N's chain, and N refuses the
// copy: the refusal is recorded, since the service sent N the copy.
func TestARefusalOfASentCopyIsRecordedWhileItsPredecessorIsLiveAgain(t *testing.T) {
	c := newUnsentCase(t, "ses_ranges_back", catchup.Hooks{})
	sent := c.copyOf(closingListed)
	c.read(0, sent)
	c.chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorLive, time.Now().Add(time.Hour), c.pred)...)
	c.requireRefused(sent, "")
}

// progressSubject is the subject of N's progress key through P.
func (c *unsentCase) progressSubject() string {
	c.t.Helper()
	return must(native.PredecessorProgressKeySubject(rigSession, c.n.ctx, c.pred))
}

// olderProgress keeps N's progress as the key holds it now, and returns the call that has the
// replica's next read of it answer that record, as a server that lost its quorum answers one, and
// the check that a read took it.
func (c *unsentCase) olderProgress() (answer func(), taken func()) {
	c.t.Helper()
	subject, stream := c.progressSubject(), "KV_"+native.PositionsBucket
	old, err := (&bus.Client{Conn: c.r.operator}).LastBySubject(testnats.Context(c.t), stream, subject)
	if err != nil {
		c.t.Fatalf("read N's progress: %v", err)
	}
	var armed atomic.Bool
	c.t.Cleanup(must(catchup.PinnedForTest(c.a.service)).AnswerStreamReadsForTest(func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == stream && read.Subject == subject && armed.CompareAndSwap(true, false) {
			return old, nil
		}
		return leader()
	}))
	return func() { armed.Store(true) }, func() {
		c.t.Helper()
		if armed.Load() {
			c.t.Fatal("no read of the replica took N's older progress")
		}
	}
}

// N refuses a copy the service sent it, and the replica reads N's progress from before the read that
// sent it: the copy is in a range, or above sent_through with its project private now, or the key holds
// no value yet. That older record gives no copy_not_found: the replica's write over it is refused by
// the newer one, by which the refusal is recorded.
func TestAnOlderProgressRefusesNoSentCopyForGood(t *testing.T) {
	t.Run("in a range", func(t *testing.T) {
		c := newUnsentCase(t, "ses_ranges_older", catchup.Hooks{})
		resent, last := c.copyOf(closingP), c.copyOf(closingListed)
		c.read(0, last)
		c.requireProgress(0, last, one(resent))
		answer, taken := c.olderProgress()
		c.visibility(native.ProjectVisibilityPublic)
		c.read(0, resent, last)
		answer()
		c.requireRefused(resent, "")
		taken()
	})
	t.Run("above sent_through", func(t *testing.T) {
		c := newUnsentCase(t, "ses_ranges_older_bound", catchup.Hooks{})
		first := c.copyOf(closingListed)
		c.read(0, first)
		answer, taken := c.olderProgress()
		c.visibility(native.ProjectVisibilityPublic)
		sent := c.copyOf(closingP)
		c.read(0, first, sent)
		c.visibility(native.ProjectVisibilityPrivate)
		answer()
		c.requireRefused(sent, "")
		taken()
	})
	t.Run("no value", func(t *testing.T) {
		var subject string
		var unlisted, unanswered atomic.Bool
		c := newUnsentCase(t, "ses_ranges_older_none", catchup.Hooks{EvidenceStatus: func(_ context.Context, asked string, status bus.StreamStatus) (bus.StreamStatus, error) {
			if unlisted.Load() && asked == subject {
				unlisted.Store(false)
				delete(status.Subjects, subject)
			}
			return status, nil
		}})
		sent := c.copyOf(closingListed)
		c.read(0, sent)
		subject = c.progressSubject()
		c.t.Cleanup(must(catchup.PinnedForTest(c.a.service)).AnswerStreamReadsForTest(func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
			if read.Subject == subject && unanswered.CompareAndSwap(true, false) {
				unlisted.Store(true)
				return bus.SubjectMessage{}, bus.ErrNoMessage
			}
			return leader()
		}))
		unanswered.Store(true)
		c.requireRefused(sent, "")
		if unanswered.Load() || unlisted.Load() {
			t.Fatal("no read of the replica took N's progress as absent")
		}
	})
}

// N refuses a copy of private closingP that no read sent it. The refusal is copy_not_found once N's
// progress is written again: the empty progress where the key holds none, and its own bytes where it
// holds one. Where the write's acknowledgement is lost, though the stream stored it, the refusal is
// unavailable.
func TestAFinalRefusalOfAnUnsentCopyNeedsItsWriteAcknowledged(t *testing.T) {
	c := newUnsentCase(t, "ses_ranges_stands", catchup.Hooks{})
	unsent := c.copyOf(closingP)
	c.requireRefused(unsent, listenerwire.CatchupRefusalCopyNotFound)
	c.requireProgress(0, 0)
	last := c.copyOf(closingListed)
	c.read(0, last)
	c.requireProgress(0, last, one(unsent))
	positions, err := c.r.js.Stream(testnats.Context(t), "KV_"+native.PositionsBucket)
	if err != nil {
		t.Fatalf("read the positions' stream: %v", err)
	}
	lost := c.a.pinned.WithholdPublishAck("KV_"+native.PositionsBucket, positions.CachedInfo().State.LastSeq+1)
	defer lost.Drop()
	c.requireRefused(unsent, listenerwire.CatchupRefusalUnavailable)
	testwait.Receive(t, "the acknowledgement of the refusal's write", lost.Held())
	lost.Drop()
	c.requireRefused(unsent, listenerwire.CatchupRefusalCopyNotFound)
	c.requireProgress(0, last, one(unsent))
	c.requireLetters(0)
}

func (c *unsentCase) requireLetters(want int) {
	c.t.Helper()
	if letters := c.r.messagesOn(must(native.DeadLetterSubject(rigSession, c.n.ctx))); len(letters) != want {
		c.t.Fatalf("N's dead-letter subject holds %d records, want %d", len(letters), want)
	}
}

// A copy that N could inherit now, and that no read sent it, is refused copy_not_found, and nothing is
// recorded.
func TestARefusalOfAnEligibleCopyNoReadSentIsCopyNotFound(t *testing.T) {
	c := newUnsentCase(t, "ses_ranges_never_sent", catchup.Hooks{})
	c.requireRefused(c.copyOf(closingListed), listenerwire.CatchupRefusalCopyNotFound)
	c.requireLetters(0)
}

// envoy_session_positions is restored to before the read that sent N a copy, while N holds it: N's
// refusal of the copy ends, copy_not_found, the next read sends the copy again, and N's refusal of it
// is then recorded.
func TestARefusalAfterARestoreOfThePositionsEndsAndTheNextReadSendsTheCopy(t *testing.T) {
	c := newUnsentCase(t, "ses_ranges_restored", catchup.Hooks{})
	first := c.copyOf(closingListed)
	c.read(0, first)
	before := c.r.predecessorProgress(rigSession, c.n.ctx, c.pred)
	held := c.copyOf(closingListed)
	c.read(0, first, held)
	c.r.putPredecessorProgress(rigSession, c.n.ctx, c.pred, before)
	c.requireRefused(held, listenerwire.CatchupRefusalCopyNotFound)
	c.read(first, held)
	c.requireRefused(held, "")
}

// ENVOY_MAILBOXES is restored, a read under its new identity sends N a copy, and then
// envoy_session_positions is restored to N's progress under the earlier identity: N's refusal of the
// copy ends, copy_not_found, over the empty progress under the new identity, the next read sends the
// copy again, and N's refusal of it is then recorded.
func TestARefusalOverAProgressOfAnEarlierMailboxIdentityEnds(t *testing.T) {
	c := newUnsentCase(t, "ses_ranges_earlier", catchup.Hooks{})
	first := c.copyOf(closingListed)
	c.read(0, first)
	before := c.r.predecessorProgress(rigSession, c.n.ctx, c.pred)
	c.r.writer.RestoreMailboxes(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-restore", PreviousStreamID: before.MailboxStreamID, StreamID: "mailboxes-restored-for-ranges", RestoredThrough: first})
	held := c.copyOf(closingListed)
	c.read(0, first, held)
	c.requireProgress(0, held)
	c.r.putPredecessorProgress(rigSession, c.n.ctx, c.pred, before)
	c.requireRefused(held, listenerwire.CatchupRefusalCopyNotFound)
	c.requireProgress(0, 0)
	c.read(0, first, held)
	c.requireRefused(held, "")
}

// N's progress is under an identity that ENVOY_MAILBOXES' recovery records do not hold, as where the
// server that answered the stream's identity is the one behind: N's refusal is unavailable, and the
// progress stays as it is.
func TestARefusalOverAProgressOfAnUnknownMailboxIdentityWritesNothing(t *testing.T) {
	c := newUnsentCase(t, "ses_ranges_unknown", catchup.Hooks{})
	unsent := c.copyOf(closingListed)
	other := listenerwire.CatchupPredecessorProgress{MailboxStreamID: "mailboxes-not-yet-known", SentThrough: unsent, Unsent: []listenerwire.CatchupUnsentRange{}}
	c.r.putPredecessorProgress(rigSession, c.n.ctx, c.pred, other)
	before := progressKey(t, c.r, rigSession, c.n.ctx, c.pred)
	writes := c.a.count(t, c.progressSubject())
	c.requireRefused(unsent, listenerwire.CatchupRefusalUnavailable)
	if got := c.r.predecessorProgress(rigSession, c.n.ctx, c.pred); !sameProgress(got, other) {
		t.Fatalf("the refusal left N's progress under another identity as %+v, want %+v", got, other)
	}
	after := progressKey(t, c.r, rigSession, c.n.ctx, c.pred)
	if !bytes.Equal(before.Data, after.Data) || before.Sequence != after.Sequence || c.a.count(t, c.progressSubject()) != writes {
		t.Fatalf("unknown-identity refusal wrote progress: revision %d -> %d, bytesEqual=%t, sends %d -> %d", before.Sequence, after.Sequence, bytes.Equal(before.Data, after.Data), writes, c.a.count(t, c.progressSubject()))
	}
}

// N's progress through P holds a value that does not decode, which says nothing of a send: N's refusal
// of a copy ends, copy_not_found, over the empty progress, the next read sends the copy, and N's
// refusal of it is then recorded.
func TestARefusalOverAProgressThatDoesNotDecodeEnds(t *testing.T) {
	c := newUnsentCase(t, "ses_ranges_undecoded", catchup.Hooks{})
	held := c.copyOf(closingListed)
	c.r.putProgressBytes(rigSession, c.n.ctx, c.pred, []byte("no progress"))
	c.requireRefused(held, listenerwire.CatchupRefusalCopyNotFound)
	c.requireProgress(0, 0)
	c.read(0, held)
	c.requireRefused(held, "")
}

// The service sent N a copy, and N's progress says so. The refusal is recorded without a read of N's
// chain, whether the chain names P no more, names it with an end before the copy, or cannot be read.
func TestARefusalOfASentCopyAsksForNoChain(t *testing.T) {
	for _, row := range []struct {
		name string
		turn func(c *unsentCase, sent uint64)
	}{
		{"the chain does not name P", func(c *unsentCase, _ uint64) { c.chains.Set(rigSession) }},
		{"the link's end is not after the copy", func(c *unsentCase, sent uint64) {
			c.chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, c.r.storedAt(sent), c.pred)...)
		}},
		{"the chain's read fails", func(c *unsentCase, _ uint64) {
			c.chains.FailPage(rigSession, 0, errors.New("the chain's read fails"))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := newUnsentCase(t, "ses_ranges_no_chain", catchup.Hooks{})
			sent := c.copyOf(closingListed)
			c.read(0, sent)
			row.turn(c, sent)
			before := c.chainReads.Load()
			c.requireRefused(sent, "")
			if n := c.chainReads.Load() - before; n != 0 {
				t.Errorf("the refusal of a sent copy read %d pages of N's chain, want none", n)
			}
		})
	}
}

// N has no progress through a session, and its chain cannot be read: the refusal of any copy of that
// session is unavailable, P's topic copy and a stranger's copy among them, so the answer tells N
// nothing of the copy. Once the chain reads, the topic copy and the stranger's are copy_not_found, and
// neither refusal writes a progress.
func TestARefusalWithNoProgressAndNoChainIsUnavailableForEveryCopy(t *testing.T) {
	const stranger = "ses_ranges_stranger"
	c := newUnsentCase(t, "ses_ranges_unread_chain", catchup.Hooks{})
	direct := c.copyOf(closingListed)
	topic := c.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.pred, ContextID: c.x, OriginSubject: alphaTopic})
	foreign := c.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: stranger, ContextID: newContext()})
	c.chains.FailPage(rigSession, 0, errors.New("the chain's read fails"))
	for _, seq := range []uint64{direct, topic, foreign} {
		c.requireRefused(seq, listenerwire.CatchupRefusalUnavailable)
	}
	c.chains.FailPage(rigSession, 0, nil)
	for _, seq := range []uint64{topic, foreign} {
		c.requireRefused(seq, listenerwire.CatchupRefusalCopyNotFound)
	}
	for _, subject := range []string{c.progressSubject(), must(native.PredecessorProgressKeySubject(rigSession, c.n.ctx, stranger))} {
		if n := c.a.count(t, subject); n != 0 {
			t.Errorf("the refusals wrote %s %d times, want none", subject, n)
		}
	}
	c.requireLetters(0)
}

// P's own context handled a copy before N's read passed it, so the copy is below N's sent_through and in
// no range, though no read sent it. N's refusal of it is copy_not_found: it has no dead letter, and its
// sender no notice of a refusal.
func TestARefusalOfACopyThatItsPredecessorHandledIsCopyNotFound(t *testing.T) {
	c := newUnsentCase(t, "ses_ranges_handled", catchup.Hooks{})
	handled := c.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.pred, ContextID: c.x, OriginSubject: contracts.AgentSubject(closingListed, c.pred),
		Sender: letterSender, Data: envelopeFrom(t, letterSender, "a message that P handled")})
	c.r.writer.Position(c.pred, c.x, native.NativePosition{MailboxStreamID: c.r.writer.MailboxIdentity(), MailboxSeq: handled, RegistrationSeq: 1})
	sent := c.copyOf(closingListed)
	c.read(0, sent)
	c.requireProgress(0, sent)
	c.requireRefused(handled, listenerwire.CatchupRefusalCopyNotFound)
	c.requireLetters(0)
	if notices := c.r.messagesOn(must(native.NoticeSubject(closingListed, letterSender))); len(notices) != 0 {
		t.Errorf("the sender of a copy that P handled got %d notices, want none", len(notices))
	}
}
