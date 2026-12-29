package admincmd

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

func TestMergeHistoryCensusResumesProgressUsingTheOldMergeRule(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "progress.json")
	header := censusHeader{Project: "legion"}
	old := `{"header":{"project":"legion"},"progress":{"issues":{
		"LEGION-2":{"stage":"candidates","state":"unread","attempts":8,"failures":2,"cause":"a read failed",
			"retryAt":"2030-01-01T00:00:00Z","candidates":[
			{"number":42,"answer":{"merged":true,"names":false}},
			{"number":43,"answer":{"merged":true,"names":true}},
			{"number":44,"answer":{"merged":false,"names":false}}]},
		"LEGION-3":{"stage":"candidates","state":"unread","candidates":[
			{"number":45,"answer":{"merged":false,"names":false}}]}}}}`
	if err := os.WriteFile(path, []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	resumed, err := loadCensusProgress(path, header)
	if err != nil {
		t.Fatalf("resume old progress: %v", err)
	}
	reopened := resumed.Issues["LEGION-2"]
	if reopened.Stage != "candidates" || reopened.Attempts != 8 ||
		reopened.State != "" || reopened.Failures != 0 || reopened.Cause != "" || !reopened.RetryAt.IsZero() {
		t.Errorf("pending read = %+v, want an immediately runnable read with its attempt count kept", reopened)
	}
	if got := reopened.Candidates; len(got) != 3 ||
		got[0].Number != 42 || got[0].Answer != nil ||
		got[1].Number != 43 || got[1].Answer == nil || !got[1].Answer.Merged || !got[1].Answer.Names ||
		got[2].Number != 44 || got[2].Answer == nil || got[2].Answer.Merged {
		t.Errorf("candidates = %+v, want only the ambiguous answer cleared", got)
	}
	if unaffected := resumed.Issues["LEGION-3"]; unaffected.State != "unread" ||
		len(unaffected.Candidates) != 1 || unaffected.Candidates[0].Answer == nil {
		t.Errorf("unaffected read = %+v, want its unread state and answer kept", unaffected)
	}
	if err := saveCensusProgress(path, header, resumed); err != nil {
		t.Fatal(err)
	}
	current, err := loadCensusProgress(path, header)
	if err != nil || !reflect.DeepEqual(current, resumed) {
		t.Fatalf("read upgraded progress: got %+v, %v, want %+v", current, err, resumed)
	}
}

type censusStandIns struct {
	mu       sync.Mutex
	gets     map[string]int
	failing  map[string]int
	results  map[string]map[string]any
	pulls    map[string]map[string]any
	dispatch *httptest.Server
	github   *httptest.Server
}

func newCensusStandIns(t *testing.T) *censusStandIns {
	t.Helper()
	s := &censusStandIns{gets: map[string]int{}, failing: map[string]int{}, results: map[string]map[string]any{}}
	count := func(r *http.Request) bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.gets[r.URL.Path]++
		if s.failing[r.URL.Path] > 0 {
			s.failing[r.URL.Path]--
			return true
		}
		return false
	}
	s.dispatch = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if count(r) {
			http.Error(w, `{"message":"Server Error"}`, http.StatusBadGateway)
			return
		}
		trimmed := strings.TrimSuffix(r.URL.Path, "/results")
		key := trimmed[strings.LastIndexByte(trimmed, '/')+1:]
		switch {
		case r.Method == http.MethodGet && r.URL.Path == rowPath(key) && r.URL.RawQuery == rowQuery:
			_ = json.NewEncoder(w).Encode(map[string]any{"key": key, "project": "ACME", "title": key, "status": "done", "parent": nil, "rank": "A",
				"labels": []string{}, "last_seq": 9, "resolved_repo": "acme/widgets", "blocked_by": []string{}, "claim": nil, "external_links": []any{}})
		case r.Method == http.MethodGet && r.URL.Path == resultsPath(key) && r.URL.RawQuery == "":
			s.mu.Lock()
			results, ok := s.results[key]
			s.mu.Unlock()
			if !ok {
				results = map[string]any{"issue": key, "checks": []any{}}
			}
			_ = json.NewEncoder(w).Encode(results)
		default:
			t.Errorf("the census asked Dispatch %s %s, which the stand-in does not serve: the census reads an issue's row at GET %s?%s and its results at GET %s",
				r.Method, r.URL.RequestURI(), rowPath("<KEY>"), rowQuery, resultsPath("<KEY>"))
			http.Error(w, `{"code":"NOT_SERVED","error":"the census's Dispatch stand-in does not serve this request"}`, http.StatusInternalServerError)
		}
	}))
	t.Cleanup(s.dispatch.Close)
	s.pulls = map[string]map[string]any{
		"/repos/acme/widgets/pulls/14":     {"number": 14, "merged": true, "merge_commit_sha": strings.Repeat("e", 40), "merged_at": "2026-11-20T10:00:00Z", "head": map[string]string{"ref": "legion/ACME-4", "sha": strings.Repeat("d", 40)}, "base": map[string]string{"ref": "main"}},
		"/repos/acme/old-widgets/pulls/51": {"number": 51, "merged": false, "head": map[string]string{"ref": "legion/ACME-5", "sha": "h51"}, "base": map[string]string{"ref": "main"}},
		"/repos/acme/widgets/pulls/52":     {"number": 52, "merged": false, "head": map[string]string{"ref": "legion/ACME-5", "sha": "h52"}, "base": map[string]string{"ref": "main"}},
		"/repos/other/repo/pulls/7":        {"number": 7, "merged": true, "merge_commit_sha": strings.Repeat("f", 40), "merged_at": "2026-11-21T10:00:00Z", "head": map[string]string{"ref": "legion/ACME-10", "sha": "h7"}, "base": map[string]string{"ref": "main"}},
	}
	s.github = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if count(r) {
			http.Error(w, `{"message":"Server Error"}`, http.StatusBadGateway)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			_, _ = w.Write([]byte(`{"data":{"viewer":{"login":"legion-implementer[bot]"}}}`))
			return
		case r.URL.Path == "/apps/legion-implementer":
			_, _ = w.Write([]byte(`{"id":1,"slug":"legion-implementer"}`))
			return
		case r.URL.Path == "/users/legion-implementer[bot]":
			_, _ = w.Write([]byte(`{"id":99,"login":"legion-implementer[bot]"}`))
			return
		}
		s.mu.Lock()
		pull, ok := s.pulls[r.URL.Path]
		s.mu.Unlock()
		if ok {
			_ = json.NewEncoder(w).Encode(pull)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/pulls") && strings.Contains(r.URL.Path, "/commits/") {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}))
	t.Cleanup(s.github.Close)
	return s
}

func rowPath(key string) string { return "/api/v2/issues/" + key }

func resultsPath(key string) string { return "/api/v1/issues/" + key + "/results" }

const rowQuery = "exclude=artifacts"

func (s *censusStandIns) count(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gets[path]
}

func (s *censusStandIns) setResult(issue string, results map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.results[issue] = results
}

func (s *censusStandIns) setPull(path string, pull map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pulls[path] = pull
}

func candidateConfig(t *testing.T, dsn, dispatchURL string) string {
	return candidateConfigOwners(t, dsn, dispatchURL, "acme")
}

func candidateConfigOwners(t *testing.T, dsn, dispatchURL string, owners ...string) string {
	t.Helper()
	dir := t.TempDir()
	token := filepath.Join(dir, "dispatch-token")
	if err := os.WriteFile(token, []byte("census-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	installs := make([]string, 0, len(owners))
	for i, owner := range owners {
		installs = append(installs, fmt.Sprintf("%q:{\"installation_id\":%d,\"token\":\"ghs_census_%s\",\"expires_at\":%q}", owner, 7+i, owner, expires))
	}
	release := filepath.Join(dir, "release")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s' '{\"installations\":{%s}}'\n", strings.Join(installs, ","))
	if err := testexec.WriteFile(release, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "legion.yaml")
	body := fmt.Sprintf(`project: ACME
port: 13370
postgres_dsn: %q
state_dir: %s
dispatch_url: %s
dispatch_token_file: %s
nats_urls: [nats://127.0.0.1:4222]
projects: {ACME: {}}
github_apps:
  implement: {app_id: "1", token_command: %s}
  review: {app_id: "2", token_command: %s}
`, dsn, filepath.Join(dir, "state"), dispatchURL, token, release, release)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type censusClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *censusClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *censusClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

func (c census) read(label string) map[string]string {
	fields := c.lines[label]
	values := map[string]string{}
	for i := 0; i+1 < len(fields); i += 2 {
		values[fields[i]] = fields[i+1]
	}
	return values
}

//nolint:paralleltest // it pins the package clock mergeHistoryNow so a retry's due time is the test's to set.
func TestMergeHistoryCensusResumesWithoutApplyingIt(t *testing.T) {
	clock := &censusClock{at: time.Now().UTC()}
	mergeHistoryNow = clock.now
	t.Cleanup(func() { mergeHistoryNow = time.Now })
	dsn, st := mergeHistoryDatabase(t, false)
	const old, renamed = "acme/old-widgets", "acme/widgets"
	execAll(t, st,
		historyIssue("ACME-1", "ACME", renamed, "done", "todo"),
		`update issues set merge_number = 11, merge_head = '`+strings.Repeat("a", 40)+`', merge_sha = '`+strings.Repeat("b", 40)+
			`', merge_base = 'main', merge_repo = 'acme/widgets', merged_at = now() where key = 'ACME-1'`,
		historyIssue("ACME-2", "ACME", old, "done", "done"),
		historyPullRequest("ACME-2", old, 12, "merged"),
		historyIssue("ACME-3", "ACME", renamed, "done", "done"),
		historyCheck("ACME-3", "ACME", renamed, 13),
		historyIssue("ACME-4", "ACME", renamed, "done", "todo"),
		historyPullRequest("ACME-4", renamed, 14, "open"),
		historyIssue("ACME-5", "ACME", old, "done", "done"),
		historyClock("ACME-5", old, 51),
		historyClock("ACME-5", renamed, 52),
		historyIssue("ACME-6", "ACME", renamed, "done", "done"),
		historyCheck("ACME-6", "ACME", renamed, 0),
		historyIssue("ACME-7", "ACME", renamed, "done", "todo"),
	)
	standIns := newCensusStandIns(t)
	config := candidateConfig(t, dsn, standIns.dispatch.URL)
	progressFile := filepath.Join(t.TempDir(), "census-progress.json")
	rows := testdb.TableRows(t, st.Pool())
	passes := 0
	run := func(maxGets string) census {
		t.Helper()
		args := []string{"--config", config, "--project", "ACME", "--repo", old, "--repo", renamed, "--read-candidates", "--progress", progressFile,
			"--github-api", standIns.github.URL}
		if maxGets != "" {
			args = append(args, "--max-gets", maxGets)
		}
		read := runCensus(t, args...)
		if read.code != 0 {
			t.Fatalf("the census's candidate read exited %d, want 0:\n%s", read.code, read.stdout)
		}
		passes++
		return read
	}

	const settlePasses = 50
	runToSettled := func(spent string) census {
		t.Helper()
		var last census
		for range settlePasses {
			last = run("")
			if got := last.read("read_cost")["gets"]; got == spent {
				return last
			}
			spent = last.read("read_cost")["gets"]
		}
		t.Fatalf("the candidate reads still spent a GET after %d passes, want them to settle (a pass that spends none):\n%s", settlePasses, last.stdout)
		return last
	}

	first := run("1")
	if got := first.read("read_cost"); got["gets"] != "1" || got["passes"] != "1" {
		t.Fatalf("the run bounded to one GET cost %v, want one GET in one pass:\n%s", got, first.stdout)
	}
	resumed := run("1")
	if got := resumed.read("read_cost"); got["gets"] != "2" || got["passes"] != "2" || got["passes_lower_bound"] != "1" {
		t.Fatalf("the resumed run cost %v, want two GETs in two observed passes, whose lower bound is one:\n%s", got, resumed.stdout)
	}
	if standIns.count(rowPath("ACME-4")) != 1 || standIns.count(resultsPath("ACME-4")) != 1 {
		t.Fatalf("Dispatch read ACME-4 %d times and its results %d, want each once: the resumed run replays no first read",
			standIns.count(rowPath("ACME-4")), standIns.count(resultsPath("ACME-4")))
	}

	standIns.mu.Lock()
	standIns.failing["/repos/acme/old-widgets/pulls/51"] = 1
	standIns.mu.Unlock()
	full := runToSettled("")
	want := map[string]map[string]string{
		"read_PARTIAL": {"candidates": "3", "answering": "1", "unread": "1", "unfinished": "1", "unfinished_active": "1", "unfinished_wait": "0"},
		"read_NONE":    {"candidates": "1", "answering": "0", "unread": "1", "unfinished": "0", "unfinished_active": "0", "unfinished_wait": "0"},
		"read_total":   {"candidates": "4", "answering": "1", "unread": "2", "unfinished": "1", "unfinished_active": "1", "unfinished_wait": "0"},
		"read_cost": {"gets": "11", "retries": "0", "uncertain": "0", "passes": strconv.Itoa(passes), "passes_lower_bound": "2", "token_requests": "3",
			"dispatch_downstream": "UNKNOWN"},
	}
	for label, values := range want {
		if got := full.read(label); !reflect.DeepEqual(got, values) {
			saved, _ := os.ReadFile(progressFile)
			t.Fatalf("the full pass printed %s %v, want %v:\n%s\nits saved progress: %s", label, got, values, full.stdout, saved)
		}
	}
	for _, path := range []string{rowPath("ACME-1"), rowPath("ACME-2"), rowPath("ACME-3"), "/repos/acme/widgets/pulls/11",
		"/repos/acme/old-widgets/pulls/12", "/repos/acme/widgets/pulls/13"} {
		if n := standIns.count(path); n != 0 {
			t.Fatalf("the census asked %s %d times, want never: an ANSWERED issue contacts no candidate source", path, n)
		}
	}
	if changed := testdb.ChangedTables(rows, testdb.TableRows(t, st.Pool())); len(changed) != 0 {
		t.Fatalf("the census's candidate reads changed the rows of %v, want none written: no issue, outbox row or fact", changed)
	}
	info, err := os.Stat(progressFile)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the progress file = %v, %v; want it private (0600)", info, err)
	}

	t.Run("the clock moves past the retry wait and reads #52", func(t *testing.T) {
		clock.advance(2 * time.Minute)
		after := runToSettled(full.read("read_cost")["gets"])
		if got51, got52 := standIns.count("/repos/acme/old-widgets/pulls/51"), standIns.count("/repos/acme/widgets/pulls/52"); got51 != 2 || got52 != 1 {
			t.Fatalf("after the clock moved past the retry wait, the census read 51 %d times and 52 %d times, want 51 twice (its retry fell due) and 52 once:\n%s",
				got51, got52, after.stdout)
		}
		want := map[string]map[string]string{
			"read_PARTIAL": {"candidates": "3", "answering": "1", "unread": "2", "unfinished": "0", "unfinished_active": "0", "unfinished_wait": "0"},
			"read_total":   {"candidates": "4", "answering": "1", "unread": "3", "unfinished": "0", "unfinished_active": "0", "unfinished_wait": "0"},
		}
		for label, values := range want {
			if got := after.read(label); !reflect.DeepEqual(got, values) {
				t.Fatalf("after the retry fell due, %s = %v, want %v:\n%s", label, got, values, after.stdout)
			}
		}
	})

	t.Run("a resume with the repositories reversed and in another case goes on", func(t *testing.T) {
		read := runCensus(t, "--config", config, "--project", "ACME", "--repo", strings.ToUpper(renamed), "--repo", strings.ToUpper(old),
			"--read-candidates", "--progress", progressFile, "--github-api", standIns.github.URL)
		if read.code != 0 {
			t.Fatalf("a resume with the repositories reversed and in another case exited %d, want 0: the record matches them lowercased and unordered, so a resume must too:\n%s",
				read.code, read.stdout)
		}
	})
}

func TestMergeHistoryCensusDropsACrossRepositoryResultsBasis(t *testing.T) {
	t.Parallel()
	dsn, st := mergeHistoryDatabase(t, false)
	execAll(t, st, historyIssue("ACME-10", "ACME", "acme/widgets", "done", "todo"))
	standIns := newCensusStandIns(t)
	standIns.setResult("ACME-10", map[string]any{
		"issue": "ACME-10",
		"checks": []any{map[string]any{
			"block_id": "b1", "artifact_id": "a1", "when": "before_merge", "pass_stands": map[string]any{},
			"compared_with": []any{map[string]any{
				"kind": "pull_request", "repo": "other/repo", "merge_commit": strings.Repeat("g", 40), "pull_request": 7, "merged": true,
			}},
		}},
	})
	config := candidateConfigOwners(t, dsn, standIns.dispatch.URL, "acme", "other")
	progressFile := filepath.Join(t.TempDir(), "census-progress.json")

	read := runCensus(t, "--config", config, "--project", "ACME", "--repo", "acme/widgets", "--read-candidates",
		"--progress", progressFile, "--github-api", standIns.github.URL)
	if read.code != 0 {
		t.Fatalf("the census exited %d, want 0:\n%s", read.code, read.stdout)
	}
	if n := standIns.count(resultsPath("ACME-10")); n != 1 {
		t.Fatalf("the census read ACME-10's results %d times, want once", n)
	}
	for _, path := range []string{"/repos/other/repo/pulls/7", "/repos/other/repo/commits/" + strings.Repeat("g", 40) + "/pulls"} {
		if n := standIns.count(path); n != 0 {
			t.Fatalf("the census asked %s %d times, want never: a basis in another repository names no merge of the issue", path, n)
		}
	}
	if got := read.read("read_NONE"); got["candidates"] != "1" || got["answering"] != "0" || got["unread"] != "1" {
		t.Fatalf("ACME-10 came to %v, want one unread candidate, its outcome with no cross-repository basis:\n%s", got, read.stdout)
	}
}

func TestMergeHistoryCensusAnswersEachMergedCandidateWhateverItsBase(t *testing.T) {
	t.Parallel()
	dsn, st := mergeHistoryDatabase(t, false)
	const repo = "acme/widgets"
	execAll(t, st,
		historyIssue("ACME-0", "ACME", repo, "done", "done"),
		historyPullRequest("ACME-0", repo, 60, "merged"),
		historyIssue("ACME-20", "ACME", repo, "done", "todo"),
		historyClock("ACME-20", repo, 21),
		historyIssue("ACME-21", "ACME", repo, "done", "todo"),
		historyClock("ACME-21", repo, 22),
		historyIssue("OTHER-0", "OTHER", repo, "done", "done"),
		historyPullRequest("OTHER-0", repo, 70, "merged"),
		historyIssue("ACME-22", "ACME", repo, "done", "todo"),
		historyClock("ACME-22", repo, 23),
		`update issues set default_branch = 'main', github_repo = '`+repo+`'`,
	)
	standIns := newCensusStandIns(t)
	merged := func(number int, branch, base string) map[string]any {
		return map[string]any{"number": number, "merged": true, "merge_commit_sha": strings.Repeat("9", 40), "merged_at": "2026-11-22T10:00:00Z",
			"head": map[string]string{"ref": branch, "sha": "h" + strconv.Itoa(number)}, "base": map[string]string{"ref": base}}
	}
	standIns.setPull("/repos/acme/widgets/pulls/21", merged(21, "legion/ACME-20", "legion/ACME-0"))
	standIns.setPull("/repos/acme/widgets/pulls/22", merged(22, "legion/ACME-21", "main"))
	standIns.setPull("/repos/acme/widgets/pulls/23", merged(23, "legion/ACME-22", "legion/OTHER-0"))
	config := candidateConfig(t, dsn, standIns.dispatch.URL)
	progressFile := filepath.Join(t.TempDir(), "census-progress.json")
	rows := testdb.TableRows(t, st.Pool())

	var read census
	for range 2 {
		read = runCensus(t, "--config", config, "--project", "ACME", "--read-candidates", "--progress", progressFile, "--github-api", standIns.github.URL)
		if read.code != 0 {
			t.Fatalf("the census exited %d, want 0:\n%s", read.code, read.stdout)
		}
	}
	if got, want := read.read("read_PARTIAL"), map[string]string{"candidates": "3", "answering": "3", "unread": "0", "unfinished": "0",
		"unfinished_active": "0", "unfinished_wait": "0"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the census read the PARTIAL issues as %v, want %v: #21 merged into legion/ACME-0, #22 into main and #23 into legion/OTHER-0, each its issue's merge:\n%s", got, want, read.stdout)
	}
	for _, path := range []string{"/repos/acme/widgets/pulls/21", "/repos/acme/widgets/pulls/22", "/repos/acme/widgets/pulls/23"} {
		if n := standIns.count(path); n != 1 {
			t.Fatalf("the census asked %s %d times, want once", path, n)
		}
	}
	if changed := testdb.ChangedTables(rows, testdb.TableRows(t, st.Pool())); len(changed) != 0 {
		t.Fatalf("the census's candidate reads changed the rows of %v, want none written", changed)
	}
}

func TestMergeHistoryCensusRefusesAProgressFileOfAnotherRun(t *testing.T) {
	t.Parallel()
	dsn, st := mergeHistoryDatabase(t, false)
	execAll(t, st, historyIssue("ACME-1", "ACME", "acme/widgets", "done", "todo"))
	standIns := newCensusStandIns(t)
	config := candidateConfig(t, dsn, standIns.dispatch.URL)
	runHeader, err := censusHeaderOf(dsn, "ACME", []string{"acme/widgets"})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, field string
		mutate      func(censusHeader) censusHeader
	}{
		{"another project", "project", func(h censusHeader) censusHeader { h.Project = "OTHER"; return h }},
		{"another database name", "database name", func(h censusHeader) censusHeader { h.DBName += "-staging"; return h }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			progressFile := filepath.Join(t.TempDir(), "census-progress.json")
			data, err := json.Marshal(censusProgressFile{Header: tc.mutate(runHeader)})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(progressFile, data, 0o600); err != nil {
				t.Fatal(err)
			}
			code, stdout, stderr := legionRun(t, "merge-history-report", "--config", config, "--project", "ACME", "--repo", "acme/widgets",
				"--read-candidates", "--progress", progressFile, "--github-api", standIns.github.URL)
			if code != 1 {
				t.Fatalf("the census of a progress file read against %s exited %d, want 1:\n%s\n%s", tc.name, code, stdout, stderr)
			}
			if !strings.Contains(stderr, tc.field) || !strings.Contains(stderr, "progress file") {
				t.Fatalf("the refusal of a progress file read against %s did not name %q: %s", tc.name, tc.field, stderr)
			}
			if n := standIns.count(rowPath("ACME-1")); n != 0 {
				t.Fatalf("the census read Dispatch %d times, want never: a mismatched progress file is refused before any read", n)
			}
		})
	}
}

func TestMergeHistoryCensusRefusesAnInsecureGitHubAPI(t *testing.T) {
	t.Parallel()
	dsn, st := mergeHistoryDatabase(t, false)
	execAll(t, st, historyIssue("ACME-1", "ACME", "acme/widgets", "done", "todo"))
	standIns := newCensusStandIns(t)
	config := candidateConfig(t, dsn, standIns.dispatch.URL)
	progressFile := filepath.Join(t.TempDir(), "census-progress.json")
	for _, api := range []string{"http://github.example.com", "http://LOCALHOST:1"} {
		code, stdout, stderr := legionRun(t, "merge-history-report", "--config", config, "--project", "ACME", "--read-candidates",
			"--progress", progressFile, "--github-api", api)
		if code != 1 {
			t.Fatalf("the census of --github-api %s exited %d, want 1:\n%s\n%s", api, code, stdout, stderr)
		}
		if !strings.Contains(stderr, "--github-api") || !strings.Contains(stderr, `its scheme is "http"`) {
			t.Fatalf("the refusal of %s did not name the flag and the scheme: %s", api, stderr)
		}
		if n := standIns.count(rowPath("ACME-1")); n != 0 {
			t.Fatalf("the census read Dispatch %d times, want never: --github-api %s is refused before any read", n, api)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestMergeHistoryCensusWaitsForTheSlot(t *testing.T) {
	t.Parallel()
	dsn, st := mergeHistoryDatabase(t, false)
	execAll(t, st, historyIssue("ACME-1", "ACME", "acme/widgets", "done", "todo"))
	standIns := newCensusStandIns(t)
	config := candidateConfig(t, dsn, standIns.dispatch.URL)
	progressFile := filepath.Join(t.TempDir(), "census-progress.json")

	holder, err := store.Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open a second pool: %v", err)
	}
	t.Cleanup(holder.Close)
	slot, taken, err := holder.Pool().TakeMergeReadSlot(context.Background())
	if err != nil || !taken {
		t.Fatalf("hold the merge read slot from a second pool: taken=%v err=%v", taken, err)
	}
	t.Cleanup(func() { slot.Release(context.Background()) })

	type result struct {
		code   int
		stdout string
	}
	done := make(chan result, 1)
	go func() {
		code, stdout, _ := legionRun(t, "merge-history-report", "--config", config, "--project", "ACME", "--read-candidates",
			"--progress", progressFile, "--github-api", standIns.github.URL)
		done <- result{code, stdout}
	}()

	refusedAt := func() (time.Time, bool) {
		select {
		case r := <-done:
			slot.Release(context.Background())
			t.Fatalf("the census exited %d while the slot was held, want it to wait for the slot:\n%s", r.code, r.stdout)
		default:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var at time.Time
		err := st.Pool().QueryRow(ctx, `select a.query_start from pg_stat_activity a
			where a.datname = current_database() and a.pid <> pg_backend_pid()
				and a.query like '%pg_try_advisory_lock(hashtext(''legion.merge_read''))%'
				and not exists (select from pg_locks l where l.pid = a.pid and l.locktype = 'advisory' and l.granted)
			order by a.query_start desc limit 1`).Scan(&at)
		return at, err == nil
	}
	first := testwait.Until(t, "the census to ask for the merge read slot the second pool holds", refusedAt)
	testwait.Until(t, "the census to ask again for the slot it was refused", func() (time.Time, bool) {
		at, ok := refusedAt()
		return at, ok && at.After(first)
	})
	select {
	case r := <-done:
		slot.Release(context.Background())
		t.Fatalf("the census exited %d while the slot was held, want it to wait for the slot:\n%s", r.code, r.stdout)
	default:
	}
	if n := standIns.count(rowPath("ACME-1")); n != 0 {
		slot.Release(context.Background())
		t.Fatalf("the census sent %d GETs while the slot was held, want none: it waits for the slot", n)
	}

	slot.Release(context.Background())
	if r := testwait.Receive(t, "the census to finish once the slot was freed", done); r.code != 0 {
		t.Fatalf("the census exited %d after the slot was freed, want 0:\n%s", r.code, r.stdout)
	}
	if n := standIns.count(rowPath("ACME-1")); n == 0 {
		t.Fatal("the census sent no GET even after the slot was freed")
	}
}
