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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
)

func goldenRecordCommand(base string) string {
	return "cd packages/envoy && DISPATCH_RECORD_GOLDENS=1 DISPATCH_RECORD_BASE=" + base +
		" go test -count=1 -v -run '^(TestRecordTheCollaboratorsParityGoldens|TestTheAgentsListAnswersTheSameBytes)$' ./internal/dispatch/api/"
}

const goldenRecorderCommit = "6d15ed3e7f87"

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

func indentedJSONBody(body string) string {
	var indented bytes.Buffer
	if err := json.Indent(&indented, []byte(body), "", "  "); err != nil {
		return body
	}
	return indented.String()
}

const agentsListGoldenPath = "testdata/agents_list.json"

type agentsListGolden struct {
	BaseCommit string            `json:"base_commit"`
	RecordedBy string            `json:"recorded_by"`
	Bodies     map[string]string `json:"bodies"`
}

var agentsListSeen = time.Date(2026, time.October, 26, 12, 0, 0, 0, time.UTC)

var agentsListSessions = []listenerwire.SessionInfo{
	{
		SessionID:    "ses-full",
		State:        envoy.StateLive,
		MachineID:    "listener-a",
		Host:         "host-a",
		MachineLabel: "example-devpods",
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

// TestTheAgentsListAnswersTheSameBytes holds the agents list's bytes, which the collaborators
// view's move off the listener's Legion agent registry does not change: GET /api/v1/agents and GET
// /api/v2/agents, read whole, answer exactly the bodies the base commit answered
// (agentsListGoldenPath), over a stand-in listener whose session list is agentsListSessions, an
// open ask of ses-full's on an open issue (open_asks) and an event of ses-stalled's at a fixed time
// (last_activity).
//
// The list carries every key of listenerwire.SessionInfo on at least one row, the tmux place's
// with it: a walk of the struct's json tags (jsonKeyPaths) fails the test on a key no row serves,
// so a key the list leaves out is one a later change of the wire type adds, and this list must
// add. It also holds a row in no pane and an unresponsive row. A missing golden fails the test.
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
	testcleanup.Add(t, listener.Close)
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
