package activitytimeline

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// Record reads what Dispatch's own PostgreSQL holds of issues and sessions. Issues answers the key
// and title of each of keys. Ties answers each session that the record ties to one of issues as it
// stood at the cut: one that wrote an event on it before the window's end, held its claim, or held
// one of its roles; sessions, when not nil, keeps only those. Titles answers the stored title of each of sessions that
// the scope's viewer may know by name, and which of sessions the viewer may not know by name. Events answers the events of issues inside the window, and
// not after cut, that session wrote, newest first.
type Record interface {
	Issues(ctx context.Context, keys []string) ([]IssueRef, error)
	Ties(ctx context.Context, issues, sessions []string, window activity.Window, cut time.Time) ([]RecordTie, error)
	Titles(ctx context.Context, scope activity.Scope, sessions []string) (titles map[string]string, withheld map[string]bool, err error)
	Events(ctx context.Context, scope activity.Scope, session string, issues []string, window activity.Window, cut time.Time) ([]activity.TimelineMark, error)
}

// RecordTie is one session that Dispatch's record ties to one issue at the cut: the role it held
// there, empty when it held none; whether it held the issue's claim or a role of it; whether and
// when it last claimed the issue at or before the cut; and, for a claim it no longer held, how and
// when the claim ended.
type RecordTie struct {
	Issue     string
	SessionID string
	Role      string
	Holds     bool
	Claimed   bool
	ClaimedAt *time.Time
	Ended     *SessionEnd
}

// EventsShown is the most events a session's detail answers.
const EventsShown = 500

// PGRecord is the Record over Dispatch's PostgreSQL. DB reads as the tables' owner, so every
// statement that reads a row the caller's keys do not name binds the viewer for the rules of access.
// Origins are the server's web origins, which the words of an event are cut against.
type PGRecord struct {
	DB      store.Queryer
	Origins text.Origins
}

// Issues reads the title of each issue of keys.
func (r PGRecord) Issues(ctx context.Context, keys []string) ([]IssueRef, error) {
	if len(keys) == 0 {
		return []IssueRef{}, nil
	}
	rows, err := r.DB.Query(ctx, `select key, title from issues where key = any($1::text[]) order by key`, keys)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (IssueRef, error) {
		var out IssueRef
		return out, row.Scan(&out.Key, &out.Title)
	})
}

const tiesQuery = `
	with tied as (
		select s.issue_key, s.session_id from issue_sessions s
		where s.issue_key = any($1::text[]) and s.first_at < least($3::timestamptz, $4::timestamptz)
			and ($2::text[] is null or s.session_id = any($2::text[]))
		union
		select i.key, i.claimed_by ->> 'id' from issues i
		where i.key = any($1::text[]) and i.claimed_by ->> 'kind' = 'session' and coalesce(i.claimed_by ->> 'id', '') <> ''
			and ($2::text[] is null or i.claimed_by ->> 'id' = any($2::text[]))
		union
		select h.issue_key, h.session from issue_role_session_holders h
		where h.issue_key = any($1::text[]) and h.recorded_at <= $4 and ($2::text[] is null or h.session = any($2::text[]))
		union
		select h.issue_key, h.session from issue_role_holders h
		where h.issue_key = any($1::text[]) and h.recorded_at <= $4 and ($2::text[] is null or h.session = any($2::text[]))
	)
	select t.issue_key, t.session_id,
		coalesce(
			(select h.role from issue_role_session_holders h where h.issue_key = t.issue_key and h.session = t.session_id
				and h.recorded_at <= $4 order by h.recorded_at desc, h.role limit 1),
			(select h.role from issue_role_holders h where h.issue_key = t.issue_key and h.session = t.session_id
				and h.recorded_at <= $4 order by h.recorded_at desc, h.role limit 1),
			''),
		exists (select 1 from issues i where i.key = t.issue_key and i.claimed_by ->> 'kind' = 'session'
				and i.claimed_by ->> 'id' = t.session_id)
			or exists (select 1 from issue_role_session_holders h where h.issue_key = t.issue_key and h.session = t.session_id
				and h.recorded_at <= $4)
			or exists (select 1 from issue_role_holders h where h.issue_key = t.issue_key and h.session = t.session_id
				and h.recorded_at <= $4),
		c.claimed_at, n.type, n.created_at
	from tied t
	left join lateral (
		select max(e.created_at) as claimed_at from events e
		where e.issue_key = t.issue_key and e.type = 'issue.claimed' and e.created_at <= $4
			and e.actor ->> 'kind' = 'session' and e.actor ->> 'id' = t.session_id
	) c on true
	left join lateral (
		select e.type, e.created_at from events e
		where c.claimed_at is not null and e.issue_key = t.issue_key and e.created_at > c.claimed_at and e.created_at <= $4
			and (e.type in ('issue.claimed', 'issue.released') or e.type = 'issue.closed')
		order by e.created_at, e.id limit 1
	) n on true
	order by t.issue_key, t.session_id`

// Ties reads the sessions the record ties to issues.
func (r PGRecord) Ties(ctx context.Context, issues, sessions []string, window activity.Window, cut time.Time) ([]RecordTie, error) {
	if len(issues) == 0 || (sessions != nil && len(sessions) == 0) {
		return []RecordTie{}, nil
	}
	statement, err := asof.Bind(tiesQuery, asof.CutAt(cut))
	if err != nil {
		return nil, fmt.Errorf("bind the read of the sessions of %d issues to %s: %w", len(issues), cut.UTC(), err)
	}
	rows, err := r.DB.Query(ctx, statement, issues, sessions, window.To, cut)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (RecordTie, error) {
		var out RecordTie
		var claimedAt, endedAt *time.Time
		var ending *string
		if err := row.Scan(&out.Issue, &out.SessionID, &out.Role, &out.Holds, &claimedAt, &ending, &endedAt); err != nil {
			return out, err
		}
		out.Claimed = claimedAt != nil
		if claimedAt != nil {
			out.ClaimedAt = new(claimedAt.UTC())
		}
		if !out.Holds && ending != nil && endedAt != nil {
			how := "released"
			if *ending == "issue.closed" {
				how = "closed"
			}
			out.Ended = &SessionEnd{How: how, At: endedAt.UTC()}
		}
		return out, nil
	})
}

// Titles reads which of sessions the viewer may not know by name (activity.WithheldSessions) and the
// stored titles of the others.
func (r PGRecord) Titles(ctx context.Context, scope activity.Scope, sessions []string) (map[string]string, map[string]bool, error) {
	withheld, err := activity.WithheldSessions(ctx, r.DB, scope, sessions)
	if err != nil {
		return nil, nil, err
	}
	named := make([]string, 0, len(sessions))
	for _, session := range sessions {
		if !withheld[session] {
			named = append(named, session)
		}
	}
	titles, err := delivery.ResolveSessionTitles(ctx, r.DB, named)
	if err != nil {
		return nil, nil, err
	}
	return titles, withheld, nil
}

var sessionEventTypes = []string{
	"issue.created", "issue.closed", "issue.claimed", "issue.released",
	"comment.created", "ask.opened", "ask.answered", "ask.resolved",
}

const sessionEventsQuery = `
	select e.issue_key, e.id, e.type, e.created_at, c.body, k.question, e.payload ->> 'status',
		nullif(e.payload ->> 'id', ''), nullif(e.payload ->> 'ask_id', '')
	from events e
	left join comments c on e.type = 'comment.created'
		and c.id = nullif(e.payload ->> 'id', '')::uuid and c.deleted_at is null
		and c.direct_session_id is null and ` + "%ITEM_C%" + `
	left join asks k on e.type like 'ask.%'
		and k.id = coalesce(nullif(e.payload ->> 'ask_id', ''), nullif(e.payload ->> 'id', ''))::uuid
		and ` + "%ITEM_K%" + `
	where e.issue_key = any($1::text[]) and e.created_at >= $2 and e.created_at < $3 and e.created_at <= $4
		and ((e.actor ->> 'kind' = 'session' and e.actor ->> 'id' = $6)
			or (e.actor -> 'act' ->> 'session' = $6 and e.actor -> 'act' -> 'session_proven' = 'true'::jsonb))
		and (e.type = any($7::text[]) or (e.type = 'issue.updated' and e.payload -> 'changed' ? 'status'))
	order by e.created_at desc, e.id desc
	limit $8`

// Events reads the events of issues that session wrote inside the window, newest first, with the
// words a reader sees: a comment's text or an ask's question when the viewer may read it, else the
// kind of the event, cut to activity.TimelineMarkLabelRunes.
func (r PGRecord) Events(ctx context.Context, scope activity.Scope, session string, issues []string, window activity.Window, cut time.Time) ([]activity.TimelineMark, error) {
	if len(issues) == 0 {
		return []activity.TimelineMark{}, nil
	}
	statement := strings.NewReplacer("%ITEM_C%", access.ItemClause("c", "$5"), "%ITEM_K%", access.ItemClause("k", "$5")).
		Replace(sessionEventsQuery)
	rows, err := r.DB.Query(ctx, statement, issues, window.From, window.To, cut, access.VisibilityArgument(scope.Viewer),
		session, sessionEventTypes, EventsShown)
	if err != nil {
		return nil, err
	}
	type event struct {
		issue, kind          string
		id                   int64
		at                   time.Time
		body, question       *string
		status, comment, ask *string
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (event, error) {
		var out event
		return out, row.Scan(&out.issue, &out.id, &out.kind, &out.at, &out.body, &out.question, &out.status, &out.comment, &out.ask)
	})
	if err != nil {
		return nil, err
	}
	marks := make([]activity.TimelineMark, 0, len(events))
	for _, e := range events {
		bucket := bucketIn(window, e.at)
		label := eventWords(e.kind, e.body, e.question, e.status)
		cut := mentions.HeadRefs(label, activity.TimelineMarkLabelRunes, "…", r.Origins)
		mark := activity.TimelineMark{ID: "dispatch-" + strconv.FormatInt(e.id, 10), At: e.at.UTC(), Bucket: bucket, Kind: e.kind,
			Label: cut, Truncated: cut != label}
		href := "dispatch://" + e.issue
		switch {
		case e.kind == "comment.created" && e.comment != nil:
			href += "/comment/" + *e.comment
		case strings.HasPrefix(e.kind, "ask.") && e.ask != nil:
			href += "/ask/" + *e.ask
		case strings.HasPrefix(e.kind, "ask.") && e.comment != nil:
			href += "/ask/" + *e.comment
		}
		mark.Href = &href
		marks = append(marks, mark)
	}
	return marks, nil
}

func eventWords(kind string, body, question, status *string) string {
	switch {
	case body != nil && *body != "":
		return *body
	case question != nil && *question != "":
		return *question
	case kind == "issue.updated" && status != nil && *status != "":
		return "moved to " + strings.ReplaceAll(*status, "_", " ")
	}
	return map[string]string{
		"issue.created": "created the issue", "issue.closed": "closed the issue", "issue.claimed": "claimed the issue",
		"issue.released": "released the issue", "comment.created": "commented",
		"ask.opened": "asked a question", "ask.answered": "answered a question", "ask.resolved": "resolved a question",
	}[kind]
}
