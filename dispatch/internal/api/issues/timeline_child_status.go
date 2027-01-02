package issues

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/asof"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

type timelineChildStatusSpan struct {
	Status    string     `json:"status" enum:"in_progress,testing,needs_review"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at" required:"true"`
}

var timelineChildStatusMarks = `/* timeline child status marks */
	select child.issue_key, mark.seq, mark.created_at, mark.status
	from unnest($1::text[]) child(issue_key)
	cross join lateral (
		select e.seq, e.created_at, e.payload->>'status' as status
		from events e
		where e.issue_key = child.issue_key and e.type like 'issue.%' and e.payload->>'status' is not null
			and e.type in ` + asof.IssueStateList() + `
		order by e.created_at, e.id offset 0
	) mark`

type timelineChildStatusMark struct {
	seq    int
	at     time.Time
	status string
}

func readTimelineChildSpans(ctx context.Context, q store.Queryer, children []timelineChildIssue) ([][]timelineChildStatusSpan, error) {
	keys := make([]string, len(children))
	index := make(map[string]int, len(children))
	marks := make([][]timelineChildStatusMark, len(children))
	for i, child := range children {
		keys[i] = child.Key
		index[child.Key] = i
	}
	rows, err := q.Query(ctx, timelineChildStatusMarks, keys)
	if err != nil {
		return nil, fmt.Errorf("read child status marks: %w", err)
	}
	var key string
	var mark timelineChildStatusMark
	_, err = pgx.ForEachRow(rows, []any{&key, &mark.seq, &mark.at, &mark.status}, func() error {
		i := index[key]
		marks[i] = append(marks[i], mark)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read child status mark rows: %w", err)
	}
	spans := make([][]timelineChildStatusSpan, len(children))
	for i, child := range children {
		spans[i] = foldTimelineChildSpans(marks[i], child.Status)
	}
	return spans, nil
}

func foldTimelineChildSpans(marks []timelineChildStatusMark, current string) []timelineChildStatusSpan {
	slices.SortFunc(marks, func(a, b timelineChildStatusMark) int { return cmp.Compare(a.seq, b.seq) })
	spans := []timelineChildStatusSpan{}
	var clock time.Time
	for _, mark := range marks {
		if mark.at.After(clock) {
			clock = mark.at
		}
		if n := len(spans); n > 0 && spans[n-1].EndedAt == nil {
			span := &spans[n-1]
			if span.Status == mark.status {
				continue
			}
			span.EndedAt = new(clock)
		}
		switch mark.status {
		case "in_progress", "testing", "needs_review":
			spans = append(spans, timelineChildStatusSpan{Status: mark.status, StartedAt: clock})
		}
	}
	if n := len(spans); n > 0 && spans[n-1].EndedAt == nil && spans[n-1].Status != current {
		spans = spans[:n-1]
	}
	return spans
}
