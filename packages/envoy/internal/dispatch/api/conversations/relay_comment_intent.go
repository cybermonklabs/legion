package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

type CommentRelay struct {
	S          *core.Server         `json:"-" dispatch:"private"`
	Intent     model.DeliveryIntent `json:"-" dispatch:"private"`
	Comment    model.Comment        `json:"-" dispatch:"private"`
	read       model.CommentDelivery
	Actor      model.Actor `json:"-" dispatch:"private"`
	superseded bool
	target     ResolvedMention
	recorded   model.CommentDelivery
	renewed    AttemptClaim

	throughRoleService bool
}

var commentAttemptLeftToLaterRelease = `
	select ` + model.LaterReleaseCommentAttemptSQL("d") + `
	from comment_deliveries d
	where d.comment_id = $1 and d.target = $2 and d.attempt = $3`

const commentCreatedEventID = `(select created.id from events created where created.type = 'comment.created' and created.payload->>'id' = c.id::text limit 1)`

func (c *CommentRelay) load(ctx context.Context) (bool, error) {
	comment, err := conversationkit.Of(c.S).LoadComment(ctx, c.S.Deps.Store.Pool, c.Intent.PostID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	c.Comment, c.Actor = comment, comment.Author
	return true, nil
}

func (c *CommentRelay) inspectAndClaim(ctx context.Context) (relayAttemptState, error) {
	intent := c.Intent
	tx, err := c.S.Begin(ctx)
	if err != nil {
		return relayAttemptState{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var requestedBy *model.Actor
	var heldUntil *time.Time
	attempt, err := conversationkit.ScanCommentDelivery(tx.QueryRow(ctx, `
		select `+inboxsql.CommentDeliveryColumns+`, d.requested_by, d.claimed_at + `+model.DeliveryClaimLapseInterval+`
		from comment_deliveries d
		where d.comment_id = $1 and d.target = $2 and d.attempt = $3
		for update
	`, intent.PostID, intent.Target, intent.Attempt), &requestedBy, &heldUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return relayAttemptState{missing: true}, nil
	}
	if err != nil {
		return relayAttemptState{}, err
	}
	c.read = attempt
	if requestedBy != nil {
		c.Actor = *requestedBy
	}
	if state, decided, err := laterReleaseThenDone(ctx, tx, commentAttemptLeftToLaterRelease,
		[]any{intent.PostID, intent.Target, intent.Attempt}, attempt.State, attempt.Error); err != nil || decided {
		return state, err
	}

	var deliveredLater, mentionGone, documentGone, commentDeleted, anyPrivate, byLimited bool
	var protected access.ProtectedProjects
	if err := tx.QueryRow(ctx, `
		with `+access.HiddenProjectsCTE+`, `+access.LimitedPeopleCTE+`
		select `+model.MentionAttemptDeliveredLaterSQL("d")+`,
		       `+commentAttemptMentionGone+`,
		       `+commentAttemptDocumentGone+`,
		       coalesce((select c.deleted_at is not null from comments c where c.id = d.comment_id), true),
		       `+access.AnyPrivateProjectSQL+`,
		       `+access.ProtectedProjectsSQL("item.project", "item.owner", "item.targets", "item.copied")+`,
		       `+postLoginsSQL("c.author", "c.project_key")+`
		from comment_deliveries d
		join comments c on c.id = d.comment_id
		`+postWriterJoin("c.id", "('comment.created', 'comment.answered', 'comment.edited')")+`
		`+access.ShownJoin(askrows.AskersOfSQL("c.ask_id::text", commentCreatedEventID), "array[c.author]", askrows.QuotedSQL("c.replies_to_block", commentCreatedEventID))+`
		cross join lateral (
			select e.seq, e.subject_project, e.owner, e.target_project_keys, e.copied_project_keys
			from events e
			where exists (select from hidden_projects) and e.type = 'comment.created' and e.payload ->> 'id' = c.id::text
			  and (e.issue_key = c.issue_key or e.artifact_id = c.artifact_id)
			union all
			select 0, c.project_key, null, '{}', '{}'
			order by seq desc limit 1
		) item (seq, project, owner, targets, copied)
		where d.comment_id = $1 and d.target = $2 and d.attempt = $3
	`, intent.PostID, intent.Target, intent.Attempt).Scan(
		&deliveredLater, &mentionGone, &documentGone, &commentDeleted, &anyPrivate,
		&protected.Keys, &protected.Undecided, &protected.Login, &protected.Own, &byLimited,
	); err != nil {
		return relayAttemptState{}, err
	}

	var renewed time.Time
	var firstTried *time.Time
	var lastError, holderAtSend *string
	var holderEpochAtSend *int64
	if err := tx.QueryRow(ctx, intentClaimMirrorSQL("comment_deliveries", "",
		`comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'
			  and `+intentClaimHeldHere("$4"), "claimed_at", "$4"),
		intent.PostID, intent.Target, intent.Attempt, intent.ID,
	).Scan(&renewed, &firstTried, &lastError, &holderAtSend, &holderEpochAtSend); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			if heldUntil == nil {
				return relayAttemptState{}, errors.New("held comment attempt has no claim time")
			}
			return relayAttemptState{heldByOther: true, heldUntil: *heldUntil}, nil
		}
		return relayAttemptState{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return relayAttemptState{}, err
	}

	state := relayAttemptState{
		claim: AttemptClaim{attempt: attempt.Attempt, claimedAt: renewed}, firstTried: firstTried, lastError: lastError,
		holderAtSend: holderAtSend, holderEpochAtSend: holderEpochAtSend, anyPrivate: anyPrivate,
		protected: protected, byLimited: byLimited,
	}
	switch {
	case commentDeleted:
		state.refuseReason = deletedPostDeliveryError
	case mentionGone:
		state.refuseReason = undeliverableMentionGone
	case documentGone:
		state.refuseReason = undeliverableDocumentGone
	case deliveredLater:
		state.refuseReason = mentionSupersededText(state.firstTried == nil)
		c.superseded = true
	}
	return state, nil
}

func (c *CommentRelay) prepare(ctx context.Context, state relayAttemptState) (resolvedDelivery, *RelaySettle, error) {
	comment, err := conversationkit.Of(c.S).LoadComment(ctx, c.S.Deps.Store.Pool, c.Intent.PostID)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	c.Comment = comment
	if unnamed, err := c.endUnnamed(ctx, state); err != nil || unnamed != nil {
		return resolvedDelivery{}, unnamed, err
	}
	c.throughRoleService = (&Server{Server: c.S}).throughRoleService(c.Intent.Target, false)
	if c.throughRoleService {
		c.read.ResolveError = nil
		if !state.mayHaveArrived(c.Intent) {
			c.read.SessionID = nil
		}
	}
	created, err := (&Server{Server: c.S}).commentFrameEvent(ctx, c.S.Deps.Store.Pool, comment)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	resolveFrom := &c.read
	if c.Intent.AttemptCount > 0 && c.read.SessionID == nil {
		resolveFrom = nil
	}
	target, resolveError := (&Server{Server: c.S}).commentMentionResolution(ctx,
		ResolvedMention{Target: c.Intent.Target, Delivery: c.read.Delivery}, resolveFrom, comment.IssueKey)
	target, err = (&Server{Server: c.S}).judgedHolder(ctx, c.Intent.Target, target, state.protected)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	kept := target
	switch {
	case c.throughRoleService:
		kept, resolveError = target.naming(core.Deref(c.read.SessionID)), nil
	case target.namesNobody:
		kept, resolveError = target.naming(""), nil
		if target.ResolveError != "" {
			resolveError = &target.ResolveError
		}
	}
	recorded, renewed, held, err := (&Server{Server: c.S}).RecordCommentIntentResolution(ctx, c.Intent, comment, kept, state.claim, resolveError)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	if !held {
		return resolvedDelivery{}, &RelaySettle{
			claim: state.claim, intentState: model.IntentFailed, attemptState: model.DeliveryStateFailed, updateAttempt: true,
		}, nil
	}
	c.target, c.recorded, c.renewed = target, recorded, renewed

	if comment.EditedAt != nil {
		column, owner := commentEventOwner(comment)
		created.Actor, err = editor(ctx, c.S.Deps.Store.Pool, created.Actor, model.CommentEdited.Type(), column, owner, comment.ID, *comment.EditedAt)
		if err != nil {
			return resolvedDelivery{}, nil, err
		}
	}
	event, err := mentionFrameEvent(created, comment)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	frame, err := json.Marshal(model.DeliveryFrame{
		Event: event,
		Delivery: model.FrameDelivery{
			Attempt: renewed.attempt, CommentID: comment.ID, Mode: target.Delivery, Target: target.Target,
		},
	})
	if err != nil {
		return resolvedDelivery{}, nil, fmt.Errorf("encode comment mention delivery frame: %w", err)
	}
	return resolvedDelivery{
		project: created.Project, target: target, route: target.Target,
		post: listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: comment.ID},
		body: comment.Body, idempotencyKey: c.Intent.DedupeID, wanted: commentExpectsReply(comment), frame: frame,
		anyPrivate: state.anyPrivate, protected: state.protected, byLimited: state.byLimited, throughRoleService: c.throughRoleService,
	}, nil, nil
}

func (c *CommentRelay) endUnnamed(ctx context.Context, state relayAttemptState) (*RelaySettle, error) {
	session, direct := strings.CutPrefix(c.Intent.Target, "session:")
	if !direct || !state.byLimited || state.mayHaveArrived(c.Intent) {
		return nil, nil
	}
	lacks, err := (&Server{Server: c.S}).lacksLogin(ctx, session, state.protected.For(session))
	if err != nil {
		return nil, fmt.Errorf("read whether a login of a session that a limited member named gets the post: %w", err)
	}
	if !lacks {
		return nil, nil
	}
	return &RelaySettle{
		claim: state.claim, intentState: model.IntentFailed, attemptState: model.DeliveryStateFailed,
		failure: new(noLoginForPostText), updateAttempt: true, answered: &listenerAnswered{},
	}, nil
}

func (c *CommentRelay) undoStopped(ctx context.Context, fence model.Fence) error {
	return (&Server{Server: c.S}).undoStoppedMentionResolution(ctx, c.Intent, c.read, c.recorded, fence)
}

func (c *CommentRelay) nameHolder(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `
		update comment_deliveries set session_id = nullif($4, ''), holder_epoch = case when $4 <> '' then nullif($6::bigint, 0) end
		where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending' and session_id is null
		  and `+intentClaimHeldHere("$5"),
		c.Intent.PostID, c.Intent.Target, c.Intent.Attempt, c.target.holder(), c.Intent.ID,
		(&Server{Server: c.S}).heldEpoch(c.Intent.Target, c.target.holderEpoch))
	return err
}

func (c *CommentRelay) createdAt() time.Time { return c.read.CreatedAt }

func (c *CommentRelay) answer(_ context.Context, outcome SendOutcome, _ relayAttemptState) (relayAnswer, error) {
	answered := listenerAnswered{sessionID: c.recorded.SessionID, resolveError: c.recorded.ResolveError}
	if holder := c.target.holder(); c.throughRoleService && answered.sessionID == nil && holder != "" {
		answered.sessionID, answered.epoch = &holder, c.target.holderEpoch
	}
	if answer := refusedMentionAnswer(c.target, &c.read, outcome.refused); answer != nil {
		answered.sessionID, answered.epoch, answered.resolveError = answer.SessionID, answer.holderEpoch, &answer.ResolveError
		outcome.failure = answer.ResolveError
	}
	if outcome.takenByRoleService() {
		answered.resolveError = nil
		if outcome.queued {
			answered.sessionID, answered.epoch = nil, 0
		}
	}
	if outcome.reached != "" {
		answered.sessionID, answered.epoch, answered.raises = &outcome.reached, outcome.reachedEpoch(), true
	}
	return relayAnswer{outcome: outcome, claim: c.renewed, answered: answered, handOn: true}, nil
}

func (c *CommentRelay) post() listenerwire.DispatchPost {
	return listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: c.Intent.PostID}
}

func (c *CommentRelay) ownerEvent() model.Event {
	return commentDeliveryReceipt(c.Comment, c.Actor, model.CommentDelivery{})
}

func (c *CommentRelay) settleRow(ctx context.Context, tx pgx.Tx, in RelaySettle) (settledAttempt, error) {
	intent := c.Intent
	if c.superseded {
		row, err := conversationkit.ScanCommentDelivery(tx.QueryRow(ctx, `
			update comment_deliveries d
			set state = $5, error = $6, claimed_at = null,
			    session_id = `+model.MentionSessionSQL("d")+`
			from delivery_intents i
			where i.id = $7 and i.state = 'pending'
			  and d.comment_id = $1 and d.target = $2 and d.attempt = $3
			  and d.state = 'pending'
			  and (d.claimed_at = $4 or d.claimed_at = i.claimed_at)
			returning d.comment_id::text, d.target, d.attempt, d.delivery, d.session_id, d.envelope_id, d.duplicate, d.state, d.error, d.resolve_error, d.reply_id::text, d.created_at`,
			intent.PostID, intent.Target, in.claim.attempt, in.claim.claimedAt,
			in.attemptState, in.failure, intent.ID,
		))
		return c.settled(row, false), err
	}
	answered := in.answered != nil
	var sessionID, resolveError *string
	var epoch uint64
	if answered {
		var superseded bool
		var err error
		if epoch, superseded, err = (&Server{Server: c.S}).fenceAnswered(ctx, tx, intent.Target, *in.answered, func() error {
			return lockCommentAttemptTx(ctx, tx, intent.PostID, intent.Target, in.claim.attempt)
		}); err != nil {
			return settledAttempt{}, err
		}
		resolveError = in.answered.resolveError
		if !superseded || sessionID == nil {
			sessionID = in.answered.sessionID
		}
	}
	row, err := conversationkit.ScanCommentDelivery(tx.QueryRow(ctx, `
		update comment_deliveries d
		set envelope_id = $5, state = $6, error = $7, duplicate = $8,
		    session_id = case when $10::boolean then $11::text else d.session_id end,
		    holder_epoch = case when not $10::boolean then d.holder_epoch when $13::bigint > 0 then $13::bigint
		                        when d.session_id = $11::text then d.holder_epoch end,
		    resolve_error = case when $10::boolean then $12::text else d.resolve_error end
		from delivery_intents i
		where i.id = $9 and i.state = 'pending'
		  and d.comment_id = $1 and d.target = $2 and d.attempt = $3
		  and d.state = 'pending'
		  and (d.claimed_at = $4 or d.claimed_at = i.claimed_at)
		returning d.comment_id::text, d.target, d.attempt, d.delivery, d.session_id, d.envelope_id, d.duplicate, d.state, d.error, d.resolve_error, d.reply_id::text, d.created_at`,
		intent.PostID, intent.Target, in.claim.attempt, in.claim.claimedAt,
		in.envelopeID, in.attemptState, in.failure, in.duplicate, intent.ID,
		answered, sessionID, resolveError, epoch,
	))
	return c.settled(row, true), err
}

func (c *CommentRelay) readRow(ctx context.Context, tx pgx.Tx) (settledAttempt, bool, error) {
	var mine bool
	row, err := conversationkit.ScanCommentDelivery(tx.QueryRow(ctx, `
		select `+inboxsql.CommentDeliveryColumns+`, `+pendingIntentHoldsClaim("comment_deliveries", "$4")+`
		from comment_deliveries
		where comment_id = $1 and target = $2 and attempt = $3
	`, c.Intent.PostID, c.Intent.Target, c.Intent.Attempt, c.Intent.ID), &mine)
	return c.settled(row, false), mine, err
}

func (c *CommentRelay) settled(row model.CommentDelivery, reached bool) settledAttempt {
	session := ""
	if row.SessionID != nil {
		session = *row.SessionID
	}
	return settledAttempt{
		state: row.State, error: row.Error, replied: row.ReplyID != nil, sessionID: session,
		createdAt: row.CreatedAt, receipt: commentDeliveryReceipt(c.Comment, c.Actor, row), reached: reached,
	}
}

func (c *CommentRelay) endUnreadable(ctx context.Context, tx pgx.Tx, failure string) (state string, lastError *string, err error) {
	if err := lockCommentAttemptTx(ctx, tx, c.Intent.PostID, c.Intent.Target, c.Intent.Attempt); err != nil {
		return "", nil, err
	}
	var laterRelease bool
	if err := tx.QueryRow(ctx, commentAttemptLeftToLaterRelease, c.Intent.PostID, c.Intent.Target, c.Intent.Attempt).Scan(&laterRelease); err != nil {
		return "", nil, err
	}
	if laterRelease {
		return "", nil, errLeftToLaterRelease
	}
	err = tx.QueryRow(ctx, `
		with ended as (
			update comment_deliveries
			set state = 'failed', error = $2, claimed_at = null
			where comment_id = $3 and target = $4 and attempt = $5 and state = 'pending' and `+intentClaimHeldHere("$1")+`
			returning state, error
		)
		select state, error from ended
		union all
		select state, error from comment_deliveries
		where comment_id = $3 and target = $4 and attempt = $5 and not exists (select 1 from ended)
	`,
		c.Intent.ID, failure, c.Intent.PostID, c.Intent.Target, c.Intent.Attempt).Scan(&state, &lastError)
	return state, lastError, err
}

func (s *Server) RecordCommentIntentResolution(
	ctx context.Context,
	intent model.DeliveryIntent,
	comment model.Comment,
	target ResolvedMention,
	claim AttemptClaim,
	resolveError *string,
) (model.CommentDelivery, AttemptClaim, bool, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return model.CommentDelivery{}, claim, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockCommentAttemptTx(ctx, tx, comment.ID, target.Target, claim.attempt); err != nil {
		return model.CommentDelivery{}, claim, false, err
	}
	renewed := claim
	recorded, err := conversationkit.ScanCommentDelivery(tx.QueryRow(ctx, intentClaimMirrorSQL("comment_deliveries",
		`,
			    delivery = $4,
			    session_id = case when $8 then $5 else coalesce(session_id, $5) end,
			    holder_epoch = case
			        when session_id = $5 or session_id is not null and not $8 then holder_epoch
			        when $5 is not null then nullif($9::bigint, 0) end,
			    resolve_error = $6`,
		`comment_id = $1 and target = $2 and attempt = $3 and state = 'pending' and `+intentClaimHeldHere("$7"),
		inboxsql.CommentDeliveryColumns+", claimed_at", "$7"),
		comment.ID, target.Target, claim.attempt, target.Delivery, target.SessionID, resolveError, intent.ID, target.namesExactly,
		s.heldEpoch(target.Target, target.holderEpoch)),
		&renewed.claimedAt, nil, nil, nil, nil)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.CommentDelivery{
			CommentID: comment.ID, Target: target.Target, Attempt: claim.attempt,
			Delivery: target.Delivery, SessionID: target.SessionID,
		}, claim, false, nil
	}
	if err != nil {
		return model.CommentDelivery{}, claim, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.CommentDelivery{}, claim, false, err
	}
	return recorded, renewed, true, nil
}

func lockCommentAttemptTx(ctx context.Context, tx pgx.Tx, commentID, target string, attempt int) error {
	return store.ExecLockWait(ctx, tx, `select 1 from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3 for update`, commentID, target, attempt)
}

func (s *Server) undoStoppedMentionResolution(
	ctx context.Context, intent model.DeliveryIntent, read, recorded model.CommentDelivery, fence model.Fence,
) error {
	if read.Delivery == recorded.Delivery && core.EqualStringPointers(read.SessionID, recorded.SessionID) &&
		core.EqualStringPointers(read.ResolveError, recorded.ResolveError) {
		return nil
	}
	err := func() error {
		tx, err := s.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := lockCommentAttemptTx(ctx, tx, intent.PostID, intent.Target, intent.Attempt); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			update comment_deliveries
			set delivery = $4, session_id = $5, resolve_error = $6,
			    holder_epoch = case when $5::text is not null then holder_epoch end
			where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'
			  and delivery = $7 and session_id is not distinct from $8 and resolve_error is not distinct from $9
			  and `+intentClaimHeldHere("$10"),
			intent.PostID, intent.Target, intent.Attempt, read.Delivery, read.SessionID, read.ResolveError,
			recorded.Delivery, recorded.SessionID, recorded.ResolveError, intent.ID,
		); err != nil {
			return err
		}
		if err := fence.Lock(ctx, tx); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}()
	if err != nil {
		slog.Error("dispatch: put back the resolution of a mention whose relay its turn stopped",
			"intent", intent.ID, "comment", intent.PostID, "target", intent.Target, "attempt", intent.Attempt, "error", err)
		return fmt.Errorf("put back the resolution of a mention whose relay its turn stopped: %w", err)
	}
	return nil
}
