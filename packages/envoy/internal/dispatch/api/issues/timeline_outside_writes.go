package issues

import (
	"cmp"
	"context"
	"encoding/json"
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
	Writes    int       `json:"writes" description:"The span's writes; the events that one request appends are one write."`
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

// A write that names a second issue is left out where the reader does not see that issue's
// project, as the issue's event log leaves it out.
var timelineSecondIssueTypes = slices.DeleteFunc(slices.Clone(timelineWriteTypes), func(kind string) bool {
	return contracts.DispatchSecondIssueField(kind) == ""
})

// The read starts from each pair of an issue and a session that wrote on it (issue_sessions), so
// it reads the events of the pairs it keeps and no other session's, through the index
// events_issue_session_times. A write on one of an issue's documents is an event of the issue too.
// Legion's daemon writes as a session under the name that the broker keeps for it alone.
// The actor comes back where it names a project or an acting session, the only actors whose
// event a feed can show as Dispatch's (core.EventActorHidden). An event has one owner, so an
// issue's event has no project of its own and the feed takes its issue's.
var timelineOutsideWritesSQL = `/* timeline outside writes */
	with pairs as materialized (
		select s.issue_key, s.session_id, i.project_key, coalesce(t.title, '') as title
		from issue_sessions s
		join issues i on i.key = s.issue_key
		left join session_titles t on t.session_id = s.session_id
		where s.issue_key = any($1::text[]) and s.session_id <> '' and not starts_with(s.session_id, $6)
		  and s.session_id <> all($5::text[])
		  and not exists (select from issue_role_session_holders h where h.issue_key = any($1::text[]) and h.session = s.session_id))
	select p.issue_key, p.session_id, e.created_at, p.title, e.type, p.project_key,
	       case when e.actor ?| array['project', 'act'] then e.actor end
	from pairs p
	cross join lateral (
		select e.created_at, e.type, e.payload, e.actor from events e
		where e.issue_key = p.issue_key and e.actor->>'kind' = 'session' and e.actor->>'id' = p.session_id
		offset 0) e
	where e.type <> all($2::text[])
	  and (e.type <> all($3::text[]) or $4::text[] is null
	       or ` + access.KeyProjectSQL(`coalesce(e.payload->>'`+contracts.DispatchChildKeyField+`', e.payload->>'issue')`) + ` = any($4::text[]))
	order by 1, 2, 3`

// readTimelineOutsideWrites leaves out a write whose actor the issue's event feed shows viewer as
// Dispatch's, so no span, count or title tells of it.
func readTimelineOutsideWrites(ctx context.Context, q store.Queryer, keys, visibleProjects, runSessions []string, viewer model.Viewer) ([]timelineOutsideWrite, error) {
	rows, err := q.Query(ctx, timelineOutsideWritesSQL, keys, timelineNoWriteTypes, timelineSecondIssueTypes, visibleProjects, runSessions,
		contracts.LegionDaemonSessionPrefix)
	if err != nil {
		return nil, fmt.Errorf("read the sessions' writes on the timeline's issues: %w", err)
	}
	hides := !access.SeesEveryRow(viewer)
	var writes []timelineOutsideWrite
	var write timelineOutsideWrite
	var kind, source string
	var actor []byte
	if _, err := pgx.ForEachRow(rows, []any{&write.issue, &write.session, &write.at, &write.title, &kind, &source, &actor}, func() error {
		if hides && actor != nil {
			var named model.Actor
			if err := json.Unmarshal(actor, &named); err != nil {
				return fmt.Errorf("decode the actor of a write of %s on %s: %w", write.session, write.issue, err)
			}
			if core.EventActorHidden(kind, named, source, viewer) {
				return nil
			}
		}
		// An event's created_at is its transaction's now(): the events of one write come together here.
		if last := len(writes) - 1; last >= 0 && writes[last].issue == write.issue && writes[last].session == write.session &&
			writes[last].at.Equal(write.at) {
			return nil
		}
		writes = append(writes, write)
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
		if writes, err = readTimelineOutsideWrites(ctx, q, keys, core.SeenProjects(ctx, nil), answer.runSessions(runs), viewer); err != nil {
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
	// A title shows a session as Legion's only to a reader who sees the session: another reader's
	// event feed is the same whatever the title, and so is the timeline.
	writes = slices.DeleteFunc(writes, func(write timelineOutsideWrite) bool {
		_, legions := legion.ParseSessionTitle(write.title)
		return legions && seen[write.session]
	})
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
			child.OutsideWrites, child.OmittedOutsideWrites = newestOutsideWrites(spans[child.Key], timelineOutsideWriteLimit)
			continue
		}
		for _, span := range spans[child.Key] {
			folded = append(folded, timelineFoldedOutsideWrites{SessionID: span.SessionID, From: span.From, To: span.To})
		}
	}
	slices.SortFunc(folded, func(a, b timelineFoldedOutsideWrites) int {
		return cmp.Or(a.From.Compare(b.From), a.To.Compare(b.To), cmp.Compare(a.SessionID, b.SessionID))
	})
	omitted := max(len(folded)-timelineFoldedOutsideWriteLimit, 0)
	answer.OmittedFoldedOutsideWrites = &omitted
	answer.FoldedOutsideWrites = append([]timelineFoldedOutsideWrites{}, folded[omitted:]...)
}

func newestOutsideWrites(spans []timelineOutsideWrites, limit int) ([]timelineOutsideWrites, *int) {
	slices.SortFunc(spans, func(a, b timelineOutsideWrites) int {
		return cmp.Or(a.From.Compare(b.From), a.To.Compare(b.To), cmp.Compare(a.SessionID, b.SessionID))
	})
	omitted := max(len(spans)-limit, 0)
	return append([]timelineOutsideWrites{}, spans[omitted:]...), &omitted
}
