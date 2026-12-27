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
<<<<<<< 05a4f6ee
	const prefix = "/api/v2/going-requests/"
	read(prefix + question.ID + "/stream")
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	for _, prefix := range []string{"/api/v1/going/requests/", "/api/v2/going-requests/"} {
		read(prefix + question.ID + "/stream")
	}
=======
	visible := stream(question.ID)
	requireTaken(t, "read the visible question's frames", visible, http.StatusOK)
	if !strings.Contains(visible.Body.String(), "Keep the launch private") {
		t.Fatalf("visible stream lacks its text: %s", visible.Body)
	}
>>>>>>> origin/legion/i19-e812
	rig.makePrivate(t)
<<<<<<< 05a4f6ee
	hidden := rig.serve(withPerson(brokerRequest(t, http.MethodGet, prefix+question.ID+"/stream", nil, "", ""), "bob"))
	missing := rig.serve(withPerson(brokerRequest(t, http.MethodGet, prefix+missingResult+"/stream", nil, "", ""), "bob"))
	if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
		t.Errorf("%s hidden = %d %s; missing = %d %s", prefix, hidden.Code, hidden.Body, missing.Code, missing.Body)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	for _, prefix := range []string{"/api/v1/going/requests/", "/api/v2/going-requests/"} {
		hidden := rig.serve(withPerson(brokerRequest(t, http.MethodGet, prefix+question.ID+"/stream", nil, "", ""), "bob"))
		missing := rig.serve(withPerson(brokerRequest(t, http.MethodGet, prefix+missingResult+"/stream", nil, "", ""), "bob"))
		if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
			t.Errorf("%s hidden = %d %s; missing = %d %s", prefix, hidden.Code, hidden.Body, missing.Code, missing.Body)
		}
=======
	hidden, missing := stream(question.ID), stream(missingResult)
	if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
		t.Errorf("hidden = %d %s; missing = %d %s", hidden.Code, hidden.Body, missing.Code, missing.Body)
>>>>>>> origin/legion/i19-e812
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
