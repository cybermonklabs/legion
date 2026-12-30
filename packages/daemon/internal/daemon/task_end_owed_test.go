package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Each test here drives one branch of the notice delivery and exception machinery that gives a
// notice up, with a task end, and asserts both that the branch ran (its own line, or the state it
// leaves) and that the task end is still owed afterwards and reaches the next session that takes
// it. A branch that ends a task end is kept by the outbox (keepTaskEnd, keepReportedTaskEnd), not
// by the branch, so reverting that keep fails every test here.

// taskEndEndedLine is the line noticeAnswered logs when it ends a notice whose architect will not
// hold its role again.
const taskEndEndedLine = "outbox notice finished undelivered: its architect will not hold its role again"

// taskEndLadderEndLine is the line reholdNotice logs when a notice has been copied the most times a
// notice is.
const taskEndLadderEndLine = "outbox notice not re-held again: it was queued again the most times a notice is"

// taskEndStoredEndLine is the line settleStoredNotice logs for a stored notice that ends a send.
const taskEndStoredEndLine = "outbox notice ended undelivered: Envoy reported it "

func storedAnswer() (notify.Published, error) { return notify.Published{Kept: true}, nil }

// carriedSend is a send the listener carried: what the outbox offered, unmarked for reading, and
// the bytes it published, which the listener's stored notices carry back.
type carriedSend struct {
	offered outboxPublish
	bytes   []byte
}

// notice is the notice the send offered.
func (s carriedSend) notice(t *testing.T) record.Notice {
	t.Helper()
	notice, ok := s.offered.payload.(record.Notice)
	if !ok {
		t.Fatalf("the listener carried %T, want a notice", s.offered.payload)
	}
	return notice
}

// settleAsStored answers the rig's next attempt as the role's store answers a send it keeps for the
// role's next holder. That answer proves the end held, so the row finishes. It gives the send the
// listener carried.
func (r *taskFinishedBoundRig) settleAsStored() carriedSend {
	r.t.Helper()
	r.publisher.answerWith(storedAnswer)
	r.run("when the role's store keeps the notice")
	r.publisher.answerWith(nil)
	if rows := r.noticeRows(); rows != 0 {
		r.t.Fatalf("after the role's store kept the notice the outbox holds %d notice rows, want the row finished:\n%s", rows, r.logs.String())
	}
	offered, payload := r.publisher.lastCarried(r.t)
	bytes, err := json.Marshal(payload)
	if err != nil {
		r.t.Fatalf("encode the payload the listener carried: %v", err)
	}
	return carriedSend{offered: offered, bytes: bytes}
}

// payloadWithResends is the bytes of sent as a sender that had sent resends copies before would
// carry them: the count of copies is a field of the notice, and nothing else changes.
func (r *taskFinishedBoundRig) payloadWithResends(sent carriedSend, resends int) json.RawMessage {
	r.t.Helper()
	if resends == 0 {
		return sent.bytes
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(sent.bytes, &fields); err != nil {
		r.t.Fatalf("read the payload the listener carried: %v", err)
	}
	fields["resends"] = json.RawMessage(fmt.Sprint(resends))
	bytes, err := json.Marshal(fields)
	if err != nil {
		r.t.Fatal(err)
	}
	return bytes
}

// stored hands the outbox the listener's stored notice that ends sent, the way the daemon takes
// one: intake applies the fact in its own commit, and the stored notices handler settles it inside
// that commit.
func (r *taskFinishedBoundRig) stored(reason string, sent carriedSend) {
	r.t.Helper()
	if err := r.applyStored(reason, sent.offered, sent.bytes); err != nil {
		r.t.Fatalf("apply the stored notice %s of the send under %s: %v", reason, sent.offered.key, err)
	}
}

// applyStored is stored without the test's failure, for a caller off the test's goroutine.
func (r *taskFinishedBoundRig) applyStored(reason string, offered outboxPublish, bytes []byte) error {
	exception := listenerwire.RoleLaneException{OriginalTopic: offered.topic, EventID: "evt-original", Reason: reason,
		PayloadSummary: offered.message, Payload: string(bytes), DedupeKey: offered.key}
	id := "stored-" + reason
	_, err := intake.ApplyFact(pg.Worker(r.t.Context(), pg.ClassFacts), r.pool, intake.KeptNoticeSource, id,
		intake.KeptNotice{ID: id, Exception: exception}, storedNotices{w: &workflowRuntime{outbox: r.runner}})
	return err
}

// runWhileStoredNoticeEndsItsSend runs the rig's next attempt while the listener's stored notice
// reason ends the send that attempt carries: the stored notice is applied while the attempt holds
// its row, and the attempt is then answered as the unresponsive holder answers it, so its row stays
// queued beside the copy the stored notice queued.
func (r *taskFinishedBoundRig) runWhileStoredNoticeEndsItsSend(stage, reason string) {
	r.t.Helper()
	var applied error
	ran := false
	r.publisher.answerWith(func() (notify.Published, error) {
		// answers runs under the publisher's lock, the send it carried recorded last.
		p := r.publisher
		offered := p.offered[len(p.offered)-1]
		if !ran {
			bytes, err := json.Marshal(p.carried[len(p.carried)-1])
			if err == nil {
				err = r.applyStored(reason, offered, bytes)
			}
			applied, ran = err, true
		}
		return lapsedHolderAnswer(offered.topic)
	})
	r.run(stage)
	r.publisher.answerWith(nil)
	if !ran || applied != nil {
		r.t.Fatalf("%s: the stored notice was applied=%t during the attempt (%v), want it applied while the attempt held its row", stage, ran, applied)
	}
}

// lapsedHolderAnswer is the answer unresponsiveHolderPublisher gives a publish to topic by default:
// the role's holder stopped its heartbeat and keeps its claim.
func lapsedHolderAnswer(topic string) (notify.Published, error) {
	return notify.Published{}, fmt.Errorf("publish notice to %s: listener returned 404 Not Found: "+
		`{"error":"role holder ses-architect lapsed; claim retained","reason":"holder_lapsed","holder":"ses-architect",`+
		`"holder_state":"unresponsive","last_seen":1,"claim_released":false}: %w`, topic, notify.ErrHolderUnresponsive)
}

// onlyCopy fails the test unless the outbox holds one notice row of the issue other than the rig's
// own, a copy of the rig's task end that carries its mark, and gives it.
func (r *taskFinishedBoundRig) onlyCopy(stage string, resends int) noticeCopy {
	r.t.Helper()
	copies := r.noticeCopies()
	if len(copies) != 1 || copies[0].kind != string(record.TaskFinishedNotice) || copies[0].from != fmt.Sprint(r.notice) ||
		copies[0].resends != fmt.Sprint(resends) || copies[0].mark != taskFinishedBoundMark {
		r.t.Fatalf("%s the notice's copies are %+v, want one task-finished copy of row %d, copy %d, with the mark %s:\n%s",
			stage, copies, r.notice, resends, taskFinishedBoundMark, r.logs.String())
	}
	return copies[0]
}

// wantTakenOnce lets a session take the notice at due or now, whichever is later, and fails the
// test unless that run delivers the task end once, with its mark, and leaves no notice row.
func (r *taskFinishedBoundRig) wantTakenOnce(stage string, due time.Time) {
	r.t.Helper()
	r.publisher.answerWith(nil)
	r.publisher.unconfirmed.Store(false)
	r.publisher.live.Store(true)
	if due.After(r.clock) {
		r.clock = due
	}
	r.run(stage)
	_, delivered := r.publisher.snapshot()
	if len(delivered) != 1 {
		r.t.Fatalf("%s the publisher delivered %+v, want the task end taken once:\n%s", stage, delivered, r.logs.String())
	}
	taken, ok := delivered[0].payload.(record.Notice)
	if !ok || taken.TaskFinished == nil || taken.TaskFinished.Mark != taskFinishedBoundMark || delivered[0].topic != architectTopic(r.t, taskFinishedBoundIssue) {
		r.t.Fatalf("%s the publisher delivered %+v, want the task end with the mark %s", stage, delivered[0], taskFinishedBoundMark)
	}
	if rows := r.noticeRows(); rows != 0 {
		r.t.Fatalf("%s the outbox holds %d notice rows, want the delivered end finished", stage, rows)
	}
}

// wantLine fails the test unless the outbox logged line count times.
func (r *taskFinishedBoundRig) wantLine(stage, line string, count int) {
	r.t.Helper()
	if got := linesOf(r.t, r.logs, line); len(got) != count {
		r.t.Fatalf("%s the outbox logged %d lines %q, want %d:\n%s", stage, len(got), line, count, r.logs.String())
	}
}

// wantGivenUp fails the test unless the first attempt that gave the end up freed its close once and
// said so in a comment and an error line.
func (r *taskFinishedBoundRig) wantGivenUp(stage string) {
	r.t.Helper()
	if !r.closeIsDue() {
		r.t.Fatalf("%s the teardowns of %s are held, want the close freed by the attempt that gave the end up:\n%s",
			stage, taskFinishedBoundIssue, r.logs.String())
	}
	posted := r.comments()
	if len(posted) != 1 || !strings.Contains(posted[0], "Task work of "+taskFinishedBoundIssue+" is done.") ||
		!strings.Contains(posted[0], "The notice itself stays queued") {
		r.t.Fatalf("%s the outbox holds the comments %q, want one naming the task's end, still queued", stage, posted)
	}
	r.wantLine(stage, taskEndFreedLine, 1)
}

// TestATaskEndWhoseArchitectWillNotHoldItsRoleAgainStaysQueued drives the branch that ends a notice
// no session holds the role for, where the tree lingers so the architect will not hold its role
// again. A task end reaches that branch and stays owed: its close is freed, and the session that
// next holds the role takes it.
func TestATaskEndWhoseArchitectWillNotHoldItsRoleAgainStaysQueued(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedTeardownRig(t)
	rig.publisher.answerWith(func() (notify.Published, error) {
		return notify.Published{}, fmt.Errorf("publish notice: listener returned 404 Not Found: {\"reason\":\"unclaimed\"}: %w", notify.ErrNoHolder)
	})
	rig.run("while no session holds the role")
	rig.wantLine("while no session holds the role", taskEndEndedLine, 1)
	rig.wantEndKept("while no session holds the role")
	rig.wantGivenUp("while no session holds the role")
	rig.wantTakenOnce("once a session takes the role", rig.noticeNextAt())
}

// TestATaskEndAtTheEndOfItsCopyLadderStaysQueued drives the branch that stops copying a notice the
// listener could not forward once it was copied the most times a notice is, where the outbox's own
// attempt meets the unconfirmed receipt, and the stored notice of the listener that ends the last
// copy later. The task end stays owed: the last copy is kept in the first case, a further copy is
// queued in the second, and a session takes it.
func TestATaskEndAtTheEndOfItsCopyLadderStaysQueued(t *testing.T) {
	t.Parallel()
	t.Run("an attempt whose receipt is not confirmed", func(t *testing.T) {
		t.Parallel()
		rig := newTaskFinishedBoundRig(t)
		rig.publisher.unconfirmed.Store(true)
		rig.run("at the first attempt")
		for copied := 1; copied <= len(noticeReholdDelays); copied++ {
			stage := fmt.Sprintf("at copy %d", copied)
			due := rig.onlyCopy(stage, copied).due
			if due.After(rig.clock) {
				rig.clock = due
			}
			rig.run(stage)
		}
		rig.wantLine("at the last copy", taskEndLadderEndLine, 1)
		last := rig.onlyCopy("at the last copy", len(noticeReholdDelays))
		if kept := linesOf(t, rig.logs, taskEndKeptLine); len(kept) == 0 {
			t.Fatalf("at the last copy the outbox logged no line %q, want its end kept:\n%s", taskEndKeptLine, rig.logs.String())
		}
		rig.wantGivenUp("at the last copy")
		rig.wantTakenOnce("once a session takes the role", rig.rowNextAt(last.id))
	})
	t.Run("a stored notice of the last copy", func(t *testing.T) {
		t.Parallel()
		rig := newTaskFinishedBoundRig(t)
		sent := rig.settleAsStored()
		last := carriedSend{offered: sent.offered, bytes: rig.payloadWithResends(sent, len(noticeReholdDelays))}
		rig.stored(listenerwire.ReasonExpired, last)
		rig.wantLine("after the stored notice of the last copy", taskEndStoredEndLine+listenerwire.ReasonExpired, 1)
		rig.wantLine("after the stored notice of the last copy", taskEndCopiedLine, 1)
		copied := rig.onlyCopy("after the stored notice of the last copy", len(noticeReholdDelays)+1)
		rig.wantTakenOnce("once a session takes the role", copied.due)
	})
}

// TestATaskEndWhoseStoredCopyEndedIsQueuedAgain drives the stored notice of the listener that ends
// a send the role's store kept: its keep window ended, the session took and refused it, or a reason
// this daemon does not know. Ending a stored notice keeps nothing of a task end, so the outbox
// queues its copy and a session takes it. The line each reason logs says what was done: a reason
// this daemon does not know ends nothing, and its line says the task end stays owed and is copied,
// never the line other notices of that reason log, which says that nothing is queued again.
func TestATaskEndWhoseStoredCopyEndedIsQueuedAgain(t *testing.T) {
	t.Parallel()
	const nothingQueuedLine = "stored notice of a reason this daemon does not know: nothing is queued again and nothing ends"
	for _, tc := range []struct{ reason, line string }{
		{listenerwire.ReasonExpired, taskEndStoredEndLine + listenerwire.ReasonExpired},
		{listenerwire.ReasonRecipientRefused, taskEndStoredEndLine + listenerwire.ReasonRecipientRefused},
		{"a_reason_of_a_later_listener", "stored notice of a reason this daemon does not know: the task end stays owed, " +
			"and a copy of it is queued unless a row of it is still queued"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			t.Parallel()
			rig := newTaskFinishedBoundRig(t)
			offered := rig.settleAsStored()
			rig.stored(tc.reason, offered)
			rig.wantLine("after the stored notice", tc.line, 1)
			rig.wantLine("after the stored notice", nothingQueuedLine, 0)
			rig.wantLine("after the stored notice", taskEndCopiedLine, 1)
			copied := rig.onlyCopy("after the stored notice", 1)
			rig.wantTakenOnce("once a session takes the role", copied.due)
		})
	}
}

// TestAStoredNoticeThatEndsATaskEndInFlightQueuesItsCopy holds a stored notice that ends the copy
// the role's store keeps of a task end, applied while the attempt whose answer is that the store
// keeps it still holds its row. That attempt finishes its row on that answer once the stored notice
// is in, so the row in flight holds nothing, and the end is queued as a copy that the session that
// next holds the role takes. Reading the row in flight as the end's keeper leaves no row and no
// copy. The attempt finishes its row whether or not its lease has run out by then, since the
// finish reads its lease token and not the lease's time, so a lease that ran out holds nothing
// either.
func TestAStoredNoticeThatEndsATaskEndInFlightQueuesItsCopy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		lapsed bool
	}{
		{name: "under a live lease"},
		{name: "under a lease that has run out", lapsed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskFinishedBoundRig(t)
			var applied error
			ran := false
			rig.publisher.answerWith(func() (notify.Published, error) {
				if !ran {
					// lapsed answers under the publisher's lock, the send it carried recorded last.
					p := rig.publisher
					bytes, err := json.Marshal(p.carried[len(p.carried)-1])
					if err == nil && tc.lapsed {
						_, err = rig.pool.Exec(rig.t.Context(), `update outbox set lease_until = $2 where id = $1`,
							rig.notice, rig.clock.Add(-time.Second))
					}
					if err == nil {
						err = rig.applyStored(listenerwire.ReasonRecipientRefused, p.offered[len(p.offered)-1], bytes)
					}
					applied, ran = err, true
				}
				return storedAnswer()
			})
			rig.run("while a stored notice ends the copy the store keeps")
			rig.publisher.answerWith(nil)
			if !ran || applied != nil {
				t.Fatalf("the stored notice was applied=%t during the attempt (%v), want it applied while the attempt held its row", ran, applied)
			}
			if rows := rig.noticeRows(); rows != 1 {
				t.Fatalf("after the attempt the outbox holds %d notice rows, want its row finished and one copy:\n%s", rows, rig.logs.String())
			}
			rig.wantLine("after the attempt", taskEndStoredEndLine+listenerwire.ReasonRecipientRefused, 1)
			rig.wantLine("after the attempt", taskEndCopiedLine, 1)
			copied := rig.onlyCopy("after the attempt", 1)
			rig.wantTakenOnce("once a session takes the role", copied.due)
		})
	}
}

// TestALateStoredNoticeOfATaskEndWhoseArchitectStoppedQueuesItsCopy holds the stored notice of a
// listener that ends a task end the role's store kept, arriving after the architect stopped with its
// finished tree. Ending a stored notice keeps nothing of a task end, and no row holds it any more; a
// task end is owed to the role, so its copy is queued and the session that next holds the role
// takes it.
func TestALateStoredNoticeOfATaskEndWhoseArchitectStoppedQueuesItsCopy(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedTeardownRig(t)
	sent := rig.settleAsStored()
	rig.stopArchitect()
	rig.stored(listenerwire.ReasonExpired, sent)
	rig.wantLine("after the late stored notice", taskEndStoredEndLine+listenerwire.ReasonExpired, 1)
	rig.wantLine("after the late stored notice", taskEndCopiedLine, 1)
	copied := rig.onlyCopy("after the late stored notice", 1)
	rig.relaunchArchitect("ses-architect")
	rig.wantTakenOnce("once the next session holds the role", copied.due)
}

// TestATaskEndTheListenerRefusesStaysQueued drives each answer of the listener that ends a send
// for good: a holder that does not take the delivery mode, a grant that denies the forward, a
// message too large to forward, and a key the listener ended. Each answer is built as notify builds
// it: a refusal wraps notify.ErrPublishRefused (typedPublishError, RoleAnswer.Published), and an
// ended key does not. The task end stays owed through each, and no refused or ended key is sent
// again: a refusal is counted where the publish is answered (noteRefusal), and an ended key where
// the end is kept (keepTaskEnd), so the next attempt goes out under a key of its own.
func TestATaskEndTheListenerRefusesStaysQueued(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, line string
		answer     error
	}{
		{name: "a holder that refuses the delivery mode", line: "outbox notice finished undelivered: its architect's session does not advertise the delivery mode",
			answer: fmt.Errorf("publish notice: listener returned 403 Forbidden: %w: %w", notify.ErrPublishRefused, notify.ErrRefusedByHolder{Holder: "ses-architect"})},
		{name: "a grant that denies the forward", line: "outbox notice finished undelivered: the listener's NATS grant denied the forward to its architect",
			answer: fmt.Errorf("publish notice: listener returned 403 Forbidden: %w: %w", notify.ErrPublishRefused, notify.ErrPublishDenied{Message: "permissions violation"})},
		{name: "a message too large to forward",
			answer: fmt.Errorf("publish notice: listener returned 413 Request Entity Too Large: %w: %w", notify.ErrPublishRefused,
				notify.ErrMessageRefused{Status: 413, Message: "too_large"})},
		{name: "a key the listener ended", line: "outbox notice finished with no session told: the decisions it names stay owed",
			answer: fmt.Errorf("publish notice: %w", &notify.EndedError{Reason: "expired"})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskFinishedBoundRig(t)
			rig.publisher.answerWith(func() (notify.Published, error) { return notify.Published{}, tc.answer })
			rig.run("at the refused attempt")
			if tc.line != "" {
				rig.wantLine("at the refused attempt", tc.line, 1)
			}
			rig.wantEndKept("at the refused attempt")
			rig.wantGivenUp("at the refused attempt")
			refused := rig.publisher.lastOffered(t).key
			if strings.Contains(refused, ":r") {
				t.Fatalf("the refused attempt went out under %q, want the row's own key, with no refusal counted", refused)
			}
			// The role service answers a key with the outcome it recorded for that key, the refusal or
			// the end again, however soon a session that takes the message holds the role. So only a
			// retry under a key of its own is taken.
			rig.publisher.answerWith(func() (notify.Published, error) {
				if p := rig.publisher; p.offered[len(p.offered)-1].key == refused {
					return notify.Published{}, tc.answer
				}
				return notify.Published{}, nil
			})
			rig.clock = rig.noticeNextAt()
			rig.run("at the retry")
			// The key after one refusal is spelled out here, not built the way the daemon builds it: the
			// row's own key, then ":r1".
			if again, want := rig.publisher.lastOffered(t).key, refused+":r1"; again != want {
				t.Fatalf("the retry after %s went out under %q after %q, want %q: a key the listener refused or ended is not sent again",
					tc.name, again, refused, want)
			}
			if rows := rig.noticeRows(); rows != 0 {
				t.Fatalf("after the retry the outbox holds %d notice rows, want the end taken under a key of its own:\n%s", rows, rig.logs.String())
			}
		})
	}
}

// TestACopyOfATaskEndFromALateStoredNoticeKeepsTheCloseItsEndFreed holds a task end whose bound
// freed its close and whose next send the role's store kept. The listener's stored notice then ends
// that send, carrying the bytes first offered, which predate the free. The copy that stored notice
// queues is read from those bytes through the stored notice's fact, as intake applies it; it must
// carry the end's mark and the freed close, or it holds the teardowns once more and they wait a
// second bound.
func TestACopyOfATaskEndFromALateStoredNoticeKeepsTheCloseItsEndFreed(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedBoundRig(t)
	first := rig.clock
	rig.run("while the architect's holder is unresponsive")
	rig.clock = first.Add(taskFinishedUndeliveredAge)
	rig.run("at the bound")
	rig.wantFreed("at the bound", taskFinishedUndeliveredAge, first)

	rig.clock = rig.noticeNextAt()
	sent := rig.settleAsStored()
	if carried := sent.notice(t); carried.TaskFinished == nil || carried.TaskFinished.CloseFreed || carried.TaskFinished.Mark != taskFinishedBoundMark {
		t.Fatalf("the listener carried %s, want the bytes first offered: the end's mark and no freed close", sent.bytes)
	}
	rig.stored(listenerwire.ReasonExpired, sent)
	copied := rig.onlyCopy("after the late stored notice", 1)
	if copied.freed != "true" {
		t.Fatalf("the copy of the task end is marked closeFreed=%q, want true: its end's close was freed", copied.freed)
	}
	if !rig.closeIsDue() {
		t.Fatalf("after the late stored notice the teardowns of %s are held again by the copy %+v, want them still free", taskFinishedBoundIssue, copied)
	}
	rig.wantTakenOnce("once a session takes the role", copied.due)
}

// rowNextAt reads when the outbox row id falls due.
func (r *taskFinishedBoundRig) rowNextAt(id int64) time.Time {
	r.t.Helper()
	var at time.Time
	if err := r.pool.QueryRow(r.t.Context(), `select next_at from outbox where id = $1`, id).Scan(&at); err != nil {
		r.t.Fatalf("read when the row %d is due: %v", id, err)
	}
	return at.UTC()
}

// firstPublish reads the publication the rig's notice row keeps for its later attempts.
func (r *taskFinishedBoundRig) firstPublish() record.FirstPublish {
	r.t.Helper()
	var raw []byte
	if err := r.pool.QueryRow(r.t.Context(), `select first_publish from outbox where id = $1`, r.notice).Scan(&raw); err != nil {
		r.t.Fatalf("read the first publish of the notice %d: %v", r.notice, err)
	}
	var first record.FirstPublish
	if err := json.Unmarshal(raw, &first); err != nil || first.DedupeKey == "" {
		r.t.Fatalf("the notice %d keeps the first publish %s (%v), want one under a key", r.notice, raw, err)
	}
	return first
}

// TestATaskEndAsksTheListenerAgainWhereAnEarlierAnswerWasKept holds a task end whose earlier
// attempt was answered that the role's store keeps it, where neither the worker lane's record of
// that answer nor the row's finish committed, so the outbox keeps that answer for the row's next
// attempt (sentBefore). The listener then reports that the stored copy expired while the row is
// queued, so the stored notice leaves the end to the row. The next attempt asks the listener again,
// and a session takes the end; settling on the answer kept from before, which names the copy that
// expired, would finish the row with no session told.
func TestATaskEndAsksTheListenerAgainWhereAnEarlierAnswerWasKept(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedBoundRig(t)
	rig.run("while the architect's holder is unresponsive")
	offered, carried := rig.publisher.lastCarried(t)
	bytes, err := json.Marshal(carried)
	if err != nil {
		t.Fatalf("encode the payload the listener carried: %v", err)
	}
	rig.runner.oweNotice(rig.notice, roleNotice{published: notify.Published{Kept: true, Epoch: 1}, role: string(rig.architect),
		lease: "an-earlier-attempt", sent: rig.firstPublish()})
	rig.stored(listenerwire.ReasonExpired, carriedSend{offered: offered, bytes: bytes})
	rig.wantLine("after the stored notice", taskEndStoredEndLine+listenerwire.ReasonExpired, 1)
	if rows := rig.noticeRows(); rows != 1 {
		t.Fatalf("after the stored notice the outbox holds %d notice rows, want the queued row alone, which holds the end:\n%s", rows, rig.logs.String())
	}
	rig.wantTakenOnce("at the next attempt", rig.noticeNextAt())
}

// TestAStoredNoticeOfACountCopiedBeforeQueuesTheEndAgainWhereNoRowHoldsIt holds a task end whose
// first send the role's store kept, whose stored notice queued copy 1, and whose copy 1 settled in
// turn on the answer that the store keeps it. A second stored notice then ends the first send's
// stored copy, naming the count of copies 0, whose copy was queued before. That spent mark says a
// copy was queued once, not that a row holds the end now, and none does: the end is queued again,
// and the session that next holds the role takes it.
func TestAStoredNoticeOfACountCopiedBeforeQueuesTheEndAgainWhereNoRowHoldsIt(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedBoundRig(t)
	sent := rig.settleAsStored()
	rig.stored(listenerwire.ReasonExpired, sent)
	copied := rig.onlyCopy("after the first stored notice", 1)
	if copied.due.After(rig.clock) {
		rig.clock = copied.due
	}
	rig.publisher.answerWith(storedAnswer)
	rig.run("when the role's store keeps copy 1")
	rig.publisher.answerWith(nil)
	if rows := rig.noticeRows(); rows != 0 {
		t.Fatalf("after the store kept copy 1 the outbox holds %d notice rows, want it finished:\n%s", rows, rig.logs.String())
	}
	// Intake takes a stored notice once under its id, which the rig builds from its reason, so the
	// second stored notice of the same send names another reason.
	rig.stored(listenerwire.ReasonRecipientRefused, sent)
	again := rig.onlyCopy("after the second stored notice", 1)
	rig.wantTakenOnce("once a session takes the role", again.due)
	rig.wantLine("after the second stored notice", taskEndRequeuedLine, 1)
	rig.wantLine("after both stored notices", taskEndCopiedLine, 2)
}

// TestANoticeBehindATaskEndTheListenerRefusesGoesOn holds two task ends of one architect, the first
// of which the listener refuses for good, as too large. The first attempt that does not deliver it
// frees its close, and from then on it holds nothing: the later end is not kept waiting behind it,
// and a session takes the later end while the first stays queued.
func TestANoticeBehindATaskEndTheListenerRefusesGoesOn(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedBoundRig(t)
	const otherMark = taskFinishedBoundIssue + "/done/other/run-other"
	later := rig.queue(mustOutboxRow(t, taskFinishedBoundIssue, record.Notice{
		Kind: record.TaskFinishedNotice, Role: claim.RoleArchitect, Reason: "Task other of " + taskFinishedBoundIssue + " is done.",
		TaskFinished: &record.NoticeTaskFinished{Task: "other", Generation: 1, Ended: "done", Mark: otherMark}}, rig.clock))
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := rig.records.MarkProcessed(ctx, tx, "dispatch-task-finished", otherMark)
		return err
	}); err != nil {
		t.Fatalf("spend the mark of the later end: %v", err)
	}
	var taken []string
	rig.publisher.answerWith(func() (notify.Published, error) {
		// lapsed answers under the publisher's lock, the send it carried recorded last.
		notice, _ := rig.publisher.offered[len(rig.publisher.offered)-1].payload.(record.Notice)
		if notice.TaskFinished != nil && notice.TaskFinished.Task == "work" {
			return notify.Published{}, fmt.Errorf("publish notice: listener returned 413 Request Entity Too Large: %w: %w", notify.ErrPublishRefused,
				notify.ErrMessageRefused{Status: 413, Message: "too_large"})
		}
		if notice.TaskFinished != nil {
			taken = append(taken, notice.TaskFinished.Task)
		}
		return notify.Published{}, nil
	})
	for run := 1; run <= 4 && !slices.Contains(taken, "other"); run++ {
		rig.run(fmt.Sprintf("run %d", run))
		var due time.Time
		if err := rig.pool.QueryRow(t.Context(), `select min(next_at) from outbox where kind = $1`, string(record.OutboxKindNotice)).Scan(&due); err != nil {
			t.Fatalf("read when the next notice falls due: %v", err)
		}
		if due.After(rig.clock) {
			rig.clock = due.UTC()
		}
	}
	rig.publisher.answerWith(nil)
	if !slices.Equal(taken, []string{"other"}) {
		t.Fatalf("sessions took the ends %q, want the later end once while the refused one waits:\n%s", taken, rig.logs.String())
	}
	if rows := outboxRowsOfKind(t, rig.pool, taskFinishedBoundIssue, record.OutboxKindNotice); rows != 1 {
		t.Fatalf("the outbox holds %d notice rows, want the refused end alone", rows)
	}
	var left int64
	if err := rig.pool.QueryRow(t.Context(), `select id from outbox where kind = $1`, string(record.OutboxKindNotice)).Scan(&left); err != nil || left != rig.notice || left == later {
		t.Fatalf("the notice row left is %d (%v), want the refused end %d", left, err, rig.notice)
	}
}

// TestACopyQueuedBeforeItsEndIsFreedHoldsTheCloseNoMore holds a task end whose holder does not
// answer, and a copy of it that a stored notice of the listener queued beside its row: the stored
// notice came while the row's first attempt held it, so the row held nothing of the end then, and
// that attempt kept the row queued on the holder's answer. The bound frees the close the end holds,
// and with it the hold of every row of the end: the copy queued before the free holds the teardowns
// no more, and the end is posted once.
func TestACopyQueuedBeforeItsEndIsFreedHoldsTheCloseNoMore(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedBoundRig(t)
	first := rig.clock
	rig.runWhileStoredNoticeEndsItsSend("while the architect's holder is unresponsive", listenerwire.ReasonExpired)
	if rows := rig.noticeRows(); rows != 2 {
		t.Fatalf("after the stored notice the outbox holds %d notice rows, want the end's row and its copy beside it: the case's premise:\n%s", rows, rig.outboxRows())
	}
	if copied := rig.onlyCopy("after the stored notice", 1); copied.freed == "true" {
		t.Fatalf("the copy queued before the bound is marked closeFreed=%q, want it holding the close: the case's premise", copied.freed)
	}
	rig.clock = first.Add(taskFinishedUndeliveredAge)
	rig.run("at the bound")
	if copied := rig.onlyCopy("at the bound", 1); copied.freed != "true" {
		t.Fatalf("at the bound the copy queued before it is marked closeFreed=%q, want true: its end's close is freed", copied.freed)
	}
	if !rig.closeIsDue() {
		t.Fatalf("at the bound the teardowns of %s are held, want the close of every row of the end freed:\n%s", taskFinishedBoundIssue, rig.outboxRows())
	}
	if posted := rig.comments(); len(posted) != 1 {
		t.Fatalf("at the bound the outbox holds the comments %q, want the end posted once", posted)
	}
}

// closeRaceStore holds one commit of a task end's close open until the test lets it go: the free
// of the close, once it has freed the rows of the end and queued its comment (holdFree), or the
// commit that queues a copy of the end, once it has read the end's freed mark (holdRead).
type closeRaceStore struct {
	record.Store
	holdFree, holdRead atomic.Bool
	held               chan int32
	release            chan struct{}
}

func newCloseRaceStore(records record.Store) *closeRaceStore {
	return &closeRaceStore{Store: records, held: make(chan int32, 1), release: make(chan struct{})}
}

func (s *closeRaceStore) Enqueue(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if err := s.Store.Enqueue(ctx, tx, row); err != nil {
		return err
	}
	if row.Kind == record.OutboxKindDispatchMessage && s.holdFree.CompareAndSwap(true, false) {
		return s.hold(ctx, tx)
	}
	return nil
}

func (s *closeRaceStore) Processed(ctx context.Context, tx pgx.Tx, source, eventID string) (bool, error) {
	marked, err := s.Store.Processed(ctx, tx, source, eventID)
	if err == nil && source == taskEndCloseFreedMarks && s.holdRead.CompareAndSwap(true, false) {
		err = s.hold(ctx, tx)
	}
	return marked, err
}

// hold gives the test the backend of tx and waits until the test lets the commit go on.
func (s *closeRaceStore) hold(ctx context.Context, tx pgx.Tx) error {
	var backend int32
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&backend); err != nil {
		return err
	}
	s.held <- backend
	select {
	case <-s.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// waitsOn reports whether a backend of the database waits on a lock that backend holds.
func (r *taskFinishedBoundRig) waitsOn(ctx context.Context, backend int32) bool {
	var waiting bool
	err := r.pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity where $1::int = any(pg_blocking_pids(pid)))`,
		backend).Scan(&waiting)
	return err == nil && waiting
}

// TestACopyQueuedWhileItsEndsCloseIsFreedHoldsTheCloseNoMore holds a task end whose holder does not
// answer, the free of its close at the bound, and a stored notice of the listener that ends the
// end's send and queues a copy of the end from the bytes first offered, which predate the free, with
// the two commits run at once. The stored notice comes while the attempt at the bound holds the
// end's row, so that row holds nothing of the end (endRowQueued) and the copy is queued, and that
// attempt frees the close on the holder's answer. In one arm the free holds its commit open, after
// it freed the rows of the end and queued its comment, while the stored notice queues the copy; in
// the other the stored notice holds its commit open, after it read the end's freed mark, while the
// free runs. Either way the copy carries the freed close and the teardowns stay free. A copy that
// read the mark before the free committed, and was queued after the free's update read the rows of
// the end, would hold the teardowns once more.
func TestACopyQueuedWhileItsEndsCloseIsFreedHoldsTheCloseNoMore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		copyHolds bool
	}{
		{name: "the free holds its commit while the copy is queued"},
		{name: "the copy holds its commit while the close is freed", copyHolds: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			rig := newTaskFinishedBoundRig(t)
			races := newCloseRaceStore(rig.runner.records)
			rig.runner.records = races
			first := rig.clock
			rig.run("while the architect's holder is unresponsive")
			offered, carried := rig.publisher.lastCarried(t)
			bytes, err := json.Marshal(carried)
			if err != nil {
				t.Fatalf("encode the payload the listener carried: %v", err)
			}
			sent := carriedSend{offered: offered, bytes: bytes}
			if notice := sent.notice(t); notice.TaskFinished == nil || notice.TaskFinished.CloseFreed || notice.TaskFinished.Mark != taskFinishedBoundMark {
				t.Fatalf("the listener carried %s, want the end's mark and no freed close: the case's premise", bytes)
			}
			rig.clock = first.Add(taskFinishedUndeliveredAge)

			ran, applied := make(chan error, 1), make(chan error, 1)
			var runEnded, appliedEnded atomic.Bool
			free := func() {
				err := rig.runner.RunOnce(ctx)
				runEnded.Store(true)
				ran <- err
			}
			stored := func() {
				err := rig.applyStored(listenerwire.ReasonExpired, sent.offered, sent.bytes)
				appliedEnded.Store(true)
				applied <- err
			}
			var holder int32
			otherEnded := &appliedEnded
			if tc.copyHolds {
				// The stored notice comes during the attempt at the bound, while that attempt holds the
				// end's row and before its answer frees the close. The attempt is answered once the
				// stored notice's commit holds.
				races.holdRead.Store(true)
				copyHeld := make(chan struct{})
				started := false
				rig.publisher.answerWith(func() (notify.Published, error) {
					// answers runs under the publisher's lock, the send it carried recorded last.
					topic := rig.publisher.offered[len(rig.publisher.offered)-1].topic
					if !started {
						started = true
						go stored()
						select {
						case <-copyHeld:
						case <-ctx.Done():
						}
					}
					return lapsedHolderAnswer(topic)
				})
				go free()
				holder = testwait.Receive(t, "the copy's commit to hold after it read the freed mark", races.held)
				close(copyHeld)
				otherEnded = &runEnded
			} else {
				races.holdFree.Store(true)
				go free()
				holder = testwait.Receive(t, "the free of the close to hold its commit", races.held)
				go stored()
			}
			testwait.Eventually(t, "the other commit to wait on the one held, or to end", func() bool {
				return otherEnded.Load() || rig.waitsOn(ctx, holder)
			})
			t.Logf("the other commit ended while the first was held: %t", otherEnded.Load())
			close(races.release)
			if err := testwait.Receive(t, "the run at the bound", ran); err != nil {
				t.Fatalf("run the outbox at the bound: %v", err)
			}
			if err := testwait.Receive(t, "the stored notice's commit", applied); err != nil {
				t.Fatalf("apply the stored notice of the send under %s: %v", offered.key, err)
			}

			copied := rig.onlyCopy("after both commits", 1)
			if copied.freed != "true" {
				t.Fatalf("the copy of the task end is marked closeFreed=%q, want true: its end's close was freed beside the commit that queued it:\n%s",
					copied.freed, rig.outboxRows())
			}
			if !rig.closeIsDue() {
				t.Fatalf("after both commits the teardowns of %s are held, want the close of every row of the end freed:\n%s",
					taskFinishedBoundIssue, rig.outboxRows())
			}
			if posted := rig.comments(); len(posted) != 1 {
				t.Fatalf("after both commits the outbox holds the comments %q, want the end posted once", posted)
			}
			rig.wantLine("after both commits", taskFinishedUndeliveredLine, 1)
		})
	}
}

// closeFreedOf reads whether the outbox row id carries a freed close.
func (r *taskFinishedBoundRig) closeFreedOf(id int64) bool {
	r.t.Helper()
	var freed string
	if err := r.pool.QueryRow(context.Background(), `select coalesce(payload->'taskFinished'->>'closeFreed', '') from outbox where id = $1`,
		id).Scan(&freed); err != nil {
		r.t.Fatalf("read whether the row %d carries a freed close: %v", id, err)
	}
	return freed == "true"
}

// TestATaskEndToldAgainAfterTheWayBackIsAFreshEnd holds a task end whose bound freed its close, then
// rolls back over the first-attempt column and forward again. The way back deletes the end's row,
// unspends the mark the end spent when it was queued and, under the same key, the mark that its
// close was freed. The release before runs the teardowns the end freed. The roll-forward tells the
// end again in a row of its own, which spends the end's mark in the commit that queues it, as
// task_finished.go does. That row is a fresh end: it holds the teardowns queued after it, a copy
// that a stored notice of its send queues, while its first attempt holds the row, carries the close
// the row carries, and the bound frees the close again, once, with a comment of its own. A freed
// mark that outlived the way back would give that copy a freed close its row does not have.
func TestATaskEndToldAgainAfterTheWayBackIsAFreshEnd(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newTaskFinishedBoundRig(t)
	first := rig.clock
	rig.run("while the architect's holder is unresponsive")
	rig.clock = first.Add(taskFinishedUndeliveredAge)
	rig.run("at the bound")
	rig.wantFreed("at the bound", taskFinishedUndeliveredAge, first)
	spent := func(source string) bool {
		t.Helper()
		marked, err := store.ReadOnly(ctx, rig.pool, "read a mark of the end", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			return rig.records.Processed(ctx, tx, source, taskFinishedBoundMark)
		})
		if err != nil {
			t.Fatalf("read the %s mark %s: %v", source, taskFinishedBoundMark, err)
		}
		return marked
	}
	if !spent(taskEndCloseFreedMarks) || !spent("dispatch-task-finished") {
		t.Fatalf("at the bound the end's freed mark is spent=%t and its own mark spent=%t, want both spent: the case's premise",
			spent(taskEndCloseFreedMarks), spent("dispatch-task-finished"))
	}

	back, err := migrations.WayBack(20261231013533)
	if err != nil {
		t.Fatal(err)
	}
	connection, err := pgx.ConnectConfig(ctx, rig.pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connection.Close(context.Background()) }()
	if _, err := connection.Exec(ctx, back, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	if rows := rig.noticeRows(); rows != 0 || spent("dispatch-task-finished") {
		t.Fatalf("after the way back %d task ends are queued and the end's mark is spent=%t, want the end deleted and its mark unspent",
			rows, spent("dispatch-task-finished"))
	}
	// The release before holds no teardown behind a task end, so it runs the three this end freed.
	if _, err := rig.pool.Exec(ctx, `delete from outbox where id in ($1, $2, $3)`, rig.closing, rig.suspending, rig.ending); err != nil {
		t.Fatalf("run the teardowns of %s as the release before does: %v", taskFinishedBoundIssue, err)
	}
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	if applied, err := rig.pool.PG().Migrate(ctx, all); err != nil || applied != 1 {
		t.Fatalf("roll forward: %d migrations (%v), want the first-attempt migration alone", applied, err)
	}

	// The roll-forward's read tells the end again, as task_finished.go does: a row of its own under
	// the end's mark, and the mark spent in the same commit. The teardowns of the issue queued after
	// it are the close it holds.
	rig.notice = rig.queue(mustOutboxRow(t, taskFinishedBoundIssue, record.Notice{
		Kind: record.TaskFinishedNotice, Role: claim.RoleArchitect, Reason: "Task work of " + taskFinishedBoundIssue + " is done.",
		TaskFinished: &record.NoticeTaskFinished{Task: "work", Generation: 1, Ended: "done", Mark: taskFinishedBoundMark}}, rig.clock))
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := rig.records.MarkProcessed(ctx, tx, "dispatch-task-finished", taskFinishedBoundMark)
		return err
	}); err != nil {
		t.Fatalf("spend the mark of the end told again: %v", err)
	}
	rig.closing = rig.queue(mustOutboxRow(t, taskFinishedBoundIssue, record.LingerClose{Generation: 1}, rig.clock))
	rig.suspending = rig.queue(mustOutboxRow(t, taskFinishedBoundIssue,
		record.IssueSuspend{Tree: taskFinishedBoundIssue, Generation: 1, TreeGeneration: 1}, rig.clock))
	rig.ending = rig.queue(mustOutboxRow(t, taskFinishedBoundIssue,
		record.SuperviseRequest{Op: "end_session", Tree: taskFinishedBoundIssue, Role: claim.RoleArchitect,
			Generation: 1, Reason: taskFinishedBoundIssue + " is done"}, rig.clock))
	if rig.closeIsDue() {
		t.Fatalf("after the roll-forward the teardowns of %s are due, want the end told again holding the close:\n%s",
			taskFinishedBoundIssue, rig.outboxRows())
	}

	again := rig.clock
	rig.runWhileStoredNoticeEndsItsSend("at the told-again end's first attempt", listenerwire.ReasonExpired)
	copied := rig.onlyCopy("after a stored notice of the told-again end's send", 1)
	if row := rig.closeFreedOf(rig.notice); (copied.freed == "true") != row {
		t.Fatalf("the copy of the end told again is marked closeFreed=%q and its row carries a freed close=%t, want them alike: the way back made it a fresh end:\n%s",
			copied.freed, row, rig.outboxRows())
	}
	if spent(taskEndCloseFreedMarks) || rig.closeIsDue() {
		t.Fatalf("before its bound the end told again has its freed mark spent=%t and the teardowns of %s due=%t, want the mark unspent and the close held",
			spent(taskEndCloseFreedMarks), taskFinishedBoundIssue, rig.closeIsDue())
	}

	rig.clock = again.Add(taskFinishedUndeliveredAge)
	rig.run("at the told-again end's bound")
	if !rig.closeIsDue() {
		t.Fatalf("at the told-again end's bound the teardowns of %s are held, want the close freed again:\n%s", taskFinishedBoundIssue, rig.outboxRows())
	}
	if copied := rig.onlyCopy("at the told-again end's bound", 1); copied.freed != "true" || !rig.closeFreedOf(rig.notice) {
		t.Fatalf("at the told-again end's bound its copy is marked closeFreed=%q and its row freed=%t, want both freed", copied.freed, rig.closeFreedOf(rig.notice))
	}
	if posted := rig.comments(); len(posted) != 2 {
		t.Fatalf("after the told-again end's bound the outbox holds the comments %q, want one for each bound that freed the close", posted)
	}
}

// TestATaskEndGoesToTheArchitectOfThePlanThatHoldsTheTask routes the end of a task of a nested
// issue's own plan. The architect of that plan launched the task, so it is told while it runs, not
// the root's; where it does not run, the walk reaches the root's architect. In a tree of three
// levels, the walk from the leaf whose plan holds the task goes up one parent at a time: where the
// leaf's architect does not run, the middle issue's architect is told while it runs, even where the
// root's runs too, and the root's is told only where no architect below it runs. A walk that went
// from the plan's issue straight to the root would pass over the middle issue's architect, the
// nearest above the plan, while it runs.
func TestATaskEndGoesToTheArchitectOfThePlanThatHoldsTheTask(t *testing.T) {
	t.Parallel()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	root := record.Issue{Key: "LEGION-1", Tree: "LEGION-1"}
	middle := record.Issue{Key: "LEGION-2", Tree: "LEGION-1", Parent: new("LEGION-1")}
	leaf := record.Issue{Key: "LEGION-3", Tree: "LEGION-1", Parent: new("LEGION-2")}
	twoLevels := record.TreeByKey([]record.Issue{root, middle})
	threeLevels := record.TreeByKey([]record.Issue{root, middle, leaf})
	architectOf := func(issue record.Issue) claim.Token {
		token, err := claim.NewToken(project, issue.Key, claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	ofRoot, ofMiddle, ofLeaf := architectOf(root), architectOf(middle), architectOf(leaf)
	for _, tc := range []struct {
		name  string
		tree  map[string]record.Issue
		issue record.Issue
		runs  []claim.Token
		want  claim.Token
	}{
		{name: "the nested issue's architect runs", tree: twoLevels, issue: middle, runs: []claim.Token{ofMiddle}, want: ofMiddle},
		{name: "the nested issue's architect does not run", tree: twoLevels, issue: middle, want: ofRoot},
		{name: "the leaf's architect runs, and those above it too", tree: threeLevels, issue: leaf,
			runs: []claim.Token{ofLeaf, ofMiddle, ofRoot}, want: ofLeaf},
		{name: "the leaf's architect does not run and the middle's runs", tree: threeLevels, issue: leaf,
			runs: []claim.Token{ofMiddle}, want: ofMiddle},
		{name: "the leaf's architect does not run and the middle's and the root's run", tree: threeLevels, issue: leaf,
			runs: []claim.Token{ofMiddle, ofRoot}, want: ofMiddle},
		{name: "no architect of the three levels runs", tree: threeLevels, issue: leaf, want: ofRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			notice := record.Notice{Kind: record.TaskFinishedNotice, Role: claim.RoleArchitect, Reason: "Task work of " + tc.issue.Key + " is done.",
				TaskFinished: &record.NoticeTaskFinished{Task: "work", Generation: 1, Ended: "done", Mark: tc.issue.Key + "/done/work/run-work"}}
			got, err := noticeArchitect(project, tc.tree, tc.issue, notice, func(token claim.Token) bool { return slices.Contains(tc.runs, token) })
			if err != nil || got != tc.want {
				t.Fatalf("the end of a task of %s, where the architects %q run, goes to %q (%v), want %q", tc.issue.Key, tc.runs, got, err, tc.want)
			}
		})
	}
}
