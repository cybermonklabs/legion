package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// askWire decodes the wire members relevant to R1 directly from a JSON ask
// object so tests assert the exact wire JSON keys and values.
type askWire struct {
	ID              string  `json:"id"`
	WaitingOnPerson string  `json:"waiting_on_person"`
	WaitingOnSource string  `json:"waiting_on_source"`
	AskedOf         *string `json:"asked_of"`
	AskedOfBy       *string `json:"asked_of_by"`
	EditedAt        *string `json:"edited_at"`
}

// wantAskSource is the expected R1 state of one ask on the wire.
type wantAskSource struct {
	label     string
	person    string
	source    string
	askedOf   string // empty means nil
	askedOfBy string // empty means nil
}

func assertAskWire(t *testing.T, where string, got askWire, want wantAskSource) {
	t.Helper()
	if got.WaitingOnPerson != want.person {
		t.Errorf("%s (%s): waiting_on_person = %q, want %q", where, want.label, got.WaitingOnPerson, want.person)
	}
	if got.WaitingOnSource != want.source {
		t.Errorf("%s (%s): waiting_on_source = %q, want %q", where, want.label, got.WaitingOnSource, want.source)
	}
	gotAskedOf := ""
	if got.AskedOf != nil {
		gotAskedOf = *got.AskedOf
	}
	if gotAskedOf != want.askedOf {
		t.Errorf("%s (%s): asked_of = %q, want %q", where, want.label, gotAskedOf, want.askedOf)
	}
	gotAskedOfBy := ""
	if got.AskedOfBy != nil {
		gotAskedOfBy = *got.AskedOfBy
	}
	if gotAskedOfBy != want.askedOfBy {
		t.Errorf("%s (%s): asked_of_by = %q, want %q", where, want.label, gotAskedOfBy, want.askedOfBy)
	}
}

// seededFiveAskSources holds the two issues and five open block asks that cover
// every R1 source case on the wire:
//   - named: asked_of set with no hand-on (asked_of_by nil) -> asked_of
//   - handedOn: handed on to bob by alice -> asked_of
//   - handedBack: handed on to bob then handed back to alice -> assignee
//   - assignee: untouched ask on alice's issue -> assignee
//   - defaultAssignee: untouched ask on an unassigned issue -> default_assignee
type seededFiveAskSources struct {
	project         string
	assignedIssue   string
	assignedSpecID  string
	unassignedIssue string
	namedID         string
	handedOnID      string
	handedBackID    string
	assigneeID      string
	defaultID       string
	wants           map[string]wantAskSource
	assignedWants   map[string]wantAskSource
	unassignedWants map[string]wantAskSource
}

func seedFiveAskSources(t *testing.T, handler http.Handler, database *store.Store, project string) seededFiveAskSources {
	t.Helper()
	assignedSpec := "Assigned spec\n\n" +
		":::ask{#named urgency=\"med\" multiple=\"false\"}\nNamed ask?\n:::\n\n" +
		":::ask{#handed-on urgency=\"med\" multiple=\"false\"}\nHanded on ask?\n:::\n\n" +
		":::ask{#handed-back urgency=\"med\" multiple=\"false\"}\nHanded back ask?\n:::\n\n" +
		":::ask{#assignee urgency=\"med\" multiple=\"false\"}\nAssignee ask?\n:::\n"
	assigned := createInteractionIssue(t, handler, project, "Assigned issue", assignedSpec)
	// Move project default to bob so issue assignee (alice) and project default (bob) differ.
	putDefaultAssignee(t, handler, project, "bob")

	unassignedSpec := "Unassigned spec\n\n" +
		":::ask{#default urgency=\"med\" multiple=\"false\"}\nDefault ask?\n:::\n"
	unassigned := specIssue(t, handler, project, "Unassigned issue", unassignedSpec)

	awaitIndexedAskBlock(t, handler, assigned.PrimaryArtifactID, "named", "Named ask?")
	awaitIndexedAskBlock(t, handler, assigned.PrimaryArtifactID, "handed-on", "Handed on ask?")
	awaitIndexedAskBlock(t, handler, assigned.PrimaryArtifactID, "handed-back", "Handed back ask?")
	awaitIndexedAskBlock(t, handler, assigned.PrimaryArtifactID, "assignee", "Assignee ask?")
	awaitIndexedAskBlock(t, handler, unassigned.PrimaryArtifactID, "default", "Default ask?")

	namedID := blockAskOf(t, handler, assigned.PrimaryArtifactID, "named")
	handedOnID := blockAskOf(t, handler, assigned.PrimaryArtifactID, "handed-on")
	handedBackID := blockAskOf(t, handler, assigned.PrimaryArtifactID, "handed-back")
	assigneeID := blockAskOf(t, handler, assigned.PrimaryArtifactID, "assignee")
	defaultID := blockAskOf(t, handler, unassigned.PrimaryArtifactID, "default")

	// Test-only seed of the named-with-no-hand-on state (no producer sets asked_of without asked_of_by).
	if _, err := database.Pool.Exec(context.Background(), `update asks set asked_of = 'bob' where id = $1`, namedID); err != nil {
		t.Fatalf("seed named ask asked_of: %v", err)
	}
	handAskOn(t, handler, handedOnID, "bob", "alice")
	handAskOn(t, handler, handedBackID, "bob", "alice")
	handAskOn(t, handler, handedBackID, "alice", "alice")

	assignedWants := map[string]wantAskSource{
		namedID:      {label: "named", person: "bob", source: "asked_of", askedOf: "bob"},
		handedOnID:   {label: "handed-on", person: "bob", source: "asked_of", askedOf: "bob", askedOfBy: "alice"},
		handedBackID: {label: "handed-back", person: "alice", source: "assignee", askedOfBy: "alice"},
		assigneeID:   {label: "assignee", person: "alice", source: "assignee"},
	}
	unassignedWants := map[string]wantAskSource{
		defaultID: {label: "default", person: "bob", source: "default_assignee"},
	}
	wants := map[string]wantAskSource{}
	for id, want := range assignedWants {
		wants[id] = want
	}
	for id, want := range unassignedWants {
		wants[id] = want
	}
	return seededFiveAskSources{
		project:         project,
		assignedIssue:   assigned.Key,
		assignedSpecID:  assigned.PrimaryArtifactID,
		unassignedIssue: unassigned.Key,
		namedID:         namedID,
		handedOnID:      handedOnID,
		handedBackID:    handedBackID,
		assigneeID:      assigneeID,
		defaultID:       defaultID,
		wants:           wants,
		assignedWants:   assignedWants,
		unassignedWants: unassignedWants,
	}
}

func assertAskMap(t *testing.T, where string, got []askWire, wants map[string]wantAskSource) {
	t.Helper()
	byID := make(map[string]askWire, len(got))
	for _, row := range got {
		byID[row.ID] = row
	}
	for id, want := range wants {
		row, ok := byID[id]
		if !ok {
			t.Errorf("%s: missing ask %s (%s)", where, id, want.label)
			continue
		}
		assertAskWire(t, where, row, want)
	}
}

func mustStatus(t *testing.T, where string, resp *httptest.ResponseRecorder, want int) {
	t.Helper()
	if resp.Code != want {
		t.Fatalf("%s: status=%d, want %d: %s", where, resp.Code, want, resp.Body.String())
	}
}

// TestEveryAskAnswerCarriesTheSourceOfItsPerson walks every route body through
// walkRouteShapeBodies for every answer carrying model.Ask or openAsk, compares
// the discovered (method, route, status, part, type) rows with the literal list
// below, and drives every listed read and write to assert waiting_on_source.
func TestEveryAskAnswerCarriesTheSourceOfItsPerson(t *testing.T) {
	t.Parallel()

	askType := reflect.TypeFor[model.Ask]()
	openAskType := reflect.TypeFor[openAsk]()

	var discovered []routeBodyKey
	for _, entry := range walkRouteShapeBodies() {
		if wireTypeReaches(entry.BodyType, askType, openAskType) {
			discovered = append(discovered, entry.Key)
		}
	}

	listed := []routeBodyKey{
		{Method: http.MethodPost, Route: "/api/v1/artifacts/{id}/approval-requests", Status: http.StatusOK, Part: "Also.Body", Type: "api.approvalRequestResponse"},
		{Method: http.MethodPost, Route: "/api/v1/artifacts/{id}/approval-requests", Status: http.StatusCreated, Part: "Response", Type: "api.approvalRequestResponse"},
		{Method: http.MethodGet, Route: "/api/v1/artifacts/{id}/asks", Status: http.StatusOK, Part: "Response", Type: "[]api.shapedAsk"},
		{Method: http.MethodPost, Route: "/api/v1/artifacts/{id}/asks", Status: http.StatusCreated, Part: "Response", Type: "api.shapedAsk"},
		{Method: http.MethodGet, Route: "/api/v1/asks/open", Status: http.StatusOK, Part: "Response", Type: "api.openAsksResponse"},
		{Method: http.MethodGet, Route: "/api/v1/asks/{id}", Status: http.StatusOK, Part: "Response", Type: "api.askRead"},
		{Method: http.MethodPatch, Route: "/api/v1/asks/{id}", Status: http.StatusOK, Part: "Response", Type: "api.shapedAsk"},
		{Method: http.MethodPost, Route: "/api/v1/asks/{id}/answer", Status: http.StatusOK, Part: "Response", Type: "api.shapedAsk"},
		{Method: http.MethodPut, Route: "/api/v1/asks/{id}/asked-of", Status: http.StatusOK, Part: "Response", Type: "api.shapedAsk"},
		{Method: http.MethodPost, Route: "/api/v1/asks/{id}/decline", Status: http.StatusOK, Part: "Response", Type: "api.shapedAsk"},
		{Method: http.MethodPost, Route: "/api/v1/asks/{id}/resolve", Status: http.StatusOK, Part: "Response", Type: "api.shapedAsk"},
		{Method: http.MethodGet, Route: "/api/v1/inbox", Status: http.StatusOK, Part: "Response", Type: "[]api.inboxAsk"},
		{Method: http.MethodGet, Route: "/api/v1/issues/{key}", Status: http.StatusOK, Part: "Response", Type: "api.issueDetail"},
		{Method: http.MethodGet, Route: "/api/v1/issues/{key}/asks", Status: http.StatusOK, Part: "Also.Body", Type: "api.askThreadPage"},
		{Method: http.MethodGet, Route: "/api/v1/issues/{key}/asks", Status: http.StatusOK, Part: "Response", Type: "[]api.issueAskRow"},
		{Method: http.MethodPost, Route: "/api/v1/issues/{key}/asks", Status: http.StatusCreated, Part: "Response", Type: "api.shapedAsk"},
		{Method: http.MethodGet, Route: "/api/v1/issues/{key}/decisions", Status: http.StatusOK, Part: "Response", Type: "api.issueDecisions"},
		{Method: http.MethodPost, Route: "/api/v2/artifacts/{id}/approval-requests", Status: http.StatusOK, Part: "Also.Body", Type: "api.approvalRequestV2"},
		{Method: http.MethodPost, Route: "/api/v2/artifacts/{id}/approval-requests", Status: http.StatusCreated, Part: "Response", Type: "api.approvalRequestV2"},
		{Method: http.MethodGet, Route: "/api/v2/artifacts/{id}/asks", Status: http.StatusOK, Part: "Response", Type: "api.page[github.com/sjawhar/envoy/internal/dispatch/api.askV2]"},
		{Method: http.MethodPost, Route: "/api/v2/artifacts/{id}/asks", Status: http.StatusCreated, Part: "Response", Type: "api.askWriteV2"},
		{Method: http.MethodGet, Route: "/api/v2/asks", Status: http.StatusOK, Part: "Response", Type: "api.askListV2"},
		{Method: http.MethodGet, Route: "/api/v2/asks/{id}", Status: http.StatusOK, Part: "Response", Type: "api.askV2"},
		{Method: http.MethodPatch, Route: "/api/v2/asks/{id}", Status: http.StatusOK, Part: "Response", Type: "api.askWriteV2"},
		{Method: http.MethodPut, Route: "/api/v2/asks/{id}/state", Status: http.StatusOK, Part: "Response", Type: "api.askWriteV2"},
		{Method: http.MethodGet, Route: "/api/v2/issues/{key}", Status: http.StatusOK, Part: "Response", Type: "api.issueReadV2"},
		{Method: http.MethodGet, Route: "/api/v2/issues/{key}/asks", Status: http.StatusOK, Part: "Response", Type: "api.page[github.com/sjawhar/envoy/internal/dispatch/api.askV2]"},
		{Method: http.MethodPost, Route: "/api/v2/issues/{key}/asks", Status: http.StatusCreated, Part: "Response", Type: "api.askWriteV2"},
		{Method: http.MethodGet, Route: "/api/v2/issues/{key}/decisions", Status: http.StatusOK, Part: "Response", Type: "api.issueDecisionsV2"},
	}

	discoveredSet := map[routeBodyKey]bool{}
	for _, key := range discovered {
		discoveredSet[key] = true
	}
	listedSet := map[routeBodyKey]bool{}
	for _, key := range listed {
		listedSet[key] = true
	}
	for _, key := range discovered {
		if !listedSet[key] {
			t.Errorf("walkRouteShapeBodies found ask-carrying answer %s, which is not in the inventory list", key)
		}
	}
	for _, key := range listed {
		if !discoveredSet[key] {
			t.Errorf("inventory list names %s, which walkRouteShapeBodies did not find", key)
		}
	}
	if t.Failed() {
		return
	}

	handler, database := newTestHandlerWithStore(t)
	seed := seedFiveAskSources(t, handler, database, "INV")

	// Project document with two states: default_assignee and handed-on.
	doc := createProjectDocument(t, handler, "INV", "Design notes", "# Design notes\n")
	docDefaultResp := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+doc.ID+"/asks", map[string]any{
		"question": "Doc default?", "actor": sessionActor(),
	})
	mustStatus(t, "POST /api/v1/artifacts/{id}/asks (default)", docDefaultResp, http.StatusCreated)
	docDefaultAsk := decodeBody[askWire](t, docDefaultResp)
	assertAskWire(t, "POST /api/v1/artifacts/{id}/asks", docDefaultAsk, wantAskSource{
		label: "doc-default", person: "bob", source: "default_assignee",
	})

	docHandedResp := sessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+doc.ID+"/asks", map[string]any{
		"question": "Doc handed on?", "actor": sessionActor(),
	})
	mustStatus(t, "POST /api/v2/artifacts/{id}/asks (default)", docHandedResp, http.StatusCreated)
	docHandedAsk := decodeBody[askWire](t, docHandedResp)
	assertAskWire(t, "POST /api/v2/artifacts/{id}/asks", docHandedAsk, wantAskSource{
		label: "doc-default-v2", person: "bob", source: "default_assignee",
	})
	handAskOn(t, handler, docHandedAsk.ID, "alice", "alice")

	docWants := map[string]wantAskSource{
		docDefaultAsk.ID: {label: "doc-default", person: "bob", source: "default_assignee"},
		docHandedAsk.ID:  {label: "doc-handed-on", person: "alice", source: "asked_of", askedOf: "alice", askedOfBy: "alice"},
	}

	// --- Reads covering all five cases across both issues ---

	// GET /api/v1/inbox
	resp := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
	mustStatus(t, "GET /api/v1/inbox", resp, http.StatusOK)
	assertAskMap(t, "GET /api/v1/inbox", decodeBody[[]askWire](t, resp), seed.wants)

	// GET /api/v1/asks/open (openAsk shape has no asked_of/asked_of_by)
	resp = dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/open?project=INV", nil, "alice")
	mustStatus(t, "GET /api/v1/asks/open", resp, http.StatusOK)
	openRows := decodeBody[struct {
		Asks []askWire `json:"asks"`
	}](t, resp).Asks
	openByID := make(map[string]askWire, len(openRows))
	for _, row := range openRows {
		openByID[row.ID] = row
	}
	for id, want := range seed.wants {
		row, ok := openByID[id]
		if !ok {
			t.Errorf("GET /api/v1/asks/open: missing ask %s (%s)", id, want.label)
			continue
		}
		if row.WaitingOnPerson != want.person || row.WaitingOnSource != want.source {
			t.Errorf("GET /api/v1/asks/open (%s): person=%q source=%q, want %q %q",
				want.label, row.WaitingOnPerson, row.WaitingOnSource, want.person, want.source)
		}
	}

	// GET /api/v1/asks/{id} and GET /api/v2/asks/{id}
	for id, want := range seed.wants {
		resp = dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+id, nil, "alice")
		mustStatus(t, "GET /api/v1/asks/{id}", resp, http.StatusOK)
		assertAskWire(t, "GET /api/v1/asks/{id}", decodeBody[struct {
			Ask askWire `json:"ask"`
		}](t, resp).Ask, want)

		resp = dispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+id, nil, "alice")
		mustStatus(t, "GET /api/v2/asks/{id}", resp, http.StatusOK)
		assertAskWire(t, "GET /api/v2/asks/{id}", decodeBody[askWire](t, resp), want)
	}

	// GET /api/v1/issues/{key} (issueDetail.open_asks) and GET /api/v2/issues/{key}?include=open_asks
	for _, pair := range []struct {
		key   string
		wants map[string]wantAskSource
	}{
		{seed.assignedIssue, seed.assignedWants},
		{seed.unassignedIssue, seed.unassignedWants},
	} {
		resp = dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+pair.key, nil, "alice")
		mustStatus(t, "GET /api/v1/issues/"+pair.key, resp, http.StatusOK)
		assertAskMap(t, "GET /api/v1/issues/{key}", decodeBody[struct {
			OpenAsks []askWire `json:"open_asks"`
		}](t, resp).OpenAsks, pair.wants)

		resp = dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+pair.key+"?include=open_asks", nil, "alice")
		mustStatus(t, "GET /api/v2/issues/"+pair.key, resp, http.StatusOK)
		assertAskMap(t, "GET /api/v2/issues/{key}", decodeBody[struct {
			OpenAsks []askWire `json:"open_asks"`
		}](t, resp).OpenAsks, pair.wants)

		// GET /api/v1/issues/{key}/asks (list)
		resp = dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+pair.key+"/asks", nil, "alice")
		mustStatus(t, "GET /api/v1/issues/"+pair.key+"/asks", resp, http.StatusOK)
		assertAskMap(t, "GET /api/v1/issues/{key}/asks", decodeBody[[]askWire](t, resp), pair.wants)

		// GET /api/v1/issues/{key}/asks?order=activity (askThreadPage)
		resp = dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+pair.key+"/asks?order=activity", nil, "alice")
		mustStatus(t, "GET /api/v1/issues/"+pair.key+"/asks?order=activity", resp, http.StatusOK)
		assertAskMap(t, "GET /api/v1/issues/{key}/asks?order=activity", decodeBody[struct {
			Threads []askWire `json:"threads"`
		}](t, resp).Threads, pair.wants)

		// GET /api/v2/issues/{key}/asks (page[askV2])
		resp = dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+pair.key+"/asks", nil, "alice")
		mustStatus(t, "GET /api/v2/issues/"+pair.key+"/asks", resp, http.StatusOK)
		assertAskMap(t, "GET /api/v2/issues/{key}/asks", decodeBody[struct {
			Items []askWire `json:"items"`
		}](t, resp).Items, pair.wants)

		// GET /api/v1/issues/{key}/decisions (issueDecisions.open_questions)
		resp = dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+pair.key+"/decisions", nil, "alice")
		mustStatus(t, "GET /api/v1/issues/"+pair.key+"/decisions", resp, http.StatusOK)
		assertAskMap(t, "GET /api/v1/issues/{key}/decisions", decodeBody[struct {
			OpenQuestions []askWire `json:"open_questions"`
		}](t, resp).OpenQuestions, pair.wants)

		// GET /api/v2/issues/{key}/decisions?include=open_questions
		resp = dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+pair.key+"/decisions?include=open_questions", nil, "alice")
		mustStatus(t, "GET /api/v2/issues/"+pair.key+"/decisions", resp, http.StatusOK)
		assertAskMap(t, "GET /api/v2/issues/{key}/decisions", decodeBody[struct {
			OpenQuestions []askWire `json:"open_questions"`
		}](t, resp).OpenQuestions, pair.wants)
	}

	// GET /api/v2/asks
	resp = dispatchRequest(t, handler, http.MethodGet, "/api/v2/asks?project=INV", nil, "alice")
	mustStatus(t, "GET /api/v2/asks", resp, http.StatusOK)
	assertAskMap(t, "GET /api/v2/asks", decodeBody[struct {
		Items []askWire `json:"items"`
	}](t, resp).Items, seed.wants)

	// GET /api/v1/artifacts/{id}/asks and GET /api/v2/artifacts/{id}/asks (project document asks)
	resp = dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+doc.ID+"/asks", nil, "alice")
	mustStatus(t, "GET /api/v1/artifacts/{id}/asks", resp, http.StatusOK)
	assertAskMap(t, "GET /api/v1/artifacts/{id}/asks", decodeBody[[]askWire](t, resp), docWants)

	resp = dispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+doc.ID+"/asks", nil, "alice")
	mustStatus(t, "GET /api/v2/artifacts/{id}/asks", resp, http.StatusOK)
	assertAskMap(t, "GET /api/v2/artifacts/{id}/asks", decodeBody[struct {
		Items []askWire `json:"items"`
	}](t, resp).Items, docWants)

	// --- Writes ---

	// POST /api/v1/issues/{key}/asks and POST /api/v2/issues/{key}/asks (assignee and default_assignee)
	for _, target := range []struct {
		version string
		key     string
		want    wantAskSource
	}{
		{"v1", seed.assignedIssue, wantAskSource{label: "v1-create-assignee", person: "alice", source: "assignee"}},
		{"v1", seed.unassignedIssue, wantAskSource{label: "v1-create-default", person: "bob", source: "default_assignee"}},
		{"v2", seed.assignedIssue, wantAskSource{label: "v2-create-assignee", person: "alice", source: "assignee"}},
		{"v2", seed.unassignedIssue, wantAskSource{label: "v2-create-default", person: "bob", source: "default_assignee"}},
	} {
		path := "/api/" + target.version + "/issues/" + target.key + "/asks"
		resp = sessionRequest(t, handler, http.MethodPost, path, map[string]any{
			"question": "Created " + target.want.label + "?", "actor": sessionActor(),
		})
		mustStatus(t, "POST "+path, resp, http.StatusCreated)
		assertAskWire(t, "POST "+path, decodeBody[askWire](t, resp), target.want)
	}

	// POST /api/v1/artifacts/{id}/approval-requests (201 new, 200 standing, 201 renewed after hand-on)
	// and POST /api/v2/artifacts/{id}/approval-requests (201 new, 200 standing, 201 renewed after hand-on)
	for _, version := range []string{"v1", "v2"} {
		createdApp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "INV", "title": "Approval " + version, "spec": "# Spec\n", "assignee": "alice",
		}, "alice")
		mustStatus(t, "create approval issue "+version, createdApp, http.StatusCreated)
		issue := decodeBody[struct {
			Key               string `json:"key"`
			PrimaryArtifactID string `json:"primary_artifact_id"`
		}](t, createdApp)
		path := "/api/" + version + "/artifacts/" + issue.PrimaryArtifactID + "/approval-requests"
		// 201 new request -> assignee (alice)
		resp = sessionRequest(t, handler, http.MethodPost, path, map[string]any{"actor": sessionActor()})
		mustStatus(t, "POST "+path+" (201 new)", resp, http.StatusCreated)
		reqAsk := decodeBody[struct {
			Ask *askWire `json:"ask"`
		}](t, resp).Ask
		if reqAsk == nil {
			t.Fatalf("POST %s (201 new): answered nil ask", path)
		}
		assertAskWire(t, "POST "+path+" (201 new)", *reqAsk, wantAskSource{
			label: version + "-approval-new", person: "alice", source: "assignee",
		})
		// Hand the open approval ask on to bob.
		handAskOn(t, handler, reqAsk.ID, "bob", "alice")
		// 200 standing request while handed on -> asked_of (bob, by alice)
		resp = sessionRequest(t, handler, http.MethodPost, path, map[string]any{"actor": sessionActor()})
		mustStatus(t, "POST "+path+" (200 standing)", resp, http.StatusOK)
		standingAsk := decodeBody[struct {
			Ask *askWire `json:"ask"`
		}](t, resp).Ask
		if standingAsk == nil {
			t.Fatalf("POST %s (200 standing): answered nil ask", path)
		}
		assertAskWire(t, "POST "+path+" (200 standing)", *standingAsk, wantAskSource{
			label: version + "-approval-standing-handed-on", person: "bob", source: "asked_of", askedOf: "bob", askedOfBy: "alice",
		})
		// Human replies so turn moves to agent, then renew -> 201 with asked_of (bob, by alice)
		replyResp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{"ask_id": reqAsk.ID, "body": "Please clarify."}, "bob")
		mustStatus(t, "reply on approval "+version, replyResp, http.StatusCreated)
		resp = sessionRequest(t, handler, http.MethodPost, path, map[string]any{"actor": sessionActor()})
		mustStatus(t, "POST "+path+" (201 renewed)", resp, http.StatusCreated)
		renewedAsk := decodeBody[struct {
			Ask *askWire `json:"ask"`
		}](t, resp).Ask
		if renewedAsk == nil {
			t.Fatalf("POST %s (201 renewed): answered nil ask", path)
		}
		assertAskWire(t, "POST "+path+" (201 renewed)", *renewedAsk, wantAskSource{
			label: version + "-approval-renewed-handed-on", person: "bob", source: "asked_of", askedOf: "bob", askedOfBy: "alice",
		})

		// New approval request on an unassigned issue -> default_assignee (bob)
		unassignedApp := specIssue(t, handler, "INV", "Unassigned approval "+version, "# Spec\n")
		unassignedPath := "/api/" + version + "/artifacts/" + unassignedApp.PrimaryArtifactID + "/approval-requests"
		resp = sessionRequest(t, handler, http.MethodPost, unassignedPath, map[string]any{"actor": sessionActor()})
		mustStatus(t, "POST "+unassignedPath+" (201 default)", resp, http.StatusCreated)
		unassignedAsk := decodeBody[struct {
			Ask *askWire `json:"ask"`
		}](t, resp).Ask
		if unassignedAsk == nil {
			t.Fatalf("POST %s (201 default): answered nil ask", unassignedPath)
		}
		assertAskWire(t, "POST "+unassignedPath+" (201 default)", *unassignedAsk, wantAskSource{
			label: version + "-approval-default", person: "bob", source: "default_assignee",
		})
	}

	// Hand-on & hand-back: PUT /api/v1/asks/{id}/asked-of and PATCH /api/v2/asks/{id}
	{
		v1HandID := createIssueAsk(t, handler, seed.assignedIssue, "V1 hand-on?")
		resp = dispatchRequest(t, handler, http.MethodPut, "/api/v1/asks/"+v1HandID+"/asked-of",
			map[string]any{"asked_of": "bob"}, "alice")
		mustStatus(t, "PUT /api/v1/asks/{id}/asked-of (hand-on)", resp, http.StatusOK)
		assertAskWire(t, "PUT /api/v1/asks/{id}/asked-of (hand-on)", decodeBody[askWire](t, resp), wantAskSource{
			label: "v1-hand-on", person: "bob", source: "asked_of", askedOf: "bob", askedOfBy: "alice",
		})
		resp = dispatchRequest(t, handler, http.MethodPut, "/api/v1/asks/"+v1HandID+"/asked-of",
			map[string]any{"asked_of": "alice"}, "alice")
		mustStatus(t, "PUT /api/v1/asks/{id}/asked-of (hand-back)", resp, http.StatusOK)
		assertAskWire(t, "PUT /api/v1/asks/{id}/asked-of (hand-back)", decodeBody[askWire](t, resp), wantAskSource{
			label: "v1-hand-back", person: "alice", source: "assignee", askedOfBy: "alice",
		})

		v2HandID := createIssueAsk(t, handler, seed.assignedIssue, "V2 hand-on?")
		resp = dispatchRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+v2HandID,
			map[string]any{"asked_of": "bob"}, "alice")
		mustStatus(t, "PATCH /api/v2/asks/{id} (hand-on)", resp, http.StatusOK)
		assertAskWire(t, "PATCH /api/v2/asks/{id} (hand-on)", decodeBody[askWire](t, resp), wantAskSource{
			label: "v2-hand-on", person: "bob", source: "asked_of", askedOf: "bob", askedOfBy: "alice",
		})
		resp = dispatchRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+v2HandID,
			map[string]any{"asked_of": "alice"}, "alice")
		mustStatus(t, "PATCH /api/v2/asks/{id} (hand-back)", resp, http.StatusOK)
		assertAskWire(t, "PATCH /api/v2/asks/{id} (hand-back)", decodeBody[askWire](t, resp), wantAskSource{
			label: "v2-hand-back", person: "alice", source: "assignee", askedOfBy: "alice",
		})
	}

	// Helper to make a named ask (asked_of='bob', asked_of_by=nil) or a handed-on ask (asked_of='bob', asked_of_by='alice').
	makeWriteAsk := func(label string, handedOn bool) (string, wantAskSource) {
		id := createIssueAsk(t, handler, seed.assignedIssue, "Write "+label+"?")
		if handedOn {
			handAskOn(t, handler, id, "bob", "alice")
			return id, wantAskSource{label: label, person: "bob", source: "asked_of", askedOf: "bob", askedOfBy: "alice"}
		}
		if _, err := database.Pool.Exec(context.Background(), `update asks set asked_of = 'bob' where id = $1`, id); err != nil {
			t.Fatalf("seed named ask %s: %v", label, err)
		}
		return id, wantAskSource{label: label, person: "bob", source: "asked_of", askedOf: "bob"}
	}

	// Edit, answer, decline and resolve on both named and handed-on asks (v1 and v2).
	for _, handedOn := range []bool{false, true} {
		stateName := "named"
		if handedOn {
			stateName = "handed-on"
		}

		// PATCH /api/v1/asks/{id} (edit)
		id, want := makeWriteAsk("v1-edit-"+stateName, handedOn)
		resp = sessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+id,
			map[string]any{"question": "Reworded v1 " + stateName + "?", "actor": sessionActor()})
		mustStatus(t, "PATCH /api/v1/asks/{id} ("+stateName+")", resp, http.StatusOK)
		assertAskWire(t, "PATCH /api/v1/asks/{id}", decodeBody[askWire](t, resp), want)

		// PATCH /api/v2/asks/{id} (reword)
		id, want = makeWriteAsk("v2-edit-"+stateName, handedOn)
		resp = sessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+id,
			map[string]any{"question": "Reworded v2 " + stateName + "?", "actor": sessionActor()})
		mustStatus(t, "PATCH /api/v2/asks/{id} reword ("+stateName+")", resp, http.StatusOK)
		assertAskWire(t, "PATCH /api/v2/asks/{id} reword", decodeBody[askWire](t, resp), want)

		// POST /api/v1/asks/{id}/answer
		id, want = makeWriteAsk("v1-answer-"+stateName, handedOn)
		resp = dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+id+"/answer",
			map[string]any{"text": "Answered.", "expected_edited_at": nil}, "bob")
		mustStatus(t, "POST /api/v1/asks/{id}/answer ("+stateName+")", resp, http.StatusOK)
		assertAskWire(t, "POST /api/v1/asks/{id}/answer", decodeBody[askWire](t, resp), want)

		// POST /api/v1/asks/{id}/decline
		id, want = makeWriteAsk("v1-decline-"+stateName, handedOn)
		resp = dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+id+"/decline",
			map[string]any{"note": "Declined."}, "bob")
		mustStatus(t, "POST /api/v1/asks/{id}/decline ("+stateName+")", resp, http.StatusOK)
		assertAskWire(t, "POST /api/v1/asks/{id}/decline", decodeBody[askWire](t, resp), want)

		// POST /api/v1/asks/{id}/resolve
		id, want = makeWriteAsk("v1-resolve-"+stateName, handedOn)
		resp = sessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+id+"/resolve",
			map[string]any{"kind": "resolved", "reason": "Settled.", "actor": sessionActor()})
		mustStatus(t, "POST /api/v1/asks/{id}/resolve ("+stateName+")", resp, http.StatusOK)
		assertAskWire(t, "POST /api/v1/asks/{id}/resolve", decodeBody[askWire](t, resp), want)

		// PUT /api/v2/asks/{id}/state (answered, declined, resolved)
		id, want = makeWriteAsk("v2-answer-"+stateName, handedOn)
		resp = dispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+id+"/state",
			map[string]any{"state": "answered", "text": "Answered.", "expected_edited_at": nil}, "bob")
		mustStatus(t, "PUT /api/v2/asks/{id}/state answered ("+stateName+")", resp, http.StatusOK)
		assertAskWire(t, "PUT /api/v2/asks/{id}/state answered", decodeBody[askWire](t, resp), want)

		id, want = makeWriteAsk("v2-decline-"+stateName, handedOn)
		resp = dispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+id+"/state",
			map[string]any{"state": "declined", "reason": "Declined."}, "bob")
		mustStatus(t, "PUT /api/v2/asks/{id}/state declined ("+stateName+")", resp, http.StatusOK)
		assertAskWire(t, "PUT /api/v2/asks/{id}/state declined", decodeBody[askWire](t, resp), want)

		id, want = makeWriteAsk("v2-resolve-"+stateName, handedOn)
		resp = dispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+id+"/state",
			map[string]any{"state": "resolved", "reason": "Settled."}, "bob")
		mustStatus(t, "PUT /api/v2/asks/{id}/state resolved ("+stateName+")", resp, http.StatusOK)
		assertAskWire(t, "PUT /api/v2/asks/{id}/state resolved", decodeBody[askWire](t, resp), want)
	}
}

// TestTheActivityPageOfAnIssuesAsksCarriesTheSourceOfEachAsk reads
// GET /api/v1/issues/{key}/asks?order=activity (askThreadPage) for both issues
// holding the five R1 cases and asserts each thread row carries waiting_on_source.
func TestTheActivityPageOfAnIssuesAsksCarriesTheSourceOfEachAsk(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seed := seedFiveAskSources(t, handler, database, "ACT")

	for _, pair := range []struct {
		key   string
		wants map[string]wantAskSource
	}{
		{seed.assignedIssue, seed.assignedWants},
		{seed.unassignedIssue, seed.unassignedWants},
	} {
		resp := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+pair.key+"/asks?order=activity", nil, "alice")
		mustStatus(t, "GET /api/v1/issues/"+pair.key+"/asks?order=activity", resp, http.StatusOK)
		page := decodeBody[struct {
			Threads []askWire `json:"threads"`
		}](t, resp)
		assertAskMap(t, "GET /api/v1/issues/"+pair.key+"/asks?order=activity", page.Threads, pair.wants)
	}
}

// TestEachAskNamesTheStepThatGaveItsPerson verifies the five wire cases of R1:
// named with no hand-on, hand-on, hand-back, issue-assignee fallback, and
// project-default fallback.
func TestEachAskNamesTheStepThatGaveItsPerson(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seed := seedFiveAskSources(t, handler, database, "STEP")

	for id, want := range seed.wants {
		t.Run(want.label, func(t *testing.T) {
			resp := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+id, nil, "alice")
			mustStatus(t, "GET /api/v1/asks/"+id, resp, http.StatusOK)
			assertAskWire(t, "GET /api/v1/asks/{id}", decodeBody[struct {
				Ask askWire `json:"ask"`
			}](t, resp).Ask, want)
		})
	}
}

// TestAHandBackWhoseIssueLosesItsAssigneeReachesTheDefault verifies that an ask
// handed back to its issue's assignee (which clears asked_of and keeps
// asked_of_by) falls through to default_assignee when the issue later loses its
// assignee, keeping asked_of_by.
func TestAHandBackWhoseIssueLosesItsAssigneeReachesTheDefault(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "LOSE", "Loses assignee", "# Spec\n")
	putDefaultAssignee(t, handler, "LOSE", "bob")

	askID := createIssueAsk(t, handler, issue.Key, "Which step after unassign?")
	handAskOn(t, handler, askID, "bob", "alice")
	handAskOn(t, handler, askID, "alice", "alice")

	// Before unassigning: reached as assignee (alice) with asked_of_by = alice.
	resp := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+askID, nil, "alice")
	mustStatus(t, "before unassign", resp, http.StatusOK)
	assertAskWire(t, "before unassign", decodeBody[struct {
		Ask askWire `json:"ask"`
	}](t, resp).Ask, wantAskSource{
		label: "handed-back", person: "alice", source: "assignee", askedOfBy: "alice",
	})

	// Unassign the issue -> ask now reaches project default (bob) with source default_assignee, keeping asked_of_by.
	unassignIssue(t, handler, issue.Key)
	resp = dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+askID, nil, "alice")
	mustStatus(t, "after unassign", resp, http.StatusOK)
	assertAskWire(t, "after unassign", decodeBody[struct {
		Ask askWire `json:"ask"`
	}](t, resp).Ask, wantAskSource{
		label: "handed-back-then-unassigned", person: "bob", source: "default_assignee", askedOfBy: "alice",
	})
}

// TestNoAskEventCarriesTheSource exercises every ask write that appends an ask.*
// event and verifies that no stored ask.* event payload carries waiting_on_source
// (or waiting_on_person).
func TestNoAskEventCarriesTheSource(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "EVNT", "Event payload check", "# Spec\n")
	putDefaultAssignee(t, handler, "EVNT", "bob")

	// Create, hand-on, edit, answer.
	ask1 := createIssueAsk(t, handler, issue.Key, "First ask?")
	handAskOn(t, handler, ask1, "bob", "alice")
	resp := sessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+ask1,
		map[string]any{"question": "First ask edited?", "actor": sessionActor()})
	mustStatus(t, "edit ask", resp, http.StatusOK)
	edited := decodeBody[askWire](t, resp)
	resp = dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask1+"/answer",
		map[string]any{"text": "Yes.", "expected_edited_at": edited.EditedAt}, "bob")
	mustStatus(t, "answer ask", resp, http.StatusOK)

	// Decline and resolve.
	ask2 := createIssueAsk(t, handler, issue.Key, "Second ask?")
	resp = dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask2+"/decline",
		map[string]any{"note": "No."}, "alice")
	mustStatus(t, "decline ask", resp, http.StatusOK)

	ask3 := createIssueAsk(t, handler, issue.Key, "Third ask?")
	resp = sessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask3+"/resolve",
		map[string]any{"kind": "resolved", "reason": "Done.", "actor": sessionActor()})
	mustStatus(t, "resolve ask", resp, http.StatusOK)

	// Approval request open and renew.
	resp = sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
		map[string]any{"actor": sessionActor()})
	mustStatus(t, "open approval", resp, http.StatusCreated)
	approvalAskID := decodeBody[struct {
		Ask askWire `json:"ask"`
	}](t, resp).Ask.ID
	resp = dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"ask_id": approvalAskID, "body": "Clarify."}, "alice")
	mustStatus(t, "reply on approval", resp, http.StatusCreated)
	resp = sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
		map[string]any{"actor": sessionActor()})
	mustStatus(t, "renew approval", resp, http.StatusCreated)

	rows, err := database.Pool.Query(context.Background(), `
		select type, payload from events where issue_key = $1 and type like 'ask.%' order by id
	`, issue.Key)
	if err != nil {
		t.Fatalf("query ask events: %v", err)
	}
	defer rows.Close()

	seenTypes := map[string]int{}
	for rows.Next() {
		var eventType string
		var raw []byte
		if err := rows.Scan(&eventType, &raw); err != nil {
			t.Fatalf("scan event: %v", err)
		}
		seenTypes[eventType]++
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode %s payload: %v", eventType, err)
		}
		if _, has := payload["waiting_on_source"]; has {
			t.Errorf("%s event payload carries waiting_on_source: %s", eventType, string(raw))
		}
		if _, has := payload["waiting_on_person"]; has {
			t.Errorf("%s event payload carries waiting_on_person: %s", eventType, string(raw))
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate ask events: %v", err)
	}
	for _, wantType := range []string{"ask.opened", "ask.asked_of", "ask.edited", "ask.answered", "ask.resolved", "ask.handed_back"} {
		if seenTypes[wantType] == 0 {
			t.Errorf("expected at least one %s event in %v", wantType, seenTypes)
		}
	}
}

// TestAnAskAtACutLeavesOutTheSourceItCannotKnow reads an ask on an unassigned
// issue whose project's default assignee is unknown at the cut, through an ask
// shape and through GET /api/v1/asks/open?as_of=, verifying that neither
// waiting_on_person nor waiting_on_source appears in the JSON body and that
// Dispatch-As-Of-Absent names both pointers.
func TestAnAskAtACutLeavesOutTheSourceItCannotKnow(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	// Create project CUTP with no settings.project_default_assignee.updated event yet,
	// unassign the issue, and open an ask.
	createdProject := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CUTP", "name": "Cut Project",
	}, "alice")
	mustStatus(t, "create CUTP project", createdProject, http.StatusCreated)
	issue := specIssue(t, handler, "CUTP", "Unassigned at cut", "# Spec\n")
	askID := createIssueAsk(t, handler, issue.Key, "Unknown default at cut?")

	cut := databaseClock(t, database)
	awaitDatabasePast(t, database, cut)
	// Write a default assignee change AFTER the cut: at the cut, no event records the
	// prior default and a later event exists, so the projects shadow gives default_assignee = NULL.
	putDefaultAssignee(t, handler, "CUTP", "bob")
	cutParam := timestampValue(cut)

	assertAbsent := func(t *testing.T, where string, resp *httptest.ResponseRecorder, obj map[string]json.RawMessage, personPtr, sourcePtr string) {
		t.Helper()
		if _, has := obj["waiting_on_person"]; has {
			t.Errorf("%s: body still carries waiting_on_person=%s", where, string(obj["waiting_on_person"]))
		}
		if _, has := obj["waiting_on_source"]; has {
			t.Errorf("%s: body still carries waiting_on_source=%s", where, string(obj["waiting_on_source"]))
		}
		header := resp.Header().Get(contracts.DispatchAsOfAbsentHeader)
		pointers := strings.Split(header, ",")
		if !slices.Contains(pointers, personPtr) {
			t.Errorf("%s: %s = %q, want %q", where, contracts.DispatchAsOfAbsentHeader, header, personPtr)
		}
		if !slices.Contains(pointers, sourcePtr) {
			t.Errorf("%s: %s = %q, want %q", where, contracts.DispatchAsOfAbsentHeader, header, sourcePtr)
		}
	}

	// Ask shape: GET /api/v1/asks/{id}?as_of=
	resp := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+askID+"?as_of="+cutParam, nil, "alice")
	mustStatus(t, "GET /api/v1/asks/{id}?as_of=", resp, http.StatusOK)
	var askReadBody struct {
		Ask map[string]json.RawMessage `json:"ask"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &askReadBody); err != nil {
		t.Fatalf("decode GET /api/v1/asks/{id}?as_of=: %v", err)
	}
	assertAbsent(t, "GET /api/v1/asks/{id}?as_of=", resp, askReadBody.Ask, "/ask/waiting_on_person", "/ask/waiting_on_source")

	// Ask shape on issue read: GET /api/v1/issues/{key}?as_of=
	resp = dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"?as_of="+cutParam, nil, "alice")
	mustStatus(t, "GET /api/v1/issues/{key}?as_of=", resp, http.StatusOK)
	var issueBody struct {
		OpenAsks []map[string]json.RawMessage `json:"open_asks"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &issueBody); err != nil {
		t.Fatalf("decode GET /api/v1/issues/{key}?as_of=: %v", err)
	}
	if len(issueBody.OpenAsks) != 1 {
		t.Fatalf("GET /api/v1/issues/{key}?as_of=: got %d open_asks, want 1", len(issueBody.OpenAsks))
	}
	assertAbsent(t, "GET /api/v1/issues/{key}?as_of=", resp, issueBody.OpenAsks[0], "/open_asks/*/waiting_on_person", "/open_asks/*/waiting_on_source")

	// Open asks route: GET /api/v1/asks/open?project=CUTP&as_of=
	resp = dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/open?project=CUTP&as_of="+cutParam, nil, "alice")
	mustStatus(t, "GET /api/v1/asks/open?as_of=", resp, http.StatusOK)
	var openAsksBody struct {
		Asks []map[string]json.RawMessage `json:"asks"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &openAsksBody); err != nil {
		t.Fatalf("decode GET /api/v1/asks/open?as_of=: %v", err)
	}
	if len(openAsksBody.Asks) != 1 {
		t.Fatalf("GET /api/v1/asks/open?as_of=: got %d asks, want 1", len(openAsksBody.Asks))
	}
	assertAbsent(t, "GET /api/v1/asks/open?as_of=", resp, openAsksBody.Asks[0], "/asks/*/waiting_on_person", "/asks/*/waiting_on_source")
}

// TestTheSourceOfNoStepIsNone calls askWaitingOnPerson over an owner with no
// issue and no document, whose three steps are all empty, and asserts it
// answers no person and "none".
func TestTheSourceOfNoStepIsNone(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	person, source, err := askWaitingOnPerson(context.Background(), database.Pool, owner{}, nil)
	if err != nil {
		t.Fatalf("askWaitingOnPerson(owner{}, nil): %v", err)
	}
	if person != "" || source != "none" {
		t.Fatalf("askWaitingOnPerson(owner{}, nil) = (%q, %q), want (%q, %q)", person, source, "", "none")
	}
}
