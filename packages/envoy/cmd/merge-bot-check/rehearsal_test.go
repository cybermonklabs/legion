package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// goodUnknowns are the UNKNOWN lines of a good rehearsal: the parts of c-rehearsal-proof whose
// record no bot code writes yet (t-second-run's record of a run's attempts), and the facts only
// the fault proxy's log holds, which the check text does not name as a source. Each is a step's
// prefix and a phrase its line must hold.
var goodUnknowns = [][2]string{
	{"UNKNOWN: second-run: ", "t-second-run"},
	{"UNKNOWN: merge-405: ", "fault proxy's log"},
	{"UNKNOWN: silent: ", "fault proxy's log"},
}

// The recorded cases of c-rehearsal-proof (Verification v177), written by
// testdata/rehearsal/make_cases.py. Each negative-control case must fail at its step, each
// unreadable record must read UNKNOWN with no FAIL, and each good rehearsal must print no FAIL
// and exactly the UNKNOWN lines of goodUnknowns.
func TestRehearsalRecordedCases(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		code  int
		wants []string
	}{
		{"good", 3, nil},
		{"group-record-previous-day", 3, nil},
		{"planted-left-earlier-staging", 3, nil},
		{"second-run-updated-after-split", 3, nil},
		{"planted-merged-after-window", 3, nil},
		{"restart-merged-before-and-after", 3, nil},
		{"tree-differs", 1, []string{"FAIL: tree:", "#102", "no ERROR line"}},
		{"tree-differs-logged", 1, []string{"FAIL: tree:", "#102", "logged ERROR", "alert 0.untested102"}},
		{"tree-mode-differs", 1, []string{"FAIL: tree:", "#303", "change/303.txt"}},
		{"tree-merge-not-on-main", 1, []string{"FAIL: tree:", "#102", "not on main"}},
		{"tree-empty-commit", 3, []string{"UNKNOWN: tree:", "names no merge commit"}},
		{"tree-no-commit-named", 3, []string{"UNKNOWN: tree:", "names no merge commit"}},
		{"tree-both-changed", 3, []string{"UNKNOWN: tree:", "#303", "README.md", "three-way"}},
		{"tree-failure-row-merged-layer", 1, []string{"FAIL: tree:", "#202's merge", "tested tree"}},
		{"tree-merge-confirmed-after-window", 1, []string{"FAIL: tree:", "#303", "change/303.txt"}},
		{"planted-stayed", 1, []string{"FAIL: planted:", "#201 stayed"}},
		{"planted-merged", 1, []string{"FAIL: planted:", "#201 merged"}},
		{"planted-no-reason", 1, []string{"FAIL: planted:", "#201 left with no reason"}},
		{"planted-empty-reason", 1, []string{"FAIL: planted:", "#201", "Reason line holds no words"}},
		{"planted-other-head", 1, []string{"FAIL: planted:", "#201 left", "not its staged head"}},
		{"planted-comment-missing", 1, []string{"FAIL: planted:", "#201", "does not hold"}},
		{"planted-two-comments", 1, []string{"FAIL: planted:", "#201", "2 departure comments"}},
		{"planted-nested-file", 1, []string{"FAIL: planted:", "lacks a planted member"}},
		{"planted-head-moved", 3, []string{"UNKNOWN: planted:", "#201", "not the staged head's"}},
		{"planted-files-head-moved", 3, []string{"UNKNOWN: planted:", "#201", "listed its files at"}},
		{"others-not-run-again", 1, []string{"FAIL: planted:", "#202 did not run again"}},
		{"others-not-merged", 1, []string{"FAIL: planted:", "#203 did not merge"}},
		{"others-rerun-before-split", 1, []string{"FAIL: planted:", "#202", "before #201's group failed"}},
		{"survivors-changed-head", 1, []string{"FAIL: planted:", "#202 ran again at another head"}},
		{"survivors-merged-before-pass", 1, []string{"FAIL: planted:", "#202 merged at", "before its run passed"}},
		{"survivors-run-other-commit", 1, []string{"FAIL: planted:", "ran at another commit"}},
		{"survivors-github-not-merged", 1, []string{"FAIL: planted:", "#202", "merged=false"}},
		{"survivors-github-other-head", 1, []string{"FAIL: planted:", "#202", "GitHub merged it at head"}},
		{"no-second-run", 1, []string{"FAIL: second-run:", "no second run"}},
		{"second-run-other-commit", 1, []string{"FAIL: second-run:", "another staging commit"}},
		{"second-run-started-after-split", 1, []string{"FAIL: second-run:", "started", "after the group split"}},
		{"second-run-ended-after-split", 1, []string{"FAIL: second-run:", "ended", "after the group split"}},
		{"second-run-ended-before-child", 1, []string{"FAIL: second-run:", "ended", "after the group split at 2027-01-02T10:48:30Z"}},
		{"second-run-third-attempt", 1, []string{"FAIL: second-run:", "3 attempts"}},
		{"second-run-first-passed", 1, []string{"FAIL: second-run:", "attempt 1", "success"}},
		{"second-run-job-not-rerun", 1, []string{"FAIL: second-run:", "did not run job test again"}},
		{"second-run-job-skipped", 1, []string{"FAIL: second-run:", "job test", "skipped"}},
		{"merge405-no-refusal-time", 3, []string{"UNKNOWN: merge-405:", "names no refusal time"}},
		{"second-call-too-soon", 1, []string{"FAIL: merge-405:", "less than 1 minute"}},
		{"second-call-found-done", 3, []string{"UNKNOWN: merge-405:", "#401", "found"}},
		{"second-call-unknown-send", 3, []string{"UNKNOWN: merge-405:", "journal row 5", "cannot tell"}},
		{"third-call", 1, []string{"FAIL: merge-405:", "third merge call"}},
		{"silent-stayed", 1, []string{"FAIL: silent:", "#301 left after 20m0s"}},
		{"silent-warn-waited-20m", 1, []string{"FAIL: silent:", "#301 left after 20m0s"}},
		{"silent-without-upper", 1, []string{"FAIL: silent:", "without the stack layer above it, #302"}},
		{"silent-upper-left-alone", 1, []string{"FAIL: silent:", "#302", "not with #301"}},
		{"silent-upper-head-moved", 3, []string{"UNKNOWN: silent:", "#302", "staged head"}},
		{"silent-member-merged", 1, []string{"FAIL: silent:", "#301 merged"}},
		{"silent-no-warn", 1, []string{"FAIL: silent:", "#301 left with no WARN line"}},
		{"silent-no-page", 1, []string{"FAIL: silent:", "no page"}},
		{"silent-page-no-channel", 1, []string{"FAIL: silent:", "no page"}},
		{"silent-page-channel-disabled", 1, []string{"FAIL: silent:", "no page"}},
		{"silent-page-no-alert", 1, []string{"FAIL: silent:", "no page", "opened no alert"}},
		{"silent-page-other-container", 1, []string{"FAIL: silent:", "no page", "opened no alert"}},
		{"silent-page-filter-excludes-bot", 1, []string{"FAIL: silent:", "no page", "opened no alert"}},
		{"silent-page-delivery-failed", 1, []string{"FAIL: silent:", "no page", "Notification delivery throttled"}},
		{"silent-others-not-merged", 1, []string{"FAIL: silent:", "#303 did not merge"}},
		{"silent-others-new-staging", 1, []string{"FAIL: silent:", "#303 merged only after a new staging"}},
		{"silent-others-unanswered", 1, []string{"FAIL: silent:", "GitHub also left #303's"}},
		{"silent-others-merged-before", 1, []string{"FAIL: silent:", "#303 merged at", "before #301 left"}},
		{"silent-unreadable-upper", 3, []string{"UNKNOWN: silent:", "github pull 302"}},
		{"restart-called-after-merge", 1, []string{"FAIL: restart:", "#103", "after it merged"}},
		{"restart-other-head", 1, []string{"FAIL: restart:", "#103 merged at another head"}},
		{"restart-other-container", 1, []string{"FAIL: restart:", "lacks a restart"}},
		{"restart-start-not-completed", 1, []string{"FAIL: restart:", "lacks a restart", "completed"}},
		{"restart-after-staging-ended", 1, []string{"FAIL: restart:", "lacks a restart during a landing"}},
		{"restart-github-not-merged", 1, []string{"FAIL: restart:", "#103", "merged=false"}},
		{"land-group-unstaged-member", 1, []string{"FAIL: land:", "lacks a group that merged whole", "#104"}},
		{"window-ends-before-merge", 1, []string{"FAIL: silent:", "#303 did not merge"}},
		{"missing-land", 1, []string{"FAIL: land:", "lacks a group that merged whole"}},
		{"missing-planted", 1, []string{"FAIL: planted:", "lacks a planted member"}},
		{"missing-405", 1, []string{"FAIL: merge-405:", "lacks a merge call that GitHub refused with 405"}},
		{"missing-silent", 1, []string{"FAIL: silent:", "lacks a member that left"}},
		{"missing-restart", 1, []string{"FAIL: restart:", "lacks a restart"}},
		{"unreadable-journal", 3, []string{"UNKNOWN:", "Dispatch merge-bot/journal: HTTP 502"}},
		{"unreadable-log", 3, []string{"UNKNOWN:", "Cloud Logging entries:list: HTTP 403"}},
		{"unreadable-commit", 3, []string{"UNKNOWN: tree:", "HTTP 502"}},
		{"log-entries-null", 3, []string{"UNKNOWN: restart:", "entries is null"}},
		{"log-entry-unparseable", 3, []string{"UNKNOWN: restart:", "insertId unparseable"}},
	}
	files, err := filepath.Glob(filepath.Join("testdata", "rehearsal", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("testdata/rehearsal holds no case (%v), so this test enumerated nothing", err)
	}
	expected := map[string]bool{}
	for _, tc := range cases {
		expected[tc.name] = true
	}
	for _, file := range files {
		if name := strings.TrimSuffix(filepath.Base(file), ".json"); !expected[name] {
			t.Errorf("case %s has no expected verdict here", name)
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"rehearsal", "--from-file", filepath.Join("testdata", "rehearsal", tc.name+".json")}, &stdout, &stderr)
			text := stdout.String() + stderr.String()
			if code != tc.code {
				t.Fatalf("exit %d, want %d:\n%s", code, tc.code, text)
			}
			for _, want := range tc.wants {
				if !strings.Contains(text, want) {
					t.Errorf("output lacks %q:\n%s", want, text)
				}
			}
			if tc.code != 0 && strings.Contains(stdout.String(), "PASS") {
				t.Errorf("a case that does not pass prints PASS:\n%s", text)
			}
			if tc.code == 3 && strings.Contains(stderr.String(), "FAIL:") {
				t.Errorf("a case that reads UNKNOWN prints FAIL:\n%s", text)
			}
			if tc.wants == nil {
				if problems := unknownLinesDiffer(stderr.String(), goodUnknowns); problems != "" {
					t.Errorf("%s\n%s", problems, text)
				}
			}
		})
	}
}

// unknownLinesDiffer reports where the UNKNOWN lines of an output differ from want: each wanted
// line must match exactly one line, and no other UNKNOWN line may be printed.
func unknownLinesDiffer(output string, want [][2]string) string {
	var lines []string
	for line := range strings.SplitSeq(output, "\n") {
		if strings.HasPrefix(line, "UNKNOWN: ") {
			lines = append(lines, line)
		}
	}
	var problems []string
	if len(lines) != len(want) {
		problems = append(problems, fmt.Sprintf("%d UNKNOWN lines, want %d", len(lines), len(want)))
	}
	for _, w := range want {
		n := 0
		for _, line := range lines {
			if strings.HasPrefix(line, w[0]) && strings.Contains(line, w[1]) {
				n++
			}
		}
		if n != 1 {
			problems = append(problems, fmt.Sprintf("%d UNKNOWN lines start %q and hold %q, want 1", n, w[0], w[1]))
		}
	}
	return strings.Join(problems, "; ")
}

// The control of unknownLinesDiffer: a missing line, a second line for one wanted line, and an
// extra line each differ, and the wanted lines alone do not.
func TestRehearsalUnknownLinesDifferFindsEachDifference(t *testing.T) {
	t.Parallel()
	good := "FAIL: nothing\nUNKNOWN: second-run: t-second-run\nUNKNOWN: merge-405: the fault proxy's log\nUNKNOWN: silent: the fault proxy's log\n"
	if problems := unknownLinesDiffer(good, goodUnknowns); problems != "" {
		t.Fatalf("the wanted lines differ: %s", problems)
	}
	for name, output := range map[string]string{
		"missing": "UNKNOWN: second-run: t-second-run\nUNKNOWN: merge-405: the fault proxy's log\n",
		"twice":   good + "UNKNOWN: silent: the fault proxy's log again\n",
		"extra":   good + "UNKNOWN: tree: a commit is unread\n",
	} {
		if unknownLinesDiffer(output, goodUnknowns) == "" {
			t.Errorf("%s: no difference found", name)
		}
	}
}

func readRehearsalCase(t *testing.T, name string) rehearsalRecord {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "rehearsal", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	file, g := decodeStrict[rehearsalFile](name, b, true)
	if len(g) > 0 {
		t.Fatal(gapError(g))
	}
	if len(file.Reads) == 0 {
		t.Fatalf("case %s holds no read, so this test enumerated nothing", name)
	}
	return file.rehearsalRecord
}

var standInRepoPath = regexp.MustCompile(`^/repos/[^/]+/[^/]+(?:/(pulls/(\d+)|pulls/(\d+)/files|git/commits/([0-9a-f]+)|git/trees/([0-9a-f]+)|compare/([0-9a-f]+\.\.\.[A-Za-z0-9._/-]+)|actions/runs/(\d+)|actions/runs/(\d+)/attempts/(\d+)|actions/runs/(\d+)/attempts/(\d+)/jobs))?$`)

var standInComments = regexp.MustCompile(`^/api/v2/issues/([A-Za-z0-9-]+)/comments$`)

// standInKey names the read a request of the live command asks for, as the record keys it.
func standInKey(t *testing.T, repo string, req *http.Request) string {
	query := req.URL.Query()
	switch {
	case strings.HasPrefix(req.URL.Path, "/api/v2/merge-bot/"):
		if query.Get("repo") != repo {
			t.Errorf("Dispatch read of %s names repository %q", req.URL, query.Get("repo"))
		}
		return rehearsalDispatchKey(strings.TrimPrefix(req.URL.Path, "/api/v2/merge-bot/"), query.Get("day"))
	case standInComments.MatchString(req.URL.Path):
		if query.Get("limit") != "200" || query.Get("offset") != "0" {
			t.Errorf("Dispatch read of %s pages as limit %q offset %q", req.URL, query.Get("limit"), query.Get("offset"))
		}
		return "dispatch comments " + standInComments.FindStringSubmatch(req.URL.Path)[1]
	case req.URL.Path == "/v2/entries:list" && req.Method == http.MethodPost:
		// The bot's log and Cloud Monitoring's log of failed deliveries are two reads of one route.
		b, _ := io.ReadAll(req.Body)
		req.Body = io.NopCloser(bytes.NewReader(b))
		if strings.Contains(string(b), "notification_channel_events") {
			return rehearsalDeliveriesKey
		}
		return rehearsalLogKey
	case req.URL.Path == "/v3/projects/theorem-agent-infra/alertPolicies":
		return rehearsalPoliciesKey
	case req.URL.Path == "/v3/projects/theorem-agent-infra/notificationChannels":
		return rehearsalChannelsKey
	case req.URL.Path == "/v3/projects/theorem-agent-infra/alerts":
		if !strings.Contains(query.Get("filter"), "open_time") {
			t.Errorf("the alerts read asks for %s", req.URL)
		}
		return rehearsalAlertsKey
	}
	if req.URL.Path != "/repos/"+repo && !strings.HasPrefix(req.URL.Path, "/repos/"+repo+"/") {
		t.Errorf("the live command read %s, outside %s", req.URL, repo)
		return ""
	}
	m := standInRepoPath.FindStringSubmatch(req.URL.Path)
	switch {
	case m == nil:
		return ""
	case m[1] == "":
		return "github repo"
	case m[2] != "":
		return "github pull " + m[2]
	case m[3] != "":
		return "github pull " + m[3] + " files"
	case m[4] != "":
		return rehearsalCommitKey(m[4])
	case m[5] != "":
		if query.Get("recursive") != "1" {
			t.Errorf("the tree read %s is not recursive", req.URL)
		}
		return "github tree " + m[5]
	case m[6] != "":
		return "github compare " + m[6]
	case m[7] != "":
		return "github run " + m[7]
	case m[8] != "":
		return "github run " + m[8] + " attempt " + m[9]
	}
	return "github run " + m[10] + " attempt " + m[11] + " jobs"
}

var recordedStatus = regexp.MustCompile(`HTTP (\d{3})`)

// standInBody is the body GitHub or Dispatch serves for a recorded answer: a list read as the
// list's pages, whole in one page.
func standInBody(t *testing.T, key string, answer json.RawMessage) []byte {
	t.Helper()
	if strings.HasSuffix(key, " files") {
		var files struct {
			Files json.RawMessage `json:"files"`
		}
		if err := json.Unmarshal(answer, &files); err != nil || len(files.Files) == 0 {
			t.Fatalf("%s holds no files: %s", key, answer)
		}
		answer = files.Files
	}
	var pages listPages
	if !strings.HasPrefix(key, "github ") || json.Unmarshal(answer, &pages) != nil || pages.Source == "" || pages.Rows == nil {
		return answer
	}
	if pages.Key == "" {
		body, _ := json.Marshal(pages.Rows)
		return body
	}
	body, _ := json.Marshal(map[string]any{"total_count": pages.Total, pages.Key: pages.Rows})
	return body
}

// The live reads: a stand-in serves each read of a recorded case at the URL the command reads it
// from, with the log in two pages. The live run must judge as the case does, read only what the
// case holds, record each read as the case holds it, and judge its own record the same again.
func TestRehearsalLiveReadsRecordWhatTheStepsAsk(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
	}{
		{"good", 3},
		{"silent-no-warn", 1},
		{"unreadable-journal", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := readRehearsalCase(t, tc.name)
			var mu sync.Mutex
			asked := map[string]int{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				key := standInKey(t, want.Repo, req)
				mu.Lock()
				asked[key]++
				mu.Unlock()
				read, recorded := want.Reads[key]
				if key == "" || !recorded {
					http.NotFound(w, req)
					return
				}
				if key == rehearsalLogKey || key == rehearsalPoliciesKey || key == rehearsalChannelsKey || key == rehearsalAlertsKey || key == rehearsalDeliveriesKey {
					if req.Header.Get("Authorization") != "Bearer stand-in token" {
						t.Errorf("%s was read with Authorization %q", key, req.Header.Get("Authorization"))
					}
				}
				if read.Error != "" {
					status, _ := strconv.Atoi(recordedStatus.FindStringSubmatch(read.Error)[1])
					w.WriteHeader(status)
					return
				}
				body := standInBody(t, key, read.Answer)
				if key == rehearsalLogKey {
					body = standInLogPage(t, req, read.Answer)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(body)
			}))
			defer server.Close()
			t.Setenv("DISPATCH_URL", server.URL)
			t.Setenv("DISPATCH_TOKEN", "stand-in")
			t.Setenv("GH_TOKEN", "stand-in")
			recordPath := filepath.Join(t.TempDir(), "rehearsal.json")
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"rehearsal", "--repo", want.Repo, "--since", want.Since.Format(time.RFC3339), "--until", want.Until.Format(time.RFC3339),
				"--github-api", server.URL, "--logging-api", server.URL, "--monitoring-api", server.URL,
				"--google-token-command", "echo 'stand-in token'", "--record", recordPath}, &stdout, &stderr)
			if code != tc.code {
				t.Fatalf("live exit %d, want %d:\n%s%s", code, tc.code, stdout.String(), stderr.String())
			}
			got := readRehearsalRecordFile(t, recordPath)
			if len(got.Reads) == 0 {
				t.Fatal("the live run recorded no read")
			}
			mu.Lock()
			defer mu.Unlock()
			for key, read := range got.Reads {
				if asked[key] == 0 {
					t.Errorf("the record holds %q, which the live run did not read", key)
				}
				wantRead, ok := want.Reads[key]
				if !ok {
					t.Errorf("the live run read %q, which case %s does not hold: %s", key, tc.name, read.Error)
					continue
				}
				if read.Error != wantRead.Error || !sameJSON(t, read.Answer, wantRead.Answer) {
					t.Errorf("the live run recorded %q as %s %s, and the case holds %s %s", key, read.Answer, read.Error, wantRead.Answer, wantRead.Error)
				}
			}
			// A pull request is read once for the steps and twice more around the list of its files.
			for key, n := range asked {
				if limit := map[bool]int{true: 3, false: 1}[rehearsalPullKeys.MatchString(key)]; n > limit && key != rehearsalLogKey {
					t.Errorf("the live run read %q %d times", key, n)
				}
			}
			stdout.Reset()
			stderr.Reset()
			if replay := run(t.Context(), []string{"rehearsal", "--from-file", recordPath}, &stdout, &stderr); replay != tc.code {
				t.Fatalf("the replay of the live record exits %d, want %d:\n%s%s", replay, tc.code, stdout.String(), stderr.String())
			}
		})
	}
}

// standInLogPage serves the recorded log in two pages, the first of them empty, as Cloud Logging
// may serve while it searches.
func standInLogPage(t *testing.T, req *http.Request, answer json.RawMessage) []byte {
	t.Helper()
	b, _ := io.ReadAll(req.Body)
	var body struct {
		ResourceNames []string `json:"resourceNames"`
		Filter        string   `json:"filter"`
		PageToken     string   `json:"pageToken"`
	}
	if err := json.Unmarshal(b, &body); err != nil {
		t.Errorf("the log read sends %s", b)
	}
	if !slices.Equal(body.ResourceNames, []string{"projects/theorem-agent-infra"}) || !strings.Contains(body.Filter, `resource.labels.container_name="envoy-dispatch"`) ||
		!strings.Contains(body.Filter, fmt.Sprintf("jsonPayload.message=%q", rehearsalStandstill)) {
		t.Errorf("the log read asks for %s", b)
	}
	if body.PageToken == "" {
		return []byte(`{"nextPageToken":"second"}`)
	}
	if body.PageToken != "second" {
		t.Errorf("the log read names page token %q", body.PageToken)
	}
	return answer
}

func readRehearsalRecordFile(t *testing.T, path string) rehearsalRecord {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	file, g := decodeStrict[rehearsalFile](path, b, true)
	if len(g) > 0 {
		t.Fatal(gapError(g))
	}
	if file.ReadError != "" {
		t.Fatalf("the live run stopped: %s", file.ReadError)
	}
	return file.rehearsalRecord
}

func sameJSON(t *testing.T, a, b json.RawMessage) bool {
	t.Helper()
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(x, y)
}

// A repository may be named compare: a read of its pull request is the pull request, and only the
// compare route keeps a compare's trimmed answer.
func TestRehearsalReadsARepositoryNamedCompare(t *testing.T) {
	t.Parallel()
	const base = "0123456789abcdef0123456789abcdef01234567"
	const pull = `{"number":1,"files":[{"filename":"a"}],"state":"open"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/repos/acme/compare/pulls/1":
			_, _ = io.WriteString(w, pull)
		case "/repos/acme/compare/compare/" + base + "...main":
			_, _ = io.WriteString(w, `{"status":"ahead","ahead_by":1,"behind_by":0,"files":[{"filename":"a","patch":"+x"}],"commits":[{"sha":"`+base+`"}]}`)
		default:
			http.NotFound(w, req)
		}
	}))
	defer server.Close()
	c := &apiClient{http: server.Client(), github: server.URL}
	r := &rehearsalRecord{Repo: "acme/compare"}
	got, err := readRehearsalKey(t.Context(), c, nil, r, "github pull 1")
	if err != nil || !sameJSON(t, got, json.RawMessage(pull)) {
		t.Errorf("github pull 1 of acme/compare read %s, %v; want the pull request %s", got, err, pull)
	}
	got, err = readRehearsalKey(t.Context(), c, nil, r, "github compare "+base+"...main")
	if want := `{"status":"ahead","ahead_by":1,"behind_by":0}`; err != nil || !sameJSON(t, got, json.RawMessage(want)) {
		t.Errorf("the compare read %s, %v; want %s", got, err, want)
	}
}

// The log read names the bot's container from the record, and the window's bounds to the
// fraction of a second.
func TestRehearsalLogFilterNamesTheSourceAndExactBounds(t *testing.T) {
	t.Parallel()
	since := time.Date(2027, 1, 2, 10, 0, 0, 500_000_000, time.UTC)
	filter := rehearsalLogFilter(rehearsalLogSource{Project: "p", Cluster: "c", Namespace: "n", Container: "k"}, since, since.Add(time.Hour))
	for _, want := range []string{`resource.labels.project_id="p"`, `resource.labels.cluster_name="c"`, `resource.labels.namespace_name="n"`,
		`resource.labels.container_name="k"`, `timestamp>="2027-01-02T10:00:00.5Z"`, `timestamp<="2027-01-02T11:00:00.5Z"`} {
		if !strings.Contains(filter, want) {
			t.Errorf("the filter lacks %s: %s", want, filter)
		}
	}
}

// A Google list whose list key is null is no list: it reads as an error, where an empty list reads
// as no rows.
func TestRehearsalGooglePagesRefusesANullList(t *testing.T) {
	t.Parallel()
	page := func(body string) func(string) ([]byte, error) {
		return func(string) ([]byte, error) { return []byte(body), nil }
	}
	if _, err := googlePages("list", "entries", page(`{"entries":null}`)); err == nil {
		t.Error("a null list reads with no error")
	}
	if got, err := googlePages("list", "entries", page(`{"entries":[]}`)); err != nil || string(got) != `{"entries":[]}` {
		t.Errorf("an empty list reads %s, %v", got, err)
	}
}

// schemaMismatches lists where a shape the rehearsal reads departs from a published schema: a field
// the schema does not hold, a field the shape requires and the schema does not, or a nullable field
// the shape does not read as a pointer.
func schemaMismatches(name string, schema publishedSchema, typ reflect.Type) []string {
	var out []string
	for _, field := range strictFields(typ) {
		raw, published := schema.Properties[field.name]
		if !published {
			out = append(out, fmt.Sprintf("%s does not hold %s, which the rehearsal reads", name, field.name))
			continue
		}
		if !field.optional && !slices.Contains(schema.Required, field.name) {
			out = append(out, fmt.Sprintf("the rehearsal requires %s.%s, which the schema does not require", name, field.name))
		}
		var property struct {
			Type json.RawMessage `json:"type"`
		}
		_ = json.Unmarshal(raw, &property)
		nullable := strings.Contains(string(property.Type), `"null"`)
		if pointer := field.typ.Kind() == reflect.Pointer; nullable != pointer {
			out = append(out, fmt.Sprintf("%s.%s has type %s, and the shape reads it as %s", name, field.name, property.Type, field.typ))
		}
	}
	return out
}

func TestRehearsalShapesHoldDispatchsPublishedSchemas(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		schema string
		typ    reflect.Type
	}{
		{"MergeBotStagingsV2", reflect.TypeFor[rehearsalStagings]()},
		{"MergeBotStagingV2", reflect.TypeFor[rehearsalStaging]()},
		{"MergeBotMemberV2", reflect.TypeFor[rehearsalMember]()},
		{"MergeBotStagingPushV2", reflect.TypeFor[rehearsalPush]()},
		{"MergeBotStagingLeftV2", reflect.TypeFor[rehearsalLeft]()},
		{"MergeBotJournalV2", reflect.TypeFor[rehearsalJournal]()},
		{"MergeBotJournalEntryV2", reflect.TypeFor[rehearsalEntry]()},
		{"MergeBotJournalLayerV2", reflect.TypeFor[rehearsalLayer]()},
		{"MergeBotGroupsV2", reflect.TypeFor[rehearsalGroups]()},
		{"MergeBotGroupV2", reflect.TypeFor[rehearsalGroup]()},
		{"PageOfShapedComment", reflect.TypeFor[rehearsalDispatchComments]()},
		{"CommentWithTrees", reflect.TypeFor[rehearsalDispatchComment]()},
		{"Actor", reflect.TypeFor[rehearsalActor]()},
	} {
		t.Run(tc.schema, func(t *testing.T) {
			t.Parallel()
			if problems := schemaMismatches(tc.schema, readPublishedSchema(t, tc.schema), tc.typ); len(problems) > 0 {
				t.Fatal(strings.Join(problems, "\n"))
			}
		})
	}
}

// The control of the schema test: a shape with a field the schema lacks, a nullable field read as
// a value, and a field the schema does not require read as required each give a mismatch.
func TestRehearsalSchemaTestFindsAMismatch(t *testing.T) {
	t.Parallel()
	type wrongEntry struct {
		openObject
		RefusedAt time.Time `json:"refused_at"`
		Invented  string    `json:"invented"`
	}
	type wrongLayer struct {
		openObject
		LandedAt time.Time `json:"landed_at"`
	}
	type wrongEntryDrain struct {
		openObject
		DrainID string `json:"drain_id"`
	}
	for _, tc := range []struct {
		schema string
		typ    reflect.Type
		want   []string
	}{
		{"MergeBotJournalEntryV2", reflect.TypeFor[wrongEntry](), []string{"refused_at has type", "does not hold invented"}},
		{"MergeBotJournalLayerV2", reflect.TypeFor[wrongLayer](), []string{"landed_at has type"}},
		{"MergeBotJournalEntryV2", reflect.TypeFor[wrongEntryDrain](), []string{"requires MergeBotJournalEntryV2.drain_id, which the schema does not require"}},
	} {
		problems := strings.Join(schemaMismatches(tc.schema, readPublishedSchema(t, tc.schema), tc.typ), "\n")
		for _, want := range tc.want {
			if !strings.Contains(problems, want) {
				t.Errorf("%s: the mismatches lack %q:\n%s", tc.schema, want, problems)
			}
		}
	}
}

// The comments of an issue come in pages of 200. A page that answers for another offset, or that
// repeats a comment of an earlier page, is no part of one list: the read stops with an error.
func TestRehearsalDispatchCommentsRefusesInconsistentPages(t *testing.T) {
	t.Parallel()
	comment := func(i int) map[string]any { return map[string]any{"id": fmt.Sprintf("c%d", i), "body": "note"} }
	for _, tc := range []struct {
		name  string
		page  func(offset int) (int, []map[string]any)
		wants string
	}{
		{"whole", func(offset int) (int, []map[string]any) { return offset, nil }, ""},
		{"other offset", func(offset int) (int, []map[string]any) { return map[bool]int{true: 150, false: 0}[offset == 200], nil }, "offset 150"},
		{"repeated comment", func(offset int) (int, []map[string]any) {
			if offset == 200 {
				return offset, []map[string]any{comment(199)}
			}
			return offset, nil
		}, "c199 twice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				offset, _ := strconv.Atoi(req.URL.Query().Get("offset"))
				answered, items := tc.page(offset)
				if items == nil {
					for i := offset; i < min(offset+200, 250); i++ {
						items = append(items, comment(i))
					}
				}
				for len(items) < min(200, 250-offset) {
					items = append(items, comment(1000+len(items)))
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "total": 250, "limit": 200, "offset": answered})
			}))
			defer server.Close()
			c := &apiClient{http: server.Client(), dispatch: server.URL, dispatchToken: "stand-in"}
			got, err := readDispatchComments(t.Context(), c, "RHR-1")
			if tc.wants == "" {
				var page struct {
					Items []json.RawMessage `json:"items"`
				}
				if err != nil || json.Unmarshal(got, &page) != nil || len(page.Items) != 250 {
					t.Fatalf("the whole list read %d comments, %v", len(page.Items), err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wants) {
				t.Fatalf("the read gave %v, want an error naming %q", err, tc.wants)
			}
		})
	}
}

// GitHub lists a pull request's files at its head when it answers. The read of the files reads the
// head before and after the list, and a head that moved between them is no head of the list.
func TestRehearsalFilesReadRefusesAHeadThatMoves(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		heads []string
		wants string
	}{
		{"still", []string{"aaa", "aaa"}, ""},
		{"moved", []string{"aaa", "bbb"}, "moved from aaa to bbb"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			reads := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/repos/acme/repo/pulls/7":
					mu.Lock()
					head := tc.heads[min(reads, len(tc.heads)-1)]
					reads++
					mu.Unlock()
					_, _ = fmt.Fprintf(w, `{"number":7,"head":{"sha":%q,"ref":"f"}}`, head)
				case "/repos/acme/repo/pulls/7/files":
					_, _ = io.WriteString(w, `[{"filename":"fail-on-test-branch","status":"added"}]`)
				default:
					http.NotFound(w, req)
				}
			}))
			defer server.Close()
			c := &apiClient{http: server.Client(), github: server.URL}
			got, err := readRehearsalKey(t.Context(), c, nil, &rehearsalRecord{Repo: "acme/repo"}, rehearsalFilesKey(7))
			if tc.wants != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wants) {
					t.Fatalf("the read gave %s, %v; want an error naming %q", got, err, tc.wants)
				}
				return
			}
			var files struct {
				HeadSHA string    `json:"head_sha"`
				Files   listPages `json:"files"`
			}
			if err != nil || json.Unmarshal(got, &files) != nil || files.HeadSHA != "aaa" || len(files.Files.Rows) != 1 {
				t.Fatalf("the read gave %s, %v; want the list at head aaa", got, err)
			}
		})
	}
}
