package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestGoingQuestionAndFramesKeepTheirProjectOnBothMountedVersions(t *testing.T) {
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
	read := func(path string) string {
		t.Helper()
		response := rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), "bob"))
		requireTaken(t, "read the visible question's frames", response, http.StatusOK)
		if !strings.Contains(response.Body.String(), "Keep the launch private") {
			t.Fatalf("visible stream lacks its text: %s", response.Body)
		}
		return response.Body.String()
	}
	for _, prefix := range []string{"/api/v1/going/requests/", "/api/v2/going-requests/"} {
		read(prefix + question.ID + "/stream")
	}
	rig.makePrivate(t)
	for _, prefix := range []string{"/api/v1/going/requests/", "/api/v2/going-requests/"} {
		hidden := rig.serve(withPerson(brokerRequest(t, http.MethodGet, prefix+question.ID+"/stream", nil, "", ""), "bob"))
		missing := rig.serve(withPerson(brokerRequest(t, http.MethodGet, prefix+missingResult+"/stream", nil, "", ""), "bob"))
		if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
			t.Errorf("%s hidden = %d %s; missing = %d %s", prefix, hidden.Code, hidden.Body, missing.Code, missing.Body)
		}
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
