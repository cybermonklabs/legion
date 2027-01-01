package issues

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	timelineOutsideWriteGap         = 2 * time.Hour
	timelineOutsideWriteLimit       = 200
	timelineFoldedOutsideWriteLimit = 2000
)

type timelineOutsideWrites struct {
	SessionID string    `json:"session_id"`
	Title     *string   `json:"title" required:"true" description:"The session's title; null where Dispatch holds none or the reader may not see the session."`
	From      time.Time `json:"from" description:"The span's first write."`
	To        time.Time `json:"to" description:"The span's last write; equal to from for a single write."`
	Writes    int       `json:"writes"`
}

type timelineFoldedOutsideWrites struct {
	SessionID string    `json:"session_id"`
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
}

type timelineOutsideWrite struct {
	issue, session, title string
	at                    time.Time
}

// Derived events, Legion's own records and the controller's feed are no session's write; a
// delivery receipt tells what became of another's post.
var timelineNoWriteTypes = append([]string{"comment.anchor_refreshed", model.StepRecordedEventType,
	model.PlanRecordedEventType, model.CheckInReminded, model.ControllerFeedEventType}, contracts.DispatchReceiptEventTypes()...)

// An event that names a second issue is left out where the reader does not see that issue's
// project, as the issue's event log leaves it out.
var timelineSecondIssueTypes = append(contracts.DispatchChildEventTypes(), "result.recorded", "result.retracted")

const timelineSessionIDPattern = `'^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'`

// The read starts from each pair of an issue and a session that wrote on it (issue_sessions), so
// it reads the events of the pairs it keeps and no other session's. The inner read repeats the
// pattern of a session id, which the index events_issue_uuid_session_times requires to serve it.
// A write on one of an issue's documents is an event of the issue too.
var timelineOutsideWritesSQL = `/* timeline outside writes */
	with pairs as materialized (
		select s.issue_key, s.session_id, coalesce(t.title, '') as title
		from issue_sessions s
		left join session_titles t on t.session_id = s.session_id
		where s.issue_key = any($1::text[]) and s.session_id ~ ` + timelineSessionIDPattern + `
		  and s.session_id <> all($5::text[])
		  and not exists (select from issue_role_session_holders h where h.issue_key = any($1::text[]) and h.session = s.session_id))
	select p.issue_key, p.session_id, e.created_at, p.title
	from pairs p
	cross join lateral (
		select e.created_at, e.type, e.payload from events e
		where e.issue_key = p.issue_key and e.actor->>'kind' = 'session' and e.actor->>'id' = p.session_id
		  and e.actor->>'id' ~ ` + timelineSessionIDPattern + `
		offset 0) e
	where e.type <> all($2::text[])
	  and (e.type <> all($3::text[]) or $4::text[] is null
	       or ` + access.KeyProjectSQL(`coalesce(e.payload->>'`+contracts.DispatchChildKeyField+`', e.payload->>'issue')`) + ` = any($4::text[]))
	order by 1, 2, 3`

func readTimelineOutsideWrites(ctx context.Context, q store.Queryer, keys, visibleProjects, runSessions []string) ([]timelineOutsideWrite, error) {
	rows, err := q.Query(ctx, timelineOutsideWritesSQL, keys, timelineNoWriteTypes, timelineSecondIssueTypes, visibleProjects, runSessions)
	if err != nil {
		return nil, fmt.Errorf("read the sessions' writes on the timeline's issues: %w", err)
	}
	var writes []timelineOutsideWrite
	var write timelineOutsideWrite
	if _, err := pgx.ForEachRow(rows, []any{&write.issue, &write.session, &write.at, &write.title}, func() error {
		if _, legions := legion.ParseSessionTitle(write.title); !legions {
			writes = append(writes, write)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the sessions' writes on the timeline's issues: %w", err)
	}
	return writes, nil
}

func (answer *issueTimeline) readOutsideWrites(ctx context.Context, tx pgx.Tx, deadline time.Time, s *Server, viewer model.Viewer, runs map[string]FirstStepRecords) error {
	keys := []string{answer.IssueKey}
	for _, child := range answer.ChildIssues {
		keys = append(keys, child.Key)
	}
	var writes []timelineOutsideWrite
	var seen map[string]bool
	complete, err := answer.readOptionalTimeline(ctx, tx, deadline, func(q store.Queryer) error {
		var err error
		if writes, err = readTimelineOutsideWrites(ctx, q, keys, core.SeenProjects(ctx, nil), answer.runSessions(runs)); err != nil {
			return err
		}
		sessions := make([]string, 0, len(writes))
		for _, write := range writes {
			sessions = append(sessions, write.session)
		}
		slices.Sort(sessions)
		seen, err = s.ProjectVisibleSessions(ctx, q, slices.Compact(sessions), viewer)
		return err
	})
	if err != nil || !complete {
		return err
	}
	answer.setOutsideWrites(writes, seen)
	return nil
}

// runSessions lists the sessions and agents of the runs in the answer, which are Legion's. It is
// never nil: the read compares each session with all of them, and a comparison with a null list
// keeps no session.
func (answer *issueTimeline) runSessions(runs map[string]FirstStepRecords) []string {
	sessions := []string{}
	for _, task := range answer.Tasks {
		for _, run := range task.Runs {
			sessions = append(sessions, run.SessionID, run.Agent)
		}
	}
	for _, read := range runs {
		for _, step := range read.Records {
			sessions = append(sessions, step.Session, step.Agent)
		}
	}
	slices.Sort(sessions)
	return slices.DeleteFunc(slices.Compact(sessions), func(session string) bool { return session == "" })
}

// setOutsideWrites joins writes, which come in the order of issue, session and time, into spans.
func (answer *issueTimeline) setOutsideWrites(writes []timelineOutsideWrite, seen map[string]bool) {
	spans := map[string][]timelineOutsideWrites{}
	for start := 0; start < len(writes); {
		span := timelineOutsideWrites{SessionID: writes[start].session, From: writes[start].at, To: writes[start].at, Writes: 1}
		if seen[span.SessionID] && writes[start].title != "" {
			span.Title = &writes[start].title
		}
		end := start + 1
		for ; end < len(writes) && writes[end].issue == writes[start].issue && writes[end].session == span.SessionID &&
			writes[end].at.Sub(span.To) < timelineOutsideWriteGap; end++ {
			span.To = writes[end].at
			span.Writes++
		}
		spans[writes[start].issue] = append(spans[writes[start].issue], span)
		start = end
	}
	answer.OutsideWrites, answer.OmittedOutsideWrites = newestOutsideWrites(spans[answer.IssueKey], timelineOutsideWriteLimit)
	var folded []timelineFoldedOutsideWrites
	for i := range answer.ChildIssues {
		child := &answer.ChildIssues[i]
		if timelineChildStarted(*child) {
			var omitted int
			child.OutsideWrites, omitted = newestOutsideWrites(spans[child.Key], timelineOutsideWriteLimit)
			child.OmittedOutsideWrites = &omitted
			continue
		}
		for _, span := range spans[child.Key] {
			folded = append(folded, timelineFoldedOutsideWrites{SessionID: span.SessionID, From: span.From, To: span.To})
		}
	}
	slices.SortFunc(folded, func(a, b timelineFoldedOutsideWrites) int {
		return cmp.Or(a.From.Compare(b.From), a.To.Compare(b.To), cmp.Compare(a.SessionID, b.SessionID))
	})
	answer.OmittedFoldedOutsideWrites = max(len(folded)-timelineFoldedOutsideWriteLimit, 0)
	answer.FoldedOutsideWrites = append([]timelineFoldedOutsideWrites{}, folded[answer.OmittedFoldedOutsideWrites:]...)
}

func newestOutsideWrites(spans []timelineOutsideWrites, limit int) ([]timelineOutsideWrites, int) {
	slices.SortFunc(spans, func(a, b timelineOutsideWrites) int {
		return cmp.Or(a.From.Compare(b.From), a.To.Compare(b.To), cmp.Compare(a.SessionID, b.SessionID))
	})
	omitted := max(len(spans)-limit, 0)
	return append([]timelineOutsideWrites{}, spans[omitted:]...), omitted
}
