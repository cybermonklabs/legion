package activityhours

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// TelemetryStore is the HoursStore that reads events.activity_issue_hours_public through the
// deployment's telemetry reader, or nil when the deployment sets none.
func TelemetryStore(reader *telemetry.Reader) activity.HoursStore {
	if reader == nil {
		return nil
	}
	return telemetryStore{reader: reader}
}

type telemetryStore struct{ reader *telemetry.Reader }

func (s telemetryStore) IssueHours(ctx context.Context, scope activity.Scope, issues []string, window activity.Window) ([]activity.IssueHour, error) {
	rows, err := s.reader.ActivityIssueHours(ctx, telemetry.Scope{Project: scope.Project, Visible: scope.Visible}, issues,
		window.From, window.To)
	if err != nil {
		return nil, err
	}
	hours := make([]activity.IssueHour, len(rows))
	for i, row := range rows {
		states := make(map[string]int64, len(row.StateNames))
		for j, name := range row.StateNames {
			if row.StateMs[j] > uint64(time.Hour.Milliseconds()) {
				return nil, fmt.Errorf("the store gives session %s %d ms of %s in one hour", row.SessionID, row.StateMs[j], name)
			}
			states[name] += int64(row.StateMs[j])
		}
		hours[i] = activity.IssueHour{IssueKey: row.IssueKey, SessionID: row.SessionID, WorkerRole: row.WorkerRole,
			AgentName: row.Role, Hour: time.UnixMilli(row.HourMs).UTC(), States: states, PublishedAt: row.PublishedAt}
	}
	return hours, nil
}
