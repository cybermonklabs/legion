package api

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAbsentHeldProjectGoingKeepsAuthorOnlyReadsAndNoProjectPrivacy(t *testing.T) {
	t.Parallel()
	const answerText = "Observed answer under a missing held project."
	answerer := &fakeAnswerer{frames: []going.Event{
		going.Text(answerText),
		going.End(7, 0),
	}}
	rig := newBrokerTokenRigOn(t, testServerOptions{answerer: answerer})
	caller := newBrokerCaller(t)
	const token = "a-token-holding-missing-brk"
	rig.broker.Says(token, liveNamedToken(caller.jkt))
	seedMember(t, rig.database, rig.deps, brokerTestPerson, "full", "")
	seedMember(t, rig.database, rig.deps, "carol@example.com", "full", "")
	seedMember(t, rig.database, rig.deps, "dave@example.com", "restricted", "")

	var brkExists bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select exists (select 1 from projects where key = $1)`, brokerTestProject).Scan(&brkExists); err != nil || brkExists {
		t.Fatalf("fixture project %s exists=%t (%v), want absent", brokerTestProject, brkExists, err)
	}

	response := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/going-requests", token, map[string]any{
		"words": "What is going on across Dispatch?",
	}))
	if response.Code != http.StatusCreated {
		t.Fatalf("POST /api/v2/going-requests with absent held project: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	created := decodeBody[askedRun](t, response)
	if created.Project != "" {
		t.Fatalf("created request project = %q, want empty", created.Project)
	}

	var storedProject, storedOwner, writerProject, writerOrigin string
	var storedParties []string
	var writerDecides bool
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select coalesce(project_key, ''), coalesce(owner, ''), parties, coalesce(writer_project, ''), writer_decides, coalesce(writer_origin, '')
		from going_requests where id = $1::uuid
	`, created.ID).Scan(&storedProject, &storedOwner, &storedParties, &writerProject, &writerDecides, &writerOrigin); err != nil {
		t.Fatal(err)
	}
	if storedProject != "" || storedOwner != "session:"+brokerTestSession || !slices.Equal(storedParties, []string{"person:" + brokerTestPerson}) ||
		writerProject != brokerTestProject || !writerDecides || writerOrigin != "missing-project" {
		t.Fatalf("stored going_request project=%q owner=%q parties=%q writer_project=%q writer_decides=%t writer_origin=%q, want no project, the session as owner, its person as the only party, origin=missing-project",
			storedProject, storedOwner, storedParties, writerProject, writerDecides, writerOrigin)
	}

	goingRoutesRig{handler: rig.handler, server: rig.served, database: rig.database}.awaitTerminal(t, created.ID)

	streamPath := "/api/v2/going-requests/" + created.ID + "/stream"
	refsPath := "/api/v1/references?to=" + url.QueryEscape("dispatch://interaction/"+created.ID)

	for _, surface := range []string{streamPath, refsPath} {
		own := rig.serve(caller.presenting(t, http.MethodGet, surface, token, nil))
		if own.Code != http.StatusOK || !strings.Contains(own.Body.String(), answerText) {
			t.Fatalf("author GET %s: status=%d body=%s, want 200 containing answer", surface, own.Code, own.Body.String())
		}
		for _, other := range []string{"carol@example.com", "dave@example.com"} {
			denied := rig.serve(withPerson(brokerRequest(t, http.MethodGet, surface, nil, "", ""), other))
			if denied.Code != http.StatusNotFound || strings.Contains(denied.Body.String(), answerText) {
				t.Fatalf("non-author %s GET %s: status=%d body=%s, want 404 without answer text", other, surface, denied.Code, denied.Body.String())
			}
		}
	}

	requests := storetest.Request(t, rig.database)
	countRow := func(viewer store.Viewer) int {
		t.Helper()
		var n int
		if err := requests.Pool.QueryRow(store.WithViewer(t.Context(), viewer), `select count(*) from going_requests where id = $1::uuid`, created.ID).Scan(&n); err != nil {
			t.Fatalf("count going_requests as %+v: %v", viewer, err)
		}
		return n
	}
	if n := countRow(store.Viewer{Person: brokerTestPerson, Open: false}); n != 1 {
		t.Fatalf("limited author party count = %d, want 1", n)
	}
	if n := countRow(store.Viewer{Person: "dave@example.com", Open: false}); n != 0 {
		t.Fatalf("limited non-party raw count = %d, want 0", n)
	}
}
