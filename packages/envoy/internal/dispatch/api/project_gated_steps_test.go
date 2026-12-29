package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type gatedStepsAnswer struct {
	Project string   `json:"project"`
	Steps   []string `json:"steps"`
}

func publishGatedSteps(t *testing.T, handler http.Handler, project string, steps []string) gatedStepsAnswer {
	t.Helper()
	response := agentRequest(t, handler, http.MethodPut, "/api/v1/projects/"+project+"/gated-steps",
		map[string]any{"steps": steps, "actor": sessionActor()}, "agent-token")
	if response.Code != http.StatusOK {
		t.Fatalf("publish %v on %s: status=%d body=%s", steps, project, response.Code, response.Body.String())
	}
	return decodeBody[gatedStepsAnswer](t, response)
}

func listedGatedSteps(t *testing.T, handler http.Handler, project string) []string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list projects: status=%d body=%s", response.Code, response.Body.String())
	}
	for _, row := range decodeBody[[]model.Project](t, response) {
		if row.Key == project {
			return row.GatedSteps
		}
	}
	t.Fatalf("project %s is not in the list: %s", project, response.Body.String())
	return nil
}

func projectUpdates(t *testing.T, database *store.Store, project string) int {
	t.Helper()
	var total int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from events where project_key = $1 and type = 'project.updated'`,
		project).Scan(&total); err != nil {
		t.Fatalf("count project events of %s: %v", project, err)
	}
	return total
}

// A deployment's design-gate steps reach the project row through Dispatch's own API, and a
// person reading that row can tell, step by step, which of the root issue's documents is waiting
// for them. The daemon is not in this test: the route is called with the credential class a
// daemon holds and the list is read back off the project list.
// If this test fails because it is brittle, delete it.
func TestGatedStepsOnTheProjectRow(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "GATED", "The root", "A spec\n")
	if created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "UNGATED", "name": "Ungated project",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create the ungated project: status=%d body=%s", created.Code, created.Body.String())
	}

	if answer := publishGatedSteps(t, handler, "GATED", []string{"criteria", "spec"}); answer.Project != "GATED" ||
		!slices.Equal(answer.Steps, []string{"criteria", "spec"}) {
		t.Fatalf("publish answered %#v, want GATED gating criteria then spec", answer)
	}
	publishGatedSteps(t, handler, "UNGATED", []string{})
	if listed := listedGatedSteps(t, handler, "GATED"); !slices.Equal(listed, []string{"criteria", "spec"}) {
		t.Fatalf("GATED gates %v, want criteria then spec", listed)
	}
	if listed := listedGatedSteps(t, handler, "UNGATED"); len(listed) != 0 {
		t.Fatalf("UNGATED gates %v, want nothing", listed)
	}

	for _, refused := range []struct {
		why  string
		body map[string]any
	}{
		{why: "a body naming no list", body: map[string]any{"actor": sessionActor()}},
		{why: "a list naming the plan", body: map[string]any{"steps": []string{"spec", "plan"}, "actor": sessionActor()}},
		{why: "a list naming the spec twice", body: map[string]any{"steps": []string{"spec", "criteria", "spec"}, "actor": sessionActor()}},
	} {
		response := agentRequest(t, handler, http.MethodPut, "/api/v1/projects/GATED/gated-steps", refused.body, "agent-token")
		code, _ := refusalOf(t, response)
		if response.Code != http.StatusBadRequest || code != "INVALID_PROJECT" {
			t.Fatalf("%s: status=%d body=%s, want 400 INVALID_PROJECT", refused.why, response.Code, response.Body.String())
		}
	}
	if listed := listedGatedSteps(t, handler, "GATED"); !slices.Equal(listed, []string{"criteria", "spec"}) {
		t.Fatalf("a refused publish left GATED gating %v, want criteria then spec", listed)
	}

	published := projectUpdates(t, database, "GATED")
	if published != 1 {
		t.Fatalf("the first publish appended %d project events, want one", published)
	}
	publishGatedSteps(t, handler, "GATED", []string{"criteria", "spec"})
	if again := projectUpdates(t, database, "GATED"); again != published {
		t.Fatalf("republishing the same list appended %d project events, want the %d already there", again, published)
	}
	gated := []string{"spec", "criteria"}
	publishGatedSteps(t, handler, "GATED", gated)
	if changed := projectUpdates(t, database, "GATED"); changed != published+1 {
		t.Fatalf("a changed list appended %d project events, want %d", changed, published+1)
	}
	if listed := listedGatedSteps(t, handler, "GATED"); !slices.Equal(listed, gated) {
		t.Fatalf("GATED gates %v, want %v in the order the deployment named them", listed, gated)
	}
	var payload []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select payload from events where project_key = 'GATED' and type = 'project.updated'
		order by id desc limit 1
	`).Scan(&payload); err != nil {
		t.Fatalf("read the project event: %v", err)
	}
	var event struct {
		Key        string   `json:"key"`
		GatedSteps []string `json:"gated_steps"`
	}
	if err := json.Unmarshal(payload, &event); err != nil {
		t.Fatalf("decode the project event %s: %v", payload, err)
	}
	if event.Key != "GATED" || !slices.Equal(event.GatedSteps, gated) {
		t.Fatalf("the project event carries %#v, want GATED gating %v", event, gated)
	}

	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne.\n")
	approved := sessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": sessionActor()})
	if approved.Code != http.StatusCreated {
		t.Fatalf("request approval of the spec: status=%d body=%s", approved.Code, approved.Body.String())
	}
	askID := decodeBody[struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}](t, approved).Ask.ID
	if answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer",
		map[string]any{"selected": []string{"Approve"}}, "alice"); answered.Code != http.StatusOK {
		t.Fatalf("approve the spec: status=%d body=%s", answered.Code, answered.Body.String())
	}
	if requested := sessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+verification.Artifact.ID+"/approval-requests", map[string]any{"actor": sessionActor()}); requested.Code != http.StatusCreated {
		t.Fatalf("request approval of the Verification document: status=%d body=%s", requested.Code, requested.Body.String())
	}
	if review := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+verification.Artifact.ID+"/reviews",
		map[string]any{"state": "changes_requested", "reason": "Name the case nobody checks."}, "alice"); review.Code != http.StatusCreated {
		t.Fatalf("ask for changes on the Verification document: status=%d body=%s", review.Code, review.Body.String())
	}

	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read the issue: status=%d body=%s", read.Code, read.Body.String())
	}
	documents := decodeBody[struct {
		Artifacts []model.Artifact `json:"artifacts"`
	}](t, read).Artifacts
	stepDocument := func(step string) (model.Artifact, bool) {
		for _, document := range documents {
			switch step {
			case model.GatedStepSpec:
				if document.Primary {
					return document, true
				}
			case model.GatedStepCriteria:
				if document.Role == model.ArtifactRoleVerification {
					return document, true
				}
			}
		}
		return model.Artifact{}, false
	}
	state := map[string]string{}
	for _, step := range listedGatedSteps(t, handler, "GATED") {
		document, found := stepDocument(step)
		if !found {
			t.Fatalf("the %s step names no document of %s: %#v", step, issue.Key, documents)
		}
		approval := readApproval(t, handler, document.ID)
		if approval.Approval == nil {
			t.Fatalf("the %s step's document %s carries no approval", step, document.Name)
		}
		state[step] = approval.Approval.State
	}
	if state[model.GatedStepSpec] != "approved" || state[model.GatedStepCriteria] != "changes_requested" {
		t.Fatalf("the steps stand at %#v, want spec approved and criteria changes_requested", state)
	}
}

// The `decisions` step is gone, and a page of the release
// before still publishes it, so the gated-steps write takes it and stores the list without it: a
// list of that step and others stores the others, and a list of that step alone stores [spec],
// never the empty list, which would gate nothing. A list this build reads back holds no
// `decisions`: a stored list that holds it beside another step reads without it, and a stored list
// of it alone reads as [spec].
func TestTheGatedStepsWriteTakesTheDecisionsStepAndStoresTheListWithoutIt(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createInteractionIssue(t, handler, "OLDER", "The root", "A spec\n")
	for _, write := range []struct{ published, stored []string }{
		{[]string{"decisions", "criteria", "spec"}, []string{"criteria", "spec"}},
		{[]string{"spec", "decisions"}, []string{"spec"}},
		{[]string{"decisions"}, []string{"spec"}},
	} {
		if answer := publishGatedSteps(t, handler, "OLDER", write.published); !slices.Equal(answer.Steps, write.stored) {
			t.Fatalf("publishing %v answered %v, want %v", write.published, answer.Steps, write.stored)
		}
		var stored []string
		if err := database.Pool.QueryRow(context.Background(), `select gated_steps from projects where key = 'OLDER'`).Scan(&stored); err != nil {
			t.Fatalf("read the stored list: %v", err)
		}
		if !slices.Equal(stored, write.stored) {
			t.Fatalf("publishing %v stored %v, want %v", write.published, stored, write.stored)
		}
	}
	for _, read := range []struct{ stored, listed []string }{
		{[]string{"decisions", "criteria", "spec"}, []string{"criteria", "spec"}},
		{[]string{"decisions"}, []string{"spec"}},
	} {
		if _, err := database.Pool.Exec(context.Background(), `update projects set gated_steps = $1 where key = 'OLDER'`, read.stored); err != nil {
			t.Fatalf("store %v as the release before published it: %v", read.stored, err)
		}
		if listed := listedGatedSteps(t, handler, "OLDER"); !slices.Equal(listed, read.listed) {
			t.Fatalf("a stored %v reads %v, want %v", read.stored, listed, read.listed)
		}
	}
}

// A stored list that holds the retired `decisions` step stays on the row until the decisions step
// rewrites it, and this build answers the row without that step wherever it answers it: the
// project list does (above), and so do the writes that read the row to answer it or to carry it as
// project.updated's payload - PUT and DELETE /api/v1/projects/{key}/proven-sessions, and PUT
// /api/v1/projects/{key}/default-repository. A list of that step alone reads as [spec], never as
// none, which would gate nothing. Each write changes the row, so each appends one event.
func TestAProjectWriteAnswersAndCarriesAStoredListWithoutTheDecisionsStep(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	for _, held := range []struct {
		project      string
		stored, read []string
	}{
		{"HELDSPEC", []string{"decisions", "spec"}, []string{"spec"}},
		{"HELDALONE", []string{"decisions"}, []string{"spec"}},
	} {
		createAdviceProject(t, handler, held.project)
		if _, err := database.Pool.Exec(context.Background(), `update projects set gated_steps = $1 where key = $2`, held.stored, held.project); err != nil {
			t.Fatalf("store %v on %s as the release before published it: %v", held.stored, held.project, err)
		}
		base := "/api/v1/projects/" + held.project
		for _, write := range []struct {
			what    string
			send    func() *httptest.ResponseRecorder
			answers bool
		}{
			{"PUT proven-sessions", func() *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodPut, base+"/proven-sessions", nil, "alice")
			}, true},
			{"DELETE proven-sessions", func() *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodDelete, base+"/proven-sessions", nil, "alice")
			}, true},
			{"PUT default-repository", func() *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodPut, base+"/default-repository", map[string]any{"repo": "acme/widgets"}, "alice")
			}, false},
		} {
			updates := projectUpdates(t, database, held.project)
			response := write.send()
			if response.Code != http.StatusOK {
				t.Fatalf("%s on %s: status=%d body=%s", write.what, held.project, response.Code, response.Body.String())
			}
			if write.answers {
				if answered := decodeBody[model.Project](t, response).GatedSteps; !slices.Equal(answered, held.read) {
					t.Errorf("%s on %s holding %v answers the gated steps %v, want %v", write.what, held.project, held.stored, answered, held.read)
				}
			}
			if after := projectUpdates(t, database, held.project); after != updates+1 {
				t.Fatalf("%s on %s left %d project.updated events, want %d: the write changes the row", write.what, held.project, after, updates+1)
			}
			if carried := latestProjectUpdate(t, database, held.project).gatedSteps; !slices.Equal(carried, held.read) {
				t.Errorf("%s on %s holding %v appends project.updated carrying the gated steps %v, want %v", write.what, held.project, held.stored, carried, held.read)
			}
		}
		var stored []string
		if err := database.Pool.QueryRow(context.Background(), `select gated_steps from projects where key = $1`, held.project).Scan(&stored); err != nil {
			t.Fatalf("read the stored list of %s: %v", held.project, err)
		}
		if !slices.Equal(stored, held.stored) {
			t.Fatalf("%s now stores %v, want %v: only the decisions step rewrites a stored list", held.project, stored, held.stored)
		}
	}
}

// GET /api/v2/projects answers a stored list that holds the retired `decisions` step without it,
// as GET /api/v1/projects does (scanListedProject): a list of that step alone reads as [spec].
func TestTheV2ProjectListAnswersAStoredListWithoutTheDecisionsStep(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	for _, held := range []struct {
		project      string
		stored, read []string
	}{
		{"VTWOSPEC", []string{"decisions", "spec"}, []string{"spec"}},
		{"VTWOALONE", []string{"decisions"}, []string{"spec"}},
	} {
		createAdviceProject(t, handler, held.project)
		if _, err := database.Pool.Exec(context.Background(), `update projects set gated_steps = $1 where key = $2`, held.stored, held.project); err != nil {
			t.Fatalf("store %v on %s as the release before published it: %v", held.stored, held.project, err)
		}
		var answered []string
		if err := json.Unmarshal(v2ProjectMembers(t, handler, held.project)["gated_steps"], &answered); err != nil {
			t.Fatalf("decode the gated steps GET /api/v2/projects answers for %s: %v", held.project, err)
		}
		if !slices.Equal(answered, held.read) {
			t.Errorf("GET /api/v2/projects answers %s holding %v with the gated steps %v, want %v", held.project, held.stored, answered, held.read)
		}
	}
}

func TestNoProjectReadOrEventCarriesARankOrder(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	broker, err := bus.ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect the project event publisher: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, broker) })
	handler, database, _ := newTestServer(t, testServerOptions{relay: true, outboxPublisher: broker})
	for _, row := range []struct{ path, key string }{
		{"/api/v1/projects", "RANK"},
		{"/api/v2/projects", "BARE"},
	} {
		response := dispatchRequest(t, handler, http.MethodPost, row.path,
			map[string]string{"key": row.key, "name": row.key}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s at %s: status=%d body=%s", row.key, row.path, response.Code, response.Body.String())
		}
		answer := decodeBody[map[string]json.RawMessage](t, response)
		requireNoRankOrder(t, "create "+row.key, response.Body.Bytes())
		if row.path == "/api/v1/projects" {
			if got, ok := answer["rank_revision"]; !ok || string(got) != `0` {
				t.Errorf("create %s at %s answered rank_revision %s (present %t), want 0", row.key, row.path, got, ok)
			}
		}
	}
	storeRankOrder(t, database, "RANK", "board_rank_alone")
	storeRankOrder(t, database, "BARE", "one_board_order")

	patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/projects/RANK",
		map[string]any{"gated_steps": []string{"criteria"}, "rank_order": "priority_first"}, "alice")
	if patched.Code != http.StatusOK {
		t.Fatalf("patch project: status=%d body=%s", patched.Code, patched.Body.String())
	}
	requireNoRankOrder(t, "PATCH /api/v2/projects/RANK", patched.Body.Bytes())

	response := agentRequest(t, handler, http.MethodPut, "/api/v1/projects/RANK/gated-steps",
		map[string]any{"steps": []string{"spec"}, "rank_order": "priority_first", "actor": sessionActor()}, "agent-token")
	if response.Code != http.StatusOK {
		t.Fatalf("publish gated steps: status=%d body=%s", response.Code, response.Body.String())
	}
	requireNoRankOrder(t, "PUT /api/v1/projects/RANK/gated-steps", response.Body.Bytes())
	var order string
	if err := database.Pool.QueryRow(t.Context(), `select rank_order from project_rank_orders where project_key = 'RANK'`).Scan(&order); err != nil {
		t.Fatal(err)
	}
	if order != "board_rank_alone" {
		t.Fatalf("stored rank order after both writes = %q, want the seeded board_rank_alone", order)
	}
	event := lastProjectUpdate(t, database, "RANK")
	if got := string(event["gated_steps"]); got != `["spec"]` {
		t.Errorf("project.updated gated_steps = %s, want the published [\"spec\"]", got)
	}
	if got := string(event["rank_revision"]); got != `1` {
		t.Errorf("project.updated rank_revision = %s, want 1, the revision the rank order's change left", got)
	}

	response = dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list v1 projects: status=%d body=%s", response.Code, response.Body.String())
	}
	requireNoRankOrder(t, "GET /api/v1/projects", response.Body.Bytes())
	listed := map[string]map[string]json.RawMessage{}
	for _, project := range decodeBody[[]map[string]json.RawMessage](t, response) {
		var key string
		if err := json.Unmarshal(project["key"], &key); err != nil {
			t.Fatalf("decode a listed project's key: %v", err)
		}
		listed[key] = project
	}
	for key, want := range map[string]string{"RANK": `1`, "BARE": `1`} {
		if got, carried := listed[key]["rank_revision"]; !carried || string(got) != want {
			t.Errorf("GET /api/v1/projects lists %s with rank_revision %s (present %t), want %s", key, got, carried, want)
		}
	}

	response = dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list v2 projects: status=%d body=%s", response.Code, response.Body.String())
	}
	requireNoRankOrder(t, "GET /api/v2/projects", response.Body.Bytes())
	if !slices.ContainsFunc(decodeBody[page[map[string]json.RawMessage]](t, response).Items, func(project map[string]json.RawMessage) bool {
		return string(project["key"]) == `"RANK"`
	}) {
		t.Fatalf("GET /api/v2/projects did not list RANK: %s", response.Body.String())
	}

	var updatedID int64
	var at time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		select id, created_at from events where project_key = 'RANK' and type = 'project.updated' order by id desc limit 1
	`).Scan(&updatedID, &at); err != nil {
		t.Fatal(err)
	}
	const logPath = "/api/v1/events/log?limit=100"
	for _, path := range []string{logPath, withAsOfValue(t, logPath, at.UTC().Format(time.RFC3339Nano))} {
		logged := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if logged.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", path, logged.Code, logged.Body.String())
		}
		found := false
		for _, row := range decodeBody[[]struct {
			ID      int64           `json:"id"`
			Project string          `json:"project"`
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}](t, logged) {
			if row.Project == "RANK" {
				requireNoRankOrder(t, fmt.Sprintf("GET %s event %d", path, row.ID), row.Payload)
				found = found || row.ID == updatedID && row.Type == "project.updated"
			}
		}
		if !found {
			t.Fatalf("GET %s did not carry the project.updated event %d: %s", path, updatedID, logged.Body.String())
		}
	}

	subject := "notifications.dispatch.project.RANK.project.updated"
	eventID := fmt.Sprintf("dispatch-%d", updatedID)
	ctx := testwait.Context(t)
	envelope := testwait.Until(t, "the stored "+eventID+" envelope on "+subject, func() (contracts.Envelope, bool) {
		message, err := broker.LastStoredMessage(ctx, subject)
		if err != nil {
			return contracts.Envelope{}, false
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(message.Data, &envelope); err != nil {
			t.Fatalf("decode the envelope on %s: %v", subject, err)
		}
		return envelope, envelope.EventID == eventID
	})
	requireNoRankOrder(t, "the "+eventID+" NATS payload", []byte(envelope.Payload))
}

func requireNoRankOrder(t *testing.T, surface string, raw []byte) {
	t.Helper()
	if !json.Valid(raw) || bytes.Contains(raw, []byte(`"rank_order"`)) {
		t.Fatalf("%s: want JSON without rank_order, got %s", surface, raw)
	}
}
