//go:build testhooks

package api

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	createProofApprovedText = "# Rollout\n\nThe service ships behind a flag.\n"
	createProofTextRestored = "this version's text is that version's, unchanged."
	createProofBlockAnswers = "the server-owned attributes of its ask blocks, which hold no answer, were the whole change since it."
)

var createProofSession = map[string]any{"kind": "session", "id": tourRecipient}

type createProofDocument struct {
	id, slug, key, owner string
	version              int
}

func createProofUploaded(t *testing.T, tour *routeTour, onProject bool) *createProofDocument {
	t.Helper()
	document := &createProofDocument{}
	at := "/api/v2/issues/"
	if onProject {
		document.key, at = tour.project(t), "/api/v2/projects/"
	} else {
		document.key = tour.issue(t).Key
	}
	uploaded := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, outsidePerson("alice").must(t, tour.handler, http.MethodPost, at+document.key+"/artifacts",
		map[string]any{"name": "rollout.md", "content": createProofApprovedText}, http.StatusCreated)).Artifact
	document.id, document.slug, document.owner = uploaded.ID, uploaded.Slug, "issue:"+document.key
	if onProject {
		document.owner = "artifact:" + document.id
	}
	return document
}

func (document *createProofDocument) approve(t *testing.T, tour *routeTour) {
	t.Helper()
	awaitSettled(t, tour.database, document.id)
	outsidePerson("alice").must(t, tour.handler, http.MethodPost, "/api/v2/artifacts/"+document.id+"/reviews",
		map[string]any{"state": "approved"}, http.StatusCreated)
	document.version = tour.latestVersion(t, document.id)
}

func (document *createProofDocument) change(t *testing.T, tour *routeTour) {
	t.Helper()
	outsidePerson("alice").must(t, tour.handler, http.MethodPost, "/api/v2/artifacts/"+document.id+"/edits",
		map[string]any{"ops": []map[string]any{{"op": "replace", "find": "a flag", "with": "a canary"}}}, http.StatusOK)
	awaitSettled(t, tour.database, document.id)
}

func (document *createProofDocument) path() map[string]string {
	return map[string]string{"id": document.id, "key": document.key, "slug": document.slug}
}

func (document *createProofDocument) newest(t *testing.T, tour *routeTour) {
	t.Helper()
	if err := tour.database.Pool.QueryRow(t.Context(), `select id::text, issue_key from artifacts where kind = 'doc' order by created_at desc limit 1`).
		Scan(&document.id, &document.key); err != nil {
		t.Fatal(err)
	}
	document.owner = "issue:" + document.key
}

func createProofCarriedEvent(document *createProofDocument, version int, reason string) createProofExpectedEvent {
	return createProofEventFields("artifact.approved", document.owner, map[string]any{
		"artifact_id": document.id, "version": version, "kind": "person", "carries_version": document.version,
		"reason": docs.CarriedReviewReasonPrefix + strconv.Itoa(document.version) + ": " + reason,
	})
}

func createProofCreatedID(created []createProofRow, table string) any {
	for _, row := range created {
		if row.Table == table {
			return row.Body["id"]
		}
	}
	return nil
}

func createProofBlockAskEvent(created []createProofRow, owner, document string) createProofExpectedEvent {
	return createProofEventFields("ask.opened", owner, map[string]any{
		"id": createProofCreatedID(created, "asks"), "block_artifact.id": document, "block_id": "tour-way",
		"question": "Which way does the block go?", "scope_artifact_id": document,
	})
}

type createProofTextWrite struct {
	route    string
	project  bool
	status   int
	kept     bool
	restores func(*testing.T, *routeTour, *createProofDocument) map[string]any
	asks     map[string]any
}

func createProofTextWrites() []createProofTextWrite {
	body := func(body map[string]any) func(*testing.T, *routeTour, *createProofDocument) map[string]any {
		return func(*testing.T, *routeTour, *createProofDocument) map[string]any { return body }
	}
	upload := func(content string) map[string]any { return map[string]any{"name": "rollout.md", "content": content} }
	edit := func(op map[string]any) map[string]any { return map[string]any{"ops": []map[string]any{op}} }
	restoring, asking := edit(map[string]any{"op": "replace", "find": "a canary", "with": "a flag"}),
		edit(map[string]any{"op": "insert", "after": "end", "markdown": tourQuestionBlock})
	rebuilt := func(t *testing.T, tour *routeTour, document *createProofDocument) map[string]any {
		t.Helper()
		if err := tour.served.deps.Docs.Evict(t.Context(), document.id); err != nil {
			t.Fatalf("close the document's room: %v", err)
		}
		seedExec(t, tour.database, "the document's owed settlement cleared", `delete from doc_settlements_pending where artifact_id = $1`, document.id)
		seedExec(t, tour.database, "a history that no build reads", `update doc_updates set update = '\xff'::bytea where artifact_id = $1`, document.id)
		return map[string]any{"markdown": createProofApprovedText}
	}
	var writes []createProofTextWrite
	for _, version := range []string{"/api/v1", "/api/v2"} {
		rebuild := "/artifacts/{id}/rebuilds"
		if version == "/api/v1" {
			rebuild = "/artifacts/{id}/rebuild"
		}
		writes = append(writes,
			createProofTextWrite{route: "POST " + version + "/issues/{key}/artifacts", status: http.StatusCreated,
				restores: body(upload(createProofApprovedText)), asks: upload("# Rollout\n\n" + tourQuestionBlock)},
			createProofTextWrite{route: "POST " + version + "/projects/{key}/artifacts", status: http.StatusCreated, project: true,
				restores: body(upload(createProofApprovedText)), asks: upload("# Rollout\n\n" + tourQuestionBlock)},
			createProofTextWrite{route: "POST " + version + "/artifacts/{id}/edits", status: http.StatusOK, restores: body(restoring), asks: asking},
			createProofTextWrite{route: "POST " + version + "/artifacts/{id}/versions", status: http.StatusCreated, kept: true, restores: body(map[string]any{"summary": "The approved text, named."})},
			createProofTextWrite{route: "POST " + version + rebuild, status: http.StatusOK, restores: rebuilt},
		)
	}
	for _, owner := range []string{"issues", "projects"} {
		at := "POST /api/v1/" + owner + "/{key}/artifacts/{slug}/"
		writes = append(writes,
			createProofTextWrite{route: at + "edits", status: http.StatusOK, project: owner == "projects", restores: body(restoring), asks: asking},
			createProofTextWrite{route: at + "versions", status: http.StatusCreated, project: owner == "projects", kept: true, restores: body(map[string]any{"summary": "The approved text, named."})},
		)
	}
	return writes
}

func documentCreateProofFixtures() []createProofFixture {
	var fixtures []createProofFixture
	for _, version := range []string{"/api/v1", "/api/v2"} {
		fixtures = append(fixtures, createProofFixture{
			Route: "POST " + version + "/projects/{key}/artifacts", Variant: "a-file", Status: http.StatusCreated,
			Stores: map[string]int{"artifacts": 1, "artifact_versions": 1},
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				return tour, tourRequest{Path: map[string]string{"key": tour.project(t)}, As: tourPerson("alice"), Body: tourUpload{
					Fields: map[string]string{"name": "rollout.txt"}, Filename: "rollout.txt", ContentType: "text/plain", Content: []byte("The rollout's log.\n"),
				}}
			},
		})
	}
	for _, write := range createProofTextWrites() {
		held := &createProofDocument{}
		fixtures = append(fixtures, createProofFixture{
			Route: write.route, Variant: "restores-the-approved-text", Status: write.status,
			Stores: map[string]int{"artifact_versions": 1, "artifact_reviews": 1, "doc_updates": 1},
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				*held = *createProofUploaded(t, tour, write.project)
				held.approve(t, tour)
				if !write.kept {
					held.change(t, tour)
				}
				return tour, tourRequest{Path: held.path(), Body: write.restores(t, tour, held), As: tourPerson("alice")}
			},
			ExpectEvents: func(t *testing.T, tour *routeTour, request tourRequest) createProofEventBuilder {
				number := tour.latestVersion(t, held.id) + 1
				summary, _ := request.Body.(map[string]any)["summary"].(string)
				fields := map[string]any{"artifact_id": held.id, "name": "rollout.md", "version.number": number, "version.named": write.kept}
				if summary != "" {
					fields["version.summary"] = summary
				}
				return createProofEventList(createProofCarriedEvent(held, number, createProofTextRestored), createProofEventFields("artifact.version", held.owner, fields))
			},
		})
		if write.kept {
			delete(fixtures[len(fixtures)-1].Stores, "doc_updates")
		}
		if strings.Contains(write.route, "/rebuild") {
			rebuilt := &createProofDocument{}
			fixtures = append(fixtures, createProofFixture{
				Route: write.route, Variant: "question-block", Status: write.status,
				Stores: map[string]int{"artifact_versions": 1, "doc_updates": 1, "asks": 1},
				Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
					*rebuilt = *createProofUploaded(t, tour, write.project)
					awaitSettled(t, tour.database, rebuilt.id)
					body := write.restores(t, tour, rebuilt)
					body["markdown"] = "# Rollout\n\n" + tourQuestionBlock
					return tour, tourRequest{Path: rebuilt.path(), Body: body, As: tourPerson("alice")}
				},
				ExpectEvents: func(t *testing.T, tour *routeTour, _ tourRequest) createProofEventBuilder {
					document := createProofCaptureDocument(t, tour, rebuilt.id, "", "")
					return func(_ *testing.T, _ *httptest.ResponseRecorder, rows []createProofRow) []createProofExpectedEvent {
						return []createProofExpectedEvent{createProofVersionEvent(document, false, nil), createProofBlockAskEvent(rows, rebuilt.owner, rebuilt.id)}
					}
				},
			})
		}
		if write.asks == nil {
			continue
		}
		stores := map[string]int{"artifact_versions": 1, "doc_updates": 1, "asks": 1, "ask_followers": 1}
		created := strings.HasSuffix(write.route, "/artifacts")
		if created {
			stores["artifacts"] = 1
		}
		asked := &createProofDocument{}
		fixtures = append(fixtures, createProofFixture{
			Route: write.route, Variant: "question-block-by-a-session", Status: write.status, Stores: stores,
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				body := maps.Clone(write.asks)
				body["actor"] = createProofSession
				request := tourRequest{Body: body, As: tourBearer("agent-token")}
				switch {
				case !created:
					*asked = *createProofUploaded(t, tour, write.project)
					awaitSettled(t, tour.database, asked.id)
					request.Path = asked.path()
				case write.project:
					request.Path = map[string]string{"key": tour.project(t)}
				default:
					asked.owner = "issue:" + tour.issue(t).Key
					request.Path = map[string]string{"key": strings.TrimPrefix(asked.owner, "issue:")}
				}
				return tour, request
			},
			ExpectEvents: func(t *testing.T, tour *routeTour, _ tourRequest) createProofEventBuilder {
				if !created {
					asked.version = tour.latestVersion(t, asked.id)
				}
				return func(t *testing.T, first *httptest.ResponseRecorder, rows []createProofRow) []createProofExpectedEvent {
					if !created {
						return []createProofExpectedEvent{createProofEventFields("artifact.version", asked.owner, map[string]any{
							"artifact_id": asked.id, "name": "rollout.md", "version.number": asked.version + 1, "version.named": false,
						}), createProofBlockAskEvent(rows, asked.owner, asked.id)}
					}
					id, owner := createProofAnswerID(t, createProofAnswer(t, first), "artifact.id"), asked.owner
					if write.project {
						owner = "artifact:" + id
					}
					return []createProofExpectedEvent{createProofEventFields("artifact.created", owner, map[string]any{
						"artifact.id": id, "artifact.name": "rollout.md", "artifact.versions.0.number": 1,
					}), createProofBlockAskEvent(rows, owner, id)}
				}
			},
		})
	}
	return slices.Concat(fixtures, acceptCreateProofFixtures(), sessionCreateProofFixtures())
}

func approvedCreateProofFixtures(fixtures []createProofFixture) []createProofFixture {
	closing := map[string]createProofFixture{}
	for _, fixture := range fixtures {
		if fixture.Variant == "closed-with-question-block" {
			closing[fixture.Route] = fixture
		}
	}
	var approved []createProofFixture
	for _, base := range fixtures {
		switch base.Variant {
		case "question-block-answered", "question-block-declined", "question-block-resolved", "question-block-retracted":
			approved = append(approved, createProofCarrying(base, createProofBlockAnswers, func(t *testing.T, tour *routeTour, held *createProofDocument) tourRequest {
				_, request := base.Setup(t, tour)
				held.newest(t, tour)
				held.approve(t, tour)
				return request
			}))
		case "block-backed-reword-new-document-version":
			approved = append(approved, createProofCarrying(base, createProofTextRestored, func(t *testing.T, tour *routeTour, held *createProofDocument) tourRequest {
				_, request := base.Setup(t, tour)
				held.newest(t, tour)
				held.approve(t, tour)
				outsidePerson("alice").must(t, tour.handler, http.MethodPatch, "/api/v2/asks/"+request.Path["id"], map[string]any{"question": "Which way, then?"}, http.StatusOK)
				awaitSettled(t, tour.database, held.id)
				request.Body = map[string]any{"question": "Which way does the block go?"}
				return request
			}))
		case "reopened-with-question-block":
			approved = append(approved, createProofCarrying(base, createProofTextRestored, func(t *testing.T, tour *routeTour, held *createProofDocument) tourRequest {
				_, request := closing[base.Route].Setup(t, tour)
				held.newest(t, tour)
				held.approve(t, tour)
				outsidePerson("alice").must(t, tour.handler, http.MethodPatch, "/api/v2/issues/"+held.key, map[string]any{"status": "done"}, http.StatusOK)
				awaitSettled(t, tour.database, held.id)
				body := map[string]any{"status": "todo"}
				if _, marked := request.Body.(map[string]any)["write_id"]; marked {
					body["expected_sequence"], body["write_id"] = issueLastSeq(t, tour.database, held.key), uuid.NewString()
				}
				request.Body = body
				return request
			}))
		case "anchored-insert-rejected", "pending-browser-insert-suggestion-new-document-version":
			approved = append(approved, createProofCarrying(base, createProofTextRestored, func(t *testing.T, tour *routeTour, held *createProofDocument) tourRequest {
				_, request := base.Setup(t, tour)
				*held = *createProofUploaded(t, tour, false)
				held.approve(t, tour)
				request.Path = map[string]string{"id": held.insertion(t, tour)}
				return request
			}))
		}
	}
	return approved
}

func createProofCarrying(base createProofFixture, reason string, setup func(*testing.T, *routeTour, *createProofDocument) tourRequest) createProofFixture {
	createProofEventContract(&base)
	carrying, held := base, &createProofDocument{}
	carrying.Variant += "-carries-the-approval"
	carrying.Stores = maps.Clone(base.Stores)
	carrying.Stores["artifact_reviews"] = 1
	carrying.Setup = func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
		return tour, setup(t, tour, held)
	}
	carrying.ExpectEvents = func(t *testing.T, tour *routeTour, request tourRequest) createProofEventBuilder {
		build, number := base.ExpectEvents(t, tour, request), tour.latestVersion(t, held.id)+1
		return func(t *testing.T, first *httptest.ResponseRecorder, created []createProofRow) []createProofExpectedEvent {
			expected := build(t, first, created)
			at := slices.IndexFunc(expected, func(event createProofExpectedEvent) bool {
				return event.Type == "artifact.version" || event.Type == "comment.deleted"
			})
			return slices.Insert(expected, at, createProofCarriedEvent(held, number, reason))
		}
	}
	return carrying
}

func (document *createProofDocument) insertion(t *testing.T, tour *routeTour) string {
	t.Helper()
	outsidePerson("alice").must(t, tour.handler, http.MethodPost, "/api/v2/artifacts/"+document.id+"/edits",
		map[string]any{"ops": []map[string]any{{"op": "replace", "find": "a flag", "with": "a flag and a canary"}}}, http.StatusOK)
	awaitSettled(t, tour.database, document.id)
	service, ok := documentServiceOf(tour.served.deps.Docs)
	if !ok {
		t.Fatalf("browser suggestion setup needs a document service, got %T", tour.served.deps.Docs)
	}
	writeBrowserMark(t, tour.database, service, document.id, docs.MarkSpec{
		Kind: docs.MarkSuggestion, ID: "m-inserted", Attrs: browserSuggestionAttrs("m-inserted", "user:alice", "insert"),
	}, " and a canary")
	comment := createThreadComment(t, tour.handler, document.key, map[string]any{
		"body": "Take this insertion?", "anchor": map[string]any{"artifact": document.slug, "mark_id": "m-inserted"},
		"suggestion": map[string]string{"replace_with": ""},
	}, "alice")
	awaitSettled(t, tour.database, document.id)
	return comment.ID
}

func acceptCreateProofFixtures() []createProofFixture {
	var fixtures []createProofFixture
	for _, route := range []string{"POST /api/v1/comments/{id}/accept", "PUT /api/v2/comments/{id}/state"} {
		arm, body := "", map[string]any{}
		if strings.HasPrefix(route, "PUT ") {
			arm, body = "accepted", map[string]any{"state": "accepted"}
		}
		for _, suggestion := range []struct {
			variant, quote, with string
			restores, bySession  bool
			stores               map[string]int
		}{
			{"restores-the-approved-text", "a canary", "a flag", true, false, map[string]int{"artifact_versions": 1, "artifact_reviews": 1, "doc_updates": 2}},
			{"question-block", "The service ships behind a flag.", tourQuestionBlock, false, false, map[string]int{"artifact_versions": 1, "asks": 1, "doc_updates": 2}},
			{"question-block-by-a-session", "The service ships behind a flag.", tourQuestionBlock, false, true, map[string]int{"artifact_versions": 1, "asks": 1, "ask_followers": 1, "doc_updates": 2}},
		} {
			held := &createProofDocument{}
			fixtures = append(fixtures, createProofFixture{
				Route: route, Variant: suggestion.variant, Arm: arm, Status: http.StatusOK, Stores: suggestion.stores,
				Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
					*held = *createProofUploaded(t, tour, false)
					if suggestion.restores {
						held.approve(t, tour)
						held.change(t, tour)
					}
					comment := createThreadComment(t, tour.handler, held.key, map[string]any{
						"body": "Say it as it was.", "anchor": map[string]any{"artifact": held.slug, "quote": suggestion.quote},
						"suggestion": map[string]any{"replace_with": suggestion.with},
					}, "alice")
					awaitSettled(t, tour.database, held.id)
					request := tourRequest{Path: map[string]string{"id": comment.ID}, Body: maps.Clone(body), As: tourPerson("alice")}
					if suggestion.bySession {
						request.Body.(map[string]any)["actor"], request.As = createProofSession, tourBearer("agent-token")
					}
					return tour, request
				},
				ExpectEvents: func(t *testing.T, tour *routeTour, request tourRequest) createProofEventBuilder {
					number := tour.latestVersion(t, held.id) + 1
					return func(_ *testing.T, _ *httptest.ResponseRecorder, rows []createProofRow) []createProofExpectedEvent {
						expected := []createProofExpectedEvent{
							createProofEventFields("artifact.version", held.owner, map[string]any{"artifact_id": held.id, "version.number": number, "version.named": true}),
							createProofEventFields("suggestion.accepted", held.owner, map[string]any{"id": request.Path["id"], "resolved": true, "suggestion.accepted": true, "suggestion.replace_with": suggestion.with}),
						}
						if suggestion.restores {
							return slices.Insert(expected, 0, createProofCarriedEvent(held, number, createProofTextRestored))
						}
						return append(expected, createProofBlockAskEvent(rows, held.owner, held.id))
					}
				},
			})
		}
	}
	return fixtures
}

func sessionCreateProofFixtures() []createProofFixture {
	var fixtures []createProofFixture
	for _, version := range []string{"/api/v1", "/api/v2"} {
		reply := map[string]string{"/api/v1": "/comments/{id}/reply", "/api/v2": "/comments/{id}/replies"}[version]
		fixtures = append(fixtures,
			createProofFixture{
				Route: "POST " + version + "/issues", Variant: "spec-with-a-question-block-by-a-session", Status: http.StatusCreated,
				Stores: map[string]int{"issues": 1, "artifacts": 1, "artifact_versions": 1, "doc_updates": 1, "asks": 1, "ask_followers": 1},
				Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
					return tour, tourRequest{As: tourBearer("agent-token"), Body: map[string]any{
						"project": tour.project(t), "title": "Rollout " + uuid.NewString(), "spec": "# Rollout\n\n" + tourQuestionBlock, "actor": createProofSession,
					}}
				},
				ExpectEvents: func(*testing.T, *routeTour, tourRequest) createProofEventBuilder {
					return func(t *testing.T, first *httptest.ResponseRecorder, rows []createProofRow) []createProofExpectedEvent {
						answer := createProofAnswer(t, first)
						key, document := createProofAnswerID(t, answer, "key"), createProofAnswerID(t, answer, "primary_artifact_id")
						return []createProofExpectedEvent{
							createProofEventFields("issue.created", "issue:"+key, map[string]any{"key": key, "primary_artifact_id": document}),
							createProofBlockAskEvent(rows, "issue:"+key, document),
						}
					}
				},
			},
			createProofFixture{
				Route: "POST " + version + "/issues", Variant: "waits-for-an-issue-in-a-component", Status: http.StatusCreated,
				Stores: map[string]int{"issues": 1, "artifacts": 1, "artifact_versions": 1, "doc_updates": 1, "issue_links": 1, "issue_component_members": 1},
				Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
					component, blocker := createProofComponentTour(t)
					return component, tourRequest{As: tourPerson("alice"), Body: map[string]any{
						"project": createProofArchitectureProject, "title": "Rollout " + uuid.NewString(), "needs": []string{blocker.Key},
						"components": map[string]any{"mode": "explicit", "ids": []string{"keyed-import"}},
					}}
				},
			},
			createProofFixture{
				Route: "POST " + version + "/artifacts/{id}/asks", Variant: "opened-by-a-session", Status: http.StatusCreated,
				Stores: map[string]int{"asks": 1, "ask_followers": 1},
				Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
					return tour, tourRequest{Path: map[string]string{"id": tour.document(t)}, As: tourBearer("agent-token"),
						Body: map[string]any{"question": "Which branch should ship?", "actor": createProofSession}}
				},
			},
			createProofFixture{
				Route: "POST " + version + "/artifacts/{id}/comments", Variant: "mentions-a-session", Status: http.StatusCreated,
				Stores:      map[string]int{"comments": 1, "comment_mentions": 1, "comment_deliveries": 1, "delivery_intents": 1},
				ReplayMoves: []string{"deliveries"},
				Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
					return tour, tourRequest{Path: map[string]string{"id": tour.document(t)}, As: tourPerson("alice"),
						Body: map[string]any{"body": "Can this ship?", "mentions": []map[string]any{{"target": "session:" + tourRecipient}}}}
				},
				ExpectEvents: func(_ *testing.T, _ *routeTour, request tourRequest) createProofEventBuilder {
					return func(t *testing.T, first *httptest.ResponseRecorder, _ []createProofRow) []createProofExpectedEvent {
						id, owner := createProofAnswerID(t, createProofAnswer(t, first), "id"), "artifact:"+request.Path["id"]
						return []createProofExpectedEvent{
							createProofEventFields("comment.created", owner, map[string]any{"id": id, "body": "Can this ship?", "author.kind": "user", "author.id": "alice", "artifact_id": request.Path["id"], "issue_key": nil}),
							createProofReceipt("comment.delivery", owner, id, "session:"+tourRecipient, "steer", tourRecipient, 1),
						}
					}
				},
			},
		)
		for _, under := range []struct {
			route, member string
			setup         func(*testing.T, *routeTour) (map[string]string, string, string)
		}{
			{"/issues/{key}/comments", "issue_key", func(t *testing.T, tour *routeTour) (map[string]string, string, string) {
				issue := tour.issue(t)
				return map[string]string{"key": issue.Key}, "issue:" + issue.Key, tour.ask(t, issue)
			}},
			{"/artifacts/{id}/comments", "artifact_id", func(t *testing.T, tour *routeTour) (map[string]string, string, string) {
				document := tour.document(t)
				ask := decodeBody[model.Ask](t, outsidePerson("alice").must(t, tour.handler, http.MethodPost, "/api/v1/artifacts/"+document+"/asks",
					map[string]any{"question": "Which branch should ship?"}, http.StatusCreated)).ID
				return map[string]string{"id": document}, "artifact:" + document, ask
			}},
		} {
			fixtures = append(fixtures, createProofFixture{
				Route: "POST " + version + under.route, Variant: "under-an-ask-by-a-session", Status: http.StatusCreated,
				Stores: map[string]int{"comments": 1, "ask_followers": 1},
				Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
					path, _, ask := under.setup(t, tour)
					return tour, tourRequest{Path: path, As: tourBearer("agent-token"), Body: map[string]any{"body": "The release branch.", "ask_id": ask, "actor": createProofSession}}
				},
				ExpectEvents: func(_ *testing.T, _ *routeTour, request tourRequest) createProofEventBuilder {
					return func(t *testing.T, first *httptest.ResponseRecorder, _ []createProofRow) []createProofExpectedEvent {
						owner, held := "issue:"+request.Path["key"], request.Path["key"]
						if under.member == "artifact_id" {
							owner, held = "artifact:"+request.Path["id"], request.Path["id"]
						}
						return []createProofExpectedEvent{createProofEventFields("comment.created", owner, map[string]any{
							"id": createProofAnswerID(t, createProofAnswer(t, first), "id"), "body": "The release branch.", "author.kind": "session", "author.id": tourRecipient,
							"ask_id": request.Body.(map[string]any)["ask_id"], under.member: held,
						})}
					}
				},
			})
		}
		fixtures = append(fixtures, createProofFixture{
			Route: "POST " + version + reply, Variant: "under-an-ask-by-a-session", Status: http.StatusCreated,
			Stores: map[string]int{"comments": 1, "ask_followers": 1},
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				issue := tour.issue(t)
				comment := createThreadComment(t, tour.handler, issue.Key, map[string]any{
					"body": "Which branch?", "ask_id": tour.ask(t, issue), "mentions": []map[string]any{{"target": "session:" + tourRecipient}}, "delivery": "btw",
				}, "alice")
				settledCommentDeliveries(t, tour.database, comment.ID)
				return tour, tourRequest{Path: map[string]string{"id": comment.ID}, As: tourBearer("agent-token"),
					Body: map[string]any{"actor": createProofSession, "attempt": 1, "body": "The release branch."}}
			},
			ExpectEvents: func(t *testing.T, tour *routeTour, request tourRequest) createProofEventBuilder {
				comment, err := createProofEventServer(t, tour).loadComment(t.Context(), tour.database.Pool, request.Path["id"])
				if err != nil {
					t.Fatal(err)
				}
				return func(t *testing.T, first *httptest.ResponseRecorder, _ []createProofRow) []createProofExpectedEvent {
					return []createProofExpectedEvent{createProofEventFields("comment.answered", "issue:"+deref(comment.IssueKey), map[string]any{
						"id": createProofAnswerID(t, createProofAnswer(t, first), "id"), "body": "The release branch.", "author.kind": "session", "author.id": tourRecipient,
						"ask_id": deref(comment.AskID), "answers": comment.ID, "issue_key": deref(comment.IssueKey),
					})}
				}
			},
		}, createProofFixture{
			Route: "POST " + version + "/artifacts/{id}/approval-requests", Variant: "requested-by-a-session", Status: http.StatusCreated,
			Stores: map[string]int{"asks": 1, "ask_followers": 1}, Acknowledgement: createProofFreshApprovalAck,
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				return tour, tourRequest{Path: map[string]string{"id": tour.issue(t).Document}, As: tourBearer("agent-token"),
					Body: map[string]any{"summary": "The rollout as it stands.", "actor": createProofSession}}
			},
		})
	}
	return fixtures
}
