package main

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestGoalReadsMainPushBEPAsContextForRedCI(t *testing.T) {
	const run = `{"id":50944622511,"run_attempt":1,"event":"push","status":"completed","conclusion":"failure","path":".github/workflows/ci.yaml","head_sha":"7cce7e776e7c22138159ad387142005e4ea56dd0","head_branch":"automation/merge-bot/00000000-0000-7000-8000-000000000001/1","created_at":"2026-12-22T02:46:00Z"}`
	const mainCacheRun = `{"id":88,"run_attempt":1,"event":"push","status":"completed","conclusion":"failure","path":".github/workflows/trunk-tests.yml","head_sha":"ff734861425cd01a5673e5badcfdd6481a6635d8","head_branch":"trunk","head_repository":{"full_name":"cybermonklabs/legion"},"created_at":"2026-12-22T02:00:00Z","updated_at":"2026-12-22T02:10:00Z"}`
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
		{name: "a failed ci between skipped package jobs", mainRun: mainCacheRun, jobs: singleJob, artifacts: singleArtifact, skippedPackages: true, read: true},
		{name: "a failed matrix job", mainRun: mainCacheRun, jobs: matrixJobs, artifacts: matrixArtifacts, read: true},
		{name: "a failed matrix job beside one with no artifact", mainRun: mainCacheRun, jobs: strings.Replace(matrixJobs, `"name":"select","status":"completed","conclusion":"success"`, `"name":"Verify trunk (envoy)","status":"completed","conclusion":"failure"`, 1), artifacts: matrixArtifacts, read: true, unread: "main CI context unreadable: no bazel-bep-envoy artifact"},
		{name: "a run of another workflow", mainRun: strings.Replace(mainCacheRun, "trunk-tests.yml", "unrelated.yml", 1), jobs: matrixJobs},
		{name: "a run whose selection failed", mainRun: mainCacheRun, jobs: `{"total_count":2,"jobs":[{"id":881,"name":"select","status":"completed","conclusion":"failure"},{"id":882,"name":"Verify trunk (rest)","status":"completed","conclusion":"skipped"}]}`},
		{name: "a run with an unrelated failed matrix job", mainRun: mainCacheRun, jobs: strings.Replace(matrixJobs, "Verify trunk (rest)", "Unrelated (rest)", 1)},
		{name: "a run with an unrelated sole job", mainRun: mainCacheRun, jobs: strings.Replace(singleJob, "Verify trunk", "Unrelated", 1)},
		{name: "a run with the exact job and another job", mainRun: mainCacheRun, jobs: strings.Replace(singleJob, `"total_count":1,"jobs":[`, `"total_count":2,"jobs":[{"id":882,"name":"Other","status":"completed","conclusion":"skipped"},`, 1)},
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
			fixture := oneJobEvidenceServer(t, oneJobFixtureRun, oneJobFixtureSHA, "17502006780", stagingJobs, oneJobFixtureArtifacts, [2]string{"bep.json", strings.Replace(oneJobFailedTestBEP, oneJobFailureHead, oneJobFixtureSHA, 1)})
			defer fixture.Close()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case repoPath + "/actions/runs/50944622511", repoPath + "/actions/runs/50944622511/attempts/1":
					_, _ = fmt.Fprint(w, run)
				case repoPath + "/actions/workflows/trunk-tests.yml/runs":
					if r.URL.Query().Get("event") != "push" || r.URL.Query().Get("branch") != "trunk" {
						t.Errorf("listed something other than trunk's main-cache pushes: %s", r.URL)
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
						_, err = fmt.Fprint(entry, strings.Replace(oneJobFailedTestBEP, oneJobFailureHead, "ff734861425cd01a5673e5badcfdd6481a6635d8", 1))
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
			actions.VerdictJob = actions.SingleJob
			e, err := c.evidence(t.Context(), repo, 50944622511, *actions, "trunk", "trunk-tests.yml", "Verify trunk", stagingRead{})
			if err != nil {
				t.Fatal(err)
			}
			if len(e.FailedTargets) != 1 || e.FailedTargets["157268913349"] == nil {
				t.Fatalf("failed targets = %+v, want only the ci job", e.FailedTargets)
			}
			var out result
			goalCheckEvidence(&goalRecord{Repo: repo, Branch: "trunk", BotLogin: stagingBot.Login, Actions: actions, MainCacheWorkflow: "trunk-tests.yml", MainCacheJob: "Verify trunk"}, landedRecord{Commit: e.Run.HeadSHA, Evidence: e}, "the landing", nil, &out)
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

func TestGoalBindsAMainCachePartToItsOwnReport(t *testing.T) {
	const repo = "cybermonklabs/legion"
	const target = "//tools/tagged-tests:ci_acceptance_failure"
	const configuration = "575949d5cf8d54b80183e22518946a8576bc4690d3fa6356c97be416ca2b54a8"
	const unbound = "does not belong to this job and attempt"
	stream := strings.Replace(oneJobFailedTestBEP, oneJobFailureHead, oneJobFixtureSHA, 1)
	artifacts := strings.Replace(oneJobFixtureArtifacts, `"bazel-bep"`, `"bazel-bep-rest"`, 1)
	for _, tc := range []struct{ name, job, want string }{
		{"the part's own report", "main-cache-rest", ""},
		{"a report named for the whole workflow", "main-cache", unbound},
		{"another part's report", "main-cache-web", unbound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			summary := fmt.Sprintf(`{"version":1,"producer":"github-actions","run_id":"%s/%s/1/%s","head_sha":%q,"termination":"exited","event_file":"complete","command":"test","exit_code":3,`+
				`"test_summaries":[{"label":%q,"configuration":%q,"status":"FAILED"}],"failed_targets":[{"label":%q,"configuration":%q,"kind":"test_failure","status":"FAILED"}]}`,
				repo, oneJobFixtureRun, tc.job, oneJobFixtureSHA, target, configuration, target, configuration)
			archive := oneJobEvidenceServer(t, oneJobFixtureRun, oneJobFixtureSHA, "17502006780", oneJobFixtureJobs, artifacts,
				[2]string{"bep.json", stream}, [2]string{"ci-failed-targets.json", summary},
				[2]string{"oom-kills.json", `{"vmstat":{"before":4,"after":4}}`})
			defer archive.Close()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/repos/"+repo+"/actions/runs/"+oneJobFixtureRun {
					_, _ = fmt.Fprintf(w, `{"id":%s,"run_attempt":1,"event":"push","head_sha":%q}`, oneJobFixtureRun, oneJobFixtureSHA)
					return
				}
				archive.Config.Handler.ServeHTTP(w, r)
			}))
			defer server.Close()
			c := &apiClient{http: server.Client(), github: server.URL}
			run := workflowRun{ID: 50944622511, Attempt: 1, Event: "push", Path: ".github/workflows/main-cache.yaml", HeadSHA: oneJobFixtureSHA}
			file, err := c.goalBazelEvidence(t.Context(), repo, run, "bazel-bep-rest", stagingRead{}, "", true)
			if err != nil || file == nil {
				t.Fatalf("read part rest: %+v, %v", file, err)
			}
			if tc.want != "" {
				if !strings.Contains(file.Infrastructure, tc.want) {
					t.Fatalf("bound a report of %s to part rest: %+v", tc.job, file)
				}
				return
			}
			if strings.Contains(file.Infrastructure, unbound) || len(file.Targets) != 1 || file.Targets[0].Label != target || file.Targets[0].Status != "FAILED" {
				t.Fatalf("part rest lost its own report: %+v", file)
			}
		})
	}
}

func TestGoalReadsBothBazelCommands(t *testing.T) {
	const repo = "cybermonklabs/legion"
	const build = `{"id":{"started":{}},"started":{"command":"build"}}
{"id":{"targetCompleted":{"label":"//:required"}},"completed":{"failureDetail":{"message":"compile failed","spawn":{"code":"NON_ZERO_EXIT","spawnExitCode":7}}}}
{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"BUILD_FAILURE","code":1}},"lastMessage":true}`
	for _, tc := range []struct {
		path, name string
		mainCache  bool
	}{{".github/workflows/ci.yaml", "bazel-bep", false}, {".github/workflows/main-cache.yaml", "bazel-bep-rest", true}} {
		t.Run(tc.name, func(t *testing.T) {
			artifacts := strings.Replace(oneJobFixtureArtifacts, "bazel-bep", tc.name, 1)
			archive := oneJobEvidenceServer(t, oneJobFixtureRun, oneJobFixtureSHA, "17502006780", oneJobFixtureJobs, artifacts,
				[2]string{"bep.json", strings.Replace(oneJobFailedTestBEP, oneJobFailureHead, oneJobFixtureSHA, 1)},
				[2]string{"build.json", build})
			defer archive.Close()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/repos/"+repo+"/actions/runs/"+oneJobFixtureRun {
					_, _ = fmt.Fprintf(w, `{"id":%s,"run_attempt":1,"event":"push","head_sha":%q}`, oneJobFixtureRun, oneJobFixtureSHA)
					return
				}
				archive.Config.Handler.ServeHTTP(w, r)
			}))
			defer server.Close()
			c := &apiClient{http: server.Client(), github: server.URL}
			run := workflowRun{ID: 50944622511, Attempt: 1, Event: "push", Path: tc.path, HeadSHA: oneJobFixtureSHA}
			file, err := c.goalBazelEvidence(t.Context(), repo, run, tc.name, stagingRead{}, "ci", tc.mainCache)
			if err != nil || file == nil || file.Infrastructure == "" || len(file.Targets) != 2 || file.Targets[0].Label != "//:required" || file.Targets[1].Status != "FAILED" {
				t.Fatalf("push with two failed commands: %+v, %v", file, err)
			}
		})
	}
	for _, tc := range []struct {
		name, parent string
	}{
		{"merge parents match without an attempt checkout", oneJobFixtureSHA},
		{"foreign second parent", strings.Repeat("f", 40)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const merge = oneJobFailureHead
			const base = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
			event := fmt.Sprintf(`{"kind":"pull-request","pull_request":15114,"base_ref":"main","base":%q,"head_sha":%q}`, base, merge)
			test := strings.Replace(oneJobFailedTestBEP, `"command":"test"`, `"command":"test","startTimeMillis":"1000"`, 1)
			lastBuild := strings.Replace(build, `"command":"build"`, `"command":"build","startTimeMillis":"2000"`, 1)
			lastBuild = fmt.Sprintf(`{"buildMetadata":{"metadata":{"COMMIT_SHA":%q}}}`+"\n%s", merge, lastBuild)
			archive := oneJobEvidenceServer(t, oneJobFixtureRun, oneJobFixtureSHA, "17502006780", oneJobFixtureJobs, oneJobFixtureArtifacts,
				[2]string{"bep.json", test}, [2]string{"build.json", lastBuild}, [2]string{"event.json", event})
			defer archive.Close()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/" + repo + "/actions/runs/" + oneJobFixtureRun:
					_, _ = fmt.Fprintf(w, `{"id":%s,"run_attempt":1,"event":"pull_request","head_sha":%q,"pull_requests":[{"number":15114}]}`, oneJobFixtureRun, oneJobFixtureSHA)
				case "/repos/" + repo + "/pulls/15114":
					_, _ = fmt.Fprint(w, `{"number":15114,"base":{"ref":"main"}}`)
				case "/repos/" + repo + "/git/commits/" + merge:
					_, _ = fmt.Fprintf(w, `{"sha":%q,"parents":[{"sha":%q},{"sha":%q}]}`, merge, base, tc.parent)
				default:
					archive.Config.Handler.ServeHTTP(w, r)
				}
			}))
			defer server.Close()
			c := &apiClient{http: server.Client(), github: server.URL}
			run := workflowRun{ID: 50944622511, Attempt: 1, Event: "pull_request", Path: ".github/workflows/ci.yaml", HeadSHA: oneJobFixtureSHA}
			file, err := c.goalBazelEvidence(t.Context(), repo, run, "bazel-bep", stagingRead{}, "ci", false)
			if tc.parent != oneJobFixtureSHA {
				if err == nil || file != nil || !strings.Contains(err.Error(), "merge parents disagree") {
					t.Fatalf("read a foreign checkout: %+v, %v", file, err)
				}
				return
			}
			if err != nil || file == nil || !strings.Contains(file.Infrastructure, "does not identify the tested merge") || len(file.Targets) != 2 ||
				file.Targets[0].Label != "//tools/tagged-tests:ci_acceptance_failure" || file.Targets[1].Log != "compile failed" {
				t.Fatalf("lost the verified failures in command order: %+v, %v", file, err)
			}
		})
	}
}

func TestGoalStageRecordRequiresItsOwnHead(t *testing.T) {
	server := oneJobEvidenceServer(t, oneJobFixtureRun, oneJobFixtureSHA, "17502006780", oneJobFixtureJobs, oneJobFixtureArtifacts)
	defer server.Close()
	c := &apiClient{http: server.Client(), github: server.URL}
	stage := stagingRead{ID: "00000000-0000-7000-8000-000000000001", BaseSHA: strings.Repeat("a", 40)}
	evidence, err := c.evidence(t.Context(), "cybermonklabs/legion", 50944622511, *fixtureActions(t), "main", "", "", stage)
	if err == nil || !strings.Contains(err.Error(), "disagrees with staging head") || len(evidence.FailedTargets) != 0 {
		t.Fatalf("read a pull request for a stage without a saved head: %+v, %v", evidence, err)
	}
}

// A record's run_id is <repository>/<run>/<attempt>/<job><suffix>, where the suffix is all that
// follows bazel-bep in its artifact's name (docs/testing/which-tests-a-ci-job-ran.md, #16838).
// Artifact bazel-bep-sessions of main's run 52666882263 (2026-12-30) holds
// cybermonklabs/legion/52666882263/1/main-cache-sessions. Before #16569 every part wrote
// main-cache: artifact bazel-bep-programs of run 52409180907 (2026-12-28) holds
// cybermonklabs/legion/52409180907/1/main-cache, which no longer names its part.
func TestGoalBindsMainRecordsByTheirRunID(t *testing.T) {
	const repoPath = "/repos/cybermonklabs/legion"
	const head = "ff734861425cd01a5673e5badcfdd6481a6635d8"
	const diagnostic = "command-local fetch error"
	const stream = `{"id":{"started":{}},"started":{"command":"build"}}
{"id":{"buildMetadata":{}},"buildMetadata":{"metadata":{"COMMIT_SHA":"ff734861425cd01a5673e5badcfdd6481a6635d8"}}}
{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"BUILD_FAILURE","code":1}},"lastMessage":true}`
	for _, tc := range []struct {
		name, artifact, runID, run string
		bound                      bool
	}{
		{"a part's record since 16569", "bazel-bep-sessions", "cybermonklabs/legion/52666882263/1/main-cache-sessions", "52666882263", true},
		{"a part's record that names no part", "bazel-bep-programs", "cybermonklabs/legion/52409180907/1/main-cache", "52409180907", false},
		{"a sole job's record", "bazel-bep", "cybermonklabs/legion/52409180907/1/main-cache", "52409180907", true},
		{"another part's record", "bazel-bep-sessions", "cybermonklabs/legion/52666882263/1/main-cache-web", "52666882263", false},
		{"a part's record of another attempt", "bazel-bep-sessions", "cybermonklabs/legion/52666882263/2/main-cache-sessions", "52666882263", false},
		{"a sole job's record that names a part", "bazel-bep", "cybermonklabs/legion/52409180907/1/main-cache-sessions", "52409180907", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := `{"version":1,"producer":"github-actions","run_id":"` + tc.runID + `","head_sha":"` + head + `",` +
				`"command":"build","termination":"exited","event_file":"complete","events_read":true,"exit_code":1,` +
				`"failed_targets":[],"first_error":{"phase":"build","text":"` + diagnostic + `"}}`
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case repoPath + "/actions/runs/" + tc.run + "/artifacts":
					_, _ = fmt.Fprintf(w, `{"total_count":1,"artifacts":[{"id":7,"name":%q,"workflow_run":{"id":%s,"head_sha":%q}}]}`, tc.artifact, tc.run, head)
				case repoPath + "/actions/runs/" + tc.run:
					_, _ = fmt.Fprintf(w, `{"id":%s,"run_attempt":1,"event":"push","head_sha":%q}`, tc.run, head)
				case repoPath + "/actions/artifacts/7/zip":
					z := zip.NewWriter(w)
					for _, member := range [][2]string{{"bep.json", stream}, {"ci-failed-targets.json", record}} {
						entry, err := z.Create(member[0])
						if err == nil {
							_, err = fmt.Fprint(entry, member[1])
						}
						if err != nil {
							t.Error(err)
						}
					}
					if err := z.Close(); err != nil {
						t.Error(err)
					}
				default:
					t.Errorf("unexpected request %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			c := &apiClient{http: server.Client(), github: server.URL}
			id, err := strconv.ParseInt(tc.run, 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			run := workflowRun{ID: id, Attempt: 1, Event: "push", Path: ".github/workflows/main-cache.yaml", HeadSHA: head}
			file, err := c.goalBazelEvidence(t.Context(), "cybermonklabs/legion", run, tc.artifact, stagingRead{}, "main-cache", true)
			if tc.bound {
				if err != nil || file == nil || !strings.Contains(file.Infrastructure, diagnostic) {
					t.Fatalf("main's record %s in %s was not read as this run's: file %+v, error %v", tc.runID, tc.artifact, file, err)
				}
				return
			}
			if file != nil || err == nil || strings.Contains(err.Error(), diagnostic) {
				t.Fatalf("main's record %s in %s was read as this run's: file %+v, error %v", tc.runID, tc.artifact, file, err)
			}
		})
	}
}
