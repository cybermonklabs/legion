package activityopen

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/activity"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

const issueStepTypes = `('issue.created', 'issue.claimed', 'issue.released', 'comment.created',
	'artifact.created', 'artifact.approved', 'artifact.changes_requested', 'ask.opened',
	'ask.asked_of', 'ask.answered', 'ask.handed_back', 'ask.resolved')`

const issueStatusEvent = `(e.type in ('issue.created', 'issue.closed', 'issue.reopened')
	or (e.type = 'issue.updated' and e.payload->'changed' @> '"status"'))`

// issueStepWords names each record that moves an issue in the words of a row.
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

// issuesStatement reads each issue of the scope as asof.Bind builds it at the cut: its state, its
// due date, the claim on it, the newest record that moved it, and the newest Dispatch record of
// the agent session that holds its claim in a project the viewer $2 reads.
var issuesStatement = `
with asked as (select distinct key from unnest($1::text[]) as asked(key))
select asked.key, present.created_at, i.key, i.title, i.status, i.parent_key, i.due_date::text, i.claimed_by->>'kind', step.created_at, step.type, change.created_at,
	created.at, holder.at
from asked
left join public.issues present on present.key = asked.key
left join issues i on i.key = asked.key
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
	select min(e.created_at) as at from events e
	where e.issue_key = i.key and e.type = 'issue.created'
) created on true
left join lateral (
	select max(e.created_at) as at from events e
	join issues seen on seen.key = e.issue_key
	where i.claimed_by->>'kind' = 'session' and e.actor->>'kind' = 'session'
		and e.actor->>'id' = i.claimed_by->>'id' and ` + access.ProjectClause("seen.project_key", "$2") + `
) holder on true
order by asked.key`

// blockersStatement reads the issues that block each issue of the scope and are not done, each
// in a project the viewer $2 reads, also outside the scope.
var blockersStatement = `
with asked as (select distinct key from unnest($1::text[]) as asked(key))
select l.issue_key, l.target_key, t.title, t.status
from asked
join issue_links l on l.issue_key = asked.key and l.kind = 'blocked_by'
join issues t on t.key = l.target_key
where t.status <> 'done' and ` + access.ProjectClause("t.project_key", "$2") + `
order by l.issue_key, l.target_key`

// asksStatement reads the open asks of each issue of the scope, oldest first, with the person
// Dispatch routes each to and whose turn it is.
var asksStatement = `
with asked as (select distinct key from unnest($1::text[]) as asked(key))
select a.issue_key, a.question, ` + askrows.AskedOfPersonExpression + `, ` + askrows.WhoseTurn + `, a.created_at
from asked
join asks a on a.issue_key = asked.key` + askrows.AskedOfPersonJoins + `
left join lateral (` + askrows.NewestReply + `) lr on true
where a.state = 'open'
order by a.issue_key, a.created_at, a.id`

// issueRow is one issue of the scope as the records give it at the cut. recorded is false for an
// issue with no Dispatch record at the cut.
type issueRow struct {
	key        string
	presentAt  *time.Time
	recorded   bool
	title      string
	status     string
	parent     *string
	due        *string
	holderKind *string
	stepAt     *time.Time
	stepType   *string
	statusAt   *time.Time
	createdAt  *time.Time
	holderAt   *time.Time
}

// askRow is one open ask of an issue: its question, the person Dispatch routes it to, whose turn
// it is, and when it was asked.
type askRow struct {
	issue    string
	question string
	person   string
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
	rows, err := queryAtCut(ctx, read, cut, issuesStatement, read.Scope.Issues, access.VisibilityArgument(read.Scope.Viewer))
	if err != nil {
		return nil, fmt.Errorf("read the issues of the open-issues page: %w", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (issueRow, error) {
		var read issueRow
		var key, title, status *string
		if err := row.Scan(&read.key, &read.presentAt, &key, &title, &status, &read.parent,
			&read.due, &read.holderKind, &read.stepAt, &read.stepType, &read.statusAt, &read.createdAt,
			&read.holderAt); err != nil {
			return issueRow{}, err
		}
		read.recorded = key != nil
		if title != nil {
			read.title = *title
		}
		if status != nil {
			read.status = *status
		}
		read.presentAt, read.stepAt = utc(read.presentAt), utc(read.stepAt)
		read.statusAt, read.createdAt, read.holderAt = utc(read.statusAt), utc(read.createdAt), utc(read.holderAt)
		return read, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the issues of the open-issues page: %w", err)
	}
	return found, nil
}

func readBlockers(ctx context.Context, read activity.Read, cut time.Time) (map[string][]activity.OpenBlocker, error) {
	rows, err := queryAtCut(ctx, read, cut, blockersStatement, read.Scope.Issues, access.VisibilityArgument(read.Scope.Viewer))
	if err != nil {
		return nil, fmt.Errorf("read the blockers of the open-issues page: %w", err)
	}
	blockers := map[string][]activity.OpenBlocker{}
	defer rows.Close()
	for rows.Next() {
		var issue string
		var blocker activity.OpenBlocker
		if err := rows.Scan(&issue, &blocker.Key, &blocker.Title, &blocker.Status); err != nil {
			return nil, fmt.Errorf("read a blocker of the open-issues page: %w", err)
		}
		blockers[issue] = append(blockers[issue], blocker)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the blockers of the open-issues page: %w", err)
	}
	return blockers, nil
}

// readAsks reads the open asks of the scope whose turn is a person's, oldest first, by issue.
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

// dispatchMove is the newest Dispatch record that moved the issue at the cut.
func (r issueRow) dispatchMove() (Move, bool) {
	var found Move
	take := func(at *time.Time, what string) {
		if at != nil && (found.At.IsZero() || at.After(found.At)) {
			found = Move{At: *at, What: what}
		}
	}
	take(r.createdAt, issueStepWords["issue.created"])
	take(r.statusAt, statusChangeWords)
	if r.stepAt != nil && r.stepType != nil {
		what, named := issueStepWords[*r.stepType]
		if !named {
			what = "update"
		}
		take(r.stepAt, what)
	}
	return found, !found.At.IsZero()
}

// move is the newest record that moved the issue: a Dispatch record on it, or a record on a pull
// request credited to it.
func (r issueRow) move(pull Move) (Move, bool) {
	found, dated := r.dispatchMove()
	if !pull.At.IsZero() && (!dated || pull.At.After(found.At)) {
		return pull, true
	}
	return found, dated
}

// done reports whether the issue was done at the cut.
func (r issueRow) done() bool {
	return r.status == "done"
}

// claimedBySession reports whether an agent session holds the issue's claim.
func (r issueRow) claimedBySession() bool {
	return r.holderKind != nil && *r.holderKind == "session"
}

// claimed reports whether anyone holds the issue's claim.
func (r issueRow) claimed() bool {
	return r.holderKind != nil && *r.holderKind != ""
}
