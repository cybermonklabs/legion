package api

import (
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The session that wrote a post in S's conversation and is neither S nor its successor.
const conversationWriter = "s-delta"

// gatedRoute is one route on which a session answers or takes a delivery of the post its path names.
type gatedRoute struct {
	apiRoute
	answers bool
	// forbidden is the code of its 403 to a session the delivery is not for, and notFound of its 404.
	forbidden, notFound string
}

// unknown is what the route answers for an id nobody holds to a token bound to one project: the
// project check's refusal where the route writes in a project, and its 404 elsewhere.
func (route gatedRoute) unknown() directAnswer {
	if route.Scope == scopeProject {
		return directAnswer{http.StatusForbidden, "PROJECT_SCOPE"}
	}
	return directAnswer{http.StatusNotFound, route.notFound}
}

func (route gatedRoute) name() string {
	return route.Method + " " + strings.ReplaceAll(route.Pattern, "/", ".")
}

func (route gatedRoute) path(post string, attempt int) string {
	return strings.NewReplacer("{id}", post, "{attempt}", strconv.Itoa(attempt)).Replace(route.Pattern)
}

// body is a request of attempt that names no actor: an answer whose kind member, body or error, is
// text, or a take.
func (route gatedRoute) body(kind, text string, attempt int) map[string]any {
	if !route.answers {
		return map[string]any{"state": "accepted"}
	}
	return map[string]any{"attempt": attempt, kind: text}
}

// gatedRoutes is every route of the table the gate holds, which is every route directPostRoutes
// gives the rule of an answer or of a take.
func (rig *directPostRig) gatedRoutes(t *testing.T) []gatedRoute {
	t.Helper()
	var gated []gatedRoute
	held := map[string]bool{}
	for _, route := range rig.served.routes() {
		if !answersDelivery(route) {
			continue
		}
		held[route.Method+" "+route.Pattern] = true
		row := gatedRoute{apiRoute: route, answers: true, forbidden: "REPLY_FORBIDDEN", notFound: "COMMENT_NOT_FOUND"}
		if !answersSideQuestion(route) {
			row.answers, row.forbidden = false, "ACCEPT_FORBIDDEN"
		}
		if route.ProjectOf == projectPathMessage {
			row.notFound = "MESSAGE_NOT_FOUND"
		}
		gated = append(gated, row)
	}
	for _, name := range slices.Sorted(maps.Keys(directPostRoutes)) {
		rule := directPostRoutes[name].rule
		if want := rule == ruleReply || rule == ruleTake; held[name] != want {
			t.Errorf("the gate holds %s: %t, want %t, as its rule is %s", name, held[name], want, rule)
		}
	}
	if len(gated) == 0 {
		t.Fatal("the gate holds no route")
	}
	return gated
}

// writtenIn puts a post of conversationWriter in the conversation that post heads.
func (rig *directPostRig) writtenIn(t *testing.T, post string) {
	t.Helper()
	seedExec(t, rig.database, "write a post of W in S's conversation", `
		insert into comments (id, direct_session_id, reply_to, author, body)
		values ($1, $2, $3, jsonb_build_object('kind', 'session', 'id', $4::text), 'W wrote here.')`,
		uuid.NewString(), directSession, post, conversationWriter)
}

func (rig *directPostRig) sendGated(t *testing.T, route gatedRoute, token, post string, attempt int, key string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	response := rig.sendUnderKey(t, token, route.Method, route.path(post, attempt), key, body)
	declared := func(answer routeAnswer) bool { return answer.Status == response.Code }
	if response.Code < 300 && response.Code != route.Shape.Status && !slices.ContainsFunc(route.Shape.Also, declared) {
		t.Errorf("%s answers %d, which it does not declare: %s", route.name(), response.Code, response.Body.String())
	}
	return response
}

func (rig *directPostRig) keyRows(t *testing.T) int {
	t.Helper()
	var rows int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from request_keys`).Scan(&rows); err != nil {
		t.Fatalf("count the request keys: %v", err)
	}
	return rows
}

// requireStopped fails t unless request is refused status with code, holding none of secrets,
// changing nothing of post and claiming no request key.
func (rig *directPostRig) requireStopped(
	t *testing.T, what, post string, request func() *httptest.ResponseRecorder, status int, code string, secrets ...string,
) {
	t.Helper()
	before, keys := directPostState(t, rig, post), rig.keyRows(t)
	response := request()
	requireDirectRefusal(t, what, response, status, code, "")
	requireNoneOf(t, what, response, secrets...)
	if replayed(response) {
		t.Errorf("%s: the refusal is a key's: %s", what, response.Body.String())
	}
	if after := directPostState(t, rig, post); after != before {
		t.Errorf("%s: the refused request wrote:\nbefore %s\nafter  %s", what, before, after)
	}
	if after := rig.keyRows(t); after != keys {
		t.Errorf("%s: the refused request left %d request keys, want the %d before it", what, after, keys)
	}
}

func requireNoneOf(t *testing.T, what string, response *httptest.ResponseRecorder, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(response.Body.String(), secret) {
			t.Errorf("%s: status=%d body=%s, which holds %q", what, response.Code, response.Body.String(), secret)
		}
	}
}

func requireGatePassed(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code < 200 || response.Code > 299 {
		t.Fatalf("%s: status=%d body=%s, want it taken", what, response.Code, response.Body.String())
	}
}

func withMember(body map[string]any, name string, value any) map[string]any {
	named := maps.Clone(body)
	named[name] = value
	return named
}

// TestEveryAnswerAndTakeOfADirectPostMeetsOneGate: each route on which a session answers or takes a
// delivery of the post its path names, called with a fresh request, with the same body under the key
// another session of the same person used, and under a key that holds a refusal. Every token here
// acts for alice, so the keys are shared but where the route's keys are its session's own.
//
// (a) With no private project: T, outside the conversation, is refused each time with the route's
// 403. W, which wrote in the conversation, passes the gate and no more: it takes no attempt, by a
// token of its session or of the person, is given S's stored answer, which it may read, and never
// S's stored take; naming S it is 403 ACTOR_SESSION_MISMATCH. S's confirmed successor answers, and
// takes nothing and reports no command's outcome. No refusal of what a session may do is kept, so S
// is judged for itself under the key T, W or its successor was refused under. The shared agent token
// answers and takes as the session its body names. While the listener does not answer, the
// successor's request is 503 on every route.
//
// (b) With a private project in S's conversation (privateConversations), whose tokens list another:
// S's request is taken. To W, the successor, T and the shared agent token naming S the post, answered
// or not, reads as an id nobody holds: the same status and the same words, whatever they send.
//
// In both, a Define side question is answered by its writer alone, and in (a) a post of an issue sent
// to a role is answered by the role's holder and refused to T. In (b) a side question about an ask or
// a document of the private project, deleted or not, is answered by a token of its writer that lists
// the project. By the writer's other token, and by the shared agent token naming the writer, it reads
// as an id nobody holds, also under the key that holds its answer.
//
// No refusal of the gate holds the post's or the answer's text, changes the post or claims a key, and
// each route declares every 2xx it answers here, and the 409 of an answer past a side question's wait.
//
// Production changes that fail it: the route table not mounting the gate (T's repeats); the gate
// reading no conversation (T under a kept refusal) or no actor (W naming S); a refusal of the attempt
// check kept under its key (S after W, and S after its successor); a take's stored answer read by
// whoever holds the person scope (W by the person's token); the project check leaving no post to the
// gate (S's own requests at the comment routes), or one its caller does not see (the comment routes
// of (b)); the sight gate not leaving a side question to it (the writer in (b)); either gate leaving
// to it a side question whose source the caller does not see, or none once the source is deleted.
func TestEveryAnswerAndTakeOfADirectPostMeetsOneGate(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	routes := rig.gatedRoutes(t)
	principal := ciphertoken.Caller{Person: brokerTestPerson, ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{brokerTestProject}}.Principal()
	named := readAsBeforeSuccessors{successors: []string{successorSession}, principal: principal}
	rig.listener.nameSuccessors(directSession, named)
	s, w := rig.sessionToken(directSession, false), rig.sessionToken(conversationWriter, false)
	successor, stranger := rig.sessionToken(successorSession, false), rig.sessionToken(strangerSession, false)
	const personsToken = "a-person-scoped-token-that-proves-w"
	personsAnswer := personScopedTokenAnswer(rig.caller.jkt)
	personsAnswer.Session = conversationWriter
	rig.broker.Says(personsToken, personsAnswer)

	for _, route := range routes {
		t.Run("(a) with no private project/"+route.name(), func(t *testing.T) {
			text, answer, key := directText("A direct post to S"), directText("S's answer"), uuid.NewString()
			post := rig.post(t, "v1", directSession, text)
			rig.writtenIn(t, post)
			body := route.body("body", answer, 1)
			send := func(token, key string, body map[string]any) func() *httptest.ResponseRecorder {
				return func() *httptest.ResponseRecorder { return rig.sendGated(t, route, token, post, 1, key, body) }
			}
			for _, other := range []struct{ name, token string }{{"T", stranger}, {"W", w}} {
				rig.requireStopped(t, other.name+"'s request under the key S uses next", post, send(other.token, key, body), http.StatusForbidden, route.forbidden, text, answer)
			}

			first := send(s, key, body)()
			requireGatePassed(t, "S's request", first)
			requireGatePassed(t, "S's repeat", send(s, key, body)())
			rig.requireStopped(t, "T's repeat of S's request", post, send(stranger, key, body), http.StatusForbidden, route.forbidden, text, answer)

			repeat := send(w, key, body)()
			if route.answers && !route.SessionOwnsKey {
				if repeat.Code != first.Code || !replayed(repeat) {
					t.Errorf("W's repeat of S's answer: status=%d replayed=%t body=%s, want S's stored %d", repeat.Code, replayed(repeat), repeat.Body.String(), first.Code)
				}
			} else {
				requireDirectRefusal(t, "W's repeat of S's request", repeat, http.StatusForbidden, route.forbidden, text)
				requireNoneOf(t, "W's repeat of S's request", repeat, answer)
			}
			after := send(successor, key, body)()
			if route.answers {
				requireGatePassed(t, "the successor's repeat of S's answer", after)
			} else {
				requireDirectRefusal(t, "the successor's repeat of S's take", after, http.StatusForbidden, route.forbidden, text)
				requireDirectRefusal(t, "W's repeat of S's take by the person's token", send(personsToken, key, body)(), http.StatusForbidden, route.forbidden, text)
			}

			ownKey, own := uuid.NewString(), withMember(body, "actor", sessionActorOf(directSession))
			send(s, ownKey, own)()
			for _, other := range []struct{ name, token string }{{"T", stranger}, {"W", w}} {
				rig.requireStopped(t, other.name+"'s repeat of a request that names S", post, send(other.token, ownKey, own), http.StatusForbidden, "ACTOR_SESSION_MISMATCH", text, answer)
			}

			refusedKey, unknown := uuid.NewString(), route.body("body", answer, 7)
			missing := func(token string) *httptest.ResponseRecorder {
				return rig.sendGated(t, route, token, post, 7, refusedKey, unknown)
			}
			if kept := missing(s); kept.Code != http.StatusNotFound {
				t.Fatalf("S's request of an attempt the post has not: status=%d body=%s, want 404", kept.Code, kept.Body.String())
			}
			rig.requireStopped(t, "T's repeat of S's refused request", post, func() *httptest.ResponseRecorder { return missing(stranger) }, http.StatusForbidden, route.forbidden, text, answer)
			if kept := missing(s); kept.Code != http.StatusNotFound {
				t.Errorf("S's repeat of its refused request: status=%d body=%s, want its 404 again", kept.Code, kept.Body.String())
			}

			if route.answers {
				command := rig.post(t, "v1", directSession, "/compact "+directText(""))
				requireGatePassed(t, "S's take of the command", rig.take(t, "v1", command, 1, directSession, nil))
				outcomeKey, ran := uuid.NewString(), withMember(body, "command_outcome", "ran")
				rig.requireStopped(t, "the successor's outcome under the key S uses next", command, func() *httptest.ResponseRecorder {
					return rig.sendGated(t, route, successor, command, 1, outcomeKey, ran)
				}, http.StatusForbidden, "REPLY_FORBIDDEN", text, answer)
				requireGatePassed(t, "S's outcome", rig.sendGated(t, route, s, command, 1, outcomeKey, ran))
			} else {
				taken := rig.post(t, "v1", directSession, text)
				takenKey := uuid.NewString()
				rig.requireStopped(t, "the successor's take under the key S uses next", taken, func() *httptest.ResponseRecorder {
					return rig.sendGated(t, route, successor, taken, 1, takenKey, body)
				}, http.StatusForbidden, "ACCEPT_FORBIDDEN", text)
				requireGatePassed(t, "S's take", rig.sendGated(t, route, s, taken, 1, takenKey, body))
			}

			next := rig.post(t, "v1", directSession, text)
			rig.listener.nameSuccessors(directSession, readAsBeforeSuccessors{unavailable: true})
			rig.requireStopped(t, "the successor's request while the listener does not answer", next, func() *httptest.ResponseRecorder {
				return rig.sendGated(t, route, successor, next, 1, uuid.NewString(), body)
			}, http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE", text, answer)
			rig.listener.nameSuccessors(directSession, named)
			shared := func(session string) func() *httptest.ResponseRecorder {
				return func() *httptest.ResponseRecorder {
					return bearerRequest(t, rig.handler, route.Method, route.path(next, 1), withMember(body, "actor", sessionActorOf(session)))
				}
			}
			rig.requireStopped(t, "the shared agent token naming T", next, shared(strangerSession), http.StatusForbidden, route.forbidden, text, answer)
			rig.requireStopped(t, "the shared agent token naming nobody", next, func() *httptest.ResponseRecorder {
				return bearerRequest(t, rig.handler, route.Method, route.path(next, 1), body)
			}, http.StatusBadRequest, "ACTOR_KIND", text, answer)
			if route.answers {
				own := rig.post(t, "v1", directSession, text)
				requireGatePassed(t, "the successor's own answer", rig.sendGated(t, route, successor, own, 1, uuid.NewString(), body))
			}
			requireGatePassed(t, "the shared agent token naming S", shared(directSession)())
		})
	}

	sideQuestion := func(t *testing.T, route gatedRoute) {
		answer, key := directText("It means a rule"), uuid.NewString()
		question := rig.definitionFor(t, directSession, true)
		send := func(token, key string, body map[string]any) *httptest.ResponseRecorder {
			return rig.sendGated(t, route, token, question, 1, key, body)
		}
		stop := func(what, key string, body map[string]any) {
			t.Helper()
			for _, other := range []struct{ name, token string }{{"T", stranger}, {"the successor", successor}} {
				keys := rig.keyRows(t)
				refused := send(other.token, key, body)
				requireDirectRefusal(t, other.name+"'s "+what, refused, http.StatusForbidden, "REPLY_FORBIDDEN", answer)
				if after := rig.keyRows(t); after != keys {
					t.Errorf("%s's %s left %d request keys, want the %d before it", other.name, what, after, keys)
				}
			}
		}
		want := http.StatusAccepted
		if route.Pattern == "/api/v2/messages/{id}/replies" {
			want = http.StatusNotFound
		}
		body, failed := route.body("body", answer, 1), route.body("error", "failed", 1)
		stop("answer", key, body)
		if taken := send(s, key, body); taken.Code != want {
			t.Fatalf("the writer's answer: status=%d body=%s, want %d", taken.Code, taken.Body.String(), want)
		}
		stop("repeat of the writer's answer", key, body)
		errorKey := uuid.NewString()
		reported := send(s, errorKey, failed)
		if reported.Code != want || want == http.StatusAccepted && !strings.Contains(reported.Body.String(), answer) {
			t.Errorf("the writer's error report after its answer: status=%d body=%s, want %d with the answer", reported.Code, reported.Body.String(), want)
		}
		stop("repeat of the writer's error report", errorKey, failed)
		late := rig.sendGated(t, route, s, rig.definitionFor(t, directSession, false), 1, uuid.NewString(), body)
		switch declared := slices.ContainsFunc(route.Refusals, func(refusal apicode.Refusal) bool { return refusal.Code == apicode.DefinitionAnswerLate }); {
		case want == http.StatusNotFound:
			requireDirectRefusal(t, "the writer's answer past the wait", late, http.StatusNotFound, route.notFound, answer)
		default:
			requireDirectRefusal(t, "the writer's answer past the wait", late, http.StatusConflict, "DEFINITION_ANSWER_LATE", answer)
			if route.Refusals != nil && !declared {
				t.Errorf("%s does not declare DEFINITION_ANSWER_LATE", route.name())
			}
		}
		if shared := bearerRequest(t, rig.handler, route.Method, route.path(question, 1), withMember(body, "actor", sessionActorOf(directSession))); shared.Code != want {
			t.Errorf("the shared agent token naming the writer: status=%d body=%s, want %d", shared.Code, shared.Body.String(), want)
		}
	}
	for _, route := range routes {
		if route.answers {
			t.Run("(a) a side question/"+route.name(), func(t *testing.T) { sideQuestion(t, route) })
		}
	}
	for _, route := range routes {
		if !route.answers || strings.HasSuffix(route.Pattern, "/direct-replies") {
			continue
		}
		t.Run("(a) a post of an issue to a role/"+route.name(), func(t *testing.T) {
			post := createIssueMessage(t, rig.handler, rig.issue, map[string]any{
				"body": directText("A message to a role"), "target": "role:" + directRole, "delivery": "steer",
			}, "alice").ID
			awaitIntentsSettled(t, rig.database, post)
			body := route.body("body", directText("The holder's answer"), 1)
			requireDirectRefusal(t, "T's answer", rig.sendGated(t, route, stranger, post, 1, uuid.NewString(), body), http.StatusForbidden, "REPLY_FORBIDDEN", "")
			requireGatePassed(t, "the role's holder's answer", rig.sendGated(t, route, s, post, 1, uuid.NewString(), body))
		})
	}

	private := rig.privateConversations(t)
	for _, route := range routes {
		t.Run("(b) with a private project/"+route.name(), func(t *testing.T) {
			text, answer, key, refusedKey := directText("A direct post to S"), directText("S's answer"), uuid.NewString(), uuid.NewString()
			post := rig.post(t, "v1", directSession, text)
			rig.writtenIn(t, post)
			body, missing := route.body("body", answer, 1), route.body("body", answer, 7)
			hidden := func(what string, want directAnswer, send func(id string) *httptest.ResponseRecorder) {
				t.Helper()
				var held *httptest.ResponseRecorder
				rig.requireStopped(t, what, post, func() *httptest.ResponseRecorder {
					held = send(post)
					return held
				}, want.status, want.code, text, answer)
				nobodys := uuid.NewString()
				unheld := send(nobodys)
				if held.Code != unheld.Code || strings.ReplaceAll(held.Body.String(), post, nobodys) != unheld.Body.String() {
					t.Errorf("%s reads status=%d body=%s, and of an id nobody holds status=%d body=%s", what, held.Code, held.Body.String(), unheld.Code, unheld.Body.String())
				}
			}
			type request struct {
				name    string
				attempt int
				key     string
				body    map[string]any
			}
			outsiders := func(requests ...request) {
				t.Helper()
				for _, other := range []struct{ name, token string }{{"W", w}, {"the successor", successor}, {"T", stranger}} {
					for _, request := range requests {
						hidden(other.name+"'s "+request.name, route.unknown(), func(id string) *httptest.ResponseRecorder {
							return rig.sendGated(t, route, other.token, id, request.attempt, request.key, request.body)
						})
					}
					hidden(other.name+"'s request that is no JSON", route.unknown(), func(id string) *httptest.ResponseRecorder {
						broken := rig.caller.presenting(t, route.Method, route.path(id, 1), other.token, nil)
						broken.Body, broken.ContentLength = io.NopCloser(strings.NewReader("{")), 1
						broken.Header.Set("Content-Type", "application/json")
						response := httptest.NewRecorder()
						rig.handler.ServeHTTP(response, broken)
						return response
					})
				}
				hidden("the shared agent token naming S", directAnswer{http.StatusNotFound, route.notFound}, func(id string) *httptest.ResponseRecorder {
					return bearerRequest(t, rig.handler, route.Method, route.path(id, 1), withMember(body, "actor", sessionActorOf(directSession)))
				})
			}
			failed := route.body("error", "failed", 1)
			outsiders(request{"request under the key S uses next", 1, key, body}, request{"error report", 1, uuid.NewString(), failed})
			var answered int
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select count(*) from comment_deliveries where comment_id = $1 and (reply_id is not null or accepted_at is not null)`, post).Scan(&answered); err != nil {
				t.Fatalf("read the attempt of %s: %v", post, err)
			}
			if answered != 0 {
				t.Errorf("the outsiders' requests answered or took the attempt of %s", post)
			}

			requireGatePassed(t, "S's request", rig.sendGated(t, route, s, post, 1, key, body))
			if kept := rig.sendGated(t, route, s, post, 7, refusedKey, missing); kept.Code != http.StatusNotFound {
				t.Fatalf("S's request of an attempt the post has not: status=%d body=%s, want 404", kept.Code, kept.Body.String())
			}
			outsiders(
				request{"request", 1, uuid.NewString(), body}, request{"error report", 1, uuid.NewString(), failed},
				request{"repeat of S's request", 1, key, body}, request{"repeat of S's refused request", 7, refusedKey, missing},
			)
		})
	}
	for _, route := range routes {
		if route.answers {
			t.Run("(b) a side question/"+route.name(), func(t *testing.T) { sideQuestion(t, route) })
		}
	}

	ask := postID(t, rig.answeredComment(t, "/api/v1/issues/"+rig.issueOf(t, private)+"/asks", map[string]any{
		"question": directText("Which rule?"), "options": []map[string]string{{"label": "One"}, {"label": "Two"}},
	}))
	deleted := createProjectDocument(t, rig.handler, "PRSG", "Deleted notes", "# Deleted notes\n").ID
	markDeleted(t, rig.database, deleted, 1)
	const seesSource = "a-token-of-s-that-lists-the-private-project"
	seesSourceAnswer := liveNamedToken(rig.caller.jkt)
	seesSourceAnswer.Session, seesSourceAnswer.Projects = directSession, []string{"PRSG"}
	rig.broker.Says(seesSource, seesSourceAnswer)
	for _, source := range []struct{ name, column, id string }{
		{"an ask", "ask_id", ask},
		{"a document", "artifact_id", createProjectDocument(t, rig.handler, "PRSG", "Private notes", "# Private notes\n").ID},
		{"a deleted document", "artifact_id", deleted},
	} {
		for _, route := range routes {
			if !route.answers {
				continue
			}
			t.Run("(b) a side question about "+source.name+" of the private project/"+route.name(), func(t *testing.T) {
				answer, body := directText("It means a rule"), func(text string) map[string]any {
					return withMember(route.body("body", text, 1), "actor", sessionActorOf(directSession))
				}
				question, key := rig.definitionAbout(t, source.column, source.id, directSession, true), uuid.NewString()
				unseen := func(when string) {
					t.Helper()
					for _, caller := range []struct {
						name string
						want directAnswer
						send func(id string) *httptest.ResponseRecorder
					}{
						{"the shared agent token naming the writer", directAnswer{http.StatusNotFound, route.notFound}, func(id string) *httptest.ResponseRecorder {
							return bearerRequest(t, rig.handler, route.Method, route.path(id, 1), body(directText("Not the writer's")))
						}},
						{"the writer's token that lists another project", route.unknown(), func(id string) *httptest.ResponseRecorder {
							return rig.sendGated(t, route, s, id, 1, key, body(answer))
						}},
					} {
						what, nobodys, keys := caller.name+", "+when, uuid.NewString(), rig.keyRows(t)
						held := caller.send(question)
						requireDirectRefusal(t, what, held, caller.want.status, caller.want.code, answer)
						if after := rig.keyRows(t); after != keys {
							t.Errorf("%s left %d request keys, want the %d before it", what, after, keys)
						}
						if unheld := caller.send(nobodys); held.Code != unheld.Code || strings.ReplaceAll(held.Body.String(), question, nobodys) != unheld.Body.String() {
							t.Errorf("%s reads status=%d body=%s, and of an id nobody holds status=%d body=%s", what, held.Code, held.Body.String(), unheld.Code, unheld.Body.String())
						}
					}
				}
				unseen("before the answer")
				want := http.StatusAccepted
				if route.Pattern == "/api/v2/messages/{id}/replies" {
					want = http.StatusNotFound
				}
				for _, request := range []string{"answer", "repeat"} {
					taken := rig.sendGated(t, route, seesSource, question, 1, key, body(answer))
					if taken.Code != want || want == http.StatusAccepted && !strings.Contains(taken.Body.String(), answer) {
						t.Fatalf("the %s of the writer, who sees the source: status=%d body=%s, want %d with its answer", request, taken.Code, taken.Body.String(), want)
					}
				}
				unseen("after the answer, under its key")
			})
		}
	}
}

// issueOf is the issue that the comment post is on.
func (rig *directPostRig) issueOf(t *testing.T, post string) string {
	t.Helper()
	var issue string
	if err := rig.database.Pool.QueryRow(t.Context(), `select issue_key from comments where id = $1`, post).Scan(&issue); err != nil {
		t.Fatalf("read the issue of comment %s: %v", post, err)
	}
	return issue
}

// TestAReplyToOutsideTheOwnerIsJudgedForEachCallerUnderOneKey: S, T and alice at a browser, who share
// their request keys, send one body whose reply_to names S's direct post to a comment create of an
// issue and of a document, under one key and in each order. S is told each time the command that
// answers the post, and the others each time what an id no comment holds is: neither refusal is
// kept, and nothing is stored. Another 400 of the same routes stays kept.
//
// Production change that fails it: either refusal kept under its key.
func TestAReplyToOutsideTheOwnerIsJudgedForEachCallerUnderOneKey(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	post := rig.post(t, "v1", directSession, directText("A direct post answered on an issue"))
	document := createProjectDocument(t, rig.handler, "REL", "Reply notes", "# Reply notes\n").ID
	type caller struct {
		name string
		told bool
		send func(t *testing.T, path, key string, body map[string]any) *httptest.ResponseRecorder
	}
	byToken := func(session string) func(t *testing.T, path, key string, body map[string]any) *httptest.ResponseRecorder {
		return func(t *testing.T, path, key string, body map[string]any) *httptest.ResponseRecorder {
			return rig.sendUnderKey(t, rig.sessionToken(session, false), http.MethodPost, path, key, body)
		}
	}
	s, stranger := caller{"S", true, byToken(directSession)}, caller{"T", false, byToken(strangerSession)}
	alice := caller{"alice", false, func(t *testing.T, path, key string, body map[string]any) *httptest.ResponseRecorder {
		request := newDispatchRequest(t, http.MethodPost, path, body, "alice")
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		return response
	}}
	for _, place := range []struct{ noun, path string }{
		{"issue", "/api/v1/issues/" + rig.issue + "/comments"},
		{"issue", "/api/v2/issues/" + rig.issue + "/comments"},
		{"document", "/api/v1/artifacts/" + document + "/comments"},
		{"document", "/api/v2/artifacts/" + document + "/comments"},
	} {
		for _, order := range [][]caller{{s, stranger}, {stranger, s}, {s, alice}, {alice, s}} {
			t.Run(place.path[5:7]+" "+place.noun+" "+order[0].name+" then "+order[1].name, func(t *testing.T) {
				before, keys, key := directPostCount(t, rig), rig.keyRows(t), uuid.NewString()
				for _, caller := range []caller{order[0], order[1], order[0]} {
					want := "reply_to must identify a comment on this owner"
					if caller.told {
						want = post + " is a direct post to your session, not a comment on this " + place.noun +
							": answer it with dispatch message --in-reply-to " + post + " --body ..."
					}
					response := caller.send(t, place.path, key, map[string]any{"body": "An answer.", "reply_to": post})
					requireDirectRefusal(t, caller.name+"'s comment", response, http.StatusBadRequest, "INVALID_COMMENT", "")
					if got := refusalMessage(response); got != want || replayed(response) {
						t.Errorf("%s is told %q, replayed %t; want %q, judged anew", caller.name, got, replayed(response), want)
					}
				}
				if after := directPostCount(t, rig); after != before {
					t.Errorf("the refused comments stored rows: %s, then %s", before, after)
				}
				if after := rig.keyRows(t); after != keys {
					t.Errorf("the refusals left %d request keys, want the %d before them", after, keys)
				}
			})
		}
		t.Run(place.path[5:7]+" "+place.noun+" another refusal", func(t *testing.T) {
			key, blank := uuid.NewString(), map[string]any{"body": "  "}
			for index, caller := range []caller{s, stranger} {
				response := caller.send(t, place.path, key, blank)
				requireDirectRefusal(t, caller.name+"'s blank comment", response, http.StatusBadRequest, "INVALID_COMMENT", "")
				if replayed(response) != (index > 0) {
					t.Errorf("%s's blank comment: replayed %t, want %t", caller.name, replayed(response), index > 0)
				}
			}
		})
	}
}

// TestAnAnswerToADirectPostThatNamesMentionsStoresNothing: at each route that answers a direct post,
// S's answer and its error report are refused 400 where they name mentions, a list or a value that
// is none, with the code the route gives a refused mention, leaving the post, its attempt and its
// request key as they were, so the answer without them is taken under the same key. T is told only
// that the post is not its own. The routes that also answer a post of an issue or a document take the
// session's answer to one as before, which mentions nobody.
//
// Production change that fails it: the gate passing an answer that names mentions, or refusing them
// for a post that is not direct.
func TestAnAnswerToADirectPostThatNamesMentionsStoresNothing(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	s, stranger := rig.sessionToken(directSession, false), rig.sessionToken(strangerSession, false)
	document := createProjectDocument(t, rig.handler, "REL", "Mention notes", "# Mention notes\n").ID
	mentions := []map[string]any{{"target": "session:" + strangerSession}}
	for _, route := range rig.gatedRoutes(t) {
		if !route.answers {
			continue
		}
		code := "MENTION_INPUT"
		if route.ProjectOf == projectPathMessage {
			code = "MESSAGE_INPUT"
		}
		t.Run("a direct post/"+route.name(), func(t *testing.T) {
			text, answer, key := directText("A direct post to S"), directText("S's answer"), uuid.NewString()
			post := rig.post(t, "v1", directSession, text)
			for _, row := range []struct {
				name     string
				kind     string
				mentions any
			}{
				{"an answer that names T", "body", mentions},
				{"an answer that names a person", "body", []map[string]any{{"target": "person:bob"}}},
				{"an answer whose mentions are no list", "body", "session:" + strangerSession},
				{"an error report that names T", "error", mentions},
			} {
				body := withMember(route.body(row.kind, answer, 1), "mentions", row.mentions)
				rig.requireStopped(t, row.name, post, func() *httptest.ResponseRecorder {
					return rig.sendGated(t, route, s, post, 1, key, body)
				}, http.StatusBadRequest, code, text, answer)
				rig.requireStopped(t, "T's: "+row.name, post, func() *httptest.ResponseRecorder {
					return rig.sendGated(t, route, stranger, post, 1, key, body)
				}, http.StatusForbidden, "REPLY_FORBIDDEN", text, answer)
			}
			taken := rig.sendGated(t, route, s, post, 1, key, withMember(route.body("body", answer, 1), "mentions", []any{}))
			if taken.Code != http.StatusCreated {
				t.Errorf("S's answer with an empty list under the same key: status=%d body=%s, want 201", taken.Code, taken.Body.String())
			}
		})
		if strings.HasSuffix(route.Pattern, "/direct-replies") {
			continue
		}
		posts := map[string]func(t *testing.T) string{
			"a post of an issue": func(t *testing.T) string {
				return createIssueMessage(t, rig.handler, rig.issue, map[string]any{
					"body": directText("A message on the issue"), "target": "session:" + directSession, "delivery": "steer",
				}, "alice").ID
			},
		}
		if route.ProjectOf == projectPathComment {
			posts["a comment of a document"] = func(t *testing.T) string {
				return postID(t, rig.answeredComment(t, "/api/v1/artifacts/"+document+"/comments", map[string]any{
					"body": directText("A comment on the document"), "mentions": []map[string]any{{"target": "session:" + directSession}},
				}))
			}
		}
		for _, name := range slices.Sorted(maps.Keys(posts)) {
			t.Run(name+"/"+route.name(), func(t *testing.T) {
				post := posts[name](t)
				awaitIntentsSettled(t, rig.database, post)
				body := withMember(route.body("body", directText("S's answer"), 1), "mentions", mentions)
				response := bearerRequest(t, rig.handler, route.Method, route.path(post, 1), withMember(body, "actor", sessionActorOf(directSession)))
				if response.Code != http.StatusCreated {
					t.Fatalf("S's answer: status=%d body=%s, want 201", response.Code, response.Body.String())
				}
				reply := postID(t, response)
				var named int
				if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from comment_mentions where comment_id = $1`, reply).Scan(&named); err != nil {
					t.Fatalf("count the answer's mentions: %v", err)
				}
				if named != 0 {
					t.Errorf("S's answer %s mentions %d parties, want none", reply, named)
				}
			})
		}
	}
}
