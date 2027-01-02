package conversations

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *Server) lockedComment(ctx context.Context, tx pgx.Tx, id string) (model.Comment, error) {
	_, open, err := s.lockOwnerOfComment(ctx, tx, id)
	if err != nil {
		return model.Comment{}, err
	}
	if err := core.RefuseClosed(open, core.RefusedWhenClosed); err != nil {
		return model.Comment{}, err
	}
	comment, err := conversationkit.Of(s.Server).LoadComment(ctx, tx, id)
	if err != nil {
		return model.Comment{}, err
	}
	return comment, core.ClaimCommented(tx, comment)
}

func (s *Server) lockedCommentAllowingClosed(ctx context.Context, tx pgx.Tx, id string) (model.Comment, store.OwnerLock, error) {
	lock, _, err := s.lockOwnerOfComment(ctx, tx, id)
	if err != nil {
		return model.Comment{}, store.OwnerLock{}, err
	}
	comment, err := conversationkit.Of(s.Server).LoadComment(ctx, tx, id)
	return comment, lock, err
}

func (s *Server) requireCommentReads(w http.ResponseWriter, r *http.Request) bool {
	return s.RequireCallerReads(w, r, pgx.ErrNoRows, routing.ProjectPathComment)
}

func (s *Server) beginCommentCorrection(ctx context.Context, id string, actor model.Actor, verb string) (pgx.Tx, model.Comment, error) {
	var comment model.Comment
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		comment, _, err = s.lockedCommentAllowingClosed(ctx, tx, id)
		if err == nil {
			err = s.claimMarked(ctx, tx, comment)
		}
		if err == nil && verb == "delete" {
			err = LockSuggestionPlanHolder(ctx, tx, comment)
		}
		return err
	})
	if err != nil {
		return nil, model.Comment{}, err
	}
	if err := CommentCorrectionRefusal(comment, actor, verb); err != nil {
		_ = tx.Rollback(ctx)
		return nil, model.Comment{}, err
	}
	return tx, comment, nil
}

func CommentCorrectionRefusal(comment model.Comment, writer model.Actor, verb string) error {
	if err := notTheAuthorRefusal("comment", verb, comment.Author, writer); err != nil {
		return err
	}
	if comment.DeletedAt != nil {
		return core.DeletedPostError(refs.ItemComment)
	}
	return nil
}

func notTheAuthorRefusal(kind, verb string, author, writer model.Actor) error {
	if author.SameAs(writer) {
		return nil
	}
	return core.Errorf(apicode.NotAuthor,
		"only the %s author may %s it: Dispatch records %s as its author, and this request writes as %s",
		kind, verb, writerNamed(author), writerNamed(writer))
}

func writerNamed(actor model.Actor) string {
	switch actor.Kind {
	case "user":
		return "person " + model.CanonicalLogin(actor.ID)
	case "session":
		return "session " + actor.ID
	}
	return actor.Kind + " " + actor.ID
}

func (s *Server) lockOwnerOfComment(ctx context.Context, tx pgx.Tx, id string) (store.OwnerLock, bool, error) {
	unlockedComment, err := conversationkit.Of(s.Server).LoadComment(ctx, tx, id)
	if err != nil {
		return store.OwnerLock{}, false, err
	}
	lock, _, open, err := core.HoldOwner(ctx, tx, core.OwnerOf(unlockedComment.IssueKey, unlockedComment.ArtifactID), core.ReadsDeleted)
	return lock, open, err
}

func (s *Server) resolveComment(w http.ResponseWriter, r *http.Request) {
	s.commentAction(w, r, "resolve")
}

func (s *Server) acceptComment(w http.ResponseWriter, r *http.Request) {
	s.commentAction(w, r, "accept")
}

func (s *Server) rejectComment(w http.ResponseWriter, r *http.Request) {
	s.commentAction(w, r, "reject")
}

func (s *Server) reopenComment(w http.ResponseWriter, r *http.Request) {
	s.commentAction(w, r, "reopen")
}

func (s *Server) reopenCommentAs(w http.ResponseWriter, r *http.Request, actor model.Actor) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.reopenCommentAs(w, r, actor)
	}) {
		return
	}
	if !s.requireCommentReads(w, r) {
		return
	}
	var comment model.Comment
	tx, err := s.BeginInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		comment, err = s.lockedComment(ctx, tx, r.PathValue("id"))
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.Deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	if err := ReopenRefusal(comment); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	artifactName, err := conversationkit.Of(s.Server).CommentArtifactName(r.Context(), tx, comment)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := conversationkit.QueueReopen(ledger, &comment); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := s.projectThreadMark(documentCtx, tx, ledger, comment, actor); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	payload, err := conversationkit.Of(s.Server).CommentEventPayload(r.Context(), tx, ledger, &comment, artifactName, conversationkit.CommentEventThread{}, model.ReferenceChanges{})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	event, err := s.QueueEvent(ledger, model.CommentReopened.New(
		core.OwnerOf(comment.IssueKey, comment.ArtifactID).Event(actor), actor, payload,
	))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	comment, err = s.hydrateWrittenComment(r.Context(), tx, ledger, actor, comment)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := ledger.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.PublishAt(r.Context(), ledger.CommittedAt(), *event)
	routing.WriteJSON(w, http.StatusOK, texttrees.NewShapedComment(comment, texttrees.Wanted(r)))
}

func ReopenRefusal(comment model.Comment) error {
	if comment.ReplyTo != nil || comment.AskID != nil {
		return core.Errorf(apicode.InvalidComment, "reopen the thread root")
	}
	return nil
}

type EditCommentInput struct {
	Body          string               `json:"body" required:"true"`
	Actor         *model.Actor         `json:"actor"`
	BaseRevision  *int                 `json:"base_revision"`
	Blocks        []itemblocks.Carried `json:"blocks"`
	WordsRevision *string              `json:"words_revision" description:"The revision of the comment's words that the edit was made over, as the conversation tree read's words_revision or the answer of the last edit gave it. An edit that names another one than the comment has now is refused 409 NODE_CHANGED and stores nothing; one that names none is written over whatever the comment holds."`
}

func (input EditCommentInput) CarriedEdit() *refs.CarriedEdit {
	if input.Blocks == nil {
		return nil
	}
	return &refs.CarriedEdit{BaseRevision: *input.BaseRevision, Blocks: input.Blocks}
}

func (s *Server) editComment(w http.ResponseWriter, r *http.Request) {
	if !core.RequireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
		return
	}
	var input EditCommentInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actor, ok := conversationkit.Of(s.Server).CorrectionActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.editCommentAs(w, r, actor, input, nil)
}

func (s *Server) editCommentAs(w http.ResponseWriter, r *http.Request, actor model.Actor, input EditCommentInput, match *ifMatch) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.editCommentAs(w, r, actor, input, match)
	}) {
		return
	}
	input.Body = pmdoc.LineFeeds(input.Body)
	if err := EditCommentRefusal(input, match != nil); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !s.requireCommentReads(w, r) {
		return
	}
	edited, err := s.editText(r.Context(), r.PathValue("id"), actor, input, match, false)
	switch {
	case err != nil:
		s.WriteHandlerError(w, r, CarriedBlocksRefusal(err))
	case edited.body != nil:
		texttrees.ShapeBuilt(texttrees.Wanted(r), edited.body.Shape)
		writeCommentBody(w, *edited.body)
	default:
		routing.WriteJSON(w, http.StatusOK, displaymodel.EditedComment{
			ShapedComment: texttrees.NewShapedComment(edited.comment, texttrees.Wanted(r)), WordsRevision: edited.wordsRevision,
		})
	}
}

type editedText struct {
	comment       model.Comment
	wordsRevision string
	body          *commentBodyV2
	stands        bool
}

// editText writes input over the words of the comment id. match holds the edit to an ETag of the comment's body, and the
// answer is then that body. equalStands makes an edit that changes nothing write nothing: its answer says stands alone.
func (s *Server) editText(ctx context.Context, id string, actor model.Actor, input EditCommentInput, match *ifMatch, equalStands bool) (editedText, error) {
	var parties threads.Parties
	threads.ReadParties(&parties, map[string]struct{}{}, pmdoc.ReadBodyPartyReferences(input.Body, s.Deps.Origins))
	tx, comment, err := s.beginCommentCorrection(ctx, id, actor, "edit")
	if err != nil {
		return editedText{}, err
	}
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	if input.WordsRevision != nil {
		if err := refs.RefuseChangedWords(ctx, tx, refs.ItemComment, comment.ID, *input.WordsRevision); err != nil {
			return editedText{}, err
		}
	}
	if match != nil {
		present, err := commentBodyPrecondition(ctx, tx, comment, *match)
		if err != nil {
			return editedText{}, err
		}
		input.BaseRevision = &present.revision
		if commentBodyUnchanged(actor, comment, input, present) {
			return editedText{body: &present}, nil
		}
	}
	if equalStands && input.Body == comment.Body {
		present, err := readCommentBody(ctx, tx, comment.ID)
		if err != nil {
			return editedText{}, err
		}
		if commentBodyUnchanged(actor, comment, input, present) {
			return editedText{stands: true}, nil
		}
	}
	carried := input.CarriedEdit()
	documentCtx = docs.WithCommentMarks(documentCtx)
	artifactName, err := conversationkit.Of(s.Server).CommentArtifactName(ctx, tx, comment)
	if err != nil {
		return editedText{}, err
	}
	existingMentionsMap, err := s.loadCommentMentions(ctx, tx, []string{comment.ID})
	if err != nil {
		return editedText{}, err
	}
	existingMentions := existingMentionsMap[comment.ID]
	existingTargets := make(map[string]struct{}, len(existingMentions))
	for _, m := range existingMentions {
		existingTargets[m.Target] = struct{}{}
	}
	var addedMentions []model.Mention
	for _, target := range parties.Targets {
		if len(existingMentions)+len(addedMentions) >= maxCommentMentions {
			break
		}
		if _, had := existingTargets[target]; had {
			continue
		}
		addedMentions = append(addedMentions, conversationkit.MentionForTarget(target, "steer"))
	}
	allMentions := append(slices.Clone(existingMentions), addedMentions...)
	slices.SortFunc(allMentions, func(a, b model.Mention) int {
		return strings.Compare(a.Target, b.Target)
	})
	editedAt, err := ledger.Now(ctx)
	if err != nil {
		return editedText{}, err
	}
	if err := core.QueueExec(ledger, `
		update comments
		set body = $2, edited_at = $3
		where id = $1
	`, comment.ID, input.Body, editedAt); err != nil {
		return editedText{}, err
	}
	previousBody := comment.Body
	comment.Body = input.Body
	comment.EditedAt = apiform.TimestampPtr(&editedAt)
	comment.Mentions = allMentions
	addedAttempts := make([]model.CommentDelivery, len(addedMentions))
	for index, mention := range addedMentions {
		if err := core.QueueExec(ledger, `
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id, added_at)
			values ($1, $2, $3, $4, $5)
		`, comment.ID, mention.Target, mention.Delivery, mention.SessionID, editedAt); err != nil {
			return editedText{}, err
		}
		if err := conversationkit.QueueMentionAttempt(ledger, comment.ID, mention, &addedAttempts[index]); err != nil {
			return editedText{}, err
		}
	}
	if err := queuePostBodyHistory(ledger, refs.ItemComment, comment.ID, previousBody, actor); err != nil {
		return editedText{}, err
	}
	referenceChanges, err := s.queueEditedItemReferences(ctx, tx, ledger, comment.Author, refs.ItemComment, comment.ID, previousBody, comment.Body, editedAt, carried)
	if err != nil {
		return editedText{}, err
	}
	if err := s.projectThreadMark(documentCtx, tx, ledger, comment, actor); err != nil {
		return editedText{}, err
	}
	var commentNode graphstore.Uncaused
	if previousBody != comment.Body {
		if commentNode, err = planCommentChangedForRun(ctx, tx, comment, editedAt, actor); err != nil {
			return editedText{}, err
		}
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, commentNode)
			return nil
		}); err != nil {
			return editedText{}, err
		}
	}
	payload, logins, err := s.commentCorrectionPayload(ctx, tx, ledger, &comment, artifactName, referenceChanges)
	if err != nil {
		return editedText{}, err
	}
	event, err := s.QueueLoggedEvent(ledger, model.CommentEdited.New(
		core.OwnerOf(comment.IssueKey, comment.ArtifactID).Event(actor), actor, payload,
	), logins, "comment", comment.ID)
	if err != nil {
		return editedText{}, err
	}
	var intentIDs []string
	if len(addedMentions) > 0 {
		err := conversationkit.QueueMentionIntents(ledger, comment, addedMentions, &intentIDs)
		if err == nil {
			err = s.Hooks.RunBeforeCommentCommit(ctx, ledger, tx, comment.ID, &intentIDs)
		}
		if err != nil {
			return editedText{}, err
		}
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, commentNode, graphstore.LatestEvent)
		return nil
	}); err != nil {
		return editedText{}, err
	}
	if match != nil {
		var written commentBodyV2
		if err := ledger.CommitReading(ctx, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			written, err = readCommentBody(ctx, tx, comment.ID)
			return err
		}); err != nil {
			return editedText{}, err
		}
		s.PublishAt(ctx, ledger.CommittedAt(), *event)
		conversationkit.Of(s.Server).StoreBodyDisplayTrees(ctx, comment.ID, input.Body)
		return editedText{body: &written}, nil
	}
	hydrated, err := s.hydrateCommentDeliveriesAndReplies(ctx, tx, actor, []model.Comment{comment})
	if err != nil {
		return editedText{}, err
	}
	comment = hydrated[0]
	comment.Anchor = conversationkit.AnchorTheWriteLeft(ledger, comment.ID, comment.Anchor)
	var wordsRevision string
	if err := queueWordsRevision(ledger, comment.ID, &wordsRevision); err != nil {
		return editedText{}, err
	}
	if err := ledger.Commit(ctx); err != nil {
		return editedText{}, err
	}
	if len(addedMentions) > 0 {
		comment.Deliveries = append(comment.Deliveries, addedAttempts...)
		slices.SortFunc(comment.Deliveries, func(a, b model.CommentDelivery) int {
			if cmp := strings.Compare(a.Target, b.Target); cmp != 0 {
				return cmp
			}
			return a.Attempt - b.Attempt
		})
	}
	s.PublishAt(ctx, ledger.CommittedAt(), *event)
	conversationkit.Of(s.Server).StoreBodyDisplayTrees(ctx, comment.ID, input.Body)
	return editedText{comment: comment, wordsRevision: wordsRevision}, nil
}

func EditCommentRefusal(input EditCommentInput, preconditioned bool) error {
	if strings.TrimSpace(input.Body) == "" {
		return core.Errorf(apicode.InvalidComment, "comment body is required")
	}
	if err := core.BlockBoundError(itemblocks.Check("body", input.Body)); err != nil {
		return err
	}
	if input.Blocks != nil && input.BaseRevision == nil && !preconditioned {
		return core.Errorf(apicode.InvalidComment, "blocks: requires base_revision, the comment's revision the blocks were read at")
	}
	return nil
}

func CarriedBlocksRefusal(err error) error {
	if carriedErr := (*itemblocks.CarriedError)(nil); errors.As(err, &carriedErr) {
		return core.Errorf(apicode.InvalidComment, "%s", carriedErr.Error())
	}
	return err
}

func planCommentChangedForRun(ctx context.Context, tx pgx.Tx, comment model.Comment, at time.Time, by model.Actor) (graphstore.Uncaused, error) {
	if store.RunOf(ctx) == "" {
		return graphstore.Uncaused{}, nil
	}
	stored, project, parties, err := graphstore.CommentScopeOf(ctx, tx, comment.ID, comment.IssueKey, comment.ArtifactID)
	if err != nil || !stored {
		return graphstore.Uncaused{}, err
	}
	return graphstore.PlanChangedForRun(ctx, at, by, func() (graphstore.Node, error) {
		node, _ := graphstore.CommentFacts(nil, comment.ID, comment.Author, comment.CreatedAt, graphstore.NoEvent, "", "", project, parties)
		return node, nil
	})
}

func recordOrphanedCommentAnchor(ledger *docs.Ledger, comment *model.Comment) error {
	comment.Anchor.Orphaned = true
	return core.QueueExec(ledger, `
		update comments set anchor = jsonb_set(anchor, '{orphaned}', to_jsonb(true)) where id = $1
	`, comment.ID)
}

func (s *Server) queueOrphanedAnchorEvent(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, comment model.Comment, actor model.Actor) (*model.Event, error) {
	build, err := conversationkit.Of(s.Server).CommentAnchorRefreshEvent(ctx, tx, comment, actor, true)
	if err != nil {
		return nil, err
	}
	event, err := build(model.AnchorRefresh{Anchor: *comment.Anchor, OrphanedBefore: false})
	if err != nil {
		return nil, err
	}
	return s.QueueEvent(ledger, event)
}

func (s *Server) settleBeforeDecision(ctx context.Context, id string) error {
	comment, err := conversationkit.Of(s.Server).LoadComment(ctx, s.Database(), id)
	if err != nil || comment.Anchor == nil || comment.Suggestion == nil {
		return err
	}
	settling := store.AsideFromRequest(core.OutlivingTheClientOf(ctx))
	if err := s.Deps.Docs.SettleDocument(settling, comment.Anchor.ArtifactID); err != nil {
		slog.Warn("dispatch: decide a suggestion on a document that did not settle first",
			"comment", comment.ID, "artifact", comment.Anchor.ArtifactID, "error", docs.LoggedError(err))
	}
	return core.FenceRefusal(ctx)
}

func (s *Server) commentAction(w http.ResponseWriter, r *http.Request, action string) {
	if !core.RequireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
		return
	}
	var input core.ActorInput
	if !s.DecodeOptionalJSON(w, r, &input) {
		return
	}
	var actor model.Actor
	var ok bool
	if action == "resolve" {
		actor, ok = s.RequireActor(w, r, input.Actor)
	} else {
		actor, ok = conversationkit.Of(s.Server).CorrectionActor(w, r, input.Actor)
	}
	if !ok {
		return
	}
	if action == "reopen" {
		s.reopenCommentAs(w, r, actor)
		return
	}
	s.commentActionAs(w, r, actor, action)
}

func (s *Server) commentActionAs(w http.ResponseWriter, r *http.Request, actor model.Actor, action string) {
	if !s.requireCommentReads(w, r) {
		return
	}
	if action != "resolve" && core.GoingMutation(r.Context()) == nil {
		if err := s.settleBeforeDecision(r.Context(), r.PathValue("id")); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	act := func(w http.ResponseWriter, r *http.Request) { s.commentActionUnderSchema(w, r, actor, action) }
	if !s.AnsweredUnderWriteSchema(w, r, act) {
		act(w, r)
	}
}

func (s *Server) commentActionUnderSchema(w http.ResponseWriter, r *http.Request, actor model.Actor, action string) {
	if action == "accept" {
		var ok bool
		if r, ok = documentkit.Of(s.Server).WithDocumentWriter(w, r); !ok {
			return
		}
	}
	comment, lost, err := s.actOnThread(r.Context(), r.PathValue("id"), actor, action, nil)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	shaped := texttrees.NewShapedComment(comment, texttrees.Wanted(r))
	if action == "accept" {
		routing.WriteJSON(w, http.StatusOK, AcceptedComment{ShapedComment: shaped, Lost: lost})
		return
	}
	routing.WriteJSON(w, http.StatusOK, shaped)
}

func (s *Server) actOnThread(ctx context.Context, id string, actor model.Actor, action string, wordsRevision *string) (model.Comment, *bool, error) {
	mutation := core.GoingMutation(ctx)
	var comment model.Comment
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		err := mutation.PrepareIssueWrite(ctx, tx)
		if err == nil {
			comment, err = s.lockedComment(ctx, tx, id)
		}
		if err == nil && action != "resolve" {
			err = LockSuggestionPlanHolder(ctx, tx, comment)
		}
		return err
	})
	if err != nil {
		return model.Comment{}, nil, err
	}
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	rejection := core.GoingKept{Status: http.StatusOK}
	var keep func(context.Context, pgx.Tx) error
	if mutation != nil {
		effect := mutation.Reject
		if action != "reject" || effect == nil || effect.Comment != comment.ID ||
			comment.IssueKey == nil || *comment.IssueKey != effect.Item {
			return model.Comment{}, nil, core.ErrGoingMutation
		}
		keep = func(ctx context.Context, tx pgx.Tx) error {
			return mutation.Keep(ctx, tx, rejection)
		}
		if comment.DeletedAt != nil || comment.Resolved || comment.Suggestion == nil ||
			comment.Suggestion.Accepted != nil || comment.Anchor == nil || comment.Anchor.Orphaned {
			rejection.SuggestionKept = true
			if err := ledger.CommitReading(ctx, keep); err != nil {
				return model.Comment{}, nil, err
			}
			return comment, nil, nil
		}
		if comment.Anchor.ArtifactID != effect.Artifact || comment.Anchor.MarkID != comment.ID {
			return model.Comment{}, nil, core.ErrGoingMutation
		}
		documentCtx = docs.WithReplacementRejection(documentCtx)
	}
	artifactName, err := conversationkit.Of(s.Server).CommentArtifactName(ctx, tx, comment)
	if err != nil {
		return model.Comment{}, nil, err
	}
	projectionKind := ""
	declared := model.CommentResolved
	resolvedBy, err := core.EncodeJSON(actor)
	if err != nil {
		return model.Comment{}, nil, err
	}
	switch action {
	case "resolve":
		kind, kindErr := conversationkit.Of(s.Server).CommentProjectionKind(documentCtx, comment)
		if kindErr != nil && !errors.Is(kindErr, docs.ErrAnchorMissing) {
			return model.Comment{}, nil, kindErr
		}
		if kindErr == nil {
			projectionKind = kind
		}
		resolvedAt, err := ledger.Now(ctx)
		if err != nil {
			return model.Comment{}, nil, err
		}
		if err := core.QueueExec(ledger, `
			update comments
			set resolved = true, resolved_by = $2, resolved_at = $3
			where id = $1
		`, comment.ID, resolvedBy, resolvedAt); err != nil {
			return model.Comment{}, nil, err
		}
		comment.Resolved = true
		comment.ResolvedBy = &actor
		comment.ResolvedAt = apiform.TimestampPtr(&resolvedAt)
	case "accept", "reject":
		artifact, err := SuggestionActionRefusal(ctx, tx, comment, action)
		if err != nil {
			return model.Comment{}, nil, err
		}
		kind, kindErr := conversationkit.Of(s.Server).CommentProjectionKind(documentCtx, comment)
		if kindErr != nil && !errors.Is(kindErr, docs.ErrAnchorMissing) {
			return model.Comment{}, nil, kindErr
		}
		if kindErr == nil {
			projectionKind = kind
		}
		if comment.Anchor != nil {
			if action == "accept" || projectionKind == "insert" {
				if err := documentkit.Of(s.Server).RequirePlanDocumentWrite(ctx, tx, artifact, actor); err != nil {
					return model.Comment{}, nil, err
				}
			}
			var markErr error
			if action == "accept" {
				markErr = s.Deps.Docs.AcceptSuggestion(documentCtx, comment.Anchor.ArtifactID, comment.ID, comment.Anchor.MarkID, comment.Suggestion.ReplaceWith, actor)
			} else {
				markErr = s.Deps.Docs.RejectSuggestion(documentCtx, comment.Anchor.ArtifactID, comment.ID, comment.Anchor.MarkID, actor)
			}
			if markErr != nil {
				if mutation != nil && errors.Is(markErr, docs.ErrSuggestionNoLongerReplacement) {
					rejection.SuggestionKept = true
					if err := ledger.CommitReading(ctx, keep); err != nil {
						return model.Comment{}, nil, err
					}
					return comment, nil, nil
				}
				if !errors.Is(markErr, docs.ErrAnchorOrphaned) {
					return model.Comment{}, nil, markErr
				}
				rejection.SuggestionKept = true
				orphanedBefore := comment.Anchor.Orphaned
				if err := recordOrphanedCommentAnchor(ledger, &comment); err != nil {
					return model.Comment{}, nil, err
				}
				var orphaned *model.Event
				if !orphanedBefore {
					if orphaned, err = s.queueOrphanedAnchorEvent(ctx, tx, ledger, comment, actor); err != nil {
						return model.Comment{}, nil, err
					}
				}
				if err := ledger.CommitReading(ctx, keep); err != nil {
					return model.Comment{}, nil, err
				}
				if orphaned != nil {
					s.PublishAt(ctx, ledger.CommittedAt(), *orphaned)
				}
				return model.Comment{}, nil, markErr
			}
		}
		accepted := action == "accept"
		if accepted {
			declared = model.SuggestionAccepted
		} else {
			declared = model.SuggestionRejected
		}
		comment.Resolved = true
		comment.Suggestion.Accepted = &accepted
		suggestion, err := core.EncodeJSON(comment.Suggestion)
		if err != nil {
			return model.Comment{}, nil, err
		}
		resolvedAt, err := ledger.Now(ctx)
		if err != nil {
			return model.Comment{}, nil, err
		}
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			b.Queue("", `
				update comments
				set resolved = true, resolved_by = $2, resolved_at = $3, suggestion = suggestion || $4::jsonb
				where id = $1 and suggestion->>'accepted' is null
			`, comment.ID, resolvedBy, resolvedAt, suggestion).Exec(func(tag pgconn.CommandTag) error {
				if tag.RowsAffected() == 0 {
					return core.Errorf(apicode.AlreadyActioned, "suggestion has already been actioned")
				}
				return nil
			})
			return nil
		}); err != nil {
			return model.Comment{}, nil, err
		}
		comment.ResolvedBy = &actor
		comment.ResolvedAt = apiform.TimestampPtr(&resolvedAt)
	}
	conversationkit.Of(s.Server).RegisterCommentAnchor(ledger, comment, actor)
	if comment.Anchor != nil {
		replies, err := conversationkit.Of(s.Server).LoadReplyChain(ctx, tx, core.EveryReader, "reply_to", comment.ID)
		if err != nil {
			return model.Comment{}, nil, err
		}
		if err := s.Deps.Docs.ProjectMark(documentCtx, comment.Anchor.ArtifactID, comment.Anchor.MarkID, conversationkit.CommentMarkRecord(comment, replies, projectionKind), actor); err != nil {
			return model.Comment{}, nil, err
		}
	}
	events := make([]*model.Event, 0, 2)
	if action == "accept" {
		summary := acceptedVersionName(comment.Body, comment.Anchor.Quote, comment.Suggestion.ReplaceWith)
		named, err := s.Deps.Docs.NamedVersion(documentCtx, comment.Anchor.ArtifactID, summary, actor)
		if err != nil {
			return model.Comment{}, nil, err
		}
		if err := core.QueueExec(ledger, `
			update artifact_versions set accepted_from = $3 where artifact_id = $1 and number = $2
		`, comment.Anchor.ArtifactID, named.Version.Number, comment.ID); err != nil {
			return model.Comment{}, nil, err
		}
		diff, err := s.NamedVersionDiff(ctx, tx, ledger, comment.Anchor.ArtifactID, named.Version)
		if err != nil {
			return model.Comment{}, nil, err
		}
		versionEvent, err := documentkit.Of(s.Server).CommitArtifactVersionEvent(ledger, core.OwnerOf(comment.IssueKey, comment.ArtifactID), actor.After(comment.Author), comment.Anchor.ArtifactID, artifactName, named, diff)
		if err != nil {
			return model.Comment{}, nil, err
		}
		events = append(events, versionEvent)
	}
	payload, err := conversationkit.Of(s.Server).CommentEventPayload(ctx, tx, ledger, &comment, artifactName, conversationkit.CommentEventThread{}, model.ReferenceChanges{})
	if err != nil {
		return model.Comment{}, nil, err
	}
	event, err := s.QueueEvent(ledger, declared.New(
		core.OwnerOf(comment.IssueKey, comment.ArtifactID).Event(actor), actor, payload,
	))
	if err != nil {
		return model.Comment{}, nil, err
	}
	events = append(events, event)
	comment, err = s.hydrateWrittenComment(ctx, tx, ledger, actor, comment)
	if err != nil {
		return model.Comment{}, nil, err
	}
	if err := queueWordsRevision(ledger, comment.ID, wordsRevision); err != nil {
		return model.Comment{}, nil, err
	}
	s.PublishFirst(ctx, ledger, events...)
	if err := ledger.CommitReading(ctx, keep); err != nil {
		return model.Comment{}, nil, err
	}
	if action == "accept" {
		if lost, known := ledger.LostOps(comment.Anchor.ArtifactID); known {
			gone := len(lost) > 0
			return comment, &gone, nil
		}
	}
	return comment, nil, nil
}

func SuggestionActionRefusal(ctx context.Context, q core.Queryer, comment model.Comment, action string) (model.Artifact, error) {
	if comment.DeletedAt != nil {
		return model.Artifact{}, core.DeletedPostError(refs.ItemComment)
	}
	if comment.Suggestion == nil {
		return model.Artifact{}, core.Errorf(apicode.InvalidSuggestion, "accept and reject require a suggestion")
	}
	var artifact model.Artifact
	if comment.Anchor != nil {
		var err error
		if artifact, err = documentkit.LoadLiveArtifactRowByID(ctx, q, comment.Anchor.ArtifactID); err != nil {
			return model.Artifact{}, err
		}
	}
	if comment.Suggestion.Accepted != nil {
		return model.Artifact{}, core.Errorf(apicode.AlreadyActioned, "suggestion has already been actioned")
	}
	if action == "accept" && comment.Anchor == nil {
		return model.Artifact{}, core.Errorf(apicode.InvalidSuggestion, "accept requires an anchored suggestion")
	}
	return artifact, nil
}

func acceptedVersionName(body, quote, replaceWith string) string {
	name := strings.TrimSpace(body)
	if name == "" {
		name = fmt.Sprintf("Accepted suggestion: %q → %q", quote, replaceWith)
	}
	name, _ = model.EventBody(name)
	return name
}

type AcceptedComment struct {
	displaymodel.ShapedComment
	Lost *bool `json:"lost"`
}
