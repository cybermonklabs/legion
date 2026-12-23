//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
)

func init() { registerEngineContractCase("obligations", testEngineAskObligations) }

func testEngineAskObligations(t *testing.T) {
	r := startEngineContract(t)
	d := r.startDispatch()
	tap := r.startTap(true)
	working := createScratchDispatchIssue(t, d.base, "legion")
	person, architect := r.token("person", "LEGION"), r.token("architect", "LEGION")
	session := r.caller(architect).Session
	call := func(method, route string, input any, who func(*http.Request), want int, out any) {
		t.Helper()
		code, body := dispatchAnswerWith(t, d.base, method, route, input, who)
		if code != want {
			t.Fatalf("%s %s: got HTTP %d, want %d: %s", method, route, code, want, body)
		}
		if out != nil {
			if err := json.Unmarshal(body, out); err != nil {
				t.Fatal(err)
			}
		}
	}
	var parked struct {
		Key string `json:"key"`
	}
	call(http.MethodPost, "/api/v1/issues", map[string]any{"project": "LEGION", "title": "A parked question"}, signedInAsThePerson, http.StatusCreated, &parked)
	if parked.Key == "" || parked.Key == working {
		t.Fatal("the rig did not create a separate parked issue")
	}
	pool, err := pgx.Connect(t.Context(), d.database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close(t.Context())
	for _, row := range []struct{ key, state, mode string }{{working, "in_progress", "a1"}, {parked.Key, "backlog", "a2"}} {
		if _, err := pool.Exec(t.Context(), `update issues set mode = $3, status = $2 where key = $1`, row.key, row.state, row.mode); err != nil {
			t.Fatal(err)
		}
		path := "/api/v2/issues/" + row.key
		var ask struct {
			ID string `json:"id"`
		}
		call(http.MethodPost, path+"/asks", map[string]any{
			"question": "Continue this work?", "options": []any{map[string]any{"label": "Yes"}},
			"actor": map[string]string{"kind": "session", "id": session},
		}, architect, http.StatusCreated, &ask)
		const constraint = `alter table work_obligations `
		if _, err := pool.Exec(t.Context(), constraint+`add constraint rig_no_answer_obligation check (kind <> 'ask_answer') not valid`); err != nil {
			t.Fatal(err)
		}
		answerPath := "/api/v2/asks/" + ask.ID + "/state"
		answer := map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}
		call(http.MethodPut, answerPath, answer, person, http.StatusInternalServerError, nil)
		var state struct {
			State string `json:"state"`
		}
		call(http.MethodGet, "/api/v2/asks/"+ask.ID, nil, person, http.StatusOK, &state)
		if state.State != "open" {
			t.Fatalf("%s: failed obligation left ask %s", row.key, state.State)
		}
		if _, err := pool.Exec(t.Context(), constraint+`drop constraint rig_no_answer_obligation`); err != nil {
			t.Fatal(err)
		}
		call(http.MethodPut, answerPath, answer, person, http.StatusOK, &state)
		if state.State != "answered" {
			t.Fatalf("%s: successful answer left ask %s", row.key, state.State)
		}
		var record engineevent.EngineWorkRecord
		call(http.MethodGet, path+"/work-record", nil, person, http.StatusOK, &record)
		if len(record.Answers) != 1 || len(record.Obligations) != 1 || record.Custodian != nil ||
			record.Answers[0].AskID != ask.ID || record.Answers[0].AskerSession != session ||
			record.Answers[0].ObligationID == nil || *record.Answers[0].ObligationID != record.Obligations[0].ObligationID {
			t.Fatalf("%s: no answer and matching obligation without a custodian: %+v", row.key, record)
		}
		subject := "notifications.dispatch.engine.LEGION." + row.key + "."
		answered := tap.await(subject+"ask.answered", "")
		opened := tap.await(subject+"work.obligation_opened", "")
		if !slices.Equal(answered.PayloadKeys, []string{"ask_id", "asker_session", "obligation_id"}) ||
			!slices.Equal(opened.PayloadKeys, []string{"deadline", "obligation_id", "owed_since"}) {
			t.Fatalf("%s: unexpected engine projection: %+v / %+v", row.key, answered.PayloadKeys, opened.PayloadKeys)
		}
		var status string
		var events int
		if err := pool.QueryRow(t.Context(), `select status,
			(select count(*) from events where issue_key = $1 and type = 'issue.status_changed')
			from issues where key = $1`, row.key).Scan(&status, &events); err != nil {
			t.Fatal(err)
		}
		if status != row.state || events != 0 {
			t.Fatalf("%s: answer changed status to %s and wrote %d status events", row.key, status, events)
		}
	}
}
