//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// refusalCounts are the replica's counts of the dead letters it refused for good, by code.
func refusalCounts(t *testing.T, p *replica) (notFound, badRequest int64) {
	t.Helper()
	count := func(code listenerwire.CatchupRefusalCode) int64 {
		return counter(t, p.service, catchup.DeadLetterRefusalsSeries+`{code="`+string(code)+`"}`)
	}
	return count(listenerwire.CatchupRefusalCopyNotFound), count(listenerwire.CatchupRefusalBadRequest)
}

// ENVOY_MAILBOXES is restored between a context's refusal of a copy and its request, and the copy's
// sequence holds another copy of the session. The request names the identity of the refused frame,
// one that the stream's recovery records name as earlier, so it is copy_not_found, counted once: no
// dead letter names the other copy, and its sender gets no notice.
func TestADeadLetterOfACopyFromBeforeAMailboxRestoreIsCopyNotFound(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	seq, _ := r.letterCopy(c.ctx, "", "the refused message")
	refused := c.refusal(seq)
	r.writer.RestoreMailboxes(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-restore", PreviousStreamID: refused.MailboxStreamID, StreamID: "mailboxes-restored-for-letters", RestoredThrough: r.writer.MailboxTail()})
	refused.MailboxSeq, _ = r.letterCopy(c.ctx, "", "another message at the refused copy's sequence")
	answer := c.deadLetter(refused)
	refusedAs(t, "the dead letter of a copy from before a restore", listenerwire.CatchupRefusalCopyNotFound, answer.Result, answer.Refusal)
	if letters := c.deadLetters(); len(letters) != 0 {
		t.Errorf("the dead letter of a copy from before a restore left %+v on the dead-letter subject, want nothing", letters)
	}
	if notices := r.messagesOn(letterNotice); len(notices) != 0 {
		t.Errorf("the other copy's sender got %d notices, want none", len(notices))
	}
	if notFound, bad := refusalCounts(t, a); notFound != 1 || bad != 0 {
		t.Errorf("the replica counts %d dead letters copy_not_found and %d bad_request, want 1 and 0", notFound, bad)
	}
}

// A dead letter names an identity of ENVOY_MAILBOXES that the answering server does not know, as one
// from before a restore does not know the new one: it is unavailable and counts nothing, and the same
// request is recorded once the server names that identity.
func TestADeadLetterUnderAnIdentityTheServerDoesNotKnowIsUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	seq, _ := r.letterCopy(c.ctx, "", "a refused message")
	request := c.refusal(seq)
	request.MailboxStreamID = "mailboxes-the-server-learns-later"
	answer := c.deadLetter(request)
	if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || answer.Refusal.RetryAfterMs == nil {
		t.Fatalf("the dead letter under an identity the server does not know was answered %s, want unavailable with a retry", encoded(answer))
	}
	if letters := c.deadLetters(); len(letters) != 0 {
		t.Errorf("the unavailable dead letter left %+v on the dead-letter subject, want nothing", letters)
	}
	if notFound, bad := refusalCounts(t, a); notFound != 0 || bad != 0 {
		t.Errorf("the replica counts %d dead letters copy_not_found and %d bad_request, want none", notFound, bad)
	}
	r.writer.SetMailboxIdentity(request.MailboxStreamID)
	c.deadLettered(request)
}

// answerAnother has a's read of the record at at of ENVOY_MAILBOXES answer the one at with, as the
// stream of another identity holds it there, until undo.
func (r *rig) answerAnother(a *replica, at, with uint64) (undo func()) {
	r.t.Helper()
	other, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(r.t), native.MailboxStream, with)
	if err != nil {
		r.t.Fatalf("read the record at %d: %v", with, err)
	}
	other.Sequence = at
	return catchup.AnswerStoreReadsForTest(a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == native.MailboxStream && read.Seq == at {
			return other, nil
		}
		return leader()
	})
}

// A restore of ENVOY_MAILBOXES can fall between the intake's reads of the copy and of the stream's
// identity, or two servers answer them from the two streams, in either order. The record at the
// sequence is then another copy, stored at another time: the refusal is unavailable, with no dead
// letter of the other copy and no notice to its sender, until both reads come from one stream.
func TestADeadLetterWhoseReadsCameFromTwoStreamsRecordsNoOtherCopy(t *testing.T) {
	const restored = "mailboxes-restored-between-reads"
	setUp := func(t *testing.T) (r *rig, a *replica, c *contextClient, before string, olderIdentity *atomic.Bool) {
		olderIdentity = &atomic.Bool{}
		r = newRig(t, rigConfig{})
		before = r.writer.MailboxIdentity()
		a = r.start("a", 0, replicaConfig{hooks: catchup.Hooks{StreamStatus: func(_ context.Context, stream string, status bus.StreamStatus) (bus.StreamStatus, error) {
			if stream == native.MailboxStream && olderIdentity.Load() {
				status.ID, status.Metadata = before, nil
			}
			return status, nil
		}}})
		return r, a, r.contextOf(1, rigSession, 0), before, olderIdentity
	}
	restore := func(r *rig, before string) {
		r.writer.RestoreMailboxes(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-restore", PreviousStreamID: before, StreamID: restored, RestoredThrough: r.writer.MailboxTail()})
	}
	requireNothing := func(t *testing.T, r *rig, c *contextClient, request listenerwire.CatchupDeadLetterRequest) {
		t.Helper()
		answer := c.deadLetter(request)
		refusedAs(t, "the dead letter whose reads came from two streams", listenerwire.CatchupRefusalUnavailable, answer.Result, answer.Refusal)
		if letters := c.deadLetters(); len(letters) != 0 {
			t.Errorf("it left %+v on the dead-letter subject, want nothing", letters)
		}
		if notices := r.messagesOn(letterNotice); len(notices) != 0 {
			t.Errorf("the other copy's sender got %d notices, want none", len(notices))
		}
	}
	t.Run("the copy from the older stream", func(t *testing.T) {
		r, a, c, before, _ := setUp(t)
		older, _ := r.letterCopy(c.ctx, "", "the older stream's message")
		restore(r, before)
		seq, _ := r.letterCopy(c.ctx, "", "the refused message")
		request := c.refusal(seq)
		undo := r.answerAnother(a, seq, older)
		requireNothing(t, r, c, request)
		undo()
		c.deadLettered(request)
	})
	t.Run("the identity from the older stream", func(t *testing.T) {
		r, a, c, before, olderIdentity := setUp(t)
		seq, _ := r.letterCopy(c.ctx, "", "the refused message")
		request := c.refusal(seq)
		restore(r, before)
		newer, _ := r.letterCopy(c.ctx, "", "the restored stream's message")
		undo := r.answerAnother(a, seq, newer)
		defer undo()
		olderIdentity.Store(true)
		requireNothing(t, r, c, request)
		olderIdentity.Store(false)
		answer := c.deadLetter(request)
		refusedAs(t, "the same dead letter once the restored stream answers both reads", listenerwire.CatchupRefusalCopyNotFound, answer.Result, answer.Refusal)
	})
}

// The other stream's record at the refused copy's sequence can be one whose refusal has no dead letter
// for good: a role copy, a marker or a copy of a session that N's chain does not name. It was stored
// at another time, so the refusal is unavailable all the same, and recorded once the read answers the
// copy itself.
func TestADeadLetterWhoseReadFindsAnotherRecordIsUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	for _, row := range []struct {
		what string
		seq  uint64
	}{
		{"a role copy", r.writer.RoleCopy(closingListed, "reviewer", 0)},
		{"a marker", r.writer.Marker(rigSession, c.ctx, native.MarkerRegistration, "", "")},
		{"a stranger's copy", r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: "ses_deadletter_stranger", ContextID: newContext()})},
	} {
		seq, _ := r.letterCopy(c.ctx, "", "a refused message")
		request := c.refusal(seq)
		undo := r.answerAnother(a, seq, row.seq)
		answer := c.deadLetter(request)
		undo()
		refusedAs(t, "the dead letter whose read found "+row.what, listenerwire.CatchupRefusalUnavailable, answer.Result, answer.Refusal)
		c.deadLettered(request)
	}
}

// The refused frame's stored time counts to the nanosecond: a dead letter that names it exactly is
// recorded, and one a nanosecond off names another copy, unavailable.
func TestADeadLetterNamesTheStoredTimeToTheNanosecond(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	var request listenerwire.CatchupDeadLetterRequest
	for range 100 {
		seq, _ := r.letterCopy(c.ctx, "", "a refused message")
		if request = c.refusal(seq); request.StoredAt.Nanosecond()%10 != 0 {
			break
		}
	}
	exact := request.StoredAt
	if exact.Nanosecond()%10 == 0 {
		t.Fatalf("none of 100 copies was stored at a time with nine fractional digits: %s", exact)
	}
	request.StoredAt = exact.Add(-time.Nanosecond)
	answer := c.deadLetter(request)
	refusedAs(t, "the dead letter a nanosecond off its copy's stored time", listenerwire.CatchupRefusalUnavailable, answer.Result, answer.Refusal)
	request.StoredAt = exact
	c.deadLettered(request)
}

// A session copy has left the stream, and a role copy, which has no expiry, holds the stream's first
// sequence below it. Its refusal is unavailable while the copy could still be there, and
// copy_not_found once its stored time is more than its 72 hours and the clock skew ago.
func TestADeadLetterOfAnExpiredCopyAboveARoleCopyEnds(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	r.writer.RoleCopy(closingListed, "reviewer", 0)
	seq, _ := r.letterCopy(c.ctx, "", "a refused message")
	request := c.refusal(seq)
	claimDelete(r, native.MailboxStream, seq)
	age := 72*time.Hour + contracts.ClockSkewBound
	for _, row := range []struct {
		what string
		age  time.Duration
		code listenerwire.CatchupRefusalCode
	}{
		{"stored just now", 0, listenerwire.CatchupRefusalUnavailable},
		{"a minute short of its age", age - time.Minute, listenerwire.CatchupRefusalUnavailable},
		{"past its age", age + time.Second, listenerwire.CatchupRefusalCopyNotFound},
	} {
		request.StoredAt = time.Now().Add(-row.age)
		answer := c.deadLetter(request)
		refusedAs(t, "the dead letter of a missing copy "+row.what, row.code, answer.Result, answer.Refusal)
	}
}

// A dead letter with no mailbox_stream_id or no stored_at, as a library of an older contract sends it,
// does not decode: it is bad_request, counted once, and the replica's log names the session, the
// context and the reason.
func TestADeadLetterThatDoesNotDecodeIsCountedAndLogged(t *testing.T) {
	r := newRig(t, rigConfig{})
	logs := &logtest.Buffer{}
	a := r.start("a", 0, replicaConfig{logger: slog.New(slog.NewJSONHandler(logs, nil))})
	c := r.contextOf(1, rigSession, 0)
	seq, _ := r.letterCopy(c.ctx, "", "a refused message")
	for i, missing := range []string{"mailbox_stream_id", "stored_at"} {
		var body map[string]any
		if err := json.Unmarshal(encode(t, c.refusal(seq)), &body); err != nil {
			t.Fatal(err)
		}
		delete(body, missing)
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		answer := ask[listenerwire.CatchupDeadLetterAnswer](c, listenerwire.CatchupVerbDeadLetter, raw)
		refusedAs(t, "the dead letter with no "+missing, listenerwire.CatchupRefusalBadRequest, answer.Result, answer.Refusal)
		if notFound, bad := refusalCounts(t, a); notFound != 0 || bad != int64(i+1) {
			t.Errorf("after the one with no %s the replica counts %d dead letters copy_not_found and %d bad_request, want 0 and %d", missing, notFound, bad, i+1)
		}
		lines := logs.Lines("catch-up refused a dead letter bad_request")
		for _, want := range []string{`"session":"` + rigSession + `"`, `"context":"` + c.ctx + `"`, `"reason":`, missing} {
			if !strings.Contains(lines, want) {
				t.Errorf("the log of the refusals lacks %s:\n%s", want, lines)
			}
		}
	}
	if letters := c.deadLetters(); len(letters) != 0 {
		t.Errorf("the refused dead letters left %+v on the dead-letter subject, want nothing", letters)
	}
}
