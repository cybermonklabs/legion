package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func readFixture[T any](t *testing.T, sub, name string) T {
	t.Helper()
	var b []byte
	if sub == "verdict-time" {
		b = verdictFixtureData(t, name)
	} else {
		var err error
		b, err = os.ReadFile(filepath.Join("testdata", sub, name+".json"))
		if err != nil {
			t.Fatal(err)
		}
	}
	var value T
	if err := json.Unmarshal(b, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func stagingObject(r map[string]any, key string) map[string]any { return r[key].(map[string]any) }

func zipJSON(t *testing.T, w http.ResponseWriter, name string, value any) {
	t.Helper()
	z := zip.NewWriter(w)
	f, err := z.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(f).Encode(value); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
}

func stagingLiveHandler(t *testing.T, fixture stagingRecord) http.HandlerFunc {
	t.Helper()
	names := make([]string, 0, len(fixture.Caches))
	for name := range fixture.Caches {
		names = append(names, name)
	}
	slices.Sort(names)
	artifacts := []artifact{{ID: 500, Name: "event-fields"}}
	for i, name := range names {
		a := artifact{ID: int64(601 + i), Name: name}
		a.WorkflowRun.ID, a.WorkflowRun.HeadSHA = fixture.Caches[name].Identity.RunID, fixture.Caches[name].Identity.HeadSHA
		artifacts = append(artifacts, a)
	}
	latest := fixture.Run
	latest.Attempt = fixture.LatestAttempt
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/acme/widgets/actions/runs/101/attempts/1":
			_ = json.NewEncoder(w).Encode(fixture.Run)
		case "/repos/acme/widgets/actions/runs/101":
			_ = json.NewEncoder(w).Encode(latest)
		case "/repos/acme/widgets/actions/runs/101/attempts/1/jobs":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(fixture.Jobs), "jobs": fixture.Jobs})
		case "/repos/acme/widgets/actions/runs/101/artifacts":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(artifacts), "artifacts": artifacts})
		default:
			for i, name := range names {
				if r.URL.Path == fmt.Sprintf("/repos/acme/widgets/actions/artifacts/%d/zip", 601+i) {
					stagingCacheArchive(t, w, fixture.Caches[name])
					return
				}
			}
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}
}

func stagingCacheArchive(t *testing.T, w http.ResponseWriter, evidence stagingCache) {
	t.Helper()
	z := zip.NewWriter(w)
	writeStagingCacheEntries(t, z, evidence)
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
}

func writeStagingCacheEntries(t *testing.T, z *zip.Writer, evidence stagingCache) {
	t.Helper()
	create := func(name string) *json.Encoder {
		f, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		return json.NewEncoder(f)
	}
	if err := create("runtime.bazelrc.sha256").Encode("leg"); err != nil {
		t.Fatal(err)
	}
	if evidence.EmptyPart {
		if err := create("empty-part").Encode("manifest"); err != nil {
			t.Fatal(err)
		}
	}
	for _, invocation := range evidence.Invocations {
		var list []map[string]any
		for name, value := range invocation.Options {
			list = append(list, map[string]any{"optionName": name, "optionValue": value})
		}
		bep := create("ordinary/bep.json")
		if err := bep.Encode(map[string]any{"started": map[string]any{"uuid": invocation.ID, "command": invocation.Command}}); err != nil {
			t.Fatal(err)
		}
		if err := bep.Encode(map[string]any{"structuredCommandLine": map[string]any{"commandLineLabel": "canonical", "sections": []any{map[string]any{"sectionLabel": "command options", "optionList": map[string]any{"option": list}}}}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := create("ordinary/status").Encode(0); err != nil {
		t.Fatal(err)
	}
}

func TestStagingLiveRecordingReplaysTheSameEvidence(t *testing.T) {
	fixture := readFixture[stagingRecord](t, "staging", "synthetic-pass")
	config := "testdata/staging/actions.json"
	jobs := recordedJSON(t, filepath.Join("testdata", "staging", "synthetic-pass.json"))["jobs"].([]any)
	handler := stagingLiveHandler(t, fixture)
	server := newStagingServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/actions/runs/101/attempts/1/jobs" {
			handler(w, r)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"total_count": len(jobs), "jobs": jobs}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	record := filepath.Join(t.TempDir(), "live.json")
	var stdout, stderr bytes.Buffer
	live := []string{"staging", "--actions-config", config, "--shared-cache", "required", "--repo", "acme/widgets", "--run", "101", "--sha", fixture.ExpectedSHA, "--github-api", server.URL, "--record", record}
	if code := run(t.Context(), append(live, legionBotFlags()...), &stdout, &stderr); code != 0 {
		t.Fatalf("live exit %d: %s%s", code, &stdout, &stderr)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var collected stagingRecord
	if err := json.Unmarshal(data, &collected); err != nil {
		t.Fatal(err)
	}
	if len(collected.Jobs) != 6 {
		t.Fatalf("record holds %d jobs, want all 6", len(collected.Jobs))
	}
	raw := recordedJSON(t, record)
	if got := raw["jobs_total_count"]; got != float64(6) {
		t.Errorf("recorded jobs_total_count = %v, want GitHub's 6", got)
	}
	rawJobs := raw["jobs"].([]any)
	wantSteps := [][]string{
		{"Set up job", "Select affected targets", "Complete job"},
		{"Set up job", "Judge jobs", "Complete job"}, {"Set up job", "Run Go tests", "Complete job"},
		{"Build and test"}, {"Build and test"}, {"Set up job", "Build and test", "Complete job"},
	}
	for i, j := range collected.Jobs {
		if len(j.Steps) != len(wantSteps[i]) {
			t.Fatalf("recorded job %d steps = %+v, want %q", j.ID, j.Steps, wantSteps[i])
		}
		rawSteps := rawJobs[i].(map[string]any)["steps"].([]any)
		for k, step := range j.Steps {
			if step.Name != wantSteps[i][k] || step.Status != "completed" ||
				step.Conclusion == nil || *step.Conclusion != "success" {
				t.Errorf("recorded job %d step %d = %+v, want completed %q", j.ID, k+1, step, wantSteps[i][k])
			}
			if got := rawSteps[k].(map[string]any)["number"]; got != float64(k+1) {
				t.Errorf("recorded job %d step %q number = %v, want %d", j.ID, step.Name, got, k+1)
			}
		}
	}
	if !t.Failed() {
		t.Log("recorded total_count 6 and every step number for all 6 attempt-1 jobs")
	}
	if len(collected.Caches) != len(fixture.Caches) || collected.LatestAttempt != fixture.LatestAttempt {
		t.Fatalf("record holds %d cache artifacts at latest attempt %d, want %d at %d: %v", len(collected.Caches), collected.LatestAttempt, len(fixture.Caches), fixture.LatestAttempt, collected.Caches)
	}
	for name, want := range fixture.Caches {
		got, ok := collected.Caches[name]
		if !ok || got.Identity != want.Identity || got.EmptyPart != want.EmptyPart || len(got.Invocations) != len(want.Invocations) {
			t.Fatalf("record lost %s's evidence: %+v, want %+v", name, got, want)
		}
		for i := range want.Invocations {
			if got.Invocations[i].ID != want.Invocations[i].ID || !maps.Equal(got.Invocations[i].Options, want.Invocations[i].Options) {
				t.Fatalf("record lost %s's invocation %d: %+v, want %+v", name, i, got.Invocations[i], want.Invocations[i])
			}
		}
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), []string{"staging", "--from-file", record}, &stdout, &stderr); code != 0 {
		t.Fatalf("replay exit %d: %s", code, &stderr)
	}
}

func TestStagingLiveRecordingKeepsTheSharedCacheSetting(t *testing.T) {
	fixture := readFixture[stagingRecord](t, "staging", "synthetic-pass")
	for _, cache := range fixture.Caches {
		for _, invocation := range cache.Invocations {
			delete(invocation.Options, "remote_cache")
			delete(invocation.Options, "remote_upload_local_results")
		}
	}
	server := newStagingServer(t, stagingLiveHandler(t, fixture))
	defer server.Close()
	record := filepath.Join(t.TempDir(), "live.json")
	var stdout, stderr bytes.Buffer
	live := []string{"staging", "--actions-config", "testdata/staging/actions.json", "--shared-cache", "none", "--repo", "acme/widgets", "--run", "101", "--sha", fixture.ExpectedSHA, "--github-api", server.URL, "--record", record}
	if code := run(t.Context(), append(live, legionBotFlags()...), &stdout, &stderr); code != 0 {
		t.Fatalf("live exit %d: %s%s", code, &stdout, &stderr)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var collected stagingRecord
	if err := json.Unmarshal(data, &collected); err != nil {
		t.Fatal(err)
	}
	if collected.SharedCache != "none" {
		t.Fatalf("record names shared cache %q, want none", collected.SharedCache)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), []string{"staging", "--from-file", record}, &stdout, &stderr); code != 0 {
		t.Fatalf("replay exit %d: %s", code, &stderr)
	}
}

func TestStagingLiveRecordsIncompleteAttemptJobList(t *testing.T) {
	fixture := readFixture[stagingRecord](t, "staging", "synthetic-pass")
	handler := stagingLiveHandler(t, fixture)
	server := newStagingServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/actions/runs/101/attempts/1/jobs" {
			handler(w, r)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"total_count": 6, "jobs": fixture.Jobs[:5]}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "partial.json")
	args := []string{"staging", "--actions-config", "testdata/staging/actions.json", "--repo", "acme/widgets",
		"--run", "101", "--sha", fixture.ExpectedSHA, "--github-api", server.URL, "--record", path}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), append(args, legionBotFlags()...), &stdout, &stderr)
	if code != 3 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "total_count") {
		t.Fatalf("live exit %d, stdout %q, stderr %q, want UNKNOWN naming total_count", code, &stdout, &stderr)
	}
	t.Logf("live exit %d, stderr %q", code, &stderr)
	record := recordedJSON(t, path)
	if got := record["jobs_total_count"]; got != float64(6) {
		t.Errorf("recorded jobs_total_count = %v, want GitHub's 6", got)
	}
	if jobs, ok := record["jobs"].([]any); !ok || len(jobs) != 5 {
		t.Errorf("recorded %d jobs, want the 5 GitHub returned", len(jobs))
	}
	liveDiagnostic := stderr.String()
	stdout.Reset()
	stderr.Reset()
	code = run(t.Context(), []string{"staging", "--from-file", path}, &stdout, &stderr)
	if code != 3 || stdout.Len() != 0 || stderr.String() != liveDiagnostic {
		t.Errorf("replay exit %d, stdout %q, stderr %q, want exit 3 and %q", code, &stdout, &stderr, liveDiagnostic)
	}
}

func TestStagingLiveArtifactArchives(t *testing.T) {
	fixture := readFixture[stagingRecord](t, "staging", "synthetic-pass")
	evidence := fixture.Caches["bazel-bep-test-arm64-1"]
	archive, err := os.Create(filepath.Join(t.TempDir(), "leg.zip"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = archive.Close() })
	z := zip.NewWriter(archive)
	log, err := z.CreateHeader(&zip.FileHeader{Name: "ordinary/testlogs/test.log", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	var padding [64 << 10]byte
	for range inputLimit/len(padding) + 1 {
		if _, err := log.Write(padding[:]); err != nil {
			t.Fatal(err)
		}
	}
	writeStagingCacheEntries(t, z, evidence)
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := archive.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() <= inputLimit {
		t.Fatalf("fixture archive is %d bytes, want more than %d", info.Size(), inputLimit)
	}
	small := httptest.NewRecorder()
	stagingCacheArchive(t, small, evidence)
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	for _, tc := range []struct {
		name       string
		limit      int64
		serve      http.HandlerFunc
		code       int
		diagnostic string
	}{
		{"large ignored member", 0, func(w http.ResponseWriter, r *http.Request) {
			http.ServeContent(w, r, "leg.zip", time.Time{}, io.NewSectionReader(archive, 0, info.Size()))
		}, 0, "PASS: staging"},
		{"truncated zip", 0, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(small.Body.Bytes()[:small.Body.Len()-22])
		}, 3, "UNKNOWN: artifact bazel-bep-test-arm64-1: invalid zip"},
		{"corrupt zip", 0, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "not a zip archive")
		}, 3, "UNKNOWN: artifact bazel-bep-test-arm64-1: invalid zip"},
		{"declared archive past the disk bound", 0, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "2147483649")
			w.WriteHeader(http.StatusOK)
		}, 3, "UNKNOWN: artifact bazel-bep-test-arm64-1 (601) is 2147483649 bytes, exceeds 2147483648-byte limit"},
		{"cut archive", 0, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "1000")
			_, _ = w.Write(make([]byte, 10))
		}, 3, "UNKNOWN: GitHub /repos/acme/widgets/actions/artifacts/601/zip: download to a temporary file stopped after 10 bytes: unexpected EOF"},
		{"endless archive past the disk bound", 1 << 20, func(w http.ResponseWriter, r *http.Request) {
			w.(http.Flusher).Flush()
			chunk := make([]byte, 64<<10)
			for range 1 << 10 {
				if _, err := w.Write(chunk); err != nil {
					return
				}
			}
			<-r.Context().Done()
		}, 3, "UNKNOWN: artifact bazel-bep-test-arm64-1 (601) is more than 1048576 bytes, exceeds the limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.limit != 0 {
				bound := artifactLimit
				artifactLimit = tc.limit
				t.Cleanup(func() { artifactLimit = bound })
			}
			live := stagingLiveHandler(t, fixture)
			server := newStagingServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/repos/acme/widgets/actions/artifacts/601/zip" {
					tc.serve(w, r)
					return
				}
				live(w, r)
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			var stdout, stderr bytes.Buffer
			args := []string{"staging", "--actions-config", "testdata/staging/actions.json", "--shared-cache", "required", "--repo", "acme/widgets", "--run", "101", "--sha", fixture.ExpectedSHA, "--github-api", server.URL}
			code := run(ctx, append(args, legionBotFlags()...), &stdout, &stderr)
			if output := stdout.String() + stderr.String(); code != tc.code || !strings.Contains(output, tc.diagnostic) {
				t.Errorf("exit %d, want %d with %q: %s", code, tc.code, tc.diagnostic, output)
			}
			if files, err := os.ReadDir(scratch); err != nil || len(files) != 0 {
				t.Errorf("temporary archives after staging: %v, %v", files, err)
			}
		})
	}
}

func TestLiveReadFailureIsUnknownAndItsRecordingReplaysUnknown(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "not readable", http.StatusForbidden) }))
	defer server.Close()
	record := filepath.Join(t.TempDir(), "failed.json")
	var stdout, stderr bytes.Buffer
	before := filepath.Join("testdata", "required-set", "profile-cutover.json")
	args := []string{"required-set", "--repo", "acme/widgets", "--github-api", server.URL, "--profile", "cutover", "--before", before, "--record", record}
	if code := run(t.Context(), append(args, legionRequiredSetFlags()...), &stdout, &stderr); code != 3 || !strings.Contains(stderr.String(), "HTTP 403") {
		t.Fatalf("exit=%d stdout=%s stderr=%s", code, &stdout, &stderr)
	}
	if _, err := os.Stat(record); err != nil {
		t.Fatalf("failed live read did not keep its recording: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), []string{"required-set", "--from-file", record}, &stdout, &stderr); code != 3 || !strings.Contains(stderr.String(), "HTTP 403") {
		t.Fatalf("replay exit=%d stdout=%s stderr=%s", code, &stdout, &stderr)
	}
}

func writerRepo(t *testing.T, times ...string) (string, []string) {
	t.Helper()
	return writerRepoFormat(t, "sha1", times...)
}

func writerRepoFormat(t *testing.T, format string, times ...string) (string, []string) {
	t.Helper()
	dir := t.TempDir()
	git := func(at string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_DATE="+at, "GIT_COMMITTER_DATE="+at)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("", "init", "-q", "-b", "main", "--object-format="+format)
	var commits []string
	for _, at := range times {
		git(at, "commit", "-q", "--allow-empty", "-m", "merge at "+at)
		commits = append(commits, git("", "rev-parse", "HEAD"))
	}
	return dir, commits
}

func TestWriterLiveRecordsWhatItReads(t *testing.T) {
	writerLiveRecordsWhatItReads(t, "sha1", 40)
}

func TestWriterLiveRecordsWhatItReadsOfASHA256Repository(t *testing.T) {
	writerLiveRecordsWhatItReads(t, "sha256", 64)
}

func writerLiveRecordsWhatItReads(t *testing.T, format string, digits int) {
	t.Helper()
	sha := func(prefix string) string { return strings.Repeat(prefix, digits/len(prefix)) }
	dir, commits := writerRepoFormat(t, format, "2026-12-07T10:00:00Z", "2026-12-08T22:00:00Z", "2026-12-08T23:30:00Z", "2026-12-09T01:00:05Z", "2026-12-10T00:30:00Z")
	older, boundary, queued, merge, tip := commits[0], commits[1], commits[2], commits[3], commits[4]
	head6, head7, head8, head10 := sha("a006"), sha("a007"), sha("a008"), sha("a010")
	t.Setenv("BUILD_WORKSPACE_DIRECTORY", dir)
	for _, tc := range []struct {
		name, secondPage, githubMain, compare, message string
		code                                           int
		activityElsewhere, activityEnds                bool
	}{
		{"pass", "failure", tip, "", "main: 2 commits on 2026-12-09", 0, false, false},
		{"second-page-success-stands", "success", tip, "", "stands at the day's end on #8's head " + head8, 1, false, false},
		{"second-page-unreadable", "unreadable", tip, "", "HTTP 503", 3, false, false},
		{"github-main-ahead", "failure", sha("e0e0"), "ahead", "PASS", 0, false, false},
		{"github-main-diverged", "failure", sha("e0e0"), "diverged", "is not on GitHub's main " + sha("e0e0") + ": GitHub compares them as diverged", 3, false, false},
		{"activity-link-elsewhere", "failure", tip, "", "leaves " + "http://127.0.0.1", 3, true, false},
		{"activity-ends-early", "failure", tip, "", "no update of main in its activity log brought " + queued, 3, false, true},
		{"force-push-compare", "failure", tip, "", "main: 2 commits on 2026-12-09", 0, false, false},
		{"main-created", "failure", tip, "", "main: 2 commits on 2026-12-09", 0, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var reads []string
			rulesetPath := fmt.Sprintf("/repos/acme/widgets/rulesets/%d", legionWriter.RulesetID)
			cutoverState := map[string]any{
				"id": legionWriter.RulesetID, "target": "branch", "enforcement": "active",
				"conditions":    map[string]any{"ref_name": map[string]any{"include": []any{"refs/heads/" + legionWriter.Branch}, "exclude": []any{}}},
				"bypass_actors": []any{map[string]any{"actor_id": 5, "actor_type": "RepositoryRole", "bypass_mode": "always"}},
				"rules": []any{map[string]any{"type": "required_status_checks", "parameters": map[string]any{
					"required_status_checks": []any{map[string]any{"context": legionWriter.Check, "integration_id": legionWriter.AppID}},
				}}},
			}
			bot := map[string]any{"login": legionBot.Login, "id": legionBot.ID}
			checkRun := func(id int64, head, conclusion, at string) map[string]any {
				return map[string]any{"id": id, "name": legionWriter.Check, "status": "completed", "conclusion": conclusion, "head_sha": head, "started_at": at, "completed_at": at, "app": map[string]any{"id": legionWriter.AppID}}
			}
			pull := func(number int, head, commit, mergedAt string) map[string]any {
				return map[string]any{"number": number, "head": map[string]any{"sha": head}, "merged_at": mergedAt, "merge_commit_sha": commit, "merged_by": bot}
			}
			merged := map[string]map[string]any{
				tip:      pull(9, sha("a009"), tip, "2026-12-10T00:30:00Z"),
				merge:    pull(7, head7, merge, "2026-12-09T01:00:05Z"),
				queued:   pull(6, head6, queued, "2026-12-09T00:30:00Z"),
				boundary: pull(2, sha("a002"), boundary, "2026-12-08T23:00:00Z"),
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				reads = append(reads, r.URL.Path)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				next := func() {
					q := r.URL.Query()
					q.Set("page", "2")
					w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?%s>; rel="next"`, r.Host, r.URL.Path, q.Encode()))
				}
				page := r.URL.Query().Get("page")
				if strings.HasSuffix(r.URL.Path, "/check-runs") {
					if q := r.URL.Query(); q.Get("check_name") != legionWriter.Check || q.Get("app_id") != fmt.Sprint(legionWriter.AppID) || q.Get("filter") != "all" {
						t.Errorf("check runs read as %s, not every %s run of App %d", r.URL.RawQuery, legionWriter.Check, legionWriter.AppID)
					}
				}
				commit, _ := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/repos/acme/widgets/commits/"), "/pulls")
				switch path := r.URL.Path; {
				case path == "/api/v2/merge-bot/journal":
					if r.URL.Query().Get("repo") != "acme/widgets" {
						t.Errorf("journal read as %s", r.URL.RawQuery)
					}
					row := func(id, number int, head, before, commit, landed, intended, posted, confirmed string) map[string]any {
						return map[string]any{
							"id": id, "staging": "019b4a00-0000-7000-8000-000000000009", "action": "success_posted", "main_before": before,
							"layers":       []any{map[string]any{"number": number, "head": head, "commit": commit, "landed_at": landed}},
							"refused_kind": "", "refused_reason": "",
							"intended_at": intended, "posted_at": posted, "confirmed_at": confirmed, "refused_at": nil, "failure_posted_at": nil,
						}
					}
					if day := r.URL.Query().Get("day"); day != "2026-12-09" {
						t.Errorf("journal read for %s, not only for the day", day)
					}
					entries := []any{
						row(6, 6, head6, boundary, queued, "2026-12-09T00:30:00Z", "2026-12-08T23:59:59.5Z", "2026-12-08T23:59:59.8Z", "2026-12-09T00:30:03Z"),
						row(7, 7, head7, queued, merge, "2026-12-09T01:00:05Z", "2026-12-09T01:00:00.2Z", "2026-12-09T01:00:01Z", "2026-12-09T01:00:06Z"),
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"entries": entries})
				case path == "/repos/acme/widgets/git/ref/heads/main":
					_ = json.NewEncoder(w).Encode(map[string]any{"object": map[string]any{"sha": tc.githubMain}})
				case path == "/repos/acme/widgets/compare/"+tip+"..."+tc.githubMain && tc.compare != "":
					_ = json.NewEncoder(w).Encode(map[string]any{"status": tc.compare})
				case path == "/repos/acme/widgets/compare/"+sha("dead")+"..."+tip:
					_ = json.NewEncoder(w).Encode(map[string]any{"status": "diverged", "merge_base_commit": map[string]any{"sha": merge}})
				case path == "/repos/acme/widgets/activity":
					if r.URL.Query().Get("ref") != "refs/heads/main" {
						t.Errorf("activity read as %s", r.URL.RawQuery)
					}
					update := func(id int, before, after, at string) map[string]any {
						return map[string]any{"id": id, "before": before, "after": after, "timestamp": at, "activity_type": "pr_merge", "actor": bot}
					}
					link := func(cursor string) {
						host := "http://" + r.Host
						if tc.activityElsewhere {
							host = "http://example.invalid"
						}
						w.Header().Set("Link", fmt.Sprintf(`<%s/repositories/1/activity?ref=refs%%2Fheads%%2Fmain&per_page=100&after=%s>; rel="next"`, host, cursor))
					}
					switch r.URL.Query().Get("after") {
					case "":
						if !tc.activityEnds {
							link("two")
						}
						first := update(5, merge, tip, "2026-12-10T00:30:00Z")
						if tc.name == "force-push-compare" {
							first = map[string]any{"id": 5, "before": sha("dead"), "after": tip, "timestamp": "2026-12-10T00:30:00Z", "activity_type": "force_push", "actor": bot}
						}
						_ = json.NewEncoder(w).Encode([]any{first, update(4, queued, merge, "2026-12-09T01:00:05Z")})
					default:
						t.Errorf("activity read past its first page at %s", r.URL)
						_ = json.NewEncoder(w).Encode([]any{})
					}
				case path == "/repositories/1/activity":
					switch r.URL.Query().Get("after") {
					case "two":
						link := fmt.Sprintf(`<http://%s/repositories/1/activity?ref=refs%%2Fheads%%2Fmain&per_page=100&after=three>; rel="next"`, r.Host)
						w.Header().Set("Link", link)
						second := map[string]any{"id": 2, "before": older, "after": boundary, "timestamp": "2026-12-08T23:00:00Z", "activity_type": "pr_merge", "actor": bot}
						if tc.name == "main-created" {
							second = map[string]any{"id": 2, "before": sha("0"), "after": boundary, "timestamp": "2026-12-08T23:00:00Z", "activity_type": "branch_creation", "actor": bot}
						}
						_ = json.NewEncoder(w).Encode([]any{
							map[string]any{"id": 3, "before": boundary, "after": queued, "timestamp": "2026-12-09T00:30:00Z", "activity_type": "pr_merge", "actor": bot},
							second,
						})
					default:
						t.Errorf("activity read past the update that brought the walk's boundary: %s", r.URL)
						_ = json.NewEncoder(w).Encode([]any{})
					}
				case strings.HasSuffix(path, "/pulls") && merged[commit] != nil:
					unmerged := map[string]any{"number": 3, "head": map[string]any{"sha": sha("a003")}, "merged_at": nil, "merge_commit_sha": sha("e003")}
					_ = json.NewEncoder(w).Encode([]any{unmerged, merged[commit]})
				case strings.HasPrefix(path, "/repos/acme/widgets/pulls/"):
					for _, p := range merged {
						if path == fmt.Sprintf("/repos/acme/widgets/pulls/%d", p["number"]) {
							_ = json.NewEncoder(w).Encode(p)
						}
					}
				case path == "/repos/acme/widgets/pulls" && r.URL.Query().Get("state") == "closed":
					_ = json.NewEncoder(w).Encode([]any{})
				case path == "/repos/acme/widgets/pulls" && page == "1":
					next()
					_ = json.NewEncoder(w).Encode([]any{map[string]any{"number": 8, "created_at": "2026-12-08T12:00:00Z", "updated_at": "2026-12-09T03:00:00Z", "head": map[string]any{"sha": head8}}})
				case path == "/repos/acme/widgets/pulls" && page == "2":
					_ = json.NewEncoder(w).Encode([]any{map[string]any{"number": 10, "created_at": "2026-12-08T12:00:00Z", "updated_at": "2026-12-09T03:00:00Z", "head": map[string]any{"sha": head10}}})
				case path == "/repos/acme/widgets/commits/"+head6+"/check-runs":
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "check_runs": []any{checkRun(60, head6, "success", "2026-12-09T00:29:59Z")}})
				case path == "/repos/acme/widgets/commits/"+head7+"/check-runs":
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "check_runs": []any{checkRun(70, head7, "success", "2026-12-09T01:00:01Z")}})
				case path == "/repos/acme/widgets/commits/"+head8+"/check-runs" && page == "1":
					next()
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 2, "check_runs": []any{checkRun(80, head8, "failure", "2026-12-09T02:00:00Z")}})
				case path == "/repos/acme/widgets/commits/"+head8+"/check-runs" && page == "2":
					if tc.secondPage == "unreadable" {
						http.Error(w, "unavailable", http.StatusServiceUnavailable)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 2, "check_runs": []any{checkRun(81, head8, tc.secondPage, "2026-12-09T03:00:00Z")}})
				case path == "/repos/acme/widgets/commits/"+head10+"/check-runs":
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 0, "check_runs": []any{}})
				case path == rulesetPath:
					admin := map[string]any{"actor_id": 5, "actor_type": "RepositoryRole", "bypass_mode": "always"}
					_ = json.NewEncoder(w).Encode(map[string]any{"id": legionWriter.RulesetID, "bypass_actors": []any{admin}, "rules": []any{map[string]any{"type": "required_linear_history"}}})
				case path == rulesetPath+"/history":
					_ = json.NewEncoder(w).Encode([]any{map[string]any{"version_id": 2, "actor": map[string]any{"id": 5074378, "type": "User"}, "updated_at": "2026-12-01T00:00:00Z"}})
				case path == rulesetPath+"/history/2":
					_ = json.NewEncoder(w).Encode(map[string]any{"version_id": 2, "updated_at": "2026-12-01T00:00:00Z", "state": cutoverState})
				default:
					t.Errorf("unexpected read %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			t.Setenv("DISPATCH_URL", server.URL)
			record := filepath.Join(t.TempDir(), "writer.json")
			var stdout, stderr bytes.Buffer
			session := trainSession(t, map[string][]string{"2026-12-09": {}})
			args := append([]string{"writer", "--repo", "acme/widgets", "--day", "2026-12-09", "--main-ref", "main", "--github-api", server.URL, "--record", record, "--session", session}, writerTargetFlags(legionWriter)...)
			code := run(t.Context(), args, &stdout, &stderr)
			if output := stdout.String() + stderr.String(); code != tc.code || !strings.Contains(output, tc.message) {
				t.Fatalf("live writer exit=%d, want %d with %q: %s", code, tc.code, tc.message, output)
			}
			if tc.secondPage == "unreadable" || tc.activityElsewhere {
				return
			}
			if tc.activityEnds {
				data, err := os.ReadFile(record)
				if err != nil {
					t.Fatal(err)
				}
				var recorded writerRecord
				if err := json.Unmarshal(data, &recorded); err != nil {
					t.Fatal(err)
				}
				var walked []string
				for _, c := range recorded.Main {
					walked = append(walked, c.SHA)
				}
				if want := []string{tip, merge, queued}; !slices.Equal(walked, want) {
					t.Errorf("recorded history %v, want %v: the walk stops at the first commit the ended log cannot date", walked, want)
				}
				return
			}
			if last := reads[len(reads)-1]; last != rulesetPath {
				t.Errorf("the last read is %s, not the ruleset: %v", last, reads)
			}
			data, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			var recorded writerRecord
			if err := json.Unmarshal(data, &recorded); err != nil {
				t.Fatal(err)
			}
			var walked []string
			for _, c := range recorded.Main {
				walked = append(walked, c.SHA)
			}
			if len(recorded.Activity) != 4 || recorded.Activity[3].After != boundary {
				t.Errorf("recorded activity %v, want the two pages down to the update that brought %s", recorded.Activity, boundary)
			}
			if base := recorded.ForceBases[sha("dead")+"..."+tip]; tc.name == "force-push-compare" && base != merge {
				t.Errorf("recorded force-push merge bases %v, want %s for the force push to the tip", recorded.ForceBases, merge)
			}
			if len(recorded.Journal) != 2 {
				t.Errorf("recorded journal %v, want the day's two rows", recorded.Journal)
			}
			if want := []string{tip, merge, queued, boundary}; !slices.Equal(walked, want) || slices.Contains(walked, older) {
				t.Errorf("recorded history %v, want %v: down to the first commit merged before the day and no further", walked, want)
			}
			if len(recorded.Checks[head8]) != 2 || len(recorded.OpenPulls) != 2 {
				t.Errorf("the record lacks a second page: checks %v, open pulls %v", recorded.Checks[head8], recorded.OpenPulls)
			}
			var fields map[string]any
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			if compared, _ := fields["tip_compare"].(string); compared != tc.compare {
				t.Errorf("recorded tip comparison %q, want %q", compared, tc.compare)
			}
			stdout.Reset()
			stderr.Reset()
			if replay := run(t.Context(), []string{"writer", "--from-file", record}, &stdout, &stderr); replay != code {
				t.Fatalf("replay exit=%d, live %d: %s%s", replay, code, &stdout, &stderr)
			}
		})
	}
}

func TestWriterLiveMainRefIsReadOrRefused(t *testing.T) {
	dir, _ := writerRepo(t, "2026-12-08T23:00:00Z")
	t.Setenv("BUILD_WORKSPACE_DIRECTORY", dir)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"entries":[]}`)
	}))
	defer server.Close()
	t.Setenv("DISPATCH_URL", server.URL)
	for _, tc := range []struct {
		ref, message string
		code         int
	}{
		{"origin/no-such-branch", "git log --first-parent origin/no-such-branch", 3},
		{"--output=/tmp/x", "--main-ref must name a git ref", 2},
	} {
		var stdout, stderr bytes.Buffer
		args := append([]string{"writer", "--repo", "acme/widgets", "--day", "2026-12-09", "--main-ref", tc.ref, "--github-api", server.URL}, writerTargetFlags(legionWriter)...)
		code := run(t.Context(), args, &stdout, &stderr)
		if code != tc.code || !strings.Contains(stderr.String(), tc.message) || strings.Contains(stdout.String(), "PASS") {
			t.Errorf("--main-ref %s: exit=%d, want %d with %q: %s%s", tc.ref, code, tc.code, tc.message, &stdout, &stderr)
		}
	}
}

func TestWriterLiveShallowHistoryIsUnknown(t *testing.T) {
	dir, commits := writerRepo(t, "2026-12-08T23:00:00Z", "2026-12-09T01:00:05Z", "2026-12-10T00:30:00Z")
	clone := filepath.Join(t.TempDir(), "clone")
	if out, err := exec.Command("git", "clone", "-q", "--depth", "2", "file://"+dir, clone).CombinedOutput(); err != nil {
		t.Fatalf("git clone --depth 2: %v\n%s", err, out)
	}
	t.Setenv("BUILD_WORKSPACE_DIRECTORY", clone)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/merge-bot/journal" {
			t.Errorf("read %s after a shallow history", r.URL)
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprint(w, `{"entries":[]}`)
	}))
	defer server.Close()
	t.Setenv("DISPATCH_URL", server.URL)
	var stdout, stderr bytes.Buffer
	args := append([]string{"writer", "--repo", "acme/widgets", "--day", "2026-12-09", "--main-ref", "origin/main", "--github-api", server.URL}, writerTargetFlags(legionWriter)...)
	code := run(t.Context(), args, &stdout, &stderr)
	if want := "is shallow: origin/main's first-parent history stops at " + commits[1]; code != 3 || !strings.Contains(stderr.String(), want) || strings.Contains(stdout.String(), "PASS") {
		t.Fatalf("shallow clone: exit=%d, want 3 with %q: %s%s", code, want, &stdout, &stderr)
	}
}

func TestStagingLiveDefaultSHAUsesDispatchAssociation(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		code          int
	}{
		{"same_day", "", 0},
		{"previous_day", "", 0},
		{"mismatched_sha", "differs from staging", 1},
		{"no_association", "was not found", 3},
		{"wrong_run", "was not found", 3},
		{"conflicting_associations", "several staging SHAs", 3},
		{"unreadable_dispatch", "503", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := readFixture[stagingRecord](t, "staging", "synthetic-pass")
			fixture.Run.CreatedAt = time.Date(2026, 12, 9, 0, 5, 0, 0, time.UTC)
			expected := fixture.ExpectedSHA
			if tc.name == "mismatched_sha" {
				expected = strings.Repeat("b", 40)
			}
			github := stagingLiveHandler(t, fixture)
			var previousReads, currentReads atomic.Int64
			server := newStagingServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v2/merge-bot/staging" {
					github.ServeHTTP(w, r)
					return
				}
				if r.URL.Query().Get("repo") != "acme/widgets" {
					t.Errorf("association lookup names another repository: %s", r.URL)
				}
				day := r.URL.Query().Get("day")
				switch day {
				case "2026-12-08":
					previousReads.Add(1)
				case "2026-12-09":
					currentReads.Add(1)
				default:
					t.Errorf("association lookup names another day: %s", r.URL)
				}
				if tc.name == "unreadable_dispatch" {
					http.Error(w, "staging association unavailable", http.StatusServiceUnavailable)
					return
				}
				var rows []any
				at := "2026-12-09"
				if tc.name == "previous_day" {
					at = "2026-12-08"
				}
				if tc.name != "no_association" && (day == at || tc.name == "conflicting_associations") {
					sha, runID := expected, int64(101)
					if tc.name == "wrong_run" {
						runID = 102
					}
					if tc.name == "conflicting_associations" && day == "2026-12-09" {
						sha = strings.Repeat("c", 40)
					}
					rows = append(rows, map[string]any{
						"id": "019b0234-1234-7000-8000-000000000001", "sha": sha, "tree": "tree",
						"pushes": []any{map[string]any{"n": 1, "run": runID}},
					})
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"stagings": rows})
			}))
			defer server.Close()
			t.Setenv("DISPATCH_URL", server.URL)
			record := filepath.Join(t.TempDir(), "default-sha.json")
			var stdout, stderr bytes.Buffer
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			args := []string{"staging", "--actions-config", "testdata/staging/actions.json", "--shared-cache", "required", "--repo", "acme/widgets", "--run", "101", "--github-api", server.URL, "--record", record}
			code := run(ctx, append(args, legionBotFlags()...), &stdout, &stderr)
			if output := stdout.String() + stderr.String(); code != tc.code || !strings.Contains(output, tc.message) {
				t.Fatalf("default staging SHA exit=%d, want %d with %q: %s", code, tc.code, tc.message, output)
			}
			if previousReads.Load()+currentReads.Load() == 0 {
				t.Fatal("default SHA never read its independent Dispatch association")
			}
			if tc.name != "unreadable_dispatch" && (previousReads.Load() != 1 || currentReads.Load() != 1) {
				t.Fatalf("lookup omitted a boundary day: previous=%d current=%d", previousReads.Load(), currentReads.Load())
			}
			if tc.code != 3 {
				data, err := os.ReadFile(record)
				if err != nil {
					t.Fatal(err)
				}
				var collected stagingRecord
				if err := json.Unmarshal(data, &collected); err != nil {
					t.Fatal(err)
				}
				if collected.ExpectedSHA != expected || collected.Run.HeadSHA != fixture.Run.HeadSHA {
					t.Fatalf("independent expected/observed heads were collapsed: expected=%s observed=%s", collected.ExpectedSHA, collected.Run.HeadSHA)
				}
			}
		})
	}
}

func TestStagingLiveSlowArtifactOutlastsTheRequestTimeout(t *testing.T) {
	fixture := readFixture[stagingRecord](t, "staging", "synthetic-pass")
	archive := httptest.NewRecorder()
	stagingCacheArchive(t, archive, fixture.Caches["bazel-bep-test-arm64-1"])
	timeout := requestTimeout
	requestTimeout = 500 * time.Millisecond
	t.Cleanup(func() { requestTimeout = timeout })
	live := stagingLiveHandler(t, fixture)
	server := newStagingServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/actions/artifacts/601/zip" {
			live(w, r)
			return
		}
		b := archive.Body.Bytes()
		_, _ = w.Write(b[:len(b)/2])
		w.(http.Flusher).Flush()
		select {
		case <-time.After(4 * requestTimeout):
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write(b[len(b)/2:])
	}))
	defer server.Close()
	var stdout, stderr bytes.Buffer
	args := []string{"staging", "--actions-config", "testdata/staging/actions.json", "--shared-cache", "required", "--repo", "acme/widgets", "--run", "101", "--sha", fixture.ExpectedSHA, "--github-api", server.URL}
	code := run(t.Context(), append(args, legionBotFlags()...), &stdout, &stderr)
	if output := stdout.String() + stderr.String(); code != 0 || !strings.Contains(output, "PASS: staging") {
		t.Errorf("exit %d, want 0 with PASS: %s", code, output)
	}
}
