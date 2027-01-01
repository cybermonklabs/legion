package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionagents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestAnEdgeShowsALegionAgentOnlyOfASessionOfItsIssuesProject(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServing(t, []string{"PRIV"})
	const (
		outside   = "ses_agents_outside"
		inHouse   = "ses_agents_in_house"
		copyKey   = "ses_agents_copy"
		issue     = "PRIV-7"
		roleToken = "legion-priv-priv-7-tester"
	)
	token := rig.personToken(outside, "PRIV")
	requireStatus(t, rig.subscribe(t, token, outside), http.StatusOK, "the outside session's registration")
	rig.placeElsewhere(t, inHouse, "PUB")

	own := legionagents.Entry{SessionID: outside, LegionProject: "priv", Issue: issue, Role: "tester", RoleToken: roleToken,
		Title: "Legion tester · " + issue, Harness: "omp", StartedAt: "2026-11-20T00:00:00Z"}
	if _, err := rig.agents.Put(t.Context(), own); err != nil {
		t.Fatalf("record %s: %v", outside, err)
	}
	raw, err := rig.harness.client.JS().KeyValue(bus.LegionAgentBucket)
	if err != nil {
		t.Fatalf("open the legion agent bucket: %v", err)
	}
	put := func(key string, entry legionagents.Entry) {
		t.Helper()
		value, err := json.Marshal(entry)
		if err != nil {
			t.Fatalf("encode the entry for %s: %v", key, err)
		}
		if _, err := raw.Put(key, value); err != nil {
			t.Fatalf("store %s: %v", key, err)
		}
	}
	chosen := own
	chosen.SessionID, chosen.Title, chosen.StartedAt, chosen.RecordedAt = inHouse, "a title its writer chose", "2026-11-20T01:00:00Z", "2026-11-20T01:00:00Z"
	for _, key := range []string{"issue." + issue + "." + inHouse, "role." + roleToken + "." + inHouse, "session." + inHouse} {
		put(key, chosen)
	}
	stored, err := rig.agents.Entry(t.Context(), outside)
	if err != nil {
		t.Fatalf("read %s's entry back: %v", outside, err)
	}
	put("issue."+issue+"."+copyKey, stored)

	list := func(path string) []listenerwire.LegionAgentAnswer {
		t.Helper()
		recorder := rig.call(t, http.MethodGet, token, path, "")
		requireStatus(t, recorder, http.StatusOK, "GET "+path)
		var answer listenerwire.LegionAgentList
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode %s: %v", recorder.Body.String(), err)
		}
		return answer.Entries
	}
	requireOnlyOwn := func(path string, entries []listenerwire.LegionAgentAnswer) {
		t.Helper()
		if len(entries) != 1 || entries[0].SessionID != outside {
			ids := make([]string, len(entries))
			for i, entry := range entries {
				ids[i] = entry.SessionID
			}
			t.Errorf("GET %s answers %v, want only %s", path, ids, outside)
			return
		}
		if entries[0].ReplacedBy != nil {
			t.Errorf("GET %s answers %s replaced by %s, want no replacement", path, outside, *entries[0].ReplacedBy)
		}
	}
	for _, path := range []string{"/v1/legion/agents?issue=" + issue, "/v1/legion/agents/roles/" + roleToken} {
		requireOnlyOwn(path, list(path))
	}
	if recorder := rig.call(t, http.MethodGet, token, "/v1/legion/agents/sessions/"+inHouse, ""); recorder.Code != http.StatusNotFound {
		t.Errorf("GET /v1/legion/agents/sessions/%s: status %d (%s), want 404", inHouse, recorder.Code, recorder.Body.String())
	}
	recorder := rig.call(t, http.MethodGet, token, "/v1/legion/agents/sessions/"+outside, "")
	requireStatus(t, recorder, http.StatusOK, "GET /v1/legion/agents/sessions/"+outside)
	var answer listenerwire.LegionAgentAnswer
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode %s: %v", recorder.Body.String(), err)
	}
	requireOnlyOwn("/v1/legion/agents/sessions/"+outside, []listenerwire.LegionAgentAnswer{answer})
}

// TestAnEdgeAnswersARecordThatDoesNotDecodeAsItsRuleShowsTheAgent: the record of a session that the edge
// does not show changes no answer. The record of one that it shows is an error of a list, naming that
// record, and no agent to the session route, which has no issue to judge the caller by. A WARN tells of
// each record that an answer leaves out.
func TestAnEdgeAnswersARecordThatDoesNotDecodeAsItsRuleShowsTheAgent(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServing(t, []string{"PRIV"})
	const outside, inHouse, foreign = "ses_broken_outside", "ses_broken_in_house", "ses_broken_foreign"
	const own, other = "legion-priv-priv-7-tester", "legion-pub-pub-9-tester"
	logs := &logtest.Buffer{}
	logger, mux := logging.NewWithWriter("test", logs), http.NewServeMux()
	registerV1Routes(mux, rig.deps, "test-machine", logger)
	rig.handler = apiAuth(listenerAPIAuth{brokers: listenerBrokerTokens(t, rig.broker), edgeProjects: rig.projects, logger: logger}, mux)
	token := rig.personToken(outside, "PRIV")
	requireStatus(t, rig.subscribe(t, token, outside), http.StatusOK, "the outside session's registration")
	rig.placeElsewhere(t, inHouse, "PUB")
	rig.placeElsewhere(t, foreign, "PUB")
	for _, entry := range []legionagents.Entry{
		{SessionID: outside, LegionProject: "priv", Issue: "PRIV-7", RoleToken: own},
		{SessionID: inHouse, LegionProject: "priv", Issue: "PRIV-7", RoleToken: own},
		{SessionID: foreign, LegionProject: "pub", Issue: "PUB-9", RoleToken: other},
	} {
		entry.Role, entry.Title, entry.Harness, entry.StartedAt = "tester", "Legion tester", "omp", "2026-11-20T00:00:00Z"
		if _, err := rig.agents.Put(t.Context(), entry); err != nil {
			t.Fatalf("record %s: %v", entry.SessionID, err)
		}
	}
	raw, err := rig.harness.client.JS().KeyValue(bus.LegionAgentBucket)
	if err != nil {
		t.Fatalf("open the legion agent bucket: %v", err)
	}
	const byIssue, byRole, bySession = "/v1/legion/agents?issue=", "/v1/legion/agents/roles/", "/v1/legion/agents/sessions/"
	for _, row := range []struct {
		name, key, path string
		status          int
		warned          bool
	}{
		{"an issue's list, an in-house session", "issue.PRIV-7." + inHouse, byIssue + "PRIV-7", 0, true},
		{"a role's list, an in-house session", "role." + own + "." + inHouse, byRole + own, 0, true},
		{"a session's role, an in-house session", "role." + own + "." + inHouse, bySession + outside, 0, true},
		{"an in-house session", "session." + inHouse, bySession + inHouse, 0, true},
		{"another project's issue", "issue.PUB-9." + foreign, byIssue + "PUB-9", 0, false},
		{"another project's role", "role." + other + "." + foreign, byRole + other, 0, false},
		{"another project's session", "session." + foreign, bySession + foreign, 0, true},
		{"another project's session, its role", "role." + other + "." + foreign, bySession + foreign, 0, false},
		{"an issue's list, a session of the edge", "issue.PRIV-7." + outside, byIssue + "PRIV-7", http.StatusInternalServerError, false},
		{"a role's list, a session of the edge", "role." + own + "." + outside, byRole + own, http.StatusInternalServerError, false},
		{"a session of the edge", "session." + outside, bySession + outside, http.StatusNotFound, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := rig.call(t, http.MethodGet, token, row.path, "")
			held, err := raw.Get(row.key)
			if err != nil {
				t.Fatalf("read %s: %v", row.key, err)
			}
			if _, err := raw.Put(row.key, []byte(`{"session_id":`)); err != nil {
				t.Fatalf("break %s: %v", row.key, err)
			}
			t.Cleanup(func() {
				if _, err := raw.Put(row.key, held.Value()); err != nil {
					t.Errorf("restore %s: %v", row.key, err)
				}
			})
			logged := logs.Len()
			after := rig.call(t, http.MethodGet, token, row.path, "")
			if written := logs.String()[logged:]; strings.Contains(written, "that does not decode") != row.warned {
				t.Errorf("GET %s logs %q, want a line that tells of the record: %t", row.path, written, row.warned)
			}
			if row.status != 0 {
				named := row.key
				if row.status == http.StatusNotFound {
					named = "unknown legion agent " + outside
				}
				if after.Code != row.status || !strings.Contains(after.Body.String(), named) {
					t.Errorf("GET %s answers %d %s, want %d and %q", row.path, after.Code, after.Body.String(), row.status, named)
				}
				return
			}
			if after.Code != before.Code || after.Body.String() != before.Body.String() {
				t.Errorf("GET %s answers %d %s, want its answer before, %d %s", row.path, after.Code, after.Body.String(), before.Code, before.Body.String())
			}
		})
	}
}

func TestAnEdgeAnswersTheRoleReadsAnsweringFlagOnlyOfItsOwnProjects(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServing(t, []string{"PRIV"})
	const outside = "ses_role_answering_outside"
	token := rig.personToken(outside, "PRIV")
	requireStatus(t, rig.subscribe(t, token, outside), http.StatusOK, "the outside session's registration")
	for _, project := range []string{"priv", "pub"} {
		if _, err := rig.agents.PutProject(t.Context(), project, legionagents.Project{Answering: true, UpdatedAt: "2026-11-20T00:00:00Z"}); err != nil {
			t.Fatalf("state that %s answers: %v", project, err)
		}
	}
	for _, tc := range []struct {
		role string
		want bool
	}{
		{"legion-priv-priv-7-tester", true},
		{"legion-pub-pub-7-tester", false},
	} {
		path := "/v1/legion/agents/roles/" + tc.role
		recorder := rig.call(t, http.MethodGet, token, path, "")
		requireStatus(t, recorder, http.StatusOK, "GET "+path)
		var answer struct {
			Entries   []json.RawMessage `json:"entries"`
			Answering *bool             `json:"answering"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode %s: %v", recorder.Body.String(), err)
		}
		if len(answer.Entries) != 0 || answer.Answering == nil || *answer.Answering != tc.want {
			t.Errorf("GET %s through the edge = %s, want no entries and answering %t", path, recorder.Body.String(), tc.want)
		}
	}
}

// TestAnEdgeListThatFailsNamesNoAgent: the listing's error names the record whose read failed, which can be
// of a session that the edge does not show.
func TestAnEdgeListThatFailsNamesNoAgent(t *testing.T) {
	t.Parallel()
	const outside, inHouse, role = "ses_failed_list_outside", "ses_failed_list_in_house", "legion-priv-priv-7-tester"
	rig := newEdgeRigServing(t, []string{"PRIV"})
	token := rig.personToken(outside, "PRIV")
	requireStatus(t, rig.subscribe(t, token, outside), http.StatusOK, "the outside session's registration")
	rig.placeElsewhere(t, inHouse, "PUB")
	if _, err := rig.agents.Put(t.Context(), legionagents.Entry{SessionID: inHouse, LegionProject: "priv", Issue: "PRIV-7", RoleToken: role,
		Role: "tester", Title: "Legion tester", Harness: "omp", StartedAt: "2026-11-20T00:00:00Z"}); err != nil {
		t.Fatalf("record %s: %v", inHouse, err)
	}
	ended := kvwatchtest.StartEndedWatches(t, rig.url, bus.LegionAgentBucket)
	unanswered := testnats.StartUnansweredRelayOn(t, ended, "$JS.API.STREAM.MSG.GET.KV_"+bus.LegionAgentBucket)
	conn := testnats.Connect(t, unanswered.URL())
	t.Cleanup(conn.Close)
	if err := rig.agents.Reopen(testwait.Context(t), conn); err != nil {
		t.Fatalf("open the registry through the relays: %v", err)
	}
	unanswered.Arm(1000)
	for _, path := range []string{"/v1/legion/agents?issue=PRIV-7", "/v1/legion/agents/roles/" + role} {
		recorder := rig.call(t, http.MethodGet, token, path, "")
		requireStatus(t, recorder, http.StatusServiceUnavailable, "GET "+path)
		if strings.Contains(recorder.Body.String(), inHouse) {
			t.Errorf("GET %s answers %s, which names a session that the edge does not show", path, recorder.Body.String())
		}
	}
}
