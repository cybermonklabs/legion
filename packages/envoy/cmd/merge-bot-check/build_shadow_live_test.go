package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func writeShadowInput(t *testing.T, dir, name string, value any) string {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func shadowBEP(results map[string]any) []byte {
	var b bytes.Buffer
	b.WriteString(`{"id":{"started":{}},"started":{"uuid":"x"}}` + "\n")
	for _, label := range slices.Sorted(maps.Keys(results)) {
		fmt.Fprintf(&b, `{"id":{"testSummary":{"label":%q,"configuration":{"id":"c"}}},"testSummary":{"overallStatus":%q,"totalRunCount":1}}`+"\n", label, results[label])
	}
	return b.Bytes()
}

type shadowLiveOptions struct {
	train    string
	stagings func([]any)
	route    func(http.ResponseWriter, *http.Request) bool
}

func shadowJobs(st any) []any {
	pushes := st.(map[string]any)["pushes"].([]any)
	return pushes[len(pushes)-1].(map[string]any)["build"].(map[string]any)["jobs"].([]any)
}

func startShadowLive(t *testing.T, opts shadowLiveOptions) ([]string, func() []string) {
	t.Helper()
	fixture := readFixture[map[string]any](t, "build-shadow", "pass")
	dir := t.TempDir()
	runs := fixture["baseline"].(map[string]any)["runs"].([]any)
	page1, _ := json.Marshal(map[string]any{"total_count": len(runs), "workflow_runs": runs[:6]})
	page2, _ := json.Marshal(map[string]any{"total_count": len(runs), "workflow_runs": runs[6:]})
	baseline := filepath.Join(dir, "old-ci-runs.json")
	if err := os.WriteFile(baseline, append(append(page1, '\n'), page2...), 0o600); err != nil {
		t.Fatal(err)
	}

	objects, generations := map[string][]byte{}, map[string]string{}
	var stagings []any
	for i, raw := range fixture["stagings"].([]any) {
		st := raw.(map[string]any)
		bep := shadowBEP(st["results"].(map[string]any))
		delete(st, "results")
		sum := sha256.Sum256(bep)
		st["group_id"], st["half_of"], st["cancels"], st["retried"] = fmt.Sprintf("019b4f00-0000-7000-8000-%012d", i+1), nil, []any{}, []any{}
		st["verdict"] = map[string]string{"passed": "passed", "failed": "leaves"}[shadowOutcome(st)]
		for _, p := range st["pushes"].([]any) {
			push := p.(map[string]any)
			push["run"], push["run_url"], push["retry"], push["base_runs"] = 0, "", []any{}, []any{}
		}
		for _, j := range shadowJobs(st) {
			job := j.(map[string]any)
			for _, o := range job["objects"].([]any) {
				object := o.(map[string]any)
				if job["role"] == "part" && object["name"] == "bep.json" {
					name := "out/legion/" + job["run"].(string) + "/bep.json"
					object["sha256"], object["size"] = hex.EncodeToString(sum[:]), len(bep)
					objects[name], generations[name] = bep, strconv.FormatFloat(object["generation"].(float64), 'f', -1, 64)
				}
			}
		}
		stagings = append(stagings, st)
	}
	if opts.stagings != nil {
		opts.stagings(stagings)
	}
	stagings = append(stagings, map[string]any{"id": "019b5000-0000-7000-8000-0000000000ff", "group_id": "019b4f00-0000-7000-8000-0000000000ff", "half_of": nil,
		"tester": "github", "base_sha": sha("ba01"), "sha": sha("55ff"), "tree": sha("7eff"), "started_at": "2026-12-25T14:00:00Z", "ended_at": nil, "verdict": "",
		"members": []any{}, "left": []any{}, "cancels": []any{}, "retried": []any{},
		"pushes": []any{map[string]any{"n": 1, "ref": "automation/merge-bot/g-00ff/1", "reason": "first", "intended_at": "2026-12-25T14:00:00Z", "sent_at": nil,
			"run": 0, "run_url": "", "retry": []any{}, "base_runs": []any{}}}})

	activity := append([]any{map[string]any{"ref": "refs/heads/main", "before": sha("c300"), "after": sha("c302"), "timestamp": "2026-12-25T23:00:00Z", "activity_type": "push"}},
		fixture["ref_pushes"].([]any)...)
	activity = append(activity, map[string]any{"ref": "refs/heads/" + shadowRef + "g-0000/1", "before": strings.Repeat("0", 40), "after": sha("5500"), "timestamp": "2026-12-25T12:00:00Z", "activity_type": "branch_creation"})
	checks := fixture["check_runs"].(map[string]any)
	pull := fixture["planted"].([]any)[0].(map[string]any)
	commits := map[string]any{}
	for _, raw := range fixture["main_commits"].([]any) {
		commits[raw.(map[string]any)["sha"].(string)] = raw
	}
	judgment := fixture["judgment"].(map[string]any)
	recorded := judgment["recorded"].(map[string]any)
	delete(judgment, "recorded")

	var mu sync.Mutex
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if opts.route != nil && opts.route(w, r) {
			return
		}
		answer := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		repo := "/repos/cybermonklabs/legion"
		switch path := r.URL.EscapedPath(); {
		case path == "/api/v2/merge-bot/staging":
			if r.URL.Query().Get("repo") != "cybermonklabs/legion" {
				http.Error(w, "repo", http.StatusBadRequest)
				return
			}
			switch r.URL.Query().Get("day") {
			case "2026-12-25":
				answer(map[string]any{"stagings": stagings})
			case "2026-12-26":
				answer(map[string]any{"stagings": []any{}})
			default:
				http.Error(w, "day", http.StatusBadRequest)
			}
		case path == "/api/v2/comments/"+recorded["id"].(string):
			answer(map[string]any{"id": recorded["id"], "issue_key": recorded["issue_key"], "artifact_id": nil, "body": recorded["body"],
				"author": map[string]any{"kind": "session", "id": "01a24cfd-0000-7000-8000-000000000000"}, "anchor": nil, "reply_to": nil, "answers": nil,
				"resolved": false, "edited_at": nil, "deleted_at": recorded["deleted_at"], "created_at": "2026-12-26T12:30:00Z", "mentions": []any{},
				"deliveries": []any{}, "reply_block": nil, "replies": []any{}})
		case strings.HasPrefix(path, "/storage/v1/b/build-objects/o/"):
			name := strings.ReplaceAll(strings.TrimPrefix(path, "/storage/v1/b/build-objects/o/"), "%2F", "/")
			bep, ok := objects[name]
			if !ok || r.URL.Query().Get("alt") != "media" || r.URL.Query().Get("generation") != generations[name] {
				http.Error(w, "no object "+name, http.StatusNotFound)
				return
			}
			_, _ = w.Write(bep)
		case path == repo+"/activity":
			answer(activity)
		case strings.HasPrefix(path, repo+"/commits/") && strings.HasSuffix(path, "/check-runs"):
			head := strings.TrimSuffix(strings.TrimPrefix(path, repo+"/commits/"), "/check-runs")
			if r.URL.Query().Get("app_id") != "5341240" || r.URL.Query().Get("check_name") != "merge-bot" {
				http.Error(w, "filter", http.StatusBadRequest)
				return
			}
			list, ok := checks[head]
			if !ok {
				http.Error(w, "head", http.StatusNotFound)
				return
			}
			answer(map[string]any{"total_count": len(list.([]any)), "check_runs": list})
		case path == repo+"/pulls/204":
			answer(map[string]any{"number": 204, "state": pull["state"], "merged": pull["merged"], "merge_commit_sha": sha("c3ff")})
		case path == repo+"/pulls/204/files":
			answer(pull["files"])
		case path == repo+"/commits":
			q := r.URL.Query()
			if q.Get("sha") != "main" || q.Get("since") != "2026-12-25T13:00:00Z" || q.Get("until") != "2026-12-26T13:00:00Z" {
				http.Error(w, "query", http.StatusBadRequest)
				return
			}
			answer([]any{map[string]any{"sha": sha("c301")}, map[string]any{"sha": sha("c302")}})
		case strings.HasPrefix(path, repo+"/commits/"):
			commit, ok := commits[strings.TrimPrefix(path, repo+"/commits/")]
			if !ok {
				http.Error(w, "commit", http.StatusNotFound)
				return
			}
			answer(commit)
		default:
			http.Error(w, "unexpected "+path, http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	t.Setenv("DISPATCH_URL", server.URL)
	t.Setenv("STORAGE_API", server.URL+"/storage/v1")
	t.Setenv("STORAGE_BUCKET", "build-objects")

	train := opts.train
	if train == "" {
		train = filepath.Join("testdata", "build-shadow", "train")
	}
	args := []string{"build-shadow", "--since", "2026-12-25T13:00:00Z", "--until", "2026-12-26T13:00:00Z", "--baseline", baseline,
		"--train-records", train,
		"--outbound", writeShadowInput(t, dir, "outbound.json", fixture["outbound"]),
		"--report", writeShadowInput(t, dir, "report.json", fixture["report"]),
		"--judgment", writeShadowInput(t, dir, "judgment.json", judgment),
		"--github-api", server.URL}
	return args, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

func shadowOutcome(st map[string]any) string {
	pushes := st["pushes"].([]any)
	return pushes[len(pushes)-1].(map[string]any)["build"].(map[string]any)["result"].(map[string]any)["outcome"].(string)
}

// The live collector reads the staging route's shadow stagings as legion#13951 serves them, the
// bep.json of each completed part Job of each ended run from Cloud Storage, the judgment's comment on
// Dispatch, the train's native records, GitHub's activity, check runs, planted pull request and main's
// commits, and the input files; its record replays the same verdict.
func TestBuildShadowLiveRecordsWhatItReads(t *testing.T) {
	args, requests := startShadowLive(t, shadowLiveOptions{})
	record := filepath.Join(t.TempDir(), "record.json")
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), append(args, "--record", record), &stdout, &stderr); code != 0 {
		t.Fatalf("live exit = %d: %s%s\nrequests: %v", code, &stdout, &stderr, requests())
	}
	var storage []string
	for _, request := range requests() {
		if strings.HasPrefix(request, "GET /storage/v1/b/build-objects/o/") {
			storage = append(storage, request)
		}
	}
	if len(storage) != 2 || !slices.Contains(requests(), "GET /api/v2/comments/00000000-0000-7000-8000-00000000a001") {
		t.Fatalf("live run read Storage %v and requests %v, want one bep.json of each ended run and the judgment's comment", storage, requests())
	}
	replayed := readShadowRecord(t, record)
	normal := filepath.Join(t.TempDir(), "normal.json")
	if code := run(t.Context(), []string{"build-shadow", "--from-file", filepath.Join("testdata", "build-shadow", "pass.json"), "--record", normal}, &stdout, &stderr); code != 0 {
		t.Fatalf("fixture exit = %d: %s%s", code, &stdout, &stderr)
	}
	want := readShadowRecord(t, normal)
	for _, key := range []string{"baseline", "train", "ref_pushes", "check_runs", "outbound", "planted", "main_commits", "report", "judgment"} {
		if !jsonEqual(replayed[key], want[key]) {
			t.Errorf("recorded %s = %s, want %s", key, mustJSON(replayed[key]), mustJSON(want[key]))
		}
	}
	got := replayed["stagings"].([]any)
	if len(got) != 2 {
		t.Fatalf("recorded %d stagings, want the 2 shadow stagings: %s", len(got), mustJSON(got))
	}
	for i, raw := range want["stagings"].([]any) {
		if w, g := raw.(map[string]any)["results"], got[i].(map[string]any)["results"]; !jsonEqual(g, w) {
			t.Errorf("staging %d results = %s, want %s", i, mustJSON(g), mustJSON(w))
		}
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), []string{"build-shadow", "--from-file", record}, &stdout, &stderr); code != 0 {
		t.Fatalf("replay exit = %d: %s%s", code, &stdout, &stderr)
	}
	t.Setenv("STORAGE_BUCKET", "")
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), args, &stdout, &stderr); code != 3 || !strings.Contains(stdout.String()+stderr.String(), "STORAGE_BUCKET names no bucket") {
		t.Fatalf("live run with no STORAGE_BUCKET: exit = %d, want 3 naming STORAGE_BUCKET: %s%s", code, &stdout, &stderr)
	}
}

// A live read that cannot establish its contents gives UNKNOWN: an ended run with no part evidence
// to read, a Dispatch page with no stagings field, GitHub's activity that pages without end, and a
// native start record with no time.
func TestBuildShadowLiveUnknowns(t *testing.T) {
	native := t.TempDir()
	if err := os.CopyFS(native, os.DirFS(filepath.Join("testdata", "build-shadow", "train"))); err != nil {
		t.Fatal(err)
	}
	start := filepath.Join(native, "20261225T133000Z-t1b", "start")
	var record map[string]any
	b, err := os.ReadFile(start)
	if err == nil {
		err = json.Unmarshal(b, &record)
	}
	if err != nil {
		t.Fatal(err)
	}
	delete(record, "written_at")
	writeShadowInput(t, filepath.Dir(start), "start", record)
	partless := t.TempDir()
	if err := os.CopyFS(partless, os.DirFS(filepath.Join("testdata", "build-shadow", "train"))); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(partless, "20261225T133000Z-t1b", "run-a1p2", "group-ci", "group.bep.json")); err != nil {
		t.Fatal(err)
	}
	const pages = 1000
	var activityPages atomic.Int64
	for _, tc := range []struct {
		name string
		opts shadowLiveOptions
		text string
	}{
		{"ended-run-with-no-completed-part-job", shadowLiveOptions{stagings: func(s []any) {
			pushes := s[0].(map[string]any)["pushes"].([]any)
			build := pushes[len(pushes)-1].(map[string]any)["build"].(map[string]any)
			build["jobs"] = build["jobs"].([]any)[:1]
		}}, "shadow staging 019b5000-0000-7000-8000-000000000001 ended passed, and its last push holds no completed part Job"},
		{"part-job-names-no-bep", shadowLiveOptions{stagings: func(s []any) {
			job := shadowJobs(s[0])[1].(map[string]any)
			job["objects"] = job["objects"].([]any)[1:]
		}}, "part Job mbb-019b5000-1-a1b2c3-p1-k1bq7 (run mbb-019b5000-1-a1b2c3-p1) of shadow staging 019b5000-0000-7000-8000-000000000001 names no bep.json"},
		{"complete-part-job-with-no-run-key", shadowLiveOptions{stagings: func(s []any) {
			shadowJobs(s[0])[1].(map[string]any)["run"] = ""
		}}, `part Job "mbb-019b5000-1-a1b2c3-p1-k1bq7" (run "") of shadow staging 019b5000-0000-7000-8000-000000000001 is complete with no server name or no run key`},
		{"complete-part-job-with-no-server-name", shadowLiveOptions{stagings: func(s []any) {
			shadowJobs(s[0])[1].(map[string]any)["name"] = ""
		}}, `part Job "" (run "mbb-019b5000-1-a1b2c3-p1") of shadow staging 019b5000-0000-7000-8000-000000000001 is complete with no server name or no run key`},
		{"dispatch-day-with-no-stagings-field", shadowLiveOptions{route: func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/api/v2/merge-bot/staging" || r.URL.Query().Get("day") != "2026-12-26" {
				return false
			}
			_, _ = w.Write([]byte(`{}`))
			return true
		}}, "Dispatch merge-bot/staging for 2026-12-26 holds no stagings"},
		{"activity-next-link-repeats", shadowLiveOptions{route: func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/repos/cybermonklabs/legion/activity" {
				return false
			}
			if activityPages.Add(1) > 5*pages {
				http.Error(w, "stop", http.StatusNotFound)
				return true
			}
			w.Header().Set("Link", `<http://`+r.Host+`/repos/cybermonklabs/legion/activity?per_page=100&after=same>; rel="next"`)
			_ = json.NewEncoder(w).Encode([]any{map[string]any{"ref": "refs/heads/main", "before": sha("c300"), "after": sha("c302"), "timestamp": "2026-12-25T23:00:00Z", "activity_type": "push"}})
			return true
		}}, fmt.Sprintf("GitHub's activity log did not reach --since within %d pages", pages)},
		{"native-start-with-no-written-at", shadowLiveOptions{train: native}, "train attempt 20261225T133000Z-t1b: its start record has no time"},
		{"native-part-run-with-no-group-bep", shadowLiveOptions{train: partless}, "train attempt 20261225T133000Z-t1b: its counted receipt has no first-run results"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			activityPages.Store(0)
			args, requests := startShadowLive(t, tc.opts)
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), args, &stdout, &stderr)
			if text := stdout.String() + stderr.String(); code != 3 || !strings.Contains(text, tc.text) || strings.Contains(text, "PASS") {
				t.Fatalf("exit = %d, want 3 naming %q: %s", code, tc.text, text)
			}
			if n := activityPages.Load(); n > pages {
				t.Fatalf("GitHub's activity log was read %d times, more than %d pages: %d requests", n, pages, len(requests()))
			}
		})
	}
}

// A part Job's objects sit under its run key, not under the name the server gave the Job: the stub
// serves each bep.json only at out/legion/<run key>/, so a read under the server name finds nothing.
func TestBuildShadowLiveReadsObjectsUnderTheRunKey(t *testing.T) {
	args, requests := startShadowLive(t, shadowLiveOptions{})
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), args, &stdout, &stderr); code != 0 {
		t.Fatalf("live exit = %d: %s%s\nrequests: %v", code, &stdout, &stderr, requests())
	}
	var storage []string
	for _, request := range requests() {
		if strings.HasPrefix(request, "GET /storage/") {
			storage = append(storage, request)
		}
	}
	want := []string{"GET /storage/v1/b/build-objects/o/out/legion/mbb-019b5000-1-a1b2c3-p1/bep.json",
		"GET /storage/v1/b/build-objects/o/out/legion/mbb-019b5000-2-g7h8i9-p1/bep.json"}
	if !slices.Equal(storage, want) {
		t.Fatalf("Storage reads %v, want %v", storage, want)
	}
}

// A commit of main whose files run past GitHub's first page is read page by page, so a planted change
// on a later page is found.
func TestBuildShadowLiveReadsEveryPageOfACommit(t *testing.T) {
	path := "/repos/cybermonklabs/legion/commits/" + sha("c302")
	args, requests := startShadowLive(t, shadowLiveOptions{route: func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != path {
			return false
		}
		if r.URL.Query().Get("page") == "2" {
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": sha("c302"), "files": []any{map[string]any{"filename": "pkg/x/x_test.go",
				"patch": "@@ -10,3 +10,3 @@\n \tgot := X()\n-\twant := 1\n+\twant := 2\n \tif got != want {"}}})
			return true
		}
		files := make([]any, 300)
		for i := range files {
			files[i] = map[string]any{"filename": fmt.Sprintf("pkg/filler/f%03d.go", i), "patch": "@@ -1 +1 @@\n-a\n+b"}
		}
		w.Header().Set("Link", `<http://`+r.Host+path+`?per_page=100&page=2>; rel="next"`)
		_ = json.NewEncoder(w).Encode(map[string]any{"sha": sha("c302"), "files": files})
		return true
	}})
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), args, &stdout, &stderr)
	want := "commit " + sha("c302") + " of main holds the planted change of #204 to pkg/x/x_test.go"
	if text := stdout.String() + stderr.String(); code != 1 || !strings.Contains(text, want) {
		t.Fatalf("exit = %d, want 1 naming %q: %s\nrequests: %v", code, want, text, requests())
	}
}

// A live run whose optional inputs are not named reads them as UNKNOWN, never as a pass; a live run
// needs its interval and its baseline.
func TestBuildShadowLiveArguments(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		code int
		text string
	}{
		{"no-baseline", []string{"--since", "2026-12-25T13:00:00Z", "--until", "2026-12-26T13:00:00Z"}, 2, "build-shadow requires --since, --until and --baseline"},
		{"since-not-rfc3339", []string{"--since", "2026-12-25", "--until", "2026-12-26T13:00:00Z", "--baseline", "b.json"}, 2, "--since and --until must be RFC 3339"},
		{"until-before-since", []string{"--since", "2026-12-26T13:00:00Z", "--until", "2026-12-25T13:00:00Z", "--baseline", "b.json"}, 2, "--until must be after --since"},
		{"baseline-unreadable", []string{"--since", "2026-12-25T13:00:00Z", "--until", "2026-12-26T13:00:00Z", "--baseline", filepath.Join(t.TempDir(), "absent.json")}, 3, "absent.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append([]string{"build-shadow"}, tc.args...), &stdout, &stderr)
			if code != tc.code || !strings.Contains(stderr.String(), tc.text) || strings.Contains(stdout.String(), "PASS") {
				t.Fatalf("exit=%d stdout=%s stderr=%s", code, &stdout, &stderr)
			}
		})
	}
}

func readShadowRecord(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func jsonEqual(a, b any) bool { return mustJSON(a) == mustJSON(b) }
