package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestGoingRunContentIsHiddenWhenItsProjectIsHidden(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	create := func(project string) string {
		t.Helper()
		response := rig.serve(withPerson(brokerRequest(t, http.MethodPost, commandBarRuns, goingRunInput{
			Words: "Read the project plan", Context: &goingContextInput{Project: project},
		}, "", ""), "bob"))
		requireTaken(t, "create the project run", response, http.StatusCreated)
		return decodeBody[struct{ ID string }](t, response).ID
	}
	hidden, visible := create(privateTestProject), create(brokerTestProject)
	for _, id := range []string{hidden, visible} {
		requireTaken(t, "stop the visible run", rig.serve(withPerson(brokerRequest(t, http.MethodPut,
			commandBarRuns+"/"+id+"/state", map[string]string{"state": "stopped"}, "", ""), "bob")), http.StatusOK)
	}
	rig.makePrivate(t)
	outside := func(method, path, body, key string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		return rig.serve(withPerson(request, "bob"))
	}
	for _, suffix := range []string{"", "/plan", "/events"} {
		private := outside(http.MethodGet, commandBarRuns+"/"+hidden+suffix, "", "")
		missing := outside(http.MethodGet, commandBarRuns+"/"+missingResult+suffix, "", "")
		if private.Code != http.StatusNotFound || private.Body.String() != missing.Body.String() || private.Code != missing.Code {
			t.Errorf("%s hidden = %d %s; missing = %d %s", suffix, private.Code, private.Body, missing.Code, missing.Body)
		}
	}
	requireTaken(t, "read the unrelated visible run", outside(http.MethodGet, commandBarRuns+"/"+visible, "", ""), http.StatusOK)
	for index, body := range []string{`{"state":"stopped"}`, `{"state":"unknown"}`, `{`} {
		for _, keyed := range []bool{false, true} {
			key := ""
			if keyed {
				key = "going-hidden-state-" + string(rune('a'+index))
			}
			private := outside(http.MethodPut, commandBarRuns+"/"+hidden+"/state", body, key)
			missing := outside(http.MethodPut, commandBarRuns+"/"+missingResult+"/state", body, key)
			if private.Code != missing.Code || private.Body.String() != missing.Body.String() {
				t.Errorf("state body %q keyed=%t: hidden = %d %s; missing = %d %s", body, keyed, private.Code, private.Body, missing.Code, missing.Body)
			}
		}
	}
	request := storetest.Request(t, rig.database)
	for _, viewer := range []store.Viewer{
		{Person: "bob", Sees: []string{brokerTestProject}, Open: true},
		{Person: "bob", Sees: []string{brokerTestProject}},
		{},
	} {
		ctx := store.WithViewer(t.Context(), viewer)
		for _, table := range []struct{ name, column string }{{"going_runs", "id"}, {"going_run_events", "run_id"}} {
			var count int
			if err := request.Pool.QueryRow(ctx, `select count(*) from `+table.name+` where `+table.column+`=$1::uuid`, hidden).Scan(&count); err != nil || count != 0 {
				t.Errorf("raw %s under %+v = %d, %v; want no hidden rows", table.name, viewer, count, err)
			}
		}
	}
	var count int
	if err := request.Pool.QueryRow(store.WithViewer(t.Context(), store.Viewer{Person: "bob", Sees: []string{brokerTestProject}, Open: true}),
		`select count(*) from going_run_events where run_id=$1::uuid`, visible).Scan(&count); err != nil || count == 0 {
		t.Fatalf("raw public event control = %d, %v; want the stop frame", count, err)
	}
}

func TestGoingInputsKeepHiddenAndMissingAnswersAtTheSameValidationOrder(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, privateTestProject, "Private going input", nil)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	readCreated := func(path, id, namedProject, nodeProject string) {
		t.Helper()
		var storedProject, storedNodeProject string
		table, project := "going_requests", "project"
		if path == commandBarRuns {
			table, project = "going_runs", "coalesce(context->>'project', '')"
		}
		if err := rig.database.Pool.QueryRow(t.Context(), `select `+project+` from `+table+` where id=$1::uuid`, id).Scan(&storedProject); err != nil || storedProject != namedProject {
			t.Fatalf("%s retained project=%q error=%v, want %q", path, storedProject, err, namedProject)
		}
		if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(project_key, '') from graph_nodes where kind='interaction' and id=$1`, id).Scan(&storedNodeProject); err != nil || storedNodeProject != nodeProject {
			t.Fatalf("%s interaction project=%q error=%v, want %q", path, storedNodeProject, err, nodeProject)
		}
		streamPath := path + "/" + id + "/stream"
		if path == commandBarRuns {
			requireTaken(t, "read the run with its retained context",
				rig.serve(withPerson(brokerRequest(t, http.MethodGet, path+"/"+id, nil, "", ""), "bob")), http.StatusOK)
			requireTaken(t, "stop the context-marked run",
				rig.serve(withPerson(brokerRequest(t, http.MethodPut, path+"/"+id+"/state", map[string]string{"state": "stopped"}, "", ""), "bob")), http.StatusOK)
			streamPath = path + "/" + id + "/events"
		} else {
			testwait.Returns(t, "the source-free short card to store its terminal frame", rig.served.detached.Wait)
		}
		stream := rig.serve(withPerson(brokerRequest(t, http.MethodGet, streamPath, nil, "", ""), "bob"))
		requireTaken(t, "read the context-marked stream", stream, http.StatusOK)
		if !strings.Contains(stream.Body.String(), "event: ") {
			t.Fatalf("%s returned no stored frame: %s", streamPath, stream.Body)
		}
		node := referencesAt(t, rig.handler, "from", "dispatch://interaction/"+id, "bob")
		requireTaken(t, "read the context-marked interaction node", node, http.StatusOK)
		if read := decodeBody[model.GraphReferences](t, node); read.Node.ID != id || read.Node.Project != nodeProject {
			t.Fatalf("%s node=%+v, want interaction %s in project %q", path, read.Node, id, nodeProject)
		}
	}
	for _, path := range []string{"/api/v2/going-requests", commandBarRuns} {
		var input any = map[string]string{"words": "Read a nonexistent project with all projects public", "project": missingProject}
		if path == commandBarRuns {
			input = goingRunInput{Words: "Read a nonexistent project with all projects public", Context: &goingContextInput{Project: missingProject}}
		}
		response := rig.serve(withPerson(brokerRequest(t, http.MethodPost, path, input, "", ""), "bob"))
		requireTaken(t, "retain all-public missing-project creation", response, http.StatusCreated)
		readCreated(path, decodeBody[struct{ ID string }](t, response).ID, missingProject, missingProject)
	}
	created := rig.serve(withPerson(brokerRequest(t, http.MethodPost, commandBarRuns, goingRunInput{
		Words: "Private predecessor", Context: &goingContextInput{Project: privateTestProject},
	}, "", ""), "bob"))
	requireTaken(t, "create the predecessor while visible", created, http.StatusCreated)
	run := decodeBody[struct{ ID string }](t, created).ID
	rig.makePrivate(t)
	for routeIndex, path := range []string{"/api/v2/going-requests", commandBarRuns} {
		for _, invalid := range []bool{false, true} {
			for _, keyed := range []bool{false, true} {
				words := "Read this project"
				if invalid {
					words = ""
				}
				pairs := [][2]any{{map[string]any{"words": words, "project": privateTestProject}, map[string]any{"words": words, "project": missingProject}}}
				if path == commandBarRuns {
					pairs = [][2]any{
						{goingRunInput{Words: words, Context: &goingContextInput{Project: privateTestProject}}, goingRunInput{Words: words, Context: &goingContextInput{Project: missingProject}}},
						{goingRunInput{Words: words, Context: &goingContextInput{Issue: issue}}, goingRunInput{Words: words, Context: &goingContextInput{Issue: missingIssue}}},
						{goingRunInput{Words: words, Continues: run}, goingRunInput{Words: words, Continues: missingResult}},
					}
				}
				for pairIndex, pair := range pairs {
					send := func(body any, side string) *httptest.ResponseRecorder {
						request := brokerRequest(t, http.MethodPost, path, body, "", "")
						if keyed {
							request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("going-input-%d-%t-%d-%s", routeIndex, invalid, pairIndex, side))
						}
						return rig.serve(withPerson(request, "bob"))
					}
					hidden, missing := send(pair[0], "hidden"), send(pair[1], "missing")
					if hidden.Code != missing.Code {
						t.Fatalf("%s invalid=%t keyed=%t: hidden = %d %s; missing = %d %s", path, invalid, keyed, hidden.Code, hidden.Body, missing.Code, missing.Body)
					}
					if !invalid && pairIndex == 0 {
						requireTaken(t, "create with a hidden project hint", hidden, http.StatusCreated)
						requireTaken(t, "create with a missing project hint", missing, http.StatusCreated)
					}
					if missing.Code == http.StatusCreated {
						for index, response := range []*httptest.ResponseRecorder{hidden, missing} {
							streams := goingRoutesRig{handler: rig.handler, server: directServer(rig.deps), database: rig.database}
							id := decodeBody[struct{ ID string }](t, response).ID
							namedProject := ""
							if pairIndex == 0 {
								namedProject = []string{privateTestProject, missingProject}[index]
							}
							readCreated(path, id, namedProject, "")
							if path == "/api/v2/going-requests" {
								streams.awaitTerminal(t, id)
								answer := rig.serve(withPerson(brokerRequest(t, http.MethodGet, path+"/"+id+"/stream", nil, "", ""), "bob"))
								want := fmt.Sprintf("id: 1\nevent: %s\ndata: {\"code\":\"%s\"}\n\n", contracts.GoingEventError, contracts.GoingErrorNoModelConfigured)
								if answer.Code != http.StatusOK || answer.Body.String() != want {
									t.Fatalf("stream of the unresolved question = %d %s, want 200 and %q", answer.Code, answer.Body, want)
								}
							}
							readCreated(path, decodeBody[struct{ ID string }](t, response).ID, namedProject, "")
						}
					} else if hidden.Body.String() != missing.Body.String() {
						t.Errorf("%s invalid=%t keyed=%t: hidden = %d %s; missing = %d %s", path, invalid, keyed, hidden.Code, hidden.Body, missing.Code, missing.Body)
					}
				}
			}
		}
	}
	response := rig.serve(withPerson(brokerRequest(t, http.MethodPost, commandBarRuns, goingRunInput{
		Words: "Read my public project", Context: &goingContextInput{Project: brokerTestProject},
	}, "", ""), "bob"))
	requireTaken(t, "create in the visible project beside the hidden one", response, http.StatusCreated)
	readCreated(commandBarRuns, decodeBody[struct{ ID string }](t, response).ID, brokerTestProject, brokerTestProject)
	response = rig.serve(withPerson(brokerRequest(t, http.MethodPost, "/api/v2/going-requests",
		map[string]string{"words": "Read my public project", "project": brokerTestProject}, "", ""), "bob"))
	requireTaken(t, "create the visible short card beside the hidden project", response, http.StatusCreated)
	readCreated("/api/v2/going-requests", decodeBody[struct{ ID string }](t, response).ID, brokerTestProject, brokerTestProject)
}
