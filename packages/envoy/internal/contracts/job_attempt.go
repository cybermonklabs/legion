package contracts

import "math"

type JobAttempt struct {
	Owner, Repo, SHA string
	JobID            uint64
	Attempt          int
}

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
	return JobAttempt{Owner: owner, Repo: repo, SHA: sha, JobID: id, Attempt: int(attempt)}, true
}
