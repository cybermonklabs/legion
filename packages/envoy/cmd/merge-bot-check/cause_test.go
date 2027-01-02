package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const (
	incidentStaging = "01a2a1b1-9c39-76c4-a3cc-76d44820400d"
	incidentRun     = 51271110132
	incidentBaseRun = 51269423827
	incidentHead    = "c0426cbaa99465f6eea2b92969d42a7a1df99e5b"
	incidentBase    = "c9b3c10d15566cdb726721ac7e0c70fc69d2ef8e"
	incidentMember  = "0123456789012345678901234567890123456789"
	incidentMD      = "README.md"
	incidentBuild   = "packages/design/BUILD.bazel"
	incidentTarget  = "//:gazelle_test"
	incidentLeg     = "test-arm64 (10)"
	incidentPart    = "packages/design/BUILD.bazel\n@@ -30,7 +30,10 @@\n bun_script_test(\n     name = \"consumer_browser\",\n+    command = ["
)

func incidentFailedTargets() *mergebot.FailedTargetsFile {
	return &mergebot.FailedTargetsFile{
		Version: 2, GlobalNames: []string{"go.mod"}, Packages: []string{"", "packages/design"},
		BazelOptions: []string{"--config=ci"}, LegDefects: &[]string{},
		Targets: []mergebot.FailedTarget{{Label: incidentTarget, Status: "FAILED", Inputs: []string{incidentMD, incidentBuild},
			WholeTree: true, NamedPaths: []string{incidentBuild}, Records: []string{incidentPart}, Defects: []string{"no-sandbox"}}},
	}
}

func incidentArtifact(t *testing.T, file *mergebot.FailedTargetsFile) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, err := z.Create(mergebot.FailedTargetsName)
	if err == nil {
		err = json.NewEncoder(w).Encode(file)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestCauseMembersTakeAFullCommitIDOfEitherFormat(t *testing.T) {
	for _, tc := range []struct {
		head  string
		taken bool
	}{
		{head: strings.Repeat("a", 40), taken: true},
		{head: strings.Repeat("a", 64), taken: true},
		{head: strings.Repeat("a", 39)},
		{head: strings.Repeat("a", 41)},
		{head: strings.Repeat("a", 63)},
		{head: strings.Repeat("a", 65)},
		{head: strings.Repeat("A", 64)},
		{head: strings.Repeat("g", 64)},
	} {
		members, err := parseCauseMembers("12269@" + tc.head)
		if taken := err == nil && len(members) == 1 && members[0].head == tc.head; taken != tc.taken {
			t.Errorf("--members 12269@%s: members %+v, error %v; want taken %t", tc.head, members, err, tc.taken)
		}
	}
}

func TestCauseReplaysRecordedStaging(t *testing.T) {
	replayRecordedStaging(t, incidentHead, incidentBase, incidentMember)
}

func TestCauseReplaysTheRecordedStagingOfASHA256Repository(t *testing.T) {
	rest := strings.Repeat("0", 24)
	replayRecordedStaging(t, incidentHead+rest, incidentBase+rest, incidentMember+rest)
}

func replayRecordedStaging(t *testing.T, stagingHead, baseHead, member string) {
	t.Helper()
	baseFile := incidentFailedTargets()
	stagedFile := incidentFailedTargets()
	baseZip, stagedZip := incidentArtifact(t, baseFile), incidentArtifact(t, stagedFile)
	const repoPath = "/repos/cybermonklabs/legion"
	const actions = `{"workflow":"ci.yaml","verdictJob":"ci-ok","failedTargetsStep":"Judge this leg"}`
	stagingRunPath := fmt.Sprintf("%s/actions/runs/%d", repoPath, incidentRun)
	baseRunPath := fmt.Sprintf("%s/actions/runs/%d", repoPath, incidentBaseRun)
	// A second operator's staging prefix: the command reads the bot's own tail, the staging and
	// the push number, and never the prefix the operator gave the bot.
	branch := "operator/verify/" + incidentStaging + "/1"
	var origin string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch p := req.URL.Path; p {
		case stagingRunPath + "/attempts/1":
			fmt.Fprintf(w, `{"id":%d,"head_sha":%q,"head_branch":%q,"event":"push","path":".github/workflows/ci.yaml","repository":{"full_name":"cybermonklabs/legion"},"status":"completed","conclusion":"failure","run_attempt":1,"created_at":"2026-12-23T06:58:30Z"}`, incidentRun, stagingHead, branch)
		case baseRunPath + "/attempts/1":
			fmt.Fprintf(w, `{"id":%d,"head_sha":%q,"head_branch":"main","event":"workflow_dispatch","path":".github/workflows/ci.yaml","repository":{"full_name":"cybermonklabs/legion"},"status":"completed","conclusion":"failure","run_attempt":1}`, incidentBaseRun, baseHead)
		case stagingRunPath + "/attempts/1/jobs", baseRunPath + "/attempts/1/jobs":
			check, head := int64(158392847779), stagingHead
			if p == baseRunPath+"/attempts/1/jobs" {
				check, head = 158392847780, baseHead
			}
			fmt.Fprintf(w, `{"total_count":1,"jobs":[{"id":%d,"name":%q,"head_sha":%q,"check_run_url":%q,"status":"completed","conclusion":"failure","steps":[{"name":"Judge this leg","status":"completed","conclusion":"failure","number":1}]}]}`, check, incidentLeg, head, fmt.Sprintf("%s%s/check-runs/%d", origin, repoPath, check))
		case stagingRunPath + "/artifacts", baseRunPath + "/artifacts":
			id, run, check, archive := 901, int64(incidentRun), int64(158392847779), stagedZip
			if p == baseRunPath+"/artifacts" {
				id, run, check, archive = 902, incidentBaseRun, 158392847780, baseZip
			}
			fmt.Fprintf(w, `{"total_count":1,"artifacts":[{"id":%d,"name":"bazel-failed-%d","size_in_bytes":%d,"digest":"sha256:%x","workflow_run":{"id":%d}}]}`, id, check, len(archive), sha256.Sum256(archive), run)
		case repoPath + "/actions/artifacts/901/zip", repoPath + "/actions/artifacts/902/zip":
			where := "/staged.zip"
			if strings.Contains(p, "/902/") {
				where = "/base.zip"
			}
			http.Redirect(w, req, origin+where, http.StatusFound)
		case "/staged.zip":
			_, _ = w.Write(stagedZip)
		case "/base.zip":
			_, _ = w.Write(baseZip)
		case repoPath + "/pulls/12269":
			fmt.Fprintf(w, `{"head":{"sha":%q},"base":{"ref":"main"},"state":"open","changed_files":1}`, member)
		case repoPath + "/pulls/12269/files":
			fmt.Fprintf(w, `[{"filename":%q,"status":"modified"}]`, incidentMD)
		case "/api/v2/merge-bot/staging":
			switch req.URL.Query().Get("day") {
			case "2026-12-23":
				_, _ = fmt.Fprint(w, `{"stagings":[]}`)
				return
			case "2026-12-24":
			default:
				t.Errorf("staging query: %s", req.URL)
			}
			fmt.Fprintf(w, `{"stagings":[{"id":%q,"sha":%q,"base_sha":%q,"members":[{"number":12269,"head":%q}],"pushes":[{"n":1,"run":%d,"base_runs":[{"run":%d,"attempt":1}]}]}]}`, incidentStaging, stagingHead, baseHead, member, incidentRun, incidentBaseRun)
		default:
			t.Errorf("unexpected read %s %s", req.Method, req.URL)
			http.NotFound(w, req)
		}
	}))
	defer server.Close()
	origin = server.URL
	t.Setenv("GH_TOKEN", "replay-test-token")
	t.Setenv("DISPATCH_URL", server.URL)
	t.Setenv("DISPATCH_TOKEN", "replay-test-token")
	record := filepath.Join(t.TempDir(), "cause.json")
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"cause", "--repo", "cybermonklabs/legion", "--github-api", server.URL,
		"--actions-config", writeAuditActions(t, actions), "--run", fmt.Sprint(incidentRun), "--members", "12269@" + member, "--record", record}, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), "//:gazelle_test") ||
		!strings.Contains(stdout.String(), "51269423827 attempt 1") || !strings.Contains(stdout.String(), "verdict: lands") {
		t.Fatalf("replay exit %d; want Gazelle omitted using base %d attempt 1, lands\nstdout: %s\nstderr: %s", code, incidentBaseRun, &stdout, &stderr)
	}
	want := stdout.String()
	stdout.Reset()
	stderr.Reset()
	if replay := run(t.Context(), []string{"cause", "--from-file", record}, &stdout, &stderr); replay != 0 || stdout.String() != want {
		t.Fatalf("replay exit %d, %s%s; want the verdict %q", replay, &stdout, &stderr, want)
	}
	for _, tc := range []struct {
		name  string
		flags []string
		code  int
		want  string
	}{
		{"repo", []string{"--repo", "other/widgets"}, 3, `UNKNOWN: --repo="other/widgets" differs from recorded "cybermonklabs/legion"`},
		{"run", []string{"--run", "100"}, 3, `UNKNOWN: --run "100" differs from the recorded run "51271110132"`},
		{"run_zero", []string{"--run=0"}, 2, "--run must be a positive workflow run ID"},
		{"run_negative", []string{"--run=-1"}, 2, "--run must be a positive workflow run ID"},
		{"attempt", []string{"--attempt", "2"}, 3, `UNKNOWN: --attempt "2" differs from the recorded attempt "1"`},
		{"attempt_zero", []string{"--attempt=0"}, 2, "--attempt must be a positive run attempt number"},
		{"attempt_negative", []string{"--attempt=-1"}, 2, "--attempt must be a positive run attempt number"},
		{"members", []string{"--members", "12270@" + member}, 3, `UNKNOWN: --members "12270@` + member + `" differs from the recorded members "12269@` + member + `"`},
		{"members_zero", []string{"--members", "0@" + member}, 2, "--members must list distinct pull requests as number@full-commit-SHA with positive pull request numbers"},
		{"members_negative", []string{"--members", "-1@" + member}, 2, "--members must list distinct pull requests as number@full-commit-SHA with positive pull request numbers"},
		{"members_empty", []string{"--members="}, 2, "--members must list distinct pull requests as number@full-commit-SHA with positive pull request numbers"},
		{"matching", []string{"--repo", "CYBERMONKLABS/LEGION", "--run", "51271110132", "--attempt", "1", "--members", "12269@" + member}, 0, "PASS: cause"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append([]string{"cause", "--from-file", record}, tc.flags...), &stdout, &stderr)
			text := stdout.String() + stderr.String()
			t.Logf("exit %d\n%s", code, text)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.want}, code, text)
		})
	}
	t.Run("one-job archive names a different staging base", func(t *testing.T) {
		var archive bytes.Buffer
		z := zip.NewWriter(&archive)
		stream, err := z.Create("bep.json")
		if err != nil {
			t.Fatal(err)
		}
		_, err = fmt.Fprintln(stream, `{"optionsParsed":{"cmdLine":["--repo_env=LEGION_BASE_SHA=`+member+`"]}}`)
		if err != nil {
			t.Fatal(err)
		}
		_, err = fmt.Fprint(stream, strings.Replace(oneJobFailedTestBEP, oneJobFailureHead, stagingHead, 1))
		if err != nil {
			t.Fatal(err)
		}
		counts, err := z.Create("oom-kills.json")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprint(counts, `{"vmstat":{"before":4,"after":4}}`); err != nil {
			t.Fatal(err)
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		var auditURL string
		audit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			switch req.URL.Path {
			case stagingRunPath:
				fmt.Fprintf(w, `{"id":%d,"head_sha":%q,"event":"push","run_attempt":1}`, incidentRun, stagingHead)
			case stagingRunPath + "/attempts/1/jobs":
				fmt.Fprintf(w, `{"total_count":1,"jobs":[{"id":1,"name":"ci","head_sha":%q,"check_run_url":%q,"status":"completed","conclusion":"failure","steps":[{"name":"Build and test","status":"completed","conclusion":"failure"}]}]}`, stagingHead, auditURL+repoPath+"/check-runs/1")
			case stagingRunPath + "/artifacts":
				fmt.Fprintf(w, `{"total_count":1,"artifacts":[{"id":903,"name":"bazel-bep","size_in_bytes":%d,"digest":"sha256:%x","workflow_run":{"id":%d,"head_sha":%q}}]}`, archive.Len(), sha256.Sum256(archive.Bytes()), incidentRun, stagingHead)
			case repoPath + "/actions/artifacts/903/zip":
				http.Redirect(w, req, auditURL+"/reader.zip", http.StatusFound)
			case "/reader.zip":
				_, _ = w.Write(archive.Bytes())
			case "/api/v2/merge-bot/staging":
				fmt.Fprintf(w, `{"stagings":[{"id":%q,"sha":%q,"base_sha":%q,"members":[{"number":12269,"head":%q}],"pushes":[{"n":1,"run":%d}]}]}`, incidentStaging, stagingHead, baseHead, member, incidentRun)
			default:
				server.Config.Handler.ServeHTTP(w, req)
			}
		}))
		defer audit.Close()
		auditURL = audit.URL
		t.Setenv("DISPATCH_URL", auditURL)
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), []string{"cause", "--repo", "cybermonklabs/legion", "--github-api", auditURL,
			"--actions-config", writeAuditActions(t, `{"workflow":"ci.yaml","verdictJob":"ci-ok","singleJob":"ci","failedTargetsStep":"Judge this leg","buildStep":"Build and test"}`),
			"--run", fmt.Sprint(incidentRun), "--members", "12269@" + member}, &stdout, &stderr)
		if code == 0 || !strings.Contains(stdout.String(), "//tools/tagged-tests:ci_acceptance_failure") ||
			!strings.Contains(stdout.String()+stderr.String(), "different comparison bases") {
			t.Fatalf("wrong staging base: exit %d\nstdout: %s\nstderr: %s", code, &stdout, &stderr)
		}
	})
}

func TestCauseReplaysLegacyMembers(t *testing.T) {
	r := causeRecord{
		Run:      workflowRun{ID: incidentRun, Attempt: 1},
		Changes:  []mergebot.MemberChange{{Number: 12269, Files: []string{incidentMD}}},
		Jobs:     []causeJob{{Name: incidentLeg, File: incidentFailedTargets()}},
		BaseRuns: []mergebot.BaseRun{{Run: incidentBaseRun, Attempt: 1}},
		BaseEvidence: []archivedBaseFile{{
			BaseRun: mergebot.BaseRun{Run: incidentBaseRun, Attempt: 1}, Job: incidentLeg, File: incidentFailedTargets(),
		}},
	}
	record := filepath.Join(t.TempDir(), "cause.json")
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record, b, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		members string
		code    int
		want    string
	}{
		{"different_number", "12270@" + incidentMember, 3, `UNKNOWN: --members "12270@` + incidentMember + `" differs from the recorded pull request numbers #12269. The record has no member heads to compare`},
		{"extra_number", "12269@" + incidentMember + ",12270@" + incidentMember, 3, `differs from the recorded pull request numbers #12269`},
		{"matching_number", "12269@" + incidentMember, 0, "PASS: cause"},
		{"omitted", "", 0, "PASS: cause"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			args := []string{"cause", "--from-file", record}
			if tc.members != "" {
				args = append(args, "--members", tc.members)
			}
			code := run(t.Context(), args, &stdout, &stderr)
			text := stdout.String() + stderr.String()
			t.Logf("exit %d\n%s", code, text)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.want}, code, text)
		})
	}
}

func TestCauseRefusesUnrecordedRerun(t *testing.T) {
	r := causeRecord{
		Run:      workflowRun{ID: incidentRun, Attempt: 2},
		Changes:  []mergebot.MemberChange{{Number: 12269, Files: []string{incidentMD}}},
		Jobs:     []causeJob{{Name: incidentLeg, File: incidentFailedTargets()}},
		BaseRuns: []mergebot.BaseRun{{Run: incidentBaseRun, Attempt: 1}},
		BaseEvidence: []archivedBaseFile{{
			BaseRun: mergebot.BaseRun{Run: incidentBaseRun, Attempt: 1}, Job: incidentLeg, File: incidentFailedTargets(),
		}},
	}
	got := checkCause(&r, options{})
	if len(got.unknown) != 1 || !strings.Contains(got.unknown[0], "only for attempt 1") {
		t.Fatalf("attempt 2 replay = %+v; want UNKNOWN because only attempt 1 has a recorded verdict", got)
	}
}

func TestGoalUsesOnlyRecordedBaseAttempts(t *testing.T) {
	const retained = "retained_failure_reads_main"
	const newFailure = "retained_failure_without_main_key"
	const service = "matching_attempt_beside_a_build_service_failure"
	const serviceIncomplete = "matching_attempt_beside_a_build_service_failure_with_a_leg_defect"
	const baseService = "failure_against_a_build_service_fault_of_the_base"
	const baseNoResult = "base_file_whose_bazel_exited_36"
	const baseUnknown = "base_file_whose_bazel_exited_33"
	known := mergebot.FailedTarget{Label: "//:known_test", Status: "FAILED", Inputs: []string{incidentMD}, Records: []string{"known part"}}
	for _, tc := range []struct {
		name    string
		attempt int
		part    string
		code    int
		fault   string
		nul     bool
	}{
		{"matching_attempt", 1, incidentPart, 0, "", true},
		{service, 1, incidentPart, 3, "failed target //:evicted_test failed to build for a fault of the build service, and the landed record holds no member change", false},
		{serviceIncomplete, 1, incidentPart, 3, "has no complete failed-target file after comparison with the base", false},
		{baseService, 1, incidentPart, 3, "has no complete failed-target file after comparison with the base", false},
		{baseNoResult, 1, incidentPart, 3, "recorded base run 51269423827 attempt 1", false},
		{baseUnknown, 1, incidentPart, 3, "recorded base run 51269423827 attempt 1", false},
		{"different_failure", 1, "another hunk", 1, "added failed target //:gazelle_test", false},
		{retained, 1, "another hunk", 0, "", false},
		{newFailure, 1, "another hunk", 1, "added failed target //:gazelle_test at input key " + goalNewTestKey, false},
		{"later_attempt_not_substituted", 2, incidentPart, 3, "recorded base run 51269423827 attempt 1", false},
		{"artifact_unreadable", 0, "", 3, "recorded base run 51269423827 attempt 1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := goalWeekRecord(t)
			landed, part := incidentFailedTargets(), tc.part
			if tc.nul {
				landed.Targets[0].Records[0] += "\x00"
				part += "\uFFFD"
			}
			goalFailedJob(landed)(r)
			if tc.nul {
				r.Landed[0].Evidence.FailedTargets["31"] = goalLandedFileRead(t, r.Repo, r.Landed[0].Evidence, landed)
			}
			if tc.name == retained || tc.name == newFailure {
				file := r.Landed[0].Evidence.FailedTargets["31"]
				file.Complete = true
				file.Targets[0].Defects = nil
				file.Targets[0].FailedInputKeys = []string{goalNewTestKey}
			}
			if tc.name == service || tc.name == serviceIncomplete {
				file := r.Landed[0].Evidence.FailedTargets["31"]
				evicted := mergebot.FailedTarget{Label: "//:evicted_test", Status: "FAILED_TO_BUILD", Inputs: []string{incidentMD},
					Class: "spawn.REMOTE_CACHE_EVICTED", Infrastructure: true, Log: "README.md: blob not found"}
				file.Targets, file.Infrastructure = append(file.Targets, evicted), evicted.BuildFailureMark()
				if tc.name == serviceIncomplete {
					file.LegDefects = &[]string{"no query names the inputs of //pkg:missing_test"}
				}
			}
			if tc.name == baseService {
				file := r.Landed[0].Evidence.FailedTargets["31"]
				file.Targets = append(file.Targets, known)
			}
			if tc.name == retained {
				goalOnMainRecord(incidentTarget, goalNewTestKey, goalFixOwner)(r)
			}
			got := replayGoal(t, r, func(raw map[string]any) {
				staging := raw["stagings"].([]any)[0].(map[string]any)
				staging["base_sha"] = incidentBase
				staging["pushes"].([]any)[0].(map[string]any)["base_runs"] = []any{map[string]any{"run": incidentBaseRun, "attempt": 1}}
				land := raw["landed"].([]any)[0].(map[string]any)
				if tc.attempt != 0 {
					f := incidentFailedTargets()
					f.Targets[0].Records[0] = part
					land["base_evidence"] = []any{map[string]any{"run": incidentBaseRun, "attempt": tc.attempt, "job": "test-x86_64 (2)", "file": f}}
					if tc.name == baseService {
						evicted := mergebot.FailedTarget{Label: incidentTarget, Status: "FAILED_TO_BUILD", Inputs: f.Targets[0].Inputs,
							Class: "spawn.REMOTE_CACHE_EVICTED", Infrastructure: true, Log: "README.md: blob not found"}
						f.Targets, f.Infrastructure = []mergebot.FailedTarget{known, evicted}, evicted.BuildFailureMark()
					}
					if tc.name == baseNoResult || tc.name == baseUnknown {
						exit := int32(36)
						if tc.name == baseUnknown {
							exit = 33
						}
						f.Infrastructure, f.InfrastructureExit, f.ExecutedFiles = fmt.Sprintf("Bazel exited %d, none of 0, 1 and 3", exit), exit, &[]string{}
						f.LegDefects = &[]string{fmt.Sprintf("the verdict is FAIL, complete false: BuildFinished exit %d", exit)}
					}
				}
			})
			checkGoalWeekReplay(t, r, got, fixtureCase{tc.name, tc.code, tc.fault})
		})
	}
}

func goalLandedFileRead(t *testing.T, repo string, e runEvidence, file *mergebot.FailedTargetsFile) *mergebot.FailedTargetsFile {
	t.Helper()
	archive, leg := incidentArtifact(t, file), e.Jobs[0]
	runPath := fmt.Sprintf("/repos/%s/actions/runs/%d", repo, e.Run.ID)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch req.URL.Path {
		case runPath, runPath + "/attempts/1":
			_ = json.NewEncoder(w).Encode(e.Run)
		case runPath + "/attempts/1/jobs":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 2, "jobs": []any{map[string]any{"id": leg.ID, "name": leg.Name,
				"status": "completed", "conclusion": "failure", "check_run_url": fmt.Sprintf("https://api.github.com/check-runs/%d", leg.ID)},
				map[string]any{"id": leg.ID + 1000, "name": "ci-ok", "status": "completed", "conclusion": "failure", "check_run_url": fmt.Sprintf("https://api.github.com/check-runs/%d", leg.ID+1000)}}})
		case runPath + "/artifacts":
			fmt.Fprintf(w, `{"total_count":1,"artifacts":[{"id":%d,"name":"%s%d"}]}`, leg.ID, mergebot.FailedTargetsArtifactPrefix, leg.ID)
		case fmt.Sprintf("/repos/%s/actions/artifacts/%d/zip", repo, leg.ID):
			_, _ = w.Write(archive)
		default:
			t.Errorf("unexpected read %s", req.URL)
			http.NotFound(w, req)
		}
	}))
	defer server.Close()
	c := apiClient{http: server.Client(), github: server.URL}
	read, err := c.evidence(t.Context(), repo, e.Run.ID, *fixtureActions(t), "main", "", "", stagingRead{})
	key := strconv.FormatInt(leg.ID, 10)
	if err != nil || read.FailedTargets[key] == nil {
		t.Fatalf("evidence %+v, error %v; want leg %d's failed-target file", read, err, leg.ID)
	}
	return read.FailedTargets[key]
}
