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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/listenerwire"
)

type CommentRelay struct {
	S                             *core.Server         `json:"-" dispatch:"private"`
	Intent                        model.DeliveryIntent `json:"-" dispatch:"private"`
	Comment                       model.Comment        `json:"-" dispatch:"private"`
	read                          model.CommentDelivery
	Actor                         model.Actor `json:"-" dispatch:"private"`
	superseded                    bool
	queuesUnknownSession          bool
	target                        ResolvedMention
	recorded                      model.CommentDelivery
	renewed                       AttemptClaim
	send                          resolvedDelivery
	finding                       string
	firstTry, repeatsMessageFrame bool

	throughRoleService bool
}

const commentCreatedEventID = `(select created.id from events created
			where c.direct_session_id is null and created.type = 'comment.created' and created.payload->>'id' = c.id::text limit 1)`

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

func isSessionSwitchComment(comment model.Comment, delivery string) bool {
	return comment.IssueKey == nil && comment.ArtifactID == nil && comment.BroadcastID == nil &&
		comment.Author.Kind == "user" && comment.Author.Act == nil &&
		(delivery == "aside" || delivery == "steer") && isSessionSwitchCommand(comment.Body)
}

var directPostProjectsSQL = `array(
				with recursive posts (id) as (
					select c.id where c.direct_session_id is not null and exists (select from hidden_projects)
					union
					select substring(quoting.replies_to_block from '^comment/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})#')::uuid
					from posts
					join comments quoting on quoting.id = posts.id
				)
				select named.key
				from posts
				join comments said on said.id = posts.id
				cross join lateral (
					select held.project_key
					from agent_sessions held
					where held.placed_by_broker and held.id in (
						said.direct_session_id, substring(said.answer_target from '^session:(.+)$'), said.author -> 'act' ->> 'session',
						case when said.author ->> 'kind' = 'session' then said.author ->> 'id' end)
					union all
					select created.subject_project
					from events created
					where created.type in ('comment.created', 'comment.answered') and created.payload ->> 'id' = said.id::text
					union all
					select unnest(array_append(moved.target_project_keys || moved.copied_project_keys, moved.subject_project))
					from events moved
					where said.moved and moved.type in ('message.created', 'message.answered') and moved.payload ->> 'id' = said.id::text
					union all
					select asked.project_key
					from asks asked
					where said.author @> '{"kind": "system", "id": "dispatch-reviewer"}' and asked.id = ` + store.RewrittenAskSQL("said.body") + `
				) named (key)
				where named.key is not null
			)`

func (c *CommentRelay) inspectAndClaim(ctx context.Context) (relayAttemptState, error) {
	intent := c.Intent
	tx, err := c.S.Begin(ctx)
	if err != nil {
		return relayAttemptState{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var heldUntil *time.Time
	attempt, err := conversationkit.ScanCommentDelivery(tx.QueryRow(ctx, `
		select `+inboxsql.CommentDeliveryColumns+`, d.claimed_at + `+model.DeliveryClaimLapseInterval+`
		from comment_deliveries d
		where d.comment_id = $1 and d.target = $2 and d.attempt = $3
		for update
	`, intent.PostID, intent.Target, intent.Attempt), &heldUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return relayAttemptState{missing: true}, nil
	}
	if err != nil {
		return relayAttemptState{}, err
	}
	c.read = attempt
	if attempt.RequestedBy != nil {
		c.Actor = *attempt.RequestedBy
	}
	if attempt.State != model.DeliveryStatePending {
		return relayAttemptState{
			done: true, doneState: attemptStateToIntentState(attempt.State), doneError: attempt.Error,
		}, nil
	}

	var deliveredLater, untried, mentionGone, documentGone, commentDeleted, anyPrivate, byLimited bool
	var firstOfPair *string
	var protected access.ProtectedProjects
	if err := tx.QueryRow(ctx, `
		with `+access.HiddenProjectsCTE+`, `+access.LimitedPeopleCTE+`
		select `+model.MentionAttemptDeliveredLaterSQL("d")+`,
		       `+attemptUntriedSQL("d")+`,
		       `+commentAttemptMentionGone+`,
		       `+commentAttemptDocumentGone+`,
		       coalesce((select c.deleted_at is not null from comments c where c.id = d.comment_id), true),
		       d.queues_unknown_session,
		       `+access.AnyPrivateProjectSQL+`,
		       (select earliest.id::text from delivery_intents earliest
		        where `+attemptTwinOf("earliest")+`
		          and (earliest.created_at, earliest.id) < (select mine.created_at, mine.id from delivery_intents mine where mine.id = $4)
		        order by earliest.created_at, earliest.id limit 1),
		       `+access.ProtectedProjectsSQL("item.project", "item.owner", "item.targets", "item.copied")+`,
		       `+postLoginsSQL("c.author", "(case when c.issue_key is not null or c.artifact_id is not null then c.project_key end)")+`
		from comment_deliveries d
		join comments c on c.id = d.comment_id
		`+postWriterJoin("c.id")+`
		`+access.ShownJoin(askrows.AskersOfSQL("c.ask_id::text", commentCreatedEventID), "array[c.author]", askrows.QuotedSQL("c.replies_to_block", "null"))+`
		cross join lateral (
			select e.seq, e.subject_project, e.owner, e.target_project_keys, e.copied_project_keys
			from events e
			where exists (select from hidden_projects) and e.type = 'comment.created' and e.payload ->> 'id' = c.id::text
			  and (e.issue_key = c.issue_key or e.artifact_id = c.artifact_id)
			union all
			(select 0, e.subject_project, e.owner, e.target_project_keys, e.copied_project_keys
			from events e
			where c.moved and exists (select from hidden_projects)
			  and e.type in ('message.created', 'message.answered') and e.payload ->> 'id' = c.id::text
			order by e.id limit 1)
			union all
			select -1, c.project_key, 'session:' || c.direct_session_id, `+directPostProjectsSQL+`, '{}'
			order by seq desc limit 1
		) item (seq, project, owner, targets, copied)
		where d.comment_id = $1 and d.target = $2 and d.attempt = $3
	`, intent.PostID, intent.Target, intent.Attempt, intent.ID).Scan(
		&deliveredLater, &untried, &mentionGone, &documentGone, &commentDeleted, &c.queuesUnknownSession, &anyPrivate, &firstOfPair,
		&protected.Keys, &protected.Undecided, &protected.Login, &protected.Own, &byLimited,
	); err != nil {
		return relayAttemptState{}, err
	}
	if firstOfPair != nil {
		return relayAttemptState{firstOfPair: *firstOfPair}, nil
	}

	var renewed time.Time
	var firstTried *time.Time
	var lastError, holderAtSend *string
	var holderEpochAtSend *int64
	if err := tx.QueryRow(ctx, intentClaimMirrorSQL("comment_deliveries", "",
		`comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'
			  and (`+intentClaimHeldHere("$4")+` or `+attemptTwinClaimSQL+`)`, "claimed_at", "$4"),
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
	var approvalRetryBy time.Time
	var approvalTried bool
	var approvalRetired bool
	if legionkit.IsTaskLaunchNotice(c.Comment) {
		approvalRetryBy, approvalTried, err = legionkit.TaskLaunchNoticeRetryHistory(ctx, tx, intent.PostID, intent.Target, intent.DedupeID)
		if err != nil {
			return relayAttemptState{}, err
		}
		binding, valid := legionkit.DesignNoticeBinding(intent.DedupeID)
		if !approvalTried && valid && c.Comment.IssueKey != nil {
			if err := tx.QueryRow(ctx, `select exists (select from workflow_run_launches
				where issue_key = $1 and binding_id = $2::uuid and kind = 'task' and session = $3
				  and (retired or ended_at is not null or scope_end is not null))`,
				*c.Comment.IssueKey, binding, intent.Addressee).Scan(&approvalRetired); err != nil {
				return relayAttemptState{}, err
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return relayAttemptState{}, err
	}
	c.Intent.FirstTriedAt, c.Intent.LastError = firstTried, lastError
	c.Intent.HolderAtSend, c.Intent.HolderEpochAtSend = holderAtSend, holderEpochAtSend

	state := relayAttemptState{
		claim: AttemptClaim{attempt: attempt.Attempt, claimedAt: renewed}, firstTried: firstTried, lastError: lastError,
		holderAtSend: holderAtSend, holderEpochAtSend: holderEpochAtSend,
		approvalRetryBy: approvalRetryBy, approvalTried: approvalTried,
		connectedOnly: attempt.ConnectedOnly || isSessionSwitchComment(c.Comment, attempt.Delivery), anyPrivate: anyPrivate,
		protected: protected, byLimited: byLimited,
	}
	switch {
	case commentDeleted:
		state.refuseReason = deletedPostDeliveryError
	case mentionGone:
		state.refuseReason = undeliverableMentionGone
	case documentGone:
		state.refuseReason = undeliverableDocumentGone
	case approvalRetired:
		state.refuseReason = errStaleLaunchNotice.Error()
	case deliveredLater:
		state.refuseReason = mentionSupersededText(c.Comment, untried)
		c.superseded = true
	}
	return state, nil
}

func attemptTwinOf(row string) string {
	return row + `.post_kind in ('` + model.IntentPostComment + `', '` + model.IntentPostMessage + `', '` + model.IntentPostBroadcast + `')
		          and ` + row + `.post_id = $1 and ` + row + `.target = $2 and ` + row + `.attempt = $3
		          and ` + row + `.id <> $4 and ` + row + `.state = 'pending'`
}

var attemptTwinClaimSQL = `exists (
		      select 1 from delivery_intents twin
		      where ` + attemptTwinOf("twin") + `
		        and twin.claimed_at = comment_deliveries.claimed_at
		  )`

func (c *CommentRelay) prepare(ctx context.Context, state relayAttemptState) (resolvedDelivery, *RelaySettle, error) {
	claim := state.claim
	comment, err := conversationkit.Of(c.S).LoadComment(ctx, c.S.Deps.Store.Pool, c.Intent.PostID)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	c.Comment = comment
	approvalNotice := legionkit.IsTaskLaunchNotice(comment)
	if unnamed, err := c.endUnnamed(ctx, state); err != nil || unnamed != nil {
		return resolvedDelivery{}, unnamed, err
	}
	notice, _, err := loadFindingOrigin(ctx, c.S.Deps.Store.Pool, comment, c.Intent.Target)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	if strings.HasPrefix(notice, legionkit.TaskFixFindingIntentPrefix) {
		c.finding = notice
	}
	c.throughRoleService = (&Server{Server: c.S}).throughRoleService(c.Intent.Target, c.finding != "")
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
	if approvalNotice {
		resolveFrom = &model.CommentDelivery{SessionID: &c.Intent.Addressee, Delivery: c.Intent.Delivery}
	} else if c.Intent.AttemptCount > 0 && c.read.SessionID == nil {
		resolveFrom = nil
	}
	target, resolveError := (&Server{Server: c.S}).commentMentionResolution(ctx,
		ResolvedMention{Target: c.Intent.Target, Delivery: c.read.Delivery}, resolveFrom, comment.IssueKey)
	if delivered, untried, err := c.deliveredLater(ctx); err != nil {
		return resolvedDelivery{}, nil, err
	} else if delivered {
		c.superseded = true
		failure := mentionSupersededText(comment, untried)
		return resolvedDelivery{}, &RelaySettle{
			claim: claim, intentState: model.IntentRefused, attemptState: model.DeliveryStateFailed,
			failure: &failure, updateAttempt: true,
		}, nil
	}
	if !approvalNotice && c.queuesUnknownSession && target.SessionID == nil && target.attemptSessionID != "" &&
		strings.HasPrefix(target.Target, "session:") {
		pinned := target.attemptSessionID
		target.SessionID = &pinned
	}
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
	recorded, renewed, firstTry, held, err := (&Server{Server: c.S}).RecordCommentIntentResolution(ctx, c.Intent, comment, kept, claim, resolveError)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	if !held {
		instead := &RelaySettle{
			claim: claim, intentState: model.IntentFailed, attemptState: model.DeliveryStateFailed, updateAttempt: true,
		}
		var deleted bool
		if err := c.S.Deps.Store.Pool.QueryRow(ctx, `select `+commentDeletedSQL("$1"), c.Intent.PostID).Scan(&deleted); err != nil {
			return resolvedDelivery{}, nil, err
		}
		if deleted {
			failure := deletedPostDeliveryError
			instead.intentState, instead.failure = model.IntentRefused, &failure
		}
		return resolvedDelivery{}, instead, nil
	}
	c.target, c.recorded, c.renewed, c.firstTry = target, recorded, renewed, firstTry

	if err := conversationkit.HydrateCommentReplyBlocks(ctx, c.S.Deps.Store.Pool, core.EveryReader, &comment); err != nil {
		return resolvedDelivery{}, nil, fmt.Errorf("read the block comment %s answers for its frame: %w", comment.ID, err)
	}
	if comment.EditedAt != nil && (comment.IssueKey != nil || comment.ArtifactID != nil) {
		if created.Actor, err = editor(ctx, c.S.Deps.Store.Pool, created.Actor, comment); err != nil {
			return resolvedDelivery{}, nil, err
		}
	}
	event, err := mentionFrameEvent(created, comment)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	direct := comment.IssueKey == nil && comment.ArtifactID == nil
	if direct {
		sides := []model.Comment{comment}
		if _, err := conversationkit.HydrateCommentSides(ctx, c.S.Deps.Store.Pool, nil, sides); err != nil {
			return resolvedDelivery{}, nil, fmt.Errorf("read the direct post's attempts for its frame: %w", err)
		}
		if event, err = directPostFrame(created, comment, sides[0].Deliveries); err != nil {
			return resolvedDelivery{}, nil, err
		}
	}
	frame, err := json.Marshal(model.DeliveryFrame{
		Event:    event,
		Delivery: model.FrameDelivery{Attempt: renewed.attempt, CommentID: comment.ID, Mode: target.Delivery, Target: target.Target},
	})
	if err != nil {
		return resolvedDelivery{}, nil, fmt.Errorf("encode comment mention delivery frame: %w", err)
	}
	wanted := commentExpectsReply(comment)
	if direct || c.queuesUnknownSession {
		wanted = contracts.ExpectsReplyOptional
	}
	connectedOnly := state.connectedOnly
	var directSend *listenerwire.DirectSend
	if !connectedOnly && direct && comment.BroadcastID == nil &&
		comment.Author.Kind == "user" && comment.Author.Act == nil &&
		strings.HasPrefix(c.Intent.Target, "session:") &&
		(target.Delivery == "steer" || target.Delivery == "aside") {
		directSend = &listenerwire.DirectSend{MessageID: comment.ID, Attempt: renewed.attempt}
	}
	c.send = resolvedDelivery{
		target: target, route: target.Target,
		post: c.post(),
		body: comment.Body, idempotencyKey: c.Intent.DedupeID, urgency: c.read.Urgency,
		wanted: wanted, frame: frame, connectedOnly: connectedOnly, directSend: directSend,
		project: created.Project, throughRoleService: c.throughRoleService,
		approvalNotice: approvalNotice,
		anyPrivate:     state.anyPrivate, protected: state.protected, byLimited: state.byLimited,
	}
	return c.send, nil, nil
}

func (c *CommentRelay) deliveredLater(ctx context.Context) (delivered, untried bool, err error) {
	if err := c.S.Deps.Store.Pool.QueryRow(ctx, `
		select `+model.MentionAttemptDeliveredLaterSQL("d")+`, `+attemptUntriedSQL("d")+`
		from comment_deliveries d
		where d.comment_id = $1 and d.target = $2 and d.attempt = $3
	`, c.Intent.PostID, c.Intent.Target, c.Intent.Attempt).Scan(&delivered, &untried); err != nil {
		return false, false, fmt.Errorf("read whether a later attempt delivered comment %s: %w", c.Intent.PostID, err)
	}
	return delivered, untried, nil
}

var errStaleFixFinding = errors.New("the recorded session no longer holds the active CI fix for this finding")

func (c *CommentRelay) refuseStale(ctx context.Context, target ResolvedMention) (*RelaySettle, error) {
	err := c.checkFixFinding(ctx, target)
	if !errors.Is(err, errStaleFixFinding) {
		return nil, err
	}
	return &RelaySettle{
		claim: c.renewed, intentState: model.IntentRefused, attemptState: model.DeliveryStateFailed,
		failure: new(err.Error()), updateAttempt: true,
	}, nil
}

func (c *CommentRelay) checkFixFinding(ctx context.Context, target ResolvedMention) error {
	if c.finding == "" {
		return nil
	}
	fields := strings.Split(strings.TrimPrefix(c.finding, legionkit.TaskFixFindingIntentPrefix), ":")
	session := c.Intent.Addressee
	if len(fields) != 4 || c.Comment.IssueKey == nil || session == "" || target.redirect != nil ||
		(target.SessionID != nil && *target.SessionID != session) {
		return errStaleFixFinding
	}
	var assigned bool
	err := c.S.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		workflow, err := workflowstore.ReadTaskWorkflow(c.S.Deps.WorkflowContext(ctx), tx, *c.Comment.IssueKey)
		if err != nil || !workflow.Open {
			return err
		}
		for _, fix := range workflow.ActiveCIFixTargets(fields[0], fields[1]) {
			if fix.LatestLaunch().Session == session && legionkit.TaskFixFindingIntentKey(fields[0], fields[1], fix) == c.finding {
				assigned = true
				break
			}
		}
		return nil
	})
	if err == nil && !assigned {
		return errStaleFixFinding
	}
	return err
}

var errStaleLaunchNotice = errors.New("the recorded approval notice launch no longer holds the task")

const approvalNoticeSendWindow = 2 * dispatchenvoy.CallWindow

var approvalNoticeSendSlot = make(chan struct{}, 1)

func (c *CommentRelay) lockLaunchNotice(ctx context.Context, target ResolvedMention) (func(), error) {
	session := c.Intent.Addressee
	if c.Comment.IssueKey == nil || session == "" || c.Intent.Target != "session:"+session ||
		target.redirect != nil || (target.SessionID != nil && *target.SessionID != session) {
		return nil, errStaleLaunchNotice
	}
	select {
	case approvalNoticeSendSlot <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	tx, err := c.S.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return legionkit.RequireCurrentDesignNoticeBinding(c.S.Deps.WorkflowContext(ctx), tx, c.S.Deps.Envoy, *c.Comment.IssueKey, c.Intent.DedupeID, session)
	})
	if err != nil {
		<-approvalNoticeSendSlot
		if errors.Is(err, core.ErrReportStale) || errors.Is(err, legionkit.ErrReportMissing) || errors.Is(err, pgx.ErrNoRows) {
			return nil, errStaleLaunchNotice
		}
		return nil, err
	}
	release := func() {
		defer func() { <-approvalNoticeSendSlot }()
		clear, cancel := context.WithTimeout(context.WithoutCancel(ctx), unsentTryCleanup)
		defer cancel()
		_ = tx.Rollback(clear)
	}
	if err := store.AllowIdle(ctx, tx, approvalNoticeSendWindow); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

func (c *CommentRelay) retiredApprovalNotice(ctx context.Context, tried bool, sendBy time.Time) (RelaySettle, error) {
	refused := RelaySettle{
		claim: c.renewed, intentState: model.IntentRefused, attemptState: model.DeliveryStateFailed,
		failure: new(errStaleLaunchNotice.Error()), updateAttempt: true,
		answered: &listenerAnswered{sessionID: &c.Intent.Addressee},
	}
	if !tried || c.Comment.IssueKey == nil {
		return refused, nil
	}
	envelopeID, err := legionkit.ReadTaskLaunchNoticeReceipt(ctx, c.S.Deps.Store.Pool, c.S.Deps.Envoy, c.Intent.EventID,
		*c.Comment.IssueKey, c.Intent.Addressee, c.Intent.DedupeID, c.Comment.Body, func() bool { return !time.Now().Before(sendBy) })
	if errors.Is(err, dispatchenvoy.ErrNotFound) {
		return refused, nil
	}
	if err != nil {
		return RelaySettle{}, err
	}
	return RelaySettle{
		claim: c.renewed, intentState: model.IntentSent, attemptState: model.DeliveryStateSent,
		envelopeID: &envelopeID, duplicate: true, updateAttempt: true,
		answered: &listenerAnswered{sessionID: &c.Intent.Addressee},
	}, nil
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
		failure: new(listenerwire.NoLoginForPost), updateAttempt: true, answered: &listenerAnswered{},
	}, nil
}

func (c *CommentRelay) undoStopped(ctx context.Context, fence model.Fence) error {
	return (&Server{Server: c.S}).undoStoppedMentionResolution(ctx, c.Intent, c.read, c.recorded, fence)
}

// stampTry is the last write before a send, and asks for each try whether it is still this relay's to
// make: the attempt is pending, its first try is the one this relay read, and the publisher's hold
// stands. The claim's time says nothing here, since the publisher renews it while a try waits (outbox
// renewPendingIntentClaims).
//
// For a role's post it keeps the rule of rolesend.EarlierCause, by which a tried intent with no cause has
// a send that may have arrived. Where the try sends nothing, since outcome is a failure already, its cause
// goes in with its time, as the record of the try would write it.
//
// Where the try sends, it takes away the cause of an earlier try that did not arrive: if Dispatch stops
// before it records this try, that cause would speak for a post that the role's holder may have. A cause
// that says that an earlier try may have arrived stays, since another copy of the comment can read it
// meanwhile. A try of the role service puts its own in the place of one of the listener, which a stop then
// leaves (rolesend.UnconfirmedCause).
//
// With the time goes who held the role at the try, and under which epoch, unless an earlier try may have
// arrived: the session that may have the post is the one that held the role then
// (model.DeliveryIntent.HolderAtSend).
//
// An attempt that ended while the try waited for its turn, by the delete of its post among others, gets no
// stamp, and the try sends nothing.
func (c *CommentRelay) stampTry(ctx context.Context, outcome SendOutcome, fence model.Fence) (*stampedTry, error) {
	cause, holder, epoch := c.Intent.LastError, c.Intent.HolderAtSend, c.Intent.HolderEpochAtSend
	if routeRole(c.Intent.Target) != "" {
		if rolesend.LastingCause(rolesend.EarlierCause(c.Intent)) == "" {
			holder, epoch = c.target.holderRead()
		}
		switch {
		case outcome.failure != "":
			cause = new(intentFailure(c.Intent, outcome))
		case rolesend.LastingCause(core.Deref(cause)) == "":
			cause = nil
		case c.throughRoleService:
			cause = new(rolesend.UnconfirmedCause)
		}
	}
	try := stampedTry{changed: c.Intent.FirstTriedAt == nil || !same(cause, c.Intent.LastError) ||
		!same(holder, c.Intent.HolderAtSend) || !same(epoch, c.Intent.HolderEpochAtSend)}
	tx, err := c.S.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockIntentAttemptTx(ctx, tx, c.Intent); err != nil {
		return nil, err
	}
	err = tx.QueryRow(ctx, stampTrySQL, c.Intent.ID, c.Intent.FirstTriedAt, cause, holder, epoch).Scan(&try.firstTried)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := fence.Lock(ctx, tx); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &try, nil
}

// undoStamp makes the intent's row, which c.Intent holds as it was before try, that again.
func (c *CommentRelay) undoStamp(ctx context.Context, try stampedTry, fence model.Fence) error {
	if !c.firstTry && !try.changed {
		return nil
	}
	tx, err := c.S.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockIntentAttemptTx(ctx, tx, c.Intent); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		update delivery_intents
		set first_tried_at = $3, last_error = $4, holder_at_send = $5, holder_epoch_at_send = $6,
		    comment_relay_first_tried_at = case when $7 then null else comment_relay_first_tried_at end
		where id = $1 and state = 'pending' and first_tried_at = $2
	`, c.Intent.ID, try.firstTried, c.Intent.FirstTriedAt, c.Intent.LastError, c.Intent.HolderAtSend, c.Intent.HolderEpochAtSend, c.firstTry); err != nil {
		return err
	}
	if err := fence.Lock(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (c *CommentRelay) nameHolder(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `
		update comment_deliveries set session_id = nullif($4, '')
		where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending' and session_id is null
		  and `+intentClaimHeldHere("$5"),
		c.Intent.PostID, c.Intent.Target, c.Intent.Attempt, c.target.holder(), c.Intent.ID)
	return err
}

func (c *CommentRelay) createdAt() time.Time { return c.read.CreatedAt }

func (c *CommentRelay) answer(ctx context.Context, outcome SendOutcome, state relayAttemptState) (relayAnswer, error) {
	c.repeatsMessageFrame = outcome.duplicate && c.firstTry && c.Intent.PostKind != model.IntentPostComment
	answered := listenerAnswered{sessionID: c.recorded.SessionID, resolveError: c.recorded.ResolveError}
	if holder := c.target.holder(); c.throughRoleService && answered.sessionID == nil && holder != "" {
		answered.sessionID = &holder
	}
	if answer := refusedMentionAnswer(c.target, &c.read, outcome.refused); answer != nil {
		answered.sessionID, answered.resolveError = answer.SessionID, &answer.ResolveError
		outcome.failure = answer.ResolveError
	}
	if outcome.takenByRoleService() {
		answered.resolveError = nil
		if outcome.queued {
			answered.sessionID = nil
		}
	}
	if outcome.reached != "" {
		answered.sessionID = &outcome.reached
	}
	answer := relayAnswer{handOn: true}
	session := c.target.attemptSessionID
	direct := c.Comment.IssueKey == nil && c.Comment.ArtifactID == nil
	if !c.send.approvalNotice && (direct || c.queuesUnknownSession) &&
		(&Server{Server: c.S}).mayQueueForUnknownSessionOf(c.Intent.Target, session, c.send.connectedOnly, outcome.failure) {
		renewed, held, err := (&Server{Server: c.S}).renewCommentIntentClaim(ctx, c.Intent, c.renewed)
		if err != nil {
			return relayAnswer{}, err
		}
		if held {
			c.renewed = renewed
			switch err := c.checkFixFinding(ctx, ResolvedMention{SessionID: &session}); {
			case errors.Is(err, errStaleFixFinding):
				outcome = SendOutcome{failure: err.Error()}
			case err != nil:
				return relayAnswer{}, err
			default:
				now, err := (&Server{Server: c.S}).relayNow(ctx)
				if err != nil {
					return relayAnswer{}, err
				}
				if now.Before(state.deadline(c.Intent, c.createdAt(), now)) {
					outcome, answer.cutoff = (&Server{Server: c.S}).QueueForUnknownSession(ctx, QueuedSend{
						project: c.send.project, sessionID: session, delivery: c.target.Delivery, body: c.send.body, urgency: c.send.urgency, frame: c.send.frame,
						anyPrivate: c.send.anyPrivate, protected: c.send.protected,
					}, c.Intent.DedupeID, c.send.wanted, outcome.failure, state.deadline(c.Intent, c.createdAt(), now))
					answered.sessionID, answered.resolveError = &session, nil
					answer.secondarySend = true
				}
			}
		}
		answer.handOn = held
	}
	answer.outcome, answer.claim, answer.answered = outcome, c.renewed, answered
	return answer, nil
}

func (c *CommentRelay) post() listenerwire.DispatchPost {
	if c.Intent.PostKind == model.IntentPostComment {
		return listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: c.Intent.PostID}
	}
	return listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: c.Intent.PostID}
}

func (c *CommentRelay) ownerEvents() []model.Event {
	return []model.Event{commentDeliveryReceipt(c.Comment, c.Actor, model.CommentDelivery{})}
}

func (c *CommentRelay) settleRow(ctx context.Context, tx pgx.Tx, in RelaySettle) (settledAttempt, error) {
	settled, err := c.settleAttemptRow(ctx, tx, in)
	if err != nil {
		return settledAttempt{}, err
	}
	return c.settled(settled, !c.superseded), nil
}

func commentDeletedSQL(param string) string {
	return `coalesce((select deleted.deleted_at is not null from comments deleted where deleted.id = ` + param + `::uuid), true)`
}

func failedSessionSQL(row, recorded string) string {
	return `(case when exists (
			select from comments direct where direct.id = ` + row + `.comment_id and direct.direct_session_id is not null)
		then coalesce(` + recorded + `, ` + model.MentionSessionSQL(row) + `) else ` + recorded + ` end)`
}

func (c *CommentRelay) settleAttemptRow(ctx context.Context, tx pgx.Tx, in RelaySettle) (model.CommentDelivery, error) {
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
			returning `+inboxsql.CommentDeliveryColumnsOf("d"),
			intent.PostID, intent.Target, in.claim.attempt, in.claim.claimedAt,
			in.attemptState, in.failure, intent.ID,
		))
		return row, err
	}
	answered := in.answered != nil
	var sessionID, resolveError *string
	if answered {
		sessionID, resolveError = in.answered.sessionID, in.answered.resolveError
	}
	const recordedSession = `(case when $10::boolean then $11::text else d.session_id end)`
	row, err := conversationkit.ScanCommentDelivery(tx.QueryRow(ctx, `
		update comment_deliveries d
		set envelope_id = $5, state = $6, error = $7, duplicate = $8,
		    session_id = case when $6 = 'failed' then `+failedSessionSQL("d", recordedSession)+` else `+recordedSession+` end,
		    resolve_error = case when $10::boolean then $12::text else d.resolve_error end
		from delivery_intents i
		where i.id = $9 and i.state = 'pending'
		  and d.comment_id = $1 and d.target = $2 and d.attempt = $3
		  and d.state = 'pending'
		  and (d.claimed_at = $4 or d.claimed_at = i.claimed_at)
		returning `+inboxsql.CommentDeliveryColumnsOf("d"),
		intent.PostID, intent.Target, in.claim.attempt, in.claim.claimedAt,
		in.envelopeID, in.attemptState, in.failure, in.duplicate, intent.ID,
		answered, sessionID, resolveError,
	))
	return row, err
}

func (c *CommentRelay) readRow(ctx context.Context, tx pgx.Tx) (settledAttempt, bool, error) {
	if err := lockCommentAttemptTx(ctx, tx, c.Intent.PostID, c.Intent.Target, c.Intent.Attempt); err != nil {
		return settledAttempt{}, false, err
	}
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
	receipt := commentDeliveryReceipt(c.Comment, c.Actor, row)
	if c.repeatsMessageFrame {
		payload := receipt.Payload.(model.CommentDeliveryEventPayload)
		payload.DeliveredAsMessage = true
		receipt.Payload = payload
	}
	return settledAttempt{
		state: row.State, error: row.Error, replied: row.ReplyID != nil, sessionID: session,
		createdAt: row.CreatedAt, receipt: receipt, reached: reached,
	}
}

func (c *CommentRelay) endUnreadable(ctx context.Context, tx pgx.Tx, failure string) (state string, lastError *string, err error) {
	err = tx.QueryRow(ctx, `
		with ended as (
			update comment_deliveries
			set state = 'failed', error = $2, claimed_at = null,
			    session_id = `+failedSessionSQL("comment_deliveries", "comment_deliveries.session_id")+`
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
) (recorded model.CommentDelivery, renewed AttemptClaim, firstTry, held bool, err error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return model.CommentDelivery{}, claim, false, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockCommentAttemptTx(ctx, tx, comment.ID, target.Target, claim.attempt); err != nil {
		return model.CommentDelivery{}, claim, false, false, err
	}
	renewed = claim
	recorded, err = conversationkit.ScanCommentDelivery(tx.QueryRow(ctx, intentSendClaimSQL("comment_deliveries",
		`,
			    delivery = $4,
			    session_id = case when $8 then $5 else coalesce(session_id, $5) end,
			    resolve_error = $6`,
		`comment_id = $1 and target = $2 and attempt = $3 and state = 'pending' and `+intentClaimHeldHere("$7")+`
			  and not `+commentDeletedSQL("$1"),
		inboxsql.CommentDeliveryColumns+", claimed_at", "$7"),
		comment.ID, target.Target, claim.attempt, target.Delivery, target.SessionID, resolveError, intent.ID, target.namesExactly),
		&renewed.claimedAt, &firstTry)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.CommentDelivery{
			CommentID: comment.ID, Target: target.Target, Attempt: claim.attempt,
			Delivery: target.Delivery, SessionID: target.SessionID,
		}, claim, false, false, nil
	}
	if err != nil {
		return model.CommentDelivery{}, claim, false, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.CommentDelivery{}, claim, false, false, err
	}
	return recorded, renewed, firstTry, true, nil
}

func (s *Server) renewCommentIntentClaim(
	ctx context.Context, intent model.DeliveryIntent, claim AttemptClaim,
) (AttemptClaim, bool, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return claim, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockCommentAttemptTx(ctx, tx, intent.PostID, intent.Target, claim.attempt); err != nil {
		return claim, false, err
	}
	renewed := claim
	err = tx.QueryRow(ctx, intentClaimMirrorSQL("comment_deliveries", "",
		`comment_id = $1 and target = $2 and attempt = $3 and state = 'pending' and `+intentClaimHeldHere("$4"),
		"claimed_at", "$4"),
		intent.PostID, intent.Target, claim.attempt, intent.ID).Scan(&renewed.claimedAt, nil, nil, nil, nil)
	if errors.Is(err, pgx.ErrNoRows) {
		return claim, false, nil
	}
	if err != nil {
		return claim, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return claim, false, err
	}
	return renewed, true, nil
}

func lockCommentAttemptTx(ctx context.Context, tx pgx.Tx, commentID, target string, attempt int) error {
	return store.ExecLockWait(ctx, tx, `select 1 from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3 for update`, commentID, target, attempt)
}

func lockIntentAttemptTx(ctx context.Context, tx pgx.Tx, intent model.DeliveryIntent) error {
	return lockCommentAttemptTx(ctx, tx, intent.PostID, intent.Target, intent.Attempt)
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
			set delivery = $4, session_id = $5, resolve_error = $6
			where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending' and accepted_at is null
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
