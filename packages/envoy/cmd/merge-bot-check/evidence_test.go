package main

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

func TestStagingUsesAttemptOne(t *testing.T) {
	r := readFixture[stagingRecord](t, "staging", "synthetic-pass")
	r.Run.Attempt = 2
	out := checkStaging(&r, options{})
	if len(out.failures) == 0 && len(out.unknown) == 0 {
		t.Fatal("a re-run attempt passed as staging evidence")
	}
}

// goal's evidence is the attempt of the staging push run that the bot judged, attempt 1, with its
// jobs. A run whose run_attempt is not 1, here attempt 1 failed and attempt 2 passed, is an error
// naming its latest attempt: GitHub deletes a re-run
// job's earlier artifacts, so attempt 1's failed-target files may be gone. It leaves the landing's
// week UNKNOWN, and no attempt is read. A run never re-run gives attempt 1 and its jobs.
// If this test fails because it is brittle, delete it.
func TestGoalEvidenceReadsTheAttemptTheBotJudged(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		attempt int
		err     string
	}{
		{"never re-run", 1, ""},
		{"attempt 1 failed and attempt 2 passed", 2, "staging run 201's latest attempt is 2; the bot judged attempt 1, whose failed-target files a re-run may have deleted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var paths []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.URL.Path)
				switch r.URL.Path {
				case "/repos/acme/widgets/actions/runs/201":
					_, _ = fmt.Fprintf(w, `{"id":201,"run_attempt":%d,"status":"completed","conclusion":"success","head_sha":"staged-c"}`, tc.attempt)
				case "/repos/acme/widgets/actions/runs/201/attempts/1":
					_, _ = fmt.Fprint(w, `{"id":201,"run_attempt":1,"path":".github/workflows/ci.yaml","status":"completed","conclusion":"success","head_sha":"staged-c"}`)
				case "/repos/acme/widgets/actions/runs/201/attempts/1/jobs":
					_, _ = fmt.Fprint(w, `{"total_count":1,"jobs":[{"id":11,"name":"ci","status":"completed","conclusion":"success","check_run_url":"https://api.github.com/check-runs/11"}]}`)
				case "/repos/acme/widgets/actions/runs/201/attempts/2":
					_, _ = fmt.Fprint(w, `{"id":201,"run_attempt":2,"status":"completed","conclusion":"success","head_sha":"staged-c"}`)
				case "/repos/acme/widgets/actions/runs/201/attempts/2/jobs":
					_, _ = fmt.Fprint(w, `{"total_count":1,"jobs":[{"id":21,"name":"test-x86_64 (1)","status":"completed","conclusion":"success","check_run_url":"https://api.github.com/check-runs/21"}]}`)
				default:
					t.Errorf("unexpected request %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			client := apiClient{http: server.Client(), github: server.URL}
			e, err := client.evidence(t.Context(), "acme/widgets", 201, *fixtureActions(t), "", "")
			switch {
			case tc.err != "":
				if err == nil || err.Error() != tc.err || slices.ContainsFunc(paths, func(p string) bool { return strings.Contains(p, "/attempts/") }) {
					t.Fatalf("evidence %+v, %v after %v; want %q and no attempt read", e, err, paths, tc.err)
				}
			case err != nil || e.Run.Attempt != 1 || len(e.Jobs) != 1 || e.Jobs[0].ID != 11:
				t.Fatalf("evidence %+v, %v; want attempt 1 and its job 11", e, err)
			case slices.ContainsFunc(paths, func(p string) bool { return strings.Contains(p, "/attempts/2") }):
				t.Fatalf("evidence read attempt 2: %v", paths)
			}
		})
	}
}

// A run whose answer carries no run_attempt has no attempt goal can read: an error naming it, never
// a read of some attempt.
func TestGoalEvidenceRefusesARunWithNoAttempt(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/actions/runs/201" {
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprint(w, `{"id":201,"status":"completed"}`)
	}))
	defer server.Close()
	client := apiClient{http: server.Client(), github: server.URL}
	if _, err := client.evidence(t.Context(), "acme/widgets", 201, *fixtureActions(t), "", ""); err == nil || err.Error() != "evidence run 201 gives no run_attempt" {
		t.Fatalf("evidence of a run with no run_attempt: %v; want an error naming it", err)
	}
}

func TestGoalUnknownForAnEmptyFailedInputKey(t *testing.T) {
	r := goalWeekRecord(t)
	goalKnownFailure(r)
	r.Landed[0].Evidence.FailedTargets["31"].Targets[0].FailedInputKeys = []string{""}
	out := checkGoal(r, options{})
	if len(out.unknown) == 0 {
		t.Fatalf("empty input key is not UNKNOWN: %+v", out)
	}
}

// A landing's failed target that failed to build for a cause of infrastructure, or with no log
// line, shows no failure main's record can hold, as FindCause names no member from it: the goal
// reads it as unread, whatever input keys main's record holds. The same target failing on its
// action's own error, with its log line, reads as the known failure it is.
func TestGoalUnknownForAnInfrastructureBuildFailure(t *testing.T) {
	for _, tc := range []struct {
		name, class, log string
		infrastructure   bool
		unknown          bool
	}{
		{"an infrastructure class", "spawn.REMOTE_CACHE_EVICTED", "pkg/a.go:1: cache miss", true, true},
		{"no log line", "spawn.NON_ZERO_EXIT", "", false, true},
		{"control: the action's own error", "spawn.NON_ZERO_EXIT", "tests/new.go:3: undefined: x", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := goalWeekRecord(t)
			goalKnownFailure(r)
			target := &r.Landed[0].Evidence.FailedTargets["31"].Targets[0]
			target.Status, target.Class, target.Log, target.Infrastructure = "FAILED_TO_BUILD", tc.class, tc.log, tc.infrastructure
			out := checkGoal(r, options{})
			named := false
			for _, line := range out.unknown {
				named = named || strings.Contains(line, "evidence target //tests:new failed to build")
			}
			if named != tc.unknown {
				t.Fatalf("unknown %q; want the build failure unread: %t", out.unknown, tc.unknown)
			}
		})
	}
}

func TestMainRecordArchiveHasExactlyItsContractFile(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		z := zip.NewWriter(w)
		for _, name := range []string{"main-record.json", "other.json"} {
			f, _ := z.Create(name)
			_, _ = fmt.Fprint(f, `{}`)
		}
		_ = z.Close()
	}))
	defer server.Close()
	c := apiClient{http: server.Client(), github: server.URL}
	if _, err := c.artifactFile(t.Context(), "acme/widgets", artifact{ID: 1, Name: "main-record"}, "main-record.json"); err == nil {
		t.Fatal("record archive with an extra file was accepted")
	}
}

func TestLiveEmptyEnumerationsAreUnknown(t *testing.T) {
	for _, sub := range []string{"staging", "required-set"} {
		t.Run(sub, func(t *testing.T) {
			fixture := readFixture[stagingRecord](t, "staging", "synthetic-pass")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/repos/acme/widgets":
					_, _ = fmt.Fprint(w, `{"full_name":"acme/widgets","default_branch":"main"}`)
				case strings.Contains(r.URL.Path, "/rulesets/"):
					_, _ = fmt.Fprint(w, `{}`)
				case strings.Contains(r.URL.Path, "/contents/"):
					_, _ = fmt.Fprintf(w, `{"path":".github/workflows/ci.yaml","sha":"ba154fdda5941261502365df99bc12b9557332ab","encoding":"base64","content":%q}`, base64.StdEncoding.EncodeToString([]byte("on: pull_request\njobs: {}\n")))
				case strings.HasSuffix(r.URL.Path, "/rules/branches/main"):
					_, _ = fmt.Fprint(w, `[]`)
				case strings.HasSuffix(r.URL.Path, "/branches/main/protection"):
					w.WriteHeader(http.StatusNotFound)
					_, _ = fmt.Fprint(w, `{"message":"Branch not protected","status":"404"}`)
				case strings.HasSuffix(r.URL.Path, "/attempts/1/jobs"):
					_, _ = fmt.Fprint(w, `{"total_count":0,"jobs":[]}`)
				case strings.HasSuffix(r.URL.Path, "/attempts/1"), r.URL.Path == "/repos/acme/widgets/actions/runs/101":
					_ = json.NewEncoder(w).Encode(fixture.Run)
				default:
					t.Errorf("unexpected request %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			t.Setenv("DISPATCH_URL", server.URL)
			args := []string{sub, "--repo", "acme/widgets", "--github-api", server.URL}
			switch sub {
			case "staging":
				args = append(args, "--actions-config", "testdata/staging/actions.json", "--run", "101", "--sha", fixture.ExpectedSHA)
			case "required-set":
				args = append(args, "--profile", "cutover", "--before", filepath.Join("testdata", "required-set", "profile-cutover.json"))
				args = append(args, legionRequiredSetFlags()...)
			}
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), args, &stdout, &stderr); code != 3 || strings.Contains(stdout.String(), "PASS") {
				t.Fatalf("exit=%d stdout=%s stderr=%s", code, &stdout, &stderr)
			}
			if sub == "required-set" && !strings.Contains(stderr.String(), "enumerated no rules") {
				t.Fatalf("an empty ruleset is not reported as such: %s", &stderr)
			}
		})
	}
}

func TestGoalPassesOverTheVerdictJob(t *testing.T) {
	var downloaded []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/attempts/1/jobs"):
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 2, "jobs": []any{
				map[string]any{"id": 10, "name": "decide group", "status": "completed", "conclusion": "failure", "check_run_url": "https://api.github.com/check-runs/10"},
				map[string]any{"id": 20, "name": "ci-ok", "status": "completed", "conclusion": "failure", "check_run_url": "https://api.github.com/check-runs/20"},
			}})
		case strings.HasSuffix(r.URL.Path, "/actions/runs/1"), strings.HasSuffix(r.URL.Path, "/attempts/1"):
			_, _ = fmt.Fprint(w, `{"id":1,"run_attempt":1,"path":".github/workflows/group-tests.yml","status":"completed","conclusion":"failure"}`)
		case strings.HasSuffix(r.URL.Path, "/artifacts"):
			_, _ = fmt.Fprint(w, `{"total_count":2,"artifacts":[{"id":10,"name":"bazel-failed-10"},{"id":20,"name":"bazel-failed-20"}]}`)
		case strings.HasSuffix(r.URL.Path, "/zip"):
			downloaded = append(downloaded, r.URL.Path)
			z := zip.NewWriter(w)
			f, _ := z.Create("failed-targets.json")
			_, _ = fmt.Fprint(f, `{"version":1,"complete":true}`)
			_ = z.Close()
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	c := apiClient{http: server.Client(), github: server.URL}
	actions := mergebot.StagingConfig{Workflow: "group-tests.yml", VerdictJob: "decide group", SingleJob: "single runner"}
	evidence, err := c.evidence(t.Context(), "acme/widgets", 1, actions, "", "")
	if err != nil || len(evidence.FailedTargets) != 1 || evidence.FailedTargets["20"] == nil ||
		len(downloaded) != 1 || !strings.Contains(downloaded[0], "/20/zip") {
		t.Fatalf("evidence=%+v downloads=%v err=%v; want only leg 20", evidence, downloaded, err)
	}
}

const (
	oneJobFixtureRun = "50944622511"
	oneJobFixtureSHA = "7cce7e776e7c22138159ad387142005e4ea56dd0"
	oneJobFixtureID  = "157268913349"
	oneJobAbortedBEP = `{"id":{"started":{}},"started":{"uuid":"73c2a8d8-a332-42af-9736-29929f1938e7","command":"build"}}
{"id":{"buildMetadata":{}},"buildMetadata":{"metadata":{"COMMIT_SHA":"7cce7e776e7c22138159ad387142005e4ea56dd0"}}}
{"id":{"structuredCommandLine":{"commandLineLabel":"canonical"}},"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":[{"optionName":"remote_cache","optionValue":"grpcs://cache.example"},{"optionName":"remote_upload_local_results","optionValue":"true"}]}}]}}
{"id":{"buildFinished":{}},"aborted":{"reason":"OUT_OF_MEMORY"}}
{"id":{"targetCompleted":{"label":"//packages/daemon/internal/workflow/workflowtest:workflowtest"}},"aborted":{"reason":"OUT_OF_MEMORY"},"lastMessage":true}
`
)

func oneJobEvidenceServer(t *testing.T, runID, head, artifactID, jobs, artifacts string, entries ...[2]string) *httptest.Server {
	t.Helper()
	runPath := "/repos/cybermonklabs/legion/actions/runs/" + runID
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case runPath, runPath + "/attempts/1":
			_, _ = fmt.Fprintf(w, `{"id":%s,"run_attempt":1,"event":"pull_request","path":".github/workflows/ci.yaml","head_sha":%q,"head_branch":"infra-6469/least-ci","actor":{"login":"sjawhar-agent[bot]","id":329211056},"triggering_actor":{"login":"sjawhar-agent[bot]","id":329211056},"status":"completed","conclusion":"failure"}`, runID, head)
		case runPath + "/attempts/1/jobs":
			_, _ = fmt.Fprint(w, jobs)
		case runPath + "/artifacts":
			_, _ = fmt.Fprint(w, artifacts)
		case "/repos/cybermonklabs/legion/actions/artifacts/" + artifactID + "/zip":
			if len(entries) == 0 {
				t.Errorf("unexpected artifact download %s", r.URL)
				http.NotFound(w, r)
				return
			}
			z := zip.NewWriter(w)
			for _, entry := range entries {
				f, err := z.Create(entry[0])
				if err == nil {
					_, err = fmt.Fprint(f, entry[1])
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
}

const oneJobFixtureJobs = `{"total_count":1,"jobs":[{"id":157268913349,"name":"ci","status":"completed","conclusion":"failure","run_id":50944622511,"run_attempt":1,"head_sha":"7cce7e776e7c22138159ad387142005e4ea56dd0","steps":[{"name":"Build and test","number":6,"status":"completed","conclusion":"failure"},{"name":"Collect failed test reports","number":7,"status":"completed","conclusion":"success"}]}]}`
const oneJobFixtureArtifacts = `{"total_count":1,"artifacts":[{"id":17502006780,"name":"bazel-bep","size_in_bytes":26591917,"expired":false,"workflow_run":{"id":50944622511,"head_sha":"7cce7e776e7c22138159ad387142005e4ea56dd0"}}]}`

func TestStagingCollectsOneJobBazelEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, jobs, artifacts string
		entries               [][2]string
		collectError, unknown string
		failedJob             bool
	}{
		{
			name: "failed job and aborted build", jobs: oneJobFixtureJobs, artifacts: oneJobFixtureArtifacts,
			entries: [][2]string{{"bep.json", oneJobAbortedBEP}}, unknown: "incomplete", failedJob: true,
		},
		{
			name: "wrong root entry", jobs: oneJobFixtureJobs, artifacts: oneJobFixtureArtifacts,
			entries: [][2]string{{"ordinary/bep.json", oneJobAbortedBEP}}, collectError: "bep.json",
		},
		{
			name: "wrong artifact", jobs: oneJobFixtureJobs,
			artifacts: strings.Replace(oneJobFixtureArtifacts, `"bazel-bep"`, `"other-bep"`, 1),
			unknown:   "bazel-bep", failedJob: true,
		},
		{
			name: "wrong job", jobs: strings.Replace(oneJobFixtureJobs, `"ci"`, `"ci (dispatch)"`, 1),
			artifacts: oneJobFixtureArtifacts,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := oneJobEvidenceServer(t, oneJobFixtureRun, oneJobFixtureSHA, "17502006780", tc.jobs, tc.artifacts, tc.entries...)
			defer server.Close()
			c := &apiClient{http: server.Client(), github: server.URL}
			o := options{repo: "cybermonklabs/legion", run: 50944622511, sha: oneJobFixtureSHA, actions: fixtureActions(t)}
			var evidence stagingRecord
			err := collectStaging(t.Context(), c, o, &evidence)
			if tc.collectError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.collectError) {
					t.Fatalf("collection error = %v, want %q", err, tc.collectError)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			out := checkStaging(&evidence, o)
			if tc.failedJob {
				if !strings.Contains(strings.Join(out.failures, "\n"), "required job ci ("+oneJobFixtureID+") completed with failure") {
					t.Errorf("failures = %q, want the failed ci job", out.failures)
				}
			} else if !strings.Contains(strings.Join(out.failures, "\n"), "missing job") {
				t.Errorf("failures = %q, want a missing verdict", out.failures)
			}
			if tc.unknown != "" && !strings.Contains(strings.Join(out.unknown, "\n"), tc.unknown) {
				t.Errorf("unknown = %q, want %q", out.unknown, tc.unknown)
			}
			cache, found := evidence.Caches["bazel-bep"]
			if tc.name == "failed job and aborted build" {
				if len(cache.Invocations) != 1 || cache.Invocations[0].Command != "build" ||
					cache.Invocations[0].Options["remote_upload_local_results"] != "true" ||
					cache.Identity.HeadSHA != oneJobFixtureSHA {
					t.Errorf("cache evidence = %+v, want the aborted build's cache invocation", cache)
				}
			} else if found {
				t.Error("unrelated evidence was accepted for the new layout")
			}
		})
	}
}

func TestStagingSingleJobSharesBazelBEPValidation(t *testing.T) {
	const start = `{"started":{"uuid":"invocation-1","command":"test"}}
{"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":[{"optionName":"remote_cache","optionValue":"grpcs://cache.example"},{"optionName":"remote_upload_local_results","optionValue":"true"}]}}]}}
`
	const clean = start + `{"finished":{"exitCode":{"name":"SUCCESS","code":0}}}
{"lastMessage":true}
`
	for _, tc := range []struct {
		name, stream, fault string
		code                int
	}{
		{"complete", clean, "", 0},
		{"contradictory exit code", start + `{"finished":{"exitCode":{"name":"BUILD_FAILURE","code":0}},"lastMessage":true}`, "contradictory exit code", 3},
		{"event after last message", clean + `{"progress":{}}`, "data after lastMessage", 3},
		{"aborted build", oneJobAbortedBEP, "incomplete Bazel invocation evidence", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invocation, err := runner.ReadBazelBEP(strings.NewReader(tc.stream))
			if tc.code == 0 {
				if err != nil || invocation.Command != "test" || invocation.ExitCode != 0 {
					t.Fatalf("complete Bazel invocation = %+v, error = %v", invocation, err)
				}
			} else if !errors.Is(err, runner.ErrIncompleteBazelBEP) {
				t.Fatalf("incomplete Bazel invocation = %+v, error = %v", invocation, err)
			}

			fixture := readFixture[stagingRecord](t, "staging", "synthetic-pass")
			fixture.Jobs = []job{{ID: 1, Name: "ci", Status: "completed", Conclusion: "success"}}
			fixture.Caches = map[string]stagingCache{
				"bazel-bep": {Identity: cacheIdentity{RunID: fixture.Run.ID, HeadSHA: fixture.Run.HeadSHA}},
			}
			handle := stagingLiveHandler(t, fixture)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/acme/widgets/actions/artifacts/601/zip" {
					handle(w, r)
					return
				}
				archive := zip.NewWriter(w)
				f, err := archive.Create("bep.json")
				if err == nil {
					_, err = fmt.Fprint(f, tc.stream)
				}
				if err != nil {
					t.Error(err)
				}
				if err := archive.Close(); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()

			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"staging", "--actions-config", "testdata/staging/actions.json", "--repo", "acme/widgets", "--run", "101", "--sha", fixture.ExpectedSHA, "--github-api", server.URL}, &stdout, &stderr)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, stdout.String()+stderr.String())
		})
	}
}

func TestGoalReadsOneJobBazelEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, jobs, artifacts string
		entries               [][2]string
		want                  string
	}{
		{
			name: "aborted build", jobs: oneJobFixtureJobs, artifacts: oneJobFixtureArtifacts,
			entries: [][2]string{{"bep.json", oneJobAbortedBEP}}, want: "bep.json",
		},
		{
			name: "not completed", jobs: strings.Replace(oneJobFixtureJobs, `"status":"completed"`, `"status":"in_progress"`, 1),
			artifacts: oneJobFixtureArtifacts, want: "not completed",
		},
		{
			name: "Bazel step did not fail", jobs: strings.Replace(oneJobFixtureJobs, `"number":6,"status":"completed","conclusion":"failure"`, `"number":6,"status":"completed","conclusion":"success"`, 1),
			artifacts: oneJobFixtureArtifacts, want: "Build and test",
		},
		{
			name: "wrong artifact", jobs: oneJobFixtureJobs,
			artifacts: strings.Replace(oneJobFixtureArtifacts, `"bazel-bep"`, `"bazel-failed-157268913349"`, 1),
			want:      "bazel-bep",
		},
		{
			name: "wrong artifact head", jobs: oneJobFixtureJobs,
			artifacts: strings.Replace(oneJobFixtureArtifacts, oneJobFixtureSHA, strings.Repeat("a", 40), 1),
			want:      "head",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := oneJobEvidenceServer(t, oneJobFixtureRun, oneJobFixtureSHA, "17502006780", tc.jobs, tc.artifacts, tc.entries...)
			defer server.Close()
			c := &apiClient{http: server.Client(), github: server.URL}
			e, err := c.evidence(t.Context(), "cybermonklabs/legion", 50944622511, *fixtureActions(t), "", "")
			if err == nil || !strings.Contains(err.Error(), "job ci") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("evidence = %+v, error = %v; want job ci and %q", e, err, tc.want)
			}
			if len(e.Jobs) != 1 || e.Jobs[0].Conclusion != "failure" || len(e.FailedTargets) != 0 {
				t.Fatalf("evidence = %+v, want failed job and no attributed test failures", e)
			}
		})
	}
}

func TestGoalReplayDoesNotSkipFailedCI(t *testing.T) {
	r := goalWeekRecord(t)
	goalFailedJob(nil)(r)
	e := &r.Landed[0].Evidence
	e.Jobs[0].Name, e.Jobs[0].Status = "ci", "completed"
	e.Jobs = e.Jobs[:1]
	e.Run.Path = ".github/workflows/ci.yaml"
	out := checkGoal(r, options{})
	if !strings.Contains(strings.Join(out.failures, "\n"), "despite failed one-job CI") {
		t.Fatalf("failures = %q, want a refusal to land on a known red job even without Bazel evidence", out.failures)
	}
}

const oneJobFailedTestBEP = `{"id":{"started":{}},"children":[{"buildMetadata":{}},{"structuredCommandLine":{"commandLineLabel":"canonical"}},{"targetConfigured":{"label":"//tools/tagged-tests:ci_acceptance_failure"}},{"buildFinished":{}}],"started":{"uuid":"d6250b80-231d-4d24-9bd9-f634c58ce028","command":"test"}}
{"id":{"buildMetadata":{}},"buildMetadata":{"metadata":{"COMMIT_SHA":"90d9faa641dc8bfcc06b3d80a61106bd11ebc583"}}}
{"id":{"structuredCommandLine":{"commandLineLabel":"canonical"}},"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":[{"optionName":"remote_cache","optionValue":"grpcs://cache.example"},{"optionName":"remote_upload_local_results","optionValue":"true"}]}}]}}
{"id":{"targetConfigured":{"label":"//tools/tagged-tests:ci_acceptance_failure"}},"children":[{"targetCompleted":{"label":"//tools/tagged-tests:ci_acceptance_failure","configuration":{"id":"575949d5cf8d54b80183e22518946a8576bc4690d3fa6356c97be416ca2b54a8"}}}],"configured":{"testSize":"SMALL"}}
{"id":{"targetCompleted":{"label":"//tools/tagged-tests:ci_acceptance_failure","configuration":{"id":"575949d5cf8d54b80183e22518946a8576bc4690d3fa6356c97be416ca2b54a8"}}},"children":[{"testResult":{"label":"//tools/tagged-tests:ci_acceptance_failure","run":1,"shard":1,"attempt":1,"configuration":{"id":"575949d5cf8d54b80183e22518946a8576bc4690d3fa6356c97be416ca2b54a8"}}},{"testSummary":{"label":"//tools/tagged-tests:ci_acceptance_failure","configuration":{"id":"575949d5cf8d54b80183e22518946a8576bc4690d3fa6356c97be416ca2b54a8"}}}],"completed":{"success":true}}
{"id":{"testResult":{"label":"//tools/tagged-tests:ci_acceptance_failure","run":1,"shard":1,"attempt":1,"configuration":{"id":"575949d5cf8d54b80183e22518946a8576bc4690d3fa6356c97be416ca2b54a8"}}},"testResult":{"status":"FAILED"}}
{"id":{"testSummary":{"label":"//tools/tagged-tests:ci_acceptance_failure","configuration":{"id":"575949d5cf8d54b80183e22518946a8576bc4690d3fa6356c97be416ca2b54a8"}}},"testSummary":{"overallStatus":"FAILED","totalRunCount":1,"runCount":1,"attemptCount":1}}
{"id":{"buildFinished":{}},"children":[{"buildMetrics":{}}],"finished":{"exitCode":{"name":"TESTS_FAILED","code":3}}}
{"id":{"buildMetrics":{}},"buildMetrics":{},"lastMessage":true}
`

const oneJobFailureRun = 50950708441
const oneJobFailureHead = "90d9faa641dc8bfcc06b3d80a61106bd11ebc583"

func oneJobFailedTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	return oneJobFailedTestServerListing(t, `{"total_count":1,"jobs":[{"id":157289092452,"name":"ci","status":"completed","conclusion":"failure","steps":[{"name":"Build and test","number":6,"status":"completed","conclusion":"failure"}]}]}`)
}

func oneJobFailedTestServerListing(t *testing.T, jobs string) *httptest.Server {
	t.Helper()
	const artifactID = "17501867181"
	const artifacts = `{"total_count":1,"artifacts":[{"id":17501867181,"name":"bazel-bep","size_in_bytes":4232955,"expired":false,"workflow_run":{"id":50950708441,"head_sha":"90d9faa641dc8bfcc06b3d80a61106bd11ebc583"}}]}`
	return oneJobEvidenceServer(t, "50950708441", oneJobFailureHead, artifactID, jobs, artifacts,
		[2]string{"bep.json", oneJobFailedTestBEP},
		[2]string{"build.json", "not the test run"},
		[2]string{"failed-tests/tools/tagged-tests/ci_acceptance_failure/test.log", "not read as failure evidence"},
	)
}

// TestGoalReadsTheSingleJobBesideOtherJobs: a run of the one-job workflow can list other jobs beside
// its configured single job. The goal check reads the single job by name: its failed test is the
// run's evidence beside a passed or skipped job, and a landing on a run whose single job passed
// beside a failed job, the exempt job too, is a landing despite a failed run. The report job is
// the exception: a run that did not pass in that job alone lands the staging. A run that lists two
// jobs of that name is refused by the evidence read itself, before any judgment of it.
func TestGoalReadsTheSingleJobBesideOtherJobs(t *testing.T) {
	const label = "//tools/tagged-tests:ci_acceptance_failure"
	const failedCI = `{"id":157289092452,"name":"ci","status":"completed","conclusion":"failure","steps":[{"name":"Build and test","number":6,"status":"completed","conclusion":"failure"}]}`
	const passedCI = `{"id":157289092452,"name":"ci","status":"completed","conclusion":"success","steps":[{"name":"Build and test","number":6,"status":"completed","conclusion":"success"}]}`
	report := func(conclusion string) string {
		return fmt.Sprintf(`{"id":157289092453,"name":"report","status":"completed","conclusion":%q,"steps":[]}`, conclusion)
	}
	const exemptFailed = `{"id":157289092453,"name":"private-names","status":"completed","conclusion":"failure","steps":[]}`
	listing := func(jobs ...string) string {
		return fmt.Sprintf(`{"total_count":%d,"jobs":[%s]}`, len(jobs), strings.Join(jobs, ","))
	}
	for _, tc := range []struct {
		name, jobs string
		target     bool
		// ended, when set, is the conclusion of the run and of its job report, in place of the
		// served failure.
		ended string
		// run, when set, is the conclusion of the run alone, in place of the served failure.
		run   string
		clean bool
	}{
		{name: "a failed test beside a passed job", jobs: listing(report("success"), failedCI), target: true},
		{name: "a failed test beside a skipped job", jobs: listing(failedCI, report("skipped")), target: true},
		{name: "a passed single job beside a failed report job", jobs: listing(passedCI, report("failure")), clean: true},
		{name: "a passed single job beside a cancelled report job", jobs: listing(passedCI, report("failure")), ended: "cancelled", clean: true},
		{name: "a passed single job beside a cancelled report job in a failed run", jobs: listing(passedCI, report("cancelled")), clean: true},
		{name: "a passed single job beside a timed-out report job in a failed run", jobs: listing(passedCI, report("timed_out")), clean: true},
		{name: "a passed single job beside a timed-out report job", jobs: listing(passedCI, report("failure")), ended: "timed_out", clean: true},
		{name: "a passed single job beside a passed job", jobs: listing(passedCI, report("failure")), ended: "success", clean: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := oneJobFailedTestServerListing(t, tc.jobs)
			defer server.Close()
			c := &apiClient{http: server.Client(), github: server.URL}
			e, err := c.evidence(t.Context(), "cybermonklabs/legion", oneJobFailureRun, *fixtureActions(t), "", "")
			if err != nil {
				t.Fatal(err)
			}
			if tc.ended != "" {
				e.Run.Conclusion = tc.ended
				e.Jobs[slices.IndexFunc(e.Jobs, func(j job) bool { return j.Name == "report" })].Conclusion = tc.ended
			}
			if tc.run != "" {
				e.Run.Conclusion = tc.run
			}
			got := e.FailedTargets["157289092452"]
			if tc.target != (got != nil) || len(e.FailedTargets) > 1 || got != nil && (len(got.Targets) != 1 || got.Targets[0].Label != label) {
				t.Fatalf("evidence = %+v; want the single job's failed target %s: %t", e.FailedTargets, label, tc.target)
			}
			r := goalWeekRecord(t)
			land := r.Landed[0]
			land.Evidence = e
			var out result
			goalCheckEvidence(r, land, "staging run", nil, &out)
			summary := strings.Join(out.summary, "\n")
			if tc.clean {
				if len(out.failures) != 0 || len(out.unknown) != 0 {
					t.Fatalf("failures = %q, unknown = %q; want a clean landing on a passed run", out.failures, out.unknown)
				}
				return
			}
			if len(out.failures) != 1 || !strings.Contains(out.failures[0], "despite failed one-job CI run 50950708441") || len(out.unknown) != 0 ||
				strings.Contains(summary, label) != tc.target {
				t.Fatalf("failures = %q, unknown = %q, summary = %q; want a landing despite the failed run, naming %s: %t", out.failures, out.unknown, out.summary, label, tc.target)
			}
		})
	}
}

// The exempt job runs in the split workflow, not beside the single job: a staging run that lists
// it has a layout no reader of this check knows, so the evidence is unread rather than judged.
func TestGoalLeavesTheExemptJobBesideTheSingleJobUnread(t *testing.T) {
	t.Parallel()
	const passedCI = `{"id":157289092452,"name":"ci","status":"completed","conclusion":"success","steps":[{"name":"Build and test","number":6,"status":"completed","conclusion":"success"}]}`
	const exemptFailed = `{"id":157289092453,"name":"private-names","status":"completed","conclusion":"failure","steps":[]}`
	server := oneJobFailedTestServerListing(t, fmt.Sprintf(`{"total_count":2,"jobs":[%s,%s]}`, passedCI, exemptFailed))
	defer server.Close()
	c := &apiClient{http: server.Client(), github: server.URL}
	_, err := c.evidence(t.Context(), "cybermonklabs/legion", oneJobFailureRun, *fixtureActions(t), "", "")
	if err == nil || !strings.Contains(err.Error(), `does not list the configured job "ci" exactly once`) {
		t.Fatalf("evidence error = %v; want the run's layout refused", err)
	}
}

func TestMainCacheContextReadsTheJobBesideOtherJobs(t *testing.T) {
	t.Parallel()
	ended := func(name, conclusion string) job {
		return job{ID: 1, Name: name, Status: "completed", Conclusion: conclusion}
	}
	for _, tc := range []struct {
		name string
		jobs []job
		want []string
	}{
		{"the job alone failed", []job{ended("ci", "failure")}, []string{"bazel-bep"}},
		{"the job failed beside a passed job", []job{ended("report", "success"), ended("ci", "failure")}, []string{"bazel-bep"}},
		{"the job passed beside a failed job", []job{ended("ci", "success"), ended("report", "failure")}, nil},
		{"the job listed twice", []job{ended("ci", "failure"), ended("ci", "failure")}, nil},
		{"legs of the job failed", []job{ended("ci (1)", "failure"), ended("ci (2)", "failure"), ended("report", "failure")}, []string{"bazel-bep-1", "bazel-bep-2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := failedMainCacheArtifacts(tc.jobs, "ci"); !slices.Equal(got, tc.want) {
				t.Fatalf("artifacts = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestStagingReadsCompletedOneJobBazelEvidence(t *testing.T) {
	const failedCI = `{"id":157289092452,"name":"ci","status":"completed","conclusion":"failure","steps":[{"name":"Build and test","number":6,"status":"completed","conclusion":"failure"}]}`
	for _, tc := range []struct{ name, jobs string }{
		{"the single job alone", `{"total_count":1,"jobs":[` + failedCI + `]}`},
		{"the single job beside a passed job", `{"total_count":2,"jobs":[{"id":157289092453,"name":"report","status":"completed","conclusion":"success","steps":[]},` + failedCI + `]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := oneJobFailedTestServerListing(t, tc.jobs)
			defer server.Close()
			c := &apiClient{http: server.Client(), github: server.URL}
			o := options{repo: "cybermonklabs/legion", run: oneJobFailureRun, sha: oneJobFailureHead, actions: fixtureActions(t)}
			var evidence stagingRecord
			if err := collectStaging(t.Context(), c, o, &evidence); err != nil {
				t.Fatal(err)
			}
			out := checkStaging(&evidence, o)
			if len(out.unknown) != 0 || !strings.Contains(strings.Join(out.failures, "\n"), "required job ci (157289092452) completed with failure") {
				t.Fatalf("failures = %q, unknown = %q; want a failed ci job with readable cache evidence", out.failures, out.unknown)
			}
		})
	}
}

func TestGoalAttributesOneJobFailedTargetWithoutInventingAnInputKey(t *testing.T) {
	server := oneJobFailedTestServer(t)
	defer server.Close()
	c := &apiClient{http: server.Client(), github: server.URL}
	e, err := c.evidence(t.Context(), "cybermonklabs/legion", oneJobFailureRun, *fixtureActions(t), "", "")
	if err != nil {
		t.Fatal(err)
	}
	const label = "//tools/tagged-tests:ci_acceptance_failure"
	got := e.FailedTargets["157289092452"]
	if got == nil || len(got.Targets) != 1 || got.Targets[0].Label != label ||
		got.Targets[0].Status != "FAILED" || len(got.Targets[0].FailedInputKeys) != 0 {
		t.Fatalf("ci job evidence = %+v, want %s failed without an input key", got, label)
	}
	r := goalWeekRecord(t)
	land := r.Landed[0]
	land.Evidence = e
	var out result
	goalCheckEvidence(r, land, "staging run", nil, &out)
	if len(out.failures) != 1 || !strings.Contains(strings.Join(out.summary, "\n"), label) {
		t.Fatalf("failures = %q, summary = %q; want red job and failed label %s without inferring input keys", out.failures, out.summary, label)
	}
}

func TestGoalRejectsOneJobEvidenceReplacedDuringRead(t *testing.T) {
	evidence := oneJobFailedTestServer(t)
	defer evidence.Close()
	var downloaded atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/cybermonklabs/legion/actions/artifacts/17501867181/zip":
			downloaded.Store(true)
		case "/repos/cybermonklabs/legion/actions/runs/50950708441":
			if downloaded.Load() {
				_, _ = fmt.Fprint(w, `{"id":50950708441,"run_attempt":2}`)
				return
			}
		}
		evidence.Config.Handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	c := &apiClient{http: server.Client(), github: server.URL}
	got, err := c.evidence(t.Context(), "cybermonklabs/legion", oneJobFailureRun, *fixtureActions(t), "", "")
	if err == nil || !strings.Contains(err.Error(), "attempt 2") || len(got.FailedTargets) != 0 {
		t.Fatalf("evidence = %+v, error = %v; want a refusal to attribute a replaced artifact", got, err)
	}
}

func TestStagingRetainsLegEvidenceWhenCIOKIsPresent(t *testing.T) {
	r := readFixture[stagingRecord](t, "staging", "synthetic-pass")
	r.Jobs = append(r.Jobs, job{ID: 333, Name: "ci", Status: "completed", Conclusion: "success"})
	for i := range r.Jobs {
		if r.Jobs[i].Name == "ci-ok" {
			r.Jobs[i].Conclusion = "failure"
		}
	}
	r.Caches["bazel-bep"] = stagingCache{}
	out := checkStaging(&r, options{})
	if len(out.unknown) != 0 || len(out.failures) != 1 || !strings.Contains(out.failures[0], "required job ci-ok") {
		t.Fatalf("failures = %q, unknown = %q; want only the ci-ok failure with the leg evidence readable", out.failures, out.unknown)
	}
}

func TestGoalDoesNotReadAnAmbiguousCIJobLayout(t *testing.T) {
	jobs := `{"total_count":2,"jobs":[{"id":1,"name":"ci","status":"completed","conclusion":"success"},{"id":2,"name":"ci","status":"completed","conclusion":"success"}]}`
	server := oneJobEvidenceServer(t, oneJobFixtureRun, oneJobFixtureSHA, "17502006780", jobs, "")
	defer server.Close()
	c := &apiClient{http: server.Client(), github: server.URL}
	e, err := c.evidence(t.Context(), "cybermonklabs/legion", 50944622511, *fixtureActions(t), "", "")
	if err == nil || !strings.Contains(err.Error(), `does not list the configured job "ci" exactly once`) || len(e.Jobs) != 2 {
		t.Fatalf("evidence = %+v, error = %v; want an ambiguous ci layout error", e, err)
	}
}
