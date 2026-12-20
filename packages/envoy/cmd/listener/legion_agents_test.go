package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// legionListener is a listener's /v1 mux over a session registry and the Legion agent registry on
// one NATS account: the stores the /v1/legion/agents routes read.
type legionListener struct {
	deps *listenerDeps
	mux  http.Handler
}

// newLegionAgentRegistry serves store, a registry whose bucket is open: the registry a test's
// listener holds, where the listener itself opens its own (openLegionAgentRegistry).
func newLegionAgentRegistry(store *legionagents.Store) *legionAgentRegistry {
	r := &legionAgentRegistry{}
	r.state.Store(&legionAgentState{store: store})
	return r
}

// newLegionListener is the listener the /v1/legion/agents routes are tested on, built on client,
// whose connection it marks as a fixture's (bustest.Fixture) so its session registry creates its
// bucket.
func newLegionListener(t *testing.T, client *bus.Client) *legionListener {
	t.Helper()
	sessions, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(client.Conn), session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	if err := sessions.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("warm the session cache: %v", err)
	}
	agents, err := legionagents.Open(t.Context(), client.Conn, legionagents.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	deps := holdRouteBounds(&listenerDeps{client: client, sessions: sessions, legionAgents: newLegionAgentRegistry(agents)})
	mux := http.NewServeMux()
	registerV1Routes(mux, deps, "test-machine", logging.New("test"))
	return &legionListener{deps: deps, mux: mux}
}

func (l *legionListener) do(t testing.TB, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	l.mux.ServeHTTP(recorder, httptest.NewRequestWithContext(testwait.Context(t), method, target, strings.NewReader(body)))
	return recorder
}

// want asserts a request's status and returns its body.
func (l *legionListener) want(t testing.TB, status int, method, target, body string) string {
	t.Helper()
	recorder := l.do(t, method, target, body)
	if recorder.Code != status {
		t.Fatalf("%s %s = %d %s, want %d", method, target, recorder.Code, recorder.Body.String(), status)
	}
	return recorder.Body.String()
}

// legionEntry is a valid registry entry's JSON: session id on issue's role under the Legion
// project token infra, started at started.
func legionEntry(id, issue, role, started string) string {
	return fmt.Sprintf(`{"session_id":%q,"legion_project":"infra","issue":%q,"role":%q,"role_token":%q,"title":%q,"harness":"omp","started_at":%q}`,
		id, issue, role, "legion-infra-"+strings.ToLower(issue)+"-"+role, "Legion "+role+" · "+issue, started)
}

// legionAnswer is one entry as a read answers it.
type legionAnswer struct {
	SessionID     string  `json:"session_id"`
	LegionProject string  `json:"legion_project"`
	Issue         string  `json:"issue"`
	Role          string  `json:"role"`
	RoleToken     string  `json:"role_token"`
	Title         string  `json:"title"`
	Harness       string  `json:"harness"`
	StartedAt     string  `json:"started_at"`
	RecordedAt    string  `json:"recorded_at"`
	Live          bool    `json:"live"`
	Answering     bool    `json:"answering"`
	ReplacedBy    *string `json:"replaced_by"`
	ReplacedAt    *string `json:"replaced_at"`
}

func decodeLegion[T any](t *testing.T, body string) T {
	t.Helper()
	var value T
	if err := json.Unmarshal([]byte(body), &value); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return value
}

func legionIDs(t *testing.T, body string) []string {
	t.Helper()
	list := decodeLegion[struct{ Entries []legionAnswer }](t, body)
	ids := make([]string, len(list.Entries))
	for i, entry := range list.Entries {
		ids[i] = entry.SessionID
	}
	return ids
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// One entry written through PUT /v1/legion/agents/sessions/<id> is answered whole by each read,
// with live following the session registry as it stands at the read.
func TestLegionAgentRoutesRoundTripAnEntry(t *testing.T) {
	t.Parallel()
	l := newLegionListener(t, setupPublishTestClient(t))
	stored := decodeLegion[legionAnswer](t, l.want(t, http.StatusOK, http.MethodPut, "/v1/legion/agents/sessions/ses-tester",
		legionEntry("ses-tester", "INFRA-448", "tester", "2026-10-26T03:15:00Z")))
	if stored.RoleToken != "legion-infra-infra-448-tester" || stored.RecordedAt == "" || stored.Title != "Legion tester · INFRA-448" {
		t.Fatalf("stored = %#v", stored)
	}

	got := decodeLegion[legionAnswer](t, l.want(t, http.StatusOK, http.MethodGet, "/v1/legion/agents/sessions/ses-tester", ""))
	if got.Live || got.ReplacedBy != nil || got.ReplacedAt != nil || got.RecordedAt != stored.RecordedAt || got.Harness != "omp" {
		t.Fatalf("an unregistered session answered %#v, want not live and not replaced", got)
	}
	if err := l.deps.sessions.Put("ses-tester", session.SessionEntry{Port: 1, MachineID: "test-machine"}); err != nil {
		t.Fatalf("register ses-tester: %v", err)
	}
	if got := decodeLegion[legionAnswer](t, l.want(t, http.StatusOK, http.MethodGet, "/v1/legion/agents/sessions/ses-tester", "")); !got.Live {
		t.Fatalf("a registered session answered %#v, want live", got)
	}
	byRole := decodeLegion[struct{ Entries []legionAnswer }](t, l.want(t, http.StatusOK, http.MethodGet, "/v1/legion/agents/roles/legion-infra-infra-448-tester", ""))
	if len(byRole.Entries) != 1 || !byRole.Entries[0].Live || byRole.Entries[0].SessionID != "ses-tester" {
		t.Fatalf("by role token = %#v", byRole)
	}
	byIssue := decodeLegion[struct{ Entries []legionAnswer }](t, l.want(t, http.StatusOK, http.MethodGet, "/v1/legion/agents?issue=INFRA-448", ""))
	if len(byIssue.Entries) != 1 || byIssue.Entries[0] != byRole.Entries[0] {
		t.Fatalf("by issue = %#v, want %#v", byIssue, byRole)
	}
}

// A batch is recorded in order, and each listing filters its issue or role token, orders an issue
// by role then newest first, and derives who replaced whom within a role token.
func TestLegionAgentBatchRouteRecordsEveryEntry(t *testing.T) {
	t.Parallel()
	l := newLegionListener(t, setupPublishTestClient(t))
	body := `{"entries":[` + strings.Join([]string{
		legionEntry("ses-old-reviewer", "INFRA-448", "reviewer", "2026-10-26T01:00:00Z"),
		legionEntry("ses-new-reviewer", "INFRA-448", "reviewer", "2026-10-26T02:00:00Z"),
		legionEntry("ses-impl", "INFRA-448", "implementer", "2026-10-26T00:30:00Z"),
		legionEntry("ses-other", "INFRA-449", "reviewer", "2026-10-26T03:00:00Z"),
	}, ",") + `]}`
	stored := legionIDs(t, l.want(t, http.StatusOK, http.MethodPut, "/v1/legion/agents", body))
	if !slices.Equal(stored, []string{"ses-old-reviewer", "ses-new-reviewer", "ses-impl", "ses-other"}) {
		t.Fatalf("stored %v, want the batch in order", stored)
	}
	if got := legionIDs(t, l.want(t, http.StatusOK, http.MethodGet, "/v1/legion/agents?issue=INFRA-448", "")); !slices.Equal(got, []string{"ses-impl", "ses-new-reviewer", "ses-old-reviewer"}) {
		t.Fatalf("by issue = %v, want the implementer, then the reviewers newest first", got)
	}
	byRole := decodeLegion[struct{ Entries []legionAnswer }](t, l.want(t, http.StatusOK, http.MethodGet, "/v1/legion/agents/roles/legion-infra-infra-448-reviewer", ""))
	if len(byRole.Entries) != 2 || byRole.Entries[0].SessionID != "ses-new-reviewer" || byRole.Entries[0].ReplacedBy != nil {
		t.Fatalf("by role token = %#v, want the current reviewer first, not replaced", byRole)
	}
	if old := byRole.Entries[1]; old.SessionID != "ses-old-reviewer" || deref(old.ReplacedBy) != "ses-new-reviewer" || deref(old.ReplacedAt) != "2026-10-26T02:00:00Z" {
		t.Fatalf("the old reviewer answered %#v, want replaced by ses-new-reviewer at its start", old)
	}
	old := decodeLegion[legionAnswer](t, l.want(t, http.StatusOK, http.MethodGet, "/v1/legion/agents/sessions/ses-old-reviewer", ""))
	if deref(old.ReplacedBy) != "ses-new-reviewer" || deref(old.ReplacedAt) != "2026-10-26T02:00:00Z" {
		t.Fatalf("GET the old reviewer = %#v, want it replaced", old)
	}
	if got := legionIDs(t, l.want(t, http.StatusOK, http.MethodGet, "/v1/legion/agents/roles/legion-infra-infra-449-reviewer", "")); !slices.Equal(got, []string{"ses-other"}) {
		t.Fatalf("INFRA-449's reviewers = %v", got)
	}
}

// An absence is answered as one: an unknown session is a 404 naming it, and a listing with nothing
// in it is an empty list, a role's beside its project's answering flag, false here, since infra has
// stated none.
func TestLegionAgentRoutesAnswerAnAbsence(t *testing.T) {
	t.Parallel()
	l := newLegionListener(t, setupPublishTestClient(t))
	l.want(t, http.StatusOK, http.MethodPut, "/v1/legion/agents/sessions/ses-tester", legionEntry("ses-tester", "INFRA-448", "tester", "2026-10-26T03:15:00Z"))
	if got := l.want(t, http.StatusNotFound, http.MethodGet, "/v1/legion/agents/sessions/ses-unknown", ""); strings.TrimSpace(got) != `{"error":"unknown legion agent ses-unknown"}` {
		t.Fatalf("404 body = %s", got)
	}
	for target, want := range map[string]string{
		"/v1/legion/agents/roles/legion-infra-infra-448-reviewer": `{"entries":[],"answering":false}`,
		"/v1/legion/agents?issue=INFRA-1":                         `{"entries":[]}`,
	} {
		if got := l.want(t, http.StatusOK, http.MethodGet, target, ""); strings.TrimSpace(got) != want {
			t.Fatalf("GET %s = %s, want %s", target, got, want)
		}
	}
	if got := l.want(t, http.StatusOK, http.MethodPut, "/v1/legion/agents", `{"entries":[]}`); strings.TrimSpace(got) != `{"entries":[]}` {
		t.Fatalf("an empty batch answered %s", got)
	}
}

// Each request the registry refuses is a 400 (a 413 past a bound, a 405 for a method no route
// takes) and writes nothing.
func TestLegionAgentRoutesRefuseWhatTheRegistryDoesNotTake(t *testing.T) {
	t.Parallel()
	l := newLegionListener(t, setupPublishTestClient(t))
	good := legionEntry("ses-good", "INFRA-448", "tester", "2026-10-26T03:15:00Z")
	badRole := strings.Replace(legionEntry("ses-bad", "INFRA-448", "tester", "2026-10-26T03:15:00Z"), `"role":"tester"`, `"role":"controller"`, 1)
	wrongProject := strings.Replace(good, `"legion_project":"infra"`, `"legion_project":"sjawharlegion"`, 1)
	many := make([]string, legionagents.MaxBatch+1)
	for i := range many {
		many[i] = legionEntry("ses-"+strconv.Itoa(i), "INFRA-448", "tester", "2026-10-26T03:15:00Z")
	}
	for _, tc := range []struct {
		name, method, target, body string
		status                     int
		says                       string
	}{
		{"a session id with a dot", http.MethodGet, "/v1/legion/agents/sessions/ses.bad", "", http.StatusBadRequest, "session_id"},
		{"a session id outside the key alphabet", http.MethodGet, "/v1/legion/agents/sessions/ses:bad", "", http.StatusBadRequest, "session_id"},
		{"no session id", http.MethodGet, "/v1/legion/agents/sessions/", "", http.StatusBadRequest, "session_id is required"},
		{"a token that is not a role's", http.MethodGet, "/v1/legion/agents/roles/legion-infra-controller", "", http.StatusBadRequest, "role_token"},
		{"no token", http.MethodGet, "/v1/legion/agents/roles/", "", http.StatusBadRequest, "role_token is required"},
		{"no issue", http.MethodGet, "/v1/legion/agents", "", http.StatusBadRequest, "issue is required"},
		{"a lower-case issue", http.MethodGet, "/v1/legion/agents?issue=infra-448", "", http.StatusBadRequest, "issue"},
		{"an issue with a wildcard", http.MethodGet, "/v1/legion/agents?issue=INFRA-448.%3E", "", http.StatusBadRequest, "issue"},
		{"a path naming another session", http.MethodPut, "/v1/legion/agents/sessions/ses-other", good, http.StatusBadRequest, `is not the path's`},
		{"a path id the registry refuses", http.MethodPut, "/v1/legion/agents/sessions/ses.bad", good, http.StatusBadRequest, "session_id"},
		{"the controller's role, which no issue holds", http.MethodPut, "/v1/legion/agents/sessions/ses-bad", badRole, http.StatusBadRequest, "role"},
		{"a token built from another project", http.MethodPut, "/v1/legion/agents/sessions/ses-good", wrongProject, http.StatusBadRequest, "role_token"},
		{"a body that is not JSON", http.MethodPut, "/v1/legion/agents/sessions/ses-good", "{", http.StatusBadRequest, "invalid json"},
		{"a batch with a bad member", http.MethodPut, "/v1/legion/agents", `{"entries":[` + good + `,` + badRole + `]}`, http.StatusBadRequest, "entries[1]"},
		{"a batch without entries", http.MethodPut, "/v1/legion/agents", `{}`, http.StatusBadRequest, "entries is required"},
		{"a batch past its bound", http.MethodPut, "/v1/legion/agents", `{"entries":[` + strings.Join(many, ",") + `]}`, http.StatusRequestEntityTooLarge, "at most 256"},
		{"a body past the /v1 body limit", http.MethodPut, "/v1/legion/agents", `{"entries":[],"pad":"` + strings.Repeat("x", apiBodyLimit) + `"}`, http.StatusRequestEntityTooLarge, apiBodyTooLarge},
		{"a role token read by PUT", http.MethodPut, "/v1/legion/agents/roles/legion-infra-infra-448-tester", good, http.StatusMethodNotAllowed, "method not allowed"},
		{"a delete", http.MethodDelete, "/v1/legion/agents/sessions/ses-good", "", http.StatusMethodNotAllowed, "method not allowed"},
	} {
		got := l.want(t, tc.status, tc.method, tc.target, tc.body)
		if !strings.Contains(got, tc.says) {
			t.Fatalf("%s: body %.300s, want it to say %s", tc.name, got, tc.says)
		}
	}
	if got := l.want(t, http.StatusOK, http.MethodGet, "/v1/legion/agents?issue=INFRA-448", ""); strings.TrimSpace(got) != `{"entries":[]}` {
		t.Fatalf("after every refusal INFRA-448 lists %s, want nothing written", got)
	}
}

// A session belongs to one issue and role for good: a write moving it, alone or in a batch, is a
// 409 naming what it is recorded for, and nothing changes.
func TestLegionAgentRoutesRefuseMovingASession(t *testing.T) {
	t.Parallel()
	l := newLegionListener(t, setupPublishTestClient(t))
	l.want(t, http.StatusOK, http.MethodPut, "/v1/legion/agents/sessions/ses-tester", legionEntry("ses-tester", "INFRA-448", "tester", "2026-10-26T03:15:00Z"))
	got := l.want(t, http.StatusConflict, http.MethodPut, "/v1/legion/agents/sessions/ses-tester", legionEntry("ses-tester", "INFRA-449", "tester", "2026-10-26T03:15:00Z"))
	if strings.TrimSpace(got) != `{"error":"legion agent ses-tester is recorded for INFRA-448 tester"}` {
		t.Fatalf("409 body = %s", got)
	}
	got = l.want(t, http.StatusConflict, http.MethodPut, "/v1/legion/agents", `{"entries":[`+
		legionEntry("ses-reviewer", "INFRA-448", "reviewer", "2026-10-26T04:00:00Z")+`,`+
		legionEntry("ses-tester", "INFRA-448", "reviewer", "2026-10-26T03:15:00Z")+`]}`)
	if !strings.Contains(got, "entries[1]: legion agent ses-tester is recorded for INFRA-448 tester") {
		t.Fatalf("batch 409 body = %s", got)
	}
	if ids := legionIDs(t, l.want(t, http.StatusOK, http.MethodGet, "/v1/legion/agents?issue=INFRA-448", "")); !slices.Equal(ids, []string{"ses-tester"}) {
		t.Fatalf("after the refusals INFRA-448 lists %v, want the tester alone", ids)
	}
	if ids := legionIDs(t, l.want(t, http.StatusOK, http.MethodGet, "/v1/legion/agents?issue=INFRA-449", "")); len(ids) != 0 {
		t.Fatalf("the refused move listed %v under INFRA-449", ids)
	}
}

// The project.<legion_project> key is the daemon's own (INFRA-204), and no read answers it as an
// entry.
func TestLegionAgentRoutesIgnoreAProjectKey(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	l := newLegionListener(t, client)
	l.want(t, http.StatusOK, http.MethodPut, "/v1/legion/agents/sessions/ses-tester", legionEntry("ses-tester", "INFRA-448", "tester", "2026-10-26T03:15:00Z"))
	kv, err := client.JS().KeyValue(bus.LegionAgentBucket)
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	if _, err := kv.Put("project.infra", []byte(`{"answering":true,"updated_at":"2026-10-26T04:00:00Z"}`)); err != nil {
		t.Fatalf("put the project key: %v", err)
	}
	for _, target := range []string{"/v1/legion/agents?issue=INFRA-448", "/v1/legion/agents/roles/legion-infra-infra-448-tester"} {
		if ids := legionIDs(t, l.want(t, http.StatusOK, http.MethodGet, target, "")); !slices.Equal(ids, []string{"ses-tester"}) {
			t.Fatalf("GET %s = %v, want the tester alone", target, ids)
		}
	}
	l.want(t, http.StatusOK, http.MethodGet, "/v1/legion/agents/sessions/ses-tester", "")
}

// Every read answers each entry's `answering` from its project's answering record as it stands at
// the read, the condition the hand-off reads on the project (answeringAgent): false while the
// project has stated none, then the flag it last stated. A listing whose entries are of two
// projects answers each entry its own project's flag.
func TestLegionAgentReadsAnswerTheirProjectsAnsweringFlag(t *testing.T) {
	t.Parallel()
	l := newLegionListener(t, setupPublishTestClient(t))
	other := strings.NewReplacer(`"legion_project":"infra"`, `"legion_project":"other"`, "legion-infra-", "legion-other-").
		Replace(legionEntry("ses-other", "INFRA-448", "reviewer", "2026-10-26T04:00:00Z"))
	l.want(t, http.StatusOK, http.MethodPut, "/v1/legion/agents", `{"entries":[`+
		legionEntry("ses-tester", "INFRA-448", "tester", "2026-10-26T03:15:00Z")+`,`+other+`]}`)
	reads := []string{
		"/v1/legion/agents/sessions/ses-tester", "/v1/legion/agents/sessions/ses-other",
		"/v1/legion/agents/roles/legion-infra-infra-448-tester", "/v1/legion/agents/roles/legion-other-infra-448-reviewer",
		"/v1/legion/agents?issue=INFRA-448",
	}
	answers := func(t *testing.T, state string, want map[string]bool) {
		t.Helper()
		seen := map[string]int{}
		for _, target := range reads {
			body := l.want(t, http.StatusOK, http.MethodGet, target, "")
			entries := decodeLegion[struct{ Entries []legionAnswer }](t, body).Entries
			if strings.Contains(target, "/sessions/") {
				entries = []legionAnswer{decodeLegion[legionAnswer](t, body)}
			}
			for _, entry := range entries {
				seen[entry.SessionID]++
				if entry.Answering != want[entry.SessionID] {
					t.Fatalf("%s: GET %s answered %s answering %t, want %t", state, target, entry.SessionID, entry.Answering, want[entry.SessionID])
				}
			}
		}
		// Each session is answered by its own key, its role token's listing and its issue's.
		if seen["ses-tester"] != 3 || seen["ses-other"] != 3 {
			t.Fatalf("%s: the reads answered %v, want each session three times", state, seen)
		}
	}
	project := func(answering bool) {
		l.want(t, http.StatusOK, http.MethodPut, "/v1/legion/projects/infra",
			fmt.Sprintf(`{"answering":%t,"updated_at":"2026-10-26T05:00:00Z"}`, answering))
	}

	answers(t, "no project record", map[string]bool{"ses-tester": false, "ses-other": false})
	project(true)
	answers(t, "infra answering: true", map[string]bool{"ses-tester": true, "ses-other": false})
	project(false)
	answers(t, "infra answering: false", map[string]bool{"ses-tester": false, "ses-other": false})
}

// The role read answers, beside its entries, the flag its role token's project last stated in its
// answering record (`answering`), an empty list's included, so a reader learns whether a daemon
// answers for a role the registry holds no entry for: false while the project has stated none,
// then the flag it last stated, written out either way. Its control is a role token of another
// project, which reads that project's flag rather than infra's: the flag is the token's own
// project's, whichever entries the read holds.
func TestTheRoleReadAnswersItsProjectsAnsweringFlagWithOrWithoutAnEntry(t *testing.T) {
	t.Parallel()
	l := newLegionListener(t, setupPublishTestClient(t))
	l.want(t, http.StatusOK, http.MethodPut, "/v1/legion/agents/sessions/ses-tester", legionEntry("ses-tester", "INFRA-448", "tester", "2026-10-26T03:15:00Z"))
	// Each role token read, and how many entries its read holds.
	reads := map[string]int{
		"legion-infra-infra-448-tester":   1,
		"legion-infra-infra-448-reviewer": 0,
		"legion-other-infra-448-reviewer": 0,
	}
	answers := func(t *testing.T, state string, want map[string]bool) {
		t.Helper()
		for role, entries := range reads {
			body := l.want(t, http.StatusOK, http.MethodGet, "/v1/legion/agents/roles/"+role, "")
			read := decodeLegion[struct {
				Entries   []legionAnswer `json:"entries"`
				Answering *bool          `json:"answering"`
			}](t, body)
			if len(read.Entries) != entries || read.Answering == nil || *read.Answering != want[role] {
				t.Fatalf("%s: GET the role read of %s = %s, want %d entries and answering %t written out", state, role, body, entries, want[role])
			}
		}
	}
	project := func(answering bool) {
		l.want(t, http.StatusOK, http.MethodPut, "/v1/legion/projects/infra",
			fmt.Sprintf(`{"answering":%t,"updated_at":"2026-10-26T05:00:00Z"}`, answering))
	}

	none := map[string]bool{"legion-infra-infra-448-tester": false, "legion-infra-infra-448-reviewer": false, "legion-other-infra-448-reviewer": false}
	answers(t, "no project record", none)
	project(true)
	answers(t, "infra answering: true", map[string]bool{"legion-infra-infra-448-tester": true, "legion-infra-infra-448-reviewer": true, "legion-other-infra-448-reviewer": false})
	project(false)
	answers(t, "infra answering: false", none)
}

// The registry is the bucket's: a listener started again over a restarted NATS answers what the
// one before it recorded, and a read the bucket cannot answer is a 503, never an absence.
func TestLegionAgentsSurviveAListenerRestart(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	connect := func() *bus.Client {
		client, err := bus.Connect([]string{uri}, bus.WithReplicas(1))
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		return client
	}
	client := connect()
	before := newLegionListener(t, client)
	stored := before.want(t, http.StatusOK, http.MethodPut, "/v1/legion/agents/sessions/ses-tester", legionEntry("ses-tester", "INFRA-448", "tester", "2026-10-26T03:15:00Z"))

	server.Stop(t)
	// A read sent before the client sees the stop goes out on the dead link and waits out
	// legionagents.ReadTimeout for the same 503.
	testwait.Until(t, "the client to see the stopped server", func() (string, bool) {
		status := client.Conn.Status()
		return status.String(), status != natsgo.CONNECTED
	})
	recorder := before.do(t, http.MethodGet, "/v1/legion/agents/sessions/ses-tester", "")
	if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" {
		t.Fatalf("a read with NATS down = %d %s, want a 503 to retry", recorder.Code, recorder.Body.String())
	}
	recorder = before.do(t, http.MethodPut, "/v1/legion/agents", `{"entries":[`+legionEntry("ses-other", "INFRA-448", "reviewer", "2026-10-26T04:00:00Z")+`]}`)
	if failure := decodeLegion[legionAgentBatchFailure](t, recorder.Body.String()); recorder.Code != http.StatusServiceUnavailable || failure.Written != 0 || !strings.Contains(failure.Error, "wrote 0 of 1") {
		t.Fatalf("a batch with NATS down = %d %s, want a 503 naming none written", recorder.Code, recorder.Body.String())
	}
	server.Start(t)

	after := newLegionListener(t, connect())
	got := decodeLegion[legionAnswer](t, after.want(t, http.StatusOK, http.MethodGet, "/v1/legion/agents/sessions/ses-tester", ""))
	if want := decodeLegion[legionAnswer](t, stored); got != want {
		t.Fatalf("after the restart = %#v, want %#v", got, want)
	}
	if ids := legionIDs(t, after.want(t, http.StatusOK, http.MethodGet, "/v1/legion/agents?issue=INFRA-448", "")); !slices.Equal(ids, []string{"ses-tester"}) {
		t.Fatalf("after the restart INFRA-448 lists %v", ids)
	}
}

// A batch that failed after its checks answers how many entries it wrote, whatever its status: a
// key NATS refuses is the caller's 4xx, as the single PUT answers it, never a 503 a caller retries
// without end; a session another write claimed is a 409; and only a write the bucket did not answer
// is a 503 to retry.
func TestABatchFailureAnswersItsOwnStatusWithWhatItWrote(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		cause  error
		status int
		retry  string
	}{
		{"a key NATS refuses", fmt.Errorf("write legion agent key role.x: %w", bus.ErrInvalidSubject), http.StatusBadRequest, ""},
		{"a key too long", fmt.Errorf("write legion agent key role.x: %w", bus.ErrTooLarge), http.StatusRequestEntityTooLarge, ""},
		{"a session another write claimed", &legionagents.ConflictError{SessionID: "ses-raced", Issue: "INFRA-448", Role: "tester"}, http.StatusConflict, ""},
		{"a write the bucket did not answer", errors.New("nats: timeout"), http.StatusServiceUnavailable, "1"},
	} {
		recorder := httptest.NewRecorder()
		writeLegionAgentError(recorder, &legionagents.PartialWriteError{Written: 2, Total: 3, Err: &legionagents.BatchError{Index: 2, Err: tc.cause}})
		failure := decodeLegion[legionAgentBatchFailure](t, recorder.Body.String())
		if recorder.Code != tc.status || recorder.Header().Get("Retry-After") != tc.retry {
			t.Fatalf("%s: %d (Retry-After %q) %s, want %d (Retry-After %q)", tc.name, recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String(), tc.status, tc.retry)
		}
		if failure.Written != 2 || !strings.Contains(failure.Error, "wrote 2 of 3 legion agents, then entries[2]: "+tc.cause.Error()) {
			t.Fatalf("%s: body %s, want written 2 and the failed entry's cause", tc.name, recorder.Body.String())
		}
	}
}

// listenerGrant is a NATS configuration whose one user, listener, may subscribe to everything and
// publish to everything but the subjects deny names.
func listenerGrant(deny ...string) string {
	quoted := make([]string, len(deny))
	for i, subject := range deny {
		quoted[i] = strconv.Quote(subject)
	}
	return fmt.Sprintf(`jetstream {}
authorization {
  users = [ { user: listener, password: listener, permissions: { publish: { allow: [">"], deny: [%s] }, subscribe: { allow: [">"] } } } ]
}
`, strings.Join(quoted, ", "))
}

// A listener whose NATS user lacks the grant on the legion_agents bucket, as one deployed before
// that grant is applied, starts and serves every other route, logs one registry ERROR naming the
// bucket however often it retries the open, and answers each registry route 503 naming the failed
// open. The connection logs `envoy nats async error` at WARN once per bucket and request kind,
// until the server answers a request of that kind for that bucket. Once the server applies the
// grant and the listener reconnects, its reconnect hook wakes the retry, which opens the bucket
// and the routes serve.
func TestAListenerWithoutTheRegistryGrantServesAndAnswersItsRoutes503(t *testing.T) {
	t.Parallel()
	bucket := "KV_" + bus.LegionAgentBucket
	server, uri := testnats.StartConfig(t, listenerGrant(
		"$JS.API.STREAM.*."+bucket, "$JS.API.STREAM.*.*."+bucket,
		"$JS.API.CONSUMER.*."+bucket, "$JS.API.CONSUMER.*."+bucket+".>",
		"$JS.API.DIRECT.GET."+bucket+".>", "$KV."+bus.LegionAgentBucket+".>",
	), []string{"-js"}, false)
	uri = asListenerUser(t, uri)
	listener := startListenerProcess(t, promptListenerBinary(t), uri, "no-registry-grant")
	listener.waitHealthy(t)
	ctx := testwait.Context(t)

	if status, answer := callListenerWithinTest(t, ctx, listener.port, http.MethodGet, "/v1/sessions", ""); status != http.StatusOK {
		t.Fatalf("GET /v1/sessions without the registry grant = %d %s, want 200\n%s", status, answer, listener.Output.String())
	}
	entry := legionEntry("ses-tester", "INFRA-448", "tester", "2026-10-26T03:15:00Z")
	routes := []struct{ method, path, body string }{
		{http.MethodGet, "/v1/legion/agents/sessions/ses-tester", ""},
		{http.MethodPut, "/v1/legion/agents/sessions/ses-tester", entry},
		{http.MethodGet, "/v1/legion/agents/roles/legion-infra-infra-448-tester", ""},
		{http.MethodGet, "/v1/legion/agents?issue=INFRA-448", ""},
		{http.MethodPut, "/v1/legion/agents", `{"entries":[` + entry + `]}`},
	}
	for _, route := range routes {
		status, answer := callListenerWithinTest(t, ctx, listener.port, route.method, route.path, route.body)
		if status != http.StatusServiceUnavailable || !strings.Contains(answer, "could not open the legion_agents bucket (a missing grant is the usual cause): ") {
			t.Fatalf("%s %s without the registry grant = %d %s, want a 503 naming the failed open", route.method, route.path, status, answer)
		}
	}
	if count := countRecords(listener, "legion agent registry unavailable: could not open the legion_agents bucket (a missing grant is the usual cause), so the /v1/legion/agents routes answer 503 while every other route serves; the listener retries the open in the background", func(record map[string]any) bool {
		return record["level"] == "ERROR" && record["bucket"] == bus.LegionAgentBucket
	}); count != 1 {
		t.Fatalf("%d ERROR records name the failed open, want 1:\n%s", count, listener.Output.String())
	}

	server.Restart(t, listenerGrant())
	testwait.Until(t, "the registry PUT to answer 200 after the grant and reconnect", func() (string, bool) {
		status, answer := callListenerWithinTest(t, ctx, listener.port, http.MethodPut, "/v1/legion/agents/sessions/ses-tester", entry)
		return fmt.Sprintf("%d %s", status, answer), status == http.StatusOK
	})
	status, answer := callListenerWithinTest(t, ctx, listener.port, http.MethodGet, "/v1/legion/agents?issue=INFRA-448", "")
	if ids := legionIDs(t, answer); status != http.StatusOK || !slices.Equal(ids, []string{"ses-tester"}) {
		t.Fatalf("GET INFRA-448's agents after the grant = %d %s, want the tester", status, answer)
	}
}

// unavailableConn is a connection made in a bubble whose every dial fails, so it stays
// reconnecting and sends nothing: a registry in a bubble holds it where the listener holds its
// NATS connection.
func unavailableConn(t testing.TB) *natsgo.Conn {
	t.Helper()
	conn, err := natsgo.Connect(natsgo.DefaultURL, natsgo.InProcessServer(unavailableRefusalBus{}), natsgo.RetryOnFailedConnect(true))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.Close)
	if !conn.IsReconnecting() {
		t.Fatalf("the connection must be reconnecting, got %s", conn.Status())
	}
	return conn
}

// wantUnavailable asserts that registry answers 503, the answer each /v1/legion/agents route gives
// first (serving), and returns its body. A test in a bubble asks the registry rather than a route:
// roles-v-architecture reads the routes' handlers, and every callback they hand shared helpers
// such as bus.Bounded, as reaching that bubble. The routes' own 503 is
// TestAListenerWithoutTheRegistryGrantServesAndAnswersItsRoutes503's.
func wantUnavailable(t testing.TB, registry *legionAgentRegistry) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	if _, ok := registry.serving(recorder); ok || recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("the registry answered %d %s, want it to answer 503", recorder.Code, recorder.Body.String())
	}
	return recorder.Body.String()
}

// wantServing asserts that registry serves want, the store its last successful open returned,
// and writes nothing to the response it is handed: no 503.
func wantServing(t *testing.T, registry *legionAgentRegistry, want *legionagents.Store) {
	t.Helper()
	recorder := httptest.NewRecorder()
	served, ok := registry.serving(recorder)
	if !ok || recorder.Code != http.StatusOK || recorder.Body.Len() != 0 {
		t.Fatalf("the registry answered %d %s, want it to serve and write nothing", recorder.Code, recorder.Body.String())
	}
	if served != want {
		t.Fatalf("the registry serves another store than the one its last successful open returned")
	}
}

// A registry whose first open fails on a listener that holds the grant, a JetStream timeout or a
// slow first create, answers its routes 503 naming the failed open and logs one registry ERROR
// however often its retry fails. A missing grant would also log one `envoy nats async error` at
// WARN per bucket and request kind until the server answers; this test's stub does not. Once an
// open succeeds, with no NATS connection event in between, the registry serves exactly the store
// that open returned, writing no 503, and one INFO says the registry opened. Its connection never
// connects and its store is only the stub's token, so no NATS runs in the bubble; the routes'
// reads and writes over a real store are TestLegionAgentRoutesRoundTripAnEntry's.
func TestALegionAgentRegistryWhoseFirstOpenFailsServesOnceItsRetryOpensIt(t *testing.T) {
	t.Parallel()
	opened := new(legionagents.Store)
	var registry *legionAgentRegistry
	var opens atomic.Int32
	logs := &lockedBuffer{}
	testwait.Bubble(t, func(t testing.TB) {
		fourthOpen := make(chan struct{})
		var failing atomic.Bool
		failing.Store(true)
		registry = startLegionAgentRegistry(unavailableConn(t), logging.NewWithWriter("test", logs), func(context.Context, *natsgo.Conn) (*legionagents.Store, error) {
			if opens.Add(1) == 4 {
				close(fourthOpen)
			}
			if failing.Load() {
				return nil, errors.New("nats: timeout")
			}
			return opened, nil
		}, unwantedMove(t), 10*time.Millisecond, 40*time.Millisecond)
		defer registry.close(context.Background())

		testwait.Receive(t, "the registry to reach its fourth open without a reconnect", fourthOpen)
		body := wantUnavailable(t, registry)
		if !strings.Contains(body, "envoy: the legion agent registry is unavailable: could not open the legion_agents bucket (a missing grant is the usual cause): nats: timeout") {
			t.Fatalf("the 503 = %s, want it to name the failed open", body)
		}

		failing.Store(false)
		testwait.Receive(t, "the registry to open on its own retry and stop retrying", registry.retried)
	})
	wantServing(t, registry, opened)

	count := func(level, msg string) int {
		n := 0
		for line := range strings.SplitSeq(logs.String(), "\n") {
			var record map[string]any
			if json.Unmarshal([]byte(line), &record) == nil && record["level"] == level && record["msg"] == msg {
				n++
			}
		}
		return n
	}
	if n := count("ERROR", "legion agent registry unavailable: could not open the legion_agents bucket (a missing grant is the usual cause), so the /v1/legion/agents routes answer 503 while every other route serves; the listener retries the open in the background"); n != 1 {
		t.Fatalf("%d ERROR records name the failed open over %d opens, want 1:\n%s", n, opens.Load(), logs.String())
	}
	if n := count("INFO", "legion agent registry opened"); n != 1 {
		t.Fatalf("%d INFO records say the registry opened, want 1:\n%s", n, logs.String())
	}
}

// A connection event can land while the retry's open runs. Its hook finds no store to move, wakes
// the retry and counts the event as handled, so the open moves the store it made to the new
// connection itself. When that move fails, the registry does not keep the store on the replaced
// connection: it answers 503 naming the move, opens the bucket again on the latest connection with
// no further event owed, and then serves exactly the store that open returned, writing no 503. The
// retry's next open, on the replaced connection, waits until the test has read the move's 503,
// which that open's own failure would replace. Its connections never connect, its stores are only
// the stub's tokens and its move is a stub that fails on the replaced connection, so no NATS runs
// in the bubble.
func TestALegionAgentRegistryWhoseMoveToANewConnectionFailsOpensAgainOnTheLatest(t *testing.T) {
	t.Parallel()
	latestStore := new(legionagents.Store)
	var registry *legionAgentRegistry
	testwait.Bubble(t, func(t testing.TB) {
		first, closed, latest := unavailableConn(t), unavailableConn(t), unavailableConn(t)
		firstStore := new(legionagents.Store)
		started := make(chan struct{})
		thirdOpen := make(chan struct{})
		released := make(chan struct{})
		release := sync.OnceFunc(func() { close(released) })
		var opens atomic.Int32
		var openedOn atomic.Pointer[natsgo.Conn]
		logs := &lockedBuffer{}
		var moves atomic.Int32
		move := func(store *legionagents.Store, _ context.Context, conn *natsgo.Conn) error {
			moves.Add(1)
			if store != firstStore || conn != closed {
				t.Errorf("the registry moved a store to a connection the test did not replace it with")
			}
			return natsgo.ErrConnectionClosed
		}
		registry = startLegionAgentRegistry(first, logging.NewWithWriter("test", logs), func(ctx context.Context, conn *natsgo.Conn) (*legionagents.Store, error) {
			switch opens.Add(1) {
			case 1:
				// The first open fails, so the retry runs the opens after it.
				return nil, errors.New("nats: timeout")
			case 2:
				// A connection event replaces the connection while this open runs.
				<-started
				if err := registry.reconnect(context.Background(), closed); err != nil {
					t.Errorf("the reconnect hook without a store = %v, want nil", err)
				}
			case 3:
				close(thirdOpen)
				select {
				case <-released:
				case <-ctx.Done():
				}
			}
			openedOn.Store(conn)
			switch conn {
			case first:
				return firstStore, nil
			case latest:
				return latestStore, nil
			default:
				return nil, natsgo.ErrConnectionClosed
			}
		}, move, 10*time.Millisecond, 40*time.Millisecond)
		close(started)
		defer registry.close(context.Background())
		defer release()

		testwait.Receive(t, "the retry to start its open after the failed move", thirdOpen)
		if output := logs.String(); strings.Count(output, "legion agent registry did not move to the new NATS connection") != 1 {
			t.Fatalf("the log holds %d failed moves, want 1:\n%s", strings.Count(output, "legion agent registry did not move to the new NATS connection"), output)
		}
		// Not the store on the replaced connection: the move's own 503, before any later open
		// stores its failure.
		body := wantUnavailable(t, registry)
		if want := "it opened the legion_agents bucket, then could not move it to the new NATS connection: " + natsgo.ErrConnectionClosed.Error(); !strings.Contains(body, want) ||
			strings.Contains(body, "could not open the") {
			t.Fatalf("the 503 = %s, want it to name the failed move, %q", body, want)
		}
		release()

		if err := registry.reconnect(context.Background(), latest); err != nil {
			t.Fatalf("the reconnect hook without a store = %v, want nil", err)
		}
		testwait.Receive(t, "the registry to finish opening on the latest connection", registry.retried)
		if openedOn.Load() != latest {
			t.Fatalf("the registry serves a store opened on another connection, want the latest")
		}
		if n := moves.Load(); n != 1 {
			t.Fatalf("the registry moved a store %d times, want the one move onto the replaced connection", n)
		}
	})
	wantServing(t, registry, latestStore)
}

// The drain runs its hooks in order. The registry's close must return even if an open
// is still blocked, and the retry must end without opening again once that open returns.
func TestClosingALegionAgentRegistryDoesNotWaitForAnOpenUnderWay(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		var opens atomic.Int32
		inOpen := make(chan struct{})
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		registry := startLegionAgentRegistry(nil, logging.NewWithWriter("test", &lockedBuffer{}), func(context.Context, *natsgo.Conn) (*legionagents.Store, error) {
			if opens.Add(1) == 2 {
				close(inOpen)
				<-release
			}
			return nil, errors.New("nats: timeout")
		}, unwantedMove(t), 10*time.Millisecond, 40*time.Millisecond)
		defer registry.stop()
		defer unblock()
		testwait.Receive(t, "the retry to start its second open", inOpen)

		testwait.Returns(t, "registry close to return while its open is still blocked", func() {
			registry.close(context.Background())
		})
		unblock()
		testwait.Receive(t, "the retry to end once its open returns", registry.retried)
		if n := opens.Load(); n != 2 {
			t.Fatalf("the registry opened %d times, want no open after close", n)
		}
	})
}

// unwantedMove is the store move of a registry whose connection no event replaces: it fails the
// test if the registry calls it.
func unwantedMove(t testing.TB) func(*legionagents.Store, context.Context, *natsgo.Conn) error {
	return func(*legionagents.Store, context.Context, *natsgo.Conn) error {
		t.Errorf("the registry moved its store with no connection event")
		return nil
	}
}
