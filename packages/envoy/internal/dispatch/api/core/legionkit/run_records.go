package legionkit

import (
	"cmp"
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// LaunchExecutionActor is the actor of an event that tells of a run. The daemon that runs it can be that
// of a private project, and the event does not name it.
var LaunchExecutionActor = model.Actor{Kind: "system", ID: "legion-launch-execution"}

// AppendRunRecords appends one step.recorded for each run of the issue that an attempt of a task holds and
// that its newest step.recorded does not show as it is now. Each transaction that can change such a run
// calls it once, after its last write of the run. One that changed no run appends nothing.
func AppendRunRecords(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue string, actor model.Actor) ([]model.Event, error) {
	recorded, err := newestRunRecords(ctx, tx, issue)
	if err != nil || len(recorded) == 0 {
		return nil, err
	}
	runs, err := workflowstore.IssuesRuns(ctx, tx, []string{issue}, nil)
	if err != nil {
		return nil, err
	}
	var appended []model.Event
	for _, run := range runs[issue] {
		before, attempted := recorded[run.ID]
		if !attempted {
			continue
		}
		record := runRecord(run)
		if record.Changed = changedRunFields(before, record); len(record.Changed) == 0 {
			continue
		}
		event, err := broker.Append(ctx, tx, model.StepRecorded.New(model.Event{}, actor, record))
		if err != nil {
			return nil, err
		}
		appended = append(appended, event)
	}
	return appended, nil
}

// NewestRunRecord is the SQL of the payload of the newest step.recorded of the run whose id the
// expression run gives as a text.
func NewestRunRecord(run string) string {
	return `(select recorded.payload from public.events recorded
		where recorded.type = '` + model.StepRecordedEventType + `' and recorded.payload ->> 'id' = ` + run + `
		order by recorded.id desc limit 1)`
}

func newestRunRecords(ctx context.Context, tx pgx.Tx, issue string) (map[string]model.StepRecordedEventPayload, error) {
	rows, err := tx.Query(ctx, `
		select a.id::text, coalesce(`+NewestRunRecord("a.id::text")+`, '{}'::jsonb)
		from public.workflow_task_attempts a
		where a.issue_key = $1 and `+workflowstore.AttemptStarted("a.issue_key", "a.id"), issue)
	if err != nil {
		return nil, fmt.Errorf("read the newest records of the runs of %s: %w", issue, err)
	}
	defer rows.Close()
	recorded := map[string]model.StepRecordedEventPayload{}
	for rows.Next() {
		var run string
		var newest model.StepRecordedEventPayload
		if err := rows.Scan(&run, &newest); err != nil {
			return nil, fmt.Errorf("read the newest records of the runs of %s: %w", issue, err)
		}
		recorded[run] = newest
	}
	return recorded, rows.Err()
}

func runRecord(run workflowstore.StepRead) model.StepRecordedEventPayload {
	record := model.StepRecordedEventPayload{StepRecord: run.Record(), AgentProject: new(runProject(run)), Returned: run.Returned}
	record.PlanDocument = nil
	return record
}

func runProject(run workflowstore.StepRead) string {
	project := cmp.Or(run.TeamProject, run.Project)
	if slices.ContainsFunc(run.MadeBy.WorkflowActor().Projects(), func(maker string) bool { return maker != project }) {
		return ""
	}
	return project
}

func changedRunFields(before, now model.StepRecordedEventPayload) []string {
	was, is := reflect.ValueOf(inUTC(before)), reflect.ValueOf(inUTC(now))
	var changed []string
	for _, field := range reflect.VisibleFields(was.Type()) {
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if field.Anonymous || name == "id" || name == "changed" ||
			reflect.DeepEqual(was.FieldByIndex(field.Index).Interface(), is.FieldByIndex(field.Index).Interface()) {
			continue
		}
		changed = append(changed, name)
	}
	return changed
}

func inUTC(record model.StepRecordedEventPayload) model.StepRecordedEventPayload {
	for _, at := range []**time.Time{&record.StartedAt, &record.EndedAt} {
		if *at != nil {
			*at = new((*at).UTC())
		}
	}
	return record
}
