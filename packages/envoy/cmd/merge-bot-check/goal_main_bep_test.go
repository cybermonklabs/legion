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
	const mainCacheRun = `{"id":88,"run_attempt":1,"event":"push","status":"completed","conclusion":"failure","path":".github/workflows/main-cache.yaml","head_sha":"ff734861425cd01a5673e5badcfdd6481a6635d8","head_branch":"main","head_repository":{"full_name":"cybermonklabs/legion"},"created_at":"2026-12-22T02:00:00Z","updated_at":"2026-12-22T02:10:00Z"}`
	const mainCacheJobs = `{"total_count":3,"jobs":[{"id":881,"name":"select","status":"completed","conclusion":"success"},{"id":882,"name":"main-cache (daemon)","status":"completed","conclusion":"success"},{"id":883,"name":"main-cache (rest)","status":"completed","conclusion":"failure"}]}`
	const mainCacheArtifacts = `{"total_count":2,"artifacts":[{"id":88,"name":"bazel-bep-daemon","workflow_run":{"id":88,"head_sha":"ff734861425cd01a5673e5badcfdd6481a6635d8"}},{"id":89,"name":"bazel-bep-rest","workflow_run":{"id":88,"head_sha":"ff734861425cd01a5673e5badcfdd6481a6635d8"}}]}`
	const repoPath = "/repos/cybermonklabs/legion"
	const context = "main CI run 88: //tools/tagged-tests:ci_acceptance_failure FAILED"
	for _, tc := range []struct {
		name, mainRun, jobs string
		skippedPackages     bool
		read                bool
		unread              string
	}{
		{name: "a failed part", mainRun: mainCacheRun, jobs: mainCacheJobs, read: true},
		{name: "a failed ci between skipped package jobs", mainRun: mainCacheRun, jobs: mainCacheJobs, skippedPackages: true, read: true},
		{name: "a failed part beside one with no artifact", mainRun: mainCacheRun, jobs: strings.Replace(mainCacheJobs, `"name":"select","status":"completed","conclusion":"success"`, `"name":"main-cache (envoy)","status":"completed","conclusion":"failure"`, 1), read: true, unread: "main CI context unreadable: no bazel-bep-envoy artifact"},
		{name: "a run of another workflow", mainRun: strings.Replace(mainCacheRun, "main-cache.yaml", "ci.yaml", 1), jobs: mainCacheJobs},
		{name: "a run whose selection failed", mainRun: mainCacheRun, jobs: `{"total_count":2,"jobs":[{"id":881,"name":"select","status":"completed","conclusion":"failure"},{"id":882,"name":"main-cache","status":"completed","conclusion":"skipped"}]}`},
		{name: "a run whose failed job is no part", mainRun: mainCacheRun, jobs: strings.Replace(mainCacheJobs, "main-cache (rest)", "ci", 1)},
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
				case repoPath + "/actions/workflows/main-cache.yaml/runs":
					if r.URL.Query().Get("event") != "push" || r.URL.Query().Get("branch") != "main" {
						t.Errorf("listed something other than main's main-cache pushes: %s", r.URL)
					}
					_, _ = fmt.Fprintf(w, `{"total_count":1,"workflow_runs":[%s]}`, tc.mainRun)
				case repoPath + "/actions/runs/88/attempts/1/jobs":
					_, _ = fmt.Fprint(w, tc.jobs)
				case repoPath + "/actions/runs/88":
					_, _ = fmt.Fprint(w, tc.mainRun)
				case repoPath + "/actions/runs/88/artifacts":
					_, _ = fmt.Fprint(w, mainCacheArtifacts)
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
			e, err := c.evidence(t.Context(), repo, 50944622511)
			if err != nil {
				t.Fatal(err)
			}
			if len(e.FailedTargets) != 1 || e.FailedTargets["157268913349"] == nil {
				t.Fatalf("failed targets = %+v, want only the ci job", e.FailedTargets)
			}
			var out result
			goalCheckEvidence(&goalRecord{Repo: repo}, landedRecord{Commit: e.Run.HeadSHA, Evidence: e}, "the landing", nil, &out)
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
