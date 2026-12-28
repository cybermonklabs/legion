package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestGoingQuestionAndFramesKeepTheirProject(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	ctx := store.WithSystemWork(t.Context())
	question, err := directServer(rig.deps).recordGoingRequest(ctx, model.Actor{Kind: "user", ID: "bob"}, privateTestProject, "The private launch plan")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := appendGoingEvent(ctx, rig.database.Pool, question.ID, going.Text("Keep the launch private")); err != nil {
		t.Fatal(err)
	}
	if _, err := endGoingRun(ctx, rig.database.Pool, question.ID, going.End(1, 1)); err != nil {
		t.Fatal(err)
	}
	stream := func(id string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.serve(withPerson(brokerRequest(t, http.MethodGet, "/api/v2/going-requests/"+id+"/stream", nil, "", ""), "bob"))
	}
	visible := stream(question.ID)
	requireTaken(t, "read the visible question's frames", visible, http.StatusOK)
	if !strings.Contains(visible.Body.String(), "Keep the launch private") {
		t.Fatalf("visible stream lacks its text: %s", visible.Body)
	}
	rig.makePrivate(t)
	hidden, missing := stream(question.ID), stream(missingResult)
	if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
		t.Errorf("hidden = %d %s; missing = %d %s", hidden.Code, hidden.Body, missing.Code, missing.Body)
	}
	requests := storetest.Request(t, rig.database)
	for _, table := range []struct{ name, column string }{{"going_requests", "id"}, {"going_events", "request_id"}} {
		var count int
		if err := requests.Pool.QueryRow(store.WithViewer(t.Context(), store.Viewer{Person: "bob", Sees: []string{brokerTestProject}, Open: true}),
			`select count(*) from `+table.name+` where `+table.column+`=$1::uuid`, question.ID).Scan(&count); err != nil || count != 0 {
			t.Errorf("raw %s returned %d, %v; want no hidden rows", table.name, count, err)
		}
	}
}
