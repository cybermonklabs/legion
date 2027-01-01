package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unsafe"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionagents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/pace"
)

type legionListener struct {
	deps *listenerDeps
	mux  http.Handler
}

func newLegionAgentRegistry(store *legionagents.Store) *legionAgentRegistry {
	r := &legionAgentRegistry{}
	r.state.Store(&legionAgentState{store: store})
	return r
}

func newLegionListener(t *testing.T, client *bus.Client) *legionListener {
	t.Helper()
	sessions, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(client.Conn), session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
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

func (l *legionListener) want(t testing.TB, status int, method, target, body string) string {
	t.Helper()
	recorder := l.do(t, method, target, body)
	if recorder.Code != status {
		t.Fatalf("%s %s = %d %s, want %d", method, target, recorder.Code, recorder.Body.String(), status)
	}
	return recorder.Body.String()
}

func legionEntry(id, issue, role, started string) string {
	return fmt.Sprintf(`{"session_id":%q,"legion_project":"infra","issue":%q,"role":%q,"role_token":%q,"title":%q,"harness":"omp","started_at":%q}`,
		id, issue, role, "legion-infra-"+strings.ToLower(issue)+"-"+role, "Legion "+role+" · "+issue, started)
}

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

	const mixed = `{"entries":[
		{
			"session_id":"ses-history",
			"legion_project":"sjawharlegion",
			"issue":"LEGION-7",
			"role":"tester",
			"role_token":"legion-sjawharlegion-legion-7-tester",
			"title":"Legion tester · LEGION-7",
			"harness":"omp",
			"started_at":"2026-10-20T09:00:00.000Z"
		},
		{
			"session_id":"ses-claude",
			"legion_project":"sjawharlegion",
			"issue":"LEGION-7",
			"role":"reviewer",
			"role_token":"legion-sjawharlegion-legion-7-reviewer",
			"title":"Legion reviewer · LEGION-7",
			"harness":"claude",
			"started_at":"2026-10-20T09:05:00.000Z"
		},
		{
			"session_id":"019a2e51-f158-78d3-8cce-c93ee37ddc8e",
			"legion_project":"sjawharlegion",
			"issue":"LEGION-7",
			"role":"implementer",
			"role_token":"legion-sjawharlegion-legion-7-implementer-2",
			"title":"Legion implementer · LEGION-7",
			"harness":"codex",
			"started_at":"2026-10-26T12:00:00.000Z"
		}
	]}`

	t.Run("refuses_unsupported_harness_without_writes", func(t *testing.T) {
		lastSequence := func() uint64 {
			t.Helper()
			info, err := l.deps.client.JS().StreamInfo("KV_"+bus.LegionAgentBucket, natsgo.Context(testwait.Context(t)))
			if err != nil {
				t.Fatalf("read the legion agent registry stream: %v", err)
			}
			return info.State.LastSeq
		}
		before := lastSequence()
		if before == 0 {
			t.Fatal("the registry stream has no sequence after the accepted batch")
		}
		bad := strings.Replace(mixed, `"harness":"codex"`, `"harness":"unsupported-harness"`, 1)
		body := l.want(t, http.StatusBadRequest, http.MethodPut, "/v1/legion/agents", bad)
		refusal := decodeLegion[struct{ Error string }](t, body)
		if !strings.Contains(refusal.Error, "entries[2]:") || !strings.Contains(refusal.Error, `harness "unsupported-harness"`) {
			t.Errorf("batch refusal = %s, want it to identify entries[2] and its unsupported harness", body)
		}
		if after := lastSequence(); after != before {
			t.Fatalf("the refused batch advanced the registry stream from %d to %d", before, after)
		}
	})

	t.Run("preserves_mixed_harness_entries", func(t *testing.T) {
		type batch struct{ Entries []legionAnswer }
		want := decodeLegion[batch](t, mixed)
		stored := decodeLegion[batch](t, l.want(t, http.StatusOK, http.MethodPut, "/v1/legion/agents", mixed))
		if len(stored.Entries) != len(want.Entries) {
			t.Fatalf("batch answer = %#v, want %d entries", stored.Entries, len(want.Entries))
		}

		listed := decodeLegion[batch](t, l.want(t, http.StatusOK, http.MethodGet, "/v1/legion/agents?issue=LEGION-7", ""))
		if len(listed.Entries) != len(want.Entries) {
			t.Fatalf("LEGION-7 registry = %#v, want %d entries", listed.Entries, len(want.Entries))
		}
		bySession := make(map[string]legionAnswer, len(listed.Entries))
		for _, entry := range listed.Entries {
			bySession[entry.SessionID] = entry
		}
		for i, expected := range want.Entries {
			entry := stored.Entries[i]
			expected.RecordedAt = entry.RecordedAt
			if entry.RecordedAt == "" || entry != expected {
				t.Fatalf("batch entry %d = %#v, want %#v with a recording time", i, entry, expected)
			}
			if got := bySession[entry.SessionID]; got != entry {
				t.Fatalf("registry entry for %s = %#v, want the batch answer %#v", entry.SessionID, got, entry)
			}
		}
	})
}

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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
		{"a token that is not a role's", http.MethodGet, "/v1/legion/agents/roles/legion-In.fra-controller", "", http.StatusBadRequest, "role_token"},
		{"no token", http.MethodGet, "/v1/legion/agents/roles/", "", http.StatusBadRequest, "role_token is required"},
		{"no issue", http.MethodGet, "/v1/legion/agents", "", http.StatusBadRequest, "issue is required"},
		{"a lower-case issue", http.MethodGet, "/v1/legion/agents?issue=infra-448", "", http.StatusBadRequest, "issue"},
		{"an issue with a wildcard", http.MethodGet, "/v1/legion/agents?issue=INFRA-448.%3E", "", http.StatusBadRequest, "issue"},
		{"a path naming another session", http.MethodPut, "/v1/legion/agents/sessions/ses-other", good, http.StatusBadRequest, `is not the path's`},
		{"a path id the registry refuses", http.MethodPut, "/v1/legion/agents/sessions/ses.bad", good, http.StatusBadRequest, "session_id"},
		{"the controller's role on an issue", http.MethodPut, "/v1/legion/agents/sessions/ses-bad", badRole, http.StatusBadRequest, "issue"},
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

// If this test fails because it is brittle, delete it.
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

func TestTheRoleReadAnswersItsProjectsAnsweringFlagWithOrWithoutAnEntry(t *testing.T) {
	t.Parallel()
	l := newLegionListener(t, setupPublishTestClient(t))
	l.want(t, http.StatusOK, http.MethodPut, "/v1/legion/agents/sessions/ses-tester", legionEntry("ses-tester", "INFRA-448", "tester", "2026-10-26T03:15:00Z"))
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

// movingLegionKV moves a Legion registry record just before each conditional write of it: it
// stores the record's current value again, so JetStream answers the write that the record's last
// sequence is not the one the write names, as it does when another writer stored the record
// between the registry's read and its write.
type movingLegionKV struct {
	natsgo.KeyValue
	moves *atomic.Int64
}

func (kv movingLegionKV) move(key string) {
	entry, err := kv.KeyValue.Get(key)
	if err != nil {
		return
	}
	if _, err := kv.KeyValue.Put(key, entry.Value()); err == nil {
		kv.moves.Add(1)
	}
}

func (kv movingLegionKV) Create(key string, value []byte) (uint64, error) {
	kv.move(key)
	return kv.KeyValue.Create(key, value)
}

func (kv movingLegionKV) Update(key string, value []byte, last uint64) (uint64, error) {
	kv.move(key)
	return kv.KeyValue.Update(key, value, last)
}

func (kv movingLegionKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return movingLegionJS{KeyValue: inner, kv: kv}
}

type movingLegionJS struct {
	jetstream.KeyValue
	kv movingLegionKV
}

func (j movingLegionJS) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	j.kv.move(key)
	return j.KeyValue.Create(ctx, key, value, opts...)
}

func (j movingLegionJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	j.kv.move(key)
	return j.KeyValue.Update(ctx, key, value, revision)
}

// moveLegionRecordsBeforeEachClaim swaps the listener's Legion registry handle for one that moves
// each record just before the registry's conditional write of it, and counts the moves.
func moveLegionRecordsBeforeEachClaim(t *testing.T, l *legionListener) *atomic.Int64 {
	t.Helper()
	agents := reflect.ValueOf(l.deps.legionAgents.state.Load().store).Elem()
	muField := agents.FieldByName("kvMu")
	if muField.Type() != reflect.TypeOf(sync.RWMutex{}) {
		t.Fatalf("legionagents.Store.kvMu is %s, want sync.RWMutex: moveLegionRecordsBeforeEachClaim locks it as one", muField.Type())
	}
	mu := (*sync.RWMutex)(unsafe.Pointer(muField.UnsafeAddr()))
	field := agents.FieldByName("kv")
	handle := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
	moves := new(atomic.Int64)
	mu.Lock()
	defer mu.Unlock()
	old := handle.Interface().(bus.KeyValue)
	moving := movingLegionKV{KeyValue: old.Legacy(), moves: moves}
	handle.Set(reflect.ValueOf(bus.NewKeyValue(moving, watchHandleFor(moving, old.WatchHandle()), old.Streams())))
	return moves
}

// A Legion registry write whose record moves under each of its claims gives up after the last one.
// JetStream answered every conditional write that the record had changed, so the 503 names a store
// conflict, not a bus that did not answer. Its error keeps the words deployed clients read, and a
// batch still says how many of its entries it wrote. A write of a record nothing moves still
// answers 200 through the same handle.
func TestALegionRegistryWriteWhoseRecordMovesUnderEveryClaimIsAStoreConflict(t *testing.T) {
	t.Parallel()
	l := newLegionListener(t, setupPublishTestClient(t))
	raced := legionEntry("ses-raced", "INFRA-448", "tester", "2026-10-26T03:15:00Z")
	l.want(t, http.StatusOK, http.MethodPut, "/v1/legion/agents/sessions/ses-raced", raced)
	moves := moveLegionRecordsBeforeEachClaim(t, l)
	l.want(t, http.StatusOK, http.MethodPut, "/v1/legion/agents/sessions/ses-unraced", legionEntry("ses-unraced", "INFRA-448", "reviewer", "2026-10-26T03:20:00Z"))
	if got := moves.Load(); got != 0 {
		t.Fatalf("the write of a new record moved a record %d times, want none: only a stored record moves", got)
	}

	const head = "envoy: the legion agent registry did not answer: "
	const gaveUp = "claim legion agent ses-raced: its key moved under 3 claims in a row: "
	recorder := l.do(t, http.MethodPut, "/v1/legion/agents/sessions/ses-raced", raced)
	answer := decodeLegion[listenerwire.APIError](t, recorder.Body.String())
	if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" ||
		!strings.HasPrefix(answer.Error, head+gaveUp) || answer.Code != listenerwire.CodeStoreConflict {
		t.Fatalf("an entry write whose record moved under every claim = %d (Retry-After %q) %s; want 503, Retry-After 1, an error that opens with %q and the code %s",
			recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String(), head+gaveUp, listenerwire.CodeStoreConflict)
	}
	if got := moves.Load(); got != 3 {
		t.Fatalf("the record moved %d times under the entry write, want once before each of its 3 claims", got)
	}
	t.Logf("the entry write answered %s", recorder.Body.String())

	batch := `{"entries":[` + legionEntry("ses-batched", "INFRA-449", "reviewer", "2026-10-26T03:25:00Z") + "," + raced + `]}`
	recorder = l.do(t, http.MethodPut, "/v1/legion/agents", batch)
	failure := decodeLegion[legionAgentBatchFailure](t, recorder.Body.String())
	if want := head + "wrote 1 of 2 legion agents, then entries[1]: " + gaveUp; recorder.Code != http.StatusServiceUnavailable ||
		recorder.Header().Get("Retry-After") != "1" || failure.Written != 1 || !strings.HasPrefix(failure.Error, want) ||
		failure.Code != listenerwire.CodeStoreConflict {
		t.Fatalf("a batch whose second record moved under every claim = %d (Retry-After %q) %s; want 503, Retry-After 1, written 1, an error that opens with %q and the code %s",
			recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String(), want, listenerwire.CodeStoreConflict)
	}
	if got := moves.Load(); got != 6 {
		t.Fatalf("the record moved %d times after the batch, want 3 more, once before each of its claims", got)
	}
}

func listenerGrantConfig(deny ...string) string {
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

func TestAListenerWithoutTheRegistryGrantServesAndAnswersItsRoutes503(t *testing.T) {
	t.Parallel()
	bucket := "KV_" + bus.LegionAgentBucket
	server, uri := testnats.StartConfig(t, listenerGrantConfig(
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

	server.Restart(t, listenerGrantConfig())
	last := "no call was answered"
	testwait.Until(t, "the registry PUT to answer 200 after the grant and reconnect", func() (string, bool) {
		status, answer, gaveUp := doInWait(t, listenerRequest(t, ctx, listener.port, http.MethodPut, "/v1/legion/agents/sessions/ses-tester", entry))
		if gaveUp != nil {
			return fmt.Sprintf("%s; the next call had no answer by the give-up: %v", last, gaveUp), false
		}
		last = fmt.Sprintf("%d %s", status, answer)
		return last, status == http.StatusOK
	})
	status, answer := callListenerWithinTest(t, ctx, listener.port, http.MethodGet, "/v1/legion/agents?issue=INFRA-448", "")
	if ids := legionIDs(t, answer); status != http.StatusOK || !slices.Equal(ids, []string{"ses-tester"}) {
		t.Fatalf("GET INFRA-448's agents after the grant = %d %s, want the tester", status, answer)
	}
}

func TestALegionAgentRegistryWhoseFirstOpenFailsServesOnceItsRetryOpensIt(t *testing.T) {
	t.Parallel()
	l := newLegionListener(t, setupPublishTestClient(t))
	store := l.deps.legionAgents.store()
	var opens atomic.Int32
	logs := &lockedBuffer{}
	testwait.Bubble(t, func(t testing.TB) {
		fourthOpen := make(chan struct{})
		var failing atomic.Bool
		failing.Store(true)
		registry := startLegionAgentRegistry(l.deps.client.Conn, logging.NewWithWriter("test", logs), func(context.Context, *natsgo.Conn) (*legionagents.Store, error) {
			if opens.Add(1) == 4 {
				close(fourthOpen)
			}
			if failing.Load() {
				return nil, errors.New("nats: timeout")
			}
			return store, nil
		}, 10*time.Millisecond, 40*time.Millisecond)
		defer registry.close(context.Background())
		l.deps.legionAgents = registry

		testwait.Receive(t, "the registry to reach its fourth open without a reconnect", fourthOpen)
		body := l.want(t, http.StatusServiceUnavailable, http.MethodGet, "/v1/legion/agents?issue=INFRA-448", "")
		if !strings.Contains(body, "envoy: the legion agent registry is unavailable: could not open the legion_agents bucket (a missing grant is the usual cause): nats: timeout") {
			t.Fatalf("the 503 = %s, want it to name the failed open", body)
		}
		var failure listenerwire.APIError
		if err := json.Unmarshal([]byte(body), &failure); err != nil || failure.Code != listenerwire.CodeLegionRegistryUnavailable {
			t.Fatalf("the 503 = %s (%v), want code %q", body, err, listenerwire.CodeLegionRegistryUnavailable)
		}

		failing.Store(false)
		testwait.Receive(t, "the registry to open on its own retry and stop retrying", registry.retried)
	})
	if served := l.deps.legionAgents.store(); served != store {
		t.Fatalf("the registry serves another store than the one its last successful open returned")
	}
	l.want(t, http.StatusOK, http.MethodGet, "/v1/legion/agents?issue=INFRA-448", "")
	l.want(t, http.StatusOK, http.MethodPut, "/v1/legion/agents/sessions/ses-tester", legionEntry("ses-tester", "INFRA-448", "tester", "2026-10-26T03:15:00Z"))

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

func TestALegionAgentRegistryWhoseMoveToANewConnectionFailsOpensAgainOnTheLatest(t *testing.T) {
	t.Parallel()
	l := newLegionListener(t, setupPublishTestClient(t))
	closed, err := natsgo.Connect(testnats.URL(t))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	closed.Close()
	latest, err := natsgo.Connect(testnats.URL(t))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(latest.Close)

	firstStore := l.deps.legionAgents.store()
	latestStore, err := legionagents.Open(testwait.Context(t), latest, legionagents.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the registry bucket on the latest connection: %v", err)
	}
	moveErr := firstStore.Reopen(testwait.Context(t), closed)
	if moveErr == nil {
		t.Fatalf("the registry bucket moved to a closed connection")
	}
	moveCause := moveErr.Error()
	testwait.Bubble(t, func(t testing.TB) {
		var registry *legionAgentRegistry
		started := make(chan struct{})
		thirdOpen := make(chan struct{})
		released := make(chan struct{})
		release := sync.OnceFunc(func() { close(released) })
		var opens atomic.Int32
		var openedOn atomic.Pointer[natsgo.Conn]
		logs := &lockedBuffer{}
		registry = startLegionAgentRegistry(l.deps.client.Conn, logging.NewWithWriter("test", logs), func(ctx context.Context, conn *natsgo.Conn) (*legionagents.Store, error) {
			switch opens.Add(1) {
			case 1:
				return nil, errors.New("nats: timeout")
			case 2:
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
			case l.deps.client.Conn:
				return firstStore, nil
			case latest:
				return latestStore, nil
			default:
				return nil, natsgo.ErrConnectionClosed
			}
		}, 10*time.Millisecond, 40*time.Millisecond)
		close(started)
		defer registry.close(context.Background())
		defer release()
		l.deps.legionAgents = registry

		testwait.Receive(t, "the retry to start its open after the failed move", thirdOpen)
		moves, failed := 0, 0
		for line := range strings.SplitSeq(logs.String(), "\n") {
			var record map[string]any
			if json.Unmarshal([]byte(line), &record) != nil {
				continue
			}
			if msg, _ := record["msg"].(string); strings.HasPrefix(msg, "legion agent registry did not move to the new NATS connection") {
				moves++
				if record["level"] == "ERROR" {
					failed++
				}
			}
		}
		if moves != 1 || failed != 1 {
			t.Fatalf("the log holds %d records of a failed move, %d of them ERROR, want one ERROR record:\n%s", moves, failed, logs.String())
		}
		if registry.store() != nil {
			t.Fatalf("the registry serves a store after its move to the new connection failed")
		}
		body := l.want(t, http.StatusServiceUnavailable, http.MethodGet, "/v1/legion/agents?issue=INFRA-448", "")
		var answer struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal([]byte(body), &answer); err != nil {
			t.Fatalf("the 503's body %s does not decode: %v", body, err)
		}
		_, cause, named := strings.Cut(answer.Error, "it opened the legion_agents bucket, then could not move it to the new NATS connection: ")
		if !named || cause != moveCause || !strings.HasPrefix(cause, "open legion agent ") || strings.Contains(answer.Error, "could not open the") {
			t.Fatalf("the 503 = %s, want it to name the failed move and its cause %q", body, moveCause)
		}
		release()

		if err := registry.reconnect(context.Background(), latest); err != nil {
			t.Fatalf("the reconnect hook without a store = %v, want nil", err)
		}
		testwait.Receive(t, "the registry to finish opening on the latest connection", registry.retried)
		if openedOn.Load() != latest {
			t.Fatalf("the registry serves a store opened on another connection, want the latest")
		}
	})
	if served := l.deps.legionAgents.store(); served != latestStore {
		t.Fatalf("the registry serves another store than the one its last successful open returned")
	}
	l.want(t, http.StatusOK, http.MethodGet, "/v1/legion/agents?issue=INFRA-448", "")
	l.want(t, http.StatusOK, http.MethodPut, "/v1/legion/agents/sessions/ses-tester", legionEntry("ses-tester", "INFRA-448", "tester", "2026-10-26T03:15:00Z"))
}

func TestTheAgentRegistryNamesAMissingBucketAgainEachMinute(t *testing.T) {
	t.Parallel()
	const watched = 5 * time.Minute
	for _, row := range []struct {
		name    string
		cause   error
		repeats bool
	}{
		{"a missing bucket", natsgo.ErrBucketNotFound, true},
		{"a refused open, which is no missing bucket", natsgo.ErrPermissionViolation, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				logs := &lockedBuffer{}
				start := time.Now()
				var named []time.Duration
				lines := func() int { return strings.Count(logs.String(), "legion agent registry unavailable") }
				registry := startLegionAgentRegistry(nil, logging.NewWithWriter("test", logs), func(context.Context, *natsgo.Conn) (*legionagents.Store, error) {
					return nil, row.cause
				}, legionAgentRetryFirstWait, legionAgentRetryMaxWait)
				defer registry.stop()
				for written := 0; time.Since(start) <= watched; synctest.Sleep(time.Second) {
					if got := lines(); got > written {
						written = got
						named = append(named, time.Since(start))
					}
				}
				if !row.repeats {
					if !slices.Equal(named, []time.Duration{0}) {
						t.Fatalf("the registry named the refusal at %v, want once, at its first open", named)
					}
					return
				}
				last := time.Duration(0)
				for _, at := range append(named, watched) {
					if at-last > pace.MissingStoreLine {
						t.Fatalf("the registry named the missing bucket at %v over %s, want no two lines further apart than %s", named, watched, pace.MissingStoreLine)
					}
					last = at
				}
				if most := int(2*watched/pace.MissingStoreLine) + 1; len(named) == 0 || named[0] != 0 || len(named) > most {
					t.Fatalf("the registry named the missing bucket at %v, want its first line at its first open and at most %d lines", named, most)
				}
			})
		})
	}
}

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
		}, 10*time.Millisecond, 40*time.Millisecond)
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
