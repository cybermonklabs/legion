package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/listenerwire"
)

type CommentReplyInput struct {
	posts.CommentReply
	AnswerRequest
	Actor          *model.Actor                       `json:"actor"`
	CommandOutcome *model.SessionAnswerCommandOutcome `json:"command_outcome,omitempty" enum:"ran,refused,not_sent" description:"Terminal outcome reported by the original session of an accepted direct command Send or Aside. Omit while the command is still running."`
}

type commentRepliesV2Query struct {
	FollowUp bool `query:"follow_up"`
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
	owner := core.CommentOwner(comment)
	if plan.thread, err = conversationkit.Of(s.Server).ThreadHeadOf(ctx, core.LockedDirectPosts{Tx: tx}, owner, comment); err != nil {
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
	if comment.DirectSessionID != nil {
		head := comment
		if comment.ReplyTo != nil {
			if head, err = conversationkit.Of(s.Server).LoadComment(ctx, tx, *comment.ReplyTo); err != nil {
				return plan, err
			}
		}
		replyProject, replyParties = graphstore.CommentScope("", "", *comment.DirectSessionID, head.Author)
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
	var input CommentReplyInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	followUp, followUpErr := FollowUpRequested(r)
	s.answerCommentDelivery(w, r, input, followUp, followUpErr)
}

// commentReplyRefusal is what refuses a reply by its own members. body says whether the reply has a
// body: a check judges a call whose body its caller left out as one that has it.
func CommentReplyRefusal(actor model.Actor, input CommentReplyInput, body bool) error {
	const oneAnswer = "reply requires one body or error for a delivery attempt"
	if actor.Kind != "session" || body == (input.Error != nil) {
		return core.Errorf(apicode.ReplyForbidden, oneAnswer)
	}
	if input.Attempt < 1 {
		return core.InputErrorf("attempt", apicode.ReplyForbidden, oneAnswer)
	}
	if input.Body != nil {
		if strings.TrimSpace(*input.Body) == "" {
			return core.Errorf(apicode.MentionInput, "comment body is required")
		}
		if err := core.BlockBoundError(itemblocks.Check("body", *input.Body)); err != nil {
			return err
		}
	}
	if err := replacedErrorRefusal(apicode.InvalidComment, input.Error); err != nil {
		return err
	}
	if input.ReplyToBlock != nil && !body {
		return core.Errorf(apicode.InvalidComment, "reply_to_block names the block a reply's body answers; an error report has none")
	}
	if err := conversationkit.ReplyQuoteRefusal(apicode.InvalidComment, "reply_to_block", input.ReplyToBlock, input.Quote, input.Occurrence); err != nil {
		return err
	}
	if input.CommandOutcome != nil && !input.CommandOutcome.Terminal() {
		return core.Errorf(apicode.InvalidComment, "command_outcome must be one of ran, refused, not_sent")
	}
	return nil
}

func replacedErrorRefusal(code apicode.Code, reported *string) error {
	if reported == nil || !slices.Contains(sessionanswers.MessageReplacedErrors, *reported) {
		return nil
	}
	return core.Errorf(code, "error holds the words Dispatch writes for an attempt that a Retry in another mode replaced; say in other words why this attempt failed")
}

const AnsweredAttemptSelect = `select ` + inboxsql.CommentDeliveryColumns + `
	from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3`

// ErrAttemptMissing answers an attempt that the comment does not have, and one that the caller may not learn of (ShowsAttempt).
var ErrAttemptMissing = core.Errorf(apicode.CommentNotFound, "comment delivery not found")

// ShowsAttempt reports whether the request's viewer may learn that the attempt exists (conversationkit.LoadReadersAttempt).
func ShowsAttempt(ctx context.Context, q core.Queryer, attempt model.CommentDelivery) (bool, error) {
	_, err := conversationkit.LoadReadersAttempt(ctx, q, attempt.CommentID, attempt.Target, attempt.Attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func AnsweredAttempt(ctx context.Context, q core.Queryer, statement, commentID, target string, number int) (model.CommentDelivery, error) {
	if !core.FitsIntegerColumn(number) {
		return model.CommentDelivery{}, ErrAttemptMissing
	}
	attempt, err := conversationkit.ScanCommentDelivery(q.QueryRow(ctx, statement, commentID, target, number))
	if core.Unaddressed(err) {
		return model.CommentDelivery{}, ErrAttemptMissing
	}
	return attempt, err
}

func CommandOutcomeRefusal(outcome bool, comment model.Comment, attempt model.CommentDelivery, actor model.Actor) error {
	if outcome && (!model.IsCommandLine(comment.Body) || attempt.AcceptedAt == nil || core.Deref(attempt.SessionID) != actor.ID) {
		return core.Errorf(apicode.ReplyForbidden, "command_outcome requires the original session of an accepted direct command Send or Aside")
	}
	return nil
}

func AnsweredTargetOf(ctx context.Context, mentions []model.Mention, target *string) (string, error) {
	switch {
	case target == nil && conversationkit.OnMessageRoute(ctx):
		return "", ErrAttemptMissing
	case conversationkit.OnMessageRoute(ctx):
		return *target, nil
	case target == nil && len(mentions) == 1:
		return mentions[0].Target, nil
	case target == nil:
		return "", core.Errorf(apicode.MentionInput, "target is required when a comment has multiple mentions")
	case !slices.ContainsFunc(mentions, func(mention model.Mention) bool { return mention.Target == *target }):
		return "", core.Errorf(apicode.MentionInput, "target must name one of the comment mentions")
	}
	return *target, nil
}

func (s *Server) answerCommentDelivery(w http.ResponseWriter, r *http.Request, input CommentReplyInput, followUp bool, followUpErr error) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.answerCommentDelivery(w, r, input, followUp, followUpErr)
	}) {
		return
	}
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	actor, err := s.RecordedActor(r, caller, human, input.Actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	input.Body, input.Error = core.LineFeedsOf(input.Body), core.LineFeedsOf(input.Error)
	if err := CommentReplyRefusal(actor, input, input.Body != nil); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if followUpErr != nil {
		s.WriteHandlerError(w, r, followUpErr)
		return
	}
	keyed := input.AnswerRequest.supplied()
	plain := input.Body != nil && input.Error == nil && !followUp && input.CommandOutcome == nil &&
		input.ReplyToBlock == nil && input.Quote == nil && input.Occurrence == nil
	// A message's answer grant names no target: the message has one recipient.
	answerRoute, answerPost, answerTarget := listenerwire.AnswerCommentReply, listenerwire.DispatchPostComment, input.Target
	if conversationkit.OnMessageRoute(r.Context()) {
		answerRoute, answerPost, answerTarget = listenerwire.AnswerMessageReply, listenerwire.DispatchPostMessage, nil
	}
	if s.precheckAnswer(w, r, caller, actor, input.AnswerRequest, answerRoute, answerTarget, input.Attempt, plain) {
		return
	}
	var roleReply core.RoleHolderReply
	if !keyed && core.FitsIntegerColumn(input.Attempt) {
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

	var kept KeptRoleReplier
	if !keyed {
		kept, err = s.KeptMentionReplier(r.Context(), r.PathValue("id"), input.Attempt, input.Target)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	tx, comment, lock, err := s.beginStoredCommentWrite(r.Context(), r.PathValue("id"), nil)
	if err != nil {
		if core.Unaddressed(err) {
			if !keyed && s.answerDefinitionFrame(w, r, actor, input.Body) {
				return
			}
			core.WriteError(w, r, apicode.CommentNotFound, "comment not found")
			return
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	answer, err := authorizeAnswer(r.Context(), tx, caller, input.AnswerRequest, answerRoute, comment.ID, answerTarget, input.Attempt, plain)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if answer.replay != "" {
		s.replayReservedAnswer(w, r, tx, answer.replay, actor)
		return
	}
	if answer.key != "" && input.Target == nil {
		input.Target = &answer.grant.Recipient
	}
	if err := DeletedPostReplyRefusal(r.Context(), tx, comment, input, actor, roleReply); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var plan commentReplyPlan
	if input.Body != nil && comment.DeletedAt == nil {
		if plan, err = s.planCommentReply(r.Context(), tx, actor, comment, *input.Body, input.ReplyToBlock, input.Quote, input.Occurrence); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	mentions, err := s.LoadCommentMentions(r.Context(), tx, []string{comment.ID})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	target, err := AnsweredTargetOf(r.Context(), mentions[comment.ID], input.Target)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	attempt, err := AnsweredAttempt(r.Context(), tx, AnsweredAttemptSelect+" for update", comment.ID, target, input.Attempt)
	if err != nil {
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
	intentNamesActor, err := CommittedIntentNamesSession(r.Context(), tx, attempt, actor.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if answer.key == "" {
		unkeyedTarget := &target
		if answerRoute == listenerwire.AnswerMessageReply {
			unkeyedTarget = nil
		}
		if _, err := authorizeAnswer(r.Context(), tx, caller, AnswerRequest{}, answerRoute, comment.ID, unkeyedTarget, input.Attempt, false); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if answer.key == "" && !AttemptIsFor(core.Deref(attempt.SessionID), actor.ID) && !intentNamesActor && !roleReply.Allows(attempt.Target) {
		dropDirectRefusal(r.Context(), comment)
		shown, err := ShowsAttempt(r.Context(), tx, attempt)
		if err == nil && !shown {
			err = ErrAttemptMissing
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		core.WriteError(w, r, apicode.ReplyForbidden, replyForbiddenSession)
		return
	}
	if intentNamesActor {
		attempt.SessionID = &actor.ID
	}
	session := s.answeredBy(attempt.Target, core.Deref(attempt.SessionID), attempt.State, actor.ID)
	if answer.key != "" {
		if attempt.ReplyID != nil {
			s.keyedReplyAtAnsweredAttempt(w, r, tx, answer, actor, answerRoute == listenerwire.AnswerCommentReply)
			return
		}
		replay, err := answer.reserve(r.Context(), tx, plan.id)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if replay != "" {
			s.replayReservedAnswer(w, r, tx, replay, actor)
			return
		}
	}
	if err := CommandOutcomeRefusal(input.CommandOutcome != nil, comment, attempt, actor); err != nil {
		if core.Deref(attempt.SessionID) != actor.ID {
			dropDirectRefusal(r.Context(), comment)
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	var followsUp *model.Comment
	if attempt.ReplyID != nil {
		reply, err := conversationkit.Of(s.Server).LoadComment(r.Context(), tx, *attempt.ReplyID)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if reply.DirectSessionID != nil {
			missing := error(core.Errorf(apicode.CommentNotFound, "comment not found"))
			if conversationkit.OnMessageRoute(r.Context()) {
				missing = core.ErrMessageMissing
			}
			if err := s.RefuseUnreadDirectPost(r.Context(), tx, reply.ID, missing); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
		if followUp && input.Body != nil {
			posted, resent, err := s.followUpOf(r.Context(), tx, actor, comment, reply, input)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if resent {
				reply = posted
			} else {
				followsUp = &reply
			}
		}
		if followsUp == nil {
			if err := conversationkit.HydrateCommentReplyBlocks(r.Context(), tx, actor, &reply); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if conversationkit.OnMessageRoute(r.Context()) {
				mentions, err := s.LoadCommentMentions(r.Context(), tx, []string{reply.ID})
				if err != nil {
					s.WriteHandlerError(w, r, err)
					return
				}
				reply.Mentions = mentions[reply.ID]
				answered := []model.Comment{reply}
				if err := core.LoadAnswerTargets(r.Context(), tx, answered); err != nil {
					s.WriteHandlerError(w, r, err)
					return
				}
				reply = answered[0]
			}
			if err := tx.Commit(r.Context()); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			conversationkit.AnswerPost(w, r, http.StatusOK, core.CommentReplyRead{Comment: reply, Duplicate: true})
			return
		}
	}
	if attempt.State == "failed" && input.Error != nil {
		if attempt, err = conversationkit.LoadReadersAttempt(r.Context(), tx, comment.ID, attempt.Target, attempt.Attempt); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		conversationkit.AnswerPost(w, r, http.StatusOK, attempt)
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
		if err := recordCommentCommandOutcome(r.Context(), tx, attempt, input.CommandOutcome); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		s.Publish(r.Context(), event)
		conversationkit.AnswerPost(w, r, http.StatusOK, attempt)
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
	if followsUp != nil {
		plan.thread.Answers = &followsUp.ID
	}
	var reply model.Comment
	nodeKind, nodeAddress := plan.stored.RowNode()
	quote, occurrence := conversationkit.ReplyQuote(plan.replyBlock)
	if err := store.RunWrite(r.Context(), tx, func(b *store.WriteBatch) error {
		if !plan.stored.Unprojected {
			graphstore.QueueNodes(b, plan.stored.Written)
		}
		b.Queue("", `
			insert into comments (id, issue_key, artifact_id, direct_session_id, author, body, reply_to, ask_id, turn, replies_to_block,
			                      replies_to_quote, replies_to_occurrence, answers, node_kind, node_address, created_at, answer_target)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
			returning `+inboxsql.CommentColumns+`
		`, plan.id, comment.IssueKey, comment.ArtifactID, comment.DirectSessionID, author, *input.Body, plan.thread.ReplyTo, plan.thread.AskID, turn,
			plan.thread.ReplyBlock.NodeID(), quote, occurrence, plan.thread.Answers, nodeKind, nodeAddress, plan.createdAt, attempt.Target).QueryRow(func(row pgx.Row) error {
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
	receipted := followsUp == nil && replyOwesReceipt(attempt.State, pinnedKept)
	if followsUp == nil {
		if _, err := tx.Exec(r.Context(), `
			update comment_deliveries set reply_id = $4, state = 'sent', error = null, session_id = nullif($5, ''),
			    claimed_at = case when $6 then null else claimed_at end
			where comment_id = $1 and target = $2 and attempt = $3
		`, comment.ID, attempt.Target, input.Attempt, reply.ID, session, receipted); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := recordProtectedCallback(r.Context(), tx, answer, caller,
			listenerwire.DispatchPost{Kind: answerPost, ID: comment.ID},
			target, input.Attempt, core.Deref(attempt.SessionID), reply.ID); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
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
		if followsUp != nil {
			return nil
		}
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
		receipt := commentDeliveryReceipt(comment, replyReceiptActor(attempt.RequestedBy, comment.Author), sent)
		return s.queueReplyReceipt(b, receipt, attempt, func(written model.Event) { receipts = append(receipts, written) })
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := recordCommentCommandOutcome(r.Context(), tx, attempt, input.CommandOutcome); err != nil {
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
	reply.AnswerTarget = &attempt.Target
	conversationkit.AnswerPost(w, r, http.StatusCreated, core.CommentWriteResponse{ShapedComment: texttrees.NewShapedComment(reply, texttrees.Wanted(r)), AskWaitingOn: waitingOn})
}

// replayReservedAnswer answers a keyed reply with the stored answer id, in the shape of the route
// the reply came in on.
func (s *Server) replayReservedAnswer(w http.ResponseWriter, r *http.Request, tx pgx.Tx, id string, actor model.Actor) {
	if conversationkit.OnMessageRoute(r.Context()) {
		s.replayReservedMessage(w, r, tx, id, actor)
		return
	}
	s.replayReservedComment(w, r, tx, id, actor)
}

func (s *Server) followUpOf(
	ctx context.Context, tx pgx.Tx, actor model.Actor, comment, answer model.Comment, input CommentReplyInput,
) (model.Comment, bool, error) {
	if err := FollowUpRefusal(actor, answer, input); err != nil {
		var refusal *apicode.Refused
		if errors.As(err, &refusal) && refusal.Code == apicode.ReplyForbidden {
			dropDirectRefusal(ctx, answer)
		}
		return model.Comment{}, false, err
	}
	return ResentFollowUp(ctx, tx, comment, answer, *input.Body, actor)
}

// DeletedPostReplyRefusal refuses each answer and error report to a deleted post but one that repeats
// what its attempt holds, by a session that may answer the attempt. Another session gets the same
// refusal whatever the attempt holds.
func DeletedPostReplyRefusal(
	ctx context.Context, q core.Queryer, comment model.Comment, input CommentReplyInput, actor model.Actor, roleReply core.RoleHolderReply,
) error {
	if comment.DeletedAt == nil {
		return nil
	}
	var stored bool
	if err := q.QueryRow(ctx, `
		select exists (
			select from comment_deliveries
			where comment_id = $1 and target = coalesce($2, target) and attempt = $3::bigint
			  and (reply_id is not null or state = 'failed' and error = $4)
			  and (session_id = $5 or target = $6)
		)
	`, comment.ID, input.Target, input.Attempt, input.Error, actor.ID, roleReply.Route()).Scan(&stored); err != nil {
		return err
	}
	if !stored {
		return core.DeletedPostError(refs.ItemComment)
	}
	return nil
}

// ResentFollowUp is the follow-up under answer, the first reply to comment, that already holds body,
// and whether there is one (DeletedFollowUpRefusal refuses new text under a deleted post).
func ResentFollowUp(ctx context.Context, q core.Queryer, comment, answer model.Comment, body string, actor model.Actor) (model.Comment, bool, error) {
	posted, err := conversationkit.ScanComment(q.QueryRow(ctx, `
		select `+inboxsql.CommentColumns+`
		from comments
		where (id = $1 or answers = $1) and body = $2
		  and author->>'kind' = 'session' and author->>'id' = $3
		order by created_at desc limit 1
	`, answer.ID, body, actor.ID))
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Comment{}, false, DeletedFollowUpRefusal(comment, answer)
	}
	return posted, err == nil, err
}

// DeletedFollowUpRefusal refuses new text as a follow-up once comment, or answer, the first reply to
// it, is deleted.
func DeletedFollowUpRefusal(comment, answer model.Comment) error {
	if comment.DeletedAt != nil || answer.DeletedAt != nil {
		return core.DeletedPostError(refs.ItemComment)
	}
	return nil
}

func FollowUpRefusal(actor model.Actor, answer model.Comment, input CommentReplyInput) error {
	switch {
	case input.ReplyToBlock != nil:
		return core.Errorf(apicode.InvalidComment,
			"a follow-up is filed under the session's first reply, so it names no block of comment %s", answer.ID)
	case input.CommandOutcome != nil && (answer.Author.Kind != "session" || answer.Author.ID != actor.ID):
		return core.Errorf(apicode.ReplyForbidden, "a command outcome follow-up requires a first reply by the original session")
	}
	return nil
}

func recordCommentCommandOutcome(
	ctx context.Context, tx pgx.Tx, attempt model.CommentDelivery, outcome *model.SessionAnswerCommandOutcome,
) error {
	if outcome == nil {
		return nil
	}
	_, err := tx.Exec(ctx, `
		update comment_deliveries set command_outcome = $4, command_outcome_at = now()
		where comment_id = $1 and target = $2 and attempt = $3 and command_outcome is null
	`, attempt.CommentID, attempt.Target, attempt.Attempt, *outcome)
	return err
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
	b *store.WriteBatch, receipt model.Event, attempt model.CommentDelivery, appended func(model.Event),
) error {
	if err := s.Deps.Events.QueueAppend(b, receipt, appended); err != nil {
		return err
	}
	queueIntentReceipt(b, attempt)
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
