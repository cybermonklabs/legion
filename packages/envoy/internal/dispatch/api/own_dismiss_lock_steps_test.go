package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ownCommentReply runs queueOwnReplyDismissal after the comment path's record: the owner's
// lock, the reply's node and row, its body's blocks, its event and tuples, the thread's rows,
// the other participant's row, then the writer's own read mark and dismissal. Both participants'
// person nodes exist already, so their authorship, participation and delivery add no node lock.
func (r *storeWriterRig) ownCommentReply() storeWriter {
	var login, root string
	own := ownRowStep()
	own.hold = holdOwnMarkUnderTheNextEvents(&login, graphstore.TupleReadThrough, graphstore.KindComment, &root)
	own.caused = true
	steps := append([]storeStep{ownerLockStep(store.IssueOwner(r.issue))},
		objectNodeSteps("the reply", "comments", commentInsertStatement,
			r.bodyBlockSteps("the reply", refs.ItemComment, commentInsertStatement))...)
	steps = append(steps, threadRowsStep(), reachedRowsStep(), own, storeStep{
		name: "the writer's own dismissal", order: threadStep, caused: true,
		hold:  holdOwnMarkUnderTheNextEvents(&login, graphstore.TupleDismissed, graphstore.KindComment, &root),
		at:    ownReplyDismissal,
		takes: []tableLock{{"user_threads", rowExclusiveMode}, {"graph_tuples", rowExclusiveMode}},
	})
	return storeWriter{
		name:  "queueOwnReplyDismissal after a person's comment reply",
		steps: steps,
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			login = r.fresh("lock-own-replier")
			root = createThreadComment(t, r.handler, r.issue,
				map[string]any{"body": "Can the reply close this thread?"}, login).ID
			createThreadComment(t, r.handler, r.issue,
				map[string]any{"body": "The checks passed.", "reply_to": root}, "alice")
			writer, thread := login, root
			return storeWriterRun{write: func() error {
				response := dispatchRequest(t, r.call, http.MethodPost, "/api/v1/issues/"+r.issue+"/comments",
					map[string]any{"body": "Thanks, that settles it.", "reply_to": thread}, writer)
				if err := statusOrError(response, http.StatusCreated); err != nil {
					return err
				}
				var reply model.Comment
				if err := json.Unmarshal(response.Body.Bytes(), &reply); err != nil {
					return fmt.Errorf("decode the own comment reply: %w", err)
				}
				return ownDismissalStands(ctx, r, writer, thread, reply.CreatedAt, false)
			}}
		},
	}
}

// holdOwnMarkUnderTheNextEvents holds a mark's relation repeat key, as
// holdGoneTupleUnderTheNextEvents holds a gone tuple's. The thread pass already owns the
// writer's user_threads row and earlier statements already wrote graph_tuples, so neither a row
// hold nor a table hold could stop the write at its own read mark or dismissal. The holder
// states the mark under the next event ids through FromPerson and rolls them all back on release.
func holdOwnMarkUnderTheNextEvents(login *string, kind, toKind string, toID *string) func(*testing.T, context.Context, pgx.Tx, storeWriterRun) {
	return func(t *testing.T, ctx context.Context, holder pgx.Tx, _ storeWriterRun) {
		t.Helper()
		var drawn int64
		if err := holder.QueryRow(ctx, `select nextval(pg_get_serial_sequence('events', 'id'))`).Scan(&drawn); err != nil {
			t.Fatalf("draw the next id of the events sequence: %v", err)
		}
		at := time.Now().UTC()
		tuples := make([]graphstore.Tuple, heldEventIDs)
		for index := range tuples {
			tuples[index] = graphstore.Tuple{
				FromKind: graphstore.KindPerson, FromID: *login, Kind: kind, ToKind: toKind, ToID: *toID,
				At: at, Who: model.Actor{Kind: "user", ID: *login}, SourceEvent: drawn + 1 + int64(index), Asserted: true,
			}
		}
		if err := graphstore.FromPerson(ctx, holder, at, tuples); err != nil {
			t.Fatalf("hold %s's %s to %s/%s under events %d to %d: %v", *login, kind, toKind, *toID, drawn+1, drawn+heldEventIDs, err)
		}
	}
}

// TestOwnAgentDismissalTakesTheStoreLockOrder follows a person's reply to a block of a message
// below their one-off Agent root. There is no issue or document owner: the person's shared marks
// lock comes before the block parent's and root's row locks, and both row locks come before the
// message's node, row, body blocks, event and tuples. No other person receives the reply, so it
// skips the thread-row pass. The root is held here for key share, so a weaker root lock cannot
// pass. The row locks share the messages table lock, so this harness does not distinguish their
// order; TestAPersonsOwnAgentReplyLocksTheBlockParentBeforeTheRoot
// proves the parent precedes the root. The dismissal and reply-read rows are one statement, held
// once at each table, after the pending delivery attempt, event and tuples. Each run must commit
// both marks and their standing tuples; requireEachStepIsWaitedAtInTurn also checks every earlier
// table lock and RequireNoMarkedCause after each release.
func TestOwnAgentDismissalTakesTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newStoreWriterRig(t)
	writer := rig.ownAgentReply()
	requireTheWrittenOrderAdmits(t, writer)
	requireEachStepIsWaitedAtInTurn(t, ctx, rig, writer)
}

func (r *storeWriterRig) ownAgentReply() storeWriter {
	var login, root, parent string
	const parentLock = `select 1 from messages where id = $1 for no key update`
	steps := []storeStep{
		{
			name: "the person's shared marks lock", order: ownerStep,
			hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, _ storeWriterRun) {
				if err := lockPersonMarks(ctx, holder, login, marksAlone); err != nil {
					t.Fatalf("hold %s's marks lock: %v", login, err)
				}
			},
			at: `select pg_advisory_xact_lock_shared($1, hashtext($2::text))`,
		},
		{
			name: "the block parent's row", order: projectionStep,
			hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, _ storeWriterRun) {
				holdRow(t, ctx, holder, parentLock, parent)
			},
			at: parentLock, takes: []tableLock{{"messages", rowShareMode}},
		},
		{
			name: "the Agent root for update", order: projectionStep,
			hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, _ storeWriterRun) {
				holdRow(t, ctx, holder, `select 1 from messages where id = $1 for key share`, root)
			},
			at: ownAgentDismissalLockRoot, takes: []tableLock{{"messages", rowShareMode}},
		},
	}
	replySteps := objectNodeSteps("the reply", "messages", "insert into messages (",
		r.bodyBlockSteps("the reply", refs.ItemMessage, "insert into messages ("))
	// The initial pending attempt now commits with the projections before the event.
	steps = append(steps, replySteps[:len(replySteps)-3]...)
	steps = append(steps, storeStep{
		name: "the reply's first delivery attempt", order: projectionStep,
		hold: holdTableWrites("message_deliveries"), at: "insert into message_deliveries (",
		takes: []tableLock{{"message_deliveries", rowExclusiveMode}},
	})
	steps = append(steps, replySteps[len(replySteps)-3:]...)
	// Both tables are written by the same statement. Separate holds exercise each table, not
	// an execution order between that statement's data-modifying CTEs. Its short head fits in
	// pg_stat_activity even when track_activity_query_size truncates the rest of myAgentMarks.
	for _, table := range []string{"user_agent_thread_dismissed", "user_agent_reply_read"} {
		steps = append(steps, storeStep{
			name: "the Agent mark in " + table, order: projectionStep, caused: true,
			hold: holdTableWrites(table), at: "with marks as materialized (",
			takes: []tableLock{{table, rowExclusiveMode}, {"graph_tuples", rowExclusiveMode}},
		})
	}
	return storeWriter{
		name: "queueOwnAgentDismissal after a person's block reply", steps: steps,
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			login = r.fresh("lock-own-agent")
			root = decodeBody[model.Message](t, created(t, "send the one-off Agent root",
				postAgentMessage(t, r.handler, "s1", map[string]any{"body": "Is the build green?", "delivery": "btw"}, login))).ID
			// The parent is indexed by its own create before any session reply makes this an
			// eligible Agent thread, so neither setup write dismisses or reads that later reply.
			parent = decodeBody[model.Message](t, created(t, "send the indexed block parent",
				postAgentMessage(t, r.handler, "s1", map[string]any{
					"body": "Is it green on both hosts?", "delivery": "btw", "in_reply_to": root,
				}, login))).ID
			answer := decodeBody[model.Message](t, created(t, "write the unread session reply",
				replyTo(t, r.handler, root, "It is green on both hosts."))).ID
			writer, thread, blockParent := login, root, parent
			return storeWriterRun{write: func() error {
				response := postAgentMessage(t, r.call, "s1", map[string]any{
					"body": "Thanks, that settles it.", "delivery": "btw", "in_reply_to": blockParent, "in_reply_to_block": "b1",
				}, writer)
				if err := statusOrError(response, http.StatusCreated); err != nil {
					return err
				}
				var reply model.Message
				if err := json.Unmarshal(response.Body.Bytes(), &reply); err != nil {
					return fmt.Errorf("decode the own Agent reply: %w", err)
				}
				if err := ownDismissalStands(ctx, r, writer, thread, reply.CreatedAt, true); err != nil {
					return err
				}
				var stands bool
				if err := r.database.Pool.QueryRow(ctx, `
					select exists (
						select 1 from user_agent_reply_read r
						join lateral (
							select t.asserted, t.at from graph_tuples t
							where t.from_kind = 'person' and t.from_id = r.login and t.kind = 'reply_read'
								and t.to_kind = 'message' and t.to_id = r.reply_id::text
							order by t.seq desc limit 1
						) newest on newest.asserted and newest.at = r.tuples_stored_at
						where r.login = $1 and r.session_id = 's1' and r.reply_id = $2::uuid and r.tuples_stored_at = $3
					)
				`, writer, answer, reply.CreatedAt).Scan(&stands); err != nil {
					return fmt.Errorf("read the Agent reply's read mark and tuple: %w", err)
				}
				if !stands {
					return fmt.Errorf("%s's own Agent reply left no read row and standing reply_read for %s", writer, answer)
				}
				return nil
			}}
		},
	}
}

// ownDismissalStands reads the projection and the newest tuple after the route has committed.
// It returns an error rather than failing t because each storeWriterRun writes on a goroutine.
func ownDismissalStands(ctx context.Context, r *storeWriterRig, login, root string, at time.Time, agent bool) error {
	projection := `select dismissed_at from user_threads where login = $1 and thread_id = $2::text::uuid`
	kind := graphstore.KindComment
	if agent {
		projection = `select dismissed_at from user_agent_thread_dismissed where login = $1 and message_id = $2::text::uuid`
		kind = graphstore.KindMessage
	}
	var stands bool
	if err := r.database.Pool.QueryRow(ctx, `
		select exists (
			select 1 from (`+projection+`) p
			join lateral (
				select t.asserted, t.at from graph_tuples t
				where t.from_kind = 'person' and t.from_id = $1 and t.kind = 'dismissed' and t.to_kind = $4 and t.to_id = $2
				order by t.seq desc limit 1
			) newest on newest.asserted and newest.at = p.dismissed_at
			where p.dismissed_at = $3
		)
	`, login, root, at, kind).Scan(&stands); err != nil {
		return fmt.Errorf("read %s's dismissal row and tuple for %s: %w", login, root, err)
	}
	if !stands {
		return fmt.Errorf("%s's own reply left no dismissal row and standing dismissed for %s at %s", login, root, at)
	}
	return nil
}
