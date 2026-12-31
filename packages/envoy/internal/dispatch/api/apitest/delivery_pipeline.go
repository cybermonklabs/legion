//go:build testhooks

package apitest

import (
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func PipelineFixtureTime(day, hour int, minute float64) time.Time {
	return time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC).
		Add(time.Duration(day-1)*24*time.Hour + time.Duration(hour)*time.Hour + time.Duration(minute*float64(time.Minute)))
}

type pipelineFixtureJob struct {
	name       string
	conclusion string
	start      time.Time
	end        time.Time
}

func seedPipelineRun(t *testing.T, pool *store.Pool, run delivery.DeliveryRun, jobs []pipelineFixtureJob) {
	t.Helper()
	run.Repo = "acme/widgets"
	run.HeadSHA = "s" + strconv.FormatInt(run.RunID, 10)
	run.HeadCommitAt = run.StartedAt
	run.URL = "https://github.com/acme/widgets/actions/runs/" + strconv.FormatInt(run.RunID, 10)
	if err := delivery.UpsertRun(t.Context(), pool, run); err != nil {
		t.Fatalf("seed run %d: %v", run.RunID, err)
	}
	if len(jobs) == 0 {
		return
	}
	rows := make([]delivery.DeliveryRunJob, len(jobs))
	for i, job := range jobs {
		rows[i] = delivery.DeliveryRunJob{
			Repo: "acme/widgets", RunID: run.RunID, Name: job.name, StartedAt: new(job.start), CompletedAt: new(job.end),
		}
		if job.conclusion != "" {
			rows[i].Conclusion = new(delivery.DeliveryJobConclusion(job.conclusion))
		}
	}
	if err := delivery.UpsertRunJobs(t.Context(), pool, "acme/widgets", run.RunID, nil, rows, delivery.ListedAfterEnd(nil)); err != nil {
		t.Fatalf("seed jobs of run %d: %v", run.RunID, err)
	}
}

func SeedPipelineFixture(t *testing.T, database *store.Store, settings delivery.DeliverySettings) {
	t.Helper()
	pool := database.Pool
	if _, err := delivery.PutSettings(t.Context(), pool, settings, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	prRun := func(id int64, day, hour int, minutes float64, conclusion, event string, jobs ...pipelineFixtureJob) {
		started := PipelineFixtureTime(day, hour, 0)
		seedPipelineRun(t, pool, delivery.DeliveryRun{
			RunID: id, Kind: delivery.DeliveryRunKindPRChecks, PRNumber: new(7), StartedAt: started,
			CompletedAt: new(PipelineFixtureTime(day, hour, minutes)), Conclusion: new(delivery.DeliveryRunConclusion(conclusion)),
			Event: new(event),
		}, jobs)
	}
	prJob := func(day, hour int, name string, minutes float64, conclusion string) pipelineFixtureJob {
		return pipelineFixtureJob{name: name, conclusion: conclusion, start: PipelineFixtureTime(day, hour, 0), end: PipelineFixtureTime(day, hour, minutes)}
	}
	prRun(1, 32, 8, 30, "failure", "pull_request",
		prJob(32, 8, "build / unit", 29, "failure"), prJob(32, 8, "checks-complete", 0.5, "failure"), prJob(32, 8, "lint", 5, "success"))
	prRun(2, 32, 10, 30, "failure", "pull_request",
		prJob(32, 10, "build / unit", 29, "failure"), prJob(32, 10, "lint", 5, "failure"))
	prRun(3, 31, 13, 30, "success", "pull_request",
		prJob(31, 13, "build / unit", 29, "success"), prJob(31, 13, "lint", 5, "success"), prJob(31, 13, "docs", 0, "skipped"))
	prRun(4, 31, 6, 30, "failure", "pull_request", prJob(31, 6, "typecheck", 4, "failure"))
	prRun(5, 32, 11, 10, "cancelled", "pull_request", prJob(32, 11, "build / unit", 9, "failure"))
	for i := range 50 {
		prRun(int64(100+i), 27+i%5, 8, 95, "success", "pull_request", prJob(27+i%5, 8, "build / unit", float64(90+i), "success"))
	}
	prRun(900, 32, 9, 20, "success", "merge_group", prJob(32, 9, "build / unit", 19, "success"))

	deploy := func(id int64, branch, event string, jobs map[string][2]any) {
		var rows []pipelineFixtureJob
		jobStart := PipelineFixtureTime(32, 9, 0)
		rows = append(rows, pipelineFixtureJob{name: "staging-e2e / inventory", conclusion: "skipped", start: jobStart, end: jobStart})
		for name, result := range jobs {
			rows = append(rows, pipelineFixtureJob{name: name, conclusion: result[0].(string), start: jobStart, end: PipelineFixtureTime(32, 9, result[1].(float64))})
		}
		seedPipelineRun(t, pool, delivery.DeliveryRun{
			RunID: id, Kind: delivery.DeliveryRunKindDeploy, StartedAt: PipelineFixtureTime(32, 8, 0),
			CompletedAt: new(PipelineFixtureTime(32, 12, 0)), Conclusion: new(delivery.DeliveryRunConclusionSuccess),
			HeadBranch: new(branch), Event: new(event),
		}, rows)
	}
	deploy(501, "main", "push", map[string][2]any{
		"staging-release / apply": {"success", 7.0}, "staging-e2e / run": {"success", 40.0}, "widgets-release / widgets-release": {"success", 9.0},
	})
	deploy(502, "main", "push", map[string][2]any{
		"staging-release / apply": {"success", 8.0}, "staging-e2e / run": {"failure", 70.0}, "widgets-release / widgets-release": {"skipped", 0.0},
	})
	deploy(503, "main", "push", map[string][2]any{"staging-release / apply": {"success", 9.0}, "staging-e2e / run": {"cancelled", 3.0}})
	deploy(504, "main", "push", map[string][2]any{"staging-release / apply": {"", 0.0}})
	deploy(505, "main", "workflow_dispatch", map[string][2]any{"staging-release / apply": {"failure", 99.0}, "staging-e2e / run": {"failure", 99.0}})
	deploy(506, "feature/x", "push", map[string][2]any{"staging-e2e / run": {"success", 30.0}, "widgets-release / widgets-release": {"success", 9.0}})
}

func PipelineSettings() delivery.DeliverySettings {
	return delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"widgets-release / widgets-release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors:     []string{"octocat"},
		StagingE2EJobName:     new("staging-e2e / run"),
		StagingApplyJobName:   new("staging-release / apply"),
		PRChecksRollupJobName: new("checks-complete"),
	}
}
