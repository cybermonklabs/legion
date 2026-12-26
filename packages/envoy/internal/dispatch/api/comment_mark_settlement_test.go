package api

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const frozenCommentListMark = `select comment_list_mark($1::text, $2::uuid, $3::uuid)`

func markInTransaction(t *testing.T, tx pgx.Tx, issue, comment string) {
	t.Helper()
	if _, err := tx.Exec(testwait.Context(t), frozenCommentListMark, issue, nil, comment); err != nil {
		t.Fatalf("the old build's comment_list_mark for %s: %v", issue, err)
	}
}

func markReading(t *testing.T, q frozenRunner, issue, comment string) (int64, int64) {
	t.Helper()
	var watermark, mark int64
	if err := q.QueryRow(testwait.Context(t), `select coalesce((select seq from comment_watermarks where issue_key = $1), 0),
		coalesce((select seq from comment_list_marks where issue_key = $1 and comment_id = $2), 0)`, issue, comment).Scan(&watermark, &mark); err != nil {
		t.Fatalf("read the watermark and exact comment mark: %v", err)
	}
	return watermark, mark
}

func TestTheOldCommentMarkSQLTakesNoWatermarkLockBeforeCommit(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "MARKSOURCE", "An old build's block-only mark", "A spec.")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "The comment a block-only write marks."}, "alice")
	before, beforeMark := markReading(t, database.Pool, issue.Key, comment.ID)
	write := beginRowTx(t, database)
	markInTransaction(t, write, issue.Key, comment.ID)
	probe := beginRowTx(t, database)
	if _, err := probe.Exec(testwait.Context(t), `select 1 from comment_watermarks where issue_key = $1 for update nowait`, issue.Key); err != nil {
		t.Errorf("the old SELECT comment_list_mark caller took a watermark lock during source work: %v", err)
	}
	if err := probe.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	if current, currentMark := markReading(t, database.Pool, issue.Key, comment.ID); current != before || currentMark != beforeMark {
		t.Fatalf("the uncommitted mark published (%d,%d), want (%d,%d)", current, currentMark, before, beforeMark)
	}
	commitTx(t, write, "the old build's block-only mark with no source-row write or event")
	if after, afterMark := markReading(t, database.Pool, issue.Key, comment.ID); after <= before || afterMark <= beforeMark || after != afterMark {
		t.Fatalf("the block-only commit left watermark/mark (%d,%d), want both advanced from (%d,%d) together", after, afterMark, before, beforeMark)
	}
}

func TestRepeatedImmediateOldCommentMarksInvalidateEveryStatementAndRollback(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "MARKIMM", "Each immediate statement invalidates", "A spec.")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "A repeatedly changed comment."}, "alice")
	write := beginRowTx(t, database)
	immediately(t, write)
	before, beforeMark := markReading(t, write, issue.Key, comment.ID)
	for statement := range 3 {
		markInTransaction(t, write, issue.Key, comment.ID)
		after, afterMark := markReading(t, write, issue.Key, comment.ID)
		if after <= before || afterMark <= beforeMark || after != afterMark {
			t.Fatalf("immediate statement %d left watermark/mark (%d,%d), want both past (%d,%d)", statement, after, afterMark, before, beforeMark)
		}
		before, beforeMark = after, afterMark
	}
	execNamed(t, write, "save the immediately settled watermark", `savepoint mark_write`)
	markInTransaction(t, write, issue.Key, comment.ID)
	execNamed(t, write, "undo one immediate mark", `rollback to mark_write`)
	if after, afterMark := markReading(t, write, issue.Key, comment.ID); after != before || afterMark != beforeMark {
		t.Fatalf("savepoint rollback left watermark/mark (%d,%d), want (%d,%d)", after, afterMark, before, beforeMark)
	}
	markInTransaction(t, write, issue.Key, comment.ID)
	last, lastMark := markReading(t, write, issue.Key, comment.ID)
	if last <= before || lastMark <= beforeMark {
		t.Fatalf("the statement after rollback was suppressed: watermark/mark (%d,%d), previously (%d,%d)", last, lastMark, before, beforeMark)
	}
	commitTx(t, write, "repeated immediate old-build marks")
	if after, afterMark := markReading(t, database.Pool, issue.Key, comment.ID); after != last || afterMark != lastMark {
		t.Fatalf("commit changed the already immediate watermark/mark to (%d,%d), want (%d,%d)", after, afterMark, last, lastMark)
	}
}

func TestOldCommentMarksAcrossOwnersCommitInBothOrders(t *testing.T) {
	t.Parallel()
	for _, reverse := range []bool{false, true} {
		t.Run(map[bool]string{false: "first source writer commits first", true: "second source writer commits first"}[reverse], func(t *testing.T) {
			t.Parallel()
			_, handler, database, served := browserDocumentServer(t)
			one := createInteractionIssue(t, handler, "MARKORDA", "The first owner", "A spec.")
			two := createInteractionIssue(t, handler, "MARKORDB", "The second owner", "A spec.")
			firstComment := createThreadComment(t, handler, one.Key, map[string]any{"body": "First owner comment."}, "alice")
			secondComment := createThreadComment(t, handler, two.Key, map[string]any{"body": "Second owner comment."}, "alice")
			beforeOne := commentWatermark(t, database, one.Key)
			beforeTwo := commentWatermark(t, database, two.Key)
			etagOne := commentListValidator(t, handler, commentListOf(one.Key), "first owner's validator")
			etagTwo := commentListValidator(t, handler, commentListOf(two.Key), "second owner's validator")
			forward := func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, frozenCommentListMark, one.Key, nil, firstComment.ID); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, frozenCommentListMark, two.Key, nil, secondComment.ID)
				return err
			}
			backward := func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, frozenCommentListMark, two.Key, nil, secondComment.ID); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, frozenCommentListMark, one.Key, nil, firstComment.ID)
				return err
			}
			first, second := forward, backward
			if reverse {
				first, second = backward, forward
			}
			holder := holdKeptRow(t, database, "the first owner's watermark", `select 1 from comment_watermarks where issue_key = $1 for update`, one.Key)
			if deadlocks := commitInOppositeOrders(t, database, holder, 0, first, second, nil); deadlocks != 0 {
				t.Fatalf("old-build reverse-owner mark settlements deadlocked %d times", deadlocks)
			}
			for _, owner := range []struct {
				issue, comment string
				before         int64
			}{{one.Key, firstComment.ID, beforeOne}, {two.Key, secondComment.ID, beforeTwo}} {
				watermark, mark := markReading(t, database.Pool, owner.issue, owner.comment)
				if watermark < owner.before+2 || mark != watermark {
					t.Errorf("owner %s after both commits has watermark/mark (%d,%d), want both transactions visible past %d", owner.issue, watermark, mark, owner.before)
				}
			}
			requireMovedValidator(t, handler, commentListOf(one.Key), etagOne, "both overlapping old mark settlements")
			requireMovedValidator(t, handler, commentListOf(two.Key), etagTwo, "both overlapping old mark settlements")
			requirePagedCommentHydrationLive(t, served, issueOwner(one.Key), "both old marks on one")
			requirePagedCommentHydrationLive(t, served, issueOwner(two.Key), "both old marks on two")
		})
	}
}

func TestFrozenCommentMarksAndRealBlockWritersSettleInBothHeldOrders(t *testing.T) {
	t.Parallel()
	for _, writer := range []string{"reindex", "restoration"} {
		for _, blockFirst := range []bool{true, false} {
			t.Run(writer+"/"+map[bool]string{true: "block-writer-first", false: "old-mark-first"}[blockFirst], func(t *testing.T) {
				t.Parallel()
				documents, handler, db, served := browserDocumentServer(t)
				one := createInteractionIssue(t, handler, "MARKBLA", "Block owner", "A spec.\n")
				two := createInteractionIssue(t, handler, "MARKBLB", "Other mark owner", "A spec.\n")
				ask := createPartAsk(t, handler, one.Key, "Ship on Monday?",
					map[string]string{"label": "Yes", "description": "Monday."}, map[string]string{"label": "No", "description": "Later."})
				reply := createThreadComment(t, handler, one.Key, map[string]any{"body": "On the question.", "ask_id": ask.ID, "reply_to_block": "b1"}, "alice")
				other := createThreadComment(t, handler, two.Key, map[string]any{"body": "On the other owner."}, "alice")
				cross := insertCommentAsBase(t, db.Pool, two.Key, nil)
				execNamed(t, db.Pool, "make a historical cross-owner ask-block reply", `update comments set ask_id=$2, replies_to_block='ask/' || $2::uuid::text || '#b1' where id=$1`, cross, ask.ID)
				wantText := "Ship on Monday?"
				if writer == "restoration" {
					answerPartAsk(t, handler, ask, "alice", []string{"Yes"}, "")
					rewordAsAnEarlierRelease(t, db, one.Key, ask, "Ship on Tuesday?",
						[]model.AskOption{{Label: "Tuesday", Description: "Ship it."}, {Label: "No", Description: "Later."}})
					if indexed, err := refs.IndexOwedItemBlocks(testwait.Context(t), db.Pool, refs.OwedItemBlock{Kind: refs.ItemAsk, ID: ask.ID}, testOrigins); err != nil || !indexed {
						t.Fatalf("index reworded decided ask: %t, %v", indexed, err)
					}
				} else {
					execNamed(t, db.Pool, "leave an older block excerpt", `update ask_blocks set excerpt='An older excerpt.' where ask_id=$1 and block_id='b1'`, ask.ID)
					execNamed(t, db.Pool, "owe the real block reconciliation", `update ask_block_state set body_sha256='an older build sum', owed_at=now() where ask_id=$1`, ask.ID)
				}
				beforeOne, beforeReply := markReading(t, db.Pool, one.Key, reply.ID)
				beforeTwo, beforeCross := markReading(t, db.Pool, two.Key, cross)
				_, beforeOther := markReading(t, db.Pool, two.Key, other.ID)
				etagOne := commentListValidator(t, handler, commentListOf(one.Key), "block owner's validator")
				etagTwo := commentListValidator(t, handler, commentListOf(two.Key), "other owner's validator")
				lastOne, lastTwo := issueLastSeq(t, db, one.Key), issueLastSeq(t, db, two.Key)
				holder := holdKeptRow(t, db, "block owner's watermark", `select 1 from comment_watermarks where issue_key=$1 for update`, one.Key)
				oldMarks := func(ctx context.Context, tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, frozenCommentListMark, two.Key, nil, other.ID); err != nil {
						return err
					}
					_, err := tx.Exec(ctx, frozenCommentListMark, one.Key, nil, reply.ID)
					return err
				}
				blockDone := make(chan error, 1)
				blockPID := make(chan uint32, 1)
				startBlock := func() {
					ctx := store.WithBeforeCommit(testwait.Context(t), func(_ context.Context, tx pgx.Tx) error {
						select {
						case blockPID <- tx.Conn().PgConn().PID():
						default:
						}
						return nil
					})
					go func() {
						if writer == "restoration" {
							restored, _, err := documents.RestoreDecidedWordings(ctx)
							if err == nil && restored != 1 {
								err = fmt.Errorf("restored %d asks, want 1", restored)
							}
							blockDone <- err
							return
						}
						indexed, err := refs.IndexOwedItemBlocks(ctx, db.Pool, refs.OwedItemBlock{Kind: refs.ItemAsk, ID: ask.ID}, testOrigins)
						if err == nil && !indexed {
							err = fmt.Errorf("real reindex indexed no ask")
						}
						blockDone <- err
					}()
					pid := testwait.Receive(t, "the real block writer to enter commit", blockPID)
					if err, early := storetest.WaitForQueuedBehind(t, holder, pid, blockDone); early {
						t.Fatalf("real %s ended before held settlement: %v", writer, err)
					}
				}
				var oldDone <-chan error
				if blockFirst {
					startBlock()
					oldDone = commitBehind(t, db, holder, "the frozen old mark writer", oldMarks)
				} else {
					oldDone = commitBehind(t, db, holder, "the frozen old mark writer", oldMarks)
					startBlock()
				}
				if err := holder.Rollback(context.Background()); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, "real "+writer+" commit after releasing settlement", blockDone); err != nil {
					t.Fatalf("real %s commit: %v", writer, err)
				}
				if err := testwait.Receive(t, "frozen old marks after releasing settlement", oldDone); err != nil {
					t.Fatalf("old mark commit: %v", err)
				}
				if issueLastSeq(t, db, one.Key) != lastOne || issueLastSeq(t, db, two.Key) != lastTwo {
					t.Fatal("block-only writer or frozen marks appended an event")
				}
				afterOne, afterReply := markReading(t, db.Pool, one.Key, reply.ID)
				afterTwo, afterCross := markReading(t, db.Pool, two.Key, cross)
				_, afterOther := markReading(t, db.Pool, two.Key, other.ID)
				if afterOne <= beforeOne || afterReply <= beforeReply || afterTwo <= beforeTwo || afterCross <= beforeCross || afterOther <= beforeOther {
					t.Fatalf("overlapping %s + old marks failed to advance every affected mark", writer)
				}
				requireMovedValidator(t, handler, commentListOf(one.Key), etagOne, writer+" and old marks")
				requireMovedValidator(t, handler, commentListOf(two.Key), etagTwo, writer+" and old marks")
				requireReplyBlockText(t, listRead(t, handler, commentListOf(one.Key), listReadOptions{trees: true}), reply.ID, wantText, "after held "+writer)
				requirePagedCommentHydrationLive(t, served, issueOwner(one.Key), writer+" and frozen old mark")
				requirePagedCommentHydrationLive(t, served, issueOwner(two.Key), writer+" and cross-owner frozen old mark")
			})
		}
	}
}
