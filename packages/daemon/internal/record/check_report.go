package record

import "slices"

// CheckRunReport is a settlement's run-level view: each current or unresolved check run by its own id, for CI notices.
// Ordering and workflow decisions read the name-level AttemptRun fence, never this.
type CheckRunReport struct {
	Head       string `json:"head"`
	Generation int64  `json:"generation"`
	Snapshot   string `json:"snapshot"`
	// Unknown says the settlement carried no readable run details, so no run-level result, a pass included, is known.
	Unknown bool             `json:"unknown,omitempty"`
	Details []CheckRunDetail `json:"details,omitempty"`
}

// CheckRunDetail is one run of a settlement's check_run_details, as the listener reported it.
type CheckRunDetail struct {
	Name          string              `json:"name"`
	ID            int64               `json:"id"`
	Status        string              `json:"status"`
	Conclusion    string              `json:"conclusion"`
	Group         CheckRunGroup       `json:"group"`
	Disposition   CheckRunDisposition `json:"disposition"`
	AppID         int64               `json:"app_id,omitempty"`
	CheckSuiteID  string              `json:"check_suite_id,omitempty"`
	URL           string              `json:"url,omitempty"`
	Workflow      string              `json:"workflow,omitempty"`
	WorkflowPath  string              `json:"workflow_path,omitempty"`
	WorkflowRunID string              `json:"workflow_run_id,omitempty"`
	WorkflowEvent string              `json:"workflow_event,omitempty"`
	RunAttempt    int64               `json:"run_attempt,omitempty"`
}

type CheckRunGroup string

const (
	GroupPassed    CheckRunGroup = "passed"
	GroupFailed    CheckRunGroup = "failed"
	GroupCancelled CheckRunGroup = "cancelled"
	GroupSkipped   CheckRunGroup = "skipped"
	GroupQueued    CheckRunGroup = "queued"
	GroupRunning   CheckRunGroup = "running"
)

type CheckRunDisposition string

const (
	DispositionCurrent CheckRunDisposition = "current"
	// DispositionUnresolved is a run whose membership in the current attempts the listener could not establish.
	DispositionUnresolved CheckRunDisposition = "unresolved"
)

func (r *CheckRunReport) Clone() *CheckRunReport {
	if r == nil {
		return nil
	}
	clone := *r
	clone.Details = slices.Clone(r.Details)
	return &clone
}

func (r *CheckRunReport) Equal(other *CheckRunReport) bool {
	if r == nil || other == nil {
		return r == other
	}
	return r.Head == other.Head && r.Generation == other.Generation && r.Snapshot == other.Snapshot &&
		r.Unknown == other.Unknown && slices.Equal(r.Details, other.Details)
}

// CurrentReport is the readable run report of the settlement the fence stands at, or nil where the run-level result is
// unknown. The version match drops a report a build without this column left behind: it writes the fence without it.
func (p PullRequest) CurrentReport() *CheckRunReport {
	r := p.Report
	if r == nil || r.Unknown || len(r.Details) == 0 || r.Head != p.CheckedHead || r.Generation != p.Generation || r.Snapshot != p.Snapshot {
		return nil
	}
	return r
}
