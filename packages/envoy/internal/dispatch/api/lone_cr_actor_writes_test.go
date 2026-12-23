package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const actorWriter = "session-actor-writer"

// An actor's id is stored unchanged. Author checks still compare exact session identities: a
// spelling with a CR is not the plain author's id, but it can write and correct its own post.
//
//nolint:paralleltest // it swaps the default logger (identifierWarnings, logtest.SetDefault).
func TestABodyActorIDWithALoneCRWarnsAndKeepsExactIdentity(t *testing.T) {
	logs := identifierWarnings(t)
	live := &liveRegistry{}
	handler, database, _ := claimHandler(t, live)
	handler = eachIdentifierCaller(handler)
	as := func(session string, body map[string]any) map[string]any {
		body["actor"] = answersActor(session)
		return body
	}
	projects := 0
	issue := func(t *testing.T) string {
		t.Helper()
		projects++
		return createInteractionIssue(t, handler, fmt.Sprintf("CA%c%c", 'A'+projects/26, 'A'+projects%26), "A session's writes", "A spec\n").Key
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, kind := range []string{"comments", "messages", "asks"} {
			for _, method := range []string{http.MethodPatch, http.MethodDelete} {
				if kind == "asks" && method == http.MethodDelete {
					continue
				}
				t.Run(method+" "+prefix+"/"+kind+"/{id}", func(t *testing.T) {
					key := issue(t)
					create := func(writer string) string {
						t.Helper()
						if kind == "asks" {
							return openAskAs(t, handler, key, writer, "Ship it today?")
						}
						return createdID(t, sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/"+kind, as(writer, map[string]any{"body": "The first words."})))
					}
					edit := func(id, writer string) *httptest.ResponseRecorder {
						body := map[string]any{}
						if method == http.MethodPatch {
							if kind == "asks" {
								body["question"] = "Ship it tonight?"
							} else {
								body["body"] = "The second words."
							}
						}
						return sessionRequest(t, handler, method, prefix+"/"+kind+"/"+id, as(writer, body))
					}
					snapshot := func(id string) string {
						return storedText(t, database, "the post", `select to_jsonb(p)::text from `+kind+` p where id = $1::uuid`, id)
					}
					event := strings.TrimSuffix(kind, "s") + ".edited"
					if method == http.MethodDelete {
						event = strings.TrimSuffix(kind, "s") + ".deleted"
					}
					id := create(actorWriter)
					before := snapshot(id)
					events := issueEventCount(t, database, key, event)
					for _, writer := range loneCRForms(actorWriter) {
						response := identifierWrite(t, logs, method+" "+prefix+"/"+kind+"/{id}", "actor.id", writer, func() *httptest.ResponseRecorder { return edit(id, writer) })
						expectRefusal(t, "a different exact author", response, http.StatusForbidden, "NOT_AUTHOR")
						if snapshot(id) != before || issueEventCount(t, database, key, event) != events {
							t.Fatal("another identity changed the post or appended an event")
						}
					}
					// Every form can author a post and correct that same post. This checks both the
					// row's stored identity and the successful side of its exact comparison.
					for _, writer := range identifierForms(actorWriter) {
						own := create(writer)
						if got := storedText(t, database, "the post's author", `select author->>'id' from `+kind+` where id = $1::uuid`, own); got != writer {
							t.Errorf("author = %q, want %q", got, writer)
						}
						response := identifierWrite(t, logs, method+" "+prefix+"/"+kind+"/{id}", "actor.id", writer, func() *httptest.ResponseRecorder { return edit(own, writer) })
						wantStatus(t, "the exact author's correction", response, http.StatusOK)
						if method == http.MethodDelete {
							if countRows(t, database, `select count(*) from `+kind+` where id = $1::uuid and deleted_at is not null`, own) != 1 {
								t.Fatal("the post is not deleted")
							}
						} else {
							column, want := "body", "The second words."
							if kind == "asks" {
								column, want = "question", "Ship it tonight?"
							}
							if got := storedText(t, database, "the correction", `select `+column+` from `+kind+` where id = $1::uuid`, own); got != want {
								t.Errorf("corrected text = %q, want %q", got, want)
							}
						}
						if got := latestEventActor(t, database, key, event).ID; got != writer {
							t.Errorf("event actor = %q, want %q", got, writer)
						}
					}
				})
			}
		}
		t.Run(prefix+" claim and release", func(t *testing.T) {
			key := issue(t)
			wantStatus(t, "move the claimable issue", dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"status": "todo"}, "alice"), http.StatusOK)
			method := map[string]string{"/api/v1": http.MethodPost, "/api/v2": http.MethodPut}[prefix]
			for _, writer := range identifierForms(actorWriter) {
				live.set(writer)
				for _, verb := range []string{method, http.MethodDelete} {
					response := identifierWrite(t, logs, verb+" "+prefix+"/issues/{key}/claim", "actor.id", writer, func() *httptest.ResponseRecorder {
						return bearerRequest(t, handler, verb, prefix+"/issues/"+key+"/claim", as(writer, map[string]any{}))
					})
					wantStatus(t, "the exact holder's claim write", response, http.StatusOK)
					want, event := writer, "issue.claimed"
					if verb == http.MethodDelete {
						want, event = "", "issue.released"
					}
					if got := storedText(t, database, "the claim holder", `select coalesce(claimed_by->>'id', '') from issues where key = $1`, key); got != want {
						t.Errorf("holder = %q, want %q", got, want)
					}
					if got := latestEventActor(t, database, key, event).ID; got != writer {
						t.Errorf("event actor = %q, want %q", got, writer)
					}
				}
			}
		})
		t.Run(prefix+" retract", func(t *testing.T) {
			key := issue(t)
			uploadDocument(t, handler, "/api/v1/issues/"+key, "verification.md", twoChecks)
			result := recordResultAsSession(t, handler, key, actorWriter, resultBody("k1", "pass", headCommit, nil))
			method, route := http.MethodPost, "POST /api/v1/results/{id}/retract"
			if prefix == "/api/v2" {
				method, route = http.MethodPut, "PUT /api/v2/results/{id}/state"
			}
			send := func(id, writer string) *httptest.ResponseRecorder {
				if prefix == "/api/v1" {
					return retractAsSession(t, handler, id, writer, "The run used the wrong commit.")
				}
				return bearerRequest(t, handler, method, prefix+"/results/"+id+"/state", as(writer, map[string]any{"state": "retracted", "reason": "The run used the wrong commit."}))
			}
			for _, writer := range loneCRForms(actorWriter) {
				response := identifierWrite(t, logs, route, "actor.id", writer, func() *httptest.ResponseRecorder { return send(result.ID, writer) })
				expectRefusal(t, "another session's retraction", response, http.StatusForbidden, "RETRACTION_FORBIDDEN")
				if _, stands := storedRetraction(t, database, result.ID); stands || retractionEventsOn(t, database, key) != 0 {
					t.Fatal("another identity retracted the result")
				}
			}
			for _, writer := range identifierForms(actorWriter) {
				own := recordResultAsSession(t, handler, key, writer, resultBody("k1", "pass", headCommit, nil))
				response := identifierWrite(t, logs, route, "actor.id", writer, func() *httptest.ResponseRecorder { return send(own.ID, writer) })
				wantStatus(t, "the recording session's retraction", response, map[string]int{"/api/v1": http.StatusCreated, "/api/v2": http.StatusOK}[prefix])
				if retraction, stands := storedRetraction(t, database, own.ID); !stands || retraction.Session != writer {
					t.Errorf("retraction = %+v, stands %t, want session %q", retraction, stands, writer)
				}
				if got := latestEventActor(t, database, key, "result.retracted").ID; got != writer {
					t.Errorf("event actor = %q, want %q", got, writer)
				}
			}
		})
	}
	for _, kind := range []string{"asks", "comments"} {
		t.Run("PUT /api/v2/"+kind+"/{id}/state resolved", func(t *testing.T) {
			key := issue(t)
			for _, writer := range identifierForms(actorWriter) {
				id := ""
				body := map[string]any{"state": "resolved"}
				column, event := "resolved_by", "comment.resolved"
				if kind == "asks" {
					id = openAskAs(t, handler, key, "session-asker", "Ship it?")
					body["reason"] = "Settled in the thread."
					column, event = "resolution->'actor'", "ask.resolved"
				} else {
					id = createdID(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Which day do we cut the release?"}, "alice"))
				}
				response := identifierWrite(t, logs, "PUT /api/v2/"+kind+"/{id}/state", "actor.id", writer, func() *httptest.ResponseRecorder {
					return bearerRequest(t, handler, http.MethodPut, "/api/v2/"+kind+"/"+id+"/state", as(writer, body))
				})
				wantStatus(t, "resolve", response, http.StatusOK)
				if got := storedText(t, database, "the resolver", `select `+column+`->>'id' from `+kind+` where id = $1::uuid`, id); got != writer {
					t.Errorf("resolver = %q, want %q", got, writer)
				}
				if got := latestEventActor(t, database, key, event).ID; got != writer {
					t.Errorf("event actor = %q, want %q", got, writer)
				}
			}
		})
	}
}

//nolint:paralleltest // it swaps the default logger (identifierWarnings, logtest.SetDefault).
func TestAFollowerPathSessionWithALoneCRWarnsAndKeepsItsTrim(t *testing.T) {
	logs := identifierWarnings(t)
	handler, database := newTestHandlerWithStore(t)
	handler = eachIdentifierCaller(handler)
	projects := 0
	issue := func(t *testing.T) string {
		t.Helper()
		projects++
		return createInteractionIssue(t, handler, fmt.Sprintf("CF%c%c", 'A'+projects/26, 'A'+projects%26), "Followers of an ask or thread", "A spec\n").Key
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix+" asks", func(t *testing.T) {
			key := issue(t)
			ask := openAskAs(t, handler, key, "session-asker", "Ship it?")
			for _, sent := range identifierForms("session-follower") {
				trimmed := strings.TrimSpace(sent)
				legacy := strings.ContainsAny(trimmed, "\r\n")
				for _, method := range []string{http.MethodPut, http.MethodDelete} {
					if legacy && method == http.MethodDelete {
						seedExec(t, database, "a legacy ask follower",
							`insert into ask_followers (ask_id, session_id) values ($1, $2)`, ask, trimmed)
					}
					before := countRows(t, database, `select count(*) from events where type like 'ask.follower_%' and payload->>'ask_id' = $1 and payload->>'session_id' = $2`, ask, trimmed)
					response := identifierWrite(t, logs, method+" "+prefix+"/asks/{id}/followers/{session_id}", "session_id", sent, func() *httptest.ResponseRecorder {
						return dispatchRequest(t, handler, method, prefix+"/asks/"+ask+"/followers/"+url.PathEscape(sent), nil, "alice")
					})
					if legacy && method == http.MethodPut {
						wantStatus(t, "the follower write", response, http.StatusBadRequest)
						if n := countRows(t, database, `select count(*) from ask_followers where ask_id = $1::uuid and session_id = $2`, ask, trimmed); n != 0 {
							t.Errorf("followers under invalid ID %q = %d, want none", trimmed, n)
						}
						if n := countRows(t, database, `select count(*) from events where type like 'ask.follower_%' and payload->>'ask_id' = $1 and payload->>'session_id' = $2`, ask, trimmed); n != before {
							t.Errorf("invalid follower write appended %d events, want none", n-before)
						}
						continue
					}
					status, rows := http.StatusNoContent, int64(0)
					if method == http.MethodPut {
						rows = 1
						if prefix == "/api/v2" {
							status = http.StatusOK
						}
					}
					wantStatus(t, "the follower write", response, status)
					if n := countRows(t, database, `select count(*) from ask_followers where ask_id = $1::uuid and session_id = $2`, ask, trimmed); n != rows {
						t.Errorf("followers under %q = %d, want %d", trimmed, n, rows)
					}
					if n := countRows(t, database, `select count(*) from events where type like 'ask.follower_%' and payload->>'ask_id' = $1 and payload->>'session_id' = $2`, ask, trimmed); n != before+1 {
						t.Errorf("follower events = %d, want %d", n, before+1)
					}
				}
			}
		})
	}
	t.Run("v1 comment thread", func(t *testing.T) {
		key := issue(t)
		root := createdID(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Which day do we cut the release?"}, "alice"))
		for _, sent := range identifierForms("session-follower") {
			trimmed := strings.TrimSpace(sent)
			legacy := strings.ContainsAny(trimmed, "\r\n")
			for _, method := range []string{http.MethodPut, http.MethodDelete} {
				if legacy && method == http.MethodDelete {
					seedExec(t, database, "a legacy thread follower",
						`insert into comment_thread_follows (comment_id, session_id, follows) values ($1, $2, true)`, root, trimmed)
				}
				before := countRows(t, database, `select count(*) from events where type like 'thread.follower_%' and payload->>'comment_id' = $1 and payload->>'session_id' = $2`, root, trimmed)
				response := identifierWrite(t, logs, method+" /api/v1/comments/{id}/followers/{session_id}", "session_id", sent, func() *httptest.ResponseRecorder {
					return dispatchRequest(t, handler, method, "/api/v1/comments/"+root+"/followers/"+url.PathEscape(sent), nil, "alice")
				})
				if legacy && method == http.MethodPut {
					wantStatus(t, "the thread choice", response, http.StatusBadRequest)
					if n := countRows(t, database, `select count(*) from comment_thread_follows where comment_id = $1::uuid and session_id = $2`, root, trimmed); n != 0 {
						t.Errorf("choices under invalid ID %q = %d, want none", trimmed, n)
					}
					if n := countRows(t, database, `select count(*) from events where type like 'thread.follower_%' and payload->>'comment_id' = $1 and payload->>'session_id' = $2`, root, trimmed); n != before {
						t.Errorf("invalid thread choice appended %d events, want none", n-before)
					}
					continue
				}
				wantStatus(t, "the thread choice", response, http.StatusNoContent)
				if n := countRows(t, database, `select count(*) from comment_thread_follows where comment_id = $1::uuid and session_id = $2 and follows = $3`, root, trimmed, method == http.MethodPut); n != 1 {
					t.Errorf("choices under %q = %d, want 1", trimmed, n)
				}
				if n := countRows(t, database, `select count(*) from events where type like 'thread.follower_%' and payload->>'comment_id' = $1 and payload->>'session_id' = $2`, root, trimmed); n != before+1 {
					t.Errorf("choice events = %d, want %d", n, before+1)
				}
			}
		}
	})
}

// Personal tokens keep the existing session trims in both the query and the body. Equal v2
// answered and declined PUTs keep their old act and append no event, even if the new id holds a CR.
//
//nolint:paralleltest // it swaps the default logger (identifierWarnings, logtest.SetDefault).
func TestAnActSessionWithALoneCRWarnsAndKeepsItsTrimAndNoOp(t *testing.T) {
	logs := identifierWarnings(t)
	handler, database := newTestHandlerWithStore(t)
	handler = eachIdentifierCaller(handler)
	token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
	projects := 0
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, state := range []string{"answered", "declined"} {
			for _, field := range []string{"session", "actor.id"} {
				t.Run(prefix+" "+state+" "+field, func(t *testing.T) {
					projects++
					key := createInteractionIssue(t, handler, fmt.Sprintf("CS%c%c", 'A'+projects/26, 'A'+projects%26), "An agent acting for its person", "A spec\n").Key
					method, pattern := http.MethodPut, prefix+"/asks/{id}/state"
					if prefix == "/api/v1" {
						method = http.MethodPost
						if state == "answered" {
							pattern = prefix + "/asks/{id}/answer"
						} else {
							pattern = prefix + "/asks/{id}/decline"
						}
					}
					send := func(ask, session string) *httptest.ResponseRecorder {
						body := map[string]any{}
						if state == "answered" {
							body["selected"], body["expected_edited_at"] = []string{"Yes"}, nil
						} else if prefix == "/api/v1" {
							body["note"] = "No view."
						} else {
							body["reason"] = "No view."
						}
						if prefix == "/api/v2" {
							body["state"] = state
						}
						path := strings.ReplaceAll(pattern, "{id}", ask)
						if field == "session" {
							path += "?session=" + url.QueryEscape(session)
						} else {
							body["actor"] = answersActor(session)
						}
						return agentRequest(t, handler, method, path, body, token.Token)
					}
					actOf := func(ask string) *model.ActorAct {
						if state == "answered" {
							return storedAskAnswer(t, database, ask).Act
						}
						return storedAskResolution(t, database, ask).Actor.Act
					}
					for index, sent := range append(identifierForms(actingSession), "\r") {
						ask := openAskAs(t, handler, key, "session-asking", fmt.Sprintf("Which option, %d?", index))
						response := identifierWrite(t, logs, method+" "+pattern, field, sent, func() *httptest.ResponseRecorder { return send(ask, sent) })
						wantStatus(t, "the person's act", response, http.StatusOK)
						if act := actOf(ask); act == nil || act.Session != strings.TrimSpace(sent) {
							t.Fatalf("act = %+v, want session %q", act, strings.TrimSpace(sent))
						}
						if prefix == "/api/v2" {
							column := "answer"
							if state == "declined" {
								column = "resolution"
							}
							before := storedText(t, database, "the stored act", `select `+column+`::text from asks where id = $1::uuid`, ask)
							events := countRows(t, database, `select count(*) from events where issue_key = $1 and type in ('ask.answered', 'ask.resolved')`, key)
							for _, again := range identifierForms(actingSession) {
								response := identifierWrite(t, logs, method+" "+pattern, field, again, func() *httptest.ResponseRecorder { return send(ask, again) })
								wantStatus(t, "an equal PUT", response, http.StatusOK)
								if storedText(t, database, "the old act", `select `+column+`::text from asks where id = $1::uuid`, ask) != before || countRows(t, database, `select count(*) from events where issue_key = $1 and type in ('ask.answered', 'ask.resolved')`, key) != events {
									t.Fatal("an equal PUT changed the act or appended an event")
								}
							}
						}
					}
				})
			}
		}
	}
}

// A settings write by a credential without the person scope names its session in the session
// query parameter, and that session is warned of as sent, before the trim that records it: a CR at
// either end warns as well as one inside, under the field session, on each route that reads it.
func TestASettingsWriterQuerySessionWithALoneCRWarnsBeforeItsTrim(t *testing.T) {
	// Not parallel: it swaps the default logger (identifierWarnings, logtest.SetDefault).
	logs := identifierWarnings(t)
	handler, database := newTestHandlerWithStore(t)
	handler = eachIdentifierCaller(handler)
	createDefaultAssigneeProject(t, handler, "LCRS", "Settings writes")
	token := personalTokenHolding(t, database, model.ScopeSettings)
	for _, write := range []struct {
		method, route, path string
		body                any
	}{
		{http.MethodPut, "/api/v1/projects/{key}/default-assignee", "/api/v1/projects/LCRS/default-assignee", map[string]any{"assignee": "bob"}},
		{http.MethodDelete, "/api/v1/projects/{key}/proven-sessions", "/api/v1/projects/LCRS/proven-sessions", nil},
		{http.MethodDelete, "/api/v1/projects/{key}/spec-sources/{owner}/{repo}", "/api/v1/projects/LCRS/spec-sources/acme/app", nil},
		{http.MethodPatch, "/api/v2/projects/{key}", "/api/v2/projects/LCRS", map[string]any{"default_assignee": "bob"}},
	} {
		t.Run(write.method+" "+write.route, func(t *testing.T) {
			for _, sent := range append(identifierForms("settings-writer"), "\r") {
				identifierWrite(t, logs, write.method+" "+write.route, "session", sent, func() *httptest.ResponseRecorder {
					return agentRequest(t, handler, write.method, write.path+"?session="+url.QueryEscape(sent), write.body, token)
				})
			}
		})
	}
}
