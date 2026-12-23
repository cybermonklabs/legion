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

// lockedComment is the prologue of every change to an existing comment that a closed owner
// refuses - resolve, reopen, accept, reject: read the comment, take its owner's lock and refuse a
// closed owner, then read it again in a statement after that lock, so the mutation decides on
// the comment as the lock's previous holder left it. It takes no row lock: every writer of a
// comment holds its owner's lock, so the comment holds still until this transaction ends.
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

// lockedCommentAllowingClosed is the same prologue for the writes a closed issue still takes: a
// comment's mention delivery and the mentioned agent's reply to it, and the author's own edit
// and delete (lockedCommentForCorrection). It takes the owner's lock in the same order without
// the closed refusal.
func (s *server) lockedCommentAllowingClosed(ctx context.Context, tx pgx.Tx, id string) (model.Comment, error) {
	if _, err := s.lockOwnerOfComment(ctx, tx, id); err != nil {
		return model.Comment{}, err
	}
	return s.loadComment(ctx, tx, id)
}

// correctionActor is the writer of a write that records who made it and takes every credential:
// a correction, an edit or a delete, of a comment (editCommentAs, deleteCommentAs) or of an issue
// message (editMessageAs, deleteMessageAs, message_corrections.go); a document's title correction
// (renameArtifactTo, artifact_rename.go); and a suggestion's accept and reject and a thread's
// reopen (commentActionAs, reopenCommentAs). The /api/v1 and the /api/v2 route of each resolve it
// before the shared work runs. The author of a post is a session or a person, so the corrections
// read both, and each of the others records the one it resolves.
//
// The session comes first, through requireActor: the one the credential proves, or the one the
// body names, which is how a bearer names its writer on every other write it makes, the post's
// own create among them. A caller that names a session acts as that session: a correction's
// author check compares that session with the author, and the other writes record it.
//
// What is left is a credential that proves no session on a call that names none either. Where
// it holds the person scope it is a person's own - their browser's cookie, or a personal token
// of theirs - and the caller is that person (actingPerson), the path the person half of the
// author rule has always taken and the one the spec keeps for a personal token. Without it
// such a token could correct nothing: bearerSessionActor would ask its body to name a session
// (400 ACTOR_KIND), and a session is not the author of the comment its owner wrote in a
// browser (403 NOT_AUTHOR). Every other credential that proves no session - the deployment's
// shared token, a pod's service-account token - holds no person scope, and names its session in
// the body or is refused 400 ACTOR_KIND.
// The ask reword reaches the person along its own path: rewordAsk resolves the actor with
// requireActor and, where the credential holds the person scope (callerHoldsScope), the person
// beside it, and falls back to that person only where the session it resolved is not the ask's
// author (asks.go).
//
// The person's act names the agent beside them, from `?session=` (actingPerson). The body
// names no writer at all in that arm, so actSessionFromBody would have nothing to read.
//
// ok is false once it has written the refusal.
func (s *server) correctionActor(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (model.Actor, bool) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return model.Actor{}, false
	}
	// The session the credential proves, and a body that names a writer at all: the two
	// bearerSessionActor reads, through the predicates it reads them with (server.go), so a
	// body naming anything but the session it acts as is answered there and not silently taken
	// as its owner's own write.
	if !credentialProvesSession(caller) && !actorNamesWriter(supplied) && caller.Credential.Holds(model.ScopePerson) {
		return s.actingPerson(w, r)
	}
	return s.requireActor(w, r, supplied)
}

// lockedCommentForCorrection is the prologue both corrections of a comment take, the comment
// twin of lockedMessageForCorrection (message_corrections.go): the prologue that does not refuse
// a closed owner - a wrong post nobody can correct after the issue closes is the defect these
// two routes exist for, and a correction adds no new work to a closed issue - and then the
// refusals in the order every write of this change takes them: the author first, so a caller
// that is not the author learns nothing else about the post; then a post already deleted, since
// a delete is final. A comment has no kind to refuse on, which the message twin refuses between
// the two. verb names the write in each refusal.
//
// The author is compared as a writer and not field by field: a person's actor carries the
// credential that acted beside them (model.ActorAct), so an agent correcting its person's
// comment carries an Act the stored author has not, and the person is who the authorship is
// about.
//
// ok is false once it has written the refusal.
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
// "message" - whose writer is not its author: the refusal of lockedCommentForCorrection and of
// lockedMessageForCorrection (message_corrections.go), on /api/v1 and /api/v2 alike. Its message
// names both writers the author check compared, the author Dispatch records and the writer this
// request resolved to (correctionActor), so a caller refused learns which writer it was taken
// for and whose post it tried to change.
func refuseNotTheAuthor(w http.ResponseWriter, r *http.Request, kind, verb string, author, writer model.Actor) {
	writeError(w, r, apicode.NotAuthor, fmt.Sprintf(
		"only the %s author may %s it: Dispatch records %s as its author, and this request writes as %s",
		kind, verb, writerNamed(author), writerNamed(writer)))
}

// writerNamed names a writer as a refusal reads it: a person as `person <login>`, in the canonical
// form the author check compares (model.Actor.SameAs), a session as `session <id>`, and a writer
// of any other kind, such as Dispatch's own `system`, by its kind and id. A person's actor may
// carry the agent that acted for them (model.ActorAct); the writer is the person all the same,
// as the author check reads it, so the act is not named.
func writerNamed(actor model.Actor) string {
	switch actor.Kind {
	case "user":
		return "person " + model.CanonicalLogin(actor.ID)
	case "session":
		return "session " + actor.ID
	}
	return actor.Kind + " " + actor.ID
}

// lockOwnerOfComment reads the comment and locks its owner, answering whether that owner is
// open. A deleted project document is not refused here: resolving, reopening, editing, deleting
// and delivering an existing comment write no document text, and accept/reject check the anchored
// document's mark themselves.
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

func (s *server) reopenComment(w http.ResponseWriter, r *http.Request) {
	s.commentAction(w, r, "reopen")
}

// reopenCommentAs reopens the comment thread the path's {id} names as actor, once the route has
// resolved who acts: the work of POST /api/v1/comments/{id}/reopen and of PUT
// /api/v2/comments/{id}/state {state: open}. It answers the comment itself, or the refusal.
func (s *server) reopenCommentAs(w http.ResponseWriter, r *http.Request, actor model.Actor) {
	if err := s.deps.Docs.WithPrepared(r.Context(), nil, func(ctx context.Context) error {
		return s.reopenCommentPrepared(w, r.WithContext(ctx), actor)
	}); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) reopenCommentPrepared(w http.ResponseWriter, r *http.Request, actor model.Actor) (stale error) {
	tx, err := s.beginCommentHolding(r.Context(), r.PathValue("id"))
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
	// Everything up to Commit is the read phase (Docs.Join): this route and ProjectMark queue their
	// writes on the ledger, in the order made, and Commit sends them as one batch.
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
	// A reopen is refused above on a reply, so the mark this writes is the thread's own; a
	// resolved orphaned suggestion reopens like any thread (projectThreadMark).
	if err := s.projectThreadMark(documentCtx, tx, ledger, comment, actor); err != nil {
		if errors.Is(err, docs.ErrPreparationStale) {
			return err
		}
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
		return s.documentWriteError(w, r, err)
	}
	s.publish(r.Context(), *event)
	WriteJSON(w, http.StatusOK, newShapedComment(comment, wantsDisplayTrees(r)))
	return nil
}

// editCommentInput is the body of PATCH /api/v1/comments/{id} and of PATCH /api/v2/comments/{id}
// (editCommentV2), and the edit PUT /api/v2/comments/{id}/body makes of its own
// (putCommentBodyV2).
//
// actor is who makes the edit, for a bearer caller that names its own session: the route is the
// author's, and an agent's comment has an author of kind session, so a session that reads its
// own writer from no credential names it here, exactly as the resolve below does
// (commentAction). A person's credential names them and carries no actor at all.
//
// blocks and base_revision are the ids the dashboard editor carried through the edit: each
// block's id and where its span starts in body, in UTF-16 code units, against the comment's
// revision the editor read them at (refs.IndexItem). Without them the ids follow the text.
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

// editCommentAs rewrites the body of the comment the path's {id} names as input asks, by actor,
// once the route has read its body and resolved who acts (correctionActor): the work of PATCH
// /api/v1/comments/{id}, PATCH /api/v2/comments/{id} and PUT /api/v2/comments/{id}/body. It
// answers the comment itself, or the refusal.
//
// match is the ETags a PUT of the body names in If-Match, and nil for both PATCH routes, which
// write over whatever the comment holds and read base_revision only as the revision their carried
// blocks were read at. With match the edit is held to it under the owner lock
// (commentBodyPrecondition), which reads the body as GET /api/v2/comments/{id}/body answers it and
// compares its ETag; its carried blocks take the revision of that read, the one the matching ETag
// names, as their base, a body that changes nothing answers that read and writes nothing
// (commentBodyUnchanged), and it answers the body it wrote under its new ETag, read in its own
// transaction once its writes have run.
func (s *server) editCommentAs(w http.ResponseWriter, r *http.Request, actor model.Actor, input editCommentInput, match *ifMatch) {
	if err := s.deps.Docs.WithPrepared(r.Context(), nil, func(ctx context.Context) error {
		return s.editCommentPrepared(w, r.WithContext(ctx), actor, input, match)
	}); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

// editCommentPrepared is editCommentAs' transaction (docs.WithPrepared): it answers the edit
// itself, whatever it answers, and returns nil, except where the preparation was stale or a try of
// its writes was refused (documentWriteRetry), which it returns having answered nothing and rolled
// back, for WithPrepared to run it again.
func (s *server) editCommentPrepared(w http.ResponseWriter, r *http.Request, actor model.Actor, input editCommentInput, match *ifMatch) (stale error) {
	// An edit stores line feeds alone, as a comment's creation does (writeComment): the
	// display read ends a line at a carriage return too, but a body that holds one draws
	// differently in every other reader of the stored text. The carried offsets below are the
	// dashboard editor's, and a ProseMirror document holds no carriage return, so no offset this
	// normalisation shortens is one a caller sent.
	input.Body = pmdoc.LineFeeds(input.Body)
	if strings.TrimSpace(input.Body) == "" {
		writeError(w, r, apicode.InvalidComment, "comment body is required")
		return
	}
	if err := blockBoundError(itemblocks.Check("body", input.Body)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// The delivery targets the new body names, read with the shared reader by the rules every
	// body's parties are read by (readBodyParties), in the body's order. The edit refuses nothing
	// for them: it stores whatever text it was given, as it always has, and a party reference whose
	// route model.ParseRoute cannot read is stored as text and is no delivery target, the way an
	// answer reads one (answerPartiesOf). A target below that the comment holds no mention row for
	// is added, with its attempt and its intent (dispatch://INFRA-7343, R1), while the comment holds
	// fewer than maxCommentMentions mentions, the create's bound; a target past it stays text in the
	// stored body, as every target of an edit was before INFRA-7343.
	var parties commentParties
	readBodyParties(&parties, map[string]struct{}{}, text.ExtractAt(input.Body, s.deps.Origins))
	if input.Blocks != nil && input.BaseRevision == nil && match == nil {
		writeError(w, r, apicode.InvalidComment, "blocks: requires base_revision, the comment's revision the blocks were read at")
		return
	}
	tx, err := s.beginCommentHolding(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	// The prologue that keeps lockedComment's 409 ISSUE_CLOSED off this route and refuses every
	// caller but the author of a comment that stands.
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
	// The owner lock above decided this comment is edited, a closed issue's included, so its
	// anchor's document writes are comment marks (docs.WithCommentMarks): the margin projection
	// below, which a closed issue takes as it takes the edit. A comment carrying a pending
	// suggestion takes the context here, where the create withholds it from one: the projection
	// rewrites the record of a mark that already stands - the comment's body is that record's
	// text - and places no suggestion of its own, and a new suggestion is what a closed issue
	// refuses.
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
	// Everything up to Commit is the read phase (Docs.Join): this route and ProjectMark queue their
	// writes on the ledger, in the order made, and Commit sends them as one batch. edited_at is the
	// transaction's now(), which the queued update writes, read here so the projection and the
	// event carry it before that update runs.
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
		if errors.Is(err, docs.ErrPreparationStale) {
			return err
		}
		s.writeHandlerError(w, r, err)
		return
	}
	// An edit of a comment's words made for a run (store.WithRun, which withinGoingRun puts on a
	// request naming its run) names the comment as changed by that run where it changed them
	// (spec requirement r-interaction). Nothing else this route writes reaches the comment's node,
	// so it writes that node for the run (planCommentChangedForRun). The node write is queued after
	// the row's update, its references and its mark, and what it states right after comment.edited
	// (graphstore.QueueCaused over graphstore.LatestEvent), as an issue's own field write does
	// (writeIssue).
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
			return s.documentWriteError(w, r, err)
		}
		s.publish(r.Context(), *event)
		s.storeBodyDisplayTrees(r.Context(), comment.ID, input.Body)
		writeCommentBody(w, written)
		return
	}
	// The mentions are read once, before the write (allMentions above): this hydrate reads the
	// deliveries and the reply block alone, and the comment keeps the mentions the edit decided.
	hydrated, err := s.hydrateCommentDeliveriesAndReplies(r.Context(), tx, actor, []model.Comment{comment})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	comment = hydrated[0]
	// The stamp queueLoggedEvent queues with the event appends no event, so the id sequence still
	// names comment.edited here.
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, commentNode, graphstore.LatestEvent)
		return nil
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := ledger.Commit(r.Context()); err != nil {
		return s.documentWriteError(w, r, err)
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
	return nil
}

// planCommentChangedForRun plans the write of comment's node that names it changed at at by by,
// for the run ctx carries (graphstore.PlanChangedForRun), for a write of the comment's row that
// reaches no node of the store: an edit of its words (editComment) and its delete
// (deleteComment), each made for a run (store.WithRun, which withinGoingRun puts on a request
// naming its run). The comment is a node of the store where its row names its node
// (comments.node_kind), which a comment left out of the store (commentStored's unprojected), or
// one a process of the release before wrote and the backfill has not stated yet, does not, and has
// none for a run to name. That column is read here, in the caller's read phase and for a run
// alone, under the owner lock every writer of the comment holds, in the one statement that reads
// the scope of what the comment belongs to (graphstore.CommentScopeOf). The node is the one the
// create and the backfill write (graphstore.CommentFacts' node): in that project, or between those
// parties, made by its author at its created_at. Its relations stand as they were stated and are
// stated again by nobody. It answers the zero Uncaused, for which QueueNodes and QueueCaused queue
// nothing, for no run and for a comment the store holds no node of. The caller queues the node
// write (graphstore.QueueNodes) after its row's write and every document write it makes, and what
// it states right after its own event (graphstore.QueueCaused over graphstore.LatestEvent).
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

// recordOrphanedCommentAnchor records on the comment's row what a document write just found:
// the mark its anchor names is no longer in the document (docs.ErrAnchorOrphaned). The anchor
// keeps everything else it carries, so the comment still reads as the one made on that quote,
// and the write is queued on the caller's own ledger, which both callers of this then end their
// own way: the accept and the reject arms of commentActionAs commit the orphaning, with the event
// that dates it (queueOrphanedAnchorEvent), and answer 409, where deleteCommentAs carries on and
// deletes the comment, whose comment.deleted carries the orphaned anchor.
//
// Only the orphaned key is written, the one key this refusal decides: writing the whole anchor
// would write back every other key of the column as this transaction read it, which is not what
// orphaning an anchor means. The narrow write says what it changes, and the artifact the
// comment's anchored_to tuple names stays among the rest, so this write restates nothing the
// store holds.
func recordOrphanedCommentAnchor(ledger *docs.Ledger, comment *model.Comment) error {
	comment.Anchor.Orphaned = true
	return queueExec(ledger, `
		update comments set anchor = jsonb_set(anchor, '{orphaned}', to_jsonb(true)) where id = $1
	`, comment.ID)
}

// queueOrphanedAnchorEvent queues on ledger the comment.anchor_refreshed that dates the orphaning
// of comment's anchor, which an accept or a reject records when it finds the mark gone
// (recordOrphanedCommentAnchor). It is the event an anchor refresh appends for a comment whose
// mark it finds gone (commentAnchorRefreshEvent): the comment's row as the orphaning leaves it,
// with its mention and delivery rows, and its anchor document's name, project key and slug. A
// read at a cut takes the anchor of the comment's newest event at the cut, so without this event
// a read at a cut after the orphaning and before the comment's next event gave the anchor as not
// orphaned (asof.CommentAnchorsOrphanedNotGivenStatement). The route publishes the event after
// its commit.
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

// commentAction answers POST /api/v1/comments/{id}/resolve, /accept, /reject and /reopen: the
// work commentActionAs does, or reopenCommentAs for a reopen, by the writer resolved from the
// optional body's actor. A resolve resolves it through requireActor; an accept, a reject and a
// reopen through correctionActor, which also takes a person's own credential that names no writer
// as that person. A path id that is no id is refused 400 COMMENT_ID_INPUT before the body is read
// (requireUUIDPath).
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
	s.commentActionAs(w, r, actor, action)
}

// commentActionAs resolves the comment the path's {id} names, or accepts or rejects its
// suggestion, as actor, once the route has resolved who acts: the work of POST
// /api/v1/comments/{id}/resolve, /accept and /reject and of PUT /api/v2/comments/{id}/state
// {state: resolved, accepted or rejected}. It answers the comment itself, an accept with
// whether its text was lost (acceptedComment), or the refusal.
func (s *server) commentActionAs(w http.ResponseWriter, r *http.Request, actor model.Actor, action string) {
	if action == "accept" {
		r = s.withDocumentWriter(r)
	}
	// Prepare the anchored document before the transaction. Suggestion reads and margin writes
	// share its stamp-checked stored state, without loading a room. The owner-locked comment read
	// still decides the operation; discovery handles any document not found by this unlocked read.
	var prepare []string
	if pool, err := s.readyPool(); err == nil {
		var anchored *string
		if err := pool.QueryRow(r.Context(), `select anchor->>'artifact_id' from comments where id = $1`, r.PathValue("id")).Scan(&anchored); err == nil && anchored != nil {
			prepare = []string{*anchored}
		}
	}
	if err := s.withPreparedWrite(r.Context(), prepare, func(ctx context.Context) error {
		return s.commentActionIn(w, r.WithContext(ctx), actor, action)
	}); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

// commentActionIn is commentActionAs' transaction, once the comment's document is prepared
// (docs.WithPrepared): it answers the action itself, whatever it answers, and returns nil, except
// where the preparation was stale (docs.ErrPreparationStale), which it returns having answered
// nothing and rolled back, for WithPrepared to run it again.
func (s *server) commentActionIn(w http.ResponseWriter, r *http.Request, actor model.Actor, action string) (stale error) {
	tx, err := s.beginCommentHolding(r.Context(), r.PathValue("id"))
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
	artifactName, err := s.commentArtifactName(r.Context(), tx, comment)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	projectionKind := ""
	eventType := "comment.resolved"
	resolvedBy, err := encodeJSON(actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// Everything up to Commit is the read phase (Docs.Join): this route and the document operations
	// queue their writes on the ledger, in the order made, and Commit sends them as one batch.
	// resolved_at is the transaction's now(), which the queued update writes, read here so the
	// projection and the event carry it before that update runs.
	switch action {
	case "resolve":
		// An orphaned suggestion's mark is gone, so it has no projection kind to carry; the
		// resolve still lands and ProjectMark writes only the marks map. Resolve is the one way
		// to close a suggestion that can no longer be accepted or rejected.
		kind, kindErr := s.commentProjectionKind(documentCtx, comment)
		if errors.Is(kindErr, docs.ErrPreparationStale) {
			return kindErr
		}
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
		// Both move the suggestion's replacement text into the document, and the delete cleared
		// that text with the body, so neither has anything left to move. It is refused before
		// the suggestion itself is read, since the delete took that too. A resolve of a deleted
		// thread stands: it moves no text.
		if comment.DeletedAt != nil {
			s.writeHandlerError(w, r, deletedPostError(refs.ItemComment))
			return
		}
		if comment.Suggestion == nil {
			writeError(w, r, apicode.InvalidSuggestion, "accept and reject require a suggestion")
			return
		}
		// Both write the suggestion's document, so a document an earlier build's delete marked
		// refuses both, 410 ARTIFACT_DELETED, before the suggestion's own state is read. No route
		// of this build writes or clears the mark. A resolve writes no document text and stands.
		if comment.Anchor != nil {
			if _, err := loadLiveArtifactRowByID(r.Context(), tx, comment.Anchor.ArtifactID); err != nil {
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
		if errors.Is(kindErr, docs.ErrPreparationStale) {
			return kindErr
		}
		if kindErr != nil && !errors.Is(kindErr, docs.ErrAnchorMissing) {
			s.writeHandlerError(w, r, kindErr)
			return
		}
		if kindErr == nil {
			projectionKind = kind
		}
		if comment.Anchor != nil {
			var markErr error
			if action == "accept" {
				markErr = s.deps.Docs.AcceptSuggestion(documentCtx, comment.Anchor.ArtifactID, comment.Anchor.MarkID, comment.Suggestion.ReplaceWith, actor)
			} else {
				markErr = s.deps.Docs.RejectSuggestion(documentCtx, comment.Anchor.ArtifactID, comment.Anchor.MarkID, actor)
			}
			if errors.Is(markErr, docs.ErrPreparationStale) {
				return markErr
			}
			if markErr != nil {
				if !errors.Is(markErr, docs.ErrAnchorOrphaned) {
					s.writeHandlerError(w, r, markErr)
					return
				}
				// An anchor already orphaned changes nothing, and appends no event, as a refresh
				// that changes nothing appends none.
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
				if err := ledger.Commit(r.Context()); err != nil {
					return s.documentWriteError(w, r, err)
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
		// The decision is merged into the column (jsonb ||), so every key the create stored and
		// this write does not name stays: the kind, which the delete of a rejected suggestion reads
		// to tell an insert's quote, the comment's own words, from document text (deleteCommentAs).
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
		// The owner's lock this transaction holds keeps the suggestion as it was read above, so the
		// guard finds it undecided; were it decided, the update's callback refuses as the read
		// refused it, and Commit returns that refusal. The read above found the column holding a
		// suggestion, an object, so the merge has an object to merge into.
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
			if errors.Is(err, docs.ErrPreparationStale) {
				return err
			}
			s.writeHandlerError(w, r, err)
			return
		}
	}
	events := make([]*model.Event, 0, 2)
	if action == "accept" {
		// Accepting a suggestion is a decision, so it names the version it produced; the
		// transactional apply never schedules a settle (R30), so this is the only version write.
		summary := acceptedVersionName(comment.Body, comment.Anchor.Quote, comment.Suggestion.ReplaceWith)
		named, err := s.deps.Docs.NamedVersion(documentCtx, comment.Anchor.ArtifactID, summary, actor)
		if err != nil {
			return s.documentWriteError(w, r, err)
		}
		// The version records the comment whose accept named it (artifact_versions.accepted_from),
		// in this transaction, so the comment's delete finds the version by that link and renames
		// it (renameAcceptedVersion) however many other versions of the document carry its time.
		// The update is queued after the version's insert, which NamedVersion queued above.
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
	comment, err = s.hydrateWrittenComment(r.Context(), tx, actor, comment)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := ledger.Commit(r.Context()); err != nil {
		return s.documentWriteError(w, r, err)
	}
	s.publish(r.Context(), appendedEvents(events...)...)
	if action == "accept" {
		// The accepted text may have gone the way an edit's can: removed by a concurrent browser
		// change after this write's version was rendered and before it reached the room, which is
		// past undoing (LEGION-269). The accept stands and says so.
		lost, known := ledger.LostOps(comment.Anchor.ArtifactID)
		accepted := acceptedComment{shapedComment: newShapedComment(comment, wantsDisplayTrees(r))}
		if known {
			gone := len(lost) > 0
			accepted.Lost = &gone
		}
		WriteJSON(w, http.StatusOK, accepted)
		return
	}
	WriteJSON(w, http.StatusOK, newShapedComment(comment, wantsDisplayTrees(r)))
	return nil
}

// acceptedComment is the accept route's response: the comment, plus whether the live document
// already lacks the text the accept wrote. It is null when the check reached no verdict - the
// publish failed and the room is reloading, or the room holds a tree too deep to read - which is
// not the same statement as false, exactly as an edit's lost_ops distinguishes them.
type acceptedComment struct {
	shapedComment
	Lost *bool `json:"lost"`
}

// acceptedVersionName is the name an accept gives the document version it makes: the comment's
// body, or the change the suggestion made where the comment has no body. The name rides the
// artifact.version event, so it takes the part an event carries (model.EventBody): a comment
// body is bounded block by block and can be far longer than that. A delete of the comment
// renames that version to the name a suggestion with no body takes (renameAcceptedVersion),
// so the one form is written here for both.
func acceptedVersionName(body, quote, replaceWith string) string {
	name := strings.TrimSpace(body)
	if name == "" {
		name = fmt.Sprintf("Accepted suggestion: %q → %q", quote, replaceWith)
	}
	name, _ = model.EventBody(name)
	return name
}
