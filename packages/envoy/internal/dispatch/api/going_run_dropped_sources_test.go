package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestADeletionOnALaterPageOfEventsTakesBackTheSource(t *testing.T) {
	t.Parallel()
	const pattern = "/api/v2/issues/{key}/events"
	list := &goingSourceList{}
	page := func(path, body string) {
		t.Helper()
		read := make(goingSources)
		_, dropped := read.readFrom(pattern, path, []byte(body))
		list.record(read, dropped)
	}
	page("/api/v2/issues/FERRY-1/events?limit=1&offset=0",
		`{"items":[{"type":"comment.written","payload":{"id":"c1"}}],"total":2}`)
	first, err := list.take()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(first), "c1") {
		t.Fatalf("the first page saved %s, want the comment it says was written", first)
	}
	page("/api/v2/issues/FERRY-1/events?limit=1&offset=1",
		`{"items":[{"type":"comment.deleted","payload":{"id":"c1"}}],"total":2}`)
	if list.all()[goingSource{sourceComment, "c1"}] {
		t.Error("a comment the later page says was deleted is still a source of the answer")
	}
	second, err := list.take()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(second), `"dropped"`) || !strings.Contains(string(second), "c1") {
		t.Errorf("the second page saved %s, want the deletion in it", second)
	}
}

func TestASavedDeletionTakesBackASourceSavedBeforeIt(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	written := dispatchRequest(t, w.alice, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "The winter timetable waits for the harbour."}, "")
	requireCommandStatus(t, "comment on the issue", written, http.StatusCreated)
	comment := decodeBody[struct {
		ID string `json:"id"`
	}](t, written).ID
	requireCommandStatus(t, "delete the comment", dispatchRequest(t, w.alice, http.MethodDelete, "/api/v1/comments/"+comment, nil, ""), http.StatusOK)

	c := w.converse(t, w.alice)
	c.ask(t, "what is "+issue+" about", "The winter timetable is on its way.", &scriptedDecisions{})
	run := c.last
	if _, err := w.db.Pool.Exec(t.Context(), `delete from going_run_steps where run_id = $1::uuid`, run); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Pool.Exec(t.Context(), `insert into going_run_steps (run_id, step, kind, body, note)
		values ($1::uuid, 1, $2, jsonb_build_object('made_from', jsonb_build_object('comment', jsonb_build_array($3::text))), 'Noted what was read')`,
		run, agentwire.StepModel, comment); err != nil {
		t.Fatal(err)
	}
	reader := model.Actor{Kind: "user", ID: commandWitnessAlice, Credential: personCredential, Proven: true}
	hidden, err := w.server.hidesRunWords(t.Context(), reader, run)
	if err != nil {
		t.Fatal(err)
	}
	if !hidden {
		t.Fatal("a run made from a comment that nobody may read is shown, so this test can say nothing about a deletion")
	}
	if _, err := w.db.Pool.Exec(t.Context(), `insert into going_run_steps (run_id, step, kind, body, note)
		values ($1::uuid, 2, $2, jsonb_build_object('dropped', jsonb_build_object('comment', jsonb_build_array($3::text))), 'Noted what was read')`,
		run, agentwire.StepModel, comment); err != nil {
		t.Fatal(err)
	}
	if hidden, err = w.server.hidesRunWords(t.Context(), reader, run); err != nil {
		t.Fatal(err)
	}
	if hidden {
		t.Error("a run whose later page saw the comment deleted still withholds its answer")
	}
}
