package main

// session_projects_answer_test.go holds what GET /v1/sessions and GET /v1/registry/<session_id>
// answer of the projects a session's entry records (session.SessionEntry.Projects, through
// sessionInfoWith). Dispatch reads a session's list as the most its credential may be shown and a
// missing key as a list it does not know, so a list that names nothing and no list stay apart on
// the wire; and an edge listener names a caller no project its token does not list.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

// sessionAnswerRows is sessionID's row of GET /v1/sessions and the answer of GET
// /v1/registry/<sessionID>, each asked through call and read key by key, by the route that answered
// it, so a key the answer leaves out is told from one it carries empty.
func sessionAnswerRows(t *testing.T, call func(path string) *httptest.ResponseRecorder, sessionID string) map[string]map[string]json.RawMessage {
	t.Helper()
	rows := map[string]map[string]json.RawMessage{}
	listed := call("/v1/sessions")
	requireStatus(t, listed, http.StatusOK, "GET /v1/sessions")
	var list []map[string]json.RawMessage
	if err := json.Unmarshal(listed.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode GET /v1/sessions: %v; body = %s", err, listed.Body.String())
	}
	for _, row := range list {
		if rowSessionID(t, row) == sessionID {
			rows["GET /v1/sessions"] = row
		}
	}
	if rows["GET /v1/sessions"] == nil {
		t.Fatalf("GET /v1/sessions lists no row of %s; body = %s", sessionID, listed.Body.String())
	}
	single := call("/v1/registry/" + sessionID)
	requireStatus(t, single, http.StatusOK, "GET /v1/registry/"+sessionID)
	var row map[string]json.RawMessage
	if err := json.Unmarshal(single.Body.Bytes(), &row); err != nil {
		t.Fatalf("decode GET /v1/registry/%s: %v; body = %s", sessionID, err, single.Body.String())
	}
	rows["GET /v1/registry/"+sessionID] = row
	return rows
}

// requireProjectsKey fails t unless each answer of rows carries the projects key as want, compact
// JSON, or, where want is empty, carries no projects key at all.
func requireProjectsKey(t *testing.T, rows map[string]map[string]json.RawMessage, want string) {
	t.Helper()
	for route, row := range rows {
		got, carried := row["projects"]
		switch {
		case want == "" && carried:
			t.Errorf("%s answers projects %s, want no projects key", route, got)
		case want != "" && !carried:
			t.Errorf("%s answers no projects key, want projects %s", route, want)
		case want != "" && compactNoInterestRecordJSON(t, got) != want:
			t.Errorf("%s answers projects %s, want %s", route, got, want)
		}
	}
}

// storeEntryWithNoList writes sessionID's record straight into the session bucket as a listener
// that predates the projects key wrote it: no projects key, and so no session_id either, since a
// record naming its key names its projects too (session.DecodeEntry).
func storeEntryWithNoList(t *testing.T, conn *natsgo.Conn, sessionID string) {
	t.Helper()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	kv, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.SessionBucket, err)
	}
	record, err := json.Marshal(map[string]any{
		"port": 0, "machine_id": "test-machine", "dir": "/test/" + sessionID, "title": sessionID,
		"capabilities": []string{}, "updated_at": time.Now().UnixMilli(), "self_subscribed": true,
	})
	if err != nil {
		t.Fatalf("encode %s's record: %v", sessionID, err)
	}
	if _, err := kv.Put(sessionID, record); err != nil {
		t.Fatalf("write %s's record with no projects key: %v", sessionID, err)
	}
}

// Each row is read on both routes of a listener in no edge mode that verifies broker tokens. A
// session registered with a broker token listing PRIV is answered projects ["PRIV"] (S1); one
// registered with no broker token, projects [] (S2); and one whose stored entry records no list,
// no projects key (S3).
//
// Controls: leave Projects out of sessionInfoWith, and S1 and S2 fail, since neither route answers
// a projects key; answer [] for an entry that records no list (recordedProjects), and S3 fails.
func TestTheSessionListAnswersEachSessionsRecordedProjects(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServing(t, nil)
	reader := rig.personToken("ses_projects_reader")
	read := func(path string) *httptest.ResponseRecorder { return rig.call(t, http.MethodGet, reader, path, "") }

	t.Run("S1_a_session_registered_with_a_token_listing_PRIV_is_answered_its_list", func(t *testing.T) {
		const sessionID = "ses_projects_token"
		requireStatus(t, rig.subscribe(t, rig.personToken(sessionID, "PRIV"), sessionID), http.StatusOK, "the registration with a broker token")
		requireProjectsKey(t, sessionAnswerRows(t, read, sessionID), `["PRIV"]`)
	})
	t.Run("S2_a_session_registered_with_no_broker_token_is_answered_an_empty_list", func(t *testing.T) {
		const sessionID = "ses_projects_no_token"
		registered := httptest.NewRecorder()
		rig.mux.ServeHTTP(registered, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration(sessionID, "epoch-1"))))
		requireStatus(t, registered, http.StatusOK, "the registration with no broker token")
		requireProjectsKey(t, sessionAnswerRows(t, read, sessionID), `[]`)
	})
	t.Run("S3_an_entry_stored_with_no_list_is_answered_no_projects_key", func(t *testing.T) {
		const sessionID = "ses_projects_unrecorded"
		storeEntryWithNoList(t, rig.harness.client.Conn, sessionID)
		awaitEarlierBuildRecord(t, rig.deps.sessions, sessionID)
		if entry, _ := rig.deps.sessions.Lookup(sessionID); entry.Projects != nil {
			t.Fatalf("the registry reads %s's entry with projects %v, want none recorded", sessionID, entry.Projects)
		}
		requireProjectsKey(t, sessionAnswerRows(t, read, sessionID), "")
	})
}

// An edge listener names a caller only the projects its own token lists of a session it shows, as
// it shows only those projects' roles and topics: a caller whose token lists PRIV reads a session
// whose entry records [INFRA PRIV SECRET] as projects ["PRIV"] on both routes. The control is the
// same read of a listener in no edge mode, which answers the whole list.
//
// Control: answer the list untrimmed at the edge (edgeScope.shownProjects returning projects), and
// the edge row fails, naming the whole list.
func TestAnEdgeListenerShowsASessionsProjectsHeldToTheCallersProjects(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		serves []string
		want   string
	}{
		{name: "an edge caller whose token lists PRIV", serves: []string{"PRIV"}, want: `["PRIV"]`},
		{name: "a caller of a listener in no edge mode (control)", want: `["INFRA","PRIV","SECRET"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newEdgeRigServing(t, tc.serves)
			const reader, target = "ses_projects_edge_reader", "ses_projects_edge_target"
			token := rig.personToken(reader, "PRIV")
			requireStatus(t, rig.subscribe(t, token, reader), http.StatusOK, "the reader's registration")
			rig.placeElsewhere(t, target, "INFRA", "PRIV", "SECRET")
			read := func(path string) *httptest.ResponseRecorder { return rig.call(t, http.MethodGet, token, path, "") }
			requireProjectsKey(t, sessionAnswerRows(t, read, target), tc.want)
		})
	}
}
