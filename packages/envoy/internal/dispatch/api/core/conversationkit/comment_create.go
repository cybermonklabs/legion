package conversationkit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

//carry:part comment_row.go

//carry:part comment_thread_target.go

//carry:part comment_input.go

//carry:part comment_thread_target.go

func (s *Server) ReplayComment(w http.ResponseWriter, r *http.Request, point core.CommentRecovery, stored []byte) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	ctx, pool := r.Context(), s.Deps.Store.Pool
	comment, err := s.LoadComment(ctx, pool, point.CommentID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	hydrated, err := s.HydrateCommentSideTables(ctx, pool, who, []model.Comment{comment})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteRefreshed(w, r, http.StatusCreated, stored, core.ReplayedComment{Comment: hydrated[0], JoinedThread: point.JoinedThread, Under: point.Under})
}

//carry:part comment_thread_target.go

//carry:part comment_routes.go

type commentWrite struct {
	tx                pgx.Tx
	lock              store.OwnerLock
	status            *string
	CommentResolution `dispatch:"private"`
}

//carry:part comment_routes.go

func (s *Server) beginCommentWrite(
	ctx context.Context, owner core.Owner, resolved CommentResolution, write core.ClosedWrite, place func(context.Context, pgx.Tx) error,
) (commentWrite, error) {
	var lock store.OwnerLock
	var status *string
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		if lock, status, err = s.lockCommentOwner(ctx, tx, owner, resolved.route, write); err != nil {
			return err
		}
		return place(ctx, tx)
	})
	if err != nil {
		return commentWrite{}, err
	}
	return commentWrite{tx: tx, lock: lock, status: status, CommentResolution: resolved}, nil
}

type commentPlace struct {
	responds *respondsTo
	thread   CommentThreadTarget
	repair   refs.ItemRepair
}

func (s *Server) commentPlaceOf(ctx context.Context, tx pgx.Tx, actor, reader model.Actor, owner core.Owner, input core.CommentInput) (commentPlace, error) {
	under, responds, err := CommentTreePlace(ctx, tx, reader, owner, input)
	if err != nil {
		return commentPlace{}, err
	}
	place := commentPlace{responds: responds}
	if place.thread, place.repair, err = s.NormalizeCommentThreadTarget(ctx, tx, actor, owner, input); err != nil {
		return commentPlace{}, err
	}
	place.thread.Under = under
	if root := place.thread.ReplyRoot; root != nil {
		return place, core.ClaimCommented(tx, *root)
	}
	return place, s.claimAnchorDocument(ctx, tx, owner, input.Anchor, core.CommentMarkKind(input))
}

//carry:part comment_routes.go

func (s *Server) CreateCommentFor(w http.ResponseWriter, r *http.Request, owner core.Owner) {
	var input core.CommentInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.ValidateAndWriteComment(w, r, owner, input)
}

func (s *Server) ValidateAndWriteComment(w http.ResponseWriter, r *http.Request, owner core.Owner, input core.CommentInput) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.ValidateAndWriteComment(w, r, owner, input)
	}) {
		return
	}
	input.Body = pmdoc.LineFeeds(input.Body)
	if input.Suggestion != nil {
		suggestion := *input.Suggestion
		suggestion.ReplaceWith = lineending.ToLF(suggestion.ReplaceWith)
		input.Suggestion = &suggestion
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	visibility := graphstore.VisibilityProject
	if input.Visibility != "" {
		proving, ok := s.ActingReader(w, r)
		if !ok {
			return
		}
		var err error
		if visibility, err = graphstore.VisibilityFor(input.Visibility, proving); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if err := CommentBodyRefusal(input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := core.BlockBoundError(itemblocks.Check("body", input.Body)); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := ReplyQuoteRefusal(apicode.InvalidComment, "reply_to_block", input.ReplyToBlock, input.Quote, input.Occurrence); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := CommentRespondsToInput(owner, input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	input, err := CommentUnderInput(owner, input)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var reader model.Actor
	if input.Under != nil || input.RespondsTo != nil {
		if reader, ok = s.underReader(w, r); !ok {
			return
		}
		pool, err := s.ReadyPool()
		if err == nil {
			input, err = CommentRespondsTo(r.Context(), pool, reader, owner, input)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	bodyParties := pmdoc.ReadBodyPartyReferences(input.Body, s.Deps.Origins)
	delivery, parties, err := ValidateCommentMentions(input, bodyParties)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteComment(w, r, owner, ValidatedComment{Input: input, Actor: actor, Visibility: visibility, Delivery: delivery, Parties: parties, Reader: reader})
}

type ValidatedComment struct {
	Input      core.CommentInput `json:"-" dispatch:"private"`
	Actor      model.Actor       `json:"-" dispatch:"private"`
	Visibility string            `json:"-" dispatch:"private"`
	Delivery   string            `json:"-" dispatch:"private"`
	Parties    threads.Parties   `json:"-" dispatch:"private"`
	Reader     model.Actor       `json:"-" dispatch:"private"`
}

func (s *Server) WriteComment(w http.ResponseWriter, r *http.Request, owner core.Owner, validated ValidatedComment) {
	input, actor, visibility, delivery, parties := validated.Input, validated.Actor, validated.Visibility, validated.Delivery, validated.Parties
	mentionTargets := parties.Targets
	isSuggestion := input.Suggestion != nil
	write := CommentClosedWrite(input)
	if len(mentionTargets) > 0 {
		if err := s.RefuseOwnerBeforeLocking(r.Context(), owner, write); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	} else if owner.IssueKey != nil {
		if err := s.RefuseMissingIssueOnPool(r.Context(), *owner.IssueKey); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	var place commentPlace
	start, err := core.ResolveThenLock(r.Context(),
		func(ctx context.Context) (CommentResolution, error) {
			return s.resolveCommentDeliveries(ctx, owner, input, mentionTargets, delivery)
		},
		func(ctx context.Context, resolved CommentResolution) (commentWrite, error) {
			return s.beginCommentWrite(ctx, owner, resolved, write, func(ctx context.Context, tx pgx.Tx) (err error) {
				place, err = s.commentPlaceOf(ctx, tx, actor, validated.Reader, owner, input)
				return err
			})
		},
		core.Errorf(apicode.RouteChanged,
			"the issue's delivery route changed while this comment was being written; post it again"),
	)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	tx, status, resolvedMentions := start.tx, start.status, start.Mentions
	mentions := append([]model.Mention{}, resolvedMentions...)
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.Deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	if !isSuggestion {
		documentCtx = docs.WithCommentMarks(documentCtx)
	}
	responds, threadTarget, repair := place.responds, place.thread, place.repair
	if repair.Owed() {
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			repair.Queue(b)
			return nil
		}); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if err := CommentTurnRefusal(input, threadTarget.AskID != nil); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	input.ReplyTo = threadTarget.ReplyTo
	input.AskID = threadTarget.AskID
	replyRoot := threadTarget.ReplyRoot
	turn := threadTarget.ReplyTurn(actor, input.Turn)
	rowID := CommentRowID()
	joinedThread, err := joinedThreadBy(r.Context(), tx, actor, threadTarget, rowID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	markKind := core.CommentMarkKind(input)
	var advice *displaymodel.WriteAdvice
	if owner.IssueKey != nil && status != nil {
		appending := "comment.created"
		record := documentkit.IsCadenceRecord(input.Body)
		if record {
			appending = ""
		}
		advice = documentkit.Of(s.Server).WriteAdvice(
			r.Context(), tx, core.RouteName(r.Context()), *owner.IssueKey, actor, documentkit.AdviceAsks{}, *status, appending, false,
		)
		if record && advice != nil {
			advice.SessionWritesSinceHuman = nil
		}
	}
	anchor, artifactName, err := s.resolveAnchor(documentCtx, tx, owner, input.Anchor, markKind, rowID, actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	snapshot, err := s.snapshotAnchor(documentCtx, anchor, actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}

	projection := model.Comment{Anchor: anchor}
	if input.Suggestion != nil {
		projection.Suggestion = &model.Suggestion{ReplaceWith: input.Suggestion.ReplaceWith}
	}
	projectionKind, err := s.CommentProjectionKind(documentCtx, projection)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var suggestion *model.Suggestion
	if input.Suggestion != nil {
		suggestion = &model.Suggestion{ReplaceWith: input.Suggestion.ReplaceWith}
	}
	comment := model.Comment{
		ID: rowID, IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID, Author: actor, Body: input.Body, Anchor: anchor,
		ReplyTo: input.ReplyTo, Answers: threadTarget.Answers, AskID: input.AskID, Turn: turn, Suggestion: suggestion,
		Mentions: mentions, Deliveries: []model.CommentDelivery{}, RepliesToBlock: threadTarget.ReplyBlock.NodeID(),
	}
	if threadTarget.ReplyBlock != nil {
		issueKey, project, slug, err := s.OwnerAddress(r.Context(), tx, owner)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		comment.ReplyBlock = threadTarget.ReplyBlock.ReplyBlock(issueKey, project, slug)
	}
	reads, err := ReadNewComment(r.Context(), tx, comment)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ranked, err := treeTuples(r.Context(), tx, actor, core.Deref(owner.IssueKey), core.Deref(input.Under), input.After, responds,
		graphstore.KindComment, rowID, reads.createdAt)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	stored, err := QueueCommentRow(r.Context(), tx, ledger, &comment, visibility, projectionKind, reads,
		append(threadTarget.Under.tuples(graphstore.KindComment, rowID, actor, reads.createdAt), ranked...)...)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		return core.QueueRequestKeyRecovery(r.Context(), b, core.CommentRecovery{CommentID: rowID, JoinedThread: joinedThread, Under: threadTarget.Under.address()})
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	waitingOn := threadTarget.WaitingOnAfter(turn)
	registered := comment
	if comment.Anchor != nil {
		ledger.RegisterPendingAnchor(docs.PendingAnchor{
			ID: comment.ID, Kind: markKind, Anchor: *comment.Anchor, Open: true, Writes: docs.RefreshWritesRow,
		})
		if err := s.Deps.Docs.ProjectMark(documentCtx, comment.Anchor.ArtifactID, comment.Anchor.MarkID, CommentMarkRecord(comment, nil, projectionKind), actor); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	var reopenedRoot *model.Comment
	var reopenedArtifactName string
	var people []string
	kind := "comment"
	if comment.AskID != nil {
		kind = "ask"
	}
	if err := queuePersonMentions(r.Context(), tx, ledger, threads.Write{
		ThreadID: core.CommentThread(comment), Kind: kind, ItemKind: "comment", IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID,
		ID: comment.ID, At: comment.CreatedAt, Author: actor, BodyPeople: parties.BodyPeople,
	}, parties.People, parties.Explicit, &people); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if replyRoot != nil {
		root := *replyRoot
		if ReplyReopensRoot(root) {
			if err := QueueReopen(ledger, &root); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			reopenedRoot = &root
			s.RegisterCommentAnchor(ledger, root, actor)
			reopenedArtifactName, err = s.CommentArtifactName(r.Context(), tx, root)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
		if root.Anchor != nil {
			replies, err := s.LoadReplyChain(r.Context(), tx, core.EveryReader, "reply_to", root.ID)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			replies = withReply(replies, comment)
			rootProjectionKind := ""
			kind, kindErr := s.CommentProjectionKind(documentCtx, root)
			if kindErr != nil && !errors.Is(kindErr, docs.ErrAnchorMissing) {
				s.WriteHandlerError(w, r, kindErr)
				return
			}
			if kindErr == nil {
				rootProjectionKind = kind
			}
			if err := s.Deps.Docs.ProjectMark(documentCtx, root.Anchor.ArtifactID, root.Anchor.MarkID, CommentMarkRecord(root, replies, rootProjectionKind), actor); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
	}
	attempts := make([]model.CommentDelivery, len(resolvedMentions))
	for index, mention := range resolvedMentions {
		if err := core.QueueExec(ledger, `
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
			values ($1, $2, $3, $4)
		`, comment.ID, mention.Target, mention.Delivery, mention.SessionID); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := QueueMentionAttempt(ledger, comment.ID, mention, &attempts[index]); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	referenceChanges, err := s.QueueCommentReferences(r.Context(), tx, ledger, comment, reads)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	events := []*model.Event{}
	if snapshot != nil {
		snapshotEvent, err := documentkit.Of(s.Server).CommitArtifactVersionEvent(ledger, owner, actor, anchor.ArtifactID, artifactName, *snapshot, nil)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		events = append(events, snapshotEvent)
	}
	if reopenedRoot != nil {
		payload, err := s.CommentEventPayload(r.Context(), tx, ledger, reopenedRoot, reopenedArtifactName, CommentEventThread{}, model.ReferenceChanges{})
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		event, err := s.QueueEvent(ledger, model.CommentReopened.New(owner.Event(actor), actor, payload))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		events = append(events, event)
	}
	event, err := s.QueueCommentCreated(
		r.Context(), tx, ledger, owner, &comment, artifactName, threadTarget, waitingOn, referenceChanges, start.CommentResolution, stored, reads,
	)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	events = append(events, event)
	comment.Anchor = AnchorTheWriteLeft(ledger, comment.ID, comment.Anchor)
	if comment.AskID != nil {
		following, err := asks.FollowAuthor(r.Context(), ledger.Asks, start.lock, *comment.AskID, actor, comment.CreatedAt)
		if err == nil {
			err = ledger.Queue(func(b *store.WriteBatch) error {
				following.QueueCaused(b, graphstore.LatestEvent)
				return nil
			})
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	var intentIDs []string
	if len(resolvedMentions) > 0 {
		if err := QueueMentionIntents(ledger, comment, resolvedMentions, &intentIDs); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if registered.Anchor != nil {
		if refresh, refreshed := model.AnchorRefreshOf(*registered.Anchor, *comment.Anchor); refreshed {
			refreshEvent, err := s.queueCreatedCommentRefresh(r.Context(), tx, ledger, registered, refresh, actor)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			events = append(events, refreshEvent)
		}
	}
	var keep func(context.Context, pgx.Tx) error
	if mutation := core.GoingMutation(r.Context()); mutation != nil {
		if comment.Suggestion == nil || comment.Anchor == nil || comment.IssueKey == nil ||
			mutation.Document == nil || mutation.Item != comment.Anchor.ArtifactID || mutation.DocumentIssue != *comment.IssueKey {
			s.WriteHandlerError(w, r, core.ErrGoingMutation)
			return
		}
		keep = func(ctx context.Context, tx pgx.Tx) error {
			mutation.AnswerBody = core.GoingValue(struct {
				ID string `json:"id"`
			}{comment.ID})
			return mutation.Keep(ctx, tx, &goingplan.Effect{
				Kind: "suggestion", Item: *comment.IssueKey, Artifact: comment.Anchor.ArtifactID,
				Comment: comment.ID, Fields: []string{"suggestion"},
			}, http.StatusCreated)
		}
	}
	err = s.Hooks.RunBeforeCommentCommit(r.Context(), ledger, tx, comment.ID, &intentIDs)
	if err == nil {
		err = ledger.CommitReading(r.Context(), keep)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), core.AppendedEvents(events...)...)
	if event.Payload.(model.CommentEventPayload).BodyTruncated {
		s.StoreBodyDisplayTrees(r.Context(), comment.ID, input.Body)
	}
	comment.Deliveries = attempts
	core.WriteJSON(w, http.StatusCreated, displaymodel.WithAdvice(CommentWriteResponse{
		ShapedComment: texttrees.NewShapedComment(comment, texttrees.Wanted(r)), AskWaitingOn: waitingOn, People: people,
		JoinedThread: joinedThread, Under: threadTarget.Under.address(),
	}, advice))
}

func (s *Server) queueCreatedCommentRefresh(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, comment model.Comment, refresh model.AnchorRefresh, actor model.Actor,
) (*model.Event, error) {
	build, err := s.CommentAnchorRefreshEvent(ctx, tx, comment, actor, false)
	if err != nil {
		return nil, err
	}
	event, err := build(refresh)
	if err != nil {
		return nil, err
	}
	return s.QueueEvent(ledger, event)
}

func joinedThreadBy(ctx context.Context, q core.Queryer, actor model.Actor, target CommentThreadTarget, rowID string) (string, error) {
	if actor.Kind != "session" || target.AskID != nil {
		return "", nil
	}
	if target.ReplyTo == nil {
		return rowID, nil
	}
	state, err := ReadThreadFollowState(ctx, q, *target.ReplyTo, actor.ID)
	if err != nil || state.Following() {
		return "", err
	}
	return *target.ReplyTo, nil
}

type PreparedIssueComment struct {
	comment model.Comment
	reads   commentReads
	index   writequeue.Step
	changes model.ReferenceChanges
}

func (s *Server) QueueIssueComment(
	ctx context.Context, tx pgx.Tx, queue core.WriteQueue, owner core.Owner, author model.Actor, body string,
) (*model.Event, string, error) {
	prepared, err := s.PrepareIssueComment(queue.ReadContext(ctx), tx, owner, author, body)
	if err != nil {
		return nil, "", err
	}
	return s.QueuePreparedIssueComment(ctx, tx, queue, prepared)
}

func (s *Server) PrepareIssueComment(
	ctx context.Context, tx pgx.Tx, owner core.Owner, author model.Actor, body string,
) (*PreparedIssueComment, error) {
	body = lineending.ToLF(body)
	if strings.TrimSpace(body) == "" {
		return nil, fmt.Errorf("the comment that %s leaves on %s%s has no body", author.ID, core.Deref(owner.IssueKey), core.Deref(owner.ArtifactID))
	}
	if err := core.BlockBoundError(itemblocks.Check("body", body)); err != nil {
		return nil, err
	}
	comment := model.Comment{
		ID: CommentRowID(), IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID, Author: author, Body: body,
		Mentions: []model.Mention{}, Deliveries: []model.CommentDelivery{},
	}
	reads, err := ReadNewComment(ctx, tx, comment)
	if err != nil {
		return nil, err
	}
	comment.CreatedAt = reads.createdAt
	changes, index, err := s.PlanPendingItem(ctx, tx, author, refs.ItemComment, comment.ID, body,
		refs.PendingSource{IssueKey: comment.IssueKey, ArtifactID: comment.ArtifactID}, comment.CreatedAt, true, &reads.item)
	if err != nil {
		return nil, err
	}
	return &PreparedIssueComment{comment: comment, reads: reads, index: index, changes: changes}, nil
}

func (s *Server) QueuePreparedIssueComment(
	ctx context.Context, tx pgx.Tx, queue core.WriteQueue, prepared *PreparedIssueComment,
) (*model.Event, string, error) {
	comment := prepared.comment
	stored, err := QueueCommentRow(ctx, tx, queue, &comment, graphstore.VisibilityProject, "", prepared.reads)
	if err != nil {
		return nil, "", err
	}
	if err := queue.Queue(prepared.index); err != nil {
		return nil, "", err
	}
	created, err := s.QueueCommentCreated(ctx, tx, queue, core.OwnerOf(comment.IssueKey, comment.ArtifactID), &comment, "",
		CommentThreadTarget{}, "", prepared.changes, CommentResolution{}, stored, prepared.reads)
	return created, comment.Body, err
}

func ReplyReopensRoot(root model.Comment) bool {
	decided := root.Suggestion != nil && root.Suggestion.Accepted != nil
	return root.Resolved && !decided
}

// QueueReopen queues on ledger the write that reopens comment, and reopens it in place.
func QueueReopen(ledger *docs.Ledger, comment *model.Comment) error {
	if err := core.QueueExec(ledger, `
		update comments
		set resolved = false, resolved_by = null, resolved_at = null
		where id = $1
	`, comment.ID); err != nil {
		return err
	}
	comment.Resolved, comment.ResolvedBy, comment.ResolvedAt = false, nil, nil
	return nil
}

//carry:part comment_row.go
