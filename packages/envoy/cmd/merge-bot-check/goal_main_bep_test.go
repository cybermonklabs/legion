package main

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGoalReadsMainPushBEPAsContextForRedCI(t *testing.T) {
	const run = `{"id":50944622511,"run_attempt":1,"event":"push","status":"completed","conclusion":"failure","path":".github/workflows/ci.yaml","head_sha":"7cce7e776e7c22138159ad387142005e4ea56dd0","head_branch":"automation/merge-bot/00000000-0000-7000-8000-000000000001/1","created_at":"2026-12-22T02:46:00Z"}`
	const mainCacheRun = `{"id":88,"run_attempt":1,"event":"push","status":"completed","conclusion":"failure","path":".github/workflows/trunk-tests.yml","head_sha":"ff734861425cd01a5673e5badcfdd6481a6635d8","head_branch":"main","head_repository":{"full_name":"cybermonklabs/legion"},"created_at":"2026-12-22T02:00:00Z","updated_at":"2026-12-22T02:10:00Z"}`
	const singleJob = `{"total_count":1,"jobs":[{"id":883,"name":"Verify trunk","status":"completed","conclusion":"failure"}]}`
	const singleArtifact = `{"total_count":1,"artifacts":[{"id":89,"name":"bazel-bep","workflow_run":{"id":88,"head_sha":"ff734861425cd01a5673e5badcfdd6481a6635d8"}}]}`
	const matrixJobs = `{"total_count":3,"jobs":[{"id":881,"name":"select","status":"completed","conclusion":"success"},{"id":882,"name":"Verify trunk (daemon)","status":"completed","conclusion":"success"},{"id":883,"name":"Verify trunk (rest)","status":"completed","conclusion":"failure"}]}`
	const matrixArtifacts = `{"total_count":2,"artifacts":[{"id":88,"name":"bazel-bep-daemon","workflow_run":{"id":88,"head_sha":"ff734861425cd01a5673e5badcfdd6481a6635d8"}},{"id":89,"name":"bazel-bep-rest","workflow_run":{"id":88,"head_sha":"ff734861425cd01a5673e5badcfdd6481a6635d8"}}]}`
	const repoPath = "/repos/cybermonklabs/legion"
	const context = "main CI run 88: //tools/tagged-tests:ci_acceptance_failure FAILED"
	for _, tc := range []struct {
		name, mainRun, jobs, artifacts string
		skippedPackages                bool
		read                           bool
		unread                         string
	}{
		{name: "a failed sole work job", mainRun: mainCacheRun, jobs: singleJob, artifacts: singleArtifact, read: true},
		{name: "a failed sole work job between skipped package jobs", mainRun: mainCacheRun, jobs: singleJob, artifacts: singleArtifact, skippedPackages: true, read: true},
		{name: "a failed matrix job", mainRun: mainCacheRun, jobs: matrixJobs, artifacts: matrixArtifacts, read: true},
		{name: "a failed matrix job beside one with no artifact", mainRun: mainCacheRun, jobs: strings.Replace(matrixJobs, `"name":"select","status":"completed","conclusion":"success"`, `"name":"Verify trunk (envoy)","status":"completed","conclusion":"failure"`, 1), artifacts: matrixArtifacts, read: true, unread: "main CI context unreadable: no bazel-bep-envoy artifact"},
		{name: "a run of another workflow", mainRun: strings.Replace(mainCacheRun, "trunk-tests.yml", "unrelated.yml", 1), jobs: matrixJobs},
		{name: "a run whose selection failed", mainRun: mainCacheRun, jobs: `{"total_count":2,"jobs":[{"id":881,"name":"select","status":"completed","conclusion":"failure"},{"id":882,"name":"Verify trunk (rest)","status":"completed","conclusion":"skipped"}]}`},
		{name: "a run with an unrelated failed matrix job", mainRun: mainCacheRun, jobs: strings.Replace(matrixJobs, "Verify trunk (rest)", "Unrelated (rest)", 1)},
		{name: "a run with an unrelated sole job", mainRun: mainCacheRun, jobs: strings.Replace(singleJob, "Verify trunk", "Unrelated", 1)},
		{name: "a failed exact job beside another job", mainRun: mainCacheRun, jobs: strings.Replace(singleJob, `"total_count":1,"jobs":[`, `"total_count":2,"jobs":[{"id":882,"name":"Other","status":"completed","conclusion":"skipped"},`, 1), artifacts: singleArtifact, read: true},
		{name: "a run that lists the exact job twice", mainRun: mainCacheRun, jobs: strings.Replace(singleJob, `"total_count":1,"jobs":[`, `"total_count":2,"jobs":[{"id":882,"name":"Verify trunk","status":"completed","conclusion":"failure"},`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stagingJobs := oneJobFixtureJobs
			if tc.skippedPackages {
				var page struct {
					Total int   `json:"total_count"`
					Jobs  []job `json:"jobs"`
				}
				if err := json.Unmarshal([]byte(stagingJobs), &page); err != nil {
					t.Fatal(err)
				}
				page.Jobs = goalStagingJobs(page.Jobs[0])
				page.Total = len(page.Jobs)
				data, err := json.Marshal(page)
				if err != nil {
					t.Fatal(err)
				}
				stagingJobs = string(data)
			}
			fixture := oneJobEvidenceServer(t, oneJobFixtureRun, oneJobFixtureSHA, "17502006780", stagingJobs, oneJobFixtureArtifacts, [2]string{"bep.json", oneJobFailedTestBEP})
			defer fixture.Close()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case repoPath + "/actions/runs/50944622511", repoPath + "/actions/runs/50944622511/attempts/1":
					_, _ = fmt.Fprint(w, run)
				case repoPath + "/actions/workflows/trunk-tests.yml/runs":
					if r.URL.Query().Get("event") != "push" || r.URL.Query().Get("branch") != "main" {
						t.Errorf("listed something other than main's main-cache pushes: %s", r.URL)
					}
					_, _ = fmt.Fprintf(w, `{"total_count":1,"workflow_runs":[%s]}`, tc.mainRun)
				case repoPath + "/actions/runs/88/attempts/1/jobs":
					_, _ = fmt.Fprint(w, tc.jobs)
				case repoPath + "/actions/runs/88":
					_, _ = fmt.Fprint(w, tc.mainRun)
				case repoPath + "/actions/runs/88/artifacts":
					_, _ = fmt.Fprint(w, tc.artifacts)
				case repoPath + "/actions/artifacts/89/zip":
					z := zip.NewWriter(w)
					entry, err := z.Create("bep.json")
					if err == nil {
						_, err = fmt.Fprint(entry, oneJobFailedTestBEP)
					}
					if err != nil {
						t.Error(err)
					}
					if err := z.Close(); err != nil {
						t.Error(err)
					}
				default:
					fixture.Config.Handler.ServeHTTP(w, r)
				}
			}))
			defer server.Close()
			const repo = "cybermonklabs/legion"
			c := &apiClient{http: server.Client(), github: server.URL}
			actions := fixtureActions(t)
			if !tc.skippedPackages {
				// Where the verdict job names the single job, a staging run lists that job alone.
				actions.VerdictJob = actions.SingleJob
			}
			e, err := c.evidence(t.Context(), repo, 50944622511, *actions, "trunk-tests.yml", "Verify trunk")
			if err != nil {
				t.Fatal(err)
			}
			if len(e.FailedTargets) != 1 || e.FailedTargets["157268913349"] == nil {
				t.Fatalf("failed targets = %+v, want only the ci job", e.FailedTargets)
			}
			var out result
			goalCheckEvidence(&goalRecord{Repo: repo, Actions: actions, MainCacheWorkflow: "trunk-tests.yml", MainCacheJob: "Verify trunk"}, landedRecord{Commit: e.Run.HeadSHA, Evidence: e}, "the landing", nil, &out)
			if len(out.failures) == 0 {
				t.Fatalf("a red staging must fail whatever main's runs say: %+v", out)
			}
			summary := strings.Join(out.summary, "\n")
			if !strings.Contains(summary, "staging CI run 50944622511: //tools/tagged-tests:ci_acceptance_failure FAILED") {
				t.Fatalf("missing staging ci failure in %q", summary)
			}
			if got := strings.Contains(summary, context); got != tc.read {
				t.Fatalf("reported main's context %v, want %v: %+v", got, tc.read, out)
			}
			if got := strings.Contains(summary, "main CI context unreadable"); got != (tc.unread != "") || !strings.Contains(summary, tc.unread) {
				t.Fatalf("reported %q, want %q in it", summary, tc.unread)
			}
		})
	}
}
