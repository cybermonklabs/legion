package conversationkit

import (
	"context"
	"errors"
	"net/http"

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

//carry:part comment_delivery_route.go

type commentWrite struct {
	tx                pgx.Tx
	lock              store.OwnerLock
	status            *string
	CommentResolution `dispatch:"private"`
}

//carry:part comment_delivery_route.go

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

//carry:part comment_delivery_route.go

func (s *Server) CreateCommentFor(w http.ResponseWriter, r *http.Request, owner core.Owner, recovery core.RecoveryHandle[core.CommentRecovery]) {
	var input core.CommentInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.ValidateAndWriteComment(w, r, owner, input, recovery)
}

func (s *Server) ValidateAndWriteComment(w http.ResponseWriter, r *http.Request, owner core.Owner, input core.CommentInput, recovery core.RecoveryHandle[core.CommentRecovery]) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.ValidateAndWriteComment(w, r, owner, input, recovery)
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
	s.WriteComment(w, r, owner, ValidatedComment{Input: input, Actor: actor, Visibility: visibility, Delivery: delivery, Parties: parties, Reader: reader}, recovery)
}

type ValidatedComment struct {
	Input      core.CommentInput `json:"-" dispatch:"private"`
	Actor      model.Actor       `json:"-" dispatch:"private"`
	Visibility string            `json:"-" dispatch:"private"`
	Delivery   string            `json:"-" dispatch:"private"`
	Parties    threads.Parties   `json:"-" dispatch:"private"`
	Reader     model.Actor       `json:"-" dispatch:"private"`
}

func (s *Server) WriteComment(w http.ResponseWriter, r *http.Request, owner core.Owner, validated ValidatedComment, recovery core.RecoveryHandle[core.CommentRecovery]) {
	input, delivery := validated.Input, validated.Delivery
	mentionTargets := validated.Parties.Targets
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
				place, err = s.commentPlaceOf(ctx, tx, validated.Actor, validated.Reader, owner, input)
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
	tx := start.tx
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.Deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	queued, err := s.queueComment(r.Context(), documentCtx, ledger, owner, validated, start, place)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	comment := queued.comment
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		return recovery.Queue(r.Context(), b, core.CommentRecovery{CommentID: comment.ID, JoinedThread: queued.joinedThread, Under: queued.under})
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var keep func(context.Context, pgx.Tx) error
	if mutation := core.GoingMutation(r.Context()); mutation != nil {
		if comment.Suggestion == nil || comment.Anchor == nil || comment.IssueKey == nil ||
			mutation.Document == nil || mutation.Item != comment.Anchor.ArtifactID || mutation.DocumentIssue != *comment.IssueKey {
			s.WriteHandlerError(w, r, core.ErrGoingMutation)
			return
		}
		keep = func(ctx context.Context, tx pgx.Tx) error {
			return mutation.Keep(ctx, tx, core.GoingKept{
				Effect: &goingplan.Effect{
					Kind: "suggestion", Item: *comment.IssueKey, Artifact: comment.Anchor.ArtifactID,
					Comment: comment.ID, Fields: []string{"suggestion"},
				},
				Status: http.StatusCreated,
				Body: core.GoingValue(struct {
					ID string `json:"id"`
				}{comment.ID}),
			})
		}
	}
	err = s.Hooks.RunBeforeCommentCommit(r.Context(), ledger, tx, comment.ID, &queued.intentIDs)
	if err == nil {
		err = ledger.CommitReading(r.Context(), keep)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.PublishAt(r.Context(), ledger.CommittedAt(), core.AppendedEvents(queued.events...)...)
	if queued.created.Payload.(model.CommentEventPayload).BodyTruncated {
		s.StoreBodyDisplayTrees(r.Context(), comment.ID, input.Body)
	}
	comment.Deliveries = queued.attempts
	core.WriteJSON(w, http.StatusCreated, displaymodel.WithAdvice(CommentWriteResponse{
		ShapedComment: texttrees.NewShapedComment(comment, texttrees.Wanted(r)), AskWaitingOn: queued.waitingOn, People: queued.people,
		JoinedThread: queued.joinedThread, Under: queued.under,
	}, queued.advice))
}

// QueueTreeComment writes a post at the top of an issue's conversation tree in its caller's
// transaction, under the issue's lock that lock holds, through the caller's ledger, which the
// caller sends or commits: the write of POST /api/v2/issues/{key}/comments for a body alone, by
// author, where an item of another kind gives the post its words. It tells nobody: it resolves no
// mention, and its comment.created wakes nobody. The caller places the post.
func (s *Server) QueueTreeComment(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, lock store.OwnerLock, issue string, author model.Actor, body string,
) (model.Comment, []*model.Event, error) {
	owner, input := core.IssueOwner(issue), core.CommentInput{Body: body}
	if err := CommentBodyRefusal(input); err != nil {
		return model.Comment{}, nil, err
	}
	if err := core.BlockBoundError(itemblocks.Check("body", body)); err != nil {
		return model.Comment{}, nil, err
	}
	place, err := s.commentPlaceOf(ctx, tx, author, author, owner, input)
	if err != nil {
		return model.Comment{}, nil, err
	}
	queued, err := s.queueComment(ctx, ledger.ReadContext(ctx), ledger, owner,
		ValidatedComment{Input: input, Actor: author, Visibility: graphstore.VisibilityProject},
		commentWrite{tx: tx, lock: lock, CommentResolution: CommentResolution{quiet: true}}, place)
	return queued.comment, queued.events, err
}

type queuedComment struct {
	comment      model.Comment
	created      *model.Event
	events       []*model.Event
	attempts     []model.CommentDelivery
	intentIDs    []string
	people       []string
	waitingOn    string
	joinedThread string
	under        string
	advice       *displaymodel.WriteAdvice
}

func (s *Server) queueComment(
	ctx, documentCtx context.Context, ledger *docs.Ledger, owner core.Owner, validated ValidatedComment, start commentWrite, place commentPlace,
) (queuedComment, error) {
	input, actor, visibility, parties := validated.Input, validated.Actor, validated.Visibility, validated.Parties
	tx, status, resolvedMentions := start.tx, start.status, start.Mentions
	mentions := append([]model.Mention{}, resolvedMentions...)
	if input.Suggestion == nil {
		documentCtx = docs.WithCommentMarks(documentCtx)
	}
	var queued queuedComment
	responds, threadTarget, repair := place.responds, place.thread, place.repair
	if repair.Owed() {
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			repair.Queue(b)
			return nil
		}); err != nil {
			return queuedComment{}, err
		}
	}
	if err := CommentTurnRefusal(input, threadTarget.AskID != nil); err != nil {
		return queuedComment{}, err
	}
	input.ReplyTo = threadTarget.ReplyTo
	input.AskID = threadTarget.AskID
	replyRoot := threadTarget.ReplyRoot
	turn := threadTarget.ReplyTurn(actor, input.Turn)
	rowID := CommentRowID()
	joinedThread, err := joinedThreadBy(ctx, tx, actor, threadTarget, rowID)
	if err != nil {
		return queuedComment{}, err
	}
	queued.joinedThread, queued.under = joinedThread, threadTarget.Under.address()
	markKind := core.CommentMarkKind(input)
	if owner.IssueKey != nil && status != nil {
		appending := "comment.created"
		record := documentkit.IsCadenceRecord(input.Body)
		if record {
			appending = ""
		}
		queued.advice = documentkit.Of(s.Server).WriteAdvice(
			ctx, tx, core.RouteName(ctx), *owner.IssueKey, actor, documentkit.AdviceAsks{}, *status, appending, false,
		)
		if record && queued.advice != nil {
			queued.advice.SessionWritesSinceHuman = nil
		}
	}
	anchor, artifactName, err := s.resolveAnchor(documentCtx, tx, owner, input.Anchor, markKind, rowID, actor)
	if err != nil {
		return queuedComment{}, err
	}
	snapshot, err := s.snapshotAnchor(documentCtx, anchor, actor)
	if err != nil {
		return queuedComment{}, err
	}

	projection := model.Comment{Anchor: anchor}
	if input.Suggestion != nil {
		projection.Suggestion = &model.Suggestion{ReplaceWith: input.Suggestion.ReplaceWith}
	}
	projectionKind, err := s.CommentProjectionKind(documentCtx, projection)
	if err != nil {
		return queuedComment{}, err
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
		issueKey, project, slug, err := s.OwnerAddress(ctx, tx, owner)
		if err != nil {
			return queuedComment{}, err
		}
		comment.ReplyBlock = threadTarget.ReplyBlock.ReplyBlock(issueKey, project, slug)
	}
	reads, err := ReadNewComment(ctx, tx, comment)
	if err != nil {
		return queuedComment{}, err
	}
	ranked, err := treeTuples(ctx, tx, actor, core.Deref(owner.IssueKey), core.Deref(input.Under), input.After, responds,
		graphstore.KindComment, rowID, reads.createdAt)
	if err != nil {
		return queuedComment{}, err
	}
	stored, err := QueueCommentRow(ctx, tx, ledger, &comment, visibility, projectionKind, reads,
		append(threadTarget.Under.tuples(graphstore.KindComment, rowID, actor, reads.createdAt), ranked...)...)
	if err != nil {
		return queuedComment{}, err
	}
	queued.waitingOn = threadTarget.WaitingOnAfter(turn)
	registered := comment
	if comment.Anchor != nil {
		ledger.RegisterPendingAnchor(docs.PendingAnchor{
			ID: comment.ID, Kind: markKind, Anchor: *comment.Anchor, Open: true, Writes: docs.RefreshWritesRow,
		})
		if err := s.Deps.Docs.ProjectMark(documentCtx, comment.Anchor.ArtifactID, comment.Anchor.MarkID, CommentMarkRecord(comment, nil, projectionKind), actor); err != nil {
			return queuedComment{}, err
		}
	}
	var reopenedRoot *model.Comment
	var reopenedArtifactName string
	kind := "comment"
	if comment.AskID != nil {
		kind = "ask"
	}
	if err := queuePersonMentions(ctx, tx, ledger, threads.Write{
		ThreadID: core.CommentThread(comment), Kind: kind, ItemKind: "comment", IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID,
		ID: comment.ID, At: comment.CreatedAt, Author: actor, BodyPeople: parties.BodyPeople,
	}, parties.People, parties.Explicit, &queued.people); err != nil {
		return queuedComment{}, err
	}
	if replyRoot != nil {
		root := *replyRoot
		if ReplyReopensRoot(root) {
			if err := QueueReopen(ledger, &root); err != nil {
				return queuedComment{}, err
			}
			reopenedRoot = &root
			s.RegisterCommentAnchor(ledger, root, actor)
			reopenedArtifactName, err = s.CommentArtifactName(ctx, tx, root)
			if err != nil {
				return queuedComment{}, err
			}
		}
		if root.Anchor != nil {
			replies, err := s.LoadReplyChain(ctx, tx, core.EveryReader, "reply_to", root.ID)
			if err != nil {
				return queuedComment{}, err
			}
			replies = withReply(replies, comment)
			rootProjectionKind := ""
			kind, kindErr := s.CommentProjectionKind(documentCtx, root)
			if kindErr != nil && !errors.Is(kindErr, docs.ErrAnchorMissing) {
				return queuedComment{}, kindErr
			}
			if kindErr == nil {
				rootProjectionKind = kind
			}
			if err := s.Deps.Docs.ProjectMark(documentCtx, root.Anchor.ArtifactID, root.Anchor.MarkID, CommentMarkRecord(root, replies, rootProjectionKind), actor); err != nil {
				return queuedComment{}, err
			}
		}
	}
	queued.attempts = make([]model.CommentDelivery, len(resolvedMentions))
	for index, mention := range resolvedMentions {
		if err := core.QueueExec(ledger, `
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
			values ($1, $2, $3, $4)
		`, comment.ID, mention.Target, mention.Delivery, mention.SessionID); err != nil {
			return queuedComment{}, err
		}
		if err := QueueMentionAttempt(ledger, comment.ID, mention, &queued.attempts[index]); err != nil {
			return queuedComment{}, err
		}
	}
	referenceChanges, err := s.QueueCommentReferences(ctx, tx, ledger, comment, reads)
	if err != nil {
		return queuedComment{}, err
	}
	if snapshot != nil {
		snapshotEvent, err := documentkit.Of(s.Server).CommitArtifactVersionEvent(ledger, owner, actor, anchor.ArtifactID, artifactName, *snapshot, nil)
		if err != nil {
			return queuedComment{}, err
		}
		queued.events = append(queued.events, snapshotEvent)
	}
	if reopenedRoot != nil {
		payload, err := s.CommentEventPayload(ctx, tx, ledger, reopenedRoot, reopenedArtifactName, CommentEventThread{}, model.ReferenceChanges{})
		if err != nil {
			return queuedComment{}, err
		}
		event, err := s.QueueEvent(ledger, model.CommentReopened.New(owner.Event(actor), actor, payload))
		if err != nil {
			return queuedComment{}, err
		}
		queued.events = append(queued.events, event)
	}
	if queued.created, err = s.QueueCommentCreated(
		ctx, tx, ledger, owner, &comment, artifactName, threadTarget, queued.waitingOn, referenceChanges, start.CommentResolution, stored, reads,
	); err != nil {
		return queuedComment{}, err
	}
	queued.events = append(queued.events, queued.created)
	comment.Anchor = AnchorTheWriteLeft(ledger, comment.ID, comment.Anchor)
	if comment.AskID != nil {
		following, err := asks.FollowAuthor(ctx, ledger.Asks, start.lock, *comment.AskID, actor, comment.CreatedAt)
		if err == nil {
			err = ledger.Queue(func(b *store.WriteBatch) error {
				following.QueueCaused(b, graphstore.LatestEvent)
				return nil
			})
		}
		if err != nil {
			return queuedComment{}, err
		}
	}
	if len(resolvedMentions) > 0 {
		if err := QueueMentionIntents(ledger, comment, resolvedMentions, &queued.intentIDs); err != nil {
			return queuedComment{}, err
		}
	}
	if registered.Anchor != nil {
		if refresh, refreshed := model.AnchorRefreshOf(*registered.Anchor, *comment.Anchor); refreshed {
			refreshEvent, err := s.queueCreatedCommentRefresh(ctx, tx, ledger, registered, refresh, actor)
			if err != nil {
				return queuedComment{}, err
			}
			queued.events = append(queued.events, refreshEvent)
		}
	}
	queued.comment = comment
	return queued, nil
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

//carry:part issue_comment.go

//carry:part comment_reopen.go

//carry:part comment_row.go
