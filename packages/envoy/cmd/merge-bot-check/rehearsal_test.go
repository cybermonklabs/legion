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

// The recorded cases of c-rehearsal-proof (Verification v177), written by
// testdata/rehearsal/make_cases.py. Each negative-control case must fail at its step, each
// unreadable record must read UNKNOWN, and the good rehearsal must pass.
func TestRehearsalRecordedCases(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		code  int
		wants []string
	}{
		{"good", 0, []string{"PASS: rehearsal"}},
		{"tree-differs", 1, []string{"FAIL: tree:", "#102", "no ERROR line"}},
		{"tree-differs-logged", 1, []string{"FAIL: tree:", "#102", "logged ERROR"}},
		{"planted-stayed", 1, []string{"FAIL: planted:", "#201 stayed"}},
		{"planted-merged", 1, []string{"FAIL: planted:", "#201 merged"}},
		{"planted-no-reason", 1, []string{"FAIL: planted:", "#201 left with no reason"}},
		{"others-not-run-again", 1, []string{"FAIL: planted:", "#202 did not run again"}},
		{"others-not-merged", 1, []string{"FAIL: planted:", "#203 did not merge"}},
		{"no-second-run", 1, []string{"FAIL: second-run:", "no second run"}},
		{"second-run-other-commit", 1, []string{"FAIL: second-run:", "another staging commit"}},
		{"second-run-recorded-after-split", 1, []string{"FAIL: second-run:", "recorded", "after the group split"}},
		{"second-run-started-after-split", 1, []string{"FAIL: second-run:", "started", "after the group split"}},
		{"second-call-too-soon", 1, []string{"FAIL: merge-405:", "less than 1 minute"}},
		{"third-call", 1, []string{"FAIL: merge-405:", "third merge call"}},
		{"silent-stayed", 1, []string{"FAIL: silent:", "#301 stayed in its group past 10 minutes"}},
		{"silent-without-upper", 1, []string{"FAIL: silent:", "without the stack layer above it, #302"}},
		{"silent-no-warn", 1, []string{"FAIL: silent:", "#301 left with no WARN line"}},
		{"silent-no-page", 1, []string{"FAIL: silent:", "no page"}},
		{"silent-others-not-merged", 1, []string{"FAIL: silent:", "#303 did not merge"}},
		{"silent-others-new-staging", 1, []string{"FAIL: silent:", "#303 merged only after a new staging"}},
		{"silent-others-unanswered", 1, []string{"FAIL: silent:", "GitHub also left #303's"}},
		{"restart-merged-twice", 1, []string{"FAIL: restart:", "#103 merged twice"}},
		{"restart-other-head", 1, []string{"FAIL: restart:", "#103 merged at another head"}},
		{"missing-land", 1, []string{"FAIL: land:", "lacks a group that merged whole"}},
		{"missing-planted", 1, []string{"FAIL: planted:", "lacks a planted member"}},
		{"missing-405", 1, []string{"FAIL: merge-405:", "lacks a merge call that GitHub refused with 405"}},
		{"missing-silent", 1, []string{"FAIL: silent:", "lacks a member that left"}},
		{"missing-restart", 1, []string{"FAIL: restart:", "lacks a restart"}},
		{"unreadable-journal", 3, []string{"UNKNOWN:", "Dispatch merge-bot/journal: HTTP 502"}},
		{"unreadable-log", 3, []string{"UNKNOWN:", "Cloud Logging entries:list: HTTP 403"}},
		{"unreadable-commit", 3, []string{"UNKNOWN: tree:", "HTTP 502"}},
		{"no-attempts-record", 3, []string{"UNKNOWN: second-run:", "t-second-run"}},
	} {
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
		})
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

var standInRepoPath = regexp.MustCompile(`^/repos/[^/]+/[^/]+/(pulls/(\d+)|pulls/(\d+)/files|issues/(\d+)/comments|git/commits/([0-9a-f]+)|compare/([0-9a-f]+\.\.\.[0-9a-f]+)|actions/runs/(\d+)|actions/runs/(\d+)/attempts/(\d+))$`)

// standInKey names the read a request of the live command asks for, as the record keys it.
func standInKey(t *testing.T, repo string, req *http.Request) (string, bool) {
	switch {
	case strings.HasPrefix(req.URL.Path, "/api/v2/merge-bot/"):
		query := req.URL.Query()
		if query.Get("repo") != repo {
			t.Errorf("Dispatch read of %s names repository %q", req.URL, query.Get("repo"))
		}
		route := strings.TrimPrefix(req.URL.Path, "/api/v2/merge-bot/")
		if route == "staging" && query.Get("attempts") == "true" {
			route = "staging attempts"
		}
		return rehearsalDispatchKey(route, query.Get("day")), false
	case req.URL.Path == "/v2/entries:list" && req.Method == http.MethodPost:
		return rehearsalLogKey, false
	case req.URL.Path == "/v3/projects/theorem-agent-infra/alertPolicies":
		return rehearsalPoliciesKey, false
	}
	if !strings.HasPrefix(req.URL.Path, "/repos/"+repo+"/") {
		t.Errorf("the live command read %s, outside %s", req.URL, repo)
		return "", false
	}
	m := standInRepoPath.FindStringSubmatch(req.URL.Path)
	switch {
	case m == nil:
		return "", false
	case m[2] != "":
		return "github pull " + m[2], false
	case m[3] != "":
		return "github pull " + m[3] + " files", true
	case m[4] != "":
		return "github issue " + m[4] + " comments", true
	case m[5] != "":
		return rehearsalCommitKey(m[5]), false
	case m[6] != "":
		return "github compare " + m[6], false
	case m[7] != "":
		return "github run " + m[7], false
	}
	return "github run " + m[8] + " attempt " + m[9], false
}

var recordedStatus = regexp.MustCompile(`HTTP (\d{3})`)

// The live reads: a stand-in serves each read of a recorded case at the URL the command reads it
// from, with the log in two pages. The live run must judge as the case does, read only what the
// case holds, record each read as the case holds it, and judge its own record the same again.
func TestRehearsalLiveReadsRecordWhatTheStepsAsk(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
	}{
		{"good", 0},
		{"silent-no-warn", 1},
		{"unreadable-journal", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := readRehearsalCase(t, tc.name)
			var mu sync.Mutex
			asked := map[string]int{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				key, list := standInKey(t, want.Repo, req)
				mu.Lock()
				asked[key]++
				mu.Unlock()
				read, recorded := want.Reads[key]
				if key == "" || !recorded {
					http.NotFound(w, req)
					return
				}
				if key == rehearsalLogKey || key == rehearsalPoliciesKey {
					if req.Header.Get("Authorization") != "Bearer stand-in token" {
						t.Errorf("%s was read with Authorization %q", key, req.Header.Get("Authorization"))
					}
				}
				if read.Error != "" {
					status, _ := strconv.Atoi(recordedStatus.FindStringSubmatch(read.Error)[1])
					w.WriteHeader(status)
					return
				}
				body := []byte(read.Answer)
				switch {
				case list:
					var pages listPages
					if err := json.Unmarshal(read.Answer, &pages); err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					body, _ = json.Marshal(pages.Rows)
				case key == rehearsalLogKey:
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

// rehearsalAhead lists the fields the rehearsal reads before Dispatch publishes them: t-second-run's
// record of a run's attempts. Once the published schema holds one, the shape is held to it instead.
var rehearsalAhead = map[string][]string{"MergeBotStagingPushV2": {"attempt", "reruns"}}

// schemaMismatches lists where a shape the rehearsal reads departs from a published schema: a field
// the schema does not hold, a field the shape requires and the schema does not, or a nullable field
// the shape does not read as a pointer.
func schemaMismatches(name string, schema publishedSchema, typ reflect.Type) []string {
	var out []string
	for _, field := range strictFields(typ) {
		raw, published := schema.Properties[field.name]
		if slices.Contains(rehearsalAhead[name], field.name) {
			if published {
				out = append(out, fmt.Sprintf("%s now publishes %s: hold the shape to it and drop it from rehearsalAhead", name, field.name))
			}
			if !field.optional {
				out = append(out, fmt.Sprintf("%s.%s is ahead of the producer, and the shape requires it", name, field.name))
			}
			continue
		}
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
// a value, and an ahead field read as required each give a mismatch.
func TestRehearsalSchemaTestFindsAMismatch(t *testing.T) {
	t.Parallel()
	type wrongEntry struct {
		openObject
		RefusedAt time.Time `json:"refused_at"`
		Invented  string    `json:"invented"`
	}
	type wrongPush struct {
		openObject
		Reruns []rehearsalReruns `json:"reruns"`
	}
	for _, tc := range []struct {
		schema string
		typ    reflect.Type
		want   []string
	}{
		{"MergeBotJournalEntryV2", reflect.TypeFor[wrongEntry](), []string{"refused_at has type", "does not hold invented"}},
		{"MergeBotStagingPushV2", reflect.TypeFor[wrongPush](), []string{"reruns is ahead of the producer, and the shape requires it"}},
	} {
		problems := strings.Join(schemaMismatches(tc.schema, readPublishedSchema(t, tc.schema), tc.typ), "\n")
		for _, want := range tc.want {
			if !strings.Contains(problems, want) {
				t.Errorf("%s: the mismatches lack %q:\n%s", tc.schema, want, problems)
			}
		}
	}
}
