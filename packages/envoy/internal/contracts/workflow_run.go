package contracts

import "strconv"

// GithubWorkflowRunObservation maps a workflow run of owner/repo, as a workflow_run delivery's
// workflow_run object or Dispatch's read of it (GET …/actions/runs/{id}, or …/attempts/{n} for one
// attempt) gives it, to what it says of its GitHub Actions check suite, with no pull request
// (Number empty), its completion included (runCompletedAt). ok is false where it names no suite
// id, no event or no head commit.
func GithubWorkflowRunObservation(owner, repo string, run map[string]any) (SuiteEventObservation, bool) {
	observation := SuiteEventObservation{
		Owner:          owner,
		Repo:           repo,
		SHA:            stringValue(run["head_sha"]),
		SuiteID:        nestedNumberString(run, "check_suite_id"),
		Event:          truncateWithEllipsis(stringValue(run["event"]), maxEnvelopeTextRunes),
		Path:           stringValue(run["path"]),
		RunID:          nestedNumberString(run, "id"),
		RunStartedAt:   truncateWithEllipsis(stringValue(run["run_started_at"]), maxEnvelopeTextRunes),
		RunCompletedAt: runCompletedAt(run),
	}
	if observation.SHA == "" || observation.SuiteID == "" || observation.Event == "" {
		return SuiteEventObservation{}, false
	}
	if attempt, err := strconv.Atoi(nestedNumberString(run, "run_attempt")); err == nil && attempt > 0 {
		observation.Attempt = attempt
	}
	return observation, true
}
