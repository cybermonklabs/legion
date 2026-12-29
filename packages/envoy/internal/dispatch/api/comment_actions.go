package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (s *server) lockedComment(ctx context.Context, tx pgx.Tx, id string) (model.Comment, error) {
	open, err := s.lockOwnerOfComment(ctx, tx, id)
	if err != nil {
		return model.Comment{}, err
	}
	if err := refuseClosed(open, refusedWhenClosed); err != nil {
		return model.Comment{}, err
	}
	return s.loadComment(ctx, tx, id)
}

func (s *server) lockedCommentAllowingClosed(ctx context.Context, tx pgx.Tx, id string) (model.Comment, error) {
	if _, err := s.lockOwnerOfComment(ctx, tx, id); err != nil {
		return model.Comment{}, err
	}
	return s.loadComment(ctx, tx, id)
}

func (s *server) requireCommentReads(w http.ResponseWriter, r *http.Request) bool {
	return s.requireCallerReads(w, r, pgx.ErrNoRows, projectPathComment)
}

func (s *server) correctionActor(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (model.Actor, bool) {
	caller, _, ok := s.admittedCaller(w, r)
	if !ok {
		return model.Actor{}, false
	}
	if !credentialProvesSession(caller) && !actorNamesWriter(supplied) && caller.Credential.Holds(model.ScopePerson) {
		return s.actingPerson(w, r)
	}
	return s.requireActor(w, r, supplied)
}

func (s *server) lockedCommentForCorrection(
	w http.ResponseWriter, r *http.Request, tx pgx.Tx, actor model.Actor, verb string,
) (model.Comment, bool) {
	comment, err := s.lockedCommentAllowingClosed(r.Context(), tx, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Comment{}, false
	}
	if !comment.Author.SameAs(actor) {
		refuseNotTheAuthor(w, r, "comment", verb, comment.Author, actor)
		return model.Comment{}, false
	}
	if comment.DeletedAt != nil {
		s.writeHandlerError(w, r, deletedPostError(refs.ItemComment))
		return model.Comment{}, false
	}
	return comment, true
}

// refuseNotTheAuthor answers 403 NOT_AUTHOR to a correction of a post - kind is "comment" or
func refuseNotTheAuthor(w http.ResponseWriter, r *http.Request, kind, verb string, author, writer model.Actor) {
	writeError(w, r, apicode.NotAuthor, fmt.Sprintf(
		"only the %s author may %s it: Dispatch records %s as its author, and this request writes as %s",
		kind, verb, writerNamed(author), writerNamed(writer)))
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

func (s *server) lockOwnerOfComment(ctx context.Context, tx pgx.Tx, id string) (bool, error) {
	unlockedComment, err := s.loadComment(ctx, tx, id)
	if err != nil {
		return false, err
	}
	_, open, err := ownerStatus(ctx, ownerOf(unlockedComment.IssueKey, unlockedComment.ArtifactID), lockedOwnerRead(tx), readsDeleted)
	return open, err
}

func (s *server) resolveComment(w http.ResponseWriter, r *http.Request) {
	s.commentAction(w, r, "resolve")
}

func (s *server) acceptComment(w http.ResponseWriter, r *http.Request) {
	s.commentAction(w, r, "accept")
}

func (s *server) rejectComment(w http.ResponseWriter, r *http.Request) {
	s.commentAction(w, r, "reject")
}

type commentRejectionInput struct {
	Actor        *model.Actor           `json:"actor,omitempty"`
	Precondition model.EditPrecondition `json:"precondition" required:"true"`
}

func (s *server) postCommentRejectionV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireCommentV2(w, r, r.PathValue("id")) {
		return
	}
	input := v2Body[commentRejectionInput](r)
	if err := docs.ValidateEditPrecondition(input.Precondition); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor, ok := s.correctionActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.commentActionAs(w, r, actor, "reject", &input.Precondition)
}

func (s *server) reopenComment(w http.ResponseWriter, r *http.Request) {
	s.commentAction(w, r, "reopen")
}

func (s *server) reopenCommentAs(w http.ResponseWriter, r *http.Request, actor model.Actor) {
	if !s.requireCommentReads(w, r) {
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	comment, err := s.lockedComment(r.Context(), tx, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if comment.ReplyTo != nil || comment.AskID != nil {
		writeError(w, r, apicode.InvalidComment, "reopen the thread root")
		return
	}
	artifactName, err := s.commentArtifactName(r.Context(), tx, comment)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := queueExec(ledger, `
		update comments
		set resolved = false, resolved_by = null, resolved_at = null
		where id = $1
	`, comment.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	comment.Resolved = false
	comment.ResolvedBy = nil
	comment.ResolvedAt = nil
	if err := s.projectThreadMark(documentCtx, tx, ledger, comment, actor); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	payload, err := s.commentEventPayload(r.Context(), tx, &comment, artifactName, commentEventThread{}, model.ReferenceChanges{})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	event, err := s.queueEvent(ledger, ownerOf(comment.IssueKey, comment.ArtifactID).event(
		"comment.reopened",
		actor,
		payload,
	))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	comment, err = s.hydrateWrittenComment(r.Context(), tx, actor, comment)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := ledger.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), *event)
	WriteJSON(w, http.StatusOK, newShapedComment(comment, wantsDisplayTrees(r)))
}

type editCommentInput struct {
	Body         string               `json:"body" required:"true"`
	Actor        *model.Actor         `json:"actor"`
	BaseRevision *int                 `json:"base_revision"`
	Blocks       []itemblocks.Carried `json:"blocks"`
}

func (s *server) editComment(w http.ResponseWriter, r *http.Request) {
	if !requireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
		return
	}
	var input editCommentInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor, ok := s.correctionActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.editCommentAs(w, r, actor, input, nil)
}

func (s *server) editCommentAs(w http.ResponseWriter, r *http.Request, actor model.Actor, input editCommentInput, match *ifMatch) {
	input.Body = pmdoc.LineFeeds(input.Body)
	if strings.TrimSpace(input.Body) == "" {
		writeError(w, r, apicode.InvalidComment, "comment body is required")
		return
	}
	if err := blockBoundError(itemblocks.Check("body", input.Body)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var parties commentParties
	readBodyParties(&parties, map[string]struct{}{}, text.ExtractAt(input.Body, s.deps.Origins))
	if input.Blocks != nil && input.BaseRevision == nil && match == nil {
		writeError(w, r, apicode.InvalidComment, "blocks: requires base_revision, the comment's revision the blocks were read at")
		return
	}
	if !s.requireCommentReads(w, r) {
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	comment, ok := s.lockedCommentForCorrection(w, r, tx, actor, "edit")
	if !ok {
		return
	}
	if match != nil {
		present, err := commentBodyPrecondition(r.Context(), tx, comment, *match)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		input.BaseRevision = &present.revision
		if commentBodyUnchanged(actor, comment, input, present) {
			writeCommentBody(w, present)
			return
		}
	}
	var carried *refs.CarriedEdit
	if input.Blocks != nil {
		carried = &refs.CarriedEdit{BaseRevision: *input.BaseRevision, Blocks: input.Blocks}
	}
	documentCtx = docs.WithCommentMarks(documentCtx)
	artifactName, err := s.commentArtifactName(r.Context(), tx, comment)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	existingMentionsMap, err := s.loadCommentMentions(r.Context(), tx, []string{comment.ID})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	existingMentions := existingMentionsMap[comment.ID]
	existingTargets := make(map[string]struct{}, len(existingMentions))
	for _, m := range existingMentions {
		existingTargets[m.Target] = struct{}{}
	}
	var addedMentions []model.Mention
	for _, target := range parties.targets {
		if len(existingMentions)+len(addedMentions) >= maxCommentMentions {
			break
		}
		if _, had := existingTargets[target]; had {
			continue
		}
		addedMentions = append(addedMentions, mentionForTarget(target, "steer"))
	}
	allMentions := append(slices.Clone(existingMentions), addedMentions...)
	slices.SortFunc(allMentions, func(a, b model.Mention) int {
		return strings.Compare(a.Target, b.Target)
	})
	editedAt, err := ledger.Now(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := queueExec(ledger, `
		update comments
		set body = $2, edited_at = $3
		where id = $1
	`, comment.ID, input.Body, editedAt); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	previousBody := comment.Body
	comment.Body = input.Body
	comment.EditedAt = timestampPtr(&editedAt)
	comment.Mentions = allMentions
	addedAttempts := make([]model.CommentDelivery, len(addedMentions))
	for index, mention := range addedMentions {
		if err := queueExec(ledger, `
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id, added_at)
			values ($1, $2, $3, $4, $5)
		`, comment.ID, mention.Target, mention.Delivery, mention.SessionID, editedAt); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := queueMentionAttempt(ledger, comment.ID, mention, &addedAttempts[index]); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if err := queuePostBodyHistory(ledger, refs.ItemComment, comment.ID, previousBody, actor); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	referenceChanges, err := s.queueEditedItemReferences(r.Context(), tx, ledger, comment.Author, refs.ItemComment, comment.ID, previousBody, comment.Body, editedAt, carried)
	if carriedErr := (*itemblocks.CarriedError)(nil); errors.As(err, &carriedErr) {
		writeError(w, r, apicode.InvalidComment, carriedErr.Error())
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.projectThreadMark(documentCtx, tx, ledger, comment, actor); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// An edit of a comment's words made for a run (store.WithRun, which withinGoingRun puts on a
	var commentNode graphstore.Uncaused
	if previousBody != comment.Body {
		if commentNode, err = planCommentChangedForRun(r.Context(), tx, comment, editedAt, actor); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, commentNode)
			return nil
		}); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	payload, logins, err := s.commentCorrectionPayload(r.Context(), tx, &comment, artifactName, referenceChanges)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	event, err := s.queueLoggedEvent(ledger, ownerOf(comment.IssueKey, comment.ArtifactID).event(
		"comment.edited",
		actor,
		payload,
	), logins, "comment", comment.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var intentIDs []string
	if len(addedMentions) > 0 {
		if err := queueMentionIntents(ledger, comment, addedMentions, &intentIDs); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if s.beforeDeliveryCommit != nil {
			if err := ledger.AfterWrites(func(*store.WriteBatch) error {
				return s.beforeDeliveryCommit(r.Context(), tx, deliveryWrite{
					PostKind:  model.IntentPostComment,
					PostID:    comment.ID,
					IntentIDs: intentIDs,
				})
			}); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
	}
	if match != nil {
		var written commentBodyV2
		if err := ledger.CommitReading(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			written, err = readCommentBody(ctx, tx, comment.ID)
			return err
		}); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		s.publish(r.Context(), *event)
		s.storeBodyDisplayTrees(r.Context(), comment.ID, input.Body)
		writeCommentBody(w, written)
		return
	}
	hydrated, err := s.hydrateCommentDeliveriesAndReplies(r.Context(), tx, actor, []model.Comment{comment})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	comment = hydrated[0]
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, commentNode, graphstore.LatestEvent)
		return nil
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := ledger.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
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
	s.publish(r.Context(), *event)
	s.storeBodyDisplayTrees(r.Context(), comment.ID, input.Body)
	WriteJSON(w, http.StatusOK, newShapedComment(comment, wantsDisplayTrees(r)))
}

// (deleteComment), each made for a run (store.WithRun, which withinGoingRun puts on a request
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
	return queueExec(ledger, `
		update comments set anchor = jsonb_set(anchor, '{orphaned}', to_jsonb(true)) where id = $1
	`, comment.ID)
}

func (s *server) queueOrphanedAnchorEvent(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, comment model.Comment, actor model.Actor) (*model.Event, error) {
	build, err := s.commentAnchorRefreshEvent(ctx, tx, comment, actor, true)
	if err != nil {
		return nil, err
	}
	event, err := build(*comment.Anchor)
	if err != nil {
		return nil, err
	}
	return s.queueEvent(ledger, event)
}

func (s *server) commentAction(w http.ResponseWriter, r *http.Request, action string) {
	if !requireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
		return
	}
	var input actorInput
	if !s.decodeOptionalJSON(w, r, &input) {
		return
	}
	var actor model.Actor
	var ok bool
	if action == "resolve" {
		actor, ok = s.requireActor(w, r, input.Actor)
	} else {
		actor, ok = s.correctionActor(w, r, input.Actor)
	}
	if !ok {
		return
	}
	if action == "reopen" {
		s.reopenCommentAs(w, r, actor)
		return
	}
	s.commentActionAs(w, r, actor, action, nil)
}

func (s *server) commentActionAs(w http.ResponseWriter, r *http.Request, actor model.Actor, action string, precondition *model.EditPrecondition) {
	if !s.requireCommentReads(w, r) {
		return
	}
	if action == "accept" {
		var ok bool
		if r, ok = s.withDocumentWriter(w, r); !ok {
			return
		}
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	mutation := goingMutation(r.Context())
	if err := mutation.prepareIssueWrite(r.Context(), tx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	documentCtx, ledger := s.deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	comment, err := s.lockedComment(r.Context(), tx, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var keep func(context.Context, pgx.Tx) error
	if mutation != nil {
		effect := mutation.reject
		if action != "reject" || effect == nil || effect.Comment != comment.ID ||
			comment.IssueKey == nil || *comment.IssueKey != effect.Item {
			s.writeHandlerError(w, r, errGoingMutation)
			return
		}
		keep = func(ctx context.Context, tx pgx.Tx) error {
			return mutation.keep(ctx, tx, nil, http.StatusOK)
		}
		if comment.DeletedAt != nil || comment.Resolved || comment.Suggestion == nil ||
			comment.Suggestion.Accepted != nil || comment.Anchor == nil || comment.Anchor.Orphaned {
			mutation.keptRejection()
			if err := ledger.CommitReading(r.Context(), keep); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			WriteJSON(w, http.StatusOK, newShapedComment(comment, wantsDisplayTrees(r)))
			return
		}
		if comment.Anchor.ArtifactID != effect.Artifact || comment.Anchor.MarkID != comment.ID {
			s.writeHandlerError(w, r, errGoingMutation)
			return
		}
		documentCtx = docs.WithReplacementRejection(documentCtx)
	}
	artifactName, err := s.commentArtifactName(r.Context(), tx, comment)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	projectionKind := ""
	var tokens *model.WriteTokens
	eventType := "comment.resolved"
	resolvedBy, err := encodeJSON(actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	switch action {
	case "resolve":
		kind, kindErr := s.commentProjectionKind(documentCtx, comment)
		if kindErr != nil && !errors.Is(kindErr, docs.ErrAnchorMissing) {
			s.writeHandlerError(w, r, kindErr)
			return
		}
		if kindErr == nil {
			projectionKind = kind
		}
		resolvedAt, err := ledger.Now(r.Context())
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := queueExec(ledger, `
			update comments
			set resolved = true, resolved_by = $2, resolved_at = $3
			where id = $1
		`, comment.ID, resolvedBy, resolvedAt); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		comment.Resolved = true
		comment.ResolvedBy = &actor
		comment.ResolvedAt = timestampPtr(&resolvedAt)
	case "accept", "reject":
		if comment.DeletedAt != nil {
			s.writeHandlerError(w, r, deletedPostError(refs.ItemComment))
			return
		}
		if comment.Suggestion == nil {
			writeError(w, r, apicode.InvalidSuggestion, "accept and reject require a suggestion")
			return
		}
		var artifact model.Artifact
		if comment.Anchor != nil {
			artifact, err = loadLiveArtifactRowByID(r.Context(), tx, comment.Anchor.ArtifactID)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		if comment.Suggestion.Accepted != nil {
			writeError(w, r, apicode.AlreadyActioned, "suggestion has already been actioned")
			return
		}
		if action == "accept" && comment.Anchor == nil {
			writeError(w, r, apicode.InvalidSuggestion, "accept requires an anchored suggestion")
			return
		}
		kind, kindErr := s.commentProjectionKind(documentCtx, comment)
		if kindErr != nil && !errors.Is(kindErr, docs.ErrAnchorMissing) {
			s.writeHandlerError(w, r, kindErr)
			return
		}
		if kindErr == nil {
			projectionKind = kind
		}
		if comment.Anchor != nil {
			if action == "accept" || projectionKind == "insert" {
				if err := s.requirePlanDocumentWrite(r, tx, artifact, actor); err != nil {
					s.writeHandlerError(w, r, err)
					return
				}
			}
			var markErr error
			var written *model.WriteTokens
			if action == "accept" {
				written, markErr = s.deps.Docs.AcceptSuggestion(documentCtx, comment.Anchor.ArtifactID, comment.Anchor.MarkID, comment.Suggestion.ReplaceWith, actor)
			} else {
				written, markErr = s.deps.Docs.RejectSuggestion(documentCtx, comment.Anchor.ArtifactID, comment.Anchor.MarkID, actor, precondition)
			}
			if markErr == nil {
				tokens = written
			}
			if markErr != nil {
				if mutation != nil && errors.Is(markErr, docs.ErrSuggestionNoLongerReplacement) {
					mutation.keptRejection()
					if err := ledger.CommitReading(r.Context(), keep); err != nil {
						s.writeHandlerError(w, r, err)
						return
					}
					WriteJSON(w, http.StatusOK, newShapedComment(comment, wantsDisplayTrees(r)))
					return
				}
				if !errors.Is(markErr, docs.ErrAnchorOrphaned) {
					s.writeHandlerError(w, r, markErr)
					return
				}
				if mutation != nil {
					mutation.keptRejection()
				}
				changed := !comment.Anchor.Orphaned
				if err := recordOrphanedCommentAnchor(ledger, &comment); err != nil {
					s.writeHandlerError(w, r, err)
					return
				}
				var orphaned *model.Event
				if changed {
					if orphaned, err = s.queueOrphanedAnchorEvent(r.Context(), tx, ledger, comment, actor); err != nil {
						s.writeHandlerError(w, r, err)
						return
					}
				}
				if err := ledger.CommitReading(r.Context(), keep); err != nil {
					s.writeHandlerError(w, r, err)
					return
				}
				if orphaned != nil {
					s.publish(r.Context(), *orphaned)
				}
				s.writeHandlerError(w, r, markErr)
				return
			}
		}
		accepted := action == "accept"
		if accepted {
			eventType = "suggestion.accepted"
		} else {
			eventType = "suggestion.rejected"
		}
		comment.Resolved = true
		comment.Suggestion.Accepted = &accepted
		suggestion, err := encodeJSON(comment.Suggestion)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		resolvedAt, err := ledger.Now(r.Context())
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			b.Queue("", `
				update comments
				set resolved = true, resolved_by = $2, resolved_at = $3, suggestion = suggestion || $4::jsonb
				where id = $1 and suggestion->>'accepted' is null
			`, comment.ID, resolvedBy, resolvedAt, suggestion).Exec(func(tag pgconn.CommandTag) error {
				if tag.RowsAffected() == 0 {
					return errorf(apicode.AlreadyActioned, "suggestion has already been actioned")
				}
				return nil
			})
			return nil
		}); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		comment.ResolvedBy = &actor
		comment.ResolvedAt = timestampPtr(&resolvedAt)
	}
	s.registerCommentAnchor(ledger, comment, actor, true)
	if comment.Anchor != nil {
		replies, err := s.loadReplyChain(r.Context(), tx, everyReader, "reply_to", comment.ID)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := s.deps.Docs.ProjectMark(documentCtx, comment.Anchor.ArtifactID, comment.Anchor.MarkID, commentMarkRecord(comment, replies, projectionKind), actor); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	var settled *docs.VersionResult
	if action == "reject" && precondition != nil && comment.Anchor != nil {
		if settled, err = s.settleVersionInRequest(documentCtx, comment.Anchor.ArtifactID, actor); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	events := make([]*model.Event, 0, 2)
	if action == "accept" {
		summary := acceptedVersionName(comment.Body, comment.Anchor.Quote, comment.Suggestion.ReplaceWith)
		named, err := s.deps.Docs.NamedVersion(documentCtx, comment.Anchor.ArtifactID, summary, actor)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := queueExec(ledger, `
			update artifact_versions set accepted_from = $3 where artifact_id = $1 and number = $2
		`, comment.Anchor.ArtifactID, named.Version.Number, comment.ID); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		diff, err := s.namedVersionDiff(r.Context(), tx, ledger, comment.Anchor.ArtifactID, named.Version)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		versionEvent, err := s.commitArtifactVersionEvent(ledger, ownerOf(comment.IssueKey, comment.ArtifactID), actor, comment.Anchor.ArtifactID, artifactName, named, diff)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		events = append(events, versionEvent)
	}
	payload, err := s.commentEventPayload(r.Context(), tx, &comment, artifactName, commentEventThread{}, model.ReferenceChanges{})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	event, err := s.queueEvent(ledger, ownerOf(comment.IssueKey, comment.ArtifactID).event(
		eventType,
		actor,
		payload,
	))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	events = append(events, event)
	if settled != nil {
		versionEvent, err := s.commitArtifactVersionEvent(ledger, ownerOf(comment.IssueKey, comment.ArtifactID), actor, comment.Anchor.ArtifactID, artifactName, *settled, nil)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		events = append(events, versionEvent)
	}
	comment, err = s.hydrateWrittenComment(r.Context(), tx, actor, comment)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := ledger.CommitReading(r.Context(), keep); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), appendedEvents(events...)...)
	if action == "accept" {
		lost, known := ledger.LostOps(comment.Anchor.ArtifactID)
		accepted := acceptedComment{shapedComment: newShapedComment(comment, wantsDisplayTrees(r)), Tokens: tokens}
		if known {
			gone := len(lost) > 0
			accepted.Lost = &gone
		}
		WriteJSON(w, http.StatusOK, accepted)
		return
	}
	if precondition != nil {
		WriteJSON(w, http.StatusOK, heldRejection{shapedComment: newShapedComment(comment, wantsDisplayTrees(r)), Tokens: tokens})
		return
	}
	WriteJSON(w, http.StatusOK, newShapedComment(comment, wantsDisplayTrees(r)))
}

func (s *server) settleVersionInRequest(documentCtx context.Context, artifactID string, actor model.Actor) (*docs.VersionResult, error) {
	written, err := s.deps.Docs.SettleVersion(documentCtx, artifactID, actor)
	if err != nil || !written.Wrote {
		return nil, err
	}
	return &written, nil
}

type acceptedComment struct {
	shapedComment
	Lost   *bool              `json:"lost"`
	Tokens *model.WriteTokens `json:"tokens,omitempty"`
}

type heldRejection struct {
	shapedComment
	Tokens *model.WriteTokens `json:"tokens,omitempty"`
}

func acceptedVersionName(body, quote, replaceWith string) string {
	name := strings.TrimSpace(body)
	if name == "" {
		name = fmt.Sprintf("Accepted suggestion: %q → %q", quote, replaceWith)
	}
	name, _ = model.EventBody(name)
	return name
}
