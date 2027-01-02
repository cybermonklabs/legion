package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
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
	send       ResolvedDelivery
	finding    string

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

	claimed, err := attempts.Claim(ctx, tx, attempts.KeyOf(intent))
	if err != nil {
		return relayAttemptState{}, err
	}
	if !claimed.Found {
		return relayAttemptState{missing: true}, nil
	}
	attempt := claimed.Attempt
	c.read = attempt
	if attempt.RequestedBy != nil {
		c.Actor = *attempt.RequestedBy
	}
	switch {
	case attempt.State != model.DeliveryStatePending:
		return relayAttemptState{
			done: true, doneState: attemptStateToIntentState(attempt.State), doneError: attempt.Error,
		}, nil
	case !claimed.Waits:
		return relayAttemptState{sendingEnded: true}, nil
	}

	var deliveredLater, untried, mentionGone, documentGone, commentDeleted, anyPrivate, byLimited bool
	var protected access.ProtectedProjects
	if err := tx.QueryRow(ctx, `
		with `+access.HiddenProjectsCTE+`, `+access.LimitedPeopleCTE+`
		select `+model.MentionAttemptDeliveredLaterSQL("d")+`,
		       `+attempts.UntriedSQL("d")+`,
		       `+commentAttemptMentionGone+`,
		       `+commentAttemptDocumentGone+`,
		       coalesce((select c.deleted_at is not null from comments c where c.id = d.comment_id), true),
		       `+access.AnyPrivateProjectSQL+`,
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
	`, intent.PostID, intent.Target, intent.Attempt).Scan(
		&deliveredLater, &untried, &mentionGone, &documentGone, &commentDeleted, &anyPrivate,
		&protected.Keys, &protected.Undecided, &protected.Login, &protected.Own, &byLimited,
	); err != nil {
		return relayAttemptState{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return relayAttemptState{}, err
	}
	c.Intent.FirstTriedAt, c.Intent.LastError = claimed.Tried.FirstTriedAt, claimed.Tried.LastError
	c.Intent.HolderAtSend, c.Intent.HolderEpochAtSend = claimed.Tried.Holder, claimed.Tried.HolderEpoch

	state := relayAttemptState{
		claimedAt: claimed.ClaimedAt, tried: claimed.Tried,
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
	case deliveredLater:
		state.refuseReason = mentionSupersededText(c.Comment, untried)
		c.superseded = true
	}
	return state, nil
}

func (c *CommentRelay) prepare(ctx context.Context, state relayAttemptState) (ResolvedDelivery, *RelaySettle, error) {
	comment, err := conversationkit.Of(c.S).LoadComment(ctx, c.S.Deps.Store.Pool, c.Intent.PostID)
	if err != nil {
		return ResolvedDelivery{}, nil, err
	}
	c.Comment = comment
	if unnamed, err := c.endUnnamed(ctx, state); err != nil || unnamed != nil {
		return ResolvedDelivery{}, unnamed, err
	}
	notice, _, err := loadFindingOrigin(ctx, c.S.Deps.Store.Pool, comment, c.Intent.Target)
	if err != nil {
		return ResolvedDelivery{}, nil, err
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
		return ResolvedDelivery{}, nil, err
	}
	resolveFrom := &c.read
	if c.Intent.AttemptCount > 0 && c.read.SessionID == nil {
		resolveFrom = nil
	}
	target, resolveError := (&Server{Server: c.S}).MentionResolutionFor(ctx, commentWriter(comment),
		ResolvedMention{Target: c.Intent.Target, Delivery: c.read.Delivery}, resolveFrom)
	if delivered, untried, err := c.deliveredLater(ctx); err != nil {
		return ResolvedDelivery{}, nil, err
	} else if delivered {
		c.superseded = true
		failure := mentionSupersededText(comment, untried)
		return ResolvedDelivery{}, &RelaySettle{
			intentState: model.IntentRefused, attemptState: model.DeliveryStateFailed, failure: &failure, updateAttempt: true,
		}, nil
	}
	if c.read.QueuesUnknownSession && target.SessionID == nil && target.attemptSessionID != "" &&
		strings.HasPrefix(target.Target, "session:") {
		pinned := target.attemptSessionID
		target.SessionID = &pinned
	}
	target, err = (&Server{Server: c.S}).judgedHolder(ctx, c.Intent.Target, target, state.protected)
	if err != nil {
		return ResolvedDelivery{}, nil, err
	}
	kept := target
	switch {
	case c.throughRoleService:
		kept = target.naming(core.Deref(c.read.SessionID))
		if !target.reachHeld {
			resolveError = nil
		}
	case target.namesNobody:
		kept, resolveError = target.naming(""), nil
		if target.ResolveError != "" {
			resolveError = &target.ResolveError
		}
	}
	recorded, held, err := (&Server{Server: c.S}).RecordCommentIntentResolution(ctx, c.Intent, kept, resolveError)
	if err != nil {
		return ResolvedDelivery{}, nil, err
	}
	if !held {
		instead := &RelaySettle{
			intentState: model.IntentFailed, attemptState: model.DeliveryStateFailed, updateAttempt: true,
		}
		var deleted bool
		if err := c.S.Deps.Store.Pool.QueryRow(ctx, `select `+commentDeletedSQL("$1"), c.Intent.PostID).Scan(&deleted); err != nil {
			return ResolvedDelivery{}, nil, err
		}
		if deleted {
			failure := deletedPostDeliveryError
			instead.intentState, instead.failure = model.IntentRefused, &failure
		}
		return ResolvedDelivery{}, instead, nil
	}
	c.target, c.recorded = target, recorded

	if err := conversationkit.HydrateCommentReplyBlocks(ctx, c.S.Deps.Store.Pool, core.EveryReader, &comment); err != nil {
		return ResolvedDelivery{}, nil, fmt.Errorf("read the block comment %s answers for its frame: %w", comment.ID, err)
	}
	if comment.EditedAt != nil && (comment.IssueKey != nil || comment.ArtifactID != nil) {
		if created.Actor, err = editor(ctx, c.S.Deps.Store.Pool, created.Actor, comment); err != nil {
			return ResolvedDelivery{}, nil, err
		}
	}
	event, err := mentionFrameEvent(created, comment)
	if err != nil {
		return ResolvedDelivery{}, nil, err
	}
	direct := comment.IssueKey == nil && comment.ArtifactID == nil
	if direct {
		sides := []model.Comment{comment}
		if _, err := conversationkit.HydrateCommentSides(ctx, c.S.Deps.Store.Pool, nil, sides); err != nil {
			return ResolvedDelivery{}, nil, fmt.Errorf("read the direct post's attempts for its frame: %w", err)
		}
		if event, err = directPostFrame(created, comment, sides[0].Deliveries); err != nil {
			return ResolvedDelivery{}, nil, err
		}
	}
	frame, err := json.Marshal(model.DeliveryFrame{
		Event:    event,
		Delivery: model.FrameDelivery{Attempt: c.Intent.Attempt, CommentID: comment.ID, Mode: target.Delivery, Target: target.Target},
	})
	if err != nil {
		return ResolvedDelivery{}, nil, fmt.Errorf("encode comment mention delivery frame: %w", err)
	}
	wanted := commentExpectsReply(comment)
	if direct || c.read.QueuesUnknownSession {
		wanted = contracts.ExpectsReplyOptional
	}
	connectedOnly := state.connectedOnly
	var directSend *listenerwire.DirectSend
	if !connectedOnly && direct && comment.BroadcastID == nil &&
		comment.Author.Kind == "user" && comment.Author.Act == nil &&
		strings.HasPrefix(c.Intent.Target, "session:") &&
		(target.Delivery == "steer" || target.Delivery == "aside") {
		directSend = &listenerwire.DirectSend{MessageID: comment.ID, Attempt: c.Intent.Attempt}
	}
	c.send = ResolvedDelivery{
		target: target, route: target.Target,
		post: postOf(c.Intent),
		body: comment.Body, idempotencyKey: c.Intent.DedupeID, urgency: c.read.Urgency,
		wanted: wanted, frame: frame, connectedOnly: connectedOnly, directSend: directSend,
		project: created.Project, throughRoleService: c.throughRoleService,
		anyPrivate: state.anyPrivate, protected: state.protected, byLimited: state.byLimited,
	}
	return c.send, nil, nil
}

func (c *CommentRelay) deliveredLater(ctx context.Context) (delivered, untried bool, err error) {
	if err := c.S.Deps.Store.Pool.QueryRow(ctx, `
		select `+model.MentionAttemptDeliveredLaterSQL("d")+`, `+attempts.UntriedSQL("d")+`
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
		intentState: model.IntentRefused, attemptState: model.DeliveryStateFailed, failure: new(err.Error()), updateAttempt: true,
	}, nil
}

func (c *CommentRelay) checkFixFinding(ctx context.Context, target ResolvedMention) error {
	if c.finding == "" {
		return nil
	}
	fields := strings.Split(strings.TrimPrefix(c.finding, legionkit.TaskFixFindingIntentPrefix), ":")
	session, direct := strings.CutPrefix(c.Intent.Target, "session:")
	if len(fields) != 4 || c.Comment.IssueKey == nil || !direct || target.redirect != nil ||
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
		intentState: model.IntentFailed, attemptState: model.DeliveryStateFailed,
		failure: new(listenerwire.NoLoginForPost), updateAttempt: true, answered: &attempts.OutcomeSession{},
	}, nil
}

// stampTry marks the intent right before a send (attempts.BeginTry), and answers nil where the try sends nothing.
//
// For a role's post the mark keeps the rule of rolesend.EarlierCause, by which a tried intent with no cause has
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
func (c *CommentRelay) stampTry(ctx context.Context, outcome SendOutcome, fence model.Fence) (*attempts.Try, error) {
	before := attempts.Tried{
		FirstTriedAt: c.Intent.FirstTriedAt, LastError: c.Intent.LastError,
		Holder: c.Intent.HolderAtSend, HolderEpoch: c.Intent.HolderEpochAtSend,
	}
	during := before
	if routeRole(c.Intent.Target) != "" {
		if rolesend.LastingCause(rolesend.EarlierCause(c.Intent)) == "" {
			during.Holder, during.HolderEpoch = c.target.holderRead()
		}
		switch {
		case outcome.failure != "":
			during.LastError = new(intentFailure(c.Intent, outcome))
		case rolesend.LastingCause(core.Deref(before.LastError)) == "":
			during.LastError = nil
		case c.throughRoleService:
			during.LastError = new(rolesend.UnconfirmedCause)
		}
	}
	tx, err := c.S.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	try, ok, err := attempts.BeginTry(ctx, tx, attempts.KeyOf(c.Intent), before, during)
	if err != nil || !ok {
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

func (c *CommentRelay) undoStamp(ctx context.Context, try attempts.Try, fence model.Fence) error {
	if !try.Changed {
		return nil
	}
	tx, err := c.S.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := attempts.SentNothing(ctx, tx, attempts.KeyOf(c.Intent), try); err != nil {
		return err
	}
	if err := fence.Lock(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (c *CommentRelay) answer(ctx context.Context, outcome SendOutcome, state relayAttemptState) (relayAnswer, error) {
	answered := attempts.OutcomeSession{SessionID: c.recorded.SessionID, ResolveError: c.recorded.ResolveError}
	if holder := c.target.holder(); c.throughRoleService && answered.SessionID == nil && holder != "" {
		answered.SessionID = &holder
	}
	if answer := refusedMentionAnswer(c.target, &c.read, outcome.refused); answer != nil {
		answered.SessionID, answered.ResolveError = answer.SessionID, &answer.ResolveError
		outcome.failure = answer.ResolveError
	}
	if outcome.takenByRoleService() {
		answered.ResolveError = nil
		if outcome.queued {
			answered.SessionID = nil
		}
	}
	if outcome.reached != "" {
		answered.SessionID = &outcome.reached
	}
	answer := relayAnswer{handOn: true}
	session := c.target.attemptSessionID
	direct := c.Comment.IssueKey == nil && c.Comment.ArtifactID == nil
	if (direct || c.read.QueuesUnknownSession) &&
		(&Server{Server: c.S}).mayQueueForUnknownSessionOf(c.Intent.Target, session, c.send.connectedOnly, outcome.failure) {
		waits, err := c.stillWaits(ctx)
		if err != nil {
			return relayAnswer{}, err
		}
		if waits {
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
				if now.Before(state.deadline(c.Intent, c.read.CreatedAt, now)) {
					outcome, answer.cutoff = (&Server{Server: c.S}).QueueForUnknownSession(ctx, QueuedSend{
						project: c.send.project, sessionID: session, delivery: c.target.Delivery, body: c.send.body, urgency: c.send.urgency, frame: c.send.frame,
						anyPrivate: c.send.anyPrivate, protected: c.send.protected,
					}, c.Intent.DedupeID, c.send.wanted, outcome.failure, state.deadline(c.Intent, c.read.CreatedAt, now))
					answered.SessionID, answered.ResolveError = &session, nil
					answer.secondarySend = true
				}
			}
		}
		answer.handOn = waits
	}
	answer.outcome, answer.answered = outcome, answered
	return answer, nil
}

func (c *CommentRelay) stillWaits(ctx context.Context) (bool, error) {
	tx, err := c.S.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	claimed, err := attempts.Claim(ctx, tx, attempts.KeyOf(c.Intent))
	if err != nil || !claimed.Waits {
		return false, err
	}
	return true, tx.Commit(ctx)
}

func (c *CommentRelay) settleRow(ctx context.Context, tx pgx.Tx, in RelaySettle) (settledAttempt, error) {
	if c.superseded {
		row, err := attempts.FailReplaced(ctx, tx, attempts.KeyOf(c.Intent), in.failure)
		return c.settled(row, false), err
	}
	row, err := attempts.Outcome{
		State: in.attemptState, Error: in.failure, EnvelopeID: in.envelopeID, Duplicate: in.duplicate, Session: in.answered,
		DeferredBy: in.deferredBy, ForwardedTo: in.keptSession, EndedEnvelopeID: in.keptExpiryEnvelopeID,
	}.Store(ctx, tx, attempts.KeyOf(c.Intent))
	return c.settled(row, true), err
}

func commentDeletedSQL(param string) string {
	return `coalesce((select deleted.deleted_at is not null from comments deleted where deleted.id = ` + param + `::uuid), true)`
}

func (c *CommentRelay) readRow(ctx context.Context, tx pgx.Tx) (settledAttempt, bool, error) {
	var mine bool
	row, err := conversationkit.ScanCommentDelivery(tx.QueryRow(ctx, `
		select `+inboxsql.CommentDeliveryColumns+`, `+attempts.OwesReceiptSQL("comment_deliveries")+`
		from comment_deliveries
		where comment_id = $1 and target = $2 and attempt = $3
	`, c.Intent.PostID, c.Intent.Target, c.Intent.Attempt), &mine)
	return c.settled(row, false), mine, err
}

func (c *CommentRelay) settled(row model.CommentDelivery, reached bool) settledAttempt {
	return settledAttempt{
		state: row.State, error: row.Error, replied: row.ReplyID != nil, sessionID: core.Deref(row.SessionID),
		createdAt: row.CreatedAt, receipt: commentDeliveryReceipt(c.Comment, c.Actor, row), reached: reached,
	}
}

func (s *Server) RecordCommentIntentResolution(
	ctx context.Context, intent model.DeliveryIntent, target ResolvedMention, resolveError *string,
) (recorded model.CommentDelivery, held bool, err error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return model.CommentDelivery{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	recorded, _, held, err = attempts.Resolve(ctx, tx, attempts.KeyOf(intent), attempts.Resolution{
		Delivery: target.Delivery, SessionID: target.SessionID, ResolveError: resolveError, NamesExactly: target.namesExactly,
	})
	if err != nil || !held {
		return model.CommentDelivery{}, false, err
	}
	return recorded, true, tx.Commit(ctx)
}

func (c *CommentRelay) undoStopped(ctx context.Context, fence model.Fence) error {
	read, recorded := c.read, c.recorded
	if read.Delivery == recorded.Delivery && core.EqualStringPointers(read.SessionID, recorded.SessionID) &&
		core.EqualStringPointers(read.ResolveError, recorded.ResolveError) {
		return nil
	}
	err := func() error {
		tx, err := c.S.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := attempts.UndoResolution(ctx, tx, attempts.KeyOf(c.Intent), recorded, read); err != nil {
			return err
		}
		if err := fence.Lock(ctx, tx); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}()
	if err != nil {
		slog.Error("dispatch: put back the resolution of a mention whose relay its turn stopped",
			"intent", c.Intent.ID, "comment", c.Intent.PostID, "target", c.Intent.Target, "attempt", c.Intent.Attempt, "error", err)
		return fmt.Errorf("put back the resolution of a mention whose relay its turn stopped: %w", err)
	}
	return nil
}
