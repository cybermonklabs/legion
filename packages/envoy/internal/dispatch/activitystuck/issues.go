package activitystuck

import (
	"context"
	"fmt"
	"strings"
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

const askStartTypes = `('ask.opened', 'ask.asked_of', 'ask.handed_back')`

var issueStepWords = map[string]string{
	"issue.created":              "Issue created in Dispatch",
	"issue.claimed":              "Claim in Dispatch",
	"issue.released":             "Claim released in Dispatch",
	"comment.created":            "Comment in Dispatch",
	"artifact.created":           "Document in Dispatch",
	"artifact.approved":          "Document approved in Dispatch",
	"artifact.changes_requested": "Changes requested on a document in Dispatch",
	"ask.opened":                 "Ask opened in Dispatch",
	"ask.asked_of":               "Ask sent in Dispatch",
	"ask.answered":               "Ask answered in Dispatch",
	"ask.handed_back":            "Ask handed back in Dispatch",
	"ask.resolved":               "Ask resolved in Dispatch",
}

const issueStatusWords = "Status change in Dispatch"

const transcriptNote = "agent steps outside Dispatch not read"

const transcriptUnread = "Dispatch records no transcript step of a session."

const askLabelRunes = 60

const agentStopped = "Agent stopped"

const agentElsewhere = "Agent working elsewhere"

const agentSilent = "no sign of life saved for the session"

func issueOpenAt(issue string) string {
	return `
	left join lateral (
		select min(e.created_at) as at from events e
		where e.issue_key = ` + issue + ` and e.type = 'issue.created'
	) created on true
	left join lateral (
		select max(e.created_at) as at from events e
		where e.issue_key = ` + issue + ` and ` + issueStatusEvent + ` and e.payload->>'status' = 'done'
	) closed on true
	left join lateral (
		select min(e.created_at) as at from events e
		where e.issue_key = ` + issue + ` and ` + issueStatusEvent + `
			and coalesce(e.payload->>'status', '') <> 'done'
			and closed.at is not null and e.created_at > closed.at
	) reopened on true`
}

func hiddenHolder(claim, viewer string) string {
	return `coalesce(` + claim + `->>'kind' = 'session' and ` +
		access.HiddenSessionClause(claim+`->>'id'`, viewer) + `, false)`
}

var issuesStatement = `
with asked as (select distinct key from unnest($1::text[]) as asked(key))
select asked.key, present.created_at, i.key, i.project_key, i.title, i.status, i.parent_key,
	i.closed_at, i.assignee, i.claimed_by->>'kind', i.claimed_by->>'id', i.claimed_at,
	` + hiddenHolder("i.claimed_by", "$2") + `,
	step.created_at, step.type, change.created_at, created.at, reopened.at, review.at,
	claim.type, claim.created_at, holder.at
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
) change on true` + issueOpenAt("i.key") + `
left join lateral (
	select max(e.created_at) as at from events e
	where e.issue_key = i.key and ` + issueStatusEvent + ` and e.payload->>'status' = 'needs_review'
) review on true
left join lateral (
	select e.type, e.created_at from events e
	where e.issue_key = i.key and e.type in ('issue.claimed', 'issue.released')
	order by e.seq desc limit 1
) claim on true
left join lateral (
	select max(e.created_at) as at from events e
	join issues seen on seen.key = e.issue_key
	where i.claimed_by->>'kind' = 'session' and e.actor->>'kind' = 'session'
		and e.actor->>'id' = i.claimed_by->>'id' and ` + access.ProjectClause("seen.project_key", "$2") + `
) holder on true
order by asked.key`

var blockersStatement = `
with asked as (select distinct key from unnest($1::text[]) as asked(key))
select l.issue_key, l.target_key, l.created_at, t.assignee,
	t.claimed_by->>'kind', t.claimed_by->>'id', ` + hiddenHolder("t.claimed_by", "$2") + `,
	created.at, reopened.at
from asked
join issue_links l on l.issue_key = asked.key and l.kind = 'blocked_by'
join issues t on t.key = l.target_key` + issueOpenAt("t.key") + `
where t.status <> 'done' and ` + access.ProjectClause("t.project_key", "$2") + `
order by l.issue_key, l.target_key`

var asksStatement = `
with asked as (select distinct key from unnest($1::text[]) as asked(key))
select a.issue_key, a.id::text, a.question, a.asked_of, ` + askrows.AskedOfPersonExpression + `,
	` + askrows.WhoseTurn + `, start.created_at, start.type
from asked
join asks a on a.issue_key = asked.key` + askrows.AskedOfPersonJoins + `
left join lateral (` + askrows.NewestReply + `) lr on true
left join lateral (
	select e.created_at, e.type from events e
	where e.payload->>'id' = a.id::text and e.type in ` + askStartTypes + `
	order by e.created_at desc, e.id desc limit 1
) start on true
where a.state = 'open'
order by a.issue_key, a.created_at, a.id`

type issueRow struct {
	key        string
	presentAt  *time.Time
	recorded   bool
	project    string
	title      string
	status     string
	parent     *string
	closedAt   *time.Time
	assignee   *string
	holderKind *string
	holderID   *string
	claimedAt  *time.Time
	hidden     bool
	stepAt     *time.Time
	stepType   *string
	statusAt   *time.Time
	createdAt  *time.Time
	reopenedAt *time.Time
	reviewAt   *time.Time
	claimType  *string
	claimAt    *time.Time
	holderAt   *time.Time
}

type blockerRow struct {
	issue      string
	target     string
	linkedAt   *time.Time
	assignee   *string
	holderKind *string
	holderID   *string
	hidden     bool
	createdAt  *time.Time
	reopenedAt *time.Time
}

type askRow struct {
	issue    string
	id       string
	question string
	askedOf  *string
	person   string
	turn     string
	startAt  *time.Time
	start    *string
}

func queryAtCut(ctx context.Context, read activity.Read, cut time.Time, statement string, args ...any) (pgx.Rows, error) {
	bound, err := asof.Bind(statement, asof.CutAt(cut))
	if err != nil {
		return nil, fmt.Errorf("bind the stuck list's issue read to %s: %w", cut.UTC(), err)
	}
	return read.DB.Query(ctx, bound, args...)
}

func utc(at *time.Time) *time.Time {
	if at == nil {
		return nil
	}
	return new(at.UTC())
}

func newest(times ...*time.Time) *time.Time {
	var found *time.Time
	for _, at := range times {
		if at != nil && (found == nil || at.After(*found)) {
			found = at
		}
	}
	return found
}

func oldest(times ...*time.Time) *time.Time {
	var found *time.Time
	for _, at := range times {
		if at == nil {
			return nil
		}
		if found == nil || at.After(*found) {
			found = at
		}
	}
	return found
}

func readIssueRows(ctx context.Context, read activity.Read, cut time.Time) ([]issueRow, error) {
	rows, err := queryAtCut(ctx, read, cut, issuesStatement, read.Scope.Issues, access.VisibilityArgument(read.Scope.Viewer))
	if err != nil {
		return nil, fmt.Errorf("read the issues of the stuck list: %w", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (issueRow, error) {
		var read issueRow
		var key, project, title, status *string
		if err := row.Scan(&read.key, &read.presentAt, &key, &project, &title, &status, &read.parent,
			&read.closedAt, &read.assignee, &read.holderKind, &read.holderID, &read.claimedAt, &read.hidden,
			&read.stepAt, &read.stepType, &read.statusAt, &read.createdAt, &read.reopenedAt, &read.reviewAt,
			&read.claimType, &read.claimAt, &read.holderAt); err != nil {
			return issueRow{}, err
		}
		read.recorded = key != nil
		if project != nil {
			read.project = *project
		}
		if title != nil {
			read.title = *title
		}
		if status != nil {
			read.status = *status
		}
		read.presentAt, read.closedAt, read.claimedAt = utc(read.presentAt), utc(read.closedAt), utc(read.claimedAt)
		read.stepAt, read.statusAt, read.createdAt = utc(read.stepAt), utc(read.statusAt), utc(read.createdAt)
		read.reopenedAt, read.reviewAt = utc(read.reopenedAt), utc(read.reviewAt)
		read.claimAt, read.holderAt = utc(read.claimAt), utc(read.holderAt)
		return read, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the issues of the stuck list: %w", err)
	}
	return found, nil
}

func readBlockers(ctx context.Context, read activity.Read, cut time.Time) (map[string]blockerRow, error) {
	rows, err := queryAtCut(ctx, read, cut, blockersStatement, read.Scope.Issues, access.VisibilityArgument(read.Scope.Viewer))
	if err != nil {
		return nil, fmt.Errorf("read the prerequisites of the stuck list: %w", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (blockerRow, error) {
		var read blockerRow
		if err := row.Scan(&read.issue, &read.target, &read.linkedAt, &read.assignee,
			&read.holderKind, &read.holderID, &read.hidden, &read.createdAt, &read.reopenedAt); err != nil {
			return blockerRow{}, err
		}
		read.linkedAt, read.createdAt, read.reopenedAt = utc(read.linkedAt), utc(read.createdAt), utc(read.reopenedAt)
		return read, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the prerequisites of the stuck list: %w", err)
	}
	first := map[string]blockerRow{}
	for _, blocker := range found {
		if _, held := first[blocker.issue]; !held {
			first[blocker.issue] = blocker
		}
	}
	return first, nil
}

func readAsks(ctx context.Context, read activity.Read, cut time.Time) (map[string]askRow, error) {
	rows, err := queryAtCut(ctx, read, cut, asksStatement, read.Scope.Issues)
	if err != nil {
		return nil, fmt.Errorf("read the open asks of the stuck list: %w", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (askRow, error) {
		var read askRow
		if err := row.Scan(&read.issue, &read.id, &read.question, &read.askedOf, &read.person, &read.turn,
			&read.startAt, &read.start); err != nil {
			return askRow{}, err
		}
		read.startAt = utc(read.startAt)
		return read, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the open asks of the stuck list: %w", err)
	}
	oldest := map[string]askRow{}
	for _, ask := range found {
		if _, held := oldest[ask.issue]; !held {
			oldest[ask.issue] = ask
		}
	}
	return oldest, nil
}

func (r issueRow) openSince() *time.Time {
	if r.reopenedAt != nil {
		return r.reopenedAt
	}
	return r.createdAt
}

func (r issueRow) dispatchMove() (Move, bool) {
	var found Move
	take := func(at *time.Time, words string) {
		if at != nil && (found.At.IsZero() || at.After(found.At)) {
			found = Move{At: *at, By: words}
		}
	}
	take(r.createdAt, issueStepWords["issue.created"])
	take(r.statusAt, issueStatusWords)
	if r.stepAt != nil && r.stepType != nil {
		words, named := issueStepWords[*r.stepType]
		if !named {
			words = "Step in Dispatch"
		}
		take(r.stepAt, words)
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

func (b blockerRow) openSince() *time.Time {
	if b.reopenedAt != nil {
		return b.reopenedAt
	}
	return b.createdAt
}

func holderOrAssignee(holderKind, holderID, assignee *string, hidden bool, key, held string) activity.StuckActor {
	switch {
	case hidden:
		return activity.StuckActor{Kind: activity.ActorNone,
			Reason: new("An agent session holds the claim on " + key + ", and this viewer may not see that session.")}
	case holderKind != nil && *holderKind == "session" && holderID != nil:
		return activity.StuckActor{Kind: activity.ActorSession, Label: new("Session " + *holderID),
			Session: holderID, Basis: new("Holds the claim on " + key + held + ".")}
	case holderKind != nil && *holderKind == "user" && holderID != nil:
		return activity.StuckActor{Kind: activity.ActorPerson, Label: holderID, Login: holderID,
			Basis: new("Holds the claim on " + key + held + ".")}
	case assignee != nil && *assignee != "":
		return activity.StuckActor{Kind: activity.ActorPerson, Label: assignee, Login: assignee,
			Basis: new("Assignee of " + key + ". No recorded claim names a holder.")}
	}
	return activity.StuckActor{Kind: activity.ActorNone,
		Reason: new(key + " has no recorded claim and no assignee.")}
}

func (r issueRow) actor() activity.StuckActor {
	return holderOrAssignee(r.holderKind, r.holderID, r.assignee, r.hidden, r.key, "")
}

func (b blockerRow) actor() activity.StuckActor {
	return holderOrAssignee(b.holderKind, b.holderID, b.assignee, b.hidden, b.target, "")
}

func waitSince(at *time.Time, basis, unknown string) activity.StuckWait {
	if at == nil {
		return activity.StuckWait{SinceUnknown: activity.NewUnknown(activity.ReasonNotRecorded, unknown)}
	}
	return activity.StuckWait{Since: at, SinceBasis: new(basis)}
}

func blockerWait(row issueRow, blocker blockerRow) (activity.StuckWait, activity.StuckActor) {
	wait := waitSince(oldest(blocker.linkedAt, blocker.openSince(), row.openSince()),
		"When both issues were open with this prerequisite.",
		"The records do not establish when both issues became open with this prerequisite.")
	wait.Kind, wait.Label = activity.WaitBlocker, "Blocked by "+blocker.target
	wait.Issue = new(blocker.target)
	return wait, blocker.actor()
}

func askWait(row issueRow, ask askRow) (activity.StuckWait, activity.StuckActor) {
	basis := "When the ask opened."
	if ask.start != nil {
		switch *ask.start {
		case "ask.handed_back":
			basis = "When the ask was handed back to the person asked."
		case "ask.asked_of":
			basis = "When the ask was handed to its current recipient."
		}
	}
	wait := waitSince(ask.startAt, basis, "The record that opened this wait is not in Dispatch's events.")
	wait.Kind, wait.Label = activity.WaitAsk, askLabel(ask.question)
	wait.Issue, wait.Ask = new(row.key), new(ask.id)
	return wait, askActor(row, ask)
}

func askActor(row issueRow, ask askRow) activity.StuckActor {
	turn := "Dispatch records the turn of the open ask as the agent's, so the issue's side acts next."
	if ask.turn == "agent" {
		actor := row.actor()
		if actor.Basis != nil {
			actor.Basis = new(turn + " " + *actor.Basis)
			return actor
		}
		actor.Reason = new(turn + " " + *actor.Reason)
		return actor
	}
	basis := "The default assignee of project " + row.project + ". The ask names no recipient and " +
		row.key + " has no assignee."
	switch {
	case ask.askedOf != nil && *ask.askedOf != "":
		basis = "The ask names this person as its recipient."
	case row.assignee != nil && *row.assignee != "":
		basis = "Assignee of " + row.key + ". The ask names no recipient, so it waits on the issue's assignee."
	}
	return activity.StuckActor{Kind: activity.ActorPerson, Label: new(ask.person), Login: new(ask.person),
		Basis: new(basis)}
}

func reviewWait(row issueRow) (activity.StuckWait, activity.StuckActor) {
	wait := waitSince(row.reviewAt, "When the issue entered review.",
		"The record that moved the issue into review is not in Dispatch's events.")
	wait.Kind, wait.Label = activity.WaitReview, "Needs review"
	wait.Issue = new(row.key)
	return wait, activity.StuckActor{Kind: activity.ActorNone,
		Reason: new("Dispatch records no requested reviewer of an issue in review.")}
}

func agentWait(row issueRow, moved time.Time, threshold time.Time) (activity.StuckWait, activity.StuckActor) {
	wait := activity.StuckWait{Kind: activity.WaitAgent, Label: agentStopped}
	switch {
	case row.holderAt == nil:
		wait.Since, wait.SinceBasis = new(moved), new("The issue's last movement.")
		wait.Reason = new(agentSilent)
	default:
		wait.Since, wait.SinceBasis = row.holderAt, new("The session's newest Dispatch record.")
		if row.holderAt.After(threshold) {
			wait.Label = agentElsewhere
		}
	}
	if !row.hidden {
		wait.Session = row.holderID
	}
	return wait, row.actor()
}

func unclaimedWait(row issueRow) (activity.StuckWait, activity.StuckActor) {
	wait := waitSince(row.claimAt, "When the last claim was released.",
		"The record that released the claim is not in Dispatch's events.")
	wait.Kind, wait.Label = activity.WaitUnclaimed, "Not claimed"
	wait.Issue = new(row.key)
	return wait, row.actor()
}

func noWait(row issueRow) (activity.StuckWait, activity.StuckActor) {
	return activity.StuckWait{Kind: activity.WaitNone, Label: "No known wait",
		SinceUnknown: activity.NewUnknown(activity.ReasonNotRecorded, "The record does not give a wait start."),
		Reason:       new("The issue records do not establish a current wait."),
	}, row.actor()
}

func (r issueRow) waitsOn(blocker *blockerRow, ask *askRow, moved, threshold time.Time) (activity.StuckWait, activity.StuckActor) {
	switch {
	case blocker != nil:
		return blockerWait(r, *blocker)
	case ask != nil:
		return askWait(r, *ask)
	case r.status == "needs_review":
		return reviewWait(r)
	case r.holderKind != nil && *r.holderKind == "session":
		return agentWait(r, moved, threshold)
	case r.claimType != nil && *r.claimType == "issue.released":
		return unclaimedWait(r)
	}
	return noWait(r)
}

func (r issueRow) movedReason(pull Move) *string {
	parts := []string{}
	if pull.Reason != nil {
		parts = append(parts, *pull.Reason)
	}
	if r.holderKind != nil && *r.holderKind == "session" {
		held := "A transcript step of the session that holds the claim may be missing."
		if !r.hidden {
			held = "A transcript step of session " + *r.holderID + ", which holds the claim, may be missing."
		}
		parts = append(parts, held+" "+transcriptUnread)
	}
	if len(parts) == 0 {
		return nil
	}
	return new(strings.Join(parts, " "))
}

// readIssues answers the issues of the scope, each with its own line when the issue is stuck.
// moves holds the newest record that moved a pull request credited to each issue, which moves
// that issue too. It adds to facts what the records cannot give about the whole list.
func readIssues(ctx context.Context, read activity.Read, cut time.Time, moves map[string]Move, facts *pageFacts) ([]issueFacts, error) {
	if len(read.Scope.Issues) == 0 {
		return []issueFacts{}, nil
	}
	rows, err := readIssueRows(ctx, read, cut)
	if err != nil {
		return nil, err
	}
	threshold := cut.Add(-activity.StuckInactivity)
	stuck, unrecorded := []issueRow{}, 0
	for _, row := range rows {
		switch move, dated := row.move(moves[row.key]); {
		case !row.recorded && row.presentAt != nil && row.presentAt.After(cut):
		case !row.recorded || !dated:
			unrecorded++
		case row.closedAt == nil && !move.At.After(threshold):
			stuck = append(stuck, row)
		}
	}
	if unrecorded > 0 {
		facts.mayMiss(activity.ReasonNotRecorded, unrecordedWords(unrecorded))
	}
	blockers, asks := map[string]blockerRow{}, map[string]askRow{}
	if len(stuck) > 0 {
		if blockers, err = readBlockers(ctx, read, cut); err != nil {
			return nil, err
		}
		if asks, err = readAsks(ctx, read, cut); err != nil {
			return nil, err
		}
	}
	lines := map[string]*activity.StuckLine{}
	for _, row := range stuck {
		move, _ := row.move(moves[row.key])
		var blocker *blockerRow
		var ask *askRow
		if found, held := blockers[row.key]; held {
			blocker = &found
		}
		if found, held := asks[row.key]; held {
			ask = &found
		}
		wait, actor := row.waitsOn(blocker, ask, move.At, threshold)
		if row.holderKind != nil && *row.holderKind == "session" {
			facts.note(transcriptNote)
		}
		line := &activity.StuckLine{LastMovedAt: move.At, LastMovedBy: move.By,
			LastMovedReason: row.movedReason(moves[row.key]), WaitsOn: wait, NextActor: actor}
		if blocker != nil {
			line.BlockedBy = new(blocker.target)
		}
		lines[row.key] = line
	}
	found := make([]issueFacts, 0, len(rows))
	for _, row := range rows {
		if !row.recorded {
			continue
		}
		found = append(found, issueFacts{Key: row.key, Title: row.title, State: row.status,
			Parent: row.parent, Line: lines[row.key]})
	}
	return found, nil
}

func unrecordedWords(count int) string {
	if count == 1 {
		return "1 issue with no Dispatch record"
	}
	return fmt.Sprintf("%d issues with no Dispatch record", count)
}

func askLabel(question string) string {
	words := []rune(strings.Join(strings.Fields(question), " "))
	if len(words) > askLabelRunes {
		words = append([]rune(strings.TrimRight(string(words[:askLabelRunes-1]), " ")), '…')
	}
	return "Answer to: " + string(words)
}
