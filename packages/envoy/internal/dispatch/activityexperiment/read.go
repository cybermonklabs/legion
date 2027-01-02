// Package activityexperiment answers GET /api/v2/activity with by=experiment: the experiments of a
// project, each marked on its issues by the label experiment:<id>, and with include=numbers what
// each delivered in the window, what it cost, and how its agent time splits, with the comparison of
// two selections that the request names.
//
// The issues, their labels and the pull requests credited to them come from Dispatch's own
// PostgreSQL; the agent time, the tool calls and the model calls come from the store's hour rows
// of the experiment's span sessions (activity.ExperimentStore), read once for each experiment over
// the window, with the scope checked again between reads. The parts of the agent time are the
// framework's groups of the span states: work is model and tool_work; waiting is message_wait,
// parked and poll_loop; stalled, interrupted, and outside_classifier (no_spans) are one state
// each; unknown is every other state; and the CI, merge queue and person waits are null, because
// no record the reader may read gives them. A figure of the store is null beside its reason when
// the deployment sets no telemetry reader, the project is private, the store refuses the read or
// gives rows it cannot hold, the store left out a session the viewer may not see (so no figure is
// a total), or the window starts before the store's span rows are complete; never 0. The grader's counts are always null: Dispatch reads no grader count of an experiment.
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
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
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

const pullsStatement = `
select h.state, h.merged_at from pull_request_heads h
where h.issue_key = any($1::text[]) and ` + delivery.HeadWinsItsSpellings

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
		sources, err := readSources(ctx, read, numbers)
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

func readSources(ctx context.Context, read activity.Read, numbers bool) ([]labelled, error) {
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
		if numbers {
			rows, err := read.DB.Query(ctx, pullsStatement, keys)
			if err != nil {
				return nil, fmt.Errorf("read the pull requests of label %s: %w", label, err)
			}
			if s.pulls, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (pull, error) {
				var p pull
				err := row.Scan(&p.state, &p.mergedAt)
				return p, err
			}); err != nil {
				return nil, fmt.Errorf("read the pull requests of label %s: %w", label, err)
			}
		}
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
		if _, err := read.Recheck(ctx); err != nil {
			return telemetry, err
		}
		hours, err := store.ExperimentHours(ctx, read.Scope, sources[i].id, sources[i].issueKeys, read.Request.Window)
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
			if found == nil {
				found = []activity.ExperimentGrade{}
			}
			s.grades = found
		case ctx.Err() != nil:
			return errors.Join(ctx.Err(), err)
		case errors.Is(err, mlflowgrades.RunMissing):
			s.gradesUnknown = new(noGradeRun)
		case errors.Is(err, mlflowgrades.RunAmbiguous):
			s.gradesUnknown = new(gradeRuns)
		default:
			s.gradesUnknown = new(gradesFailed)
		}
	}
	return nil
}

func checkRows(rows []activity.ExperimentHour) error {
	type key struct {
		host, id string
		hour     time.Time
	}
	type who struct{ role, agent string }
	seen := map[key]bool{}
	named := map[[2]string]who{}
	for _, row := range rows {
		k := key{row.Host, row.SessionID, row.Hour}
		if seen[k] {
			return fmt.Errorf("the store gives session %s the hour %s twice", row.SessionID, stamp(row.Hour))
		}
		seen[k] = true
		w := who{row.WorkerRole, row.AgentName}
		if before, ok := named[[2]string{row.Host, row.SessionID}]; ok && before != w {
			return fmt.Errorf("the store gives session %s two roles", row.SessionID)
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
