package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (rig *directPostRig) promisedPost(t *testing.T) string {
	t.Helper()
	post := rig.post(t, "v1", directSession, directText("A Send S promises a receipt for"))
	took := rig.take(t, "v2", post, 1, directSession, promised)
	if took.Code != http.StatusOK || receiptOf(decodeBody[receiptAttempt](t, took)) != "pending" {
		t.Fatalf("a take that promises a receipt: status=%d body=%s, want 200 with write_receipt pending", took.Code, took.Body.String())
	}
	return post
}

func (rig *directPostRig) receiptDatedBack(t *testing.T, post, age string) {
	t.Helper()
	tag, err := rig.database.Pool.Exec(context.Background(), `
		update comment_deliveries
		set write_receipt_at = now() - $2::interval,
		    write_receipt_promised_at = least(write_receipt_promised_at, now() - $2::interval)
		where comment_id = $1 and attempt = 1 and write_receipt is not null
	`, post, age)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("date the receipt of %s %s back: %v, %d rows", post, age, err, tag.RowsAffected())
	}
}

func (rig *directPostRig) settleReceipts(t *testing.T) {
	t.Helper()
	if err := rig.served.settleOwedDeliveries(context.Background()); err != nil {
		t.Fatalf("settle owed deliveries: %v", err)
	}
}

func (rig *directPostRig) reportReceipt(t *testing.T, version, post, state, session string) *httptest.ResponseRecorder {
	t.Helper()
	return bearerRequest(t, rig.handler, http.MethodPut, fmt.Sprintf("/api/%s/comments/%s/deliveries/1/state", version, post),
		map[string]any{"state": state, "actor": sessionActorOf(session)})
}

func (rig *directPostRig) receiptEvents(t *testing.T, post string) string {
	t.Helper()
	receipts := []string{}
	for _, event := range commentEvents(t, rig.database, "comment.written", post) {
		receipts = append(receipts, fmt.Sprint(event.payload["write_receipt"]))
	}
	return fmt.Sprint(receipts)
}

// A promise an hour old stays pending while the listener answers its session running or
// unresponsive, or cannot be asked: the session may still send its receipt. The same pass settles
// it once the listener holds no entry of the session, which shows the pass reached the promise.
func TestAPromiseStaysPendingWhileItsSessionMayStillAnswer(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	post := rig.promisedPost(t)
	rig.receiptDatedBack(t, post, "1 hour")
	for _, answer := range []struct{ name, registry string }{
		{"running", ""}, {"unresponsive", readAsBeforeUnresponsive}, {"down", readAsBeforeUnreadable},
	} {
		rig.listener.answerRegistry(directSession, answer.registry)
		rig.settleReceipts(t)
		if got := rig.readAttempt(t, post); receiptOf(got) != "pending" {
			t.Fatalf("with the listener answering S %s the promise reads %s, want pending", answer.name, receiptOf(got))
		}
	}
	if events := rig.receiptEvents(t, post); events != "[]" {
		t.Fatalf("comment.written events = %s, want none while S may answer", events)
	}
	rig.listener.answerRegistry(directSession, readAsBeforeGone)
	rig.settleReceipts(t)
	if got := rig.readAttempt(t, post); receiptOf(got) != "unconfirmed" {
		t.Fatalf("with the listener holding no entry of S the promise reads %s, want unconfirmed", receiptOf(got))
	}
}

// A promise younger than five minutes stays pending though its session is gone: the session may
// have saved the row and its receipt still be on its way. Past the five minutes the same pass
// settles it.
func TestAPromiseInsideTheGraceStaysPendingThoughItsSessionIsGone(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	post := rig.promisedPost(t)
	rig.listener.answerRegistry(directSession, readAsBeforeEnded)
	for _, age := range []string{"0 seconds", "4 minutes"} {
		rig.receiptDatedBack(t, post, age)
		rig.settleReceipts(t)
		if got := rig.readAttempt(t, post); receiptOf(got) != "pending" {
			t.Fatalf("a promise %s old of a gone session reads %s, want pending", age, receiptOf(got))
		}
	}
	rig.receiptDatedBack(t, post, "6 minutes")
	rig.settleReceipts(t)
	if got := rig.readAttempt(t, post); receiptOf(got) != "unconfirmed" {
		t.Fatalf("a promise 6 minutes old of a gone session reads %s, want unconfirmed", receiptOf(got))
	}
}

// A promise of a gone session reads unconfirmed once five minutes have passed: the session may
// have saved the row and ended before its receipt was stored, so unconfirmed never says the post
// is not in its conversation. Dispatch appends one comment.written of it, as its own, in the
// conversation; the pass reads the open promises a page at a time, and a second pass writes
// nothing.
func TestAPromiseOfAGoneSessionPastTheGraceReadsUnconfirmed(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	rig.served.sweepBatch = 1
	posts := []string{rig.promisedPost(t), rig.promisedPost(t)}
	for _, post := range posts {
		rig.receiptDatedBack(t, post, "1 hour")
	}
	rig.listener.answerRegistry(directSession, readAsBeforeEnded)
	rig.settleReceipts(t)
	for _, post := range posts {
		got := rig.readAttempt(t, post)
		if receiptOf(got) != "unconfirmed" || got.WriteReceiptAt == nil || got.AcceptedAt == nil || !got.WriteReceiptAt.After(*got.AcceptedAt) {
			t.Fatalf("alice reads the promise of %s as %+v, want unconfirmed at a time after the take", post, got)
		}
		events := commentEvents(t, rig.database, "comment.written", post)
		if len(events) != 1 {
			t.Fatalf("comment.written events of %s = %+v, want one", post, events)
		}
		if event := events[0]; event.actorKind != "system" || event.actorID != writeReceiptSettleActor.ID || event.issue != nil ||
			event.payload["write_receipt"] != "unconfirmed" || event.payload["session_id"] != directSession ||
			event.payload["target"] != "session:"+directSession || event.payload["direct_session_id"] != directSession ||
			event.payload["attempt"] != float64(1) || event.payload["write_receipt_at"] == nil {
			t.Fatalf("comment.written of %s = %+v, want Dispatch's unconfirmed of attempt 1 of S, in S's conversation", post, event)
		}
	}
	rig.settleReceipts(t)
	for _, post := range posts {
		if events := rig.receiptEvents(t, post); events != "[unconfirmed]" {
			t.Fatalf("after a second pass the comment.written events of %s = %s, want the one unconfirmed", post, events)
		}
	}
}

// A session the listener answers gone can start again while the pass is at work, and begin to
// report on its conversation. The pass asks the listener again before it settles each promise, so a
// promise it reaches after the session came back stays pending, on a later page or on the same one.
// The pass reads the promises of one session in the order of their comment ids.
func TestAPromiseOfASessionThatCameBackDuringThePassStaysPending(t *testing.T) {
	t.Parallel()
	for _, batch := range []int{1, deliverySweepBatch} {
		t.Run(fmt.Sprintf("a page of %d", batch), func(t *testing.T) {
			t.Parallel()
			rig := newDirectPostRig(t)
			rig.served.sweepBatch = batch
			posts := []string{rig.promisedPost(t), rig.promisedPost(t)}
			slices.Sort(posts)
			for _, post := range posts {
				rig.receiptDatedBack(t, post, "1 hour")
			}
			rig.listener.answerNextReads(directSession, readAsBeforeEnded)
			if err := rig.served.settleCommentReceipts(context.Background()); err != nil {
				t.Fatalf("settle the write receipts: %v", err)
			}
			if got := receiptOf(rig.readAttempt(t, posts[0])); got != "unconfirmed" {
				t.Fatalf("the promise the pass reached while S was gone reads %s, want unconfirmed", got)
			}
			if got := receiptOf(rig.readAttempt(t, posts[1])); got != "pending" {
				t.Fatalf("the promise the pass reached after S came back reads %s, want pending", got)
			}
			if events := rig.receiptEvents(t, posts[1]); events != "[]" {
				t.Fatalf("comment.written events of the promise reached after S came back = %s, want none", events)
			}
		})
	}
}

// The settle acts on a gone answer only while it is fresh. The pass notes when it asked the
// listener, and where that answer is older than WriteReceiptSettleLockWait once the settle holds the
// post's lock, the settle asks again there: a session that came back in that time leaves its
// promise pending. Here the listener takes longer than the bound to answer that S is gone, and
// answers that S is running after.
func TestAGoneAnswerOlderThanTheBoundIsAskedAgainBeforeTheSettle(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	post := rig.promisedPost(t)
	rig.receiptDatedBack(t, post, "1 hour")
	rig.listener.answerNextReadAfter(directSession, readAsBeforeEnded, WriteReceiptSettleLockWait+200*time.Millisecond)
	if err := rig.served.settleCommentReceipts(context.Background()); err != nil {
		t.Fatalf("settle the write receipts: %v", err)
	}
	if got := receiptOf(rig.readAttempt(t, post)); got != "pending" {
		t.Fatalf("the promise of S, which came back while the answer that it was gone grew older than %s, reads %s, want pending",
			WriteReceiptSettleLockWait, got)
	}
	if events := rig.receiptEvents(t, post); events != "[]" {
		t.Fatalf("comment.written events = %s, want none", events)
	}
}

// The session's own report that the post is not in its conversation reads not_written. Only the
// session that took the attempt reports it, and it only goes forward: a written report after it
// answers not_written as stored and writes nothing, and no settling pass replaces it.
func TestTheSessionsNotWrittenReportReadsNotWritten(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	post := rig.promisedPost(t)

	refused := rig.reportReceipt(t, "v2", post, "not_written", strangerSession)
	if refused.Code != http.StatusForbidden || refusalCode(refused.Body.Bytes()) != "ACCEPT_FORBIDDEN" {
		t.Fatalf("not_written from T: status=%d body=%s, want 403 ACCEPT_FORBIDDEN", refused.Code, refused.Body.String())
	}
	reported := rig.reportReceipt(t, "v2", post, "not_written", directSession)
	if reported.Code != http.StatusOK {
		t.Fatalf("S's not_written report: status=%d body=%s, want 200", reported.Code, reported.Body.String())
	}
	stored := decodeBody[receiptAttempt](t, reported)
	if receiptOf(stored) != "not_written" || stored.WriteReceiptAt == nil {
		t.Fatalf("S's not_written report answered %+v, want not_written with its time", stored)
	}
	events := commentEvents(t, rig.database, "comment.written", post)
	if len(events) != 1 || events[0].payload["write_receipt"] != "not_written" || events[0].actorID != directSession {
		t.Fatalf("comment.written events = %+v, want S's one not_written", events)
	}

	later := rig.reportReceipt(t, "v1", post, "written", directSession)
	if got := decodeBody[receiptAttempt](t, later); later.Code != http.StatusOK || receiptOf(got) != "not_written" ||
		got.WriteReceiptAt == nil || !got.WriteReceiptAt.Equal(*stored.WriteReceiptAt) {
		t.Fatalf("a written report after not_written: status=%d body=%s, want 200 not_written at %v", later.Code, later.Body.String(), stored.WriteReceiptAt)
	}
	rig.listener.answerRegistry(directSession, readAsBeforeEnded)
	rig.receiptDatedBack(t, post, "1 hour")
	rig.settleReceipts(t)
	if got := rig.readAttempt(t, post); receiptOf(got) != "not_written" {
		t.Fatalf("alice reads the post as %s, want not_written", receiptOf(got))
	}
	if events := rig.receiptEvents(t, post); events != "[not_written]" {
		t.Fatalf("comment.written events = %s, want the one not_written", events)
	}
}

// A session that saved the row and ended before its receipt was stored sends the receipt when it
// starts again, after Dispatch settled the promise unconfirmed: the receipt still moves it forward
// to written, and a later pass leaves it so.
func TestAReceiptAfterTheSettleMovesTheUnconfirmedPromiseToWritten(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	post := rig.promisedPost(t)
	rig.receiptDatedBack(t, post, "1 hour")
	rig.listener.answerRegistry(directSession, readAsBeforeEnded)
	rig.settleReceipts(t)
	settled := rig.readAttempt(t, post)
	if receiptOf(settled) != "unconfirmed" {
		t.Fatalf("the promise of a gone session reads %s, want unconfirmed", receiptOf(settled))
	}

	rig.listener.answerRegistry(directSession, "")
	reported := rig.reportReceipt(t, "v2", post, "written", directSession)
	if got := decodeBody[receiptAttempt](t, reported); reported.Code != http.StatusOK || receiptOf(got) != "written" ||
		got.WriteReceiptAt == nil || got.WriteReceiptAt.Before(*settled.WriteReceiptAt) {
		t.Fatalf("S's receipt after the settle: status=%d body=%s, want 200 written at or after %v", reported.Code, reported.Body.String(), settled.WriteReceiptAt)
	}
	rig.listener.answerRegistry(directSession, readAsBeforeEnded)
	rig.settleReceipts(t)
	if got := rig.readAttempt(t, post); receiptOf(got) != "written" {
		t.Fatalf("alice reads the post as %s, want written", receiptOf(got))
	}
	if events := rig.receiptEvents(t, post); events != "[unconfirmed written]" {
		t.Fatalf("comment.written events = %s, want unconfirmed then written", events)
	}
}

// The session's own report after Dispatch settled its promise unconfirmed replaces unconfirmed,
// whichever it says, at either version of the route: written and not_written both go forward from
// unconfirmed, and the database lets both through.
func TestTheSessionsReportAfterTheSettleReplacesUnconfirmedEitherWay(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	type report struct{ version, state, post string }
	reports := []report{{"v1", "written", ""}, {"v1", "not_written", ""}, {"v2", "written", ""}, {"v2", "not_written", ""}}
	for i := range reports {
		reports[i].post = rig.promisedPost(t)
		rig.receiptDatedBack(t, reports[i].post, "1 hour")
	}
	rig.listener.answerRegistry(directSession, readAsBeforeEnded)
	rig.settleReceipts(t)
	rig.listener.answerRegistry(directSession, "")
	for _, sent := range reports {
		settled := rig.readAttempt(t, sent.post)
		if receiptOf(settled) != "unconfirmed" {
			t.Fatalf("before S's %s report at %s the promise reads %s, want unconfirmed", sent.state, sent.version, receiptOf(settled))
		}
		reported := rig.reportReceipt(t, sent.version, sent.post, sent.state, directSession)
		if got := decodeBody[receiptAttempt](t, reported); reported.Code != http.StatusOK || receiptOf(got) != sent.state ||
			got.WriteReceiptAt == nil || got.WriteReceiptAt.Before(*settled.WriteReceiptAt) {
			t.Fatalf("S's %s report at %s after the settle: status=%d body=%s, want 200 %s at or after %v",
				sent.state, sent.version, reported.Code, reported.Body.String(), sent.state, settled.WriteReceiptAt)
		}
		if got := receiptOf(rig.readAttempt(t, sent.post)); got != sent.state {
			t.Fatalf("after S's %s report at %s alice reads the post as %s", sent.state, sent.version, got)
		}
		if events, want := rig.receiptEvents(t, sent.post), "[unconfirmed "+sent.state+"]"; events != want {
			t.Fatalf("after S's %s report at %s the comment.written events = %s, want %s", sent.state, sent.version, events, want)
		}
	}
}

func releaseBeforeReceiptStep(proposed string) string {
	rank := func(value string) string {
		return "(case " + value + " when 'pending' then 1 when 'written' then 2 else 0 end)"
	}
	advances := "(" + rank("("+proposed+")::text") + " > " + rank("write_receipt") + ")"
	return "write_receipt = case when " + advances + " then (" + proposed + ")::text else write_receipt end, " +
		"write_receipt_at = case when " + advances + " then now() else write_receipt_at end"
}

// The release before this one serves beside it during a roll, and its step of a receipt
// (releaseBeforeReceiptStep, its model.WriteReceiptStepSQL) ranks pending 1, written 2 and every
// other value 0. Its receipt route passes over a stored written alone, so its written report would
// replace a not_written. The database refuses each move of that step that takes a receipt back,
// its written report over not_written and its promising take over unconfirmed, and the receipt
// stays as stored. Its written report over unconfirmed goes forward under both rankings and stands.
func TestTheReleaseBeforeMovesNoReceiptBack(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	ctx := context.Background()
	notWritten := rig.promisedPost(t)
	if reported := rig.reportReceipt(t, "v2", notWritten, "not_written", directSession); reported.Code != http.StatusOK {
		t.Fatalf("S's not_written report: status=%d body=%s, want 200", reported.Code, reported.Body.String())
	}
	unconfirmed := []string{rig.promisedPost(t), rig.promisedPost(t)}
	for _, post := range unconfirmed {
		rig.receiptDatedBack(t, post, "1 hour")
	}
	rig.listener.answerRegistry(directSession, readAsBeforeEnded)
	rig.settleReceipts(t)

	for _, refused := range []struct{ name, post, proposed, stored string }{
		{"its written report over not_written", notWritten, "'written'", "not_written"},
		{"its promising take over unconfirmed", unconfirmed[0], "case when true then 'pending' end", "unconfirmed"},
	} {
		before := rig.readAttempt(t, refused.post)
		if receiptOf(before) != refused.stored {
			t.Fatalf("before %s the receipt reads %s, want %s", refused.name, receiptOf(before), refused.stored)
		}
		_, err := rig.database.Pool.Exec(ctx, `update comment_deliveries set `+releaseBeforeReceiptStep(refused.proposed)+`
			where comment_id = $1 and attempt = 1`, refused.post)
		if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.CheckViolation {
			t.Fatalf("%s: %v, want the database's check_violation", refused.name, err)
		}
		after := rig.readAttempt(t, refused.post)
		if receiptOf(after) != refused.stored || after.WriteReceiptAt == nil || !after.WriteReceiptAt.Equal(*before.WriteReceiptAt) {
			t.Fatalf("after %s the receipt reads %+v, want %s at %v", refused.name, after, refused.stored, before.WriteReceiptAt)
		}
	}
	if _, err := rig.database.Pool.Exec(ctx, `update comment_deliveries set `+releaseBeforeReceiptStep("'written'")+`
		where comment_id = $1 and attempt = 1`, unconfirmed[1]); err != nil {
		t.Fatalf("the written report of the release before over unconfirmed: %v", err)
	}
	if got := receiptOf(rig.readAttempt(t, unconfirmed[1])); got != "written" {
		t.Fatalf("after the written report of the release before the receipt reads %s, want written", got)
	}
}

// A settle locks the post before it updates the attempt and appends its event, and an edit, a
// delete or a receipt of the post waits for that lock. So the settle waits no more than half a
// second for any other lock, in a sweep pass of a minute as with no cutoff: where another
// transaction holds the attempt, the settle gives up with a lock timeout and lets the post go, the
// pass goes on, and the promise stays pending until a later pass settles it.
func TestASettleThatMeetsALockedAttemptLetsThePostGoSoon(t *testing.T) {
	t.Parallel()
	for _, pass := range []struct {
		name   string
		cutoff bool
	}{{"in a sweep pass of a minute", true}, {"with no cutoff", false}} {
		t.Run(pass.name, func(t *testing.T) {
			t.Parallel()
			passContext := func() context.Context {
				if !pass.cutoff {
					return t.Context()
				}
				ctx, stop := withSweepCutoff(t.Context(), clock.Real(), MaintenanceSweepInterval)
				t.Cleanup(stop)
				return ctx
			}
			rig := newDirectPostRig(t)
			post := rig.promisedPost(t)
			rig.receiptDatedBack(t, post, "1 hour")
			rig.listener.answerRegistry(directSession, readAsBeforeEnded)
			holder, err := rig.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin the transaction that holds the attempt: %v", err)
			}
			release := sync.OnceFunc(func() { _ = holder.Rollback(context.Background()) })
			t.Cleanup(release)
			if _, err := holder.Exec(t.Context(), `select 1 from comment_deliveries where comment_id = $1 for update`, post); err != nil {
				t.Fatalf("lock the attempt: %v", err)
			}
			within := func(what string, call func() error) error {
				t.Helper()
				answered := make(chan error, 1)
				go func() { answered <- call() }()
				err, ok := testwait.Within(answered, 10*time.Second)
				if !ok {
					release()
					<-answered
					t.Fatalf("%s held S's post 10 seconds behind the locked attempt, want it to let the post go within half a second", what)
				}
				return err
			}

			err = within("the settle", func() error {
				_, err := rig.served.settleCommentReceipt(passContext(), openWriteReceipt{
					commentID: post, target: "session:" + directSession, attempt: 1, sessionID: directSession,
				}, time.Now())
				return err
			})
			if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.LockNotAvailable {
				t.Fatalf("the settle behind the locked attempt answered %v, want a lock timeout (55P03)", err)
			}
			if err := within("the pass", func() error { return rig.served.settleCommentReceipts(passContext()) }); err != nil {
				t.Fatalf("the pass behind the locked attempt: %v", err)
			}
			if got := receiptOf(rig.readAttempt(t, post)); got != "pending" {
				t.Fatalf("behind the locked attempt the promise reads %s, want pending", got)
			}
			release()
			if err := rig.served.settleCommentReceipts(passContext()); err != nil {
				t.Fatalf("the pass once the attempt is free: %v", err)
			}
			if got := receiptOf(rig.readAttempt(t, post)); got != "unconfirmed" {
				t.Fatalf("once the attempt is free the promise reads %s, want unconfirmed", got)
			}
		})
	}
}
