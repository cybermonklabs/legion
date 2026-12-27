package main

import (
	"archive/zip"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGoalReadsMainPushBEPAsContextForRedCI(t *testing.T) {
	const run = `{"id":50944622511,"run_attempt":1,"event":"push","status":"completed","conclusion":"failure","path":".github/workflows/ci.yaml","head_sha":"7cce7e776e7c22138159ad387142005e4ea56dd0","head_branch":"automation/merge-bot/00000000-0000-7000-8000-000000000001/1","created_at":"2026-12-22T02:46:00Z"}`
	const mainCacheRun = `{"id":88,"run_attempt":1,"event":"push","status":"completed","conclusion":"failure","path":".github/workflows/main-cache.yaml","head_sha":"ff734861425cd01a5673e5badcfdd6481a6635d8","head_branch":"main","head_repository":{"full_name":"cybermonklabs/legion"},"created_at":"2026-12-22T02:00:00Z","updated_at":"2026-12-22T02:10:00Z"}`
	const mainCacheJobs = `{"total_count":1,"jobs":[{"id":882,"name":"main-cache","status":"completed","conclusion":"failure","head_sha":"ff734861425cd01a5673e5badcfdd6481a6635d8"}]}`
	const repoPath = "/repos/cybermonklabs/legion"
	const context = "main CI run 88: //tools/tagged-tests:ci_acceptance_failure FAILED"
	for _, tc := range []struct {
		name, mainRun, jobs string
		read                bool
	}{
		{"main-cache.yaml's failed main-cache job", mainCacheRun, mainCacheJobs, true},
		{"a run of another workflow", strings.Replace(mainCacheRun, "main-cache.yaml", "ci.yaml", 1), mainCacheJobs, false},
		{"a run whose one job is not main-cache", mainCacheRun, strings.Replace(mainCacheJobs, `"name":"main-cache"`, `"name":"ci"`, 1), false},
		{"a run with a second job", mainCacheRun, strings.Replace(mainCacheJobs, `"total_count":1,"jobs":[`, `"total_count":2,"jobs":[{"id":883,"name":"ci","status":"completed","conclusion":"skipped"},`, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := oneJobEvidenceServer(t, oneJobFixtureRun, oneJobFixtureSHA, "17502006780", oneJobFixtureJobs, oneJobFixtureArtifacts, [2]string{"bep.json", oneJobFailedTestBEP})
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
					_, _ = fmt.Fprint(w, `{"total_count":1,"artifacts":[{"id":89,"name":"bazel-bep","workflow_run":{"id":88,"head_sha":"ff734861425cd01a5673e5badcfdd6481a6635d8"}}]}`)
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
			var out result
			goalCheckEvidence(&goalRecord{Repo: repo}, landedRecord{Commit: e.Run.HeadSHA, Evidence: e}, "the landing", nil, &out)
			if len(out.failures) == 0 {
				t.Fatalf("a red staging must fail whatever main's runs say: %+v", out)
			}
			if got := strings.Contains(strings.Join(out.summary, "\n"), context); got != tc.read {
				t.Fatalf("reported main's context %v, want %v: %+v", got, tc.read, out)
			}
		})
	}
}
