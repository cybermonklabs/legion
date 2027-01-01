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
		{"status-post-not-a-call", 3, nil},
		{"group-record-previous-day", 3, nil},
		{"tree-differs", 1, []string{"FAIL: tree:", "#102", "no ERROR line"}},
		{"tree-differs-logged", 1, []string{"FAIL: tree:", "#102", "logged ERROR"}},
		{"tree-mode-differs", 1, []string{"FAIL: tree:", "#303", "change/303.txt"}},
		{"tree-merge-not-on-main", 1, []string{"FAIL: tree:", "#102", "not on main"}},
		{"tree-empty-commit", 3, []string{"UNKNOWN: tree:", "names no merge commit"}},
		{"planted-stayed", 1, []string{"FAIL: planted:", "#201 stayed"}},
		{"planted-merged", 1, []string{"FAIL: planted:", "#201 merged"}},
		{"planted-no-reason", 1, []string{"FAIL: planted:", "#201 left with no reason"}},
		{"planted-comment-missing", 1, []string{"FAIL: planted:", "#201", "does not hold"}},
		{"planted-two-comments", 1, []string{"FAIL: planted:", "#201", "2 departure comments"}},
		{"planted-nested-file", 1, []string{"FAIL: planted:", "lacks a planted member"}},
		{"planted-head-moved", 3, []string{"UNKNOWN: planted:", "#201", "not the staged head's"}},
		{"others-not-run-again", 1, []string{"FAIL: planted:", "#202 did not run again"}},
		{"others-not-merged", 1, []string{"FAIL: planted:", "#203 did not merge"}},
		{"survivors-changed-head", 1, []string{"FAIL: planted:", "#202 ran again at another head"}},
		{"survivors-merged-before-pass", 1, []string{"FAIL: planted:", "#202 merged at", "before its run passed"}},
		{"survivors-run-other-commit", 1, []string{"FAIL: planted:", "ran at another commit"}},
		{"survivors-github-not-merged", 1, []string{"FAIL: planted:", "#202", "merged=false"}},
		{"no-second-run", 1, []string{"FAIL: second-run:", "no second run"}},
		{"second-run-other-commit", 1, []string{"FAIL: second-run:", "another staging commit"}},
		{"second-run-started-after-split", 1, []string{"FAIL: second-run:", "started", "after the group split"}},
		{"second-run-ended-after-split", 1, []string{"FAIL: second-run:", "ended", "after the group split"}},
		{"second-run-third-attempt", 1, []string{"FAIL: second-run:", "3 attempts"}},
		{"second-run-first-passed", 1, []string{"FAIL: second-run:", "attempt 1", "success"}},
		{"second-run-job-not-rerun", 1, []string{"FAIL: second-run:", "did not run job test again"}},
		{"second-call-too-soon", 1, []string{"FAIL: merge-405:", "less than 1 minute"}},
		{"third-call", 1, []string{"FAIL: merge-405:", "third merge call"}},
		{"silent-stayed", 1, []string{"FAIL: silent:", "#301 stayed in its group past 10 minutes"}},
		{"silent-without-upper", 1, []string{"FAIL: silent:", "without the stack layer above it, #302"}},
		{"silent-no-warn", 1, []string{"FAIL: silent:", "#301 left with no WARN line"}},
		{"silent-no-page", 1, []string{"FAIL: silent:", "no page"}},
		{"silent-page-no-channel", 1, []string{"FAIL: silent:", "no page"}},
		{"silent-page-channel-disabled", 1, []string{"FAIL: silent:", "no page"}},
		{"silent-others-not-merged", 1, []string{"FAIL: silent:", "#303 did not merge"}},
		{"silent-others-new-staging", 1, []string{"FAIL: silent:", "#303 merged only after a new staging"}},
		{"silent-others-unanswered", 1, []string{"FAIL: silent:", "GitHub also left #303's"}},
		{"silent-others-merged-before", 1, []string{"FAIL: silent:", "#303 merged at", "before #301 left"}},
		{"silent-unreadable-upper", 3, []string{"UNKNOWN: silent:", "github pull 302"}},
		{"restart-merged-twice", 1, []string{"FAIL: restart:", "#103 merged twice"}},
		{"restart-other-head", 1, []string{"FAIL: restart:", "#103 merged at another head"}},
		{"restart-other-container", 1, []string{"FAIL: restart:", "lacks a restart"}},
		{"restart-merged-before-and-after", 1, []string{"FAIL: restart:", "#101 merged twice"}},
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
		return rehearsalLogKey
	case req.URL.Path == "/v3/projects/theorem-agent-infra/alertPolicies":
		return rehearsalPoliciesKey
	case req.URL.Path == "/v3/projects/theorem-agent-infra/notificationChannels":
		return "alert channels"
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
				if key == rehearsalLogKey || key == rehearsalPoliciesKey || key == "alert channels" {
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
			for key, n := range asked {
				if n > 1 && key != rehearsalLogKey {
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
