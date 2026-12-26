package activityoverview

import (
	"context"
	"fmt"
	"time"
)

// Finished answers what reached done in the period, from the evidence Dispatch keeps of a status
// changing: an issue.updated event whose `changed` names the status and whose payload carries the
// status it moved to. That is the same evidence the priority reads use for a move into the
// backlog (priority_queries.go), and the index events_backlog_moves is built on its shape.
//
// Counting the issues that are done now and were filed before the cut is not this figure: it
// answers "done at all", not "done since the checkpoint", so a selection whose checkpoint is an
// hour ago reads every issue the project ever finished.
type Finished struct{ Tables *Tables }

// doneStatuses are the statuses the Overview reads as done for this card. closed_other statuses
// are a different card and are not completions.
var doneStatuses = []string{"done"}

// finishedInPeriod are the issues of the selection whose newest status change in the period moved
// them to done, newest first. The issue must also be done now: a status that moved to done and
// away again inside one period finished nothing by the cut.
const finishedInPeriod = `
	select i.key, i.title, e.created_at
	from activity_overview_issue a
	join issues i on i.key = a.issue_key
	join lateral (
		select e.created_at, e.payload->>'status' as status
		from events e
		where e.issue_key = i.key and e.type = 'issue.updated'
			and e.payload->'changed' @> '"status"'::jsonb
			and e.created_at > $2 and e.created_at <= $3
		order by e.seq desc limit 1
	) e on true
	where a.project_key = $1 and a.state = 'done' and e.status = any($4::text[])
		-- the caller's access, inside the selection and before anything counts these rows
		and ($5::boolean or a.project_key = any($6::text[]))
	order by e.created_at desc, i.key`

// InPeriod is what reached done between the checkpoint and the cut, with the rows the Done list
// shows. A caller that reads nothing of the project receives nothing, as every other read here.
func (f *Finished) InPeriod(ctx context.Context, selection Selection) (int, []DoneIssue, error) {
	ctx, cancel := context.WithTimeout(ctx, passTimeout)
	defer cancel()
	all, sees := selection.sees()
	rows, err := f.Tables.queryer().Query(ctx, finishedInPeriod,
		selection.Project, selection.Checkpoint, selection.To, doneStatuses, all, sees)
	if err != nil {
		return 0, nil, fmt.Errorf("read what reached done since the checkpoint: %w", err)
	}
	defer rows.Close()
	finished := []DoneIssue{}
	for rows.Next() {
		var row DoneIssue
		var at time.Time
		if err := rows.Scan(&row.Key, &row.Title, &at); err != nil {
			return 0, nil, fmt.Errorf("read an issue that reached done: %w", err)
		}
		row.Href = issueHref(row.Key)
		row.Done = true
		finished = append(finished, row)
	}
	if err := rows.Err(); err != nil {
		return 0, nil, fmt.Errorf("read what reached done since the checkpoint: %w", err)
	}
	return len(finished), finished, nil
}
