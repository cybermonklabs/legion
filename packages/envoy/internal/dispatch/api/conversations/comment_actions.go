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
	comment, _, open, err := s.lockOwnerOfComment(ctx, tx, id)
	if err != nil {
		return model.Comment{}, err
	}
	if err := core.RefuseClosed(open, core.RefusedWhenClosed); err != nil {
		return model.Comment{}, err
	}
	return comment, core.ClaimCommented(tx, comment)
}

func (s *Server) lockedCommentAllowingClosed(ctx context.Context, tx pgx.Tx, id string) (model.Comment, store.OwnerLock, error) {
	comment, lock, _, err := s.lockOwnerOfComment(ctx, tx, id)
	return comment, lock, err
}

// beginStoredCommentWrite opens a write of a stored comment, on a closed issue too, and answers the
// comment as the write's locks hold it. A direct post has no owner to wait in turn for: its own row
// is locked, and the post loaded again, once the opening is over, since an opening waits for no row.
func (s *Server) beginStoredCommentWrite(
	ctx context.Context, id string, alsoLock func(ctx context.Context, tx pgx.Tx, comment model.Comment) error,
) (pgx.Tx, model.Comment, store.OwnerLock, error) {
	var comment model.Comment
	var lock store.OwnerLock
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		comment, lock, err = s.lockedCommentAllowingClosed(ctx, tx, id)
		if err == nil && alsoLock != nil {
			err = alsoLock(ctx, tx, comment)
		}
		return err
	})
	if err != nil {
		return nil, model.Comment{}, store.OwnerLock{}, err
	}
	if !hasOwner(comment) {
		if err = core.LockDirectPost(ctx, tx, id); err == nil {
			comment, err = conversationkit.Of(s.Server).LoadComment(ctx, tx, id)
		}
		if err != nil {
			_ = tx.Rollback(ctx)
			return nil, model.Comment{}, store.OwnerLock{}, err
		}
	}
	return tx, comment, lock, nil
}

func hasOwner(comment model.Comment) bool {
	return comment.IssueKey != nil || comment.ArtifactID != nil
}

func (s *Server) requireCommentReads(w http.ResponseWriter, r *http.Request) bool {
	return s.RequireCallerReads(w, r, pgx.ErrNoRows, routing.ProjectPathComment)
}

func (s *Server) beginCommentCorrection(ctx context.Context, id string, actor model.Actor, verb string) (pgx.Tx, model.Comment, error) {
	tx, comment, _, err := s.beginStoredCommentWrite(ctx, id, func(ctx context.Context, tx pgx.Tx, comment model.Comment) error {
		if err := s.claimMarked(ctx, tx, comment); err != nil || verb != "delete" {
			return err
		}
		return LockSuggestionPlanHolder(ctx, tx, comment)
	})
	if err != nil {
		return nil, model.Comment{}, err
	}
	if err := CommentCorrectionRefusal(ctx, comment, actor, verb); err != nil {
		_ = tx.Rollback(ctx)
		return nil, model.Comment{}, err
	}
	return tx, comment, nil
}

func CommentCorrectionRefusal(ctx context.Context, comment model.Comment, writer model.Actor, verb string) error {
	if !comment.Author.SameAs(writer) {
		kind := "comment"
		if conversationkit.OnMessageRoute(ctx) {
			kind = "message"
		}
		return core.Errorf(apicode.NotAuthor,
			"only the %s author may %s it: Dispatch records %s as its author, and this request writes as %s",
			kind, verb, writerNamed(comment.Author), writerNamed(writer))
	}
	if comment.DeletedAt != nil {
		return core.DeletedPostError(refs.ItemComment)
	}
	return nil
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

func (s *Server) lockOwnerOfComment(ctx context.Context, tx pgx.Tx, id string) (model.Comment, store.OwnerLock, bool, error) {
	comment, err := conversationkit.Of(s.Server).LoadComment(ctx, tx, id)
	if err != nil {
		return model.Comment{}, store.OwnerLock{}, false, err
	}
	if !hasOwner(comment) {
		return comment, store.OwnerLock{}, true, nil
	}
	lock, _, open, err := core.HoldOwner(ctx, tx, core.CommentOwner(comment), core.ReadsDeleted)
	if err != nil {
		return model.Comment{}, store.OwnerLock{}, false, err
	}
	comment, err = conversationkit.Of(s.Server).LoadComment(ctx, tx, id)
	return comment, lock, open, err
}

func (s *Server) resolveComment(w http.ResponseWriter, r *http.Request) {
	if s.RefusedDirectPostWrite(w, r) {
		return
	}
	s.commentAction(w, r, "resolve")
}

func (s *Server) acceptComment(w http.ResponseWriter, r *http.Request) {
	if s.RefusedDirectPostWrite(w, r) {
		return
	}
	s.commentAction(w, r, "accept")
}

func (s *Server) rejectComment(w http.ResponseWriter, r *http.Request) {
	if s.RefusedDirectPostWrite(w, r) {
		return
	}
	s.commentAction(w, r, "reject")
}

func (s *Server) reopenComment(w http.ResponseWriter, r *http.Request) {
	if s.RefusedDirectPostWrite(w, r) {
		return
	}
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
	reopened := texttrees.NewShapedComment(comment, texttrees.Wanted(r))
	if err := ledger.CommitReading(r.Context(), core.HandingOver(w, r, nil, func() core.WriteAnswer {
		return core.WriteAnswer{Status: http.StatusOK, Body: reopened, Events: core.AppendedEvents(event)}
	})); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.PublishAt(r.Context(), ledger.CommittedAt(), *event)
	routing.WriteJSON(w, http.StatusOK, reopened)
}

func ReopenRefusal(comment model.Comment) error {
	if comment.ReplyTo != nil || comment.AskID != nil {
		return core.Errorf(apicode.InvalidComment, "reopen the thread root")
	}
	return nil
}

const editedMentionRefusalText = "400 MENTION_INPUT for a new body that names an agent the comment does not mention yet " +
	"by a session id over 1,024 bytes"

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
	if s.RefusedDirectPostWrite(w, r) {
		return
	}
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
	var parties threads.Parties
	threads.ReadParties(&parties, map[string]struct{}{}, conversationkit.MentionedInBody(r.Context(), pmdoc.ReadBodyPartyReferences(input.Body, s.Deps.Origins)))
	if !s.requireCommentReads(w, r) {
		return
	}
	tx, comment, err := s.beginCommentCorrection(r.Context(), r.PathValue("id"), actor, "edit")
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.Deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	if input.WordsRevision != nil {
		if err := refs.RefuseChangedWords(r.Context(), tx, refs.ItemComment, comment.ID, *input.WordsRevision); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if match != nil {
		present, err := commentBodyPrecondition(r.Context(), tx, comment, *match)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		input.BaseRevision = &present.revision
		if commentBodyUnchanged(actor, comment, input, present) {
			texttrees.ShapeBuilt(texttrees.Wanted(r), present.Shape)
			writeCommentBody(w, present)
			return
		}
	}
	carried := input.CarriedEdit()
	documentCtx = docs.WithCommentMarks(documentCtx)
	artifactName, err := conversationkit.Of(s.Server).CommentArtifactName(r.Context(), tx, comment)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	existingMentionsMap, err := s.LoadCommentMentions(r.Context(), tx, []string{comment.ID})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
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
		if err := conversationkit.CheckMentionRoute(target); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		addedMentions = append(addedMentions, conversationkit.MentionForTarget(target, "steer"))
	}
	editedAt, err := ledger.Now(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	for index := range addedMentions {
		addedMentions[index].AddedAt = &editedAt
	}
	allMentions := append(slices.Clone(existingMentions), addedMentions...)
	slices.SortFunc(allMentions, func(a, b model.Mention) int {
		return strings.Compare(a.Target, b.Target)
	})
	if err := core.QueueExec(ledger, `
		update comments
		set body = $2, edited_at = $3
		where id = $1
	`, comment.ID, input.Body, editedAt); err != nil {
		s.WriteHandlerError(w, r, err)
		return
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
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := conversationkit.QueueMentionAttempt(ledger, comment.ID, mention, core.AttemptDelivery{}, &addedAttempts[index]); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if err := queuePostBodyHistory(ledger, refs.ItemComment, comment.ID, previousBody, actor); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	referenceChanges, err := s.queueEditedItemReferences(r.Context(), tx, ledger, comment.Author, refs.ItemComment, comment.ID, previousBody, comment.Body, editedAt, carried)
	if err != nil {
		s.WriteHandlerError(w, r, CarriedBlocksRefusal(err))
		return
	}
	if err := s.projectThreadMark(documentCtx, tx, ledger, comment, actor); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var commentNode graphstore.Uncaused
	if previousBody != comment.Body {
		if commentNode, err = planCommentChangedForRun(r.Context(), tx, comment, editedAt, actor); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, commentNode)
			return nil
		}); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	payload, logins, err := s.commentCorrectionPayload(r.Context(), tx, ledger, &comment, artifactName, referenceChanges)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	event, err := s.QueueLoggedEvent(ledger, model.CommentEdited.New(
		core.OwnerOf(comment.IssueKey, comment.ArtifactID).Event(actor), actor, payload,
	), logins, "comment", comment.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var intentIDs []string
	if len(addedMentions) > 0 {
		err := conversationkit.QueueMentionIntents(ledger, comment, addedMentions, core.AttemptDelivery{}, &intentIDs)
		if err == nil {
			err = s.Hooks.RunBeforeCommentCommit(r.Context(), ledger, tx, comment.ID, &intentIDs)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, commentNode, graphstore.LatestEvent)
		return nil
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if match != nil {
		var written commentBodyV2
		read := func(ctx context.Context, tx pgx.Tx) error {
			var err error
			if written, err = readCommentBody(ctx, tx, comment.ID); err != nil {
				return err
			}
			texttrees.ShapeBuilt(texttrees.Wanted(r), written.Shape)
			w.Header().Set("ETag", written.etag())
			return nil
		}
		if err := ledger.CommitReading(r.Context(), core.HandingOver(w, r, read, func() core.WriteAnswer {
			return core.WriteAnswer{Status: http.StatusOK, Body: written, Events: core.AppendedEvents(event)}
		})); err != nil {
			w.Header().Del("ETag")
			s.WriteHandlerError(w, r, err)
			return
		}
		s.PublishAt(r.Context(), ledger.CommittedAt(), *event)
		conversationkit.Of(s.Server).StoreBodyDisplayTrees(r.Context(), comment.ID, input.Body)
		writeCommentBody(w, written)
		return
	}
	hydrated, err := s.hydrateCommentDeliveriesAndReplies(r.Context(), tx, actor, []model.Comment{comment})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	comment = hydrated[0]
	comment.Anchor = conversationkit.AnchorTheWriteLeft(ledger, comment.ID, comment.Anchor)
	edited := displaymodel.EditedComment{}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		refs.QueueWordsRevision(b, refs.ItemComment, comment.ID, &edited.WordsRevision)
		return nil
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := ledger.CommitReading(r.Context(), core.HandingOver(w, r, nil, func() core.WriteAnswer {
		if len(addedMentions) > 0 {
			comment.Deliveries = append(comment.Deliveries, addedAttempts...)
			slices.SortFunc(comment.Deliveries, func(a, b model.CommentDelivery) int {
				if cmp := strings.Compare(a.Target, b.Target); cmp != 0 {
					return cmp
				}
				return a.Attempt - b.Attempt
			})
		}
		edited.ShapedComment = texttrees.NewShapedComment(comment, texttrees.Wanted(r))
		return core.WriteAnswer{Status: http.StatusOK, Body: conversationkit.PostAnswer(r, edited), Events: core.AppendedEvents(event)}
	})); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.PublishAt(r.Context(), ledger.CommittedAt(), *event)
	conversationkit.Of(s.Server).StoreBodyDisplayTrees(r.Context(), comment.ID, input.Body)
	conversationkit.AnswerPost(w, r, http.StatusOK, edited)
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

func (s *Server) settleBeforeDecision(r *http.Request) error {
	comment, err := conversationkit.Of(s.Server).LoadComment(r.Context(), s.Database(), r.PathValue("id"))
	if err != nil || comment.Anchor == nil || comment.Suggestion == nil {
		return err
	}
	ctx := store.AsideFromRequest(core.OutlivingTheClient(r))
	if err := s.Deps.Docs.SettleDocument(ctx, comment.Anchor.ArtifactID); err != nil {
		slog.Warn("dispatch: decide a suggestion on a document that did not settle first",
			"comment", comment.ID, "artifact", comment.Anchor.ArtifactID, "error", docs.LoggedError(err))
	}
	return core.FenceRefusal(r.Context())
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
		if err := s.settleBeforeDecision(r); err != nil {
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
	if action != "resolve" {
		var ok bool
		if r, ok = documentkit.Of(s.Server).WithDocumentWriter(w, r); !ok {
			return
		}
	}
	mutation := core.GoingMutation(r.Context())
	var comment model.Comment
	tx, err := s.BeginInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		err := mutation.PrepareIssueWrite(ctx, tx)
		if err == nil {
			comment, err = s.lockedComment(ctx, tx, r.PathValue("id"))
		}
		if err == nil && action != "resolve" {
			err = LockSuggestionPlanHolder(ctx, tx, comment)
		}
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.Deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	rejection := core.GoingKept{Status: http.StatusOK}
	var keep func(context.Context, pgx.Tx) error
	if mutation != nil {
		effect := mutation.Reject
		if action != "reject" || effect == nil || effect.Comment != comment.ID ||
			comment.IssueKey == nil || *comment.IssueKey != effect.Item {
			s.WriteHandlerError(w, r, core.ErrGoingMutation)
			return
		}
		keep = func(ctx context.Context, tx pgx.Tx) error {
			return mutation.Keep(ctx, tx, rejection)
		}
		if comment.DeletedAt != nil || comment.Resolved || comment.Suggestion == nil ||
			comment.Suggestion.Accepted != nil || comment.Anchor == nil || comment.Anchor.Orphaned {
			rejection.SuggestionKept = true
			kept := texttrees.NewShapedComment(comment, texttrees.Wanted(r))
			if err := ledger.CommitReading(r.Context(), core.HandingOver(w, r, keep, func() core.WriteAnswer {
				return core.WriteAnswer{Status: http.StatusOK, Body: kept}
			})); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			routing.WriteJSON(w, http.StatusOK, kept)
			return
		}
		if comment.Anchor.ArtifactID != effect.Artifact || comment.Anchor.MarkID != comment.ID {
			s.WriteHandlerError(w, r, core.ErrGoingMutation)
			return
		}
		documentCtx = docs.WithReplacementRejection(documentCtx)
	}
	artifactName, err := conversationkit.Of(s.Server).CommentArtifactName(r.Context(), tx, comment)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	projectionKind := ""
	declared := model.CommentResolved
	resolvedBy, err := core.EncodeJSON(actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	switch action {
	case "resolve":
		kind, kindErr := conversationkit.Of(s.Server).CommentProjectionKind(documentCtx, comment)
		if kindErr != nil && !errors.Is(kindErr, docs.ErrAnchorMissing) {
			s.WriteHandlerError(w, r, kindErr)
			return
		}
		if kindErr == nil {
			projectionKind = kind
		}
		resolvedAt, err := ledger.Now(r.Context())
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := core.QueueExec(ledger, `
			update comments
			set resolved = true, resolved_by = $2, resolved_at = $3
			where id = $1
		`, comment.ID, resolvedBy, resolvedAt); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		comment.Resolved = true
		comment.ResolvedBy = &actor
		comment.ResolvedAt = apiform.TimestampPtr(&resolvedAt)
	case "accept", "reject":
		artifact, err := SuggestionActionRefusal(r.Context(), tx, comment, action)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		kind, kindErr := conversationkit.Of(s.Server).CommentProjectionKind(documentCtx, comment)
		if kindErr != nil && !errors.Is(kindErr, docs.ErrAnchorMissing) {
			s.WriteHandlerError(w, r, kindErr)
			return
		}
		if kindErr == nil {
			projectionKind = kind
		}
		if comment.Anchor != nil {
			if action == "accept" || projectionKind == "insert" {
				if err := documentkit.Of(s.Server).RequirePlanDocumentWrite(r, tx, artifact, actor); err != nil {
					s.WriteHandlerError(w, r, err)
					return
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
					kept := texttrees.NewShapedComment(comment, texttrees.Wanted(r))
					if err := ledger.CommitReading(r.Context(), core.HandingOver(w, r, keep, func() core.WriteAnswer {
						return core.WriteAnswer{Status: http.StatusOK, Body: kept}
					})); err != nil {
						s.WriteHandlerError(w, r, err)
						return
					}
					routing.WriteJSON(w, http.StatusOK, kept)
					return
				}
				if !errors.Is(markErr, docs.ErrAnchorOrphaned) {
					s.WriteHandlerError(w, r, markErr)
					return
				}
				rejection.SuggestionKept = true
				orphanedBefore := comment.Anchor.Orphaned
				if err := recordOrphanedCommentAnchor(ledger, &comment); err != nil {
					s.WriteHandlerError(w, r, err)
					return
				}
				var orphaned *model.Event
				if !orphanedBefore {
					if orphaned, err = s.queueOrphanedAnchorEvent(r.Context(), tx, ledger, comment, actor); err != nil {
						s.WriteHandlerError(w, r, err)
						return
					}
				}
				if err := ledger.CommitReading(r.Context(), func(ctx context.Context, tx pgx.Tx, _ []model.Event) error {
					if keep != nil {
						if err := keep(ctx, tx); err != nil {
							return err
						}
					}
					return s.HandOverRefusal(w, r, tx, markErr)
				}); err != nil {
					s.WriteHandlerError(w, r, err)
					return
				}
				if orphaned != nil {
					s.PublishAt(r.Context(), ledger.CommittedAt(), *orphaned)
				}
				s.WriteHandlerError(w, r, markErr)
				return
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
			s.WriteHandlerError(w, r, err)
			return
		}
		resolvedAt, err := ledger.Now(r.Context())
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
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
			s.WriteHandlerError(w, r, err)
			return
		}
		comment.ResolvedBy = &actor
		comment.ResolvedAt = apiform.TimestampPtr(&resolvedAt)
	}
	conversationkit.Of(s.Server).RegisterCommentAnchor(ledger, comment, actor)
	if comment.Anchor != nil {
		replies, err := conversationkit.Of(s.Server).LoadReplyChain(r.Context(), tx, core.EveryReader, "reply_to", comment.ID)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := s.Deps.Docs.ProjectMark(documentCtx, comment.Anchor.ArtifactID, comment.Anchor.MarkID, conversationkit.CommentMarkRecord(comment, replies, projectionKind), actor); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	events := make([]*model.Event, 0, 2)
	if action == "accept" {
		summary := acceptedVersionName(comment.Body, comment.Anchor.Quote, comment.Suggestion.ReplaceWith)
		named, err := s.Deps.Docs.NamedVersion(documentCtx, comment.Anchor.ArtifactID, summary, actor)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := core.QueueExec(ledger, `
			update artifact_versions set accepted_from = $3 where artifact_id = $1 and number = $2
		`, comment.Anchor.ArtifactID, named.Version.Number, comment.ID); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		diff, err := s.NamedVersionDiff(r.Context(), tx, ledger, comment.Anchor.ArtifactID, named.Version)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		versionEvent, err := documentkit.Of(s.Server).CommitArtifactVersionEvent(ledger, core.OwnerOf(comment.IssueKey, comment.ArtifactID), actor.After(comment.Author), comment.Anchor.ArtifactID, artifactName, named, diff)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		events = append(events, versionEvent)
	}
	payload, err := conversationkit.Of(s.Server).CommentEventPayload(r.Context(), tx, ledger, &comment, artifactName, conversationkit.CommentEventThread{}, model.ReferenceChanges{})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	event, err := s.QueueEvent(ledger, declared.New(
		core.OwnerOf(comment.IssueKey, comment.ArtifactID).Event(actor), actor, payload,
	))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	events = append(events, event)
	comment, err = s.hydrateWrittenComment(r.Context(), tx, ledger, actor, comment)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	shaped := texttrees.NewShapedComment(comment, texttrees.Wanted(r))
	accepted := AcceptedComment{ShapedComment: shaped}
	s.PublishFirst(r.Context(), ledger, events...)
	if err := ledger.CommitReading(r.Context(), core.HandingOver(w, r, keep, func() core.WriteAnswer {
		answer := core.WriteAnswer{Status: http.StatusOK, Body: shaped, Events: core.AppendedEvents(events...)}
		if action == "accept" {
			answer.Body, answer.Later = accepted, []string{"lost"}
		}
		return answer
	})); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if action == "accept" {
		if lost, known := ledger.LostOps(comment.Anchor.ArtifactID); known {
			gone := len(lost) > 0
			accepted.Lost = &gone
		}
		routing.WriteJSON(w, http.StatusOK, accepted)
		return
	}
	routing.WriteJSON(w, http.StatusOK, shaped)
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
