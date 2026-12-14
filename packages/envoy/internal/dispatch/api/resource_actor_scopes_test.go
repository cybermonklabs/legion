package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestEachCorrectionPersonFallbackNeedsItsResourceScope(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	caller := newBrokerCaller(t)
	const provedToken = "resource-correction-proved-session"
	tour.brokerTokens.Says(provedToken, liveNamedToken(caller.jkt))
	for _, version := range []string{"/api/v1", "/api/v2"} {
		rows := []struct{ operation, scope string }{
			{"rename", "documents"},
			{"comment-edit", "comments"},
			{"comment-delete", "comments"},
			{"comment-accept", "comments"},
			{"comment-reject", "comments"},
			{"thread-reopen", "comments"},
			{"message-edit", "messages"},
			{"message-delete", "messages"},
			{"document-delete", "documents"},
			{"document-restore", "documents"},
		}
		if version == "/api/v2" {
			rows = append(rows, struct{ operation, scope string }{"comment-body", "comments"})
		}
		for _, row := range rows {
			t.Run(version+"/"+row.operation, func(t *testing.T) {
				probe := resourceCorrectionFixture(t, tour, version, row.operation, false)
				probe.request.As = tourBearer(personalTokenHolding(t, tour.database, otherScopeProbeWords(row.scope)...))
				requireRefused(t, tour.send(t, probe.route, probe.request, ""), http.StatusBadRequest, "ACTOR_KIND")
				probe.check(t, false)

				probe.request.As = tourBearer(personalTokenHolding(t, tour.database, row.scope))
				probeStatus(t, tour.send(t, probe.route, probe.request, ""), probe.status)
				probe.check(t, true)

				for _, writer := range []string{"named session", "proved session"} {
					t.Run(writer, func(t *testing.T) {
						probe := resourceCorrectionFixture(t, tour, version, row.operation, true)
						if writer == "named session" {
							probe.request.Body.(map[string]any)["actor"] = answersActor(brokerTestSession)
							probe.request.As = tourBearer(personalTokenHolding(t, tour.database))
						} else {
							probe.request.As = tourCaller{Token: provedToken, Broker: caller}
						}
						probeStatus(t, tour.send(t, probe.route, probe.request, ""), probe.status)
						probe.check(t, true)
					})
				}
			})
		}
	}
}

type resourceCorrectionProbe struct {
	route   apiRoute
	request tourRequest
	status  int
	check   func(*testing.T, bool)
}

func resourceCorrectionFixture(t *testing.T, tour *routeTour, version, operation string, sessionAuthor bool) resourceCorrectionProbe {
	t.Helper()
	issue := tour.issue(t)
	body := map[string]any{}
	probe := resourceCorrectionProbe{request: tourRequest{Body: body, Path: map[string]string{}}, status: http.StatusOK}
	method, pattern := http.MethodPatch, ""
	switch operation {
	case "rename":
		document := tour.issueDocument(t, issue.Key, "Before.md", "# Notes\n\nA real document.\n")
		pattern, probe.request.Path["id"], body["name"] = "/artifacts/{id}", document.ID, "After.md"
		probe.check = func(t *testing.T, changed bool) {
			t.Helper()
			want := "Before.md"
			if changed {
				want = "After.md"
			}
			if stored := readDocument(t, tour.handler, document.ID); stored.Name != want || stored.Slug != document.Slug {
				t.Fatalf("document = %+v, want title %q under the original slug", stored, want)
			}
		}
	case "document-delete", "document-restore":
		document := tour.issueDocument(t, issue.Key, "Kept.md", "# Notes\n\nA real document.\n")
		probe.request.Path["id"] = document.ID
		restoring := operation == "document-restore"
		method, pattern, probe.status = http.MethodDelete, "/artifacts/{id}", http.StatusNoContent
		if restoring {
			removedDocument(t, tour.handler, document.ID)
			method, pattern, probe.status = http.MethodPost, "/artifacts/{id}/restores", http.StatusOK
		}
		probe.check = func(t *testing.T, changed bool) {
			t.Helper()
			deletedAt, _ := deletedMark(t, tour.database, document.ID)
			if wantDeleted := changed != restoring; (deletedAt != nil) != wantDeleted {
				t.Fatalf("document %s after %s changed=%v has deleted_at %v, want deleted=%v", document.ID, operation, changed, deletedAt, wantDeleted)
			}
		}
	case "comment-accept", "comment-reject", "thread-reopen":
		state := map[string]string{"comment-accept": "accepted", "comment-reject": "rejected", "thread-reopen": "open"}[operation]
		id := ""
		if state == "open" {
			id = tour.resolvedComment(t, issue)
		} else {
			id = tour.suggestion(t, issue, state == "accepted")
		}
		method, pattern, body["state"] = http.MethodPut, "/comments/{id}/state", state
		if version == "/api/v1" {
			method, pattern = http.MethodPost, "/comments/{id}/"+map[string]string{"accepted": "accept", "rejected": "reject", "open": "reopen"}[state]
			delete(body, "state")
		}
		probe.request.Path["id"] = id
		probe.check = func(t *testing.T, changed bool) {
			t.Helper()
			comment := readThreadComment(t, tour.handler, id)
			wantResolved := state == "open"
			if changed {
				wantResolved = !wantResolved
			}
			if comment.Resolved != wantResolved {
				t.Fatalf("comment after %s changed=%v = %+v", operation, changed, comment)
			}
			if state != "open" {
				if comment.Suggestion == nil || (comment.Suggestion.Accepted != nil) != changed ||
					(changed && *comment.Suggestion.Accepted != (state == "accepted")) {
					t.Fatalf("suggestion after %s changed=%v = %+v", operation, changed, comment.Suggestion)
				}
			}
			if state == "accepted" && strings.Contains(agentText(t, tour.handler, issue.Document), "A paragraph") != changed {
				t.Fatalf("the document did not preserve the %s outcome changed=%v", operation, changed)
			}
		}
	default:
		resource := "comments"
		if strings.HasPrefix(operation, "message-") {
			resource = "messages"
		}
		input := map[string]any{"body": "Before the correction."}
		if sessionAuthor {
			input["actor"] = answersActor(brokerTestSession)
		}
		var createdID string
		if sessionAuthor {
			created := sessionRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/"+resource, input)
			probeStatus(t, created, http.StatusCreated)
			createdID = decodeBody[struct {
				ID string `json:"id"`
			}](t, created).ID
		} else if resource == "comments" {
			createdID = createThreadComment(t, tour.handler, issue.Key, input, "alice").ID
		} else {
			createdID = createIssueMessage(t, tour.handler, issue.Key, input, "alice").ID
		}
		pattern, probe.request.Path["id"] = "/"+resource+"/{id}", createdID
		deleting := strings.HasSuffix(operation, "-delete")
		if deleting {
			method = http.MethodDelete
		} else {
			body["body"] = "After the correction."
		}
		if operation == "comment-body" {
			method, pattern = http.MethodPut, "/comments/{id}/body"
			_, etag := commentBodyRead(t, tour.handler, createdID)
			probe.request.Header = http.Header{"If-Match": {etag}}
		}
		probe.check = func(t *testing.T, changed bool) {
			t.Helper()
			var storedBody string
			var deleted bool
			if err := tour.database.Pool.QueryRow(t.Context(), "select body, deleted_at is not null from "+resource+" where id = $1", createdID).Scan(&storedBody, &deleted); err != nil {
				t.Fatalf("read corrected %s: %v", resource, err)
			}
			wantBody := "Before the correction."
			if changed {
				wantBody = "After the correction."
				if deleting {
					wantBody = ""
				}
			}
			if storedBody != wantBody || deleted != (changed && deleting) {
				t.Fatalf("%s body=%q deleted=%v, want %q deleted=%v", resource, storedBody, deleted, wantBody, changed && deleting)
			}
		}
	}
	probe.route = scopeMountedRoute(t, tour, method, version+pattern)
	return probe
}

func TestEachFollowerPersonFallbackNeedsItsResourceScope(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	caller := newBrokerCaller(t)
	const provedToken = "resource-follow-proved-session"
	tour.brokerTokens.Says(provedToken, liveNamedToken(caller.jkt))
	for _, row := range []struct{ version, resource, scope string }{
		{"/api/v1", "asks", "asks"},
		{"/api/v2", "asks", "asks"},
		{"/api/v1", "comments", "comments"},
	} {
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			t.Run(row.version+"/"+row.resource+"/"+method, func(t *testing.T) {
				issue := tour.issue(t)
				id := ""
				if row.resource == "asks" {
					id = tour.ask(t, issue)
				} else {
					id = tour.comment(t, issue)
				}
				route := scopeMountedRoute(t, tour, method, row.version+"/"+row.resource+"/{id}/followers/{session_id}")
				const other = "resource-follow-other-session"
				path := map[string]string{"id": id, "session_id": other}
				put := scopeMountedRoute(t, tour, http.MethodPut, "/api/v1/"+row.resource+"/{id}/followers/{session_id}")
				unfollow := scopeMountedRoute(t, tour, http.MethodDelete, "/api/v1/"+row.resource+"/{id}/followers/{session_id}")
				putStatus := http.StatusNoContent
				if row.version == "/api/v2" && method == http.MethodPut {
					putStatus = http.StatusOK
				}
				follows := func(session string) bool {
					t.Helper()
					if row.resource == "asks" {
						return slices.Contains(readAskFollowers(t, tour.handler, id), session)
					}
					var got bool
					if err := tour.database.Pool.QueryRow(t.Context(),
						`select coalesce((select follows from comment_thread_follows where comment_id = $1 and session_id = $2), false)`, id, session).Scan(&got); err != nil {
						t.Fatalf("read thread follow: %v", err)
					}
					return got
				}
				check := func(session string, following bool) {
					t.Helper()
					if got := follows(session); got != following {
						t.Fatalf("session %s following=%v, want %v", session, got, following)
					}
				}
				// follow sets a session's follow through the v1 routes as that named session, so
				// each write below starts from the state it must change. An ask answers the removal
				// of a follow it does not hold 404, so the write is sent only to change the state.
				follow := func(session string, following bool) {
					t.Helper()
					if follows(session) != following {
						seeding := put
						if !following {
							seeding = unfollow
						}
						probeStatus(t, tour.send(t, seeding, tourRequest{Path: map[string]string{"id": id, "session_id": session},
							Body: map[string]any{"actor": answersActor(session)}, As: tourBearer(tour.scopelessToken)}, ""), http.StatusNoContent)
					}
					check(session, following)
				}
				if method == http.MethodDelete {
					follow(other, true)
				}
				complement := tourBearer(personalTokenHolding(t, tour.database, otherScopeProbeWords(row.scope)...))
				for _, refusal := range []struct {
					name   string
					body   any
					code   string
					status int
				}{
					{"no body", nil, "INVALID_JSON", http.StatusBadRequest},
					{"no writer", map[string]any{}, "ACTOR_KIND", http.StatusBadRequest},
					{"another session", map[string]any{"actor": answersActor(brokerTestSession)}, "FOLLOWER_FORBIDDEN", http.StatusForbidden},
				} {
					t.Run(refusal.name, func(t *testing.T) {
						code := refusal.code
						if row.version == "/api/v2" && refusal.body == nil {
							code = "ACTOR_KIND"
						}
						requireRefused(t, tour.send(t, route, tourRequest{Path: path, Body: refusal.body, As: complement}, ""), refusal.status, code)
						check(other, method == http.MethodDelete)
					})
				}
				probeStatus(t, tour.send(t, route, tourRequest{Path: path,
					As: tourBearer(personalTokenHolding(t, tour.database, row.scope))}, ""), putStatus)
				check(other, method == http.MethodPut)
				for _, writer := range []string{"named session", "proved session"} {
					t.Run(writer, func(t *testing.T) {
						follow(brokerTestSession, method == http.MethodDelete)
						request := tourRequest{Path: map[string]string{"id": id, "session_id": brokerTestSession}, Body: map[string]any{}}
						if writer == "named session" {
							request.Body.(map[string]any)["actor"] = answersActor(brokerTestSession)
							request.As = tourBearer(tour.scopelessToken)
						} else {
							request.As = tourCaller{Token: provedToken, Broker: caller}
						}
						probeStatus(t, tour.send(t, route, request, ""), putStatus)
						check(brokerTestSession, method == http.MethodPut)
					})
				}
			})
		}
	}
}
