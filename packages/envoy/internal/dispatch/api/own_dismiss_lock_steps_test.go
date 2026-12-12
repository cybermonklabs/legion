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

// ownCommentReply follows the comment's record through the writer's own read mark. The reply
// keeps the thread in the Inbox, read; it writes no dismissal.
func (r *storeWriterRig) ownCommentReply() storeWriter {
	var login, root string
	own := ownRowStep()
	own.hold = holdOwnMarkUnderTheNextEvents(&login, graphstore.TupleReadThrough, graphstore.KindComment, &root)
	own.caused = true
	steps := append([]storeStep{ownerLockStep(store.IssueOwner(r.issue))},
		objectNodeSteps("the reply", "comments", commentInsertStatement,
			r.bodyBlockSteps("the reply", refs.ItemComment, commentInsertStatement))...)
	steps = append(steps, threadRowsStep(), reachedRowsStep(), own)
	return storeWriter{
		name:  "a person's comment reply keeps its thread read",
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
				var read bool
				if err := r.database.Pool.QueryRow(ctx, `
					select dismissed_at is null and not unread from user_threads
					where login = $1 and thread_id = $2
				`, writer, thread).Scan(&read); err != nil {
					return err
				}
				if !read {
					return fmt.Errorf("%s's own comment reply did not keep %s read in the Inbox", writer, thread)
				}
				return nil
			}}
		},
	}
}

// ownAskDecline dismisses after the close's record, under the close's event. The writer's person
// node and thread row exist before the drive, so its read mark and dismissal are held by their
// tuple repeat keys rather than locks the preceding statements already took.
func (r *storeWriterRig) ownAskDecline() storeWriter {
	var login, root string
	return storeWriter{
		name: "queueOwnReplyDismissal after a person's decline",
		steps: []storeStep{
			ownerLockStep(store.IssueOwner(r.issue)), askRowWrittenStep(), eventAppendStep(),
			plainTupleAppendStep(),
			{
				name: "the close's read mark", order: threadStep, caused: true,
				hold:  holdOwnMarkUnderTheNextEvents(&login, graphstore.TupleReadThrough, graphstore.KindAsk, &root),
				at:    ownReplyDismissal,
				takes: []tableLock{{"user_threads", rowExclusiveMode}, {"graph_tuples", rowExclusiveMode}},
			},
			{
				name: "the writer's own dismissal", order: threadStep, caused: true,
				hold:  holdOwnMarkUnderTheNextEvents(&login, graphstore.TupleDismissed, graphstore.KindAsk, &root),
				at:    ownReplyDismissal,
				takes: []tableLock{{"user_threads", rowExclusiveMode}, {"graph_tuples", rowExclusiveMode}},
			},
		},
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			login = r.fresh("lock-own-decliner")
			root = decodeBody[model.Ask](t, created(t, "open the ask the run declines",
				dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/issues/"+r.issue+"/asks",
					map[string]any{"question": "Can you take this?"}, "alice"))).ID
			createThreadComment(t, r.handler, r.issue, map[string]any{"body": "Checking.", "ask_id": root}, login)
			createThreadComment(t, r.handler, r.issue, map[string]any{"body": "Please decide.", "ask_id": root}, "alice")
			writer, thread := login, root
			return storeWriterRun{write: func() error {
				response := dispatchRequest(t, r.call, http.MethodPost, "/api/v1/asks/"+thread+"/decline",
					map[string]any{}, writer)
				if err := statusOrError(response, http.StatusOK); err != nil {
					return err
				}
				var ask model.Ask
				if err := json.Unmarshal(response.Body.Bytes(), &ask); err != nil {
					return err
				}
				return ownDismissalStands(ctx, r, writer, thread, ask.Resolution.At, graphstore.KindAsk)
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

// TestOwnAgentReplyReadTakesTheStoreLockOrder follows a person's reply to a block of a message
// below their one-off Agent root: the person's shared marks lock, the block parent, the root for
// update, then the message's node, row, attempt, body blocks, event and tuples, and finally its
// reply-read rows and their standing tuples. It writes no dismissal.
func TestOwnAgentReplyReadTakesTheStoreLockOrder(t *testing.T) {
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
				if err := store.LockPersonMarks(ctx, holder, login, store.MarksAlone); err != nil {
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
			at: ownAgentReplyLockRoot, takes: []tableLock{{"messages", rowShareMode}},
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
	steps = append(steps, storeStep{
		name: "the Agent reply read marks", order: projectionStep, caused: true,
		hold: holdTableWrites("user_agent_reply_read"), at: "with marks as materialized (",
		takes: []tableLock{{"user_agent_reply_read", rowExclusiveMode}, {"graph_tuples", rowExclusiveMode}},
	})
	return storeWriter{
		name: "queueOwnAgentReplyMarksRead after a person's block reply", steps: steps,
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
				var dismissed bool
				if err := r.database.Pool.QueryRow(ctx, `
					select exists (select 1 from user_agent_thread_dismissed where login = $1 and message_id = $2)
				`, writer, thread).Scan(&dismissed); err != nil {
					return err
				}
				if dismissed {
					return fmt.Errorf("%s's own Agent reply dismissed %s", writer, thread)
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
func ownDismissalStands(ctx context.Context, r *storeWriterRig, login, root string, at time.Time, kind string) error {
	projection := `select dismissed_at from user_threads where login = $1 and thread_id = $2::text::uuid`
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
		return fmt.Errorf("%s's own close left no dismissal row and standing dismissed for %s at %s", login, root, at)
	}
	return nil
}
