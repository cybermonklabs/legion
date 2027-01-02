package activityopen

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/activity"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const issueStepTypes = `('issue.created', 'issue.claimed', 'issue.released', 'comment.created',
	'artifact.created', 'artifact.approved', 'artifact.changes_requested', 'ask.opened',
	'ask.asked_of', 'ask.answered', 'ask.handed_back', 'ask.resolved')`

const issueStatusEvent = `(e.type in ('issue.created', 'issue.closed', 'issue.reopened')
	or (e.type = 'issue.updated' and e.payload->'changed' @> '"status"'))`

var issueStepWords = map[string]string{
	"issue.created":              "created",
	"issue.claimed":              "claimed",
	"issue.released":             "released",
	"comment.created":            "comment",
	"artifact.created":           "document",
	"artifact.approved":          "document approved",
	"artifact.changes_requested": "document sent back",
	"ask.opened":                 "question",
	"ask.asked_of":               "question sent",
	"ask.answered":               "answer",
	"ask.handed_back":            "question handed back",
	"ask.resolved":               "question closed",
}

const statusChangeWords = "status"

const agentWords = "agent active"

var issuesStatement = `
with asked as (select distinct key from unnest($1::text[]) as asked(key))
select asked.key, present.created_at, i.key, i.title, i.status, i.parent_key, parent.project_key, i.due_date::text,
	i.claimed_by->>'kind', i.claimed_by->>'id', step.created_at, step.type, change.created_at,
	coalesce(holder.projects, '{}'), coalesce(holder.ats, '{}'),
	coalesce(workers.sessions, '{}'), coalesce(workers.roles, '{}'), coalesce(workers.projects, '{}'), coalesce(workers.ats, '{}')
from asked
left join public.issues present on present.key = asked.key
left join issues i on i.key = asked.key
left join lateral (select i.parent_key as key offset 0) named_parent on true
left join issues parent on parent.key = named_parent.key
left join lateral (
	select e.created_at, e.type from events e
	where e.issue_key = i.key and e.type in ` + issueStepTypes + `
	order by e.created_at desc, e.id desc limit 1
) step on true
left join lateral (
	select e.created_at from events e
	where e.issue_key = i.key and ` + issueStatusEvent + ` and e.type <> 'issue.created'
	order by e.created_at desc, e.id desc limit 1
) change on true
left join lateral (
	select array_agg(seen.project_key) as projects, array_agg(seen.at) as ats from (
		select s.project_key, max(e.created_at) as at from events e
		join issues s on s.key = e.issue_key
		where i.claimed_by->>'kind' = 'session' and e.actor->>'kind' = 'session'
			and e.actor->>'id' = i.claimed_by->>'id' and ` + access.ProjectClause("s.project_key", "$2") + `
		group by s.project_key
	) seen
) holder on true
left join lateral (
	select array_agg(w.session) as sessions, array_agg(w.role) as roles, array_agg(w.project_key) as projects,
		array_agg(w.at) as ats
	from (
		select h.session, h.role, s.project_key, max(e.created_at) as at
		from (
			select held->>'session' as session, held->>'role' as role
			from (
				select later.payload from public.events later
				where later.issue_key = i.key and later.type = 'issue.role_holders_changed' and later.created_at > $4
				order by later.created_at, later.id limit 1
			) first_later
			cross join jsonb_array_elements(first_later.payload->'previous_holders') held
			where (held->>'recorded_at')::timestamptz <= $4
			union all
			select now_held.session, now_held.role from (
				select distinct on (r.role) r.session, r.role, r.recorded_at from issue_role_session_holders r
				where r.issue_key = i.key
				order by r.role, r.works_step desc, r.recorded_at desc, r.session collate "C" desc
			) now_held
			where now_held.recorded_at <= $4 and not exists (
				select from public.events later
				where later.issue_key = i.key and later.type = 'issue.role_holders_changed' and later.created_at > $4)
		) h
		join events e on e.actor->>'kind' = 'session' and e.actor->>'id' = h.session and e.created_at > $3
		join issues s on s.key = e.issue_key
		where ` + access.ProjectClause("s.project_key", "$2") + `
		group by h.session, h.role, s.project_key
	) w
) workers on true
order by asked.key`

var blockersStatement = `
with asked as (select distinct key from unnest($1::text[]) as asked(key))
select l.issue_key, l.target_key, t.title, t.status, t.project_key
from asked
join issue_links l on l.issue_key = asked.key and l.kind = 'blocked_by'
join issues t on t.key = l.target_key
where t.status <> 'done' and ` + access.ProjectClause("t.project_key", "$2") + `
order by l.issue_key, l.target_key`

var asksStatement = `
with asked as (select distinct key from unnest($1::text[]) as asked(key))
select a.issue_key, a.question, ` + askrows.AskedOfPersonExpression + `, ` + askrows.WhoseTurn + `, a.created_at
from asked
join asks a on a.issue_key = asked.key` + askrows.AskedOfPersonJoins + `
left join lateral (` + askrows.NewestReply + `) lr on true
where a.state = 'open'
order by a.issue_key, a.created_at, a.id`

type issueRow struct {
	key           string
	presentAt     *time.Time
	recorded      bool
	title         string
	status        string
	parent        *string
	parentProject *string
	due           *string
	holderKind    *string
	holderID      *string
	stepAt        *time.Time
	stepType      *string
	statusAt      *time.Time
	holderSeen    []seenIn
	workersSeen   []workerSeen
	holderAt      *time.Time
	workers       []string
	roles         []string
	workedAt      time.Time
}

type seenIn struct {
	project string
	at      time.Time
}

type workerSeen struct {
	seenIn
	session string
	role    string
}

type askRow struct {
	issue    string
	question string
	person   *string
	turn     string
	at       time.Time
}

func queryAtCut(ctx context.Context, read activity.Read, cut time.Time, statement string, args ...any) (pgx.Rows, error) {
	bound, err := asof.Bind(statement, asof.CutAt(cut))
	if err != nil {
		return nil, fmt.Errorf("bind the open-issues read to %s: %w", cut.UTC(), err)
	}
	return read.DB.Query(ctx, bound, args...)
}

func utc(at *time.Time) *time.Time {
	if at == nil {
		return nil
	}
	return new(at.UTC())
}

func readIssueRows(ctx context.Context, read activity.Read, cut time.Time) ([]issueRow, error) {
	rows, err := queryAtCut(ctx, read, cut, issuesStatement, read.Scope.Issues, access.VisibilityArgument(read.Scope.Viewer),
		cut.Add(-activity.MovingWithin), cut)
	if err != nil {
		return nil, fmt.Errorf("read the issues of the open-issues page: %w", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (issueRow, error) {
		var read issueRow
		var key, title, status *string
		var holderProjects, sessions, roles, workerProjects []string
		var holderAts, workerAts []time.Time
		if err := row.Scan(&read.key, &read.presentAt, &key, &title, &status, &read.parent, &read.parentProject,
			&read.due, &read.holderKind, &read.holderID, &read.stepAt, &read.stepType, &read.statusAt,
			&holderProjects, &holderAts, &sessions, &roles, &workerProjects, &workerAts); err != nil {
			return issueRow{}, err
		}
		read.recorded = key != nil
		if title != nil {
			read.title = *title
		}
		if status != nil {
			read.status = *status
		}
		read.presentAt, read.stepAt, read.statusAt = utc(read.presentAt), utc(read.stepAt), utc(read.statusAt)
		for index, project := range holderProjects {
			read.holderSeen = append(read.holderSeen, seenIn{project: project, at: holderAts[index].UTC()})
		}
		for index, session := range sessions {
			read.workersSeen = append(read.workersSeen, workerSeen{
				seenIn: seenIn{project: workerProjects[index], at: workerAts[index].UTC()}, session: session, role: roles[index]})
		}
		return read, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the issues of the open-issues page: %w", err)
	}
	return found, nil
}

func (r issueRow) readBy(viewer model.Viewer) issueRow {
	if r.parentProject == nil || !viewer.Reads(*r.parentProject) {
		r.parent = nil
	}
	r.holderAt, r.workers, r.roles, r.workedAt = nil, nil, nil, time.Time{}
	for _, seen := range r.holderSeen {
		if viewer.Reads(seen.project) && (r.holderAt == nil || seen.at.After(*r.holderAt)) {
			r.holderAt = new(seen.at)
		}
	}
	latest := map[string]time.Time{}
	for _, seen := range r.workersSeen {
		if !viewer.Reads(seen.project) {
			continue
		}
		if !slices.Contains(r.workers, seen.session) {
			r.workers = append(r.workers, seen.session)
		}
		if at, held := latest[seen.role]; !held || seen.at.After(at) {
			latest[seen.role] = seen.at
		}
		if seen.at.After(r.workedAt) {
			r.workedAt = seen.at
		}
	}
	r.roles = slices.SortedFunc(maps.Keys(latest), func(a, b string) int {
		if byTime := latest[b].Compare(latest[a]); byTime != 0 {
			return byTime
		}
		return strings.Compare(a, b)
	})
	return r
}

func (r issueRow) agentNow(cut time.Time) bool {
	return r.holderAt != nil && cut.Sub(*r.holderAt) < activity.MovingWithin
}

func readBlockers(ctx context.Context, read activity.Read, cut time.Time) (map[string][]activity.OpenBlocker, map[string]string, error) {
	rows, err := queryAtCut(ctx, read, cut, blockersStatement, read.Scope.Issues, access.VisibilityArgument(read.Scope.Viewer))
	if err != nil {
		return nil, nil, fmt.Errorf("read the blockers of the open-issues page: %w", err)
	}
	blockers, projects := map[string][]activity.OpenBlocker{}, map[string]string{}
	defer rows.Close()
	for rows.Next() {
		var issue, project string
		var blocker activity.OpenBlocker
		if err := rows.Scan(&issue, &blocker.Key, &blocker.Title, &blocker.Status, &project); err != nil {
			return nil, nil, fmt.Errorf("read a blocker of the open-issues page: %w", err)
		}
		blockers[issue] = append(blockers[issue], blocker)
		projects[blocker.Key] = project
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the blockers of the open-issues page: %w", err)
	}
	return blockers, projects, nil
}

func readAsks(ctx context.Context, read activity.Read, cut time.Time) (map[string][]askRow, error) {
	rows, err := queryAtCut(ctx, read, cut, asksStatement, read.Scope.Issues)
	if err != nil {
		return nil, fmt.Errorf("read the open asks of the open-issues page: %w", err)
	}
	asks := map[string][]askRow{}
	defer rows.Close()
	for rows.Next() {
		var ask askRow
		if err := rows.Scan(&ask.issue, &ask.question, &ask.person, &ask.turn, &ask.at); err != nil {
			return nil, fmt.Errorf("read an open ask of the open-issues page: %w", err)
		}
		if ask.turn == "agent" {
			continue
		}
		ask.at = ask.at.UTC()
		asks[ask.issue] = append(asks[ask.issue], ask)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the open asks of the open-issues page: %w", err)
	}
	return asks, nil
}

func (r issueRow) dispatchMove() (Move, bool) {
	var found Move
	take := func(at *time.Time, what string) {
		if at != nil && (found.At.IsZero() || at.After(found.At)) {
			found = Move{At: *at, What: what}
		}
	}
	take(r.statusAt, statusChangeWords)
	if r.stepAt != nil && r.stepType != nil {
		take(r.stepAt, issueStepWords[*r.stepType])
	}
	return found, !found.At.IsZero()
}

func (r issueRow) move(pull Move) (Move, bool) {
	found, dated := r.dispatchMove()
	if !pull.At.IsZero() && (!dated || pull.At.After(found.At)) {
		return pull, true
	}
	return found, dated
}

func (r issueRow) done() bool {
	return r.status == "done"
}

func (r issueRow) claimed() bool {
	return r.holderKind != nil && *r.holderKind != ""
}
