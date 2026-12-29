//go:build testhooks

package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func relationCreateProofFixtures() []createProofFixture {
	return slices.Concat(memberCreateProofFixtures(), roleHolderCreateProofFixtures(), keptDecisionCreateProofFixtures(), issueLinkCreateProofFixtures())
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
		publish            func(*testing.T, *routeTour, tourIssue)
		request            func(tourIssue) tourRequest
	}{
		{
			route: "PUT /api/v2/issues/{key}/role-holder-set", sessions: 2, replaced: 1,
			publish: func(t *testing.T, tour *routeTour, issue tourIssue) { tour.publishRoleHolders(t, issue, tourHolders) },
			request: func(issue tourIssue) tourRequest { return roleHolderPublication(issue, tourHolders) },
		},
		{
			route: "PUT /api/v2/issues/{key}/role-holder-session-set", sessions: 3, replaced: 3,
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
				Change: func(_ *testing.T, request tourRequest) tourRequest {
					return roleHolderPublication(tourIssue{Key: request.Path["key"]}, tourHolders[:1])
				},
			}
			if held.previous == nil {
				fixture.EventAbsence = "issue_role_holders.go: putIssueRoleHoldersFrom answers an equal set from what is stored, before it opens a transaction"
			} else {
				fixture.ExpectEvents = func(t *testing.T, _ *routeTour, request tourRequest) createProofEventBuilder {
					t.Helper()
					sent := createProofObject(t, request.Body)["holders"].([]any)
					fields := map[string]any{"key": request.Path["key"], "holders.0.role": "implementer", "holders.1.role": "tester",
						"holders.0.session": createProofObject(t, sent[0])["session"], "holders.1.session": createProofObject(t, sent[1])["session"]}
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
		fixtures = append(fixtures, createProofFixture{
			Route: route, Variant: "first-keep", Arm: "kept", Status: http.StatusOK, Stores: map[string]int{"decision_keeps": 1},
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				issue := tour.issue(t)
				block, sum := tour.decision(t, issue)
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
	return fixtures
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

func issueLinkCreateProofFixtures() []createProofFixture {
	var fixtures []createProofFixture
	for _, route := range []string{"PATCH /api/v1/issues/{key}", "PATCH /api/v2/issues/{key}"} {
		fixtures = append(fixtures, createProofFixture{
			Route: route, Variant: "blocker-added", Status: http.StatusOK, Stores: map[string]int{"issue_links": 1},
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				issue, blocker := tour.issue(t), tour.issue(t)
				return tour, tourRequest{Path: map[string]string{"key": issue.Key}, Body: map[string]any{"needs_add": []string{blocker.Key}}, As: tourPerson("alice")}
			},
			ExpectEvents: func(t *testing.T, tour *routeTour, request tourRequest) createProofEventBuilder {
				t.Helper()
				issue, err := createProofEventServer(t, tour).loadIssue(t.Context(), tour.database.Pool, request.Path["key"])
				if err != nil {
					t.Fatal(err)
				}
				return createProofEventList(createProofEventFields("issue.updated", "issue:"+issue.Key, map[string]any{
					"key": issue.Key, "changed": []string{"blocked_by"}, "blocked_by": createProofObject(t, request.Body)["needs_add"], "last_seq": issue.LastSeq + 1,
				}))
			},
		})
	}
	return fixtures
}
