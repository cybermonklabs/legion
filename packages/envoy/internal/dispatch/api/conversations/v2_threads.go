package conversations

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var (
	CommentMissingRefusal = apicode.Refusal{Condition: apicode.CommentMissing, Code: apicode.CommentNotFound}

	deliveryMissingRefusal  = apicode.Refusal{Condition: apicode.DeliveryMissing, Code: apicode.DeliveryNotFound}
	broadcastMissingRefusal = apicode.Refusal{Condition: apicode.BroadcastMissing, Code: apicode.BroadcastNotFound}
)

var (
	laterPostRefusal = apicode.Refusal{Condition: apicode.PostOfALaterBuild, Code: apicode.RecoveryUnreadable}
)

var (
	deleteRacedSendRefusal        = apicode.Refusal{Condition: apicode.DeleteRacedSend, Code: apicode.DeleteContended}
	commentDocumentMissingRefusal = apicode.Refusal{Condition: apicode.CommentDocumentMissing, Code: apicode.NotFound}
	replyNotRecipientRefusal      = apicode.Refusal{Condition: apicode.ReplyNotTheRecipient, Code: apicode.ReplyForbidden}
	correctionOfDirectRefusal     = apicode.Refusal{Condition: apicode.CorrectionOfDirectMessage, Code: apicode.NotAnIssueMessage}
)

var (
	directThreadNoSessionRefusal = apicode.Refusal{Condition: apicode.DirectThreadWithoutSession, Code: apicode.SessionRequired}
	directThreadOutsideRefusal   = apicode.Refusal{Condition: apicode.DirectThreadOfAnotherSession, Code: apicode.ThreadForbidden}
)

var correctionPosition = routing.PositionField{Field: "edited_at,id", Type: routing.PositionTimeAndID}

var postCorrectionsText = fmt.Sprintf("Position: edited_at,id, "+
	"each bound <RFC3339 time>,<id>, the edited_at and id of an item a page answered, the id breaking a tie "+
	"between two corrections written at one time. before keeps the items written before that item and after "+
	"those written after it, both together a window; the items come newest first, and oldest first from an "+
	"after. limit 1 to %d (default %d) and offset; total "+
	"the exact count of the items the window keeps. An after or a before that is no time and id, and an after "+
	"above the newest item, are 400 POSITION_INVALID naming the parameter and edited_at,id.",
	contracts.PostHistoryPageLimit, contracts.PostHistoryPageLimit)

func V2CommentIDs() *routing.IDRoute {
	return &routing.IDRoute{Kind: "comment", NotFound: apicode.CommentNotFound}
}

func v2MessageIDs() *routing.IDRoute {
	return &routing.IDRoute{Kind: "message", NotFound: apicode.MessageNotFound}
}

type commentReadV2Query struct {
	core.AsOfQuery  `dispatch:"private"`
	Include         []string `query:"include,comma" enum:"blocks"`
	DeliveryTarget  string   `query:"delivery_target"`
	DeliveryAttempt int      `query:"delivery_attempt"`
}

type commentThreadV2 struct {
	displaymodel.ShapedComment
	Replies []displaymodel.ShapedComment `json:"replies"`
}

func commentThreadOf(read conversationkit.CommentRead) commentThreadV2 {
	return commentThreadV2{ShapedComment: read.Comment, Replies: read.Replies}
}

type commentReadV2 struct {
	commentThreadV2
	Blocks             *displaymodel.ItemBlocks `json:"blocks,omitempty"`
	ReplacedSession    string                   `json:"replaced_session,omitempty" description:"The session that the attempt named by delivery_target and delivery_attempt went to, where the caller's own session has taken over the role from it."`
	SuggestionDecision *suggestionDecisionRead  `json:"suggestion_decision,omitempty" description:"Actor and time of the recorded suggestion acceptance or rejection, independent of the current thread resolution."`
}

type suggestionDecisionRead struct {
	Actor model.Actor `json:"actor"`
	At    string      `json:"at" format:"date-time"`
}

type CommentStateInput struct {
	State string       `json:"state"`
	Actor *model.Actor `json:"actor,omitempty"`
}

type ResolveCommentStateInput struct {
	State string       `json:"state"`
	Actor *model.Actor `json:"actor"`
}

type issueCommentsV2Query struct {
	core.AsOfQuery `dispatch:"private"`
	core.PageQuery `dispatch:"private"`
	Artifact       string `query:"artifact"`
}

type messageReadV2Query struct {
	core.AsOfQuery `dispatch:"private"`
	Include        []string `query:"include,comma" enum:"blocks"`
}

type messageThreadV2 struct {
	core.ShapedMessage `dispatch:"private"`
	Replies            []core.ShapedMessage `json:"replies"`
}

func messageThreadOf(read messageRead) messageThreadV2 {
	return messageThreadV2{ShapedMessage: read.Message, Replies: read.Replies}
}

type messageReadV2 struct {
	messageThreadV2
	Blocks          *displaymodel.ItemBlocks `json:"blocks,omitempty"`
	ReplacedSession string                   `json:"replaced_session,omitempty"`
}

type postCorrectionsV2Query struct {
	core.AsOfQuery `dispatch:"private"`
	core.PageQuery `dispatch:"private"`
	After          *string `query:"after"`
	Before         *string `query:"before"`
}

type postCorrectionV2 struct {
	ID int64 `json:"id"`
	postHistoryEntry
}

type postCorrectionsV2 struct {
	DeletedAt                   *time.Time   `json:"deleted_at"`
	DeletedBy                   *model.Actor `json:"deleted_by"`
	core.Page[postCorrectionV2] `dispatch:"private"`
}

type AcceptDeliveryStateInput struct {
	State                   string          `json:"state"`
	Actor                   *model.Actor    `json:"actor"`
	EnvoyStoredAt           json.RawMessage `json:"envoy_stored_at,omitempty"`
	PluginReceiptToAcceptMS json.RawMessage `json:"plugin_receipt_to_accept_ms,omitempty"`
	FirstHandling           string          `json:"first_handling,omitempty"`
}

type AcceptedMessageDeliveryV2 struct {
	AcceptedDelivery
	AlreadyAccepted bool `json:"already_accepted,omitempty" description:"True where an earlier request of this session accepted the attempt. A caller that got that request's answer carries nothing out. Left out otherwise."`
}

type MessageRepliesV2Query struct {
	FollowUp bool `query:"follow_up"`
}

type issueMessagesV2Query struct {
	core.AsOfQuery `dispatch:"private"`
	core.PageQuery `dispatch:"private"`
}

type agentMessagesV2Query struct {
	core.PageQuery `dispatch:"private"`
	Unread         bool `query:"unread"`
}

type agentMessageV2 struct {
	agentConversationMessage
	Replies []agentConversationMessage `json:"replies"`
	Unread  bool                       `json:"unread"`
}

type broadcastsV2Query struct {
	core.PageQuery `dispatch:"private"`
}

type createBroadcastV2Input struct {
	Body       string   `json:"body" required:"true"`
	Delivery   string   `json:"delivery" required:"true"`
	SessionIDs []string `json:"session_ids" required:"true"`
}

const CommentHeldSQL = `select exists (select 1 from comments where id = $1)`

func (s *Server) RequireCommentV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return conversationkit.Of(s.Server).RequireHeldV2(w, r, id, "comment", CommentHeldSQL, missingCommentV2(id))
}

func missingCommentV2(id string) error {
	return core.Errorf(apicode.CommentNotFound, "no comment has the id %s", id)
}

func (s *Server) requireReadCommentV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.RequireReadV2(w, r, id, missingCommentV2(id), routing.ProjectPathComment)
}

func (s *Server) requireAnsweredMessageV2(w http.ResponseWriter, r *http.Request, id string, supplied *model.Actor) bool {
	held, err := conversationkit.HeldV2(r.Context(), s.Database(), id, "message", conversationkit.MessageHeldSQL)
	switch {
	case err != nil:
		s.WriteHandlerError(w, r, err)
	case !held && s.actsAsSession(r, supplied):
		s.RefuseMissingMessage(w, r, s.Database(), conversationkit.MissingMessageV2(id))
	case !held:
		s.WriteHandlerError(w, r, conversationkit.MissingMessageV2(id))
	}
	return held
}

func (s *Server) requireReadMessageV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.RequireReadV2(w, r, id, conversationkit.MissingMessageV2(id), routing.ProjectPathMessage)
}

func (s *Server) getCommentV2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		s.WriteHandlerError(w, r, commentNotFoundV2(id))
		return
	}
	query := core.V2Query[commentReadV2Query](r)
	includeBlocks := slices.Contains(query.Include, "blocks")
	if core.RefuseAtCut(w, r, refuseBlocksAtCut(r.Context(), includeBlocks)) {
		return
	}
	decision := new(suggestionDecisionRead)
	who := s.RequestReader(r)
	read, blocks, err := s.readCommentThread(r.Context(), who, id, commentThreadOptions{
		trees: texttrees.Wanted(r), v2: true, includeBlocks: includeBlocks,
		suggestionDecision: decision,
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	replaced, err := s.commentDeliveryPredecessor(r, who, read.Comment, core.RequestSession(r), query.DeliveryTarget, query.DeliveryAttempt)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if decision.At == "" {
		decision = nil
	}
	routing.WriteJSON(w, http.StatusOK, commentReadV2{
		commentThreadV2: commentThreadOf(read), Blocks: blocks, ReplacedSession: replaced, SuggestionDecision: decision,
	})
}

func refuseBlocksAtCut(ctx context.Context, included bool) error {
	return apiform.RefuseFormAtCut(ctx, included, "include=blocks",
		"the blocks of a comment and of a message keep no past state")
}

func queueSuggestionDecision(batch *pgx.Batch, ctx context.Context, comment model.Comment, decision *suggestionDecisionRead) {
	if comment.Suggestion == nil || comment.Suggestion.Accepted == nil || comment.DeletedAt != nil {
		return
	}
	kind := "suggestion.rejected"
	if *comment.Suggestion.Accepted {
		kind = "suggestion.accepted"
	}
	batch.Queue(`
		select actor, created_at from (
			select id, actor, created_at, type, issue_key, artifact_id from public.events
			where payload->>'id' = $1 and type in ('suggestion.accepted', 'suggestion.rejected')
			offset 0
		) as decisions
		where type = $2 and issue_key is not distinct from $3::text
			and artifact_id is not distinct from $4::uuid
			and ($5::timestamptz is null or created_at <= $5)
		order by id
		limit 1
	`, comment.ID, kind, comment.IssueKey, comment.ArtifactID, conversationkit.MentionCut(ctx)).QueryRow(func(row pgx.Row) error {
		var at time.Time
		err := row.Scan(&decision.Actor, &at)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read the decision of comment %s: %w", comment.ID, err)
		}
		decision.At = apiform.Timestamp(at)
		return nil
	})
}

func readSuggestionDecision(ctx context.Context, q core.Queryer, comment model.Comment) (suggestionDecisionRead, error) {
	var decision suggestionDecisionRead
	batch := new(pgx.Batch)
	queueSuggestionDecision(batch, ctx, comment, &decision)
	err := q.SendBatch(ctx, batch).Close()
	return decision, err
}

func (s *Server) editCommentV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireReadCommentV2(w, r, r.PathValue("id")) {
		return
	}
	input := core.V2Body[EditCommentInput](r)
	actor, ok := conversationkit.Of(s.Server).CorrectionActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.editCommentAs(w, r, actor, input, nil)
}

func (s *Server) deleteCommentV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireReadCommentV2(w, r, r.PathValue("id")) {
		return
	}
	actor, ok := conversationkit.Of(s.Server).CorrectionActor(w, r, core.V2Body[core.ActorInput](r).Actor)
	if !ok {
		return
	}
	s.deleteCommentAs(w, r, actor)
}

func (s *Server) listCommentCorrectionsV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireCommentV2(w, r, r.PathValue("id")) {
		return
	}
	query := core.V2Query[postCorrectionsV2Query](r)
	window, err := correctionsWindow(&query)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.answerPostCorrectionsV2(w, r, refs.ItemComment, query, window)
}

func correctionsWindow(query *postCorrectionsV2Query) (postHistoryWindow, error) {
	window := postHistoryWindow{limit: query.Limit, offset: query.Offset, counted: true, oldestFirst: query.After != nil}
	var err error
	if window.after, err = readCorrectionPosition("after", query.After); err != nil {
		return postHistoryWindow{}, err
	}
	if window.before, err = readCorrectionPosition("before", query.Before); err != nil {
		return postHistoryWindow{}, err
	}
	return window, nil
}

func (s *Server) answerPostCorrectionsV2(w http.ResponseWriter, r *http.Request, kind refs.ItemKind, query postCorrectionsV2Query, window postHistoryWindow) {
	read, tally, err := s.postHistory(r.Context(), kind, r.PathValue("id"), window)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !tally.reached {
		s.WriteHandlerError(w, r, core.Errorf(apicode.PositionInvalid,
			"after is %q, above this log's last %s: no correction of this %s was written at or after it",
			*query.After, correctionPosition.Field, kind))
		return
	}
	items := make([]postCorrectionV2, len(read.Entries))
	for index, entry := range read.Entries {
		items[index] = postCorrectionV2{ID: entry.id, postHistoryEntry: entry}
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	for index := range items {
		reader.Body(&items[index].BodyTree, items[index].Body)
	}
	reader.Resolve()
	routing.WriteJSON(w, http.StatusOK, postCorrectionsV2{
		DeletedAt: read.DeletedAt, DeletedBy: read.DeletedBy, Page: core.NewPage(items, tally.total, query.PageQuery),
	})
}

func readCorrectionPosition(name string, raw *string) (*postHistoryPosition, error) {
	if raw == nil {
		return nil, nil
	}
	refusal := core.Errorf(apicode.PositionInvalid,
		"%s reads a post's corrections' %s, an RFC3339 time and a correction's id joined by a comma; %q is none",
		name, correctionPosition.Field, *raw)
	at, id, found := strings.Cut(*raw, ",")
	if !found {
		return nil, refusal
	}
	when, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return nil, refusal
	}
	number, err := strconv.ParseInt(id, 10, 64)
	if err != nil || number < 1 {
		return nil, refusal
	}
	return &postHistoryPosition{at: when, id: number}, nil
}

func (s *Server) createCommentDeliveryV2(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if !s.RequireCommentV2(w, r, r.PathValue("id")) {
		return
	}
	input := core.V2Body[createCommentDeliveryInput](r)
	if !human {
		var err error
		if actor, err = s.BearerSessionActor(r, actor, input.Actor); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	s.retryCommentMention(w, r, actor, input)
}

func (s *Server) replyCommentV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireCommentV2(w, r, r.PathValue("id")) {
		return
	}
	s.answerCommentDelivery(w, r, core.V2Body[commentReplyInput](r))
}

func commentStateOf(comment model.Comment) string {
	switch {
	case !comment.Resolved:
		return "open"
	case comment.Suggestion != nil && comment.Suggestion.Accepted != nil && *comment.Suggestion.Accepted:
		return "accepted"
	case comment.Suggestion != nil && comment.Suggestion.Accepted != nil:
		return "rejected"
	}
	return "resolved"
}

func commentStateSetter(comment model.Comment) apiform.Setter {
	switch {
	case !comment.Resolved:
		return apiform.NoSetterRecorded
	case comment.ResolvedBy == nil:
		return apiform.SetBy("")
	}
	return apiform.SetBy(apiform.IdentityOf(*comment.ResolvedBy))
}

func (s *Server) putCommentStateV2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.requireReadCommentV2(w, r, id) {
		return
	}
	var actor model.Actor
	var ok bool
	var sent CommentStateInput
	switch body := core.V2BodyArm(r).(type) {
	case ResolveCommentStateInput:
		sent = CommentStateInput(body)
		actor, ok = s.RequireActor(w, r, body.Actor)
	case CommentStateInput:
		sent = body
		actor, ok = conversationkit.Of(s.Server).CorrectionActor(w, r, body.Actor)
	default:
		s.WriteHandlerError(w, r, fmt.Errorf("PUT %s: the state body was decoded as %T, which no state of a comment is", r.URL.Path, body))
		return
	}
	if !ok {
		return
	}
	comment, err := conversationkit.Of(s.Server).LoadComment(r.Context(), s.Deps.Store.Pool, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	unchanged := false
	if core.GoingMutation(r.Context()) == nil {
		if unchanged, err = CommentStateUnchanged(r.Context(), s.Deps.Store.Pool, comment, sent, actor); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if unchanged {
		comment.Body = conversationkit.ShownCommentBody(r.Context(), comment.Author, comment.Body)
		shaped := texttrees.NewShapedComment(comment, texttrees.Wanted(r))
		if sent.State == "accepted" {
			routing.WriteJSON(w, http.StatusOK, AcceptedComment{ShapedComment: shaped})
			return
		}
		routing.WriteJSON(w, http.StatusOK, shaped)
		return
	}
	if err := CommentStateRefusal(comment, sent.State); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	switch sent.State {
	case "open":
		s.reopenCommentAs(w, r, actor)
	case "resolved":
		s.commentActionAs(w, r, actor, "resolve")
	case "accepted":
		s.commentActionAs(w, r, actor, "accept")
	case "rejected":
		s.commentActionAs(w, r, actor, "reject")
	default:
		s.WriteHandlerError(w, r, fmt.Errorf("PUT %s: the decoder took the state %q, which no arm of a comment's state is", r.URL.Path, sent.State))
	}
}

func suggestionDecided(comment model.Comment) bool {
	current := commentStateOf(comment)
	return current == "accepted" || current == "rejected"
}

func CommentStateUnchanged(ctx context.Context, q core.Queryer, comment model.Comment, sent CommentStateInput, actor model.Actor) (bool, error) {
	if sent.State == "open" && ReopenRefusal(comment) != nil {
		return false, nil
	}
	present, setter := sent, commentStateSetter(comment)
	present.State = commentStateOf(comment)
	if suggestionDecided(comment) {
		switch sent.State {
		case "resolved":
			present.State = "resolved"
		case present.State:
			decision, err := readSuggestionDecision(ctx, q, comment)
			if err != nil {
				return false, err
			}
			setter = apiform.SetBy(apiform.IdentityOf(decision.Actor))
		}
	}
	return apiform.ChangesNothing(sent, present, setter, apiform.IdentityOf(actor)), nil
}

func CommentStateRefusal(comment model.Comment, state string) error {
	if state == "resolved" && suggestionDecided(comment) {
		return core.Errorf(apicode.AlreadyActioned, "suggestion has already been actioned")
	}
	return nil
}

func (s *Server) issueCommentsV2ETag(who model.Actor, key, artifactFilter string, basis conversationkit.CommentListBasis, page string, trees bool) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "version=v2\nissue=%s\ncreated=%d\nfilter=%s\nwatermark=%d\nraised_by=%d@%d\nstorage=%s\nlast_seq=%d\n%s\n",
		key, basis.CreatedAt.UnixMicro(), artifactFilter, basis.Watermark, basis.RaisedBy, basis.Epoch, basis.Storage, basis.LastSeq, page)
	core.WriteReader(hash, who)
	if basis.Sight != "" {
		_, _ = fmt.Fprintf(hash, "sight=%s\n", basis.Sight)
	}
	return s.ListETag(hash, trees)
}

func (s *Server) listIssueCommentsV2(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	query := core.V2Query[issueCommentsV2Query](r)
	artifact := strings.TrimSpace(query.Artifact)
	owner := core.IssueOwner(key)
	trees := texttrees.Wanted(r)
	read := func() (any, error) {
		listed, err := conversationkit.Of(s.Server).CommentPageV2(r.Context(), core.EveryReader, who, owner, artifact, query.PageQuery)
		if err != nil {
			return nil, err
		}
		if _, err := conversationkit.Of(s.Server).CommentsAtTheCut(r.Context(), listed.Items, asof.ElementsOf("/items"), trees); err != nil {
			return nil, err
		}
		reader := s.ReadDisplayTrees(r.Context(), trees)
		reads := texttrees.ShapedComments(listed.Items, reader)
		reader.Resolve()
		return core.NewPage(reads, listed.Total, query.PageQuery), nil
	}
	if cut, atCut := asof.CutFrom(r.Context()); atCut {
		if !s.RequireIssueV2(w, r, key) {
			return
		}
		past, err := read()
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		s.WritePastListAnswer(w, r, cut, past, trees)
		return
	}
	basis, err := conversationkit.Of(s.Server).ReadCommentListBasis(r.Context(), owner)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !basis.OwnerHeld {
		s.WriteHandlerError(w, r, core.Errorf(apicode.IssueNotFound, "no issue %s", key))
		return
	}
	etag := s.issueCommentsV2ETag(who, key, artifact, basis, fmt.Sprintf("limit=%d\noffset=%d", query.Limit, query.Offset), trees)
	conversationkit.Of(s.Server).AnswerCommentListV2(w, r, commentListV2Route, key, etag, basis, read)
}

func (s *Server) createIssueCommentV2(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.CommentRecovery]) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	conversationkit.Of(s.Server).ValidateAndWriteComment(w, r, core.IssueOwner(key), core.V2Body[core.CommentInput](r), recovery)
}

func (s *Server) getMessageV2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	includeBlocks := slices.Contains(core.V2Query[messageReadV2Query](r).Include, "blocks")
	if core.RefuseAtCut(w, r, refuseBlocksAtCut(r.Context(), includeBlocks)) {
		return
	}
	if !conversationkit.Of(s.Server).RequireMessageV2(w, r, id) {
		return
	}
	read, ok := s.readableThreadAs(w, r, id, core.RequestSession(r), conversationkit.ErrMessageMissing)
	if !ok {
		return
	}
	messagesAtTheCut(r.Context(), []messageRead{read}, func(int) string { return "" }, "", texttrees.Wanted(r))
	answer := messageReadV2{messageThreadV2: messageThreadOf(read), ReplacedSession: read.ReplacedSession}
	if includeBlocks {
		blocks, err := s.itemBlocks(r.Context(), s.RequestReader(r), refs.ItemMessage, id)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		s.withItemBlockTrees(r, &blocks)
		answer.Blocks = &blocks
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) editMessageV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireReadMessageV2(w, r, r.PathValue("id")) {
		return
	}
	input := core.V2Body[EditMessageInput](r)
	actor, ok := conversationkit.Of(s.Server).CorrectionActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.editMessageAs(w, r, actor, input)
}

func (s *Server) deleteMessageV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireReadMessageV2(w, r, r.PathValue("id")) {
		return
	}
	actor, ok := conversationkit.Of(s.Server).CorrectionActor(w, r, core.V2Body[core.ActorInput](r).Actor)
	if !ok {
		return
	}
	s.deleteMessageAs(w, r, actor)
}

func (s *Server) listMessageCorrectionsV2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !conversationkit.Of(s.Server).RequireMessageV2(w, r, id) {
		return
	}
	query := core.V2Query[postCorrectionsV2Query](r)
	window, err := correctionsWindow(&query)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if _, ok := s.readableThreadAs(w, r, id, core.RequestSession(r), conversationkit.ErrMessageMissing); !ok {
		return
	}
	s.answerPostCorrectionsV2(w, r, refs.ItemMessage, query, window)
}

func (s *Server) createMessageDeliveryV2(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if !conversationkit.Of(s.Server).RequireMessageV2(w, r, r.PathValue("id")) {
		return
	}
	input := core.V2Body[createDeliveryInput](r)
	if !human {
		var err error
		if actor, err = s.BearerSessionActor(r, actor, input.Actor); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	s.retryMessageDelivery(w, r, actor, input.Delivery)
}

func (s *Server) putDeliveryStateV2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	body := core.V2Body[AcceptDeliveryStateInput](r)
	if !s.requireAnsweredMessageV2(w, r, id, body.Actor) {
		return
	}
	if _, ok := s.deliveryAttemptV2(w, r, id, r.PathValue("attempt")); !ok {
		return
	}
	actor, ok := s.RequireActor(w, r, body.Actor)
	if !ok {
		return
	}
	storedAt, elapsedMs := acceptTimingOf(body.EnvoyStoredAt, body.PluginReceiptToAcceptMS)
	s.acceptDeliveryAs(w, r, actor, storedAt, elapsedMs, acceptReceipt{saved: body.State == "saved", token: body.FirstHandling}, s.answerRepeatedAcceptV2)
}

func (s *Server) answerRepeatedAcceptV2(w http.ResponseWriter, r *http.Request, tx pgx.Tx, message model.Message, number int) {
	attempt, err := conversationkit.LoadMessageDeliveryAttempt(r.Context(), tx, message.ID, number)
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the accepted attempt: %w", err))
		return
	}
	if err := tx.Rollback(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, AcceptedMessageDeliveryV2{
		AcceptedDelivery: AcceptedDelivery{MessageDelivery: attempt, Body: message.Body},
		AlreadyAccepted:  true,
	})
}

func (s *Server) deliveryAttemptV2(w http.ResponseWriter, r *http.Request, messageID, number string) (model.MessageDelivery, bool) {
	missing := core.Errorf(apicode.DeliveryNotFound, "message %s has no delivery attempt %s", messageID, number)
	attempt, err := strconv.Atoi(number)
	if err != nil || attempt < 1 || !core.FitsIntegerColumn(attempt) {
		s.WriteHandlerError(w, r, missing)
		return model.MessageDelivery{}, false
	}
	read, err := conversationkit.LoadReadersAttempt(r.Context(), s.Deps.Store.Pool, messageID, attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		s.WriteHandlerError(w, r, missing)
		return model.MessageDelivery{}, false
	}
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the delivery attempt: %w", err))
		return model.MessageDelivery{}, false
	}
	return read, true
}

func (s *Server) replyMessageV2(w http.ResponseWriter, r *http.Request) {
	id, body := r.PathValue("id"), core.V2Body[MessageReplyInput](r)
	asked, err := s.definitionAsksCaller(r, id, body.Actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !asked && !s.requireAnsweredMessageV2(w, r, id, body.Actor) {
		return
	}
	s.answerMessageDelivery(w, r, body, core.V2Query[MessageRepliesV2Query](r).FollowUp, nil)
}

func (s *Server) listIssueMessagesV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	query := core.V2Query[issueMessagesV2Query](r).PageQuery
	roots, err := s.issueRootMessages(r.Context(), key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	listed := core.PageOf(roots, query)
	reads, err := s.hydrateMessageThreads(r.Context(), s.RequestReader(r), listed.Items, texttrees.Wanted(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	messagesAtTheCut(r.Context(), reads, asof.ElementsOf("/items"), "", texttrees.Wanted(r))
	items := make([]messageThreadV2, len(reads))
	for index, read := range reads {
		items[index] = messageThreadOf(read)
	}
	routing.WriteJSON(w, http.StatusOK, core.NewPage(items, listed.Total, query))
}

func (s *Server) createIssueMessageV2(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.MessageRecovery]) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	s.postIssueMessage(w, r, actor, human, core.V2Body[core.CreateMessageInput](r), recovery)
}

func (s *Server) listAgentMessagesV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	sessionID := strings.TrimSpace(r.PathValue("session_id"))
	if sessionID == "" {
		core.WriteError(w, r, apicode.MessageInput, "session id is required")
		return
	}
	query := core.V2Query[agentMessagesV2Query](r)
	reads, total, err := s.agentConversations(r.Context(), actor, sessionID, &query, texttrees.Wanted(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	items := make([]agentMessageV2, len(reads))
	for index := range reads {
		read := &reads[index]
		items[index] = agentMessageV2{
			agentConversationMessage: read.Message,
			Replies:                  read.Replies,
			Unread:                   read.Unread,
		}
	}
	routing.WriteJSON(w, http.StatusOK, core.NewPage(items, total, query.PageQuery))
}

func (s *Server) createAgentMessageV2(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.MessageRecovery]) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	s.sendAgentMessage(w, r, actor, core.V2Body[CreateAgentMessageInput](r), recovery)
}

func (s *Server) listBroadcastsV2(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ActingPerson(w, r); !ok {
		return
	}
	query := core.V2Query[broadcastsV2Query](r).PageQuery
	total, err := s.countBroadcasts(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("count the broadcasts: %w", err))
		return
	}
	summaries, err := s.broadcastSummaries(r.Context(), texttrees.Wanted(r), query.Limit, query.Offset)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.NewPage(summaries, total, query))
}

func (s *Server) createBroadcastV2(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.BroadcastRecovery]) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	input := core.V2Body[createBroadcastV2Input](r)
	s.sendBroadcast(w, r, actor, input.Body, input.Delivery, input.SessionIDs, recovery)
}

var (
	RecoveryUnreadableRefusal = apicode.Refusal{Condition: apicode.RecoveryOfALaterBuild, Code: apicode.RecoveryUnreadable}
)

func MessageWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{
		core.UndeclaredKeyRefusal, conversationkit.MessageInvalidRefusal, conversationkit.MessageInputRefusal, core.ValuePastBoundRefusal,
		conversationkit.BodyDecisionBlockRefusal, core.PostDeletedRefusal, core.TargetMissingRefusal, core.QuoteAmbiguousRefusal,
	}, more...)
}

const MessageThreadText = "Each thread is one row: its root message's own fields at top level, with the root's delivery " +
	"attempts in deliveries, and replies, every message replying to it, oldest first, each with its own attempts."
