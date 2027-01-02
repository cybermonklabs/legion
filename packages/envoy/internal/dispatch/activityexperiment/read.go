// Package activityexperiment answers GET /api/v2/activity with by=experiment: the experiments of a
// project, each marked on its issues by the label experiment:<id>, and with include=numbers what
// each delivered in the window, what it cost, and how its agent time splits, with the comparison of
// two selections that the request names.
//
// The issues and their labels come from Dispatch's own PostgreSQL; the agent time, the tool calls
// and the model calls come from the store's hour rows of the experiment's span sessions
// (activity.ExperimentStore), read for each experiment over the window, with the scope checked
// again before each read. A read the store refuses for a read limit is made again as two reads of
// the window's halves, split on a whole hour, down to one hour and at most maxStoreReads reads for
// each experiment; the rows of all the reads are then checked together. The merged pull requests
// come only from the store's merge facts, which the reader does not read yet, so they are null
// beside the reason not_read. The parts of the agent time are the groups of activity.StateGroup:
// work is model and tool_work; waiting is message_wait, parked and poll_loop; stalled and
// interrupted are one state each; outside_classifier is outside_classifier and no_spans; unknown is
// every other state; and the CI, merge queue and person waits are null, because no record the
// reader may read gives them. The figures count the sessions that the store lists (coverage
// listed_sessions). A figure of the store is null beside its reason when the deployment sets no
// telemetry reader, the project is private, the store refuses the read or gives rows it cannot
// hold, the store lists no session of the experiment in the window, or the window starts before
// the store's span rows are complete; never 0. The cost is null when a model call in the window
// has no price. When the store's rows are complete only to a time before the window's end, the
// figures are as read and read_short gives that time. The grader's counts come from the
// experiment's own record in MLflow (activity.GradeStore), and are null beside their reason
// when the deployment names no grade source, the record is missing or ambiguous, or the store does
// not say that every run of the experiment is on issues the viewer may see.
//
// The comparison follows the framework: each selection is cut into four periods of equal length,
// the spread of a measure is the range of its values over the periods, and a difference is real
// only above the threshold of a calibration record that passes the held-out checks. No record holds
// a multiplier today, so every verdict is not_verifiable, beside the first reason that applies.
package activityexperiment

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/mlflowgrades"
)

// Reader is the reader of by=experiment over store and grades. A nil store is a deployment with no
// telemetry reader: every figure only the store gives is then null beside the reason
// not_configured. A nil grades is a deployment with no grade source: the grader's counts are then
// null beside the reason no_grader_data. The grades of an experiment are read only when the store
// says that every issue of its runs stands in a public project the viewer sees.
func Reader(store activity.ExperimentStore, grades activity.GradeStore) activity.IssueReader {
	return func(ctx context.Context, read activity.Read) (activity.Page[activity.IssueRow], error) {
		return readExperiments(ctx, read, store, grades)
	}
}

const labelsStatement = `
select l.label, count(distinct i.key)::int
from issues i cross join lateral unnest(i.labels) as l (label)
where i.key = any($1::text[]) and l.label ~ '^experiment:[a-z][a-z0-9-]{1,29}$'
group by l.label
order by l.label collate "C"`

const labelIssuesStatement = `
select i.key from issues i
where i.key = any($1::text[]) and $2 = any(i.labels)
order by i.key collate "C"`

func experimentRow(label string, issues int) activity.IssueRow {
	id := strings.TrimPrefix(label, activity.ExperimentLabelPrefix)
	return activity.IssueRow{Key: label, Title: id, Experiment: &activity.ExperimentRow{ID: id, Label: label, Issues: issues}}
}

func readExperiments(ctx context.Context, read activity.Read, store activity.ExperimentStore, grades activity.GradeStore) (activity.Page[activity.IssueRow], error) {
	request := read.Request
	answer := activity.Page[activity.IssueRow]{
		Limit:      request.Limit,
		Offset:     request.Offset,
		Window:     request.Window,
		Telemetry:  activity.Telemetry{State: activity.TelemetryConfigured},
		Experiment: &activity.ExperimentPage{Cut: read.Now},
	}
	var items []activity.IssueRow
	if len(request.Labels) == 0 {
		rows, err := read.DB.Query(ctx, labelsStatement, read.Scope.Issues)
		if err != nil {
			return answer, fmt.Errorf("read the experiment labels of project %s: %w", read.Scope.Project, err)
		}
		if items, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (activity.IssueRow, error) {
			var label string
			var issues int
			err := row.Scan(&label, &issues)
			return experimentRow(label, issues), err
		}); err != nil {
			return answer, fmt.Errorf("read the experiment labels of project %s: %w", read.Scope.Project, err)
		}
	} else {
		numbers := slices.Contains(request.Include, activity.IncludeNumbers)
		sources, err := readSources(ctx, read)
		if err != nil {
			return answer, err
		}
		if numbers {
			if answer.Telemetry, err = readHours(ctx, read, store, sources); err != nil {
				return answer, err
			}
			if err := readGrades(ctx, read, grades, sources); err != nil {
				return answer, err
			}
		}
		for _, s := range sources {
			row := experimentRow(activity.ExperimentLabelPrefix+s.id, s.issues)
			if numbers {
				row.Experiment.Numbers = new(s.numbers(request.Window))
			}
			items = append(items, row)
		}
		w := request.Window
		switch {
		case numbers && len(sources) == 2:
			answer.Experiment.Comparison = compare(formTwoSelections, sources[0].source, w, sources[1].source, w, nil)
		case numbers && request.ChangeAt != nil:
			at := *request.ChangeAt
			answer.Experiment.Comparison = compare(formBeforeAfter, sources[0].source, activity.Window{From: w.From, To: at},
				sources[0].source, activity.Window{From: at, To: w.To}, &at)
		}
	}
	if _, err := read.Recheck(ctx); err != nil {
		return answer, err
	}
	total := len(items)
	answer.Total = &total
	answer.Items = page(items, request.Limit, request.Offset)
	return answer, nil
}

type labelled struct {
	source
	issueKeys []string
}

func readSources(ctx context.Context, read activity.Read) ([]labelled, error) {
	var sources []labelled
	for _, label := range read.Request.Labels {
		rows, err := read.DB.Query(ctx, labelIssuesStatement, read.Scope.Issues, label)
		if err != nil {
			return nil, fmt.Errorf("read the issues of label %s: %w", label, err)
		}
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, fmt.Errorf("read the issues of label %s: %w", label, err)
		}
		if len(keys) == 0 {
			return nil, &activity.LabelNotFound{Label: label}
		}
		s := labelled{source: source{id: strings.TrimPrefix(label, activity.ExperimentLabelPrefix), issues: len(keys),
			cut: read.Now}, issueKeys: keys}
		sources = append(sources, s)
	}
	return sources, nil
}

func projectPrivate(ctx context.Context, read activity.Read) (bool, error) {
	rows, err := read.DB.Query(ctx, `select visibility = 'private' from projects where key = $1`, read.Scope.Project)
	if err != nil {
		return false, fmt.Errorf("read the visibility of project %s: %w", read.Scope.Project, err)
	}
	private, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[bool])
	if err != nil {
		return false, fmt.Errorf("read the visibility of project %s: %w", read.Scope.Project, err)
	}
	return private, nil
}

func readHours(ctx context.Context, read activity.Read, store activity.ExperimentStore, sources []labelled) (activity.Telemetry, error) {
	telemetry := activity.Telemetry{State: activity.TelemetryConfigured}
	var unknown *activity.Unknown
	if store == nil {
		note := "The deployment sets no telemetry reader, so no agent figure is known."
		telemetry = activity.Telemetry{State: activity.TelemetryNotConfigured, Note: &note}
		unknown = activity.NewUnknown(activity.ReasonNotConfigured, "the deployment sets no telemetry reader")
	} else if private, err := projectPrivate(ctx, read); err != nil {
		return telemetry, err
	} else if private {
		note := "The numbers show no agent figure, because the project is private."
		telemetry = activity.Telemetry{State: activity.TelemetryNotConfigured, Note: &note}
		unknown = activity.NewUnknown(reasonPrivateProject, "the store gives no agent figure of a private project")
	}
	for i := range sources {
		if unknown != nil {
			sources[i].unknown = unknown
			continue
		}
		reads := 0
		hours, err := readSplit(ctx, read, store, sources[i], read.Request.Window, &reads)
		var recheck *recheckError
		if errors.As(err, &recheck) {
			return telemetry, recheck.err
		}
		if err == nil {
			err = checkRows(hours.Rows)
		}
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return telemetry, errors.Join(ctxErr, err)
			}
			note := "The store refused the read of the hour rows: " + err.Error()
			telemetry = activity.Telemetry{State: activity.TelemetryFailed, Note: &note}
			sources[i].unknown = activity.NewUnknown(activity.ReasonStoreRefused, "the store refused the read of the hour rows")
			continue
		}
		sources[i].hours = hours
	}
	return telemetry, nil
}

func readGrades(ctx context.Context, read activity.Read, grades activity.GradeStore, sources []labelled) error {
	for i := range sources {
		s := &sources[i]
		switch {
		case grades == nil:
			continue
		case s.unknown != nil:
			s.gradesUnknown = s.unknown
			continue
		case !s.hours.ExperimentVisible:
			s.gradesUnknown = new(hiddenGrades)
			continue
		}
		if _, err := read.Recheck(ctx); err != nil {
			return err
		}
		found, err := grades.ExperimentGrades(ctx, s.id)
		switch {
		case err == nil:
			s.record = &found
		case ctx.Err() != nil:
			return errors.Join(ctx.Err(), err)
		case errors.Is(err, mlflowgrades.RunMissing):
			s.gradesUnknown = new(noGradeRun)
		case errors.Is(err, mlflowgrades.RunAmbiguous):
			s.gradesUnknown = new(gradeRuns)
		default:
			s.gradesUnknown = gradesFailed(err)
		}
	}
	return nil
}

// gradesFailed names the class of a failed grade read, which tells a refused identity from a slow
// source; err can name a host or an account, so the detail holds the class alone.
func gradesFailed(err error) *activity.Unknown {
	detail := "the grade source gave an answer the reader refuses, or could not be reached"
	var status *mlflowgrades.Status
	switch {
	case errors.Is(err, mlflowgrades.NoToken):
		detail = "the reader got no identity token for the grade source"
	case errors.Is(err, context.DeadlineExceeded):
		detail = "the grade source did not answer in time"
	case errors.As(err, &status):
		detail = fmt.Sprintf("the grade source answered HTTP %d", status.Code)
	}
	return &activity.Unknown{Reason: reasonGradesFailed, Detail: detail}
}

func checkRows(rows []activity.ExperimentHour) error {
	type key struct {
		host, id string
		hour     time.Time
	}
	type who struct{ role, agent, parent, root string }
	seen := map[key]bool{}
	named := map[[2]string]who{}
	for _, row := range rows {
		k := key{row.Host, row.SessionID, row.Hour}
		if seen[k] {
			return fmt.Errorf("the store gives session %s the hour %s twice", row.SessionID, stamp(row.Hour))
		}
		seen[k] = true
		w := who{row.WorkerRole, row.AgentName, row.ParentSession, row.RootSession}
		if before, ok := named[[2]string{row.Host, row.SessionID}]; ok && before != w {
			return fmt.Errorf("the store gives session %s two roles or two parents", row.SessionID)
		}
		named[[2]string{row.Host, row.SessionID}] = w
		end := row.Hour.Add(hour)
		inside := func(start, stop time.Time) bool {
			return !start.Before(row.Hour) && !stop.After(end) && !stop.Before(start)
		}
		for _, run := range row.Runs {
			if !inside(run.Start, run.End) {
				return fmt.Errorf("the store gives session %s a run outside its hour %s", row.SessionID, stamp(row.Hour))
			}
		}
		for _, action := range row.Actions {
			if !inside(action.Start, action.Start) || action.End.After(end) {
				return fmt.Errorf("the store gives session %s a tool call outside its hour %s", row.SessionID, stamp(row.Hour))
			}
		}
		for _, call := range row.Calls {
			if call.At.Before(row.Hour) || !call.At.Before(end) {
				return fmt.Errorf("the store gives session %s a model call outside its hour %s", row.SessionID, stamp(row.Hour))
			}
		}
	}
	return nil
}

func page(rows []activity.IssueRow, limit, offset int) []activity.IssueRow {
	if offset >= len(rows) {
		return []activity.IssueRow{}
	}
	rows = rows[offset:]
	if limit > 0 && limit < len(rows) {
		rows = rows[:limit]
	}
	return rows
}

const maxStoreReads = 15

type recheckError struct{ err error }

func (e *recheckError) Error() string { return e.err.Error() }

func readSplit(ctx context.Context, read activity.Read, store activity.ExperimentStore, s labelled, w activity.Window,
	reads *int) (activity.ExperimentHours, error) {
	scope, err := read.Recheck(ctx)
	if err != nil {
		return activity.ExperimentHours{}, &recheckError{err}
	}
	*reads++
	hours, err := store.ExperimentHours(ctx, scope, s.id, s.issueKeys, w)
	if err == nil || ctx.Err() != nil || !store.IsReadLimit(err) {
		return hours, err
	}
	mid := w.From.Add(w.To.Sub(w.From) / 2).Truncate(hour)
	if !mid.After(w.From) {
		mid = w.From.Truncate(hour).Add(hour)
	}
	if !mid.Before(w.To) || *reads+2 > maxStoreReads {
		return hours, err
	}
	first, err := readSplit(ctx, read, store, s, activity.Window{From: w.From, To: mid}, reads)
	if err != nil {
		return first, err
	}
	second, err := readSplit(ctx, read, store, s, activity.Window{From: mid, To: w.To}, reads)
	if err != nil {
		return second, err
	}
	return joinHours(first, second), nil
}

func joinHours(a, b activity.ExperimentHours) activity.ExperimentHours {
	out := activity.ExperimentHours{Rows: append(slices.Clip(a.Rows), b.Rows...),
		ExperimentVisible: a.ExperimentVisible && b.ExperimentVisible}
	if a.DataFrom != nil && b.DataFrom != nil {
		out.DataFrom = new(maxTime(*a.DataFrom, *b.DataFrom))
	}
	if a.DataTo != nil && b.DataTo != nil {
		out.DataTo = new(minTime(*a.DataTo, *b.DataTo))
	}
	return out
}
