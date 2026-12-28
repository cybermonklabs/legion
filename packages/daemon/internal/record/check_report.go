package record

import (
	"cmp"
	"slices"
)

// CheckRunReport is a settlement's run-level view: each current or unresolved check run by its own id, for CI notices.
// Ordering and workflow decisions read the name-level AttemptRun fence, never this.
type CheckRunReport struct {
	Head       string `json:"head"`
	Generation int64  `json:"generation"`
	Snapshot   string `json:"snapshot"`
	// Unknown says the settlement carried no readable run details, so no run-level result, a pass included, is known.
	// A settlement whose details are readable but leave out a run the daemon holds is not unknown: Details keeps
	// that run, unresolved.
	Unknown bool             `json:"unknown,omitempty"`
	Details []CheckRunDetail `json:"details,omitempty"`
	// Hidden are, in a settlement's own report, the finished runs that its check_runs_by_app names. In an accepted report
	// they are the runs of the head that an unknown one keeps, unresolved, for the next readable one; a readable one keeps
	// in Details each that it does not account for. They are no result: CurrentReport is nil beside them, nothing counts
	// them, and a notice names a failed or cancelled one only in place of a replaced run of its name.
	Hidden []CheckRunDetail `json:"hidden,omitempty"`
	// Superseded are the ids the listener says its rules replaced. A run the daemon holds ends by one of them, or by a
	// settlement that lists it, and by nothing else.
	Superseded []int64 `json:"superseded,omitempty"`
	// NamedOnly are the failed and cancelled checks reported with no run id, which no listed run can account for.
	NamedOnly []NamedOutcome `json:"named_only,omitempty"`
}

// NamedOutcome is a check known by its name and outcome alone.
type NamedOutcome struct {
	Name       string        `json:"name"`
	Conclusion RunConclusion `json:"conclusion"`
}

func (o NamedOutcome) Compare(other NamedOutcome) int {
	return cmp.Or(cmp.Compare(o.Name, other.Name), cmp.Compare(o.Conclusion, other.Conclusion))
}

// Incomplete says the report holds a run or a name whose place in the current result no evidence settles.
func (r *CheckRunReport) Incomplete() bool {
	return len(r.NamedOnly) > 0 || slices.ContainsFunc(r.Details, func(run CheckRunDetail) bool { return run.Disposition == DispositionUnresolved })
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
	clone.Details, clone.Hidden = slices.Clone(r.Details), slices.Clone(r.Hidden)
	clone.Superseded, clone.NamedOnly = slices.Clone(r.Superseded), slices.Clone(r.NamedOnly)
	return &clone
}

func (r *CheckRunReport) Equal(other *CheckRunReport) bool {
	if r == nil || other == nil {
		return r == other
	}
	return r.Head == other.Head && r.Generation == other.Generation && r.Snapshot == other.Snapshot &&
		r.Unknown == other.Unknown && slices.Equal(r.Details, other.Details) && slices.Equal(r.Hidden, other.Hidden) &&
		slices.Equal(r.Superseded, other.Superseded) && slices.Equal(r.NamedOnly, other.NamedOnly)
}

// AcceptedReport is the run report of the settlement the fence stands at, or nil where there is none. The version match
// drops a report a build without this column left behind: it writes the fence without it.
func (p PullRequest) AcceptedReport() *CheckRunReport {
	r := p.Report
	if r == nil || r.Head != p.CheckedHead || r.Generation != p.Generation || r.Snapshot != p.Snapshot {
		return nil
	}
	return r
}

// CurrentReport is the accepted report where its run-level result is known, or nil.
func (p PullRequest) CurrentReport() *CheckRunReport {
	r := p.AcceptedReport()
	if r == nil || r.Unknown || len(r.Details) == 0 {
		return nil
	}
	return r
}
