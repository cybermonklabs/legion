package activityexperiment

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/eventstoreaccess"
	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// TelemetryStore is the ExperimentStore that reads events.activity_experiment_hours_public through
// the deployment's telemetry reader, or nil when the deployment sets none.
func TelemetryStore(reader *telemetry.Reader) activity.ExperimentStore {
	if reader == nil {
		return nil
	}
	return telemetryStore{reader: reader}
}

type telemetryStore struct{ reader *telemetry.Reader }

func milli(ms int64) time.Time { return time.UnixMilli(ms).UTC() }

var readLimitCodes = []int{158, 159, 241, 307, 396}

func (telemetryStore) IsReadLimit(err error) bool {
	for _, code := range readLimitCodes {
		if eventstoreaccess.IsCode(err, code) {
			return true
		}
	}
	return false
}

func (s telemetryStore) ExperimentHours(ctx context.Context, scope activity.Scope, experiment string, issues []string,
	window activity.Window) (activity.ExperimentHours, error) {
	read, err := s.reader.ActivityExperimentHours(ctx, telemetry.Scope{Project: scope.Project, Visible: scope.Visible},
		experiment, issues, window.From, window.To)
	if err != nil {
		return activity.ExperimentHours{}, err
	}
	out := activity.ExperimentHours{ExperimentVisible: read.ExperimentVisible,
		Rows: make([]activity.ExperimentHour, len(read.Rows))}
	if read.DataFromMs != nil {
		out.DataFrom = new(milli(*read.DataFromMs))
	}
	if read.DataToMs != nil {
		out.DataTo = new(milli(*read.DataToMs))
	}
	for i, row := range read.Rows {
		hour := activity.ExperimentHour{Host: row.Host, SessionID: row.SessionID, WorkerRole: row.WorkerRole,
			AgentName: row.AgentName, ParentSession: row.ParentSession, RootSession: row.RootSession, Hour: milli(row.HourMs)}
		for _, run := range row.Runs {
			hour.Runs = append(hour.Runs, activity.ExperimentRun{State: run.State, Start: milli(run.StartMs), End: milli(run.EndMs)})
		}
		for _, action := range row.Actions {
			hour.Actions = append(hour.Actions, activity.ExperimentAction{Class: action.Class, Start: milli(action.StartMs),
				End: milli(action.EndMs), Begins: action.Begins})
		}
		for _, cost := range row.Costs {
			hour.Calls = append(hour.Calls, activity.ExperimentCall{At: milli(cost.AtMs), USD: cost.USD, Unpriced: cost.Unpriced})
		}
		out.Rows[i] = hour
	}
	return out, nil
}
