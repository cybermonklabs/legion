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
// and title of each of keys. Ties answers each session that the record ties to one of issues: one
// that wrote an event on it before the window's end and the cut, holds its claim at the cut unless
// it first wrote on the issue at or after the window's end, or held one of its roles at some time
// inside the window and not after the cut; sessions, when not nil, keeps only those. The holders of
// the roles come from the holders Dispatch keeps now and, for the holders a change replaced, from
// the issue's issue.role_holders_changed events, each hold lasting from the holder's recorded_at to
// the change, or open where the change came after the cut. Those events name one session for each role, so a second session of one role that
// gave the role up before the read is not known. Withheld answers which of
// sessions the scope's viewer may not know by name (activity.WithheldSessions), and Titles the
// stored title of each of sessions. Events answers the events of issues inside the window, and not
// after cut, that session wrote, newest first.
type Record interface {
	Issues(ctx context.Context, keys []string) ([]IssueRef, error)
	Ties(ctx context.Context, issues, sessions []string, window activity.Window, cut time.Time) ([]RecordTie, error)
	Withheld(ctx context.Context, scope activity.Scope, sessions []string) (map[string]bool, error)
	Titles(ctx context.Context, sessions []string) (map[string]string, error)
	Events(ctx context.Context, scope activity.Scope, session string, issues []string, window activity.Window, cut time.Time) ([]activity.TimelineMark, error)
}

// RecordTie is one session that Dispatch's record ties to one issue: the role of its newest hold of
// a role of the issue inside the window, empty when it held none there; whether it held the issue's
// claim or a role of it at the cut; whether and when it last claimed the issue at or before the cut;
// and, for a claim it no longer held, how and when the claim ended.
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

const holdsQuery = `
	select h.issue_key, h.session, h.role, h.recorded_at, null::timestamptz from issue_role_session_holders h
	where h.issue_key = any($1::text[]) and ($2::text[] is null or h.session = any($2::text[])) and h.recorded_at <= $3
	union all
	select h.issue_key, h.session, h.role, h.recorded_at, null::timestamptz from issue_role_holders h
	where h.issue_key = any($1::text[]) and ($2::text[] is null or h.session = any($2::text[])) and h.recorded_at <= $3
	union all
	select e.issue_key, p.session, p.role, p.recorded_at, e.created_at from events e
	cross join lateral jsonb_to_recordset(case jsonb_typeof(e.payload -> 'previous_holders')
		when 'array' then e.payload -> 'previous_holders' else '[]'::jsonb end) p (session text, role text, recorded_at timestamptz)
	where e.issue_key = any($1::text[]) and e.type = 'issue.role_holders_changed' and e.created_at > $4
		and coalesce(p.session, '') <> '' and coalesce(p.role, '') <> '' and p.recorded_at <= $3
		and ($2::text[] is null or p.session = any($2::text[]))`

const tiesQuery = `
	with held as (
		select * from unnest($5::text[], $6::text[], $7::text[], $8::boolean[]) as h (issue_key, session, role, holds)
	),
	tied as (
		select s.issue_key, s.session_id from issue_sessions s
		where s.issue_key = any($1::text[]) and s.first_at < least($3::timestamptz, $4::timestamptz)
			and ($2::text[] is null or s.session_id = any($2::text[]))
		union
		select i.key, i.claimed_by ->> 'id' from issues i
		where i.key = any($1::text[]) and i.claimed_by ->> 'kind' = 'session' and coalesce(i.claimed_by ->> 'id', '') <> ''
			and ($2::text[] is null or i.claimed_by ->> 'id' = any($2::text[]))
			and not exists (select 1 from issue_sessions s where s.issue_key = i.key and s.session_id = i.claimed_by ->> 'id'
				and s.first_at >= $3 and s.first_at <= $4)
		union
		select h.issue_key, h.session from held h where h.role <> ''
	)
	select t.issue_key, t.session_id,
		coalesce((select h.role from held h where h.issue_key = t.issue_key and h.session = t.session_id), ''),
		exists (select 1 from issues i where i.key = t.issue_key and i.claimed_by ->> 'kind' = 'session'
				and i.claimed_by ->> 'id' = t.session_id)
			or exists (select 1 from held h where h.issue_key = t.issue_key and h.session = t.session_id and h.holds),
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

type roleHold struct {
	issue, session, role string
	from                 time.Time
	until                *time.Time
}

type heldRoles struct {
	issues, sessions, roles []string
	holds                   []bool
}

func foldHolds(holdsRead []roleHold, window activity.Window, cut time.Time) heldRoles {
	type key struct{ issue, session string }
	type state struct {
		role  string
		from  time.Time
		holds bool
	}
	states := map[key]*state{}
	var order []key
	for _, h := range holdsRead {
		if h.from.After(cut) {
			continue
		}
		atCut := h.until == nil || h.until.After(cut)
		meets := h.from.Before(window.To) && (atCut || h.until.After(window.From))
		if !meets && !atCut {
			continue
		}
		k := key{h.issue, h.session}
		st := states[k]
		if st == nil {
			st = &state{}
			states[k] = st
			order = append(order, k)
		}
		if meets && (st.role == "" || h.from.After(st.from) || (h.from.Equal(st.from) && h.role < st.role)) {
			st.role, st.from = h.role, h.from
		}
		st.holds = st.holds || atCut
	}
	out := heldRoles{issues: []string{}, sessions: []string{}, roles: []string{}, holds: []bool{}}
	for _, k := range order {
		st := states[k]
		out.issues = append(out.issues, k.issue)
		out.sessions = append(out.sessions, k.session)
		out.roles = append(out.roles, st.role)
		out.holds = append(out.holds, st.holds)
	}
	return out
}

// Ties reads the sessions the record ties to issues. It reads the holds of the issues' roles before
// it binds the cut, since a hold that the record no longer keeps is known only from the change that
// ended it, which can come after the cut.
func (r PGRecord) Ties(ctx context.Context, issues, sessions []string, window activity.Window, cut time.Time) ([]RecordTie, error) {
	if len(issues) == 0 || (sessions != nil && len(sessions) == 0) {
		return []RecordTie{}, nil
	}
	since := window.From
	if cut.Before(since) {
		since = cut
	}
	rows, err := r.DB.Query(ctx, holdsQuery, issues, sessions, cut, since)
	if err != nil {
		return nil, fmt.Errorf("read the holders of the roles of %d issues: %w", len(issues), err)
	}
	holdsRead, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (roleHold, error) {
		var out roleHold
		return out, row.Scan(&out.issue, &out.session, &out.role, &out.from, &out.until)
	})
	if err != nil {
		return nil, fmt.Errorf("read the holders of the roles of %d issues: %w", len(issues), err)
	}
	held := foldHolds(holdsRead, window, cut)
	statement, err := asof.Bind(tiesQuery, asof.CutAt(cut))
	if err != nil {
		return nil, fmt.Errorf("bind the read of the sessions of %d issues to %s: %w", len(issues), cut.UTC(), err)
	}
	rows, err = r.DB.Query(ctx, statement, issues, sessions, window.To, cut, held.issues, held.sessions, held.roles, held.holds)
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

// Withheld reads which of sessions the scope's viewer may not know by name.
func (r PGRecord) Withheld(ctx context.Context, scope activity.Scope, sessions []string) (map[string]bool, error) {
	return activity.WithheldSessions(ctx, r.DB, scope, sessions)
}

// Titles reads the stored titles of sessions.
func (r PGRecord) Titles(ctx context.Context, sessions []string) (map[string]string, error) {
	return delivery.ResolveSessionTitles(ctx, r.DB, sessions)
}

var sessionEventTypes = []string{
	"issue.created", "issue.closed", "issue.claimed", "issue.released",
	"comment.created", "ask.opened", "ask.answered", "ask.resolved",
}

const sessionEventsQuery = `
	select e.issue_key, e.id, e.type, e.created_at, c.body, k.question, e.payload ->> 'status',
		nullif(e.payload ->> 'id', ''), nullif(e.payload ->> 'ask_id', '')
	from events e
	cross join lateral (
		select case when e.type = 'comment.created' then nullif(e.payload ->> 'id', '')::uuid end as comment_id,
			case when e.type like 'ask.%' then coalesce(nullif(e.payload ->> 'ask_id', ''), nullif(e.payload ->> 'id', ''))::uuid end as ask_id
		offset 0
	) named
	left join comments c on c.id = named.comment_id and c.deleted_at is null
		and c.direct_session_id is null and ` + "%ITEM_C%" + `
	left join asks k on k.id = named.ask_id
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
