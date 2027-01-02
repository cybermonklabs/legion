package conversationkit

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/access"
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
	s.WriteRefreshed(w, r, http.StatusCreated, stored, core.ReplayedComment{
		ShapedComment: texttrees.NewShapedComment(hydrated[0], texttrees.Wanted(r)), JoinedThread: point.JoinedThread, Under: point.Under,
	})
}

//carry:part comment_thread_target.go

//carry:part comment_delivery_route.go

type commentWrite struct {
	tx                pgx.Tx
	lock              store.OwnerLock
	status            *string
	place             commentPlace
	marksAgentRead    string
	CommentResolution `dispatch:"private"`
}

//carry:part comment_delivery_route.go

func (s *Server) beginCommentWrite(
	ctx context.Context, owner core.Owner, resolved CommentResolution, write core.ClosedWrite, validated ValidatedComment,
) (commentWrite, error) {
	begun := commentWrite{CommentResolution: resolved}
	placed := func(ctx context.Context, tx pgx.Tx) (err error) {
		begun.place, err = s.commentPlaceOf(ctx, tx, validated.Actor, validated.Reader, owner, validated.Input)
		return err
	}
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		if begun.lock, begun.status, err = s.lockCommentOwner(ctx, tx, owner, resolved.route, write); err != nil {
			return err
		}
		if owner.SessionID == nil {
			return placed(ctx, tx)
		}
		begun.marksAgentRead, err = lockOwnAgentReplyMarks(ctx, tx, validated.Actor, validated.Input.ReplyTo)
		return err
	})
	if err != nil {
		return commentWrite{}, err
	}
	if owner.SessionID != nil {
		if err := placed(ctx, tx); err != nil {
			_ = tx.Rollback(ctx)
			return commentWrite{}, err
		}
	}
	begun.tx = tx
	return begun, nil
}

type commentPlace struct {
	responds *respondsTo
	thread   CommentThreadTarget
	repair   refs.ItemRepair
}

func (s *Server) commentPlaceOf(ctx context.Context, tx pgx.Tx, actor, reader model.Actor, owner core.Owner, input core.CommentInput) (commentPlace, error) {
	under, responds, err := commentTreePlace(ctx, tx, reader, owner, input)
	if err != nil {
		return commentPlace{}, err
	}
	place := commentPlace{responds: responds}
	if place.thread, place.repair, err = s.normalizeCommentThreadTarget(ctx, core.LockedDirectPosts{Tx: tx}, actor, owner, input); err != nil {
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
	s.ValidateAndWriteComment(w, r, owner, input, nil, recovery)
}

func (s *Server) ValidateAndWriteComment(w http.ResponseWriter, r *http.Request, owner core.Owner, input core.CommentInput, direct *DirectPost, recovery core.RecoveryHandle[core.CommentRecovery]) {
	s.validateAndWrite(w, r, owner, input, direct, nil, recovery)
}

// CommentReport makes the comment that a write adds an agent session's report at a check-in. Mark
// runs in the write's transaction after the lock of the comment's owner, and answers the comment's
// mark or the write's refusal. Advice goes into the answer's advice as it is.
type CommentReport struct {
	Mark   func(context.Context, pgx.Tx) (*model.CheckInReportMark, error) `json:"-" dispatch:"private"`
	Advice []string                                                        `json:"-" dispatch:"private"`
}

// ValidateAndWriteReport is ValidateAndWriteComment for a comment that report makes a check-in
// report. A report is never a direct post.
func (s *Server) ValidateAndWriteReport(
	w http.ResponseWriter, r *http.Request, owner core.Owner, input core.CommentInput, report *CommentReport, recovery core.RecoveryHandle[core.CommentRecovery],
) {
	s.validateAndWrite(w, r, owner, input, nil, report, recovery)
}

func (s *Server) validateAndWrite(
	w http.ResponseWriter, r *http.Request, owner core.Owner, input core.CommentInput, direct *DirectPost, report *CommentReport,
	recovery core.RecoveryHandle[core.CommentRecovery],
) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.validateAndWrite(w, r, owner, input, direct, report, recovery)
	}) {
		return
	}
	actor := direct.author()
	if direct == nil {
		var ok bool
		if actor, ok = s.RequireActor(w, r, input.Actor); !ok {
			return
		}
	}
	input.Body = pmdoc.LineFeeds(input.Body)
	if input.Suggestion != nil {
		suggestion := *input.Suggestion
		suggestion.ReplaceWith = lineending.ToLF(suggestion.ReplaceWith)
		input.Suggestion = &suggestion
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
	if err := commentBodyRefusal(input); err != nil {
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
	if err := commentRespondsToInput(owner, input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	input, err := commentUnderInput(owner, input)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var reader model.Actor
	if input.Under != nil || input.RespondsTo != nil {
		var ok bool
		if reader, ok = s.underReader(w, r); !ok {
			return
		}
		pool, err := s.ReadyPool()
		if err == nil {
			input, err = commentRespondsTo(r.Context(), pool, reader, owner, input)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if direct == nil && actor.Kind == "user" && !OnMessageRoute(r.Context()) {
		if err := addressReply(r.Context(), s.Database(), owner, &input); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	bodyParties := MentionedInBody(r.Context(), pmdoc.ReadBodyPartyReferences(input.Body, s.Deps.Origins))
	delivery, parties, err := ValidateCommentMentions(input, bodyParties)
	if direct != nil {
		delivery, parties, err = direct.mentions(input)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteComment(w, r, owner, ValidatedComment{
		Input: input, Actor: actor, Visibility: visibility, Delivery: delivery, Parties: parties, Reader: reader, Report: report, direct: direct,
	}, recovery)
}

// addressReply gives a person's reply on an issue the recipient of its thread (Comment.AddressedTo of
// the first post) where the request has no mentions, in the request's delivery where it gives one. A
// page of the build before release 1 sends such a reply, since it knows no addressed_to. A request
// with an empty mentions list reaches nobody but whom its text names, and so does a reply in an ask's
// thread and one written under a post in the issue's tree, whose page sends a line while its writer
// can still be writing it. A hidden issue's thread is not read, since the answer would tell whether it holds the post.
// The trigger name_recipient_of_older_reply finds the same recipient for a reply that build stores.
func addressReply(ctx context.Context, q core.Queryer, owner core.Owner, input *core.CommentInput) error {
	if owner.IssueKey == nil || input.ReplyTo == nil || input.Under != nil || input.AskID != nil || input.Anchor != nil ||
		input.Mentions != nil || access.HidesIssue(ctx, *owner.IssueKey) {
		return nil
	}
	target, delivery, err := ThreadDelivery(ctx, q, *owner.IssueKey, *input.ReplyTo, func(post string) string {
		return `(select ` + core.AddressedToSQL("first.id") + ` from comments first where first.id = ` + post + ` and first.ask_id is null)`
	})
	if err != nil || target == nil {
		return err
	}
	input.Mentions = append(input.Mentions, struct {
		Target string `json:"target" required:"true"`
	}{*target})
	if input.Delivery == nil {
		input.Delivery = &delivery
	}
	return nil
}

type ValidatedComment struct {
	Input      core.CommentInput `json:"-" dispatch:"private"`
	Actor      model.Actor       `json:"-" dispatch:"private"`
	Visibility string            `json:"-" dispatch:"private"`
	Delivery   string            `json:"-" dispatch:"private"`
	Parties    threads.Parties   `json:"-" dispatch:"private"`
	direct     *DirectPost
	Reader     model.Actor    `json:"-" dispatch:"private"`
	Report     *CommentReport `json:"-" dispatch:"private"`
}

func (s *Server) WriteComment(w http.ResponseWriter, r *http.Request, owner core.Owner, validated ValidatedComment, recovery core.RecoveryHandle[core.CommentRecovery]) {
	input, actor, visibility, delivery, parties := validated.Input, validated.Actor, validated.Visibility, validated.Delivery, validated.Parties
	direct, mentionTargets := validated.direct, parties.Targets
	isSuggestion := input.Suggestion != nil
	write := commentClosedWrite(input)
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
	start, err := core.ResolveThenLock(r.Context(),
		func(ctx context.Context) (CommentResolution, error) {
			return s.resolveCommentDeliveries(ctx, owner, input, mentionTargets, delivery)
		},
		func(ctx context.Context, resolved CommentResolution) (commentWrite, error) {
			return s.beginCommentWrite(ctx, owner, resolved, write, validated)
		},
		core.Errorf(apicode.RouteChanged,
			"the issue's delivery route changed while this comment was being written; post it again"),
	)
	if errors.Is(err, core.ErrReplyOutsideOwner) {
		err = s.ReplyOutsideOwner(r, owner, actor, *input.ReplyTo)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	tx, status, resolvedMentions := start.tx, start.status, start.Mentions
	mentions := append([]model.Mention{}, resolvedMentions...)
	defer tx.Rollback(r.Context())
	var reported *model.CheckInReportMark
	if report := validated.Report; report != nil {
		if reported, err = report.Mark(r.Context(), tx); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	documentCtx, ledger := s.Deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	if !isSuggestion {
		documentCtx = docs.WithCommentMarks(documentCtx)
	}
	responds, threadTarget, repair := start.place.responds, start.place.thread, start.place.repair
	if repair.Owed() {
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			repair.Queue(b)
			return nil
		}); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if err := commentTurnRefusal(input, threadTarget.AskID != nil); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	input.ReplyTo = threadTarget.ReplyTo
	input.AskID = threadTarget.AskID
	replyRoot := threadTarget.ReplyRoot
	turn := threadTarget.ReplyTurn(actor, input.Turn)
	if start.marksAgentRead != "" {
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			queueOwnAgentReplyRootLock(b, replyRoot.ID)
			return nil
		}); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	rowID := CommentRowID()
	joinedThread := ""
	if _, message := core.MessageRouteOf(r); !message {
		if joinedThread, err = joinedThreadBy(r.Context(), tx, actor, threadTarget, rowID); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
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
		ID: rowID, IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID, DirectSessionID: owner.SessionID, Author: actor,
		Body: input.Body, Anchor: anchor, ReplyTo: input.ReplyTo, Answers: threadTarget.Answers, AskID: input.AskID, Turn: turn,
		Suggestion: suggestion, Mentions: mentions, Deliveries: []model.CommentDelivery{}, RepliesToBlock: threadTarget.ReplyBlock.NodeID(),
		CheckInReport: reported,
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
	if owner.SessionID != nil {
		head := actor
		if threadTarget.ReplyRoot != nil {
			head = threadTarget.ReplyRoot.Author
		}
		reads.Project, reads.Parties = graphstore.CommentScope("", "", *owner.SessionID, head)
	}
	_, onMessageRoute := core.MessageRouteOf(r)
	if onMessageRoute {
		reads.CreatedAt = reads.Started
	}
	keepsMessageMark := onMessageRoute && actor.Kind == "user" && owner.SessionID == nil
	var priorMark *time.Time
	if keepsMessageMark {
		if err := tx.QueryRow(r.Context(), core.OwnMessageMarkPrior, actor.ID, core.CommentThread(comment)).Scan(&priorMark); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	ranked, err := treeTuples(r.Context(), tx, actor, core.Deref(owner.IssueKey), core.Deref(input.Under), input.After, responds,
		graphstore.KindComment, rowID, reads.CreatedAt)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	comment.Note = onMessageRoute && actor.Kind == "session" && comment.ReplyTo == nil && len(comment.Mentions) == 0
	stored, err := QueueCommentRow(r.Context(), tx, ledger, &comment, visibility, projectionKind, reads,
		append(threadTarget.Under.tuples(graphstore.KindComment, rowID, actor, reads.CreatedAt), ranked...)...)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		if direct != nil && direct.SendRequestKey != nil {
			b.Queue("", `insert into comment_send_request_keys (comment_id, send_request_key) values ($1, $2)`, rowID, *direct.SendRequestKey)
		}
		var err error
		if onMessageRoute {
			point := core.MessageRecovery{CommentID: rowID, LiveView: direct != nil && direct.LiveView}
			if len(mentionTargets) > 0 {
				point.Delivery = delivery
			}
			err = core.RecoveryHandle[core.MessageRecovery]{}.Queue(r.Context(), b, point)
		} else {
			err = recovery.Queue(r.Context(), b, core.CommentRecovery{CommentID: rowID, LiveView: direct != nil && direct.LiveView, JoinedThread: joinedThread, Under: threadTarget.Under.address()})
		}
		if err != nil {
			return err
		}
		if start.marksAgentRead != "" {
			statement, args := core.HeldStatement(r.Context(), ownAgentReplyMarksRead, seenOwnAgentReplyMarksRead, start.marksAgentRead, actor.ID, nil, replyRoot.ID)
			b.Queue("mark the writer's Agent thread read", statement, args...)
		}
		if keepsMessageMark {
			b.Queue("keep the writer's read mark at the write's start", core.OwnMessageMarkAtStart, actor.ID, core.CommentThread(comment), priorMark)
		}
		return nil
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
		if replyReopensRoot(root) {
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
	attemptOf := direct.attempt()
	if direct == nil {
		attemptOf.Urgency = input.Urgency
	}
	asMessage := attemptOf
	asMessage.QueuesUnknownSession, asMessage.RequestedBy, asMessage.CreatedAt = true, &actor, &comment.CreatedAt
	sentTo := ""
	onIssueAlone := comment.IssueKey != nil && comment.AskID == nil && comment.Anchor == nil
	if direct == nil && actor.Kind == "user" && onIssueAlone && len(input.Mentions) == 1 && input.Delivery != nil {
		sentTo = input.Mentions[0].Target
	}
	for index, mention := range resolvedMentions {
		if err := core.QueueExec(ledger, `
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
			values ($1, $2, $3, $4)
		`, comment.ID, mention.Target, mention.Delivery, mention.SessionID); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		attempt := attemptOf
		if onMessageRoute || mention.Target == sentTo {
			attempt = asMessage
		}
		if err := QueueMentionAttempt(ledger, comment.ID, mention, attempt, &attempts[index]); err != nil {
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
		if err := QueueMentionIntents(ledger, comment, resolvedMentions, attemptOf, &intentIDs); err != nil {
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
	if report := validated.Report; report != nil && len(report.Advice) > 0 {
		if advice == nil {
			advice = &displaymodel.WriteAdvice{}
		}
		advice.CheckInReport = report.Advice
	}
	answer := func() any {
		shaped := texttrees.NewShapedComment(comment, texttrees.Wanted(r))
		if direct != nil {
			return PostAnswer(r, shaped)
		}
		return PostAnswer(r, displaymodel.WithAdvice(core.CommentWriteResponse{
			ShapedComment: shaped, AskWaitingOn: waitingOn, People: people, JoinedThread: joinedThread, Under: threadTarget.Under.address(),
		}, advice))
	}
	awaitsAttempt := len(attempts) == 1 && onMessageRoute
	if direct != nil {
		awaitsAttempt = !direct.ReturnPending
	}
	err = s.Hooks.RunBeforeCommentCommit(r.Context(), ledger, tx, comment.ID, &intentIDs)
	if err == nil {
		err = ledger.CommitReading(r.Context(), core.HandingOver(w, r, keep, func() core.WriteAnswer {
			comment.Deliveries = attempts
			handed := core.WriteAnswer{Status: http.StatusCreated, Body: answer(), Events: core.AppendedEvents(events...)}
			if awaitsAttempt {
				handed.Later = []string{core.LaterDeliveries}
			}
			return handed
		}))
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.PublishAt(r.Context(), ledger.CommittedAt(), core.AppendedEvents(events...)...)
	if event.Payload.(model.CommentEventPayload).BodyTruncated {
		s.StoreBodyDisplayTrees(r.Context(), comment.ID, input.Body)
	}
	comment.Deliveries = attempts
	if awaitsAttempt {
		s.awaitOneAttemptSettled(r.Context(), &comment, intentIDs)
	} else if direct != nil {
		s.Hooks.AfterDeliveryCommitForAPI(r.Context(), core.DeliveryWrite{PostKind: model.IntentPostComment, PostID: comment.ID, IntentIDs: intentIDs})
	}
	if direct != nil {
		direct.noted(r.Context(), comment)
	}
	core.WriteJSON(w, http.StatusCreated, answer())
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
