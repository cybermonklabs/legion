package activity

// Page is the answer of GET /api/v2/activity: the rows of the requested page in the reader's
// order, Total over every row of the scope before paging, or null beside TotalUnknown when the
// rows may be incomplete, the request's Limit, Offset and Window, and Telemetry, the state of the
// store reads the answer made. Items is empty, not null, when no row is selected. Stuck, Timeline,
// Hours and Experiment hold the facts of the whole page that only their own reader states: a
// fact that every row would else repeat. Each is nil for every other reader and left out of their
// answers.
type Page[T any] struct {
	Items        []T             `json:"items" nullable:"false"`
	Total        *int            `json:"total"`
	TotalUnknown *Unknown        `json:"total_unknown"`
	Limit        int             `json:"limit"`
	Offset       int             `json:"offset"`
	Window       Window          `json:"window"`
	Telemetry    Telemetry       `json:"telemetry"`
	Stuck        *StuckPage      `json:"stuck,omitempty"`
	Timeline     *TimelinePage   `json:"timeline,omitempty"`
	Hours        *HoursPage      `json:"hours,omitempty"`
	Experiment   *ExperimentPage `json:"experiment,omitempty"`
}

// Telemetry is the state of the store reads an answer made: TelemetryConfigured when the store
// answered or no store read was needed, TelemetryNotConfigured when the deployment sets no
// telemetry reader, and TelemetryFailed when a read failed. Note says why beside the last two,
// and is null or a notice beside the first.
type Telemetry struct {
	State string  `json:"state" enum:"configured,not_configured,failed"`
	Note  *string `json:"note"`
}

const (
	// TelemetryConfigured is the Telemetry state of an answer whose store reads succeeded.
	TelemetryConfigured = "configured"
	// TelemetryNotConfigured is the Telemetry state when the deployment sets no telemetry reader.
	TelemetryNotConfigured = "not_configured"
	// TelemetryFailed is the Telemetry state when a store read failed.
	TelemetryFailed = "failed"
)

// IssueRow is one row of GET /api/v2/activity: with by=issue an issue of the scope, with its key,
// title, Dispatch state and parent, and the part that the reader of the request adds: Stuck with
// state=stuck, Timeline with view=timeline, Hours with view=hours. With by=experiment it is an
// experiment of the project: Key is its label, Title its ID, no State and Parent null, and
// Experiment holds the rest. The other parts are left out of the row.
type IssueRow struct {
	Key        string         `json:"key"`
	Title      string         `json:"title"`
	State      string         `json:"state,omitempty" closedset:"issue_status"`
	Parent     *string        `json:"parent"`
	Stuck      *StuckRow      `json:"stuck,omitempty"`
	Timeline   *TimelineRow   `json:"timeline,omitempty"`
	Hours      *HoursRow      `json:"hours,omitempty"`
	Experiment *ExperimentRow `json:"experiment,omitempty"`
}
