package cistore

import "encoding/json"

const (
	dispositionCurrent    = "current"
	dispositionUnresolved = "unresolved"
)

// CheckRunDetail is one check run a settlement reports by its own id. Its disposition is "current",
// or "unresolved" where the record lacks the facts that say whether another run replaced it, as it
// does for every run while its run census is incomplete (holdsEveryRun). A fact the record does
// not hold is left out.
type CheckRunDetail struct {
	Name          string `json:"name"`
	ID            uint64 `json:"id"`
	Status        string `json:"status"`
	Conclusion    string `json:"conclusion,omitempty"`
	Group         string `json:"group"`
	Disposition   string `json:"disposition"`
	AppID         uint64 `json:"app_id,omitempty"`
	CheckSuiteID  string `json:"check_suite_id,omitempty"`
	URL           string `json:"url,omitempty"`
	Workflow      string `json:"workflow,omitempty"`
	WorkflowPath  string `json:"workflow_path,omitempty"`
	WorkflowRunID string `json:"workflow_run_id,omitempty"`
	WorkflowEvent string `json:"workflow_event,omitempty"`
	RunAttempt    int    `json:"run_attempt,omitempty"`
}

// RunCounts counts the runs of a settlement's CheckRunDetails: the current ones by result group,
// and the unresolved ones apart from every group.
type RunCounts struct {
	Passed     int `json:"passed"`
	Failed     int `json:"failed"`
	Cancelled  int `json:"cancelled"`
	Skipped    int `json:"skipped"`
	Running    int `json:"running"`
	Queued     int `json:"queued"`
	Unresolved int `json:"unresolved"`
}

func runDetails(st State, runs []projectedRun) []CheckRunDetail {
	details := make([]CheckRunDetail, 0, len(runs))
	for _, run := range runs {
		if run.CheckRunID == 0 {
			if st.holdsEveryRun() {
				return nil
			}
			continue
		}
		facts := st.SuiteFacts[run.SuiteID]
		disposition := dispositionCurrent
		if run.unresolved {
			disposition = dispositionUnresolved
		}
		details = append(details, CheckRunDetail{
			Name: run.Name, ID: uint64(run.CheckRunID), Status: run.Status, Conclusion: run.Conclusion,
			Group: classify(*run.Check).name(), Disposition: disposition,
			AppID: checkAppID(*run.Check), CheckSuiteID: run.SuiteID, URL: run.URL,
			Workflow: facts.Name, WorkflowPath: facts.Path, WorkflowRunID: facts.RunID, WorkflowEvent: facts.Event,
			RunAttempt: placedAttempt(st, run.Check),
		})
	}
	if len(details) == 0 {
		return nil
	}
	return details
}

func countsOf(details []CheckRunDetail) *RunCounts {
	if len(details) == 0 {
		return nil
	}
	counts := &RunCounts{}
	seen := make(map[uint64]bool, len(details))
	for _, detail := range details {
		category := classify(Check{Status: detail.Status, Conclusion: detail.Conclusion})
		if detail.Name == "" || detail.ID == 0 || seen[detail.ID] || detail.Group != category.name() {
			return nil
		}
		seen[detail.ID] = true
		switch detail.Disposition {
		case dispositionCurrent:
			*counts.of(category)++
		case dispositionUnresolved:
			counts.Unresolved++
		default:
			return nil
		}
	}
	return counts
}

func (c *RunCounts) of(group category) *int {
	switch group {
	case catPassed:
		return &c.Passed
	case catFailed:
		return &c.Failed
	case catRunning:
		return &c.Running
	case catQueued:
		return &c.Queued
	case catCancelled:
		return &c.Cancelled
	default:
		return &c.Skipped
	}
}

// UnmarshalJSON reads a settlement's name-level fields whatever its run-level ones hold: details
// that cannot be read are left empty, which says the run-level result is unknown, and the counts
// are taken from the details, never from the counts the settlement carries.
func (s *Summary) UnmarshalJSON(data []byte) error {
	type summaryAlias Summary
	*s = Summary{}
	wire := struct {
		*summaryAlias
		CheckRunDetails json.RawMessage `json:"check_run_details"`
		RunCounts       json.RawMessage `json:"run_counts"`
	}{summaryAlias: (*summaryAlias)(s)}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	var details []CheckRunDetail
	if len(wire.CheckRunDetails) == 0 || json.Unmarshal(wire.CheckRunDetails, &details) != nil {
		return nil
	}
	if s.RunCounts = countsOf(details); s.RunCounts != nil {
		s.CheckRunDetails = details
	}
	return nil
}
