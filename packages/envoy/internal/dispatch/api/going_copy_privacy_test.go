package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestGoingCopiedTitleRequiresItsRecordedSourceProjectAfterItBecomesPrivate(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	issue := rig.issue(t, privateTestProject, "The copied launch title", nil)
	server := directServer(rig.deps)
	ctx := store.WithSystemWork(t.Context())
	question, err := server.recordGoingRequest(ctx, model.Actor{Kind: "user", ID: "bob"}, brokerTestProject, "Explain the named issue")
	if err != nil {
		t.Fatal(err)
	}
	caller := model.BrowserActor("bob")
	hits, err := server.goingNamed(question.ID, "", caller)(ctx, []string{issue})
	if err != nil || len(hits) != 1 || hits[0].Title != "The copied launch title" {
		t.Fatalf("named title = %+v, %v; want the real source title", hits, err)
	}
	if _, err := appendGoingEvent(ctx, rig.database.Pool, question.ID, going.Text(hits[0].Title)); err != nil {
		t.Fatal(err)
	}
	if _, err := endGoingRun(ctx, rig.database.Pool, question.ID, going.End(1, 1)); err != nil {
		t.Fatal(err)
	}
	path := "/api/v2/going-requests/" + question.ID + "/stream"
	control := rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), "bob"))
	requireTaken(t, "read the copied public title", control, http.StatusOK)
	if !strings.Contains(control.Body.String(), "The copied launch title") {
		t.Fatalf("the stream did not return the copied title: %s", control.Body)
	}
	captured := func() string {
		t.Helper()
		var held, project string
		var copied []string
		if err := rig.database.Pool.QueryRow(t.Context(), `select jsonb_build_object('request', to_jsonb(r), 'frames',
			(select jsonb_agg(to_jsonb(e) order by sequence) from going_events e where request_id=r.id))::text,
			project_key, copied_project_keys from going_requests r where id=$1::uuid`, question.ID).Scan(&held, &project, &copied); err != nil ||
			project != brokerTestProject || !slices.Equal(copied, []string{privateTestProject}) {
			t.Fatalf("recorded title protection project=%q copied=%v error=%v", project, copied, err)
		}
		return held
	}
	snapshot := captured()
	rig.makePrivate(t)
	if held := captured(); held != snapshot {
		t.Fatalf("making the source project private changed the recorded question or frames\nbefore: %s\nafter: %s", snapshot, held)
	}
	hidden := rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), "bob"))
	missing := rig.serve(withPerson(brokerRequest(t, http.MethodGet, "/api/v2/going-requests/"+missingResult+"/stream", nil, "", ""), "bob"))
	if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
		t.Fatalf("copied title after its source project becomes private = %d %s; missing = %d %s", hidden.Code, hidden.Body, missing.Code, missing.Body)
	}
	request := storetest.Request(t, rig.database)
	var count int
	if err := request.Pool.QueryRow(store.WithViewer(t.Context(), store.Viewer{Person: "bob", Sees: []string{brokerTestProject}, Open: true}),
		`select count(*) from going_events where request_id=$1::uuid`, question.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("raw copied frames = %d, %v; want none", count, err)
	}
	accessWrite(t, rig.database, "give the original asker access to the recorded source", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, "bob", model.BrowserActor(brokerTestPerson))
		return err
	})
	allowed := rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), "bob"))
	requireTaken(t, "read the copied title with source access", allowed, http.StatusOK)
	if !strings.Contains(allowed.Body.String(), "The copied launch title") {
		t.Fatalf("the authorized stream lost the recorded title: %s", allowed.Body)
	}
	if err := request.Pool.QueryRow(store.WithViewer(t.Context(), store.Viewer{Person: "bob", Sees: []string{brokerTestProject, privateTestProject}, Open: true}),
		`select count(*) from going_events where request_id=$1::uuid`, question.ID).Scan(&count); err != nil || count != 2 {
		t.Fatalf("authorized copied frames = %d, %v; want the text and end frames", count, err)
	}
}
