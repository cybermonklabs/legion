package activityhours

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/eventstoreaccess"
	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// TelemetryStore is the HoursStore that reads events.activity_issue_hours_public through the
// deployment's telemetry reader, or nil when the deployment sets none. A read whose answer passes
// the store's limit on result rows or bytes (ClickHouse's exception 396) gives an error that wraps
// activity.ErrHoursTooLarge. A refusal for the bytes read (307) does not: most of those bytes are
// the same for every window, so a shorter read would be refused again.
func TelemetryStore(reader *telemetry.Reader) activity.HoursStore {
	if reader == nil {
		return nil
	}
	return telemetryStore{reader: reader}
}

var tooLargeCodes = []int{396}

type telemetryStore struct{ reader *telemetry.Reader }

func (s telemetryStore) ProjectHours(ctx context.Context, scope activity.Scope, window activity.Window) ([]activity.IssueHour, error) {
	rows, err := s.reader.ActivityProjectHours(ctx, telemetry.Scope{Project: scope.Project, Visible: scope.Visible},
		window.From, window.To)
	if err != nil {
		for _, code := range tooLargeCodes {
			if eventstoreaccess.IsCode(err, code) {
				return nil, fmt.Errorf("%w: %w", activity.ErrHoursTooLarge, err)
			}
		}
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
