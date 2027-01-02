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
	deleteRacedSendRefusal        = apicode.Refusal{Condition: apicode.DeleteRacedSend, Code: apicode.DeleteContended}
	commentDocumentMissingRefusal = apicode.Refusal{Condition: apicode.CommentDocumentMissing, Code: apicode.NotFound}
	replyNotRecipientRefusal      = apicode.Refusal{Condition: apicode.ReplyNotTheRecipient, Code: apicode.ReplyForbidden}
	CorrectionOfDirectRefusal     = apicode.Refusal{Condition: apicode.CorrectionOfDirectMessage, Code: apicode.NotAnIssueMessage}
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

type commentReadV2Query struct {
	Include []string `query:"include,comma" enum:"blocks"`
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
	SuggestionDecision *suggestionDecisionRead  `json:"suggestion_decision,omitempty" description:"Actor and time of the recorded suggestion acceptance or rejection, independent of the current thread resolution."`
	MovedTo            string                   `json:"moved_to,omitempty" description:"The canonical dispatch:// address of the item this comment became by a change of its kind, the last of a chain of such changes; absent where its kind never changed or the caller may not see that item."`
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
	core.PageQuery `dispatch:"private"`
	Artifact       string `query:"artifact"`
}

type postCorrectionsV2Query struct {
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

type broadcastsV2Query struct {
	core.PageQuery `dispatch:"private"`
}

type createBroadcastV2Input struct {
	Body       string   `json:"body" required:"true"`
	Delivery   string   `json:"delivery" required:"true"`
	SessionIDs []string `json:"session_ids" required:"true"`
}

func (s *Server) RequireCommentV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return conversationkit.Of(s.Server).RequireHeldV2(w, r, id, "comment", core.CommentHeldSQL, missingCommentV2(id))
}

func missingCommentV2(id string) error {
	return core.Errorf(apicode.CommentNotFound, "no comment has the id %s", id)
}

func (s *Server) requireReadCommentV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.RequireReadV2(w, r, id, missingCommentV2(id), routing.ProjectPathComment)
}

func (s *Server) getCommentV2(w http.ResponseWriter, r *http.Request) {
	if !s.AdmitsDirectPostRead(w, r) {
		return
	}
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		s.WriteHandlerError(w, r, commentNotFoundV2(id))
		return
	}
	includeBlocks := slices.Contains(core.V2Query[commentReadV2Query](r).Include, "blocks")
	decision, movedTo := new(suggestionDecisionRead), new(string)
	read, blocks, err := s.readCommentThread(r.Context(), s.RequestReader(r), id, commentThreadOptions{
		trees: texttrees.Wanted(r), v2: true, includeBlocks: includeBlocks,
		suggestionDecision: decision, movedTo: movedTo,
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if decision.At == "" {
		decision = nil
	}
	routing.WriteJSON(w, http.StatusOK, commentReadV2{
		commentThreadV2: commentThreadOf(read), Blocks: blocks, SuggestionDecision: decision, MovedTo: *movedTo,
	})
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
	if s.RefusedDirectPostWrite(w, r) {
		return
	}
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
	if s.RefusedDirectPostWrite(w, r) {
		return
	}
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
	if !s.AdmitsDirectPostRead(w, r) {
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

const answeredHeldSQL = `select exists (select 1 from comments where id = $1) or exists (select 1 from definitions where id = $1)`

func (s *Server) replyCommentV2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !conversationkit.Of(s.Server).RequireHeldV2(w, r, id, "comment", answeredHeldSQL, missingCommentV2(id)) {
		return
	}
	s.answerCommentDelivery(w, r, core.V2Body[CommentReplyInput](r), core.V2Query[commentRepliesV2Query](r).FollowUp, nil)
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
	if s.RefusedDirectPostWrite(w, r) {
		return
	}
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
	_, _ = fmt.Fprintf(hash, "version=v2\nissue=%s\ncreated=%d\nfilter=%s\nwatermark=%d\nraised_by=%d@%d\nstorage=%s\nlast_seq=%d\nowed=%s\n%s\n",
		key, basis.CreatedAt.UnixMicro(), artifactFilter, basis.Watermark, basis.RaisedBy, basis.Epoch, basis.Storage, basis.LastSeq, basis.Owed, page)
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
	basis, err := conversationkit.Of(s.Server).ReadCommentListBasis(r.Context(), owner)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !basis.OwnerHeld {
		s.WriteHandlerError(w, r, core.Errorf(apicode.IssueNotFound, "no issue %s", key))
		return
	}
	trees := texttrees.Wanted(r)
	etag := s.issueCommentsV2ETag(who, key, artifact, basis, fmt.Sprintf("limit=%d\noffset=%d", query.Limit, query.Offset), trees)
	conversationkit.Of(s.Server).AnswerCommentListV2(w, r, commentListV2Route, key, etag, basis, func() (any, error) {
		return conversationkit.Of(s.Server).CommentListPageV2(r.Context(), who, owner, artifact, key, trees, basis, query.PageQuery)
	})
}

func (s *Server) createIssueCommentV2(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.CommentRecovery]) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	conversationkit.Of(s.Server).ValidateAndWriteComment(w, r, core.IssueOwner(key), core.V2Body[core.CommentInput](r), nil, recovery)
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
