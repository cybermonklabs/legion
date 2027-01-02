package conversations

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/listenerwire"
)

var undeliveredCommentQuery = `
	select c.issue_key, c.artifact_id::text, coalesce(ar.project_key, ''), coalesce(ar.slug, ''), now(), ` + access.AnyLimitedMemberSQL + `,
	       c.deleted_at is null
	       and exists (select 1 from comment_mentions m where m.comment_id = c.id and m.target = $2)
	       and not exists (
	           select 1 from comment_deliveries d
	           where d.comment_id = c.id and d.target = $2 and d.attempt <> all($3::int[]) and d.state <> 'failed'
	             and not (d.state = 'pending' and ` + model.MentionAbandonedSQL("d") + `)
	       ),
	       exists (
	           select 1 from comment_deliveries d
	           where d.comment_id = c.id and d.target = $2 and d.attempt <> all($3::int[]) and ` + mayHaveReachedSQL("d") + `
	       )
	from comments c left join artifacts ar on ar.id = c.artifact_id
	where c.id = $1`

var undeliveredMessageQuery = `
	select m.issue_key, null, '', '', now(), ` + access.AnyLimitedMemberSQL + `,
	       m.deleted_at is null
	       and not exists (
	           select 1 from message_deliveries d
	           where d.message_id = m.id and d.attempt <> all($3::int[]) and d.state <> 'failed'
	       ),
	       exists (
	           select 1 from message_deliveries d
	           where d.message_id = m.id and d.attempt <> all($3::int[]) and ` + mayHaveReachedSQL("d") + `
	       )
	from messages m
	where m.id = $1 and m.target = $2`

const undeliveredSendersQuery = `
	select distinct sender, coalesce(array_to_string(caused_by, ','), '') from (
		select actor, caused_by from events where id = $1
		union all
		select author, null from comments where id = case when $2 = 'comment' then nullif($3::text, '')::uuid end
		union all
		select requested_by, null from comment_deliveries
		where comment_id = case when $2 = 'comment' then nullif($3::text, '')::uuid end and target = $4 and attempt = any($5::int[])
		union all
		select author, null from messages where id = case when $2 = 'message' then nullif($3::text, '')::uuid end
		union all
		select requested_by, null from message_deliveries
		where message_id = case when $2 = 'message' then nullif($3::text, '')::uuid end and attempt = any($5::int[])
	) senders (sender, caused_by)
	where sender ->> 'kind' <> 'system' or caused_by is not null`

// undeliveredTriesQuery reads the first try of the post to its role, at whichever attempt, and whether the intent of
// an attempt that does not end now says, or leaves open (rolesend.EarlierCause), that a try of it may have arrived.
// An attempt that an older build tried has a count and no time, so the time of a later one is not the first.
var undeliveredTriesQuery = `
	select case when not bool_or(attempt_count > 0 and first_tried_at is null) then min(first_tried_at) end,
	       coalesce(bool_and(attempt_count = 0 and last_error is null), false),
	       coalesce(bool_or(` + saysPossiblyDeliveredSQL("last_error") + `
	           or state = 'pending' and first_tried_at is not null and last_error is null)
	           filter (where attempt <> all($4::int[])), false)
	from delivery_intents
	where post_kind = $1 and post_id = $2 and target = $3`

func saysPossiblyDeliveredSQL(text string) string {
	return `coalesce(` + text + ` like '%` + rolesend.PossiblyDeliveredWords + `%', false)`
}

func mayHaveReachedSQL(row string) string {
	return `(` + saysPossiblyDeliveredSQL(row+".error") + ` or coalesce(` + row + `.error_author ->> 'kind' = 'session', false))`
}

func readUndeliveredPost(ctx context.Context, tx pgx.Tx, end rolesend.End) (sent undeliveredSend, owed bool, err error) {
	query, target := undeliveredCommentQuery, "role:"+end.Role
	if end.Post.Kind == listenerwire.DispatchPostMessage {
		query = undeliveredMessageQuery
	}
	var slug string
	var saidInAttempt, leftByIntent bool
	if err := tx.QueryRow(ctx, query, end.Post.ID, target, end.Attempts).
		Scan(&sent.owner.IssueKey, &sent.owner.ArtifactID, &sent.project, &slug, &sent.stopped, &sent.limited, &owed, &saidInAttempt); err != nil || !owed {
		return sent, false, err
	}
	about := "dispatch://" + sent.project + "/artifact/" + slug
	if sent.owner.IssueKey != nil {
		sent.project, about = core.LegionProjectOf(*sent.owner.IssueKey), "dispatch://"+*sent.owner.IssueKey
	}
	sent.what = "the " + end.Post.Kind + " " + about + "/" + end.Post.Kind + "/" + end.Post.ID

	var firstTried *time.Time
	var neverTried bool
	if err := tx.QueryRow(ctx, undeliveredTriesQuery, end.Post.Kind, end.Post.ID, target, end.Attempts).
		Scan(&firstTried, &neverTried, &leftByIntent); err != nil {
		return sent, false, err
	}
	sent.otherMayHaveArrived = saidInAttempt || leftByIntent
	switch {
	case firstTried != nil:
		sent.began = rolesend.FirstTriedAt(*firstTried)
	case neverTried:
		sent.began = rolesend.NeverTried
	default:
		sent.began = rolesend.FirstTryUnknown
	}
	return sent, true, nil
}

// intentFailure is the failure text to keep with intent once a try had outcome: a role's post keeps the
// text of an earlier try that may have arrived.
func intentFailure(intent model.DeliveryIntent, outcome SendOutcome) string {
	if outcome.failure == "" || routeRole(intent.Target) == "" {
		return outcome.failure
	}
	return outcome.told(rolesend.EarlierCause(intent)).Failure
}

// undeliveredOnAnswer is what the comment about intent's end tells, or nil where there is none. A refusal
// of the listener has no comment and stands on the attempt's own line, except after a try whose post the
// role service may have taken, or that a stop cut off at either way of sending: then the refused session may
// have it, or another one.
func undeliveredOnAnswer(intent model.DeliveryIntent, outcome SendOutcome) *rolesend.Account {
	earlier := rolesend.EarlierCause(intent)
	if outcome.failure == "" || outcome.answer == nil && !waitsForItsLimit(outcome) && earlier != rolesend.UnconfirmedCause {
		return nil
	}
	return undeliveredToRole(intent, outcome.told(earlier))
}

func undeliveredToRole(intent model.DeliveryIntent, known rolesend.Account) *rolesend.Account {
	if routeRole(intent.Target) == "" {
		return nil
	}
	return &known
}
