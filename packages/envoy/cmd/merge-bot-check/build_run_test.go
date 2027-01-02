package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func replayRecord(t *testing.T, sub string, r map[string]any, flags ...string) (int, string) {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "record.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), append([]string{sub, "--from-file", path}, flags...), &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

func TestBuildReaderReplaySelectors(t *testing.T) {
	t.Parallel()
	const runID = "01a2a77e-4500-7000-8000-000000000001/1"
	const otherRun = "01a2a77e-4500-7000-8000-000000000001/2"
	const auditPrincipal = "dispatch@example-project.iam.gserviceaccount.com"
	for _, tc := range []struct {
		command, fixture, flag, recorded, supplied string
	}{
		{"build-run", "pass", "--repo", "acme/widgets", "other/repo"},
		{"build-run", "pass", "--run", runID, otherRun},
		{"build-run", "pass", "--cluster", "build-cluster", "other-cluster"},
		{"build-run", "pass", "--project", "build-project", "other-project"},
		{"build-run", "pass", "--namespace", "builds-ns", "other-ns"},
		{"build-run", "pass", "--principal", "dispatch@build-project.iam.gserviceaccount.com", "other@example.com"},
		{"build-run", "pass", "--ref-prefix", "checks/staged-build/", "other/"},
		{"build-run", "pass", "--cache-target", "//planted:fresh_test", "//other:test"},
		{"group-targets", "pass", "--repo", "acme/widgets", "other/repo"},
		{"group-targets", "pass", "--build-run", runID, otherRun},
		{"build-time", "week", "--repo", "acme/widgets", "other/repo"},
		{"build-time", "week", "--from", "2026-12-09T05:00:00Z", "2026-12-09T06:00:00Z"},
		{"build-time", "week", "--days", "7", "8"},
		{"build-time", "week", "--cluster", "build-cluster", "other-cluster"},
		{"build-time", "week", "--project", "build-project", "other-project"},
		{"build-time", "week", "--namespace", "builds-ns", "other-ns"},
		{"build-time", "week", "--principal", auditPrincipal, "other@example.com"},
		{"build-time", "week", "--ref-prefix", "checks/staged-build/", "other/"},
		{"own-jobs", "pass", "--cluster", "build-cluster", "other-cluster"},
		{"own-jobs", "pass", "--project", "build-project", "other-project"},
		{"own-jobs", "pass", "--namespace", "builds-ns", "other-ns"},
		{"own-jobs", "pass", "--principal", auditPrincipal, "other@example.com"},
		{"own-jobs", "pass", "--foreign-job", "probe-foreign-k3j9x2", "other-job"},
		{"own-jobs", "pass", "--own-job", "mbb-1a2b3c4d-1-q8w7e6-plan", "other-job"},
		{"own-jobs", "pass", "--own-job-to-cancel", "mbb-1a2b3c4d-1-q8w7e6-p1", "other-job"},
	} {
		t.Run(tc.command+"/"+strings.TrimPrefix(tc.flag, "--"), func(t *testing.T) {
			t.Parallel()
			r := readFixture[map[string]any](t, tc.command, tc.fixture)
			if tc.command == "build-time" {
				r["principal"] = auditPrincipal
			}
			if code, text := replayRecord(t, tc.command, r, tc.flag, tc.recorded); code != 0 {
				t.Fatalf("matching %s produced exit %d: %s", tc.flag, code, text)
			}
			code, text := replayRecord(t, tc.command, r, tc.flag, tc.supplied)
			if code != 3 || !strings.Contains(text, "UNKNOWN: "+tc.flag) ||
				!strings.Contains(text, tc.supplied) || !strings.Contains(text, tc.recorded) {
				t.Errorf("%s %q vs. recorded %q produced exit %d: %s", tc.flag, tc.supplied, tc.recorded, code, text)
			}
		})
	}
}

func TestBuildReaderReplayWithUnrecordedRun(t *testing.T) {
	t.Parallel()
	for command, flag := range map[string]string{"build-run": "--run", "group-targets": "--build-run"} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			r := readFixture[map[string]any](t, command, "pass")
			delete(r, "run")
			code, text := replayRecord(t, command, r, flag, "01a2a77e-4500-7000-8000-000000000001/1")
			if code != 0 {
				t.Errorf("replay of the run named by %s produced exit %d: %s", flag, code, text)
			}
		})
	}
}

func TestBuildRunReplayRejectsEvidenceFiles(t *testing.T) {
	t.Parallel()
	checkReplayRejectsEvidenceFiles(t, "build-run", "--query-file", "--query-run", "--cache-first", "--cache-second")
}

func checkReplayRejectsEvidenceFiles(t *testing.T, command string, flags ...string) {
	t.Helper()
	record := readFixture[map[string]any](t, command, "pass")
	missing := filepath.Join(t.TempDir(), "absent.json")
	for _, flag := range flags {
		for _, value := range []string{missing, ""} {
			name := strings.TrimPrefix(flag, "--")
			if value == "" {
				name += "/empty"
			}
			t.Run(name, func(t *testing.T) {
				code, text := replayRecord(t, command, record, flag+"="+value)
				want := flag + " applies to a live run, not to --from-file"
				if code != 2 || !strings.HasPrefix(text, want) {
					t.Errorf("exit %d with %q, want exit 2 with %q", code, text, want)
				}
			})
		}
	}
}

func TestBuildRunReplayCacheTargetWithoutPair(t *testing.T) {
	t.Parallel()
	record := readFixture[map[string]any](t, "build-run", "pass")
	delete(record, "cache")
	for _, tc := range []struct {
		name string
		args []string
		code int
		want string
	}{
		{"omitted", nil, 3, "UNKNOWN: the cache arm has no planted pair"},
		{"supplied", []string{"--cache-target=//planted:fresh_test"}, 3, `UNKNOWN: --cache-target "//planted:fresh_test" cannot be checked because the record has no cache pair`},
		{"empty", []string{"--cache-target="}, 2, "--cache-target must name the planted test target"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, text := replayRecord(t, "build-run", record, tc.args...)
			if code != tc.code || !strings.Contains(text, tc.want) {
				t.Errorf("exit %d with %q, want exit %d with %q", code, text, tc.code, tc.want)
			}
		})
	}
}

func TestBuildRunReplayEmptyClusterWithLegacyRecord(t *testing.T) {
	t.Parallel()
	record := readFixture[map[string]any](t, "build-run", "pass")
	delete(record, "cluster")
	if code, text := replayRecord(t, "build-run", record); code != 0 {
		t.Fatalf("omitted --cluster: exit %d with %q, want exit 0", code, text)
	}
	code, text := replayRecord(t, "build-run", record, "--cluster=")
	const want = "--cluster must name the build manager cluster"
	if code != 2 || !strings.Contains(text, want) {
		t.Errorf("exit %d with %q, want exit 2 with %q", code, text, want)
	}
}

func TestBuildRunReplayRejectsInvalidSettings(t *testing.T) {
	t.Parallel()
	record := readFixture[map[string]any](t, "build-run", "pass")
	for _, tc := range []struct{ arg, want string }{
		{"--cluster=", "--cluster must name the build manager cluster"},
		{"--project=", "--project must name the cloud project"},
		{"--namespace=", "--namespace must name the Kubernetes namespace"},
		{"--principal=", "--principal must name"},
		{"--ref-prefix=", "--ref-prefix must name the build tester branch prefix"},
		{"--ref-prefix=refs/heads/build/", "--ref-prefix must name the build tester branch prefix"},
		{"--cache-target=", "--cache-target must name the planted test target"},
	} {
		t.Run(tc.arg, func(t *testing.T) {
			code, text := replayRecord(t, "build-run", record, tc.arg)
			if code != 2 || !strings.HasPrefix(text, tc.want) {
				t.Errorf("exit %d with %q, want exit 2 with %q", code, text, tc.want)
			}
		})
	}
}

func TestBuildReaderReplayRejectsInvalidRunIDs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ command, flag string }{
		{"build-run", "--run"},
		{"group-targets", "--build-run"},
	} {
		record := readFixture[map[string]any](t, tc.command, "pass")
		for _, id := range []string{"", "0", "01a2a77e-4500-7000-8000-000000000001/0"} {
			t.Run(tc.command+"/"+tc.flag+"="+id, func(t *testing.T) {
				code, text := replayRecord(t, tc.command, record, tc.flag+"="+id)
				want := tc.flag + " must be a staging UUIDv7 followed by / and a positive push number"
				if code != 2 || !strings.HasPrefix(text, want) {
					t.Errorf("exit %d with %q, want exit 2 with %q", code, text, want)
				}
			})
		}
	}
}

func TestBuildReaderReplayLegacyObjects(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"build-run", "group-targets"} {
		t.Run(command, func(t *testing.T) {
			record := readFixture[map[string]any](t, command, "pass")
			if _, ok := record["objects"]; ok {
				t.Fatal("fixture must predate the recorded objects source")
			}
			if code, text := replayRecord(t, command, record); code != 0 || !strings.Contains(text, "PASS: "+command) {
				t.Errorf("omitted --objects: exit %d with %q, want exit 0 and PASS", code, text)
			}
			for _, tc := range []struct {
				objects, want string
				code          int
			}{
				{"gs://build-objects/out/legion", `UNKNOWN: --objects "gs://build-objects/out/legion" cannot be checked because the record names no objects source`, 3},
				{"", "--objects must be the gs:// prefix of the Jobs' objects", 2},
			} {
				code, text := replayRecord(t, command, record, "--objects="+tc.objects)
				if code != tc.code || !strings.Contains(text, tc.want) {
					t.Errorf("exit %d with %q, want exit %d with %q", code, text, tc.code, tc.want)
				}
			}
		})
	}
}

func recordDelete(r map[string]any, key string, path ...any) {
	delete(stackValue(r, path...).(map[string]any), key)
}

func recordAppend(r map[string]any, value any, path ...any) {
	stackSet(r, append(slices.Clone(stackValue(r, path...).([]any)), value), path...)
}

func recordCopy(r map[string]any, path ...any) map[string]any {
	b, err := json.Marshal(stackValue(r, path...))
	if err != nil {
		panic(err)
	}
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		panic(err)
	}
	return v
}

type severalLines map[string]struct {
	lines int
	why   string
}

func checkVerdictLines(t *testing.T, tc fixtureCase, text string, several severalLines) {
	t.Helper()
	if tc.code == 0 {
		return
	}
	var lines []string
	for line := range strings.Lines(text) {
		if strings.HasPrefix(line, "FAIL: ") || strings.HasPrefix(line, "UNKNOWN: ") {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	want, why := 1, "one fault"
	if s, ok := several[tc.name]; ok {
		want, why = s.lines, s.why
	}
	if len(lines) != want {
		t.Errorf("%d verdict lines, want %d (%s): %q", len(lines), want, why, lines)
	}
}

// Each case is build-run's pass.json with one planted fault, so the rule it names is the only one
// that can decide it. Parts: 0 builds //a:a_test and //a:lib, 1 tests //b:b_test and //c:c_test.
// Jobs: 0 plan, 1 and 2 the parts.
func TestBuildRunFromFile(t *testing.T) {
	t.Parallel()
	const other = "0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f"
	const stranger = "mbb-01a2a77e-9-zzzzzz-p1"
	mainRun := "the run of main at " + sha("c0c0")
	addEvidence := func(r map[string]any, job string) {
		read := recordCopy(r, "group", "parts", 0)
		read["job"] = job
		recordAppend(r, read, "group", "parts")
	}
	addJob := func(r map[string]any, name string, part int) {
		job, audit := recordCopy(r, "push", "build", "jobs", 2), recordCopy(r, "group", "audit", 2)
		job["name"], job["part"], job["manager_uid"] = name, part, "uid-"+name
		audit["job"], audit["uid"] = name, "uid-"+name
		recordAppend(r, job, "push", "build", "jobs")
		recordAppend(r, audit, "group", "audit")
	}
	remoteExecution := func(r map[string]any, executor string, ran bool) {
		for _, run := range []string{"first", "second"} {
			stackSet(r, "false", "cache", run, "options", "remote_upload_local_results")
			stackSet(r, executor, "cache", run, "options", "remote_executor")
		}
		stackSet(r, map[string]any{"status": "PASSED", "ran": true, "cached": false, "remote": false, "ran_remotely": ran}, "cache", "first", "tests", "//planted:fresh_test")
	}
	unread := " was not read"
	// listed adds rows to the independent query of //... and keeps its count.
	listed := func(r map[string]any, rows ...map[string]any) {
		for _, row := range rows {
			recordAppend(r, row, "query")
		}
		stackSet(r, len(stackValue(r, "query").([]any)), "query_run", "targets")
	}
	suite := func(label string, tags []any, tests ...any) map[string]any {
		return map[string]any{"label": label, "class": "test_suite", "tags": tags, "tests": tests}
	}
	manualTest := func(label string, tags ...any) map[string]any {
		return map[string]any{"label": label, "class": "go_test", "tags": append([]any{"manual"}, tags...), "size": "medium"}
	}
	// testedByBoth records a passed test of label in part 2 of the run and of the run of main.
	testedByBoth := func(r map[string]any, label string) {
		for _, parts := range [][]any{{"group", "parts"}, {"main_runs", 0, "parts"}} {
			stackSet(r, map[string]any{"status": "PASSED", "ran": true, "cached": false, "remote": false}, append(parts, 1, "bep", "tests", label)...)
		}
	}
	// dropped records that a plan drops label for reason.
	dropped := func(r map[string]any, label, reason string, plan ...any) {
		recordAppend(r, map[string]any{"label": label, "reason": reason}, append(plan, "plan", "dropped")...)
	}
	groupPlan, mainPlan := []any{"group"}, []any{"main_runs", 0}
	noBaseFiles := func(r map[string]any, metadata bool) {
		stackSet(r, map[string]any{}, "base_files")
		for part := range 2 {
			stackSet(r, map[string]any{}, "group", "parts", part, "base_files")
			if metadata {
				stackSet(r, true, "group", "parts", part, "bep", "base_metadata")
			}
		}
	}
	several := severalLines{
		"staged-base-bytes-differ":                {2, "both parts staged go.mod, so each differs from the base"},
		"staged-file-absent-at-base":              {2, "both parts staged MODULE.bazel"},
		"objects-unread":                          {2, "the tested arm and the coverage arm each name the unread BEP"},
		"evidence-of-unlisted-job":                {2, "the renamed evidence names a stranger Job and leaves its own complete part Job with no evidence read"},
		"main-run-evidence-of-unlisted-job":       {2, "the renamed evidence names a stranger Job and leaves its own complete part Job with no evidence read"},
		"suite-names-an-untested-manual-test":     {2, "the run and the run of main each leave it out"},
		"nested-suite-names-an-untested-test":     {2, "the run and the run of main each leave it out"},
		"incompatible-target-that-nobody-dropped": {2, "the run and the run of main each leave it out"},
		"incompatible-test-dropped-by-both-plans": {2, "the run and the run of main each leave it out"},
		"no-base-files-with-a-repo-env-base":      {2, "each part records no staged base file"},
	}
	for _, tc := range []struct {
		name  string
		edit  func(map[string]any)
		code  int
		fault string
	}{
		{"pass", nil, 0, "run 01a2a77e-4500-7000-8000-000000000001/1: staging commit"},
		// The planner leaves out each test_suite rule and asks for the tests that it names, the
		// manual ones included; it drops a target as incompatible in its plan.
		{"test-suite-rule-left-out", func(r map[string]any) { listed(r, suite("//x:suite", []any{}, "//a:a_test")) }, 0, "PASS: build-run"},
		{"suite-names-an-untested-manual-test", func(r map[string]any) {
			listed(r, suite("//x:suite", []any{}, "//x:manual_test"), manualTest("//x:manual_test"))
		}, 1, "the run: no part tested //x:manual_test, a test that test suite //x:suite names"},
		{"suite-names-a-tested-manual-test", func(r map[string]any) {
			listed(r, suite("//x:suite", []any{}, "//x:manual_test"), manualTest("//x:manual_test"))
			testedByBoth(r, "//x:manual_test")
		}, 0, "PASS: build-run"},
		{"nested-suite-names-an-untested-test", func(r map[string]any) {
			listed(r, suite("//x:outer", []any{}, "//x:inner"), suite("//x:inner", []any{"manual"}, "//x:manual_test"), manualTest("//x:manual_test"))
		}, 1, "the run: no part tested //x:manual_test, a test that test suite //x:outer names"},
		{"suite-tag-filter-leaves-out-a-test", func(r map[string]any) {
			listed(r, suite("//x:suite", []any{"-flaky"}, "//x:manual_test"), manualTest("//x:manual_test", "flaky"))
		}, 0, "PASS: build-run"},
		{"suite-size-filter-leaves-out-a-test", func(r map[string]any) {
			listed(r, suite("//x:suite", []any{"small"}, "//x:manual_test"), manualTest("//x:manual_test"))
		}, 0, "PASS: build-run"},
		{"incompatible-target-dropped-by-both-plans", func(r map[string]any) {
			listed(r, map[string]any{"label": "//x:mac_only", "class": "go_library", "tags": []any{}})
			dropped(r, "//x:mac_only", "incompatible", groupPlan...)
			dropped(r, "//x:mac_only", "incompatible", mainPlan...)
		}, 0, "PASS: build-run"},
		{"incompatible-target-dropped-by-the-group-plan-alone", func(r map[string]any) {
			listed(r, map[string]any{"label": "//x:mac_only", "class": "go_library", "tags": []any{}})
			dropped(r, "//x:mac_only", "incompatible", groupPlan...)
		}, 1, mainRun + ": no part built //x:mac_only, a target of //..."},
		{"incompatible-target-that-nobody-dropped", func(r map[string]any) {
			listed(r, map[string]any{"label": "//x:mac_only", "class": "go_library", "tags": []any{}})
		}, 1, "the run: no part built //x:mac_only, a target of //..."},
		// checkPlan (mergebot/build_result.go) refuses a plan that drops a test as incompatible.
		{"incompatible-test-dropped-by-both-plans", func(r map[string]any) {
			listed(r, map[string]any{"label": "//x:mac_only_test", "class": "go_test", "tags": []any{}})
			dropped(r, "//x:mac_only_test", "incompatible", groupPlan...)
			dropped(r, "//x:mac_only_test", "incompatible", mainPlan...)
		}, 1, "the run: no part tested //x:mac_only_test, a test of //..."},
		{"unbuilt-target-with-the-plan-unread", func(r map[string]any) {
			recordDelete(r, "plan", "group")
			stackSet(r, []any{"//a:a_test"}, "group", "parts", 0, "bep", "built")
		}, 3, "the run: no part built //a:lib, a target of //..., and the plan's dropped targets were not read"},
		// The planner's tests() would ask for a label that the list of //... does not hold, and the
		// check cannot say what it is.
		{"suite-names-a-label-outside-the-list", func(r map[string]any) { listed(r, suite("//x:suite", []any{}, "//y:gone_test")) }, 3,
			"test suite //x:suite names //y:gone_test, which the list of //... does not hold"},
		// Without bazel/stage-change-base.py the planner names the base as build metadata and stages
		// no base file.
		{"base-as-metadata-with-no-base-files", func(r map[string]any) { noBaseFiles(r, true) }, 0, "PASS: build-run"},
		{"no-base-files-with-a-repo-env-base", func(r map[string]any) { noBaseFiles(r, false) }, 3, "records no staged base file"},
		{"bep-names-other-commit", func(r map[string]any) { stackSet(r, other, "group", "parts", 0, "bep", "commit") }, 1,
			`part mbb-01a2a77e-1-k3x9q2-p1's BEP names commit "` + other + `", not the staging commit`},
		{"bep-names-other-base", func(r map[string]any) { stackSet(r, other, "group", "parts", 1, "bep", "base") }, 1,
			`part mbb-01a2a77e-1-k3x9q2-p2's BEP names base "` + other + `", not the staging's base`},
		{"staged-base-bytes-differ", func(r map[string]any) { stackSet(r, "3d3d", "base_files", "go.mod") }, 1,
			"staged go.mod with SHA-256 af1d4f29"},
		{"staged-file-absent-at-base", func(r map[string]any) { stackSet(r, "", "base_files", "MODULE.bazel") }, 1,
			"part mbb-01a2a77e-1-k3x9q2-p1 staged MODULE.bazel, which the base commit"},
		{"test-left-out", func(r map[string]any) { recordDelete(r, "//c:c_test", "group", "parts", 1, "bep", "tests") }, 1,
			"the run: no part tested //c:c_test, a test of //..."},
		{"non-test-left-out", func(r map[string]any) { stackSet(r, []any{"//a:a_test"}, "group", "parts", 0, "bep", "built") }, 1,
			"the run: no part built //a:lib, a target of //..."},
		{"size-filter", func(r map[string]any) { stackSet(r, []any{"small,medium"}, "group", "parts", 1, "bep", "size_filters") }, 1,
			"part mbb-01a2a77e-1-k3x9q2-p2's Bazel command holds the size filter --test_size_filters=small,medium"},
		{"audit-row-of-another-instance", func(r map[string]any) { stackSet(r, "uid-replacement", "group", "audit", 1, "uid") }, 1,
			"Job mbb-01a2a77e-1-k3x9q2-p1's audit rows create UID uid-replacement, not the UID uid-mbb-01a2a77e-1-k3x9q2-p1 that the journal holds"},
		{"audit-row-of-another-principal", func(r map[string]any) { stackSet(r, "someone@example.com", "group", "audit", 0, "principal") }, 1,
			"was created by someone@example.com, not Dispatch's principal"},
		{"cache-uploads-off-other-key", func(r map[string]any) {
			const fresh = "//planted:other_fresh_test"
			stackSet(r, fresh, "cache", "target")
			for _, run := range []string{"first", "second"} {
				tests := stackValue(r, "cache", run, "tests").(map[string]any)
				tests[fresh] = tests["//planted:fresh_test"]
				delete(tests, "//planted:fresh_test")
				stackSet(r, []any{fresh}, "cache", run, "built")
			}
			stackSet(r, "false", "cache", "first", "options", "remote_upload_local_results")
		}, 1,
			"the first run of the planted pair has remote uploads off"},
		{"cache-first-run-hit", func(r map[string]any) {
			stackSet(r, map[string]any{"status": "PASSED", "ran": false, "cached": true, "remote": true}, "cache", "first", "tests", "//planted:fresh_test")
		}, 1, "the first run of the planted pair hit the key of //planted:fresh_test: the key was not fresh"},
		{"cache-second-run-executed", func(r map[string]any) {
			stackSet(r, map[string]any{"status": "PASSED", "ran": true, "cached": false, "remote": false}, "cache", "second", "tests", "//planted:fresh_test")
		}, 1, "the second run of the planted pair executed //planted:fresh_test"},
		{"cache-first-run-executed-remotely", func(r map[string]any) { remoteExecution(r, "grpcs://cache.example", true) }, 0, "PASS: build-run"},
		{"cache-first-run-executed-locally-with-uploads-off", func(r map[string]any) { remoteExecution(r, "grpcs://cache.example", false) }, 1,
			"the first run of the planted pair executed //planted:fresh_test outside the remote executor with remote uploads off, so it wrote no result to the shared cache"},
		{"cache-first-run-executor-is-not-the-cache", func(r map[string]any) { remoteExecution(r, "grpcs://other-executor.example", true) }, 1,
			`the first run of the planted pair executed on "grpcs://other-executor.example", not on its remote cache "grpcs://cache.example", with remote uploads off`},
		{"passed-while-job-failed", func(r map[string]any) { stackSet(r, "lost", "push", "build", "jobs", 0, "end") }, 1,
			`the run: Dispatch read the run as passed while Job mbb-01a2a77e-1-k3x9q2-plan ended "lost"`},
		{"passed-while-bazel-failed", func(r map[string]any) { stackSet(r, 3, "group", "parts", 0, "exit") }, 1,
			"the run: the journal records passed, but its parts' Bazel exits and BEPs give failed"},
		{"actions-run-on-build-ref", func(r map[string]any) {
			stackSet(r, []any{map[string]any{"id": 77, "path": ".github/workflows/ci.yaml"}}, "actions_runs")
		}, 1, "GitHub Actions run 77 (.github/workflows/ci.yaml) ran on checks/staged-build/"},
		{"landed-without-main-run", func(r map[string]any) { stackSet(r, []any{}, "main_runs") }, 1,
			"the journal holds no accepted full run of " + sha("c0c0") + ", the commit that the group's last merge made"},
		{"main-run-of-another-commit", func(r map[string]any) { stackSet(r, other, "main_runs", 0, "commit") }, 1,
			"the journal holds no accepted full run of"},
		{"main-run-not-dispatchs-job", func(r map[string]any) { stackSet(r, "someone@example.com", "main_runs", 0, "audit", 1, "principal") }, 1,
			"Job mbb-01a2a77e-m-p7w2r5-p1 (UID uid-mbb-01a2a77e-m-p7w2r5-p1) was created by someone@example.com"},
		{"main-run-target-left-out", func(r map[string]any) { recordDelete(r, "//c:c_test", "main_runs", 0, "parts", 1, "bep", "tests") }, 1,
			"no part tested //c:c_test, a test of //..."},
		{"main-run-outcome-differs", func(r map[string]any) { stackSet(r, "failed", "main_runs", 0, "build", "result", "outcome") }, 1,
			"the journal records failed, but its parts' Bazel exits and BEPs give passed"},
		{"jobs-unread", func(r map[string]any) { stackSet(r, nil, "push") }, 3, "the build-service run 01a2a77e-4500-7000-8000-000000000001/1 was not read"},
		{"objects-unread", func(r map[string]any) { stackSet(r, nil, "group", "parts", 0, "bep") }, 3, "part mbb-01a2a77e-1-k3x9q2-p1's BEP was not read whole"},
		{"audit-unread", func(r map[string]any) { stackSet(r, nil, "group", "audit") }, 3, "the run: the audit rows of its Jobs were not read"},
		{"audit-row-missing", func(r map[string]any) { stackDrop(r, 2, "group", "audit") }, 3, "the run: no audit row names Job mbb-01a2a77e-1-k3x9q2-p2"},
		{"no-query-list", func(r map[string]any) { stackSet(r, nil, "query") }, 3, "no list of //... at its commit was given (--query-file)"},
		{"no-cache-pair", func(r map[string]any) { stackSet(r, nil, "cache") }, 3, "the cache arm has no planted pair"},
		{"not-landed", func(r map[string]any) { stackSet(r, nil, "landed") }, 3, "the journal holds no confirmed merge of staging"},
		{"github-tester", func(r map[string]any) { stackSet(r, "github", "staging", "tester") }, 3, `was tested by "github", not the build service`},
		{"evidence-of-unlisted-job", func(r map[string]any) { stackSet(r, stranger, "group", "parts", 0, "job") }, 3,
			"FAIL: the run: the evidence of Job " + stranger + " comes from no complete part Job of the run\nUNKNOWN: the run: the evidence of complete part Job mbb-01a2a77e-1-k3x9q2-p1" + unread},
		{"evidence-of-another-push", func(r map[string]any) { addEvidence(r, stranger) }, 1,
			"the run: the evidence of Job " + stranger + " comes from no complete part Job of the run"},
		{"evidence-of-plan-job", func(r map[string]any) { addEvidence(r, "mbb-01a2a77e-1-k3x9q2-plan") }, 1,
			"the run: the evidence of Job mbb-01a2a77e-1-k3x9q2-plan comes from no complete part Job of the run"},
		{"complete-part-job-without-evidence", func(r map[string]any) { addJob(r, "mbb-01a2a77e-1-k3x9q2-p3", 3) }, 3,
			"the run: the evidence of complete part Job mbb-01a2a77e-1-k3x9q2-p3" + unread},
		{"part-with-two-complete-jobs", func(r map[string]any) {
			addJob(r, "mbb-01a2a77e-1-r7t2m4-p2", 2)
			read := recordCopy(r, "group", "parts", 1)
			read["job"] = "mbb-01a2a77e-1-r7t2m4-p2"
			recordAppend(r, read, "group", "parts")
		}, 1, "the run: part 2 has 2 complete Jobs, not one"},
		{"main-run-evidence-of-unlisted-job", func(r map[string]any) { stackSet(r, stranger, "main_runs", 0, "parts", 0, "job") }, 3,
			"FAIL: " + mainRun + ": the evidence of Job " + stranger + " comes from no complete part Job of the run\nUNKNOWN: " + mainRun + ": the evidence of complete part Job mbb-01a2a77e-m-p7w2r5-p1" + unread},
		{"manual-target-unbuilt-passes", func(r map[string]any) {
			recordAppend(r, map[string]any{"label": "//a:lib_vet", "class": "nogo_test_findings", "tags": []any{"manual"}}, "query")
			stackSet(r, 5, "query_run", "targets")
		}, 0, "PASS: build-run"},
		{"audit-row-without-uid", func(r map[string]any) { stackSet(r, "", "group", "audit", 1, "uid") }, 3,
			"the run: an audit row of Job mbb-01a2a77e-1-k3x9q2-p1 holds no UID (response.metadata.uid)"},
		{"two-main-runs-accepted", func(r map[string]any) { recordAppend(r, recordCopy(r, "main_runs", 0), "main_runs") }, 3,
			"the journal holds 2 accepted full runs of " + sha("c0c0") + ", not one"},
		{"main-run-bep-of-another-commit", func(r map[string]any) { stackSet(r, other, "main_runs", 0, "parts", 0, "bep", "commit") }, 1,
			mainRun + `: part mbb-01a2a77e-m-p7w2r5-p1's BEP names commit "` + other + `", not ` + sha("c0c0")},
		{"main-run-bep-incomplete", func(r map[string]any) { stackSet(r, false, "main_runs", 0, "parts", 1, "bep", "complete") }, 3,
			mainRun + ": part mbb-01a2a77e-m-p7w2r5-p2's BEP was not read whole"},
		{"main-run-launched-before-landing", func(r map[string]any) { stackSet(r, "2026-12-24T10:00:00Z", "main_runs", 0, "intended_at") }, 1,
			mainRun + ": it launched at 2026-12-24T10:00:00Z, before the landing at 2026-12-24T10:22:00Z"},
		{"main-run-launch-unread", func(r map[string]any) { recordDelete(r, "intended_at", "main_runs", 0) }, 3,
			mainRun + ": the journal holds no intended_at, the time Dispatch launched it"},
		{"part-left-out-base-file", func(r map[string]any) { recordDelete(r, "MODULE.bazel", "group", "parts", 1, "base_files") }, 1,
			"part mbb-01a2a77e-1-k3x9q2-p2 staged no MODULE.bazel, which another part of the run staged"},
		{"passed-while-bep-names-failed-test", func(r map[string]any) {
			stackSet(r, "FAILED", "group", "parts", 0, "bep", "tests", "//a:a_test", "status")
		}, 1, "the run: the journal records passed, but its parts' Bazel exits and BEPs give failed"},
		{"run-outcome-none", func(r map[string]any) { stackSet(r, "none", "push", "build", "result", "outcome") }, 3,
			"the run: the journal's outcome is none, so Dispatch accepted no result of it"},
		{"query-run-unrecorded", func(r map[string]any) { stackSet(r, nil, "query_run") }, 3,
			"the bazel query run that listed //... was not recorded with its commit, exit and target count (--query-run)"},
		{"query-list-partial", func(r map[string]any) { stackSet(r, []any{stackValue(r, "query", 0)}, "query") }, 3,
			"the list of //... holds 1 targets, but bazel query listed 4: the list is partial"},
		{"query-at-another-commit", func(r map[string]any) { stackSet(r, other, "query_run", "commit") }, 3,
			`the list of //... was queried at "` + other + `", not the staging commit ` + sha("5a5a")},
		{"query-exited-nonzero", func(r map[string]any) { stackSet(r, 1, "query_run", "exit") }, 3,
			"bazel query over //... exited 1, so its list is partial"},
		{"cache-pair-other-endpoints", func(r map[string]any) {
			stackSet(r, "grpcs://other-cache.example", "cache", "second", "options", "remote_cache")
		}, 1, `the planted pair's runs name remote caches "grpcs://cache.example" and "grpcs://other-cache.example", not one shared cache`},
		{"cache-pair-other-instances", func(r map[string]any) {
			stackSet(r, "rocq/legion-ci", "cache", "first", "options", "remote_instance_name")
			stackSet(r, "rocq/other", "cache", "second", "options", "remote_instance_name")
		}, 1, `the planted pair's runs name remote instances "rocq/legion-ci" and "rocq/other" of "grpcs://cache.example", not one shared cache`},
		{"cache-pair-one-instance", func(r map[string]any) {
			for _, run := range []string{"first", "second"} {
				stackSet(r, "rocq/legion-ci", "cache", run, "options", "remote_instance_name")
			}
		}, 0, "PASS: build-run"},
		{"audit-row-of-generated-name", func(r map[string]any) {
			stackSet(r, "mbb-01a2a77e-1-k3x9q2-p1-x7f2q", "group", "audit", 1, "job")
			stackSet(r, "mbb-01a2a77e-1-k3x9q2-p1-x7f2q", "push", "build", "jobs", 1, "name")
			stackSet(r, "mbb-01a2a77e-1-k3x9q2-p1-x7f2q", "group", "parts", 0, "job")
		}, 0,
			"PASS: build-run"},
		{"audit-row-of-another-part-index", func(r map[string]any) { stackSet(r, "mbb-01a2a77e-1-k3x9q2-p10-x7f2q", "group", "audit", 1, "job") }, 3,
			"the run: no audit row names Job mbb-01a2a77e-1-k3x9q2-p1"},
		{"audit-row-truncated-with-labels", func(r map[string]any) { stackSet(r, true, "group", "audit", 1, "truncated") }, 0,
			"PASS: build-run"},
		{"audit-row-truncated-without-labels", func(r map[string]any) {
			stackSetAll(r, map[string]any{"truncated": true, "job": "", "uid": ""}, "group", "audit", 1)
		}, 3, "the run: a truncated audit row of a Job create carries no build-jobs/job-name and build-jobs/job-uid labels, so it names no Job"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[map[string]any](t, "build-run", "pass")
			if tc.edit != nil {
				tc.edit(r)
			}
			code, text := replayRecord(t, "build-run", r)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, text)
			checkVerdictLines(t, fixtureCase{tc.name, tc.code, tc.fault}, text, several)
		})
	}
}

// bepStream is a whole BEP stream that holds events between its start and its last message.
func bepStream(events ...string) []byte {
	lines := append([]string{`{"id":{"started":{}},"started":{"uuid":"invocation-1","command":"test"}}`}, events...)
	lines = append(lines, `{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"SUCCESS"}}}`, `{"id":{"buildToolLogs":{}},"lastMessage":true}`)
	return []byte(strings.Join(lines, "\n") + "\n")
}

// The planner names the base as --repo_env=LEGION_BASE_SHA where the repository has
// bazel/stage-change-base.py, and as --build_metadata=BASE_SHA where it has not (common.sh); the
// bot's reader (build_result.go) takes both and refuses a stream that names two bases.
func TestReadBEPTakesTheBaseInEitherForm(t *testing.T) {
	t.Parallel()
	base, other := sha("b0b0"), sha("0f0f")
	metadata := func(base string) string {
		return `{"id":{"buildMetadata":{}},"buildMetadata":{"metadata":{"COMMIT_SHA":"` + sha("5a5a") + `","BASE_SHA":"` + base + `"}}}`
	}
	repoEnv := func(base string) string {
		return `{"id":{"structuredCommandLine":{"commandLineLabel":"canonical"}},"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":[{"optionName":"repo_env","optionValue":"LEGION_BASE_SHA=` + base + `"}]}}]}}`
	}
	for _, tc := range []struct {
		name     string
		events   []string
		metadata bool
		err      string
	}{
		{name: "repo-env", events: []string{repoEnv(base)}},
		{name: "build-metadata", events: []string{metadata(base)}, metadata: true},
		{name: "both-forms-agree", events: []string{metadata(base), repoEnv(base)}},
		{name: "both-forms-disagree", events: []string{metadata(base), repoEnv(other)}, err: "the BEP names two bases"},
		{name: "two-repo-env-bases", events: []string{repoEnv(base), repoEnv(other)}, err: "the BEP names two bases"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bep, err := readBEP(bytes.NewReader(bepStream(tc.events...)))
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("read base %q with error %v, want the error %q", bep.Base, err, tc.err)
				}
				return
			}
			if err != nil || bep.Base != base {
				t.Fatalf("read base %q with error %v, want %s", bep.Base, err, base)
			}
			b, err := json.Marshal(bep)
			if err != nil {
				t.Fatal(err)
			}
			if got := bytes.Contains(b, []byte(`"base_metadata":true`)); got != tc.metadata {
				t.Errorf("the recorded BEP %s says the base came as metadata alone: %t, want %t", b, got, tc.metadata)
			}
		})
	}
}

// The build service runs its tests on the remote executor (common.sh's mb_remote_execution). The
// reader keeps the executor's endpoint, the remote instance's name and, for each test, whether a
// result that was no cache hit ran on the executor, so the planted pair can show that its first run
// wrote the key of the one cache that its second run reads.
func TestReadBEPKeepsTheRemoteExecution(t *testing.T) {
	t.Parallel()
	options := `{"id":{"structuredCommandLine":{"commandLineLabel":"canonical"}},"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":[` +
		`{"optionName":"remote_executor","optionValue":"grpcs://exec.example:443/instance"},` +
		`{"optionName":"remote_cache","optionValue":"grpcs://exec.example:443/instance"},` +
		`{"optionName":"remote_instance_name","optionValue":"rocq/legion-ci"},` +
		`{"optionName":"remote_upload_local_results","optionValue":"false"}]}}]}}`
	result := func(label, info string) string {
		return `{"id":{"testResult":{"label":"` + label + `","run":1,"shard":1,"attempt":1,"configuration":{"id":"k8"}}},"testResult":{"status":"PASSED","executionInfo":` + info + `}}`
	}
	bep, err := readBEP(bytes.NewReader(bepStream(options,
		result("//r:remote_test", `{"strategy":"remote"}`),
		result("//l:local_test", `{"strategy":"linux-sandbox"}`),
		result("//c:cached_test", `{"strategy":"remote","cachedRemotely":true}`))))
	if err != nil {
		t.Fatal(err)
	}
	if got := bep.Options["remote_executor"]; got != "grpcs://exec.example:443" {
		t.Errorf("read the remote executor as %q, want grpcs://exec.example:443", got)
	}
	if got := bep.Options["remote_instance_name"]; got != "rocq/legion-ci" {
		t.Errorf("read the remote instance as %q, want rocq/legion-ci", got)
	}
	b, err := json.Marshal(bep.Tests)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"//c:cached_test":{"status":"","ran":false,"cached":true,"remote":true},` +
		`"//l:local_test":{"status":"","ran":true,"cached":false,"remote":false},` +
		`"//r:remote_test":{"status":"","ran":true,"cached":false,"remote":false,"ran_remotely":true}}`
	if string(b) != want {
		t.Errorf("read the tests as %s, want %s", b, want)
	}
}

// The independent query keeps what the planner's tests() reads of a suite: the labels it names
// and, for the tag filter, each test's size.
func TestReadQueryFileKeepsTheTestsOfASuite(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "query.json")
	lines := `{"type":"RULE","rule":{"name":"//x:suite","ruleClass":"test_suite","attribute":[{"name":"tags","type":"STRING_LIST","stringListValue":["-flaky"]},{"name":"tests","type":"LABEL_LIST","stringListValue":["//x:a_test","@@//x:b_test"]}]}}
{"type":"RULE","rule":{"name":"@@//x:a_test","ruleClass":"go_test","attribute":[{"name":"tags","type":"STRING_LIST","stringListValue":["manual"]},{"name":"size","type":"STRING","stringValue":"small"}]}}
`
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	targets, err := readQueryFile(path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(targets)
	if err != nil {
		t.Fatal(err)
	}
	const want = `[{"label":"//x:suite","class":"test_suite","tags":["-flaky"],"tests":["//x:a_test","//x:b_test"]},{"label":"//x:a_test","class":"go_test","tags":["manual"],"size":"small"}]`
	if string(b) != want {
		t.Errorf("read the query as %s, want %s", b, want)
	}
}
