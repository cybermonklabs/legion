package activityoverview

import (
	"context"
	"fmt"
	"time"
)

// Finished counts an issue when its latest status transition through the cut reached done
// during the period. A reopen in that same period cancels the completion.
type Finished struct{ Tables *Tables }

const finishedInPeriod = `
	select i.key, i.title, e.created_at
	from activity_overview_issue a
	join issues i on i.key = a.issue_key
	join lateral (
		select e.created_at, e.payload->>'status' as status
		from events e
		where e.issue_key = i.key and e.type in ('issue.closed', 'issue.updated')
			and (e.payload->'changed') ? 'status'
			and e.created_at > $2 and e.created_at <= $3
		order by e.seq desc limit 1
	) e on true
	where a.project_key = $1 and a.filed_at < $3 and e.status = 'done'
		-- the caller's access, inside the selection and before anything counts these rows
		and ($4::boolean or a.project_key = any($5::text[]))
	order by e.created_at desc, i.key`

// InPeriod is what reached done between the checkpoint and the cut, with the rows the Done list
// shows. A caller that reads nothing of the project receives nothing, as every other read here.
func (f *Finished) InPeriod(ctx context.Context, selection Selection) (int, []DoneIssue, error) {
	ctx, cancel := context.WithTimeout(ctx, passTimeout)
	defer cancel()
	all, sees := selection.sees()
	rows, err := f.Tables.queryer().Query(ctx, finishedInPeriod,
		selection.Project, selection.Checkpoint, selection.To, all, sees)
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
