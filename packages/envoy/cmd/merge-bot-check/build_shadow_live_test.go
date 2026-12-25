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
	"strings"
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

// The live collector reads the staging route's shadow stagings, each final push's bep.json from
// Cloud Storage, GitHub's activity, check runs, planted pull request and main's commits, and the
// input files; its record replays the same verdict.
func TestBuildShadowLiveRecordsWhatItReads(t *testing.T) {
	fixture := readFixture[map[string]any](t, "build-shadow", "pass")
	dir := t.TempDir()
	runs := fixture["baseline"].(map[string]any)["runs"].([]any)
	page1, _ := json.Marshal(map[string]any{"total_count": len(runs), "workflow_runs": runs[:6]})
	page2, _ := json.Marshal(map[string]any{"total_count": len(runs), "workflow_runs": runs[6:]})
	baseline := filepath.Join(dir, "old-ci-runs.json")
	if err := os.WriteFile(baseline, append(append(page1, '\n'), page2...), 0o600); err != nil {
		t.Fatal(err)
	}

	objects := map[string][]byte{}
	var stagings []any
	for i, raw := range fixture["stagings"].([]any) {
		st := raw.(map[string]any)
		results := st["results"].(map[string]any)
		delete(st, "results")
		bep := shadowBEP(results)
		sum := sha256.Sum256(bep)
		job := fmt.Sprintf("mbb-019b500%d-1-abc123-p1", i)
		objects["out/legion/"+job+"/bep.json"] = bep
		pushes := st["pushes"].([]any)
		result := pushes[len(pushes)-1].(map[string]any)["build"].(map[string]any)["result"].(map[string]any)
		result["parts"] = []any{map[string]any{"job": job, "manifest_digest": "d", "group_exit": 0,
			"objects": []any{map[string]any{"name": "bep.json", "generation": "1766700000000001", "sha256": hex.EncodeToString(sum[:])}}}}
		stagings = append(stagings, st)
	}
	stagings = append(stagings, map[string]any{"id": "019b5000-0000-7000-8000-0000000000ff", "tester": "github", "base_sha": sha("ba01"), "sha": sha("55ff"),
		"tree": sha("7eff"), "started_at": "2026-12-25T14:00:00Z", "ended_at": nil, "members": []any{}, "left": []any{},
		"pushes": []any{map[string]any{"n": 1, "ref": "automation/merge-bot/g-00ff/1", "reason": "first", "intended_at": "2026-12-25T14:00:00Z"}}})

	activity := append([]any{map[string]any{"ref": "refs/heads/main", "before": sha("c300"), "after": sha("c302"), "timestamp": "2026-12-25T23:00:00Z", "activity_type": "push"}},
		fixture["ref_pushes"].([]any)...)
	activity = append(activity, map[string]any{"ref": "refs/heads/" + shadowRef + "g-0000/1", "before": strings.Repeat("0", 40), "after": sha("5500"), "timestamp": "2026-12-25T12:00:00Z", "activity_type": "branch_creation"})
	checks := fixture["check_runs"].(map[string]any)
	pull := fixture["planted"].([]any)[0].(map[string]any)
	commits := map[string]any{}
	for _, raw := range fixture["main_commits"].([]any) {
		commits[raw.(map[string]any)["sha"].(string)] = raw
	}

	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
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
		case strings.HasPrefix(path, "/storage/v1/b/build-objects/o/"):
			name := strings.ReplaceAll(strings.TrimPrefix(path, "/storage/v1/b/build-objects/o/"), "%2F", "/")
			bep, ok := objects[name]
			if !ok || r.URL.Query().Get("alt") != "media" || r.URL.Query().Get("generation") != "1766700000000001" {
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
	defer server.Close()
	t.Setenv("DISPATCH_URL", server.URL)
	t.Setenv("STORAGE_API", server.URL+"/storage/v1")
	t.Setenv("STORAGE_BUCKET", "build-objects")

	record := filepath.Join(dir, "record.json")
	args := []string{"build-shadow", "--since", "2026-12-25T13:00:00Z", "--until", "2026-12-26T13:00:00Z", "--baseline", baseline,
		"--train-records", writeShadowInput(t, dir, "train.json", fixture["train"]),
		"--outbound", writeShadowInput(t, dir, "outbound.json", fixture["outbound"]),
		"--report", writeShadowInput(t, dir, "report.json", fixture["report"]),
		"--judgment", writeShadowInput(t, dir, "judgment.json", fixture["judgment"]),
		"--github-api", server.URL, "--record", record}
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), args, &stdout, &stderr); code != 0 {
		t.Fatalf("live exit = %d: %s%s\nrequests: %v", code, &stdout, &stderr, seen)
	}
	replayed := readShadowRecord(t, record)
	normal := filepath.Join(dir, "normal.json")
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
