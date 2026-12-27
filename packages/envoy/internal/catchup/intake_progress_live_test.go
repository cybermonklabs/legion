//go:build natslive

package catchup_test

import (
	"bytes"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func intakeCopy(t *testing.T, c *unsentCase) uint64 {
	t.Helper()
	return c.r.writer.SessionCopy(catchuptest.SessionCopy{
		SessionID: c.pred, ContextID: c.x, OriginSubject: contracts.AgentSubject(closingListed, c.pred),
		Sender: letterSender, Data: envelopeFrom(t, letterSender, "a refused predecessor message"),
	})
}

func requireIntakeEmpty(t *testing.T, c *unsentCase) {
	t.Helper()
	c.requireLetters(0)
	if got := c.r.messagesOn(must(native.NoticeSubject(closingListed, letterSender))); len(got) != 0 {
		t.Fatalf("unaccepted refusal stored %d sender notices, want none", len(got))
	}
}

func TestAStaleAcceptedPredecessorProgressCreatesNoFirstLetter(t *testing.T) {
	c := newUnsentCase(t, "ses_intake_stale_accepted", catchup.Hooks{})
	for range 9 {
		c.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.pred, ContextID: c.x, OriginSubject: alphaTopic})
	}
	seq := intakeCopy(t, c)
	if seq != 10 {
		t.Fatalf("stale-progress fixture refused sequence %d, want 10", seq)
	}
	c.read(0, seq)
	c.requireProgress(0, 10)
	answerOlder, tookOlder := c.olderProgress()
	c.n.tailProgress(native.ProgressReport{{Session: c.pred, LastSeq: seq}})
	c.requireProgress(seq, seq)
	before := progressKey(t, c.r, rigSession, c.n.ctx, c.pred)
	answerOlder()
	answer := c.n.refuseCopy(seq)
	tookOlder()
	if answer.Result != nil {
		t.Errorf("stale accepted progress created first letter %d after the report passed %d", answer.Result.RecordSeq, seq)
	}
	requireIntakeEmpty(t, c)
	c.requireProgress(seq, seq)
	after := progressKey(t, c.r, rigSession, c.n.ctx, c.pred)
	if before.Sequence != after.Sequence || !bytes.Equal(before.Data, after.Data) {
		t.Fatalf("refused stale validation changed committed report revision %d -> %d", before.Sequence, after.Sequence)
	}
}

func TestPredecessorIntakeLinearizesAtItsProgressValidation(t *testing.T) {
	for _, reportFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("report_first_%t", reportFirst), func(t *testing.T) {
			c := newUnsentCase(t, "ses_intake_validation_order", catchup.Hooks{})
			seq := intakeCopy(t, c)
			c.read(0, seq)
			before := progressKey(t, c.r, rigSession, c.n.ctx, c.pred)
			pinned := must(catchup.PinnedForTest(c.a.service))
			var attempts, validated atomic.Int64
			var headerErr, conflictErr atomic.Pointer[string]
			reportStart := make(chan struct{}, 1)
			reportDone := make(chan struct{})
			releaseReport := sync.OnceFunc(func() { close(reportDone) })
			t.Cleanup(releaseReport)
			restore := pinned.AnswerStoresForTest(func(write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
				if write.Subject != c.progressSubject() || !attempts.CompareAndSwap(0, 1) {
					return real()
				}
				want := native.FormatSequence(before.Sequence)
				if got := write.Header[jetstream.ExpectedLastSubjSeqHeader]; len(got) != 1 || got[0] != want {
					msg := fmt.Sprintf("validation expects %v, want revision %s read before the report", got, want)
					headerErr.Store(&msg)
				}
				if reportFirst {
					reportStart <- struct{}{}
					<-reportDone
				}
				ack, err := real()
				if reportFirst {
					if !errors.Is(err, bus.ErrWrongLastSequence) {
						msg := fmt.Sprintf("validation after report answered %+v (%v), want revision conflict", ack, err)
						conflictErr.Store(&msg)
					}
				} else if err == nil && !ack.Duplicate {
					validated.Add(1)
					reportStart <- struct{}{}
					<-reportDone
				}
				return ack, err
			})
			t.Cleanup(restore)
			answered := make(chan listenerwire.CatchupDeadLetterAnswer, 1)
			go func() { answered <- c.n.refuseCopy(seq) }()
			testwait.Receive(t, "progress validation to pause for the concurrent report", reportStart)
			reportAnswer := c.n.tailProgress(native.ProgressReport{{Session: c.pred, LastSeq: seq}})
			if reportAnswer.Refusal != nil {
				releaseReport()
				t.Fatalf("concurrent report refused: %+v", reportAnswer.Refusal)
			}
			c.requireProgress(seq, seq)
			releaseReport()
			answer := testwait.Receive(t, "dead-letter intake answer", answered)
			restore()
			if msg := headerErr.Load(); msg != nil {
				t.Fatal(*msg)
			}
			if msg := conflictErr.Load(); msg != nil {
				t.Fatal(*msg)
			}
			if attempts.Load() != 1 {
				t.Fatalf("intake made %d progress validation attempts, want one", attempts.Load())
			}
			c.requireProgress(seq, seq)
			if reportFirst {
				if answer.Result != nil {
					t.Errorf("report before validation accepted a first letter: %+v", answer.Result)
				}
				requireIntakeEmpty(t, c)
				return
			}
			if validated.Load() != 1 || answer.Result == nil {
				t.Fatalf("validation before report answered %+v (%+v), acknowledged validations %d; want acceptance", answer.Result, answer.Refusal, validated.Load())
			}
			letters := c.r.messagesOn(must(native.DeadLetterSubject(rigSession, c.n.ctx)))
			if len(letters) != 1 || letters[0].Sequence != answer.Result.RecordSeq {
				t.Fatalf("accepted refusal stored %d letters, want the one answered at %d", len(letters), answer.Result.RecordSeq)
			}
			letter, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterRecord](letters[0].Data)
			if err != nil {
				t.Fatal(err)
			}
			cc := &contextClient{t: t, r: c.r, sid: rigSession, ctx: c.n.ctx}
			cc.oneNotice("accepted before concurrent report", must(native.NoticeSubject(closingListed, letterSender)), storedLetter{seq: letters[0].Sequence, record: letter})
		})
	}
}

func TestPredecessorIntakeNeedsAFreshNonduplicateProgressAck(t *testing.T) {
	for _, outcome := range []string{"missing", "lost_after_commit", "duplicate"} {
		t.Run(outcome, func(t *testing.T) {
			c := newUnsentCase(t, "ses_intake_ack", catchup.Hooks{})
			seq := intakeCopy(t, c)
			c.read(0, seq)
			before := progressKey(t, c.r, rigSession, c.n.ctx, c.pred)
			pinned := must(catchup.PinnedForTest(c.a.service))
			var attempts atomic.Int64
			restore := pinned.AnswerStoresForTest(func(write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
				if write.Subject != c.progressSubject() {
					return real()
				}
				attempts.Add(1)
				switch outcome {
				case "missing":
					return bus.StoredAck{}, bus.ErrUnacknowledged
				case "duplicate":
					return bus.StoredAck{Sequence: before.Sequence, Duplicate: true}, nil
				default:
					ack, err := real()
					if err != nil {
						return ack, err
					}
					return ack, bus.ErrUnacknowledged
				}
			})
			t.Cleanup(restore)
			answer := c.n.refuseCopy(seq)
			restore()
			unavailableWithRetry(t, outcome+" progress acknowledgement", answer)
			if attempts.Load() != 1 {
				t.Fatalf("uncertain validation made %d attempts, want one and no identical-byte read-back proof", attempts.Load())
			}
			requireIntakeEmpty(t, c)
			after := progressKey(t, c.r, rigSession, c.n.ctx, c.pred)
			if !bytes.Equal(before.Data, after.Data) || outcome == "lost_after_commit" && after.Sequence <= before.Sequence || outcome != "lost_after_commit" && after.Sequence != before.Sequence {
				t.Fatalf("%s validation left revision %d -> %d, bytes equal %t", outcome, before.Sequence, after.Sequence, bytes.Equal(before.Data, after.Data))
			}
			c.requireRefused(seq, "")
			c.requireLetters(1)
		})
	}
}

func TestAPassedPredecessorRetryUsesTheFirstPositiveLetterLookup(t *testing.T) {
	c := newUnsentCase(t, "ses_intake_passed_positive", catchup.Hooks{})
	seq := intakeCopy(t, c)
	c.read(0, seq)
	first := c.n.refuseCopy(seq)
	if first.Result == nil {
		t.Fatalf("initial refusal failed: %+v", first.Refusal)
	}
	subject := must(native.DeadLetterSubject(rigSession, c.n.ctx))
	letters := c.r.messagesOn(subject)
	if len(letters) != 1 {
		t.Fatalf("initial refusal stored %d letters, want one", len(letters))
	}
	letter, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterRecord](letters[0].Data)
	if err != nil {
		t.Fatal(err)
	}
	c.n.tailProgress(native.ProgressReport{{Session: c.pred, LastSeq: seq}})
	before := progressKey(t, c.r, rigSession, c.n.ctx, c.pred)
	pinned := must(catchup.PinnedForTest(c.a.service))
	var starts, creations, validations atomic.Int64
	restoreReads := pinned.AnswerStreamReadsForTest(func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == bus.Stream && read.Subject == subject && read.Seq == 1 && starts.Add(1) > 1 {
			return bus.SubjectMessage{}, bus.ErrNoMessage
		}
		return leader()
	})
	t.Cleanup(restoreReads)
	restoreWrites := pinned.AnswerStoresForTest(func(write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		if write.Subject == subject {
			creations.Add(1)
		}
		if write.Subject == c.progressSubject() {
			validations.Add(1)
		}
		return real()
	})
	t.Cleanup(restoreWrites)
	again := c.n.refuseCopy(seq)
	restoreWrites()
	restoreReads()
	if again.Result == nil || again.Result.RecordSeq != first.Result.RecordSeq {
		t.Fatalf("passed retry answered %+v (%+v), want original record %d", again.Result, again.Refusal, first.Result.RecordSeq)
	}
	if starts.Load() != 1 || creations.Load() != 0 || validations.Load() != 0 {
		t.Fatalf("passed retry made %d letter lookups, %d creations, %d validations; want one lookup and no writes", starts.Load(), creations.Load(), validations.Load())
	}
	cc := &contextClient{t: t, r: c.r, sid: rigSession, ctx: c.n.ctx}
	cc.oneNotice("passed retry", must(native.NoticeSubject(closingListed, letterSender)), storedLetter{seq: first.Result.RecordSeq, record: letter})
	c.requireLetters(1)
	after := progressKey(t, c.r, rigSession, c.n.ctx, c.pred)
	if before.Sequence != after.Sequence || !bytes.Equal(before.Data, after.Data) {
		t.Fatal("passed-positive reuse changed predecessor progress")
	}
}

func TestAPassedPredecessorNoticeCollisionReplacesTheStoredLetterOnly(t *testing.T) {
	c := newUnsentCase(t, "ses_intake_passed_collision", catchup.Hooks{})
	seq := intakeCopy(t, c)
	c.read(0, seq)
	noticeSubject := must(native.NoticeSubject(closingListed, letterSender))
	pinned := must(catchup.PinnedForTest(c.a.service))
	restore := pinned.AnswerStoresForTest(func(write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		if write.Subject == noticeSubject {
			return bus.StoredAck{}, bus.ErrStreamRefused
		}
		return real()
	})
	t.Cleanup(restore)
	first := c.n.refuseCopy(seq)
	restore()
	unavailableWithRetry(t, "notice refused after durable letter", first)
	subject := must(native.DeadLetterSubject(rigSession, c.n.ctx))
	letters := c.r.messagesOn(subject)
	if len(letters) != 1 {
		t.Fatalf("initial refusal stored %d letters, want one", len(letters))
	}
	letter, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterRecord](letters[0].Data)
	if err != nil {
		t.Fatal(err)
	}
	if notices := c.r.messagesOn(noticeSubject); len(notices) != 0 {
		t.Fatalf("refused notice stored %d messages, want none", len(notices))
	}
	cc := &contextClient{t: t, r: c.r, sid: rigSession, ctx: c.n.ctx}
	c.n.tailProgress(native.ProgressReport{{Session: c.pred, LastSeq: seq}})
	takenID := must(native.NoticeCatchupMessageID(letter.NoticeNonce))
	c.r.writer.NotificationUnderID(contracts.AgentSubject(closingListed, rigSession), takenID, []byte(`{"took":"notice nonce"}`))
	replaced := c.n.refuseCopy(seq)
	if replaced.Result == nil || replaced.Result.RecordSeq <= letters[0].Sequence {
		t.Fatalf("collision retry answered %+v (%+v), want replacement above %d", replaced.Result, replaced.Refusal, letters[0].Sequence)
	}
	updated := c.r.messagesOn(subject)
	if len(updated) != 2 || updated[1].Sequence != replaced.Result.RecordSeq {
		t.Fatalf("collision retry left %d dead letters, want original and replacement at %d", len(updated), replaced.Result.RecordSeq)
	}
	nextLetter, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterRecord](updated[1].Data)
	if err != nil {
		t.Fatal(err)
	}
	if nextLetter.NoticeNonce == letter.NoticeNonce {
		t.Fatalf("collision replacement kept collided nonce %q", nextLetter.NoticeNonce)
	}
	newNotice := cc.oneNotice("replaced notice", noticeSubject, storedLetter{seq: replaced.Result.RecordSeq, record: nextLetter})
	if newNotice.envelope.EventID == letter.NoticeNonce {
		t.Fatalf("replacement notice reused old nonce %q", letter.NoticeNonce)
	}
}

func TestPredecessorIntakeDoesNotMoveValidationToANewPin(t *testing.T) {
	var armed atomic.Bool
	validated := make(chan struct{}, 1)
	resume := make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	c := newUnsentCase(t, "ses_intake_pin", catchup.Hooks{})
	t.Cleanup(release)
	seq := intakeCopy(t, c)
	c.read(0, seq)
	old := must(catchup.PinnedForTest(c.a.service))
	t.Cleanup(old.AnswerStoresForTest(func(write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		if write.Subject != c.progressSubject() || !armed.CompareAndSwap(true, false) {
			return real()
		}
		ack, err := real()
		if err == nil && !ack.Duplicate {
			validated <- struct{}{}
			<-resume
		}
		return ack, err
	}))
	armed.Store(true)
	answered := make(chan listenerwire.CatchupDeadLetterAnswer, 1)
	go func() { answered <- c.n.refuseCopy(seq) }()
	testwait.Receive(t, "intake to pause after its acknowledged progress validation", validated)
	old.Close()
	testwait.Until(t, "replica to install replacement pinned client", func() (bool, bool) {
		now := catchup.PinnedClientForTest(c.a.service)
		ready := now != nil && now != old && now.Connected()
		return ready, ready
	})
	release()
	answer := testwait.Receive(t, "dead-letter intake answer after pin replacement", answered)
	unavailableWithRetry(t, "pin replaced before first-letter store", answer)
	requireIntakeEmpty(t, c)
	c.requireRefused(seq, "")
	c.requireLetters(1)
}

func TestAPredecessorRefusalRetryAfterAStoreFailureFollowsTheProgressStoredThen(t *testing.T) {
	t.Parallel()
	for _, bStoredLetter := range []bool{true, false} {
		name := "other_process_handled_the_copy"
		if bStoredLetter {
			name = "other_process_stored_the_letter"
		}
		t.Run(name, func(t *testing.T) {
			c := newUnsentCase(t, "ses_intake_retry_"+name, catchup.Hooks{})
			seq := intakeCopy(t, c)
			c.read(0, seq)
			subject := must(native.DeadLetterSubject(rigSession, c.n.ctx))
			noticeSubject := must(native.NoticeSubject(closingListed, letterSender))
			pinned := must(catchup.PinnedForTest(c.a.service))
			var validations, failedStores atomic.Int64
			restore := pinned.AnswerStoresForTest(func(write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
				switch write.Subject {
				case c.progressSubject():
					validations.Add(1)
				case subject:
					failedStores.Add(1)
					return bus.StoredAck{}, bus.ErrStreamFull
				}
				return real()
			})
			t.Cleanup(restore)
			first := c.n.refuseCopy(seq)
			restore()
			unavailableWithRetry(t, "store failure after progress validation", first)
			if validations.Load() != 1 || failedStores.Load() != 1 {
				t.Fatalf("first refusal saw %d progress validations and %d failed dead-letter stores, want one of each", validations.Load(), failedStores.Load())
			}
			requireIntakeEmpty(t, c)
			c.requireProgress(0, seq)
			var byB listenerwire.CatchupDeadLetterAnswer
			var letter listenerwire.CatchupDeadLetterRecord
			if bStoredLetter {
				byB = c.n.refuseCopy(seq)
				if byB.Result == nil {
					t.Fatalf("second process refusal failed: %+v", byB.Refusal)
				}
				letters := c.r.messagesOn(subject)
				if len(letters) != 1 || letters[0].Sequence != byB.Result.RecordSeq {
					t.Fatalf("second process stored %d letters, want the one answered at %d", len(letters), byB.Result.RecordSeq)
				}
				var err error
				if letter, err = listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterRecord](letters[0].Data); err != nil {
					t.Fatal(err)
				}
			}
			if report := c.n.tailProgress(native.ProgressReport{{Session: c.pred, LastSeq: seq}}); report.Refusal != nil {
				t.Fatalf("second process progress report refused: %+v", report.Refusal)
			}
			c.requireProgress(seq, seq)
			retry := c.n.refuseCopy(seq)
			if bStoredLetter {
				if retry.Result == nil || retry.Result.RecordSeq != byB.Result.RecordSeq {
					t.Fatalf("retry after another process stored the letter answered %+v (%+v), want record %d", retry.Result, retry.Refusal, byB.Result.RecordSeq)
				}
				c.requireLetters(1)
				cc := &contextClient{t: t, r: c.r, sid: rigSession, ctx: c.n.ctx}
				cc.oneNotice("retry after another process stored the letter", noticeSubject, storedLetter{seq: byB.Result.RecordSeq, record: letter})
				return
			}
			if retry.Result != nil || retry.Refusal == nil || retry.Refusal.Code != listenerwire.CatchupRefusalCopyNotFound {
				t.Fatalf("retry after another process handled the copy answered %+v (%+v), want copy_not_found", retry.Result, retry.Refusal)
			}
			requireIntakeEmpty(t, c)
		})
	}
}
