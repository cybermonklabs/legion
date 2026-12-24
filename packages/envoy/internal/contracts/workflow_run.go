package contracts

import "strconv"

func GithubWorkflowRunObservation(owner, repo string, run map[string]any) (SuiteEventObservation, bool) {
	observation := SuiteEventObservation{
		Owner:        owner,
		Repo:         repo,
		SHA:          stringValue(run["head_sha"]),
		SuiteID:      nestedNumberString(run, "check_suite_id"),
		Event:        truncateWithEllipsis(stringValue(run["event"]), maxEnvelopeTextRunes),
		Path:         stringValue(run["path"]),
		RunID:        nestedNumberString(run, "id"),
		RunStartedAt: truncateWithEllipsis(stringValue(run["run_started_at"]), maxEnvelopeTextRunes),
	}
	if observation.SHA == "" || observation.SuiteID == "" || observation.Event == "" {
		return SuiteEventObservation{}, false
	}
	if attempt, err := strconv.Atoi(nestedNumberString(run, "run_attempt")); err == nil && attempt > 0 {
		observation.Attempt = attempt
	}
	return observation, true
}
