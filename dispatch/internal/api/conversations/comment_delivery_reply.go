package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/conversationkit"
	"github.com/cybermonklabs/legion/dispatch/internal/asks"
	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/internal/inbox/inboxsql"
	"github.com/cybermonklabs/legion/dispatch/internal/itemblocks"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/writequeue"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/texttrees"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody/lineending"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/posts"
)

type commentReplyInput struct {
	posts.CommentReply
	Actor *model.Actor `json:"actor"`
}

type commentReplyPlan struct {
	replyRowPlan
	thread conversationkit.CommentThreadTarget
	stored conversationkit.CommentStoreWrite
}

func (s *Server) planCommentReply(
	ctx context.Context, tx pgx.Tx, who model.Actor, comment model.Comment, body string, replyToBlock, quote *string, occurrence *int,
) (commentReplyPlan, error) {
	var plan commentReplyPlan
	var err error
	owner := core.OwnerOf(comment.IssueKey, comment.ArtifactID)
	if plan.thread, err = conversationkit.Of(s.Server).ThreadHeadOf(ctx, tx, owner, comment); err != nil {
		plan.refusal, err = DeferredRefusal(err)
		return plan, err
	}
	if replyToBlock != nil {
		repair, block, err := conversationkit.Of(s.Server).PlanReplyBlock(ctx, tx, who, conversationkit.AnsweredComment(comment), *replyToBlock, "reply_to_block", apicode.InvalidComment, quote, occurrence)
		if err != nil {
			plan.refusal, err = DeferredRefusal(err)
			return plan, err
		}
		plan.parentIndex, plan.thread.ReplyBlock = repair, block
		issueKey, project, slug, err := conversationkit.Of(s.Server).OwnerAddress(ctx, tx, owner)
		if err != nil {
			return plan, err
		}
		plan.replyBlock = block.ReplyBlock(issueKey, project, slug)
	}
	if err := tx.QueryRow(ctx, `select gen_random_uuid()::text, clock_timestamp()`).Scan(&plan.id, &plan.createdAt); err != nil {
		return plan, err
	}
	replyProject, replyParties, err := graphstore.ScopeOf(ctx, tx, comment.IssueKey, comment.ArtifactID)
	if err != nil {
		return plan, err
	}
	if plan.stored, err = conversationkit.CommentStored(ctx, tx, plan.id, who, plan.createdAt, graphstore.VisibilityProject, nil, comment.ArtifactID, replyProject, replyParties); err != nil {
		return plan, err
	}
	plan.changes, plan.write, err = s.PlanPendingItem(ctx, tx, who, refs.ItemComment, plan.id, body, refs.PendingSource{
		IssueKey: comment.IssueKey, ArtifactID: comment.ArtifactID, ReplyTo: plan.thread.ReplyTo, AskID: plan.thread.AskID,
	}, plan.createdAt, true, nil)
	return plan, err
}

func (s *Server) replyComment(w http.ResponseWriter, r *http.Request) {
	var input commentReplyInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.answerCommentDelivery(w, r, input)
}

func (s *Server) answerCommentDelivery(w http.ResponseWriter, r *http.Request, input commentReplyInput) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.answerCommentDelivery(w, r, input)
	}) {
		return
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	if actor.Kind != "session" || input.Attempt < 1 || (input.Body == nil) == (input.Error == nil) {
		core.WriteError(w, r, apicode.ReplyForbidden, "reply requires one body or error for a delivery attempt")
		return
	}
	if input.Body != nil {
		body := lineending.ToLF(*input.Body)
		input.Body = &body
		if strings.TrimSpace(*input.Body) == "" {
			core.WriteError(w, r, apicode.MentionInput, "comment body is required")
			return
		}
		if err := core.BlockBoundError(itemblocks.Check("body", *input.Body)); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	input.Error = core.LineFeedsOf(input.Error)
	if input.ReplyToBlock != nil && input.Body == nil {
		core.WriteError(w, r, apicode.InvalidComment, "reply_to_block names the block a reply's body answers; an error report has none")
		return
	}
	if err := conversationkit.ReplyQuoteRefusal(apicode.InvalidComment, "reply_to_block", input.ReplyToBlock, input.Quote, input.Occurrence); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var roleReply RoleHolderReply
	var err error
	if core.FitsIntegerColumn(input.Attempt) {
		roleReply, err = s.roleHolderReplyOf(r, actor, r.PathValue("id"), `
		select m.target, d.session_id
		from comment_mentions m
		left join comment_deliveries d on d.comment_id = m.comment_id and d.target = m.target and d.attempt = $3
		where m.comment_id = $1 and m.target = coalesce($2, m.target)
		order by m.target
		limit 1
	`, input.Target, input.Attempt)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}

	kept, err := s.keptMentionReplier(r.Context(), r.PathValue("id"), input.Attempt, input.Target)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var comment model.Comment
	var lock store.OwnerLock
	tx, err := s.BeginInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		comment, lock, err = s.lockedCommentAllowingClosed(ctx, tx, r.PathValue("id"))
		return err
	})
	if err != nil {
		if core.Unaddressed(err) {
			core.WriteError(w, r, apicode.CommentNotFound, "comment not found")
			return
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if comment.DeletedAt != nil {
		var stored bool
		err := tx.QueryRow(r.Context(), `
			select exists (
				select from comment_deliveries
				where comment_id = $1 and target = coalesce($2, target) and attempt = $3::bigint
				  and (reply_id is not null or state = 'failed' and error = $4)
				  and (session_id = $5 or $6 and target = $7)
			)
		`, comment.ID, input.Target, input.Attempt, input.Error, actor.ID, roleReply.named, roleReply.route).Scan(&stored)
		if err == nil && !stored {
			err = core.DeletedPostError(refs.ItemComment)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	var plan commentReplyPlan
	if input.Body != nil && comment.DeletedAt == nil {
		if plan, err = s.planCommentReply(r.Context(), tx, actor, comment, *input.Body, input.ReplyToBlock, input.Quote, input.Occurrence); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	targets, err := mentionTargets(r.Context(), tx, comment.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	target := ""
	if input.Target == nil {
		if len(targets) != 1 {
			core.WriteError(w, r, apicode.MentionInput, "target is required when a comment has multiple mentions")
			return
		}
		target = targets[0]
	} else {
		target = *input.Target
		found := false
		for _, candidate := range targets {
			if candidate == target {
				found = true
				break
			}
		}
		if !found {
			core.WriteError(w, r, apicode.MentionInput, "target must name one of the comment mentions")
			return
		}
	}

	if !core.FitsIntegerColumn(input.Attempt) {
		core.WriteError(w, r, apicode.CommentNotFound, "comment delivery not found")
		return
	}
	var requestedBy *model.Actor
	attempt, err := conversationkit.ScanCommentDelivery(tx.QueryRow(r.Context(), `
		select `+inboxsql.CommentDeliveryColumns+`, requested_by
		from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3 for update
	`, comment.ID, target, input.Attempt), &requestedBy)
	if err != nil {
		if core.Unaddressed(err) {
			core.WriteError(w, r, apicode.CommentNotFound, "comment delivery not found")
			return
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	pinnedKept := false
	if kept.Takes(attempt.Target, core.Deref(attempt.SessionID), attempt.State, actor.ID) {
		pinned, err := conversationkit.ScanCommentDelivery(tx.QueryRow(r.Context(), `
			update comment_deliveries set session_id = $4
			where comment_id = $1 and target = $2 and attempt = $3 and session_id is null and state = 'queued'
			returning `+inboxsql.CommentDeliveryColumns,
			comment.ID, attempt.Target, input.Attempt, actor.ID,
		))
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err == nil {
			attempt, pinnedKept = pinned, true
		}
	}
	intentNamesActor := false
	if attempt.SessionID == nil && attempt.State == model.DeliveryStatePending {
		if named, ok := strings.CutPrefix(attempt.Target, "session:"); ok && named == actor.ID {
			if err := tx.QueryRow(r.Context(), `
				select exists (
					select 1 from delivery_intents
					where post_kind in ('comment', 'message', 'broadcast') and post_id = $1 and target = $2
					  and attempt = $3 and addressee = $4
				)
			`, comment.ID, attempt.Target, input.Attempt, actor.ID).Scan(&intentNamesActor); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
	}
	if !AttemptIsFor(core.Deref(attempt.SessionID), actor.ID) && !intentNamesActor && !roleReply.Allows(attempt.Target) {
		core.WriteError(w, r, apicode.ReplyForbidden, replyForbiddenSession)
		return
	}
	session := s.answeredBy(attempt.Target, core.Deref(attempt.SessionID), attempt.State, actor.ID)
	if attempt.ReplyID != nil {
		reply, err := conversationkit.Of(s.Server).LoadComment(r.Context(), tx, *attempt.ReplyID)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := conversationkit.HydrateCommentReplyBlocks(r.Context(), tx, actor, &reply); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		routing.WriteJSON(w, http.StatusOK, reply)
		return
	}
	if attempt.State == "failed" && input.Error != nil {
		if attempt, err = timedCommentAttempt(r.Context(), tx, attempt); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		routing.WriteJSON(w, http.StatusOK, attempt)
		return
	}
	if input.Error != nil {
		errorAuthor, err := json.Marshal(actor)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		updated, err := conversationkit.ScanCommentDelivery(tx.QueryRow(r.Context(), `
			update comment_deliveries
			set state = 'failed', error = $4, error_author = $5, session_id = nullif($6, '')
			where comment_id = $1 and target = $2 and attempt = $3
			returning `+inboxsql.CommentDeliveryColumns,
			comment.ID, attempt.Target, input.Attempt, *input.Error, errorAuthor, session,
		))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		attempt = updated
		event, err := s.AppendEvent(r.Context(), tx, commentDeliveryReceipt(comment, actor, attempt))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		s.Publish(r.Context(), event)
		routing.WriteJSON(w, http.StatusOK, attempt)
		return
	}
	author, err := json.Marshal(actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if plan.refusal != nil {
		s.WriteHandlerError(w, r, plan.refusal)
		return
	}
	if err := plan.parentIndex.Write(r.Context(), tx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	turn := plan.thread.ReplyTurn(actor, nil)
	var reply model.Comment
	nodeKind, nodeAddress := plan.stored.RowNode()
	quote, occurrence := conversationkit.ReplyQuote(plan.replyBlock)
	if err := store.RunWrite(r.Context(), tx, func(b *store.WriteBatch) error {
		if !plan.stored.Unprojected {
			graphstore.QueueNodes(b, plan.stored.Written)
		}
		b.Queue("", `
			insert into comments (id, issue_key, artifact_id, author, body, reply_to, ask_id, turn, replies_to_block,
			                      replies_to_quote, replies_to_occurrence, answers, node_kind, node_address, created_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
			returning `+inboxsql.CommentColumns+`
		`, plan.id, comment.IssueKey, comment.ArtifactID, author, *input.Body, plan.thread.ReplyTo, plan.thread.AskID, turn,
			plan.thread.ReplyBlock.NodeID(), quote, occurrence, plan.thread.Answers, nodeKind, nodeAddress, plan.createdAt).QueryRow(func(row pgx.Row) error {
			var err error
			reply, err = conversationkit.ScanComment(row)
			return err
		})
		return nil
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reply.ReplyBlock = plan.replyBlock
	waitingOn := plan.thread.WaitingOnAfter(turn)
	if err := store.RunWrite(r.Context(), tx, plan.write); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	receipted := replyOwesReceipt(attempt.State, pinnedKept)
	if _, err := tx.Exec(r.Context(), `
		update comment_deliveries set reply_id = $4, state = 'sent', error = null, session_id = nullif($5, ''),
		    claimed_at = case when $6 then null else claimed_at end
		where comment_id = $1 and target = $2 and attempt = $3
	`, comment.ID, attempt.Target, input.Attempt, reply.ID, session, receipted); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	artifactName, err := conversationkit.Of(s.Server).CommentArtifactName(r.Context(), tx, reply)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	payload, err := conversationkit.Of(s.Server).CommentEventPayload(
		r.Context(), tx, nil, &reply, artifactName, plan.thread.EventThread(waitingOn), plan.changes,
	)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	payload.ThreadLogins, err = commentThreadLogins(r.Context(), tx, reply)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	event, err := s.AppendEvent(r.Context(), tx, model.CommentAnswered.New(
		core.OwnerOf(reply.IssueKey, reply.ArtifactID).Event(actor), actor, payload,
	))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answered := answeredDelivery{session: session, was: attempt.State, itemKind: graphstore.KindComment, itemID: comment.ID}
	writes := writequeue.New(tx, writequeue.Hooks{})
	defer writes.Discard()
	if err := writes.Queue(func(b *store.WriteBatch) error {
		refs.QueueStamp(b, graphstore.KindComment, reply.ID)
		if plan.stored.Unprojected {
			return nil
		}
		graphstore.QueueCaused(b, plan.stored.Written, event.ID)
		return graphstore.QueueAuthored(b, graphstore.KindComment, reply.ID, actor, reply.CreatedAt, event.ID)
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var following asks.Following
	if plan.thread.AskID != nil {
		if following, err = asks.FollowAuthor(
			r.Context(), asks.NewUnsent(writes, s.Deps.Origins), lock, *plan.thread.AskID, actor, plan.createdAt,
		); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	var receipts []model.Event
	if err := writes.Queue(func(b *store.WriteBatch) error {
		following.QueueCaused(b, event.ID)
		if err := queueAnsweredDelivery(b, answered, actor, event.CreatedAt, event.ID); err != nil {
			return err
		}
		if !receipted {
			return nil
		}
		sent := attempt
		sent.State, sent.Error, sent.ReplyID = model.DeliveryStateSent, nil, &reply.ID
		if session != "" {
			sent.SessionID = &session
		}
		receipt := commentDeliveryReceipt(comment, replyReceiptActor(requestedBy, comment.Author), sent)
		return s.queueReplyReceipt(b, receipt, model.IntentPostComment, comment.ID, attempt.Target, attempt.Attempt,
			func(written model.Event) { receipts = append(receipts, written) })
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := writes.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), event)
	s.PublishUnnamed(r.Context(), receipts...)
	conversationkit.Of(s.Server).StoreBodyDisplayTrees(r.Context(), reply.ID, reply.Body)
	routing.WriteJSON(w, http.StatusCreated, conversationkit.CommentWriteResponse{ShapedComment: texttrees.NewShapedComment(reply, texttrees.Wanted(r)), AskWaitingOn: waitingOn})
}

func replyReceiptActor(requestedBy *model.Actor, author model.Actor) model.Actor {
	actor := author
	if requestedBy != nil {
		actor = *requestedBy
	}
	if actor.Origin != nil && actor.Origin.SessionTitle != "" {
		origin := *actor.Origin
		origin.SessionTitle = ""
		actor.Origin = &origin
	}
	return actor
}

func replyOwesReceipt(state string, pinnedKept bool) bool {
	return pinnedKept || !model.DeliveryTaken(state)
}

func (s *Server) queueReplyReceipt(
	b *store.WriteBatch, receipt model.Event, postKind, postID, target string, attempt int, appended func(model.Event),
) error {
	if err := s.Deps.Events.QueueAppend(b, receipt, appended); err != nil {
		return err
	}
	queueIntentReceipt(b, postKind, postID, target, attempt)
	return nil
}

type answeredDelivery struct {
	session  string
	was      string
	itemKind string
	itemID   string
}

func queueAnsweredDelivery(
	b *store.WriteBatch, answered answeredDelivery, actor model.Actor, at time.Time, event int64,
) error {
	session := strings.TrimSpace(answered.session)
	if session == "" {
		return nil
	}
	if err := graphstore.QueueSessionRecorded(b, session, actor, at, event); err != nil {
		return fmt.Errorf("record the session the answered attempt reached: %w", err)
	}
	if answered.itemID == "" || model.DeliveryTaken(answered.was) || !graphstore.AddressFits(session) {
		return nil
	}
	graphstore.QueueWrite(b, nil, []graphstore.Tuple{{
		FromKind: answered.itemKind, FromID: answered.itemID, Kind: graphstore.LinkDeliveredTo,
		ToKind: graphstore.KindSession, ToID: session,
		At: at, Who: actor, SourceEvent: event, Asserted: true,
	}})
	return nil
}
