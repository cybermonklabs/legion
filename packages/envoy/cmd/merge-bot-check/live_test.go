package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	b, err := os.ReadFile(filepath.Join("testdata", sub, name+".json"))
	if err != nil {
		t.Fatal(err)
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

// stagingLiveHandler serves a staging push run, its latest attempt, jobs and artifacts from a
// fixture, each bazel-bep artifact as a test leg of ci.yaml uploads its leg directory: the
// ordinary run's BEP at ordinary/bep.json among files the checker does not read, or empty-part for
// a leg that ran no test, listed with the run and head that uploaded it.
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
			_ = json.NewEncoder(w).Encode(map[string]any{"jobs": fixture.Jobs})
		case "/repos/acme/widgets/actions/runs/101/artifacts":
			_ = json.NewEncoder(w).Encode(map[string]any{"artifacts": artifacts})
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
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestStagingLiveRecordingReplaysTheSameEvidence(t *testing.T) {
	fixture := readFixture[stagingRecord](t, "staging", "synthetic-pass")
	server := httptest.NewServer(stagingLiveHandler(t, fixture))
	defer server.Close()
	record := filepath.Join(t.TempDir(), "live.json")
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"staging", "--repo", "acme/widgets", "--run", "101", "--sha", fixture.ExpectedSHA, "--github-api", server.URL, "--record", record}, &stdout, &stderr); code != 0 {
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

func TestLiveReadFailureIsUnknownAndItsRecordingReplaysUnknown(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "not readable", http.StatusForbidden) }))
	defer server.Close()
	record := filepath.Join(t.TempDir(), "failed.json")
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"required-set", "--github-api", server.URL, "--record", record}, &stdout, &stderr); code != 3 || !strings.Contains(stderr.String(), "HTTP 403") {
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
	git("", "init", "-q", "-b", "main")
	var commits []string
	for _, at := range times {
		git(at, "commit", "-q", "--allow-empty", "-m", "merge at "+at)
		commits = append(commits, git("", "rev-parse", "HEAD"))
	}
	return dir, commits
}

// The live reading reads the day's journal, walks main's first-parent history down to its first
// commit that landed before the day and before each row's write, whatever the committer dates on
// the way, compares a tip that is not GitHub's main with it, reads every page of each listing,
// reads the ruleset last, and records what it read, so that the replay of its record gives the
// same verdict.
func TestWriterLiveRecordsWhatItReads(t *testing.T) {
	// The third commit was committed before the day and merged on it, as the merge queue's were.
	dir, commits := writerRepo(t, "2026-12-07T10:00:00Z", "2026-12-08T22:00:00Z", "2026-12-08T23:30:00Z", "2026-12-09T01:00:05Z", "2026-12-10T00:30:00Z")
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
		// The token goes only to the GitHub API the reading was given.
		{"activity-link-elsewhere", "failure", tip, "", "leaves " + "http://127.0.0.1", 3, true, false},
		// The activity log ends above the boundary: nothing below the first commit it cannot date
		// is read.
		{"activity-ends-early", "failure", tip, "", "no update of main in its activity log brought " + queued, 3, false, true},
		// A force push moved main to the tip from an old tip off main; GitHub's compare names the
		// merge base below which it brought nothing.
		{"force-push-compare", "failure", tip, "", "main: 2 commits on 2026-12-09", 0, false, false},
		// The update that created main came from the all-zero commit: it brought the boundary and
		// all below it, and GitHub's compare cannot answer it.
		{"main-created", "failure", tip, "", "main: 2 commits on 2026-12-09", 0, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var reads []string
			bot := map[string]any{"login": "legion-implementer[bot]", "id": 343353655}
			checkRun := func(id int64, conclusion, at string) map[string]any {
				return map[string]any{"id": id, "name": "merge-bot", "status": "completed", "conclusion": conclusion, "started_at": at, "app": map[string]any{"id": 5341240}}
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
				next := func() { w.Header().Set("Link", fmt.Sprintf(`<%s%s?page=2>; rel="next"`, "http://"+r.Host, r.URL.Path)) }
				page := r.URL.Query().Get("page")
				if strings.HasSuffix(r.URL.Path, "/check-runs") {
					if q := r.URL.Query(); q.Get("check_name") != "merge-bot" || q.Get("app_id") != "5341240" || q.Get("filter") != "all" {
						t.Errorf("check runs read as %s, not every merge-bot run of App 5341240", r.URL.RawQuery)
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
					// The route lists a row on the day of each of its times and of each layer's landing,
					// so the day's answer holds row 6, written the day before.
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
							second = map[string]any{"id": 2, "before": strings.Repeat("0", 40), "after": boundary, "timestamp": "2026-12-08T23:00:00Z", "activity_type": "branch_creation", "actor": bot}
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
				case path == "/repos/acme/widgets/pulls" && page == "1":
					next()
					_ = json.NewEncoder(w).Encode([]any{map[string]any{"number": 8, "head": map[string]any{"sha": head8}}})
				case path == "/repos/acme/widgets/pulls" && page == "2":
					_ = json.NewEncoder(w).Encode([]any{map[string]any{"number": 10, "head": map[string]any{"sha": head10}}})
				case path == "/repos/acme/widgets/commits/"+head6+"/check-runs":
					_ = json.NewEncoder(w).Encode(map[string]any{"check_runs": []any{checkRun(60, "success", "2026-12-09T00:29:59Z")}})
				case path == "/repos/acme/widgets/commits/"+head7+"/check-runs":
					_ = json.NewEncoder(w).Encode(map[string]any{"check_runs": []any{checkRun(70, "success", "2026-12-09T01:00:01Z")}})
				case path == "/repos/acme/widgets/commits/"+head8+"/check-runs" && page == "1":
					next()
					_ = json.NewEncoder(w).Encode(map[string]any{"check_runs": []any{checkRun(80, "failure", "2026-12-09T02:00:00Z")}})
				case path == "/repos/acme/widgets/commits/"+head8+"/check-runs" && page == "2":
					if tc.secondPage == "unreadable" {
						http.Error(w, "unavailable", http.StatusServiceUnavailable)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"check_runs": []any{checkRun(81, tc.secondPage, "2026-12-09T03:00:00Z")}})
				case path == "/repos/acme/widgets/commits/"+head10+"/check-runs":
					_ = json.NewEncoder(w).Encode(map[string]any{"check_runs": []any{}})
				case path == "/repos/acme/widgets/rulesets/12331919":
					_ = json.NewEncoder(w).Encode(map[string]any{"id": 12331919, "bypass_actors": []any{}, "rules": []any{map[string]any{"type": "required_linear_history"}}})
				default:
					t.Errorf("unexpected read %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			t.Setenv("DISPATCH_URL", server.URL)
			record := filepath.Join(t.TempDir(), "writer.json")
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"writer", "--repo", "acme/widgets", "--day", "2026-12-09", "--main-ref", "main", "--github-api", server.URL, "--record", record}, &stdout, &stderr)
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
			if last := reads[len(reads)-1]; last != "/repos/acme/widgets/rulesets/12331919" {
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

// A ref the checkout does not hold, or a ref that git would read as an option, is never a pass.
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
		code := run(t.Context(), []string{"writer", "--repo", "acme/widgets", "--day", "2026-12-09", "--main-ref", tc.ref, "--github-api", server.URL}, &stdout, &stderr)
		if code != tc.code || !strings.Contains(stderr.String(), tc.message) || strings.Contains(stdout.String(), "PASS") {
			t.Errorf("--main-ref %s: exit=%d, want %d with %q: %s%s", tc.ref, code, tc.code, tc.message, &stdout, &stderr)
		}
	}
}

// git log prints the oldest commit of a shallow clone with no parent, as if it were the
// repository's root, so a walk that ends there has not reached the day's start.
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
	code := run(t.Context(), []string{"writer", "--repo", "acme/widgets", "--day", "2026-12-09", "--main-ref", "origin/main", "--github-api", server.URL}, &stdout, &stderr)
	if want := "is shallow: origin/main's first-parent history stops at " + commits[1]; code != 3 || !strings.Contains(stderr.String(), want) || strings.Contains(stdout.String(), "PASS") {
		t.Fatalf("shallow clone: exit=%d, want 3 with %q: %s%s", code, want, &stdout, &stderr)
	}
}

func TestGoalLiveSelectsHistoricalExactTreeEvidence(t *testing.T) {
	fixture := readFixture[goalRecord](t, "goal", "known-failure")
	fixture.Runs = nil
	for i := range 1400 {
		fixture.Runs = append(fixture.Runs, workflowRun{ID: int64(5000 + i), Event: "merge_group", HeadSHA: "landed-c", Attempt: 1, Status: "completed", Conclusion: "success", CreatedAt: fixture.From.Add(time.Duration(i/700)*24*time.Hour + time.Hour)})
	}
	var saturated atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search/issues":
			_, _ = fmt.Fprint(w, `{"total_count":1,"incomplete_results":false,"items":[{"number":1}]}`)
		case "/repos/acme/widgets/pulls/1":
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 1, "head": map[string]string{"sha": fixture.PullRequests[0].Head}, "created_at": fixture.PullRequests[0].CreatedAt, "merged_at": fixture.PullRequests[0].MergedAt, "merge_commit_sha": "landed-c"})
		case "/api/v2/merge-bot/groups":
			groups := []groupRecord{}
			for _, g := range fixture.Groups {
				if g.PassAt.Format("2006-01-02") == r.URL.Query().Get("day") {
					groups = append(groups, g)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"groups": groups})
		case "/api/v2/merge-bot/staging":
			_ = json.NewEncoder(w).Encode(map[string]any{"stagings": fixture.Stagings})
		case "/api/v2/merge-bot/tree-checks":
			checks := []treeCheck{}
			if r.URL.Query().Get("day") == "2026-12-09" {
				checks = append(checks, fixture.Landed[0].Check)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"tree_checks": checks})
		case "/repos/acme/widgets/actions/workflows/ci.yaml/runs":
			if saturated.Load() {
				_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1000, "workflow_runs": []workflowRun{}})
				return
			}
			serveCappedGoalRuns(t, w, r, fixture.Runs)
		case "/repos/acme/widgets/actions/artifacts":
			_, _ = fmt.Fprint(w, `{"artifacts":[{"id":701,"name":"main-record","created_at":"2026-12-09T00:00:00Z","workflow_run":{"id":700}}]}`)
		case "/repos/acme/widgets/actions/runs/700":
			_, _ = fmt.Fprint(w, `{"id":700,"path":".github/workflows/ci-main-record.yaml","head_branch":"main","head_repository":{"full_name":"acme/widgets"},"conclusion":"success"}`)
		case "/repos/acme/widgets/actions/runs/201/attempts/1":
			_ = json.NewEncoder(w).Encode(fixture.Landed[0].Evidence.Run)
		case "/repos/acme/widgets/actions/runs/201/attempts/1/jobs":
			jobs := fixture.Landed[0].Evidence.Jobs
			jobs[0].CheckRunURL = "https://api.github.com/repos/acme/widgets/check-runs/99"
			_ = json.NewEncoder(w).Encode(map[string]any{"jobs": jobs})
		case "/repos/acme/widgets/actions/runs/201/artifacts":
			_, _ = fmt.Fprint(w, `{"artifacts":[{"id":702,"name":"bazel-failed-99"}]}`)
		case "/repos/acme/widgets/actions/artifacts/701/zip":
			zipJSON(t, w, "main-record.json", fixture.Landed[0].Publications[0].Data)
		case "/repos/acme/widgets/actions/artifacts/702/zip":
			zipJSON(t, w, "failed-targets.json", fixture.Landed[0].Evidence.FailedTargets["31"])
		case "/repos/acme/widgets/git/commits/landed-c", "/repos/acme/widgets/git/commits/staged-c":
			_, _ = fmt.Fprint(w, `{"tree":{"sha":"tree-c"}}`)
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("DISPATCH_URL", server.URL)
	record := filepath.Join(t.TempDir(), "goal.json")
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"goal", "--repo", "acme/widgets", "--from", "2026-12-09", "--days", "2", "--github-api", server.URL, "--record", record}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, &stderr)
	}
	b, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var collected goalRecord
	if err := json.Unmarshal(b, &collected); err != nil {
		t.Fatal(err)
	}
	if len(collected.Runs) != 1400 {
		t.Fatalf("collected %d runs, want every one of 1400", len(collected.Runs))
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), []string{"goal", "--from-file", record}, &stdout, &stderr); code != 0 {
		t.Fatalf("replay exit %d: %s", code, &stderr)
	}
	saturated.Store(true)
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), []string{"goal", "--repo", "acme/widgets", "--from", "2026-12-09", "--days", "2", "--github-api", server.URL}, &stdout, &stderr); code != 3 || !strings.Contains(stderr.String(), "1000-result limit") || strings.Contains(stdout.String(), "PASS") {
		t.Fatalf("saturated slice exit=%d stdout=%s stderr=%s", code, &stdout, &stderr)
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
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			code := run(ctx, []string{"staging", "--repo", "acme/widgets", "--run", "101", "--github-api", server.URL, "--record", record}, &stdout, &stderr)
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
