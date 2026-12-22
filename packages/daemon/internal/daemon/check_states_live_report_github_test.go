//go:build e2e

package daemon

import "fmt"

const (
	statesMakerReportIdentity = "report-identity"
	statesReportRepoID        = 4843
	statesReportRepositoryAPI = "/repos/" + liveRepo
)

type statesReportRun struct {
	id, checkRun       int64
	pull               statesPull
	merge, workflowSHA string
}

func (run statesReportRun) ref() string {
	return fmt.Sprintf("refs/pull/%d/merge", run.pull.number)
}

func (run statesReportRun) attemptPath() string {
	return fmt.Sprintf("%s/actions/runs/%d/attempts/1", statesReportRepositoryAPI, run.id)
}

func (g *statesGitHub) rememberReportRun(run statesReportRun) {
	g.mu.Lock()
	defer g.mu.Unlock()
	checkPath := fmt.Sprintf("%s/check-runs/%d", statesReportRepositoryAPI, run.checkRun)
	jobID := run.checkRun + 1000000
	g.reportIdentity[checkPath] = map[string]any{
		"id": run.checkRun, "name": "report-tests", "head_sha": run.pull.head,
		"status": "completed", "conclusion": "success",
		"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", liveRepo, run.id, jobID),
	}
	g.reportIdentity[run.attemptPath()+"/jobs"] = map[string]any{
		"total_count": 2,
		"jobs": []map[string]any{
			{"id": jobID + 1, "name": "other-job", "head_sha": run.pull.head, "status": "completed",
				"check_run_url": fmt.Sprintf("https://api.github.com%s/check-runs/%d", statesReportRepositoryAPI, run.checkRun+2000000)},
			{"id": jobID, "name": "report-tests", "head_sha": run.pull.head, "status": "completed",
				"check_run_url": "https://api.github.com" + checkPath},
		},
	}
	g.reportIdentity[run.attemptPath()] = map[string]any{
		"id": run.id, "run_attempt": 1, "event": "pull_request", "path": ".github/workflows/ci.yaml",
		"head_branch": run.pull.branch, "head_sha": run.pull.head,
		"repository": statesRepository(liveRepo), "head_repository": statesRepository(liveRepo),
	}
}
