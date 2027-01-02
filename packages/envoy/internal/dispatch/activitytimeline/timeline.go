// Package activitytimeline reads the Timeline of GET /api/v2/activity with view=timeline, the
// issue reads its rows open, and the detail of one session. The rows answer an issue of the
// viewer's scope with what Dispatch's own PostgreSQL proves of it, which is its state, its
// events and the steps of its pull requests, and what the transcript store's public views prove
// of the sessions that worked on it inside the window, which are their number, their time, their
// activity in each bucket and their compactions. Every figure that only the store gives is null
// beside an activity.Unknown that says why, never 0.
package activitytimeline

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

// Rows answers GET /api/v2/activity with by=issue and view=timeline: one row for each issue of
// the viewer's scope, ordered by the work its sessions did inside the window, highest first, then
// by key, with the page's totals and density beside them. views is nil where the deployment sets
// no telemetry reader: the rows then name the issues, their state and their marks, and every
// figure that only the store gives is null beside activity.ReasonNotConfigured.
func Rows(views RowViews) activity.IssueReader {
	return func(ctx context.Context, read activity.Read) (activity.Page[activity.IssueRow], error) {
		return readRows(ctx, views, read)
	}
}

type issueFacts struct {
	key         string
	title       string
	state       string
	parent      *string
	finished    bool
	finishedAt  *time.Time
	lastEventAt *time.Time
}

func readRows(ctx context.Context, views RowViews, read activity.Read) (activity.Page[activity.IssueRow], error) {
	window := read.Request.Window
	cut := read.Now
	page := activity.Page[activity.IssueRow]{
		Items: []activity.IssueRow{}, Limit: read.Request.Limit, Offset: read.Request.Offset, Window: window,
		Timeline: &activity.TimelinePage{
			ObservedAt: cut, Coverage: []activity.Coverage{}, BucketMs: activity.TimelineBucketMs(window),
			Buckets: bucketCount(window), Density: []activity.TimelineBucket{},
		},
	}
	issues, err := readIssueFacts(ctx, read)
	if err != nil {
		return page, err
	}
	page.Total = new(len(issues))
	f, telemetry, coverage, err := timelineFacts(ctx, views, read)
	if err != nil {
		return activity.Page[activity.IssueRow]{}, err
	}
	page.Telemetry = telemetry
	rows := make([]activity.IssueRow, 0, len(issues))
	efforts := map[string]int64{}
	for _, issue := range issues {
		row := activity.IssueRow{Key: issue.key, Title: issue.title, State: issue.state, Parent: issue.parent}
		measured := issueFigures(f, coverage, issue.key)
		efforts[issue.key] = measured.effort
		row.Timeline = timelineRow(issue, measured)
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b activity.IssueRow) int {
		switch {
		case efforts[a.Key] > efforts[b.Key]:
			return -1
		case efforts[a.Key] < efforts[b.Key]:
			return 1
		}
		return strings.Compare(a.Key, b.Key)
	})
	page.Timeline.Totals, page.Timeline.Density, page.Timeline.DensityUnknown, page.Timeline.Coverage =
		timelineTotals(f, coverage, len(issues))
	items := rows
	if read.Request.Offset < len(items) {
		items = items[read.Request.Offset:]
	} else {
		items = nil
	}
	if read.Request.Limit > 0 && len(items) > read.Request.Limit {
		items = items[:read.Request.Limit]
	}
	keys := make([]string, 0, len(items))
	for _, row := range items {
		keys = append(keys, row.Key)
	}
	marks, err := readMarks(ctx, read, f, keys, markSelection{})
	if err != nil {
		return page, err
	}
	for i := range items {
		items[i].Timeline.Marks = laneMarks(window, marks[items[i].Key])
		items[i].Timeline.Coverage = append(items[i].Timeline.Coverage, marksCoverage(f, cut)...)
	}
	page.Items = append(page.Items, items...)
	if err := recheckScope(ctx, read); err != nil {
		return activity.Page[activity.IssueRow]{}, err
	}
	return page, nil
}

// timelineFacts reads the store for the request: the facts at the cut, the state of the reads,
// and the reason every store figure is null where the reads gave none.
func timelineFacts(ctx context.Context, views RowViews, read activity.Read) (*facts, activity.Telemetry, *figures, error) {
	if views == nil || read.Store == nil {
		out := unknownFigures(activity.ReasonNotConfigured, "This deployment sets no telemetry reader, so the sessions of an issue are not read.")
		return nil, activity.Telemetry{State: activity.TelemetryNotConfigured}, &out, nil
	}
	reader := &storeReader{store: read.Store, views: views, scope: read.Scope, window: read.Request.Window, recheck: read.Recheck}
	f, err := storeFacts(ctx, reader, read.Now)
	if errors.Is(err, activity.ErrOutOfReach) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return nil, activity.Telemetry{}, nil, err
	}
	if err != nil {
		note := "A read of the transcript store failed, so the sessions of an issue are not read."
		out := unknownFigures(activity.ReasonStoreRefused, note)
		return nil, activity.Telemetry{State: activity.TelemetryFailed, Note: &note}, &out, nil
	}
	return f, activity.Telemetry{State: activity.TelemetryConfigured}, nil, nil
}

// issueFigures is the measures of one issue, or the same refusal for every issue when the store
// gave none.
func issueFigures(f *facts, refused *figures, key string) figures {
	if refused != nil {
		return *refused
	}
	return f.figuresOf(f.sessions(f.membersOfIssue(key)))
}

func timelineRow(issue issueFacts, measured figures) *activity.TimelineRow {
	return &activity.TimelineRow{
		Finished: issue.finished, FinishedAt: issue.finishedAt, LastEventAt: issue.lastEventAt,
		Agents: measured.agents, AgentsUnknown: measured.agentsU,
		Subagents: measured.subagents, SubagentsUnknown: measured.subagentsU,
		Sessions: measured.sessions, SessionsUnknown: measured.sessionsU,
		Compactions: measured.compactions, CompactionsUnknown: measured.compactionsU,
		ActiveMs: measured.activeMs, ActiveMsUnknown: measured.activeMsU,
		TimeByPart: measured.timeByPart, TimeByPartUnknown: measured.timeByPartU,
		TimeByState: measured.timeByState, TimeByStateUnknown: measured.timeByStateU,
		PartialWorkSessions: measured.partial, PartialWorkSessionsUnknown: measured.partialU,
		ActivityThrough: measured.through, ActivityThroughUnknown: measured.throughU,
		Activity: measured.activity, ActivityUnknown: measured.activityU,
		Marks: []activity.TimelineMark{}, Coverage: measured.coverage,
	}
}

// timelineTotals is the sum over every issue of the scope, the density of the whole scope, and
// the claim of each source the page read. A session tied to two issues of the scope counts once.
func timelineTotals(f *facts, refused *figures, issues int) (activity.TimelineTotals, []activity.TimelineBucket, *activity.Unknown, []activity.Coverage) {
	measured := refused
	if measured == nil {
		out := f.figuresOf(f.sessions(f.presentMembers()))
		measured = &out
	}
	totals := activity.TimelineTotals{
		Issues: issues, Sessions: measured.sessions, SessionsUnknown: measured.sessionsU,
		ActiveMs: measured.activeMs, ActiveMsUnknown: measured.activeMsU,
		TimeByPart: measured.timeByPart, TimeByPartUnknown: measured.timeByPartU,
		TimeByState: measured.timeByState, TimeByStateUnknown: measured.timeByStateU,
		PartialWorkSessions: measured.partial, PartialWorkSessionsUnknown: measured.partialU,
		ActivityThrough: measured.through, ActivityThroughUnknown: measured.throughU,
	}
	return totals, measured.activity, measured.activityU, measured.coverage
}

// bucketCount is how many buckets the window holds: the window divided by its bucket, rounded
// up, so that the last bucket holds the instants before the window's end.
func bucketCount(window activity.Window) int {
	span := window.To.Sub(window.From)
	bucket := time.Duration(activity.TimelineBucketMs(window)) * time.Millisecond
	return int((span + bucket - 1) / bucket)
}

// readIssueFacts reads what Dispatch proves of each issue of the scope: its title, state and
// parent, whether and when it finished, and its newest event inside the window.
func readIssueFacts(ctx context.Context, read activity.Read) ([]issueFacts, error) {
	if len(read.Scope.Issues) == 0 {
		return nil, nil
	}
	from, to := microBounds(read.Request.Window)
	rows, err := read.DB.Query(ctx, `
		select i.key, i.title, i.status,
			case when i.parent_key is not null and `+access.IssueProjectClause("i.parent_key", "$4")+` then i.parent_key end,
			(select max(e.created_at) from events e
				where e.issue_key = i.key and e.created_at >= $2 and e.created_at < $3) as last_event_at,
			coalesce((select max(e.created_at) from events e
				where e.issue_key = i.key and (e.type = 'issue.closed'
					or (e.payload -> 'changed' ? 'status' and e.payload ->> 'status' = 'done'))), i.closed_at) as finished_at
		from issues i
		where i.key = any($1)
		order by i.key collate "C"`, read.Scope.Issues, from, to, viewerArgument(read.Scope))
	if err != nil {
		return nil, err
	}
	issues, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (issueFacts, error) {
		var out issueFacts
		err := row.Scan(&out.key, &out.title, &out.state, &out.parent, &out.lastEventAt, &out.finishedAt)
		out.finished = out.state == issueStatusDone
		if !out.finished {
			out.finishedAt = nil
		}
		return out, err
	})
	if err != nil {
		return nil, err
	}
	for i := range issues {
		if issues[i].lastEventAt != nil && !read.Request.Window.Holds(*issues[i].lastEventAt) {
			issues[i].lastEventAt = nil
		}
	}
	return issues, nil
}

// issueStatusDone is the state of a finished issue, which a cancelled issue also carries.
const issueStatusDone = "done"

// microBounds is the window in the bounds a PostgreSQL timestamp takes: the store keeps
// microseconds and a window keeps nanoseconds, so both bounds round up to the next microsecond,
// which selects the same instants as the window's own Holds.
func microBounds(window activity.Window) (time.Time, time.Time) {
	return ceilMicro(window.From), ceilMicro(window.To)
}

func ceilMicro(at time.Time) time.Time {
	if rounded := at.Truncate(time.Microsecond); rounded.Equal(at) {
		return at
	}
	return at.Truncate(time.Microsecond).Add(time.Microsecond)
}

// recheckScope renews the viewer's access before the answer, and refuses the answer when an
// issue it was read from left the viewer's scope.
func recheckScope(ctx context.Context, read activity.Read) error {
	scope, err := read.Recheck(ctx)
	if err != nil {
		return err
	}
	for _, key := range read.Scope.Issues {
		if !slices.Contains(scope.Issues, key) {
			return activity.ErrOutOfReach
		}
	}
	return nil
}

// viewerArgument is the visibility of the viewer that a statement binds for the clauses of
// access. Read.DB runs as the tables' owner, so no row policy does it for the reader.
func viewerArgument(scope activity.Scope) []byte {
	return access.VisibilityArgument(scope.Viewer)
}
