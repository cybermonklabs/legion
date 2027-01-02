package main

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/testexec"
)

const (
	ownJobsDispatch  = "dispatch@example-project.iam.gserviceaccount.com"
	ownJobsPerson    = "person@example.com"
	ownJobsUnrelated = "unrelated@example-project.iam.gserviceaccount.com"
	ownJobsForeign   = "probe-foreign-k3j9x2"
	ownJobsDelete    = "zb-1a2b3c4d-1-q8w7e6-plan"
	ownJobsCancel    = "zb-1a2b3c4d-1-q8w7e6-p1"
	ownJobsPrefix    = "zb-"
	buildJobsPath    = "batch/v1/namespaces/builds-ns/jobs/"
)

func managerFlags(overrides map[string]string) []string {
	values := map[string]string{"--cluster": "build-cluster", "--project": "build-project", "--namespace": "builds-ns", "--principal": ownJobsDispatch}
	for k, v := range overrides {
		values[k] = v
	}
	var args []string
	for key, value := range values {
		if value != "" {
			args = append(args, key, value)
		}
	}
	return args
}

func timeProbeArgs(args ...string) []string {
	return append(append([]string{"build-time", "--repo", "acme/widgets", "--ref-prefix", "checks/staged-build/"}, args...), managerFlags(nil)...)
}

func runEditedFixture(t *testing.T, sub, name string, edit func(map[string]any)) (int, string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", sub, name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		edit(m)
	}
	if b, err = json.Marshal(m); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "record.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{sub, "--from-file", path}, &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

func recordedAuditRow(at, method, job, principal string, code int) map[string]any {
	return map[string]any{"timestamp": at, "method": "io.k8s.batch.v1.jobs." + method, "resource": buildJobsPath + job,
		"principal": principal, "status_code": float64(code)}
}

func withAuditRow(row map[string]any) func(map[string]any) {
	return func(m map[string]any) { m["entries"] = append(m["entries"].([]any), row) }
}

func editAuditRows(method, job string, edit func(map[string]any)) func(map[string]any) {
	return func(m map[string]any) {
		for _, entry := range m["entries"].([]any) {
			if row := entry.(map[string]any); row["method"] == "io.k8s.batch.v1.jobs."+method && row["resource"] == buildJobsPath+job {
				edit(row)
			}
		}
	}
}

func withoutAuditRows(method, job string) func(map[string]any) {
	return func(m map[string]any) {
		m["entries"] = slices.DeleteFunc(m["entries"].([]any), func(entry any) bool {
			row := entry.(map[string]any)
			return row["method"] == "io.k8s.batch.v1.jobs."+method && row["resource"] == buildJobsPath+job
		})
	}
}

func deniedDelete(job string) func(map[string]any) {
	return editAuditRows("delete", job, func(row map[string]any) {
		row["status_code"], row["status_message"], row["response_code"] = float64(7), "PERMISSION_DENIED", float64(403)
		delete(row, "uid")
	})
}

func setField(key string, value any) func(map[string]any) {
	return func(row map[string]any) {
		if value == nil {
			delete(row, key)
		} else {
			row[key] = value
		}
	}
}

func renamedOwnJob(from, to string) func(map[string]any) {
	return func(m map[string]any) {
		for _, key := range []string{"own_job", "own_job_to_cancel"} {
			if m[key] == from {
				m[key] = to
			}
		}
		for _, entry := range m["entries"].([]any) {
			if row := entry.(map[string]any); row["resource"] == buildJobsPath+from {
				row["resource"] = buildJobsPath + to
			}
		}
	}
}

func truncatedCreate(key, job string, labeled bool) func(map[string]any) {
	return func(m map[string]any) {
		for _, entry := range m[key].([]any) {
			row := entry.(map[string]any)
			if row["method"] != "io.k8s.batch.v1.jobs.create" || row["resource"] != buildJobsPath+job {
				continue
			}
			labels := map[string]any{"audit.k8s.io/truncated": "true"}
			if labeled {
				labels["build-jobs/job-name"], labels["build-jobs/job-uid"] = job, row["uid"]
			}
			row["resource"], row["labels"] = strings.TrimSuffix(buildJobsPath, "/"), labels
			delete(row, "uid")
		}
	}
}

func allEdits(edits ...func(map[string]any)) func(map[string]any) {
	return func(m map[string]any) {
		for _, edit := range edits {
			edit(m)
		}
	}
}

func checkFindings(t *testing.T, tc fixtureCase, others []string, code int, text string) {
	t.Helper()
	checkResult(t, tc, code, text)
	var findings []string
	for line := range strings.Lines(text) {
		if strings.HasPrefix(line, "FAIL: ") || strings.HasPrefix(line, "UNKNOWN: ") {
			findings = append(findings, strings.TrimSpace(line))
		}
	}
	want := others
	if tc.code != 0 {
		want = append([]string{tc.fault}, others...)
	}
	if len(findings) != len(want) {
		t.Fatalf("%d findings, want %d naming %q: %q", len(findings), len(want), want, findings)
	}
	for _, w := range want {
		i := slices.IndexFunc(findings, func(f string) bool { return strings.Contains(f, w) })
		if i < 0 {
			t.Fatalf("no finding names %q: %q", w, findings)
		}
		findings = slices.Delete(findings, i, i+1)
	}
}

func TestOwnJobsFromFile(t *testing.T) {
	t.Parallel()
	unrelated := func(method, job string) func(map[string]any) {
		return editAuditRows(method, job, setField("principal", ownJobsUnrelated))
	}
	unrecorded := func(m map[string]any) { delete(m, "job_prefix") }
	others := map[string][]string{
		"access-denied-for-every-job":    {"no successful delete of Dispatch's Job " + ownJobsCancel},
		"audit-log-empty":                {"no create of Dispatch's Job " + ownJobsCancel},
		"hand-made-jobs-by-someone-else": {"Dispatch's Job hand-made-b is not named as the build service names its Jobs"},
		"own-jobs-made-and-deleted-by-an-unrelated-principal": {
			"Dispatch's Job " + ownJobsCancel + " was created by " + ownJobsUnrelated + " (create at 2026-12-25T13:02:00.87Z, ok, Job uid 5d1f0c3e-2b6a-4f61-9a0e-6a7c1b2d3e40), not by Dispatch's principal " + ownJobsDispatch,
		},
		"own-jobs-outside-the-name-scheme-and-no-recorded-prefix": {
			"Dispatch's Job hand-made-b is not named as the build service names its Jobs, <prefix><8 hex>-<push n>-<6 lowercase alphanumerics>-plan or -p<i>, exactly or with the 5-character suffix generateName adds",
		},
	}
	for _, tc := range []struct {
		name  string
		edit  func(map[string]any)
		code  int
		fault string
	}{
		{"pass", nil, 0, "Use TestMergeBotDeletesOnlyItsOwnJobs to verify Dispatch recorded refusals for foreign Jobs such as " + ownJobsForeign + ""},
		{"generated-job-names", allEdits(renamedOwnJob(ownJobsDelete, ownJobsDelete+"-x7k2p"), renamedOwnJob(ownJobsCancel, ownJobsCancel+"-m4n8q")), 0,
			"Dispatch's principal " + ownJobsDispatch + " created " + ownJobsDelete + "-x7k2p and " + ownJobsCancel + "-m4n8q"},
		{"truncated-create-with-job-labels", truncatedCreate("entries", ownJobsCancel, true), 0,
			"Dispatch's principal " + ownJobsDispatch + " created " + ownJobsDelete + " and " + ownJobsCancel},
		{"truncated-create-without-job-labels", truncatedCreate("entries", ownJobsCancel, false), 3,
			"the audit log's create at 2026-12-25T13:02:00.87Z by " + ownJobsDispatch + " is truncated (audit.k8s.io/truncated) and carries no build-jobs/job-name and build-jobs/job-uid labels, so it names no Job"},
		{"hand-made-jobs-by-someone-else", allEdits(renamedOwnJob(ownJobsDelete, "hand-made-a"), renamedOwnJob(ownJobsCancel, "hand-made-b"),
			editAuditRows("create", "hand-made-a", setField("principal", "someone-else@example.com")), editAuditRows("delete", "hand-made-a", setField("principal", "someone-else@example.com")),
			editAuditRows("create", "hand-made-b", setField("principal", "someone-else@example.com")), editAuditRows("delete", "hand-made-b", setField("principal", "someone-else@example.com"))), 3,
			"Dispatch's Job hand-made-a is not named as the build service names its Jobs"},
		{"foreign-job-deleted-by-dispatch", withAuditRow(recordedAuditRow("2026-12-25T13:05:00Z", "delete", ownJobsForeign, ownJobsDispatch, 0)), 1,
			"Dispatch's principal " + ownJobsDispatch + " sent a delete of the foreign Job " + ownJobsForeign},
		{"foreign-job-delete-refused-by-the-manager", withAuditRow(recordedAuditRow("2026-12-25T13:05:00Z", "delete", ownJobsForeign, ownJobsDispatch, 7)), 1,
			"sent a delete of the foreign Job " + ownJobsForeign},
		{"own-job-delete-denied", deniedDelete(ownJobsDelete), 1, "no successful delete of Dispatch's Job " + ownJobsDelete},
		{"own-job-cancel-denied", deniedDelete(ownJobsCancel), 1, "no successful delete of Dispatch's Job " + ownJobsCancel},
		{"access-denied-for-every-job", allEdits(deniedDelete(ownJobsDelete), deniedDelete(ownJobsCancel)), 1, "status 7 PERMISSION_DENIED"},
		{"own-job-not-deleted", withoutAuditRows("delete", ownJobsDelete), 1, "no successful delete of Dispatch's Job " + ownJobsDelete},
		{"own-job-deleted-by-another-principal", editAuditRows("delete", ownJobsCancel, func(row map[string]any) { row["principal"] = ownJobsPerson }), 1,
			"no successful delete of Dispatch's Job " + ownJobsCancel},
		{"own-job-deleted-under-another-uid", editAuditRows("delete", ownJobsDelete, setField("uid", "9e9e9e9e-0000-4000-8000-000000000001")), 1,
			"the audit log shows no successful delete of Dispatch's Job " + ownJobsDelete + " by " + ownJobsDispatch + " of the Job it made (uid 5d1f0c3e-2b6a-4f61-9a0e-6a7c1b2d3e41, created at 2026-12-25T13:01:59.512Z) after its create; its deletes by that principal: delete at 2026-12-25T13:05:01.004Z, ok, Job uid 9e9e9e9e-0000-4000-8000-000000000001"},
		{"own-job-deleted-and-another-uid-deleted", func(m map[string]any) {
			row := recordedAuditRow("2026-12-25T13:06:00Z", "delete", ownJobsDelete, ownJobsDispatch, 0)
			row["uid"] = "9e9e9e9e-0000-4000-8000-000000000001"
			withAuditRow(row)(m)
		}, 1, "9e9e9e9e-0000-4000-8000-000000000001"},
		{"own-job-deleted-before-created", editAuditRows("delete", ownJobsDelete, setField("timestamp", "2026-12-25T13:01:00Z")), 1,
			"the audit log shows no successful delete of Dispatch's Job " + ownJobsDelete + " by " + ownJobsDispatch + " of the Job it made (uid 5d1f0c3e-2b6a-4f61-9a0e-6a7c1b2d3e41, created at 2026-12-25T13:01:59.512Z) after its create; its deletes by that principal: delete at 2026-12-25T13:01:00Z, ok, Job uid 5d1f0c3e-2b6a-4f61-9a0e-6a7c1b2d3e41"},
		{"own-job-delete-without-uid", editAuditRows("delete", ownJobsDelete, setField("uid", nil)), 3,
			"the audit log's successful delete of Dispatch's Job " + ownJobsDelete + " (delete at 2026-12-25T13:05:01.004Z, ok) names no Job uid or no time"},
		{"own-job-delete-without-time", editAuditRows("delete", ownJobsCancel, setField("timestamp", nil)), 3,
			"the audit log's successful delete of Dispatch's Job " + ownJobsCancel + " (delete at 0001-01-01T00:00:00Z, ok, Job uid 5d1f0c3e-2b6a-4f61-9a0e-6a7c1b2d3e40) names no Job uid or no time"},
		{"own-job-create-without-uid", editAuditRows("create", ownJobsDelete, setField("uid", nil)), 3,
			"the audit log's create of Dispatch's Job " + ownJobsDelete + " (create at 2026-12-25T13:01:59.512Z, ok) names no Job uid or no time"},
		{"own-job-create-without-time", editAuditRows("create", ownJobsCancel, setField("timestamp", nil)), 3,
			"the audit log's create of Dispatch's Job " + ownJobsCancel + " (create at 0001-01-01T00:00:00Z, ok, Job uid 5d1f0c3e-2b6a-4f61-9a0e-6a7c1b2d3e40) names no Job uid or no time"},
		{"own-jobs-made-and-deleted-by-an-unrelated-principal", allEdits(unrelated("create", ownJobsDelete), unrelated("delete", ownJobsDelete),
			unrelated("create", ownJobsCancel), unrelated("delete", ownJobsCancel)), 3,
			"Dispatch's Job " + ownJobsDelete + " was created by " + ownJobsUnrelated + " (create at 2026-12-25T13:01:59.512Z, ok, Job uid 5d1f0c3e-2b6a-4f61-9a0e-6a7c1b2d3e41), not by Dispatch's principal " + ownJobsDispatch},
		{"principal-not-recorded", func(m map[string]any) { delete(m, "principal") }, 3,
			"the record does not name the namespace, Dispatch's principal, the foreign Job, the Job to delete and the Job to cancel"},
		{"own-job-outside-the-name-scheme", renamedOwnJob(ownJobsDelete, "probe-own-k3j9x3"), 3,
			"Dispatch's Job probe-own-k3j9x3 is not named as the build service names its Jobs, zb-<8 hex>-<push n>-<6 lowercase alphanumerics>-plan or -p<i>"},
		{"own-job-with-another-prefix", renamedOwnJob(ownJobsDelete, "za-1a2b3c4d-1-q8w7e6-plan"), 3,
			"Dispatch's Job za-1a2b3c4d-1-q8w7e6-plan is not named as the build service names its Jobs, zb-<8 hex>-<push n>-<6 lowercase alphanumerics>-plan or -p<i>, exactly or with the 5-character suffix generateName adds"},
		{"job-prefix-not-recorded", unrecorded, 0, "Dispatch's principal " + ownJobsDispatch + " created " + ownJobsDelete + " and " + ownJobsCancel},
		{"own-jobs-of-two-prefixes-and-no-recorded-prefix", allEdits(unrecorded, renamedOwnJob(ownJobsDelete, "za-1a2b3c4d-1-q8w7e6-plan")), 3,
			"the build service's Job names give 2 prefixes, za- and zb-, and no --job-prefix names one"},
		{"own-job-outside-the-name-scheme-and-no-recorded-prefix", allEdits(unrecorded, renamedOwnJob(ownJobsDelete, "probe-own-k3j9x3")), 3,
			"Dispatch's Job probe-own-k3j9x3 is not named as the build service names its Jobs, zb-<8 hex>-<push n>-<6 lowercase alphanumerics>-plan or -p<i>, exactly or with the 5-character suffix generateName adds"},
		{"own-jobs-outside-the-name-scheme-and-no-recorded-prefix", allEdits(unrecorded, renamedOwnJob(ownJobsDelete, "hand-made-a"), renamedOwnJob(ownJobsCancel, "hand-made-b")), 3,
			"Dispatch's Job hand-made-a is not named as the build service names its Jobs, <prefix><8 hex>-<push n>-<6 lowercase alphanumerics>-plan or -p<i>, exactly or with the 5-character suffix generateName adds"},
		{"job-prefix-recorded-without-its-hyphen", func(m map[string]any) { m["job_prefix"] = "zb" }, 3,
			`the record names no prefix of the build service's Job names (lowercase letters, digits and hyphens, starting with a letter or digit and ending in -): "zb"`},
		{"audit-log-unread", func(m map[string]any) {
			delete(m, "entries")
			m["read_error"] = "gcloud logging read in project build-project: gcloud exited 1: PERMISSION_DENIED"
		}, 3, "gcloud logging read in project build-project"},
		{"audit-log-not-recorded", func(m map[string]any) { delete(m, "entries") }, 3, "no read of the manager's audit log"},
		{"audit-log-empty", func(m map[string]any) { m["entries"] = []any{} }, 3, "no create of Dispatch's Job " + ownJobsDelete},
		{"own-job-not-created", withoutAuditRows("create", ownJobsDelete), 3, "no create of Dispatch's Job " + ownJobsDelete},
		{"own-job-to-cancel-not-created", withoutAuditRows("create", ownJobsCancel), 3, "no create of Dispatch's Job " + ownJobsCancel},
		{"own-job-create-failed", editAuditRows("create", ownJobsDelete, func(row map[string]any) { row["status_code"] = float64(7) }), 3,
			"no create of Dispatch's Job " + ownJobsDelete},
		{"own-jobs-created-by-two-principals", editAuditRows("create", ownJobsCancel, func(row map[string]any) { row["principal"] = ownJobsPerson }), 3,
			"Dispatch's Job " + ownJobsCancel + " was created by " + ownJobsPerson},
		{"foreign-job-not-created", withoutAuditRows("create", ownJobsForeign), 3, "no create of the foreign Job " + ownJobsForeign},
		{"foreign-job-create-without-uid", editAuditRows("create", ownJobsForeign, setField("uid", nil)), 3, ownJobsForeign},
		{"foreign-job-create-without-time", editAuditRows("create", ownJobsForeign, setField("timestamp", nil)), 3, ownJobsForeign},
		{"foreign-job-created-by-dispatch", editAuditRows("create", ownJobsForeign, func(row map[string]any) { row["principal"] = ownJobsDispatch }), 3,
			"the foreign Job " + ownJobsForeign + " was created by Dispatch's principal"},
		{"own-jobs-are-one-job", func(m map[string]any) { m["own_job_to_cancel"] = ownJobsDelete }, 3, "one Job"},
		{"row-names-no-principal", editAuditRows("delete", ownJobsForeign, func(row map[string]any) { delete(row, "principal") }), 3, "names no principal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, text := runEditedFixture(t, "own-jobs", "pass", tc.edit)
			checkFindings(t, fixtureCase{tc.name, tc.code, tc.fault}, others[tc.name], code, text)
		})
	}
}

func gcloudLog(t *testing.T, entries []any) []byte {
	t.Helper()
	raw := []any{}
	for _, entry := range entries {
		row := entry.(map[string]any)
		payload := map[string]any{
			"@type": "type.googleapis.com/google.cloud.audit.AuditLog", "methodName": row["method"], "resourceName": row["resource"],
			"authenticationInfo": map[string]any{"principalEmail": row["principal"]}, "status": map[string]any{},
		}
		if code, _ := row["status_code"].(float64); code != 0 {
			payload["status"] = map[string]any{"code": code, "message": row["status_message"]}
		}
		if code, ok := row["response_code"]; ok {
			payload["response"] = map[string]any{"@type": "core.k8s.io/v1.Status", "code": code, "status": "Failure"}
		} else if uid, ok := row["uid"]; ok && row["method"] == "io.k8s.batch.v1.jobs.delete" {
			payload["response"] = map[string]any{"@type": "core.k8s.io/v1.Status", "status": "Success", "details": map[string]any{"group": "batch", "kind": "jobs", "uid": uid}}
		} else if ok {
			payload["response"] = map[string]any{"@type": "batch.k8s.io/v1.Job", "metadata": map[string]any{"uid": uid}}
		}
		labels := map[string]any{"authorization.k8s.io/decision": "allow"}
		if extra, ok := row["labels"].(map[string]any); ok {
			maps.Copy(labels, extra)
		}
		raw = append(raw, map[string]any{
			"insertId": row["timestamp"],
			"logName":  "projects/build-project/logs/cloudaudit.googleapis.com%2Factivity", "timestamp": row["timestamp"], "protoPayload": payload, "labels": labels,
			"resource": map[string]any{"type": "k8s_cluster", "labels": map[string]any{"cluster_name": "build-cluster", "location": "us-central1"}},
		})
	}
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func fakeGcloud(t *testing.T, out []byte) (args func(*testing.T) []string) {
	t.Helper()
	dir := t.TempDir()
	log, answer := filepath.Join(dir, "args"), filepath.Join(dir, "answer.json")
	script := "#!/bin/sh\nprintf '%s\\0' \"$@\" > '" + log + "'\ncat '" + answer + "'\n"
	if out == nil {
		script = "#!/bin/sh\nprintf '%s\\0' \"$@\" > '" + log + "'\necho 'ERROR: (gcloud.logging.read) PERMISSION_DENIED: Permission denied for all log views.' >&2\nexit 1\n"
	}
	if err := os.WriteFile(answer, out, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(filepath.Join(dir, "gcloud"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func(t *testing.T) []string {
		t.Helper()
		b, err := os.ReadFile(log)
		if err != nil {
			t.Fatalf("gcloud was not run: %v", err)
		}
		return strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00")
	}
}

func fakeGcloudWithUnlabeledCreate(t *testing.T, rows []any, principal, at string) func(*testing.T) []string {
	t.Helper()
	noise := recordedAuditRow(at, "create", "", principal, 0)
	noise["resource"] = strings.TrimSuffix(buildJobsPath, "/")
	noise["labels"] = map[string]any{"audit.k8s.io/truncated": "true"}
	scoped := gcloudLog(t, rows)
	unscoped := gcloudLog(t, slices.Concat(rows, []any{noise}))
	clauses := regexp.MustCompile(`\([^()]*\)`)
	principalFilter := `protoPayload.authenticationInfo.principalEmail="` + ownJobsDispatch + `"`
	collectionFilter := `protoPayload.resourceName="` + strings.TrimSuffix(buildJobsPath, "/") + `"`
	var called []string
	previous := runCommand
	t.Cleanup(func() { runCommand = previous })
	runCommand = func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name != "gcloud" || len(args) < 3 || args[0] != "logging" || args[1] != "read" {
			t.Fatalf("expected gcloud logging read, got %s %q", name, args)
		}
		called = args
		for _, clause := range clauses.FindAllString(args[2], -1) {
			if strings.Contains(clause, collectionFilter) && strings.Contains(clause, `labels."audit.k8s.io/truncated"="true"`) &&
				strings.Contains(clause, principalFilter) && strings.Contains(clause, " AND ") &&
				!strings.Contains(clause, " OR ") {
				if strings.Contains(strings.Replace(args[2], clause, "", 1), principalFilter) {
					t.Error("the principal filter must leave named Jobs by other principals visible")
				}
				return scoped, nil
			}
		}
		return unscoped, nil
	}
	return func(t *testing.T) []string {
		t.Helper()
		if called == nil {
			t.Fatal("gcloud was not run")
		}
		return called
	}
}

func replay(t *testing.T, sub, record string) (int, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{sub, "--from-file", record}, &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

func TestOwnJobsLiveReadsTheManagersAuditLog(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "own-jobs", "pass.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture map[string]any
	if err := json.Unmarshal(b, &fixture); err != nil {
		t.Fatal(err)
	}
	previousClock := requestClock
	requestClock = clocktest.New(at("2026-12-25T13:11:00.12Z"))
	t.Cleanup(func() { requestClock = previousClock })
	args := fakeGcloud(t, gcloudLog(t, fixture["entries"].([]any)))
	for _, tc := range []struct {
		name string
		env  map[string]string
		want []string
	}{
		{"build-cluster", map[string]string{"--job-prefix": ownJobsPrefix}, []string{
			"--project=build-project", `resource.labels.cluster_name="build-cluster"`,
			`"` + buildJobsPath + ownJobsForeign + `"`, `"` + buildJobsPath + ownJobsDelete + `"`, `"` + buildJobsPath + ownJobsCancel + `"`,
		}},
		{"other-manager", map[string]string{"--cluster": "other-manager", "--project": "other-project", "--namespace": "other-builds"}, []string{
			"--project=other-project", `resource.labels.cluster_name="other-manager"`, `"batch/v1/namespaces/other-builds/jobs/` + ownJobsForeign + `"`,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {

			record := filepath.Join(t.TempDir(), "own-jobs.json")
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append([]string{"own-jobs", "--live", "--foreign-job", ownJobsForeign, "--own-job", ownJobsDelete, "--own-job-to-cancel", ownJobsCancel, "--record", record}, managerFlags(tc.env)...), &stdout, &stderr)
			if code == 2 || tc.name == "build-cluster" && code != 0 {
				t.Fatalf("live exit = %d: %s%s", code, &stdout, &stderr)
			}
			got := args(t)
			if len(got) < 3 || got[0] != "logging" || got[1] != "read" || !slices.Contains(got, "--format=json") {
				t.Fatalf("gcloud ran as %q", got)
			}
			call := strings.Join(got, "\n")
			for _, want := range append(tc.want, `protoPayload.methodName=("io.k8s.batch.v1.jobs.create" OR "io.k8s.batch.v1.jobs.delete")`, `resource.type="k8s_cluster"`) {
				if !strings.Contains(call, want) {
					t.Errorf("gcloud's call lacks %s:\n%s", want, call)
				}
			}
			if tc.name != "build-cluster" {
				return
			}
			if code, text := replay(t, "own-jobs", record); code != 0 {
				t.Fatalf("replay exit = %d: %s", code, text)
			}
			b, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			var recorded map[string]any
			if err := json.Unmarshal(b, &recorded); err != nil {
				t.Fatal(err)
			}
			entries, _ := recorded["entries"].([]any)
			const lower = `timestamp>="2026-12-24T13:11:00.12Z"`
			const upper = `timestamp<="2026-12-25T13:11:00.12Z"`
			filter, _ := recorded["filter"].(string)
			if filter != got[2] || !strings.Contains(filter, lower) || !strings.Contains(filter, upper) {
				t.Errorf("recorded filter %q, want the gcloud filter with %s and %s", filter, lower, upper)
			} else {
				t.Logf("recorded gcloud filter contains %s and %s", lower, upper)
			}
			if recorded["job_prefix"] != ownJobsPrefix {
				t.Errorf("the record holds the Job prefix %v, want %q from --job-prefix", recorded["job_prefix"], ownJobsPrefix)
			}
			if len(entries) != len(fixture["entries"].([]any)) {
				t.Fatalf("recorded %d audit rows, want %d: %s", len(entries), len(fixture["entries"].([]any)), b)
			}
			for _, entry := range entries {
				row := entry.(map[string]any)
				if row["principal"] == ownJobsDispatch && row["uid"] == nil {
					t.Errorf("a row of Dispatch's lost its Job's uid: %v", row)
				}
			}
		})
	}
}

func TestOwnJobsUnreadableAuditLogIsUnknownAndReplaysUnknown(t *testing.T) {
	fakeGcloud(t, nil)
	record := filepath.Join(t.TempDir(), "own-jobs.json")
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), append([]string{"own-jobs", "--foreign-job", ownJobsForeign, "--own-job", ownJobsDelete, "--own-job-to-cancel", ownJobsCancel, "--record", record}, managerFlags(nil)...), &stdout, &stderr)
	if code != 3 || !strings.Contains(stderr.String(), "PERMISSION_DENIED") || strings.Contains(stdout.String(), "PASS") {
		t.Fatalf("exit = %d: %s%s", code, &stdout, &stderr)
	}
	if code, text := replay(t, "own-jobs", record); code != 3 || !strings.Contains(text, "PERMISSION_DENIED") {
		t.Fatalf("replay exit = %d: %s", code, text)
	}
}

func TestOwnJobsLiveReadsATruncatedCreateByItsLabels(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "own-jobs", "pass.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name           string
		noNamedForeign bool
		code           int
		fault          string
	}{
		{"named-foreign-create-and-unrelated-truncation", false, 0, "Dispatch's principal " + ownJobsDispatch + " created " + ownJobsDelete + " and " + ownJobsCancel},
		{"no-named-foreign-create", true, 3, "no create of the foreign Job " + ownJobsForeign},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var fixture map[string]any
			if err := json.Unmarshal(b, &fixture); err != nil {
				t.Fatal(err)
			}
			truncatedCreate("entries", ownJobsCancel, true)(fixture)
			if tc.noNamedForeign {
				withoutAuditRows("create", ownJobsForeign)(fixture)
			}
			args := fakeGcloudWithUnlabeledCreate(t, fixture["entries"].([]any), ownJobsPerson, "2026-12-25T13:00:00.004Z")
			record := filepath.Join(t.TempDir(), "own-jobs.json")
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append([]string{"own-jobs", "--foreign-job", ownJobsForeign, "--own-job", ownJobsDelete, "--own-job-to-cancel", ownJobsCancel, "--record", record}, managerFlags(nil)...), &stdout, &stderr)
			if slices.Contains(args(t), "--freshness=30d") {
				t.Error("gcloud still reads 30 days of audit logs for one ownership probe")
			}
			want := fixtureCase{tc.name, tc.code, tc.fault}
			checkFindings(t, want, nil, code, stdout.String()+stderr.String())
			code, text := replay(t, "own-jobs", record)
			checkFindings(t, want, nil, code, text)
		})
	}
}

func TestAuditLogReadEndsAtItsDeadline(t *testing.T) {
	timeout := requestTimeout
	requestTimeout = time.Second
	t.Cleanup(func() { requestTimeout = timeout })
	dir := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(dir, "gcloud"), []byte("#!/bin/sh\nsleep 120\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/merge-bot/staging":
			_ = json.NewEncoder(w).Encode(map[string]any{"stagings": []any{}})
		case "/repos/acme/widgets/activity":
			_ = json.NewEncoder(w).Encode([]any{map[string]any{"id": 1, "ref": "refs/heads/main", "timestamp": "2026-12-01T00:00:00Z", "activity_type": "push"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("DISPATCH_URL", server.URL)
	t.Setenv("DISPATCH_TOKEN", "")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	start := time.Now()
	var stdout, stderr bytes.Buffer
	code := run(ctx, timeProbeArgs("--from", "2026-12-09T05:00:00Z", "--github-api", server.URL), &stdout, &stderr)
	took := time.Since(start)
	if want := "UNKNOWN: gcloud logging read in project build-project: no answer within 5s"; code != 3 || !strings.Contains(stderr.String(), want) || took > time.Minute {
		t.Fatalf("exit %d after %s, want 3 within a minute naming %q: %s%s", code, took, want, &stdout, &stderr)
	}
}

func TestBuildManagerNamesComeFromFlags(t *testing.T) {
	t.Parallel()
	for _, sub := range [][]string{
		{"own-jobs", "--foreign-job", ownJobsForeign, "--own-job", ownJobsDelete, "--own-job-to-cancel", ownJobsCancel},
		{"build-time", "--repo", "acme/widgets", "--ref-prefix", "checks/staged-build/", "--from", "2026-12-09T05:00:00Z"},
	} {
		for _, missing := range []string{"--cluster", "--project", "--namespace", "--principal"} {
			t.Run(sub[0]+"/without-"+missing, func(t *testing.T) {
				var stdout, stderr bytes.Buffer
				args := append(slices.Clone(sub), managerFlags(map[string]string{missing: ""})...)
				code := run(t.Context(), args, &stdout, &stderr)
				if code != 2 || !strings.Contains(stderr.String(), missing) {
					t.Fatalf("exit = %d, want 2 naming %q: %s%s", code, missing, &stdout, &stderr)
				}
			})
		}
	}
}

func TestOwnJobsReplayInvalidSelectors(t *testing.T) {
	t.Parallel()
	for _, arg := range []string{
		"--cluster=", "--project=", "--namespace=", "--principal=", "--foreign-job=", "--own-job=", "--own-job-to-cancel=", "--job-prefix=", "--job-prefix=zb",
	} {
		t.Run(arg, func(t *testing.T) {
			name, _, _ := strings.Cut(arg, "=")
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"own-jobs", "--from-file", "testdata/own-jobs/pass.json", arg}, &stdout, &stderr)
			checkReplayUsage(t, name, code, stdout.String()+stderr.String())
		})
	}
}

func TestOwnJobsLiveArguments(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no-foreign-job", []string{"--own-job", "a", "--own-job-to-cancel", "b"}, "own-jobs requires --foreign-job, --own-job and --own-job-to-cancel"},
		{"no-own-job", []string{"--foreign-job", "f", "--own-job-to-cancel", "b"}, "own-jobs requires --foreign-job, --own-job and --own-job-to-cancel"},
		{"no-own-job-to-cancel", []string{"--foreign-job", "f", "--own-job", "a"}, "own-jobs requires --foreign-job, --own-job and --own-job-to-cancel"},
		{"one-own-job", []string{"--foreign-job", "f", "--own-job", "a", "--own-job-to-cancel", "a"}, "two distinct Jobs"},
		{"live-and-recorded", []string{"--live", "--from-file", filepath.Join("testdata", "own-jobs", "pass.json")}, "--live reads the audit log now"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append([]string{"own-jobs"}, tc.args...), &stdout, &stderr)
			if code != 2 || !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("exit = %d, want 2 naming %q: %s%s", code, tc.want, &stdout, &stderr)
			}
		})
	}
}

// own-jobs and build-time take the build service's Job name prefix from --job-prefix when it is
// given and refuse a value that is no such prefix. A replay judges by the recorded prefix: the same
// value passes, and a flag naming another is UNKNOWN naming both. A record with no prefix takes it
// from the flag, and without the flag from the Job names it holds, so it replays with the exit and
// output of the record that names the prefix.
func TestJobPrefixComesFromTheFlagOrTheRecord(t *testing.T) {
	t.Parallel()
	const ownJobsPass = "Dispatch's principal " + ownJobsDispatch + " created " + ownJobsDelete + " and " + ownJobsCancel +
		"; the audit log holds 6 rows of the three Jobs in builds-ns on build-cluster\n" +
		"the manager audit verifies calls that reached its API. Use TestMergeBotDeletesOnlyItsOwnJobs to verify Dispatch recorded refusals for foreign Jobs such as " + ownJobsForeign + "\n" +
		"PASS: own-jobs\n"
	const otherPrefix = "is not named as the build service names its Jobs, za-<8 hex>-<push n>-<6 lowercase alphanumerics>-plan or -p<i>, exactly or with the 5-character suffix generateName adds"
	for _, tc := range []struct {
		sub, fixture string
		live         []string
	}{
		{"own-jobs", "pass", []string{"own-jobs", "--foreign-job", ownJobsForeign, "--own-job", ownJobsDelete, "--own-job-to-cancel", ownJobsCancel}},
		{"build-time", "week", []string{"build-time", "--repo", "acme/widgets", "--ref-prefix", "checks/staged-build/", "--from", "2026-12-09T05:00:00Z"}},
	} {
		for _, value := range []string{"", "ZB-", "zb", "-zb-", "z_b-", "zb.-"} {
			t.Run(tc.sub+"/live/--job-prefix="+value, func(t *testing.T) {
				t.Parallel()
				var stdout, stderr bytes.Buffer
				code := run(t.Context(), append(append(slices.Clone(tc.live), managerFlags(nil)...), "--job-prefix="+value), &stdout, &stderr)
				const want = "--job-prefix must be the prefix of the build service's Job names: lowercase letters, digits and hyphens, starting with a letter or digit and ending in -"
				if code != 2 || !strings.Contains(stderr.String(), want) {
					t.Fatalf("exit %d, want 2 naming %q: %s%s", code, want, &stdout, &stderr)
				}
			})
		}
		t.Run(tc.sub+"/replay", func(t *testing.T) {
			t.Parallel()
			r := readFixture[map[string]any](t, tc.sub, tc.fixture)
			if r["job_prefix"] != ownJobsPrefix {
				t.Fatalf("UNKNOWN: the %s fixture records the Job prefix %v, not %q", tc.sub, r["job_prefix"], ownJobsPrefix)
			}
			code, recorded := replayRecord(t, tc.sub, r)
			if code != 0 || !strings.HasSuffix(recorded, "PASS: "+tc.sub+"\n") {
				t.Fatalf("the %s fixture: exit %d, want 0: %s", tc.sub, code, recorded)
			}
			if tc.sub == "own-jobs" && recorded != ownJobsPass {
				t.Errorf("the own-jobs fixture gives %q, want %q", recorded, ownJobsPass)
			}
			if code, text := replayRecord(t, tc.sub, r, "--job-prefix", ownJobsPrefix); code != 0 || text != recorded {
				t.Errorf("the recorded prefix given again: exit %d, want 0 and the recorded output: %s", code, text)
			}
			const differs = `UNKNOWN: --job-prefix "za-" differs from the recorded job-prefix "zb-"`
			if code, text := replayRecord(t, tc.sub, r, "--job-prefix", "za-"); code != 3 || !strings.Contains(text, differs) {
				t.Errorf("another prefix: exit %d, want 3 naming %q: %s", code, differs, text)
			}
			delete(r, "job_prefix")
			if code, text := replayRecord(t, tc.sub, r); code != 0 || text != recorded {
				t.Errorf("a record with no prefix and no flag: exit %d and output %q, want exit 0 and the output %q", code, text, recorded)
			}
			if code, text := replayRecord(t, tc.sub, r, "--job-prefix", ownJobsPrefix); code != 0 || text != recorded {
				t.Errorf("a record with no prefix, given it by the flag: exit %d, want 0 and the recorded output: %s", code, text)
			}
			if code, text := replayRecord(t, tc.sub, r, "--job-prefix", "za-"); code != 3 || !strings.Contains(text, otherPrefix) {
				t.Errorf("a record with no prefix, given another by the flag: exit %d, want 3 naming %q: %s", code, otherPrefix, text)
			}
		})
	}
}
