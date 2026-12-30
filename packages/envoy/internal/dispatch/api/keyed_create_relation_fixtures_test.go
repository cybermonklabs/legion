//go:build testhooks

package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func relationCreateProofFixtures() []createProofFixture {
	return slices.Concat(memberCreateProofFixtures(), roleHolderCreateProofFixtures(), keptDecisionCreateProofFixtures(), issueRelationCreateProofFixtures(),
		controllerCreateProofFixtures(), pointerCreateProofFixtures())
}

func memberCreateProofFixtures() []createProofFixture {
	fixtures := []createProofFixture{{
		Route: "PUT /api/v2/asks/{id}/followers/{session_id}", Variant: "new-follower", Status: http.StatusOK,
		Stores: map[string]int{"ask_followers": 1},
		Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
			return tour, tourRequest{As: tourPerson("alice"), Path: map[string]string{
				"id": tour.ask(t, tour.issue(t)), "session_id": "session-keyed-follower-" + uuid.NewString()[:8],
			}}
		},
		ExpectEvents: func(t *testing.T, tour *routeTour, request tourRequest) createProofEventBuilder {
			t.Helper()
			_, owner, scope := createProofAskState(t, tour, request.Path["id"])
			return createProofEventList(createProofEventFields("ask.follower_added", owner, map[string]any{
				"ask_id": request.Path["id"], "session_id": request.Path["session_id"], "scope_artifact_id": scope,
				"by.kind": "user", "by.id": "alice",
			}))
		},
	}}
	for _, listed := range []bool{false, true} {
		fixture := createProofFixture{
			Route: "PUT /api/v2/projects/{key}/access/persons/{email}", Variant: "person-added", Status: http.StatusOK,
			Stores: map[string]int{"project_access": 1},
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				project, email := tour.project(t), "keyed-member@example.com"
				if listed {
					outsidePerson("alice").must(t, tour.handler, http.MethodPut, "/api/v2/projects/"+project+"/access/persons/"+email, nil, http.StatusOK)
				}
				return tour, tourRequest{Path: map[string]string{"key": project, "email": email}, As: tourPerson("alice")}
			},
			ExpectEvents: func(t *testing.T, tour *routeTour, request tourRequest) createProofEventBuilder {
				t.Helper()
				project := request.Path["key"]
				var visibility string
				if err := tour.database.Pool.QueryRow(t.Context(), `select visibility from projects where key = $1`, project).Scan(&visibility); err != nil {
					t.Fatal(err)
				}
				return createProofEventList(createProofEventFields("project.access_changed", "project:"+project, map[string]any{
					"project": project, "change": model.AccessPersonAdded, "visibility": visibility,
				}))
			},
		}
		if listed {
			fixture.Variant, fixture.Stores = "person-listed-already", map[string]int{"project_access": 0}
			fixture.NoCreation = "the project lists the person already, so the write stores no relation and only appends its event"
		}
		fixtures = append(fixtures, fixture)
	}
	return fixtures
}

func roleHolderCreateProofFixtures() []createProofFixture {
	var fixtures []createProofFixture
	for _, set := range []struct {
		route              string
		sessions, replaced int
		folded             map[string]string
		publish            func(*testing.T, *routeTour, tourIssue)
		request            func(tourIssue) tourRequest
	}{
		{
			route: "PUT /api/v2/issues/{key}/role-holder-set", sessions: 2, replaced: 1,
			folded:  map[string]string{"implementer": "ses-tour-implementer", "tester": "ses-tour-tester"},
			publish: func(t *testing.T, tour *routeTour, issue tourIssue) { tour.publishRoleHolders(t, issue, tourHolders) },
			request: func(issue tourIssue) tourRequest { return roleHolderPublication(issue, tourHolders) },
		},
		{
			route: "PUT /api/v2/issues/{key}/role-holder-session-set", sessions: 3, replaced: 3,
			folded: map[string]string{"implementer": "ses-tour-implementer", "tester": "ses-tour-tester-a"},
			publish: func(t *testing.T, tour *routeTour, issue tourIssue) {
				tour.publishRoleHolderSessionSet(t, issue, tourSessionHolders(issue))
			},
			request: func(issue tourIssue) tourRequest { return roleHolderPublication(issue, tourSessionHolders(issue)) },
		},
	} {
		for _, held := range []struct {
			variant, noCreation string
			stores              map[string]int
			previous            []issueRoleHolder
		}{
			{variant: "first-holders", stores: map[string]int{"issue_role_holders": 2, "issue_role_session_holders": set.sessions}, previous: []issueRoleHolder{}},
			{variant: "holder-replaced", stores: map[string]int{"issue_role_holders": 0, "issue_role_session_holders": set.replaced},
				noCreation: "a role that the issue has gets another session; no role gains its first holder",
				previous:   []issueRoleHolder{{Role: "implementer", Session: "ses-keyed-earlier"}, tourHolders[1]}},
			{variant: "holders-unchanged", stores: map[string]int{"issue_role_holders": 0, "issue_role_session_holders": 0},
				noCreation: "the issue holds this set already, so the write stores nothing"},
		} {
			fixture := createProofFixture{
				Route: set.route, Variant: held.variant, Status: http.StatusOK, Stores: held.stores, NoCreation: held.noCreation,
				Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
					issue := tour.issue(t)
					switch held.variant {
					case "holder-replaced":
						tour.publishRoleHolders(t, issue, held.previous)
					case "holders-unchanged":
						set.publish(t, tour, issue)
					}
					return tour, set.request(issue)
				},
				Names: func(*testing.T, *routeTour, tourRequest) map[string]string { return set.folded },
				Change: func(_ *testing.T, request tourRequest) tourRequest {
					return roleHolderPublication(tourIssue{Key: request.Path["key"]}, tourHolders[:1])
				},
			}
			if held.previous == nil {
				fixture.EventAbsence = "issue_role_holders.go: putIssueRoleHoldersFrom answers an equal set from what is stored, before it opens a transaction"
			} else {
				fixture.ExpectEvents = func(t *testing.T, _ *routeTour, request tourRequest) createProofEventBuilder {
					t.Helper()
					fields := map[string]any{"key": request.Path["key"], "holders.0.role": "implementer", "holders.1.role": "tester",
						"holders.0.session": set.folded["implementer"], "holders.1.session": set.folded["tester"]}
					for index, holder := range held.previous {
						fields[fmt.Sprintf("previous_holders.%d.role", index)], fields[fmt.Sprintf("previous_holders.%d.session", index)] = holder.Role, holder.Session
					}
					if len(held.previous) == 0 {
						fields["previous_holders"] = held.previous
					}
					return createProofEventList(createProofEventFields("issue.role_holders_changed", "issue:"+request.Path["key"], fields))
				}
			}
			fixtures = append(fixtures, fixture)
		}
	}
	return fixtures
}

func keptDecisionCreateProofFixtures() []createProofFixture {
	var fixtures []createProofFixture
	for _, route := range []string{"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep", "PUT /api/v2/issues/{key}/decisions/{block_id}/state"} {
		for _, kept := range []struct {
			variant  string
			stores   map[string]int
			decision func(*testing.T, *routeTour, tourIssue) (block, sum string)
		}{
			{"first-keep", map[string]int{"decision_keeps": 1, "graph_tuples/kept_by": 1, "graph_tuples/kept_text_sum": 1}, func(t *testing.T, tour *routeTour, issue tourIssue) (block, sum string) {
				return tour.decision(t, issue)
			}},
			{"first-keep-of-a-heading", map[string]int{"decision_keeps": 1}, func(t *testing.T, tour *routeTour, issue tourIssue) (block, sum string) {
				const heading = "## The tour stays short"
				service, _ := documentServiceOf(tour.served.deps.Docs)
				decisions := seedDecisionsDocument(t, tour.database, service, issue.Key, "# Decisions\n\n"+heading+"\n\nIt reads one decision.\n")
				block = blockIDsByText(t, tour.handler, decisions)[heading]
				section, found, err := service.DecisionHeading(t.Context(), tour.database.Pool, decisions, block)
				if err != nil || !found {
					t.Fatalf("the heading %q reads no section (%t, %v)", block, found, err)
				}
				return block, section.TextSHA256
			}},
		} {
			fixtures = append(fixtures, createProofFixture{
				Route: route, Variant: kept.variant, Arm: "kept", Status: http.StatusOK, Stores: kept.stores, Names: createProofKeptNames,
				Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
					issue := tour.issue(t)
					block, sum := kept.decision(t, tour, issue)
					path, body := map[string]string{"block_id": block, "key": issue.Key}, map[string]any{"text_sha256": sum}
					if route == "POST /api/v1/artifacts/{id}/blocks/{block_id}/keep" {
						delete(path, "key")
						path["id"] = createProofDecisionDocument(t, tour, block)
					} else {
						body["state"] = "kept"
					}
					return tour, tourRequest{Path: path, Body: body, As: tourPerson("alice")}
				},
				ExpectEvents: func(t *testing.T, tour *routeTour, request tourRequest) createProofEventBuilder {
					t.Helper()
					document := createProofCaptureDocument(t, tour, createProofDecisionDocument(t, tour, request.Path["block_id"]), "", "")
					return createProofEventList(createProofEventFields("decision.kept", document.Owner, map[string]any{
						"artifact_id": document.Artifact.ID, "block_id": request.Path["block_id"], "changed_version": document.Version,
					}))
				},
			})
		}
	}
	return fixtures
}

func createProofComponentTour(t *testing.T) (*routeTour, tourIssue) {
	t.Helper()
	tour := createProofArchitecture(t)
	outsidePerson("alice").must(t, tour.handler, http.MethodPost, "/api/v1/projects/"+createProofArchitectureProject+"/architecture-sources/sync", nil, http.StatusOK)
	return tour, decodeBody[tourIssue](t, outsidePerson("alice").must(t, tour.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": createProofArchitectureProject, "title": "An issue of one component"}, http.StatusCreated))
}

func createProofKeptNames(t *testing.T, tour *routeTour, request tourRequest) map[string]string {
	t.Helper()
	var document string
	if err := tour.database.Pool.QueryRow(t.Context(), `select ref_key from artifacts where id = $1::uuid`,
		createProofDecisionDocument(t, tour, request.Path["block_id"])).Scan(&document); err != nil {
		t.Fatal(err)
	}
	return map[string]string{"block": document + "#" + request.Path["block_id"]}
}

func createProofDecisionDocument(t *testing.T, tour *routeTour, block string) string {
	t.Helper()
	var document string
	if err := tour.database.Pool.QueryRow(t.Context(), `
		select b.artifact_id::text from document_blocks b join artifacts a on a.id = b.artifact_id
		where b.block_id = $1 order by a.created_at desc limit 1`, block).Scan(&document); err != nil {
		t.Fatal(err)
	}
	return document
}

func issueRelationCreateProofFixtures() []createProofFixture {
	const v1, v2 = "PATCH /api/v1/issues/{key}", "PATCH /api/v2/issues/{key}"
	onTour := func(body func(*testing.T, *routeTour, tourIssue) map[string]any) func(*testing.T, *routeTour) (*routeTour, tourRequest) {
		return func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
			issue := tour.issue(t)
			return tour, tourRequest{Path: map[string]string{"key": issue.Key}, Body: body(t, tour, issue), As: tourPerson("alice")}
		}
	}
	var fixtures []createProofFixture
	for _, relation := range []struct {
		variant, table, changed string
		routes                  []string
		setup                   func(*testing.T, *routeTour) (*routeTour, tourRequest)
	}{
		{"blocker-added", "issue_links", "blocked_by", []string{v1, v2}, onTour(func(t *testing.T, tour *routeTour, _ tourIssue) map[string]any {
			return map[string]any{"needs_add": []string{tour.issue(t).Key}}
		})},
		{"first-blocker-list", "issue_links", "blocked_by", []string{v1, v2}, onTour(func(t *testing.T, tour *routeTour, _ tourIssue) map[string]any {
			return map[string]any{"needs": []string{tour.issue(t).Key}}
		})},
		{"first-external-link", "issue_external_links", "external_links", []string{v1, v2}, onTour(func(*testing.T, *routeTour, tourIssue) map[string]any {
			return map[string]any{"external_links": []map[string]string{{"url": "https://example.com/keyed-create/" + uuid.NewString(), "kind": "url"}}}
		})},
		{"first-design-gate", "design_gates", "", []string{v2}, onTour(func(_ *testing.T, _ *routeTour, issue tourIssue) map[string]any {
			return map[string]any{"design_gates": []map[string]string{{"step": "spec", "artifact_id": issue.Document}}}
		})},
		{"first-explicit-component", "issue_component_members", "components", []string{v1, v2}, func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
			tour, issue := createProofComponentTour(t)
			return tour, tourRequest{Path: map[string]string{"key": issue.Key}, As: tourPerson("alice"),
				Body: map[string]any{"components": map[string]any{"mode": "explicit", "ids": []string{"keyed-import"}}}}
		}},
	} {
		for _, route := range relation.routes {
			fixture := createProofFixture{
				Route: route, Variant: relation.variant, Status: http.StatusOK, Stores: map[string]int{relation.table: 1}, Setup: relation.setup,
			}
			if relation.changed == "" {
				fixture.EventAbsence = "issue_design_gates.go: writeDesignGates publishes the gates without an event, and the request changes nothing else"
			} else {
				fixture.ExpectEvents = func(t *testing.T, tour *routeTour, request tourRequest) createProofEventBuilder {
					t.Helper()
					issue, err := createProofEventServer(t, tour).loadIssue(t.Context(), tour.database.Pool, request.Path["key"])
					if err != nil {
						t.Fatal(err)
					}
					body := createProofObject(t, request.Body)
					fields := map[string]any{"key": issue.Key, "changed": []string{relation.changed}, "last_seq": issue.LastSeq + 1}
					switch relation.changed {
					case "blocked_by":
						fields["blocked_by"] = body["needs"]
						if added, given := body["needs_add"]; given {
							fields["blocked_by"] = added
						}
					case "external_links":
						fields["external_links"] = body["external_links"]
					case "components":
						fields["components.mode"], fields["components.ids"] = "explicit", createProofObject(t, body["components"])["ids"]
					}
					return createProofEventList(createProofEventFields("issue.updated", "issue:"+issue.Key, fields))
				}
			}
			fixtures = append(fixtures, fixture)
		}
	}
	return fixtures
}

func controllerCreateProofFixtures() []createProofFixture {
	const route, session = "PUT /api/v2/projects/{key}/controller", "session-keyed-controller"
	stores := map[string]int{"project_controllers": 1}
	var fixtures []createProofFixture
	for _, controller := range []struct {
		variant, noCreation string
		stores              map[string]int
		earlier             any
		body                map[string]any
	}{
		{variant: "first-controller", stores: stores, body: map[string]any{"session": session, "revision": 1}},
		{variant: "first-status-controller", stores: stores, body: map[string]any{"session": nil, "status_session": session, "revision": 1}},
		{variant: "controller-replaced", stores: map[string]int{"project_controllers": 0}, earlier: "session-keyed-earlier",
			body: map[string]any{"session": session, "revision": 2}, noCreation: "the project has a controller already, and its one row names another session"},
	} {
		fixture := createProofFixture{
			Route: route, Variant: controller.variant, Status: http.StatusOK, Stores: controller.stores, NoCreation: controller.noCreation,
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				request := outageByItsDaemon(t, tour, tour.project(t), map[string]any{"session": controller.earlier, "revision": 1})
				if controller.earlier != nil {
					if first := tour.send(t, createProofRoute(t, tour, route), request, ""); first.Code != http.StatusOK {
						t.Fatalf("publish the earlier controller: %d %s", first.Code, first.Body.String())
					}
				}
				request.Body = controller.body
				return tour, request
			},
		}
		if controller.body["session"] == nil {
			fixture.EventAbsence = "project_controller.go: storeProjectController appends project.controller_changed only where session changes, and here status_session alone is set"
		} else {
			fixture.ExpectEvents = func(_ *testing.T, _ *routeTour, request tourRequest) createProofEventBuilder {
				return createProofEventList(createProofEventFields("project.controller_changed", "project:"+request.Path["key"], map[string]any{
					"previous_session": controller.earlier, "session": session,
				}))
			}
		}
		fixtures = append(fixtures, fixture)
	}
	return fixtures
}

func pointerCreateProofFixtures() []createProofFixture {
	const route = "POST /api/v1/issues/{key}/nodes/{id}/pointers"
	const absence = "pointer_routes.go: writePointer writes its tuples with graphstore.NoEvent and commits without an append"
	return []createProofFixture{
		{
			Route: route, Variant: "kind-retargeted", Status: http.StatusOK, EventAbsence: absence,
			Stores: map[string]int{"graph_tuples/has_kind": 2},
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				issue, lens := createProofLens(t, tour)
				return tour, tourRequest{Path: map[string]string{"key": issue.Key, "id": lens}, As: tourPerson("alice"),
					Body: map[string]any{"kind": graphstore.TupleHasKind, "action": pointerRetarget, "to": "inversion", "from": "botec"}}
			},
			Names: func(_ *testing.T, _ *routeTour, request tourRequest) map[string]string {
				kind, id, _ := strings.Cut(request.Path["id"], "/")
				return map[string]string{"from kind": kind, "from": id, "to kind": "lens_kind", "to": "inversion", "retracted": "botec"}
			},
		},
		{
			Route: route, Variant: "constraint-appended", Status: http.StatusOK, EventAbsence: absence,
			Stores: map[string]int{"graph_tuples/constrained_by": 1},
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				issue, requirement, constraint := createProofRequirementAndConstraint(t, tour)
				return tour, tourRequest{Path: map[string]string{"key": issue.Key, "id": requirement}, As: tourPerson("alice"),
					Body: map[string]any{"kind": graphstore.TupleConstrainedBy, "action": pointerAppend, "to": constraint}}
			},
			Names: func(t *testing.T, _ *routeTour, request tourRequest) map[string]string {
				_, id, _ := strings.Cut(createProofObject(t, request.Body)["to"].(string), "constraint/")
				return map[string]string{"from kind": "block", "from": request.Path["id"], "to kind": "constraint", "to": id}
			},
		},
	}
}

func createProofRequirementAndConstraint(t *testing.T, tour *routeTour) (issue tourIssue, requirement, constraint string) {
	t.Helper()
	issue = decodeBody[tourIssue](t, outsidePerson("alice").must(t, tour.handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": tour.project(t), "title": "A requirement that the keyed pointer constrains",
		"spec": "An opening paragraph.\n\n:::requirement{#r1}\nEvery write is idempotent.\n:::\n",
	}, http.StatusCreated))
	awaitSettled(t, tour.database, issue.Document)
	if err := tour.database.Pool.QueryRow(t.Context(), `select ref_key || '#r1' from artifacts where id = $1::uuid`, issue.Document).Scan(&requirement); err != nil {
		t.Fatal(err)
	}
	made := outsidePerson("alice").must(t, tour.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/constraints",
		map[string]any{"standard": "Every write is idempotent.", "reference": "The keyed writes' README."}, http.StatusCreated)
	return issue, requirement, decodeBody[lensInvoked](t, made).Address
}
