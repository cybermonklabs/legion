package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

// The settings of a run that records goldens rather than comparing with them: recordGoldensEnv=1
// records, and recordBaseEnv names the commit whose server the run records, which each golden
// records it was recorded at.
const (
	recordGoldensEnv = "DISPATCH_RECORD_GOLDENS"
	recordBaseEnv    = "DISPATCH_RECORD_BASE"
)

// recordingGoldens reports whether this run records goldens (recordGoldensEnv=1).
func recordingGoldens() bool {
	return os.Getenv(recordGoldensEnv) == "1"
}

// goldenCommit is the spelling of a commit a recording names: a git commit id, whole or
// abbreviated, as `git rev-parse` prints it.
var goldenCommit = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// goldenRecordBase is the commit a recording is made at (recordBaseEnv), failing t when the run
// names none or names no commit id.
func goldenRecordBase(t *testing.T) string {
	t.Helper()
	base := os.Getenv(recordBaseEnv)
	if !goldenCommit.MatchString(base) {
		t.Fatalf("%s=%q: a recording names the commit it is made at, the id `git rev-parse` prints for it", recordBaseEnv, base)
	}
	return base
}

// goldenRecordCommand is the command that records both goldens of dispatch://INFRA-7342, run from
// the repository's root, each naming base as the commit whose server answered it: the
// collaborators parity golden, which TestRecordTheCollaboratorsParityGoldens records, and the
// agents list golden, which TestTheAgentsListAnswersTheSameBytes records. Neither recorder is at
// the base 5da5c22c, and the parity recorder is deleted once its golden is committed, so the
// goldens are recorded with this command, base 5da5c22c, at goldenRecorderCommit. The run needs a
// test database (DISPATCH_TEST_DATABASE_URL), as every test of this package does.
func goldenRecordCommand(base string) string {
	return "cd packages/envoy && " + recordGoldensEnv + "=1 " + recordBaseEnv + "=" + base +
		" go test -count=1 -v -run '^(TestRecordTheCollaboratorsParityGoldens|TestTheAgentsListAnswersTheSameBytes)$' ./internal/dispatch/api/"
}

// goldenRecorderCommit is the commit the goldens are recorded at (goldenRecordCommand): the base
// of dispatch://INFRA-7342, 5da5c22c, plus the two recorders. It is an ancestor of the pull
// request's head, so after the squash merge `git fetch origin pull/6804/head` reaches it.
const goldenRecorderCommit = "6d15ed3e7f87"

// writeGolden writes golden to path as JSON: two spaces of indent, each map's keys in order, no
// character escaped that JSON does not need escaped, and a newline at the end, so two recordings
// of the same bodies are the same bytes.
func writeGolden(t *testing.T, path string, golden any) {
	t.Helper()
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(golden); err != nil {
		t.Fatalf("encode %s: %v", path, err)
	}
	if err := os.WriteFile(path, encoded.Bytes(), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	t.Logf("wrote %s", path)
}

// readGolden decodes the golden at path into golden, failing t when there is none: a golden is
// recorded at goldenRecorderCommit (goldenRecordCommand) and committed, so a missing one is a test
// that cannot compare anything.
func readGolden(t *testing.T, path string, golden any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("%s is missing: it is recorded at commit %s, the base plus the recorders (`git fetch origin pull/6804/head` reaches it), with %s, and committed",
			path, goldenRecorderCommit, goldenRecordCommand("5da5c22c384523dc03c95239debba563dee69f17"))
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if err := json.Unmarshal(raw, golden); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
}

// readGoldenBodies reads each target of targets through handler as alice, failing t unless it
// answers 200, and answers each body byte for byte under its key, the route a golden names it by.
func readGoldenBodies(t *testing.T, handler http.Handler, targets map[string]string) map[string]string {
	t.Helper()
	bodies := make(map[string]string, len(targets))
	for route, target := range targets {
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		bodies[route] = response.Body.String()
	}
	return bodies
}

// bodyDifference says how the body got differs from the body want, both JSON: the first line
// where the two part once each is indented, and then both, indented, so a reader sees which key
// moved.
func bodyDifference(got, want string) string {
	gotText, wantText := indentedJSONBody(got), indentedJSONBody(want)
	gotLines, wantLines := strings.Split(gotText, "\n"), strings.Split(wantText, "\n")
	line := 0
	for line < len(gotLines) && line < len(wantLines) && gotLines[line] == wantLines[line] {
		line++
	}
	lineOf := func(lines []string) string {
		if line < len(lines) {
			return strconv.Quote(lines[line])
		}
		return "the end of the body"
	}
	parting := fmt.Sprintf("they part at indented line %d: got %s, want %s", line+1, lineOf(gotLines), lineOf(wantLines))
	if gotText == wantText {
		parting = "they hold the same JSON, spaced or ended differently"
	}
	return parting + "\ngot:\n" + gotText + "\nwant:\n" + wantText
}

// indentedJSONBody is body indented two spaces a level, or body itself where it is not JSON.
func indentedJSONBody(body string) string {
	var indented bytes.Buffer
	if err := json.Indent(&indented, []byte(body), "", "  "); err != nil {
		return body
	}
	return indented.String()
}

// agentsListGoldenPath is the golden of the agents list: the exact bodies GET /api/v1/agents and GET
// /api/v2/agents answered at the base commit of dispatch://INFRA-7342 over agentsListSessions.
const agentsListGoldenPath = "testdata/agents_list.json"

// agentsListGolden is agentsListGoldenPath: the base commit the bodies were recorded at, the
// command that recorded them, and each route's body.
type agentsListGolden struct {
	BaseCommit string            `json:"base_commit"`
	RecordedBy string            `json:"recorded_by"`
	Bodies     map[string]string `json:"bodies"`
}

// agentsListSeen is the moment the stand-in listener's sessions were last seen: a whole second of
// UTC, as milliseconds since the epoch on the wire.
var agentsListSeen = time.Date(2026, time.October, 26, 12, 0, 0, 0, time.UTC)

// agentsListSessions is the session list the stand-in listener answers GET /v1/sessions with:
// ses-full names every key of listenerwire.SessionInfo, its whole tmux place included; ses-no-pane
// sits in no pane, names no host and no capabilities, and ties ses-full's last_seen, so the list's
// order falls to the session id; ses-stalled is unresponsive, last seen two minutes earlier, in a
// pane whose layout the client dropped.
var agentsListSessions = []listenerwire.SessionInfo{
	{
		SessionID: "ses-full",
		State:     envoy.StateLive,
		MachineID: "listener-a",
		Host:      "host-a",
		TmuxPlace: &listenerwire.TmuxPlace{
			Socket: "/tmp/tmux-1000/default", ServerPID: "4242", SessionName: "legion", WindowID: "@7", WindowIndex: 3,
			WindowName: "test-1", PaneID: "%12", PaneIndex: 1, Layout: "a1b2,180x44,0,0,7", Zoomed: true,
		},
		Dir:              "/work/test-1",
		Title:            "Legion implementer · TEST-1",
		Capabilities:     []string{"aside", "btw"},
		SelfSubscribed:   true,
		Topics:           []string{"notifications.dispatch.issue.TEST-1.>"},
		Roles:            []string{"legion-test-test-1-implementer"},
		UpdatedAt:        agentsListSeen.UnixMilli(),
		LastSeen:         agentsListSeen.UnixMilli(),
		Plugin:           "omp",
		PluginVersion:    "1.4.0",
		Delivery:         "consumer",
		ClientInstanceID: "instance-full",
	},
	{
		SessionID: "ses-no-pane",
		State:     envoy.StateLive,
		MachineID: "listener-b",
		Dir:       "/work/no-pane",
		Title:     "Kubernetes worker",
		Topics:    []string{},
		Roles:     []string{},
		UpdatedAt: agentsListSeen.UnixMilli(),
		LastSeen:  agentsListSeen.UnixMilli(),
		Delivery:  "consumer",
	},
	{
		SessionID: "ses-stalled",
		State:     envoy.StateUnresponsive,
		MachineID: "listener-a",
		Host:      "host-c",
		TmuxPlace: &listenerwire.TmuxPlace{
			Socket: "/tmp/tmux-1000/default", ServerPID: "4242", SessionName: "legion", WindowID: "@9", WindowIndex: 4,
			WindowName: "stalled", PaneID: "%20", PaneIndex: 0,
		},
		Dir:          "/work/stalled",
		Title:        "Legion reviewer · TEST-1",
		Capabilities: []string{"btw"},
		Topics:       []string{},
		Roles:        []string{"legion-test-test-1-reviewer"},
		UpdatedAt:    agentsListSeen.Add(-2 * time.Minute).UnixMilli(),
		LastSeen:     agentsListSeen.Add(-2 * time.Minute).UnixMilli(),
		Plugin:       "claude",
	},
}

// jsonKeyPaths is every key a value of typ marshals under, each as its path from the top: typ's
// JSON fields (liveJSONFields), and for a field that holds a struct or a pointer to one, that
// struct's keys under the field's name and a dot.
func jsonKeyPaths(typ reflect.Type, prefix string) []string {
	var paths []string
	for _, field := range liveJSONFields(typ) {
		paths = append(paths, prefix+field.name)
		held := field.typ
		if held.Kind() == reflect.Pointer {
			held = held.Elem()
		}
		if held.Kind() == reflect.Struct && held != reflect.TypeFor[time.Time]() {
			paths = append(paths, jsonKeyPaths(held, prefix+field.name+".")...)
		}
	}
	return paths
}

// servedKeyPaths adds to paths every key value holds, a decoded JSON value, as jsonKeyPaths
// spells them: an object's keys under prefix, and each array member's under the array's own.
func servedKeyPaths(value any, prefix string, paths map[string]bool) {
	switch held := value.(type) {
	case map[string]any:
		for key, member := range held {
			paths[prefix+key] = true
			servedKeyPaths(member, prefix+key+".", paths)
		}
	case []any:
		for _, member := range held {
			servedKeyPaths(member, prefix, paths)
		}
	}
}

// TestTheAgentsListAnswersTheSameBytes holds the agents list's bytes, which dispatch://INFRA-7342
// does not change while it moves the collaborators view off the listener's Legion agent registry:
// GET /api/v1/agents and GET /api/v2/agents, read whole, answer exactly the bodies the base commit
// answered (agentsListGoldenPath), over a stand-in listener whose session list is
// agentsListSessions, an open ask of ses-full's on an open issue (open_asks) and an event of
// ses-stalled's at a fixed time (last_activity).
//
// The list carries every key of listenerwire.SessionInfo on at least one row, the tmux place's
// with it: a walk of the struct's json tags (jsonKeyPaths) fails the test on a key no row serves,
// so a key the list leaves out is one a later change of the wire type adds, and this list must
// add. It also holds a row in no pane and an unresponsive row.
//
// With DISPATCH_RECORD_GOLDENS=1 the test records the golden instead, at the commit
// DISPATCH_RECORD_BASE names (goldenRecordCommand); otherwise a missing golden fails it.
func TestTheAgentsListAnswersTheSameBytes(t *testing.T) {
	t.Parallel()
	served, err := json.Marshal(agentsListSessions)
	if err != nil {
		t.Fatalf("encode the stand-in's session list: %v", err)
	}
	var decoded any
	if err := json.Unmarshal(served, &decoded); err != nil {
		t.Fatalf("decode the stand-in's session list: %v", err)
	}
	servedPaths := map[string]bool{}
	servedKeyPaths(decoded, "", servedPaths)
	for _, path := range jsonKeyPaths(reflect.TypeFor[listenerwire.SessionInfo](), "") {
		if !servedPaths[path] {
			t.Errorf("no row of agentsListSessions serves %s, a key of listenerwire.SessionInfo: give one row a value for it", path)
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			t.Errorf("the listener was asked %s %s, and the agents list asks it for its session list alone", r.Method, r.URL.String())
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(served)
	}))
	t.Cleanup(listener.Close)
	handler, database, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL})
	ctx := context.Background()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('TEST', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('TEST-1', 'TEST', 1, 'Agents list', 'todo', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into asks (issue_key, author, question, state)
			values ('TEST-1', '{"kind":"session","id":"ses-full"}', 'Ship it?', 'open')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the agents list: %v", err)
		}
	}
	activity := time.Date(2026, time.October, 26, 11, 0, 0, 0, time.UTC)
	insertEventAt(t, database, "TEST-1", "message.created", model.Actor{Kind: "session", ID: "ses-stalled"}, struct{}{}, activity)

	bodies := readGoldenBodies(t, handler, map[string]string{
		"GET /api/v1/agents": "/api/v1/agents",
		"GET /api/v2/agents": "/api/v2/agents?limit=" + strconv.Itoa(maxListLimit),
	})

	if recordingGoldens() {
		var rows []struct {
			SessionID    string  `json:"session_id"`
			OpenAsks     int     `json:"open_asks"`
			LastActivity *string `json:"last_activity"`
		}
		if err := json.Unmarshal([]byte(bodies["GET /api/v1/agents"]), &rows); err != nil {
			t.Fatalf("decode GET /api/v1/agents: %v", err)
		}
		ids := make([]string, len(rows))
		for index, row := range rows {
			ids[index] = row.SessionID
		}
		if !slices.Equal(ids, []string{"ses-full", "ses-no-pane", "ses-stalled"}) ||
			rows[0].OpenAsks != 1 || rows[2].LastActivity == nil || *rows[2].LastActivity != activity.Format(time.RFC3339) {
			t.Fatalf("the base answered %s; want ses-full, ses-no-pane and ses-stalled, ses-full with its open ask and ses-stalled with its event's time, before it is recorded",
				bodies["GET /api/v1/agents"])
		}
		base := goldenRecordBase(t)
		writeGolden(t, agentsListGoldenPath, agentsListGolden{BaseCommit: base, RecordedBy: goldenRecordCommand(base), Bodies: bodies})
		return
	}

	var golden agentsListGolden
	readGolden(t, agentsListGoldenPath, &golden)
	for _, route := range []string{"GET /api/v1/agents", "GET /api/v2/agents"} {
		want, recorded := golden.Bodies[route]
		if !recorded {
			t.Errorf("%s holds no body of %s", agentsListGoldenPath, route)
			continue
		}
		if bodies[route] != want {
			t.Errorf("%s answered other bytes than at %s (recorded with %s): %s", route, golden.BaseCommit, golden.RecordedBy, bodyDifference(bodies[route], want))
		}
	}
}
