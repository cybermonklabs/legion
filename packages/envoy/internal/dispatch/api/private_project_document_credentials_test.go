// list alone (withinProjectScope), and a request to one read of what its caller reads
package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type countedRequestKey struct{}

type projectReads struct {
	count atomic.Int64
}

func (reads *projectReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(countedRequestKey{}) != nil && strings.Contains(data.SQL, access.Marker+"VisibleProjectsSQL") {
		reads.count.Add(1)
	}
	return ctx
}

func (*projectReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (*projectReads) counted(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), countedRequestKey{}, true)))
	})
}

func (reads *projectReads) take() int64 {
	return reads.count.Swap(0)
}

func (rig *privateProjectRig) presenting(t *testing.T, token string) func(*http.Request) {
	return func(r *http.Request) {
		signed := rig.caller.caller.Signed(t, r.Method, testServerURL+r.URL.RequestURI(), token)
		r.RemoteAddr = brokerTestAddress
		r.Header.Set("Authorization", signed.Header.Get("Authorization"))
		r.Header.Set("DPoP", signed.Header.Get("DPoP"))
	}
}

func (rig *privateProjectRig) namingTokenOf(person string) string {
	token := person + "'s token naming the private project"
	answer := liveNamedToken(rig.caller.jkt)
	answer.Person, answer.Projects = person, []string{privateTestProject}
	rig.broker.Says(token, answer)
	return token
}

// (withinProjectScope), 403 PROJECT_SCOPE, byte for byte as the same write to a document that does
func TestATokenNamingAPrivateProjectWritesOnlyWhatItsPersonReads(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	holding := func(name, token string) documentCaller {
		return documentCaller{name: name, present: rig.presenting(t, token)}
	}
	unlisted := holding("the unlisted person's token naming the private project", rig.namingTokenOf(unlistedPerson))
	listed := holding("the listed person's token naming the private project", rig.namingTokenOf(listedPerson))
	owner := holding("the owner's token naming the private project", namingToken)
	const note = `{"body":"A note on the handbook."}`
	comments := func(document string) string { return "/api/v1/artifacts/" + document + "/comments" }
	read := func(document string) string { return "/api/v1/artifacts/" + document }
	for _, row := range []struct {
		name                 string
		caller               documentCaller
		method, target, body string
		status               int
		missing              string
	}{
		{"writes the private project's document as a missing one", unlisted, http.MethodPost, comments(rig.private.document), note,
			http.StatusForbidden, comments(missingDocument)},
		{"writes the public project's document", unlisted, http.MethodPost, comments(rig.public.document), note, http.StatusCreated, ""},
		{"reads the public project's document", unlisted, http.MethodGet, read(rig.public.document), "", http.StatusOK, ""},
		{"reads the private project's document as a missing one", unlisted, http.MethodGet, read(rig.private.document), "",
			http.StatusNotFound, read(missingDocument)},
		{"writes the private project's document", listed, http.MethodPost, comments(rig.private.document), note, http.StatusCreated, ""},
		{"writes the private project's document", owner, http.MethodPost, comments(rig.private.document), note, http.StatusCreated, ""},
	} {
		name := row.method + " " + row.target + ", " + row.caller.name + " " + row.name
		answer := rig.answer(row.caller, row.method, row.target, row.body, "")
		if answer.Code != row.status {
			t.Errorf("%s: answered %d %s, want %d", name, answer.Code, strings.TrimSpace(answer.Body.String()), row.status)
		}
		if row.missing == "" {
			continue
		}
		missing := rig.answer(row.caller, row.method, row.missing, row.body, "")
		if differences := answerDifferences(answer, missing, strings.NewReplacer(missingDocument, rig.private.document)); len(differences) > 0 {
			t.Errorf("%s: %s", name, strings.Join(differences, "; "))
		}
	}
}

func TestARequestByAShortDocumentIDReadsItsCallersProjectsOnce(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	for _, c := range []struct {
		who, login string
		place      documentPlace
		status     int
	}{
		{"the owner, of the private project's document", brokerTestPerson, rig.private, http.StatusOK},
		{"the unlisted person, of the public project's document", unlistedPerson, rig.public, http.StatusOK},
		{"the unlisted person, of the private project's document", unlistedPerson, rig.private, http.StatusNotFound},
	} {
		for _, id := range []string{c.place.document, shortDocumentID(c.place.document)} {
			answer := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/artifacts/"+id, nil, c.login)
			if answer.Code != c.status {
				t.Errorf("GET /api/v1/artifacts/%s by %s: answered %d %s, want %d",
					id, c.who, answer.Code, strings.TrimSpace(answer.Body.String()), c.status)
			}
		}
	}
}

func TestAnAgentCredentialReadsAPrivateProjectsDocumentWhereItsListCoversIt(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	ownerToken := mintPersonalToken(t, rig.handler, brokerTestPerson, "owner", nil).Token
	listedToken := mintPersonalToken(t, rig.handler, listedPerson, "listed", nil).Token
	type credential struct {
		name         string
		send         func(path string) *httptest.ResponseRecorder
		readsPrivate bool
	}
	credentials := []credential{
		{"a broker token listing the private project", func(path string) *httptest.ResponseRecorder {
			return rig.send(t, namingToken, http.MethodGet, path, nil)
		}, true},
		{"a broker token listing another project", func(path string) *httptest.ResponseRecorder {
			return rig.send(t, scopedToken, http.MethodGet, path, nil)
		}, false},
		{"the owner's personal token", func(path string) *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, ownerToken)
		}, false},
		{"the listed person's personal token", func(path string) *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, listedToken)
		}, false},
	}
	for _, pattern := range []string{"/api/v1/artifacts/{id}", "/api/v1/artifacts/{id}/text", "/api/v2/artifacts/{id}?include=text",
		"/api/v1/projects/{key}/artifacts/{slug}/text", "/api/v2/projects/{key}/artifacts"} {
		for _, credential := range credentials {
			if public := credential.send(rig.public.path(pattern)); public.Code != http.StatusOK {
				t.Errorf("%s: %s reads the public project's document %d %s, want 200", pattern, credential.name, public.Code, public.Body.String())
			}
			private := credential.send(rig.private.path(pattern))
			switch {
			case credential.readsPrivate && private.Code != http.StatusOK:
				t.Errorf("%s: %s reads the private project's document %d %s, want 200", pattern, credential.name, private.Code, private.Body.String())
			case !credential.readsPrivate:
				missing := credential.send(missingPlace.path(pattern))
				want := strings.NewReplacer(missingDocument, rig.private.document, missingProject, rig.private.project).Replace(missing.Body.String())
				if private.Code != http.StatusNotFound || private.Code != missing.Code || private.Body.String() != want {
					t.Errorf("%s: %s reads the private project's document %d %s, and a missing one %d %s, want one 404",
						pattern, credential.name, private.Code, private.Body.String(), missing.Code, missing.Body.String())
				}
			}
		}
	}
}

func throughChain(t *testing.T, served *server, reads *projectReads, name string, request *http.Request) (answer *httptest.ResponseRecorder, ran int, read int64) {
	t.Helper()
	route := tableRoute(t, name)
	route.Handler = func(w http.ResponseWriter, _ *http.Request) {
		ran++
		w.WriteHeader(http.StatusNoContent)
	}
	mux := http.NewServeMux()
	mux.Handle(name, served.routeHandler(route))
	reads.take()
	answer = httptest.NewRecorder()
	reads.counted(mux).ServeHTTP(answer, request)
	return answer, ran, reads.take()
}

func TestATokenNamingAPrivateProjectWritesByItsListWhereNoDocumentIDIsNamed(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	hidden := projectFixture{key: privateTestProject, issue: rig.issue(t, privateTestProject, "Written by no token of the unlisted person",
		map[string]any{"spec": "# Spec\n\nA passage."})}
	hidden.ask = seededID(t, rig.brokerTokenRig, "ask", "/api/v1/issues/"+hidden.issue+"/asks", map[string]any{"question": "Which way?"})
	hidden.comment = seededID(t, rig.brokerTokenRig, "comment", "/api/v1/issues/"+hidden.issue+"/comments", map[string]any{"body": "A remark."})
	hidden = seedCheckResult(t, rig.brokerTokenRig, hidden)
	unlisted := rig.namingTokenOf(unlistedPerson)
	posted := rig.send(t, unlisted, http.MethodPost, "/api/v1/issues/"+hidden.issue+"/messages", map[string]any{"body": "Posted while the project is public."})
	requireTaken(t, "the token's message on the issue while its project is public", posted, http.StatusCreated)
	hidden.message = decodeBody[struct {
		ID string `json:"id"`
	}](t, posted).ID
	rig.makePrivate(t)
	project := "/projects/" + privateTestProject
	for _, write := range []struct {
		route, path string
		body        any
		status      int
	}{
		{"PATCH /api/v1/issues/{key}", "/api/v1/issues/" + hidden.issue, map[string]any{"title": "Retitled by a token whose person does not read it"}, http.StatusOK},
		{"POST /api/v1/issues/{key}/messages", "/api/v1/issues/" + hidden.issue + "/messages", map[string]any{"body": "Posted by a token whose person does not read it."},
			http.StatusCreated},
		{"PATCH /api/v1/messages/{id}", "/api/v1/messages/" + hidden.message, map[string]any{"body": "Edited by a token whose person does not read it."}, http.StatusOK},
		{"POST /api/v1/comments/{id}/resolve", "/api/v1/comments/" + hidden.comment + "/resolve", map[string]any{}, http.StatusOK},
		{"POST /api/v1/results/{id}/retract", "/api/v1/results/" + hidden.result + "/retract", map[string]any{"reason": "The run was against the wrong commit."},
			http.StatusCreated},
		{"POST /api/v2/projects/{key}/delivery-rank", "/api/v2" + project + "/delivery-rank", map[string]any{"returned": []string{}, "starting": []string{hidden.issue}},
			http.StatusOK},
		{"POST /api/v2/projects/{key}/related-searches", "/api/v2" + project + "/related-searches", map[string]any{"title": "A passage"},
			http.StatusNotFound},
		{"PUT /api/v1/projects/{key}/gated-steps", "/api/v1" + project + "/gated-steps", map[string]any{"steps": []string{"spec"}}, http.StatusOK},
	} {
		method, _, _ := strings.Cut(write.route, " ")
		if taken := rig.send(t, unlisted, method, write.path, write.body); taken.Code != write.status {
			t.Errorf("%s %s by the unlisted person's token naming the private project: %d %s, want %d",
				method, write.path, taken.Code, strings.TrimSpace(taken.Body.String()), write.status)
		}
	}
}

func TestAResultsTokenOfAPrivateProjectWritesItsResultsByItsList(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRigOn(t, testServerOptions{})
	accessWrite(t, rig.database, "make "+specResultsProject+" private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(context.Background(), tx, rig.deps.Events, specResultsProject, model.ProjectPrivate,
			model.Actor{Kind: "user", ID: brokerTestPerson}, noWaitRestriction)
		return err
	})
	token := rig.token(nil)
	stored201(t, rig.post(t, specResultsProject, token, passOf(probeCheck)))
}

func TestAJobsTokenNamingAPrivateProjectWritesItsDocumentByIDAndItsIssue(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	const jobToken = "a-job-token-naming-the-private-project"
	answer := liveJobNamedToken(rig.caller.jkt)
	answer.Projects = []string{privateTestProject}
	rig.broker.Says(jobToken, answer)
	for _, write := range []struct {
		method, path string
		body         any
		status       int
	}{
		{http.MethodPost, "/api/v1/artifacts/" + rig.private.document + "/comments", map[string]any{"body": "A note by a job."}, http.StatusCreated},
		{http.MethodPatch, "/api/v1/issues/" + rig.private.issue, map[string]any{"title": "Retitled by a job"}, http.StatusOK},
	} {
		if taken := rig.send(t, jobToken, write.method, write.path, write.body); taken.Code != write.status {
			t.Errorf("%s %s by a job's token naming the private project: %d %s, want %d",
				write.method, write.path, taken.Code, strings.TrimSpace(taken.Body.String()), write.status)
		}
	}
}

func TestARequestCarriesTheProjectsOfOneCaller(t *testing.T) {
	t.Parallel()
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	alice := model.BrowserActor(brokerTestPerson)
	carried := withRequestViewer(context.Background(), alice)
	if viewer, err := served.requestViewer(carried); err != nil || viewer.Person != brokerTestPerson {
		t.Fatalf("the projects the context carries read %+v, %v, want %s's", viewer, err, brokerTestPerson)
	}
	other := withRequestViewer(carried, model.BrowserActor(unlistedPerson))
	viewer, err := served.requestViewer(other)
	if err == nil {
		t.Fatalf("a context that carries %s's projects answered %s's call with %+v, want a refusal", brokerTestPerson, unlistedPerson, viewer)
	}
	response := httptest.NewRecorder()
	served.writeHandlerError(response, httptest.NewRequest(http.MethodGet, "/", nil), err)
	if response.Code != http.StatusInternalServerError {
		t.Errorf("the refused read answers %d %s, want 500", response.Code, strings.TrimSpace(response.Body.String()))
	}
}

func TestApprovalAskEventsConcealPrivateRequesterOnLiveAndReplay(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context()})
	issue := rig.issue(t, brokerTestProject, "Readable live approval", map[string]any{"spec": "# Spec\n\nReadable live approval source."})
	hiddenIssue := rig.issue(t, privateTestProject, "Private live requester", nil)
	const outsider = "live-approval-reader@example.com"
	seedMember(t, rig.database, rig.deps, outsider, "full", "")
	rig.makePrivate(t)
	requireTaken(t, "deny the live reader the requester's issue",
		dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+hiddenIssue, nil, outsider), http.StatusNotFound)
	const token = "private-live-approval"
	answer := liveNamedToken(rig.caller.jkt)
	answer.Session, answer.Projects = "private-live-requester", []string{privateTestProject}
	rig.broker.Says(token, answer)
	owner := decodeBody[model.Issue](t, rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+issue, nil))
	listener := httptest.NewServer(rig.handler)
	defer listener.Close()
	dial := func(login string) *socketClient {
		t.Helper()
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(listener.URL, "http")+"/ws/live?web_build=approval-projection",
			asUser(login)).servedBy(rig.database).read()
	}
	inside, outside := dial(brokerTestPerson), dial(outsider)
	after := eventHead(t, rig.database)
	subscribeEvents(t, inside, "events", nil)
	subscribeEvents(t, outside, "events", nil)
	requested := rig.send(t, token, http.MethodPost, "/api/v1/artifacts/"+owner.PrimaryArtifactID+"/approval-requests", map[string]any{})
	requireTaken(t, "open the readable live approval request", requested, http.StatusCreated)
	ask := decodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, requested).Ask
	read := func(client *socketClient, authorized bool) {
		t.Helper()
		for {
			frame, event := nextEvent(t, client, "events")
			if event.Type != "ask.opened" || event.IssueKey == nil || *event.IssueKey != issue {
				continue
			}
			var got struct {
				model.Event
				Payload model.Ask `json:"payload"`
			}
			if err := json.Unmarshal(frame.Event, &got); err != nil {
				t.Fatal(err)
			}
			if got.Payload.ID != ask.ID {
				continue
			}
			want := ask.Author
			if !authorized {
				want = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
			}
			if got.Payload.Kind != "approval" || got.Payload.Question != ask.Question ||
				!reflect.DeepEqual(got.Payload.Author, want) || !reflect.DeepEqual(got.Actor, want) {
				t.Fatalf("live approval identity or attribution changed: %s", frame.Event)
			}
			if !authorized && strings.Contains(string(frame.Event), answer.Session) {
				t.Fatalf("live approval disclosed private requester: %s", frame.Event)
			}
			return
		}
	}
	read(inside, true)
	read(outside, false)
	const renewer = "private-live-approval-renewer"
	renewing := liveNamedToken(rig.caller.jkt)
	renewing.Session, renewing.Projects = "private-live-renewing-session", []string{privateTestProject}
	rig.broker.Says(renewer, renewing)
	renewed := rig.send(t, renewer, http.MethodPost, "/api/v1/artifacts/"+owner.PrimaryArtifactID+"/approval-requests", map[string]any{})
	requireTaken(t, "renew the readable live approval", renewed, http.StatusOK)
	readFollower := func(client *socketClient, authorized bool) {
		t.Helper()
		for {
			frame, event := nextEvent(t, client, "events")
			if event.Type != "ask.follower_added" || event.IssueKey == nil || *event.IssueKey != issue {
				continue
			}
			var got struct {
				model.Event
				Payload struct {
					AskID     string      `json:"ask_id"`
					SessionID string      `json:"session_id"`
					By        model.Actor `json:"by"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(frame.Event, &got); err != nil {
				t.Fatal(err)
			}
			if got.Payload.AskID != ask.ID {
				continue
			}
			if authorized {
				if got.Actor.ID != renewing.Session || got.Payload.By.ID != renewing.Session || got.Payload.SessionID != renewing.Session {
					t.Fatalf("authorized renewal lost its recorded follower: %s", frame.Event)
				}
			} else if got.Actor.Kind != "system" || got.Payload.By.Kind != "system" || got.Payload.SessionID != "" ||
				strings.Contains(string(frame.Event), renewing.Session) || strings.Contains(string(frame.Event), privateTestProject) {
				t.Fatalf("live renewal disclosed its hidden actor: %s", frame.Event)
			}
			return
		}
	}
	readFollower(inside, true)
	readFollower(outside, false)
	requireTaken(t, "return the live approval to its agent", rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"ask_id": ask.ID, "body": "Please confirm the rollout."}), http.StatusCreated)
	const handbackToken = "private-live-handback-token"
	handback := liveNamedToken(rig.caller.jkt)
	handback.Session, handback.Projects = "private-live-handback-session", []string{privateTestProject}
	rig.broker.Says(handbackToken, handback)
	handedBack := rig.send(t, handbackToken, http.MethodPost, "/api/v1/artifacts/"+owner.PrimaryArtifactID+"/approval-requests", map[string]any{})
	requireTaken(t, "hand the live approval back", handedBack, http.StatusCreated)
	readHandback := func(client *socketClient, authorized bool) {
		t.Helper()
		for {
			frame, event := nextEvent(t, client, "events")
			if event.Type != "ask.handed_back" || event.IssueKey == nil || *event.IssueKey != issue {
				continue
			}
			var got struct {
				model.Event
				Payload model.Ask `json:"payload"`
			}
			if err := json.Unmarshal(frame.Event, &got); err != nil {
				t.Fatal(err)
			}
			if got.Payload.ID != ask.ID {
				continue
			}
			if authorized {
				if got.Actor.ID != handback.Session || got.Payload.Author.ID != ask.Author.ID {
					t.Fatalf("authorized handback attribution changed: %s", frame.Event)
				}
			} else if got.Actor.Kind != "system" || got.Payload.Author.Kind != "system" ||
				strings.Contains(string(frame.Event), privateTestProject) || strings.Contains(string(frame.Event), handback.Session) {
				t.Fatalf("handback disclosed its renewing actor: %s", frame.Event)
			}
			return
		}
	}
	readHandback(inside, true)
	readHandback(outside, false)
	for _, login := range []string{brokerTestPerson, outsider} {
		client := dial(login)
		if start := subscribeEventsStart(t, client, "events", &after); !start.ReplayComplete {
			t.Fatalf("approval replay did not complete: %+v", start)
		}
		read(client, login == brokerTestPerson)
		readFollower(client, login == brokerTestPerson)
		readHandback(client, login == brokerTestPerson)
	}
	var stored model.Actor
	if err := rig.database.Pool.QueryRow(t.Context(), `select author from asks where id = $1::text::uuid`, ask.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored, ask.Author) {
		t.Fatalf("live projection mutated stored approval author: %+v want=%+v", stored, ask.Author)
	}
}

func TestFollowerEventsProjectRecordedAttributionWithoutAskLookup(t *testing.T) {
	t.Parallel()
	private := model.Actor{Kind: "session", ID: "private-follower", Project: new("PRIV"), Owner: new("private-owner")}
	unplaced := model.Actor{Kind: "session", ID: "unplaced-follower"}
	user := model.Actor{Kind: "user", ID: "person", Act: &model.ActorAct{Session: "legion-daemon:PRIV"}}
	for _, eventType := range []string{"ask.follower_added", "ask.follower_removed"} {
		t.Run(eventType, func(t *testing.T) {
			for _, askKind := range []string{"", "question", "approval"} {
				t.Run("kind="+askKind, func(t *testing.T) {
					for _, row := range []struct {
						name                    string
						actor, by               model.Actor
						target                  string
						hideActor, hideBy, omit bool
					}{
						{"recorded self", private, private, private.ID, true, true, true},
						{"different follower", private, private, "other-follower", true, true, false},
						{"daemon actor", model.Actor{Kind: "session", ID: "legion-daemon:PRIV"},
							model.Actor{Kind: "session", ID: "legion-daemon:PRIV"}, "legion-daemon:PRIV", true, true, true},
						{"user adding daemon", user, user, "legion-daemon:PRIV", false, false, true},
						{"unplaced session", unplaced, unplaced, unplaced.ID, false, false, false},
						{"user acting session", user, user, "other-follower", false, false, false},
						{"event actor alone", private, user, private.ID, true, false, false},
						{"by alone", user, private, private.ID, false, true, true},
					} {
						t.Run(row.name, func(t *testing.T) {
							payload := map[string]any{
								"ask_id": "readable-ask", "session_id": row.target, "by": row.by, "detail": "Readable detail",
								"author": private, "edited_by": private, "ask_sessions": []string{"unclassified-recipient"},
							}
							if askKind != "" {
								payload["kind"] = askKind
							}
							raw, err := json.Marshal(payload)
							if err != nil {
								t.Fatal(err)
							}
							for _, authorized := range []bool{false, true} {
								event := model.Event{ID: 41, IssueKey: new("PUB-1"), Project: "PUB", Seq: 7,
									Type: eventType, Actor: row.actor, Notify: true, Payload: json.RawMessage(raw)}
								before, err := json.Marshal(event)
								if err != nil {
									t.Fatal(err)
								}
								viewer := model.Viewer{Sees: []string{"PUB"}, AnyPrivate: true}
								if authorized {
									viewer.Sees = append(viewer.Sees, "PRIV")
								}
								changed, err := projectEventRelationships(&event, eventReader{everyRow: viewerSeesEveryRow(viewer), viewer: viewer})
								if err != nil {
									t.Fatal(err)
								}
								if changed == authorized {
									t.Fatalf("changed=%t for a reader authorized=%t", changed, authorized)
								}
								var wantPayload map[string]json.RawMessage
								if err := json.Unmarshal(raw, &wantPayload); err != nil {
									t.Fatal(err)
								}
								wantActor := row.actor
								hidden := json.RawMessage(`{"kind":"system","id":"dispatch"}`)
								if !authorized {
									wantPayload["author"], wantPayload["edited_by"] = hidden, hidden
								}
								if !authorized && row.hideActor {
									wantActor = model.Actor{Kind: "system", ID: "dispatch"}
								}
								if !authorized && row.hideBy {
									wantPayload["by"] = hidden
								}
								if !authorized && row.omit {
									delete(wantPayload, "session_id")
								}
								expected, err := json.Marshal(wantPayload)
								if err != nil {
									t.Fatal(err)
								}
								if !reflect.DeepEqual(event.Actor, wantActor) || string(event.Payload.(json.RawMessage)) != string(expected) ||
									event.ID != 41 || event.Seq != 7 || event.Type != eventType || event.Project != "PUB" ||
									event.IssueKey == nil || *event.IssueKey != "PUB-1" || !event.Notify {
									t.Fatalf("follower event attribution, identity or readable content changed: %+v", event)
								}
								if authorized {
									after, err := json.Marshal(event)
									if err != nil {
										t.Fatal(err)
									}
									if string(after) != string(before) {
										t.Fatalf("authorized follower event changed: %s", after)
									}
								}
							}
						})
					}
				})
			}
		})
	}
}

func TestApprovalFollowerProjectionUsesTheActiveIntervalActor(t *testing.T) {
	t.Parallel()
	ask := model.Ask{Kind: "approval", IssueKey: new("PUB-1"), Author: model.Actor{Kind: "user", ID: "requester"}}
	hidden := model.Actor{Kind: "session", ID: "renewing-session", Project: new("PRIV")}
	ctx := withHeldViewer(t.Context(), model.Viewer{Sees: []string{"PUB"}, AnyPrivate: true})
	for _, row := range []struct {
		name    string
		by      model.Actor
		visible bool
	}{
		{"private renewal", hidden, false},
		{"human readdition", model.Actor{Kind: "user", ID: "person"}, true},
		{"source renewal", model.Actor{Kind: "session", ID: hidden.ID, Project: new("PUB")}, true},
		{"unknown provenance", model.Actor{}, true},
		{"another private actor", model.Actor{Kind: "session", ID: "different-session", Project: new("PRIV")}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			followers := []model.AskFollower{{SessionID: hidden.ID, FollowedBy: row.by}}
			got := visibleApprovalFollowers(ctx, ask, followers)
			if (len(got) == 1) != row.visible {
				t.Fatalf("follower visibility=%t want=%t: %+v", len(got) == 1, row.visible, got)
			}
			ordinary := ask
			ordinary.Kind = "question"
			if len(visibleApprovalFollowers(ctx, ordinary, followers)) != 1 {
				t.Fatal("ordinary follower was projected")
			}
			if len(followers) != 1 || followers[0].FollowedBy != row.by {
				t.Fatal("projection changed source provenance")
			}
		})
	}
}
