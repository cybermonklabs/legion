package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/pace"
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
	testwait.Until(t, "the registry PUT to answer 200 after the grant and reconnect", func() (string, bool) {
		status, answer := callListenerWithinTest(t, ctx, listener.port, http.MethodPut, "/v1/legion/agents/sessions/ses-tester", entry)
		return fmt.Sprintf("%d %s", status, answer), status == http.StatusOK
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

type registryCall = func(method, path, body string) *httptest.ResponseRecorder

type registryWrite struct{ form, path, body string }

func registryEntry(sessionID, project, issue, role string) legionagents.Entry {
	return legionagents.Entry{
		SessionID: sessionID, LegionProject: project, Issue: issue, Role: role,
		RoleToken: legionclaim.RoleToken(project, issue, role), Title: "Legion " + role + " · " + issue,
		Harness: "omp", StartedAt: "2026-10-26T03:00:00Z",
	}
}

func registryWrites(t *testing.T, good, entry legionagents.Entry) []registryWrite {
	t.Helper()
	encode := func(value any) string {
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode a registry write: %v", err)
		}
		return string(body)
	}
	return []registryWrite{
		{"one entry", "/v1/legion/agents/sessions/" + entry.SessionID, encode(entry)},
		{"a batch", "/v1/legion/agents", encode(listenerwire.LegionAgentBatch{Entries: []legionagents.Entry{good, entry}})},
	}
}

func registryDaemonToken(rig *privateRig, project string) string {
	token := "registry-token-of-the-daemon-of-" + project
	rig.broker.Says(token, daemonAnswer(project, "ada@example.com", rig.caller.JKT()))
	return token
}

func registryDaemon(t *testing.T, rig *privateRig, project string) registryCall {
	t.Helper()
	token := registryDaemonToken(rig, project)
	return func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.call(t, method, token, path, body)
	}
}

func registryOutsiders(t *testing.T, rig *privateRig) map[string]registryCall {
	t.Helper()
	outsiders := rig.services(t)
	outsiders["INFRA's Legion daemon"] = registryDaemon(t, rig, "INFRA")
	return outsiders
}

func agentRegistryState(t *testing.T, rig *privateRig) map[string]string {
	t.Helper()
	kv, err := rig.harness.client.JS().KeyValue(bus.LegionAgentBucket)
	if err != nil {
		t.Fatalf("open the legion agent bucket: %v", err)
	}
	keys, err := kv.Keys()
	if err != nil && !errors.Is(err, natsgo.ErrNoKeysFound) {
		t.Fatalf("list the legion agent bucket: %v", err)
	}
	state := make(map[string]string, len(keys))
	for _, key := range keys {
		row, err := kv.Get(key)
		if err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		state[key] = fmt.Sprintf("%d %s", row.Revision(), row.Value())
	}
	return state
}

func requireAgentRegistryState(t *testing.T, rig *privateRig, before map[string]string, asked string) {
	t.Helper()
	if after := agentRegistryState(t, rig); !maps.Equal(after, before) {
		t.Errorf("%s changed the registry: before %v, after %v", asked, before, after)
	}
}

func requireNoPrivateAgentNamed(t *testing.T, answer *httptest.ResponseRecorder, asked string) {
	t.Helper()
	if text := answer.Body.String(); strings.Contains(text, "PRIV") || strings.Contains(text, "architect") {
		t.Errorf("%s was told of the private agent: %d %s", asked, answer.Code, text)
	}
}

func requireHeldRegistryWrite(t *testing.T, answer *httptest.ResponseRecorder, asked string) {
	t.Helper()
	requireNoPrivateAgentNamed(t, answer, asked)
	if answer.Code != http.StatusBadRequest {
		t.Errorf("%s: status %d (%s), want 400, after which a daemon goes on with its next write", asked, answer.Code, strings.TrimSpace(answer.Body.String()))
	}
}

func TestAnOutsiderWritesNothingForAPrivateAgent(t *testing.T) {
	t.Parallel()
	good := registryEntry("ses_registry_good", "infra", "INFRA-32", "tester")
	forged := registryEntry(privOwner, "infra", "INFRA-31", "tester")
	for _, row := range []struct {
		name     string
		projects []string
		stopped  bool
	}{
		{"running for PRIV alone", []string{"PRIV"}, false},
		{"stopped, for PRIV alone", []string{"PRIV"}, true},
		{"running for PRIV and INFRA", []string{"INFRA", "PRIV"}, false},
		{"stopped, for PRIV and INFRA", []string{"INFRA", "PRIV"}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			owner := rig.personToken(privOwner, row.projects...)
			requireStatus(t, rig.subscribe(t, owner, privOwner), http.StatusOK, "register the private agent")
			if row.stopped {
				requireStatus(t, rig.call(t, http.MethodDelete, owner, "/v1/sessions/"+privOwner, ""), http.StatusOK, "stop the private agent")
			}
			rig.makePrivate(t, "PRIV")
			withoutEntry := map[string]string{}
			for _, entered := range []bool{false, true} {
				callers := registryOutsiders(t, rig)
				if entered {
					putLegionAgent(t, rig.agents, registryEntry(privOwner, "priv", "PRIV-7", "architect"))
				} else if slices.Contains(row.projects, "INFRA") {
					callers = rig.services(t)
				}
				before := agentRegistryState(t, rig)
				for name, call := range callers {
					for _, write := range registryWrites(t, good, forged) {
						asked := fmt.Sprintf("%s writing %s, the agent's entry stored %t", name, write.form, entered)
						answer := call(http.MethodPut, write.path, write.body)
						requireHeldRegistryWrite(t, answer, asked)
						requireAgentRegistryState(t, rig, before, asked)
						if !entered {
							withoutEntry[name+write.form] = answer.Body.String()
						} else if first, seen := withoutEntry[name+write.form]; seen && first != answer.Body.String() {
							t.Errorf("%s writing %s learns whether the agent has an entry: %s without one, %s with one", name, write.form, first, answer.Body.String())
						}
					}
				}
				rig.private.view.Store(nil)
				for name, call := range callers {
					for _, write := range registryWrites(t, good, forged) {
						asked := fmt.Sprintf("%s writing %s with an unknown private list, the agent's entry stored %t", name, write.form, entered)
						answer := call(http.MethodPut, write.path, write.body)
						requireNoPrivateAgentNamed(t, answer, asked)
						requirePrivateProjectsUnknown(t, answer, asked)
						requireAgentRegistryState(t, rig, before, asked)
					}
				}
				rig.read(t)
			}
			for name, call := range registryOutsiders(t, rig) {
				requireStatus(t, call(http.MethodPut, "/v1/legion/agents/sessions/"+good.SessionID, registryWrites(t, forged, good)[0].body), http.StatusOK, name+" writing the good entry alone")
			}
		})
	}
}

func TestACallerWithoutATokenStoresNoAgentOfAPrivateProject(t *testing.T) {
	t.Parallel()
	stored := registryEntry(privOwner, "priv", "PRIV-7", "architect")
	changed := stored
	changed.Title = "another title"
	controller := registryEntry("ses_registry_new", "priv", "", "controller")
	controller.RoleToken = "legion-priv-controller"
	good := registryEntry("ses_registry_good", "infra", "INFRA-32", "tester")
	rows := []struct {
		name  string
		entry legionagents.Entry
	}{
		{"a new session of PRIV", registryEntry("ses_registry_new", "priv", "PRIV-8", "tester")},
		{"PRIV's controller", controller},
		{"a changed copy of a stored entry", changed},
		{"an entry of INFRA that names an issue of PRIV", registryEntry("ses_registry_new", "infra", "PRIV-7", "tester")},
		{"an entry of INFRA that names an issue of PRIV, for the stored agent", registryEntry(privOwner, "infra", "PRIV-7", "tester")},
		{"an entry of PRIV that names an issue of INFRA", registryEntry("ses_registry_new", "priv", "INFRA-31", "tester")},
	}
	for _, projects := range [][]string{{"PRIV"}, {"INFRA", "PRIV"}} {
		t.Run("an agent whose token names "+strings.Join(projects, " and "), func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			requireStatus(t, rig.subscribe(t, rig.personToken(privOwner, projects...), privOwner), http.StatusOK, "register the private agent")
			putLegionAgent(t, rig.agents, stored)
			rig.makePrivate(t, "PRIV")
			daemon := registryDaemon(t, rig, "PRIV")
			reads := func() string {
				t.Helper()
				var read strings.Builder
				for _, path := range []string{
					"/v1/legion/agents?issue=PRIV-7", "/v1/legion/agents?issue=PRIV-8", "/v1/legion/agents/sessions/" + privOwner,
					"/v1/legion/agents/roles/" + stored.RoleToken, "/v1/legion/agents/roles/" + controller.RoleToken,
				} {
					answer := daemon(http.MethodGet, path, "")
					requireStatus(t, answer, http.StatusOK, "PRIV's daemon reading "+path)
					read.WriteString(answer.Body.String())
				}
				return read.String()
			}
			before, readBefore := agentRegistryState(t, rig), reads()
			if !strings.Contains(readBefore, privOwner) {
				t.Fatalf("PRIV's daemon reads %s, want its own agent", readBefore)
			}
			callers := rig.services(t)
			eachWrite := func(state string, held func(answer *httptest.ResponseRecorder, asked string)) {
				t.Helper()
				for _, row := range rows {
					for name, call := range callers {
						for _, write := range registryWrites(t, good, row.entry) {
							asked := name + " writing " + row.name + " as " + write.form + state
							held(call(http.MethodPut, write.path, write.body), asked)
							requireAgentRegistryState(t, rig, before, asked)
						}
					}
				}
			}
			eachWrite("", func(answer *httptest.ResponseRecorder, asked string) {
				t.Helper()
				requireHeldRegistryWrite(t, answer, asked)
				if read := reads(); read != readBefore {
					t.Errorf("after %s PRIV's daemon reads %s, want %s as before", asked, read, readBefore)
				}
			})
			rig.private.view.Store(nil)
			eachWrite(" with an unknown private list", func(answer *httptest.ResponseRecorder, asked string) {
				t.Helper()
				requireNoPrivateAgentNamed(t, answer, asked)
				requirePrivateProjectsUnknown(t, answer, asked)
			})
			rig.read(t)
			for name, call := range callers {
				requireStatus(t, call(http.MethodPut, "/v1/legion/agents/sessions/"+good.SessionID, registryWrites(t, stored, good)[0].body), http.StatusOK, name+" writing the good entry alone")
			}
		})
	}
}

func TestAStoppedPrivateAgentsMessageIsHandedToNoOtherProjectsDaemon(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	const infraAgent, colleague = "ses_registry_infra_stopped", "ses_registry_colleague"
	withLegionAgent(t, rig.deps, registryEntry(infraAgent, "infra", "INFRA-30", "implementer"))
	rig.rebuildRoutes()
	sender, owner := rig.personToken(colleague, "PRIV"), rig.personToken(privOwner, "PRIV")
	requireStatus(t, rig.subscribe(t, sender, colleague), http.StatusOK, "register the agent that sends")
	for agent, token := range map[string]string{privOwner: owner, infraAgent: rig.personToken(infraAgent, "INFRA")} {
		requireStatus(t, rig.subscribe(t, token, agent), http.StatusOK, "register "+agent)
		requireStatus(t, rig.call(t, http.MethodDelete, token, "/v1/sessions/"+agent, ""), http.StatusOK, "stop "+agent)
	}
	rig.makePrivate(t, "PRIV")
	good := registryEntry("ses_registry_good", "infra", "INFRA-32", "tester")
	for name, call := range registryOutsiders(t, rig) {
		for _, write := range registryWrites(t, good, registryEntry(privOwner, "infra", "INFRA-31", "tester")) {
			requireHeldRegistryWrite(t, call(http.MethodPut, write.path, write.body), name+" writing "+write.form)
		}
	}
	for _, target := range []struct {
		agent string
		want  uint64
	}{{infraAgent, 1}, {privOwner, 0}} {
		answer := rig.call(t, http.MethodPost, sender, sendRoute,
			fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"a question for a stopped agent"}`, target.agent, colleague))
		if count, _ := handoffs(t, rig.harness.client, target.agent); count != target.want {
			t.Errorf("the stream holds %d hand-offs of %s to INFRA's daemon, want %d; the send answered %d %s", count, target.agent, target.want, answer.Code, answer.Body.String())
		}
	}
}

func TestAnOutsiderStatesNothingForAPrivateProjectsDaemon(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	rig.makePrivate(t, "PRIV")
	state := func(answering bool) string {
		return fmt.Sprintf(`{"answering":%t,"updated_at":"2026-10-26T04:00:00Z"}`, answering)
	}
	const path = "/v1/legion/projects/priv"
	daemon := registryDaemon(t, rig, "PRIV")
	for _, answering := range []bool{true, false} {
		requireStatus(t, daemon(http.MethodPut, path, state(answering)), http.StatusOK, "PRIV's daemon stating whether it answers")
		before := agentRegistryState(t, rig)
		for name, call := range registryOutsiders(t, rig) {
			asked := fmt.Sprintf("%s stating answering %t over %t", name, !answering, answering)
			answer := call(http.MethodPut, path, state(!answering))
			requireAgentRegistryState(t, rig, before, asked)
			if answer.Code != http.StatusForbidden {
				t.Errorf("%s: status %d (%s), want 403", asked, answer.Code, strings.TrimSpace(answer.Body.String()))
			}
		}
	}
	rig.private.view.Store(nil)
	before := agentRegistryState(t, rig)
	for name, call := range rig.services(t) {
		asked := name + " stating answering with an unknown private list"
		requirePrivateProjectsUnknown(t, call(http.MethodPut, path, state(true)), asked)
		requireAgentRegistryState(t, rig, before, asked)
	}
}

func TestALegionDaemonStoresWhatItMayWrite(t *testing.T) {
	t.Parallel()
	daemonOf := func(project string) func(*testing.T, *privateRig) map[string]registryCall {
		return func(t *testing.T, rig *privateRig) map[string]registryCall {
			t.Helper()
			return map[string]registryCall{project + "'s Legion daemon": registryDaemon(t, rig, project)}
		}
	}
	withoutToken := func(t *testing.T, rig *privateRig) map[string]registryCall {
		t.Helper()
		return rig.services(t)
	}
	dispatch := func(t *testing.T, rig *privateRig) map[string]registryCall {
		t.Helper()
		return map[string]registryCall{"Dispatch": func(method, path, body string) *httptest.ResponseRecorder {
			t.Helper()
			return rig.callDispatch(t, method, path, body)
		}}
	}
	for _, row := range []struct {
		name            string
		project         string
		agents, private []string
		unknown         bool
		writers         func(*testing.T, *privateRig) map[string]registryCall
	}{
		{"PRIV's daemon while PRIV is private", "PRIV", []string{"PRIV"}, []string{"PRIV"}, false, daemonOf("PRIV")},
		{"PRIV's daemon while a second project is private", "PRIV", []string{"PRIV"}, []string{"PRIV", "OTHER"}, false, daemonOf("PRIV")},
		{"PRIV's daemon with an unknown private list", "PRIV", []string{"PRIV"}, []string{"PRIV"}, true, daemonOf("PRIV")},
		{"INFRA's daemon while PRIV is private", "INFRA", []string{"INFRA"}, []string{"PRIV"}, false, daemonOf("INFRA")},
		{"INFRA's daemon for agents that name PRIV too", "INFRA", []string{"INFRA", "PRIV"}, []string{"PRIV"}, false, daemonOf("INFRA")},
		{"INFRA's daemon for agents that name PRIV too, with an unknown private list", "INFRA", []string{"INFRA", "PRIV"}, []string{"PRIV"}, true, daemonOf("INFRA")},
		{"INFRA's daemon while a second project is private", "INFRA", []string{"INFRA"}, []string{"PRIV", "OTHER"}, false, daemonOf("INFRA")},
		{"INFRA's daemon for agents without a token", "INFRA", nil, []string{"PRIV"}, false, daemonOf("INFRA")},
		{"INFRA's daemon for agents without a token while a second project is private", "INFRA", nil, []string{"PRIV", "OTHER"}, false, daemonOf("INFRA")},
		{"callers without a token for INFRA while PRIV is private", "INFRA", nil, []string{"PRIV"}, false, withoutToken},
		{"callers without a token for INFRA while a second project is private", "INFRA", nil, []string{"PRIV", "OTHER"}, false, withoutToken},
		{"callers without a token for agents whose token names INFRA", "INFRA", []string{"INFRA"}, []string{"PRIV"}, false, withoutToken},
		{"callers without a token for agents whose token names INFRA while a second project is private", "INFRA", []string{"INFRA"}, []string{"PRIV", "OTHER"}, false, withoutToken},
		{"callers without a token for PRIV while no project is private", "PRIV", nil, nil, false, withoutToken},
		{"callers without a token for agents whose token names PRIV while no project is private", "PRIV", []string{"PRIV"}, nil, false, withoutToken},
		{"Dispatch while PRIV is private", "PRIV", []string{"PRIV"}, []string{"PRIV"}, false, dispatch},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			const running, stopped = "ses_registry_running", "ses_registry_stopped"
			for _, id := range []string{running, stopped} {
				if row.agents == nil {
					requireStatus(t, rig.callShared(t, http.MethodPost, subscribeRoute, consumerRegistration(id, "epoch-1")), http.StatusOK, "register "+id)
				} else {
					requireStatus(t, rig.subscribe(t, rig.personToken(id, row.agents...), id), http.StatusOK, "register "+id)
				}
			}
			requireStatus(t, rig.callDispatch(t, http.MethodDelete, "/v1/sessions/"+stopped, ""), http.StatusOK, "stop "+stopped)
			for _, project := range row.private {
				rig.makePrivate(t, project)
			}
			if row.unknown {
				rig.private.view.Store(nil)
			}
			project := strings.ToLower(row.project)
			good := registryEntry("ses_registry_good", project, row.project+"-32", "tester")
			writer := 0
			for name, call := range row.writers(t, rig) {
				writer++
				for _, id := range []string{running, stopped, fmt.Sprintf("ses_registry_unrecorded_%d", writer)} {
					entry := registryEntry(id, project, row.project+"-31", "tester")
					for _, write := range registryWrites(t, good, entry) {
						requireStatus(t, call(http.MethodPut, write.path, write.body), http.StatusOK, name+" writing "+write.form+" for "+id)
					}
					for _, want := range []legionagents.Entry{entry, good} {
						if stored, err := rig.agents.Entry(testwait.Context(t), want.SessionID); err != nil || stored.Issue != want.Issue || stored.LegionProject != project {
							t.Errorf("%s left %s's entry %+v (%v), want its own", name, want.SessionID, stored, err)
						}
					}
				}
				controller := registryEntry("ses_registry_controller", project, "", "controller")
				controller.RoleToken = "legion-" + project + "-controller"
				for _, write := range registryWrites(t, good, controller) {
					for range 2 {
						requireStatus(t, call(http.MethodPut, write.path, write.body), http.StatusOK, name+" writing "+write.form+" for the project's controller")
					}
				}
				for _, answering := range []bool{true, false} {
					requireStatus(t, call(http.MethodPut, "/v1/legion/projects/"+project, fmt.Sprintf(`{"answering":%t,"updated_at":"2026-10-26T04:00:00Z"}`, answering)), http.StatusOK, name+" stating whether it answers")
					if record, found, err := rig.agents.Project(testwait.Context(t), project); err != nil || !found || record.Answering != answering {
						t.Errorf("%s left the project's record %+v, found %t (%v), want answering %t", name, record, found, err, answering)
					}
				}
			}
		})
	}
}

func TestARegistryConflictNamesNoPrivateAgentToAnOutsider(t *testing.T) {
	t.Parallel()
	good := registryEntry("ses_registry_good", "infra", "INFRA-32", "tester")
	t.Run("an entry stored under another session's key", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		const id = "ses_registry_other_key"
		misplaced, err := json.Marshal(registryEntry(privOwner, "priv", "PRIV-7", "architect"))
		if err != nil {
			t.Fatal(err)
		}
		kv, err := rig.harness.client.JS().KeyValue(bus.LegionAgentBucket)
		if err != nil {
			t.Fatalf("open the legion agent bucket: %v", err)
		}
		if _, err := kv.Put("session."+id, misplaced); err != nil {
			t.Fatalf("store the misplaced entry: %v", err)
		}
		rig.makePrivate(t, "PRIV")
		before := agentRegistryState(t, rig)
		writes := registryWrites(t, good, registryEntry(id, "infra", "INFRA-31", "tester"))
		for name, call := range registryOutsiders(t, rig) {
			for _, write := range writes {
				asked := name + " writing " + write.form
				requireHeldRegistryWrite(t, call(http.MethodPut, write.path, write.body), asked)
				requireAgentRegistryState(t, rig, before, asked)
			}
		}
		control := rig.callDispatch(t, http.MethodPut, writes[0].path, writes[0].body)
		requireStatus(t, control, http.StatusConflict, "Dispatch writing over the misplaced entry")
		if !strings.Contains(control.Body.String(), "PRIV-7 architect") {
			t.Errorf("Dispatch's conflict is %s, want it to name PRIV-7 architect", control.Body.String())
		}
	})
	t.Run("an entry stored while a batch is written", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		proxy := testnats.StartProxy(t, rig.url)
		writing, err := legionagents.Open(t.Context(), setupPublishTestClientOn(t, proxy.URL()).Conn,
			legionagents.WithReplicas(1), legionagents.WithReadWait(untilGiveUp(t)), legionagents.WithOpenWait(untilGiveUp(t)))
		if err != nil {
			t.Fatalf("open the registry the batch writes through: %v", err)
		}
		rig.deps.legionAgents = newLegionAgentRegistry(writing)
		rig.rebuildRoutes()
		rig.makePrivate(t, "PRIV")
		held := proxy.Withhold("$KV."+bus.LegionAgentBucket+".session."+good.SessionID, "")
		t.Cleanup(held.Release)
		batch := registryWrites(t, good, registryEntry(privOwner, "infra", "INFRA-31", "tester"))[1]
		answered := serveOnItsOwn(rig.handler, brokerTokenRequest(t, rig.caller, http.MethodPut, batch.path, registryDaemonToken(rig, "INFRA"), batch.body))
		testwait.Receive(t, "the batch to write its first entry", held.Held())
		private := registryEntry(privOwner, "priv", "PRIV-7", "architect")
		putLegionAgent(t, rig.agents, private)
		held.Release()
		answer := testwait.Receive(t, "the batch to answer", answered)
		requireHeldRegistryWrite(t, answer, "INFRA's daemon whose batch lost the session to PRIV's")
		if failure := decodeLegion[legionAgentBatchFailure](t, answer.Body.String()); failure.Written != 1 {
			t.Errorf("the batch answers %s, want the one entry it wrote counted", answer.Body.String())
		}
		if stored, err := rig.agents.Entry(testwait.Context(t), privOwner); err != nil || stored.Issue != private.Issue {
			t.Errorf("the batch left the private agent's entry %+v (%v), want PRIV-7's", stored, err)
		}
	})
}

func TestARefusedDeleteNamesNoKeyOfTheReplacedEntry(t *testing.T) {
	t.Parallel()
	replaced := registryEntry(privOwner, "priv", "PRIV-7", "architect")
	next := registryEntry(privOwner, "infra", "INFRA-31", "tester")
	good := registryEntry("ses_registry_good", "infra", "INFRA-32", "tester")
	keys := []string{"issue." + replaced.Issue, "role." + replaced.RoleToken}
	for _, key := range keys {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.StartConfig(t, fmt.Sprintf(`jetstream {}
authorization {
  users = [
    { user: admin, password: admin },
    { user: daemon, password: daemon, permissions: { publish: { allow: [">"], deny: [%q] } } }
  ]
}
`, "$KV."+bus.LegionAgentBucket+"."+key+".>"), []string{"-js"}, false)
			rig := newPrivateRigWith(t, privateRigOptions{url: asUser(t, uri, "admin")})
			putLegionAgent(t, rig.agents, replaced)
			requireStatus(t, rig.subscribe(t, rig.personToken(privOwner, "INFRA"), privOwner), http.StatusOK, "register the agent for INFRA")
			rig.makePrivate(t, "PRIV")
			var logs logtest.Buffer
			agents, err := legionagents.Open(t.Context(), testnats.Connect(t, asUser(t, uri, "daemon")), legionagents.WithReplicas(1),
				legionagents.WithReadWait(time.Second), legionagents.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
			if err != nil {
				t.Fatalf("open the legion agent registry: %v", err)
			}
			rig.deps.legionAgents = newLegionAgentRegistry(agents)
			rig.rebuildRoutes()
			for _, write := range registryWrites(t, good, next) {
				answer := registryDaemon(t, rig, "INFRA")(http.MethodPut, write.path, write.body)
				requireStatus(t, answer, http.StatusServiceUnavailable, "INFRA's daemon writing "+write.form)
				requireNoPrivateAgentNamed(t, answer, "INFRA's daemon writing "+write.form)
				for _, text := range []string{replaced.Issue, replaced.RoleToken, "architect"} {
					if strings.Contains(answer.Body.String(), text) {
						t.Errorf("INFRA's daemon writing %s reads %q of the replaced entry: %s", write.form, text, answer.Body)
					}
				}
				if !strings.Contains(answer.Body.String(), privOwner) {
					t.Errorf("INFRA's daemon writing %s reads %s, want the session it wrote", write.form, answer.Body)
				}
			}
			if !strings.Contains(logs.String(), key+"."+privOwner) {
				t.Errorf("the log holds %s, want the key %s of the refused delete", logs.String(), key)
			}
		})
	}
}
