package contracts

import "math"

// JobAttempt is what a workflow_job delivery says of its job's place in its check suite: the job's
// id, which is its check run's id and so typed as CIObservation.CheckRunID is, and the attempt of
// its workflow run it ran in (run_attempt), at the commit SHA of the repository Owner/Repo. RunID
// names the job's workflow run where a workflow_job delivery gives it; SuiteID names the job's check
// suite where the writer knows it, as the listener's repair of a check run does. The CI store
// counts a suite's re-run by it (cistore.Store.NoteJobAttempt), and by either name refuses a job
// its record trimmed.
type JobAttempt struct {
	Owner, Repo, SHA string
	RunID, SuiteID   string
	JobID            uint64
	Attempt          int
}

// GithubJobAttempt maps a workflow_job delivery to its JobAttempt. ok is false for any other event,
// and where the delivery names no job id, no attempt above 0 or no head commit. Every action of the
// job carries its attempt, queued, waiting, in progress and completed alike.
func GithubJobAttempt(event string, body map[string]any) (JobAttempt, bool) {
	if event != GithubWorkflowJob {
		return JobAttempt{}, false
	}
	job := mapValue(body[GithubWorkflowJob])
	id := githubPositiveUint64(job["id"])
	attempt := githubPositiveUint64(job["run_attempt"])
	sha := stringValue(job["head_sha"])
	if id == 0 || attempt == 0 || attempt > math.MaxInt32 || sha == "" {
		return JobAttempt{}, false
	}
	owner, repo := githubRepo(body)
	return JobAttempt{Owner: owner, Repo: repo, SHA: sha, RunID: nestedNumberString(job, "run_id"), JobID: id, Attempt: int(attempt)}, true
}
