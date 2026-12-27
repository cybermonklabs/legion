package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
<<<<<<< 05a4f6ee
	"reflect"
||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======
	"reflect"
	"slices"
	"strconv"
>>>>>>> origin/legion/i19-e812
	"strings"
	"sync/atomic"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

<<<<<<< 05a4f6ee
	"github.com/sjawhar/envoy/internal/contracts"
||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
>>>>>>> origin/legion/i19-e812
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
<<<<<<< 05a4f6ee
	accessWrite(t, rig.database, "make "+specResultsProject+" private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(context.Background(), tx, rig.deps.Events, specResultsProject, model.ProjectPrivate,
			model.Actor{Kind: "user", ID: brokerTestPerson}, noWaitRestriction)
		return err
	})
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	accessWrite(t, rig.database, "make "+specResultsProject+" private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(context.Background(), tx, rig.deps.Events, specResultsProject, model.ProjectPrivate,
			model.Actor{Kind: "user", ID: brokerTestPerson})
		return err
	})
=======
	if set := rig.asPerson(t, http.MethodPut, "/api/v1/projects/OTHER/default-repository", map[string]any{"repo": specResultsRepository}); set.Code != http.StatusOK {
		t.Fatalf("set the other project's default repository: %d %s", set.Code, set.Body.String())
	}
	for _, project := range []string{specResultsProject, "OTHER"} {
		accessWrite(t, rig.database, "make "+project+" private", func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(context.Background(), tx, rig.deps.Events, project, model.ProjectPrivate,
				model.Actor{Kind: "user", ID: brokerTestPerson})
			return err
		})
	}
>>>>>>> origin/legion/i19-e812
	token := rig.token(nil)
	rig.refusedWith(t, rig.post(t, "OTHER", token, passOf(probeCheck)), http.StatusForbidden, apicode.ProjectScope.Name())
	wrongRepository := rig.token(func(answer *ciphertoken.Introspection) {
		answer.CI.Repository = "example-org/another-repo"
		answer.CI.WorkflowRef = "example-org/another-repo/.github/workflows/ci-results.yaml@refs/heads/topic"
	})
	rig.refusedWith(t, rig.post(t, specResultsProject, wrongRepository, passOf(probeCheck)), http.StatusForbidden, apicode.RepositoryNotTheProjects.V1Name())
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
<<<<<<< 05a4f6ee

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
||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======

func TestReadableIssueDocumentVersionsConcealForeignPrivateAttribution(t *testing.T) {
	t.Parallel()
	checkReadableDocumentAttribution(t, "issue")
}

func TestReadableProjectDocumentVersionsConcealForeignPrivateAttribution(t *testing.T) {
	t.Parallel()
	checkReadableDocumentAttribution(t, "project")
}

func checkReadableDocumentAttribution(t *testing.T, placement string) {
	t.Helper()
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, brokerTestProject, "Readable document attribution", nil)
	hiddenIssue := rig.issue(t, privateTestProject, "Private writer control", nil)
	referenceIssue := rig.issue(t, brokerTestProject, "References to the readable document", nil)
	rig.makePrivate(t)
	const foreignToken = "private-document-writer"
	const localToken = "source-document-writer"
	for _, writer := range []struct{ token, project, session string }{
		{foreignToken, privateTestProject, "session-private-document-writer"},
		{localToken, brokerTestProject, "session-source-document-writer"},
	} {
		answer := liveNamedToken(rig.caller.jkt)
		answer.Projects, answer.Session = []string{writer.project}, writer.session
		rig.broker.Says(writer.token, answer)
	}
	for _, place := range []struct{ name, upload, events string }{
		{"issue", "/api/v1/issues/" + issue + "/artifacts", "/api/v2/issues/" + issue + "/events"},
		{"project", "/api/v1/projects/" + brokerTestProject + "/artifacts", ""},
	} {
		if place.name != placement {
			continue
		}
		t.Run(place.name, func(t *testing.T) {
			created := rig.send(t, foreignToken, http.MethodPost, place.upload, map[string]string{
				"name": "readable-" + place.name + ".md", "content": "A readable document.",
			})
			requireTaken(t, "create a readable document as the private writer", created, http.StatusCreated)
			document := decodeBody[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, created).Artifact
			edit := func(token, text string) model.Version {
				t.Helper()
				response := rig.send(t, token, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/edits", map[string]any{
					"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": text}}, "summary": text,
				})
				requireTaken(t, "write a named readable version", response, http.StatusOK)
				written := decodeBody[editArtifactResponse](t, response)
				if !written.Changed || written.Version == nil || !written.Version.Named {
					t.Fatalf("edit produced no named version: %s", response.Body)
				}
				return *written.Version
			}
			first := edit(foreignToken, "First private-writer revision.")
			second := edit(foreignToken, "Second private-writer revision.")
			local := edit(localToken, "Source-project revision.")
			requireTaken(t, "rename the readable document", rig.asPerson(t, http.MethodPatch, "/api/v2/artifacts/"+document.ID,
				map[string]string{"name": "renamed-" + place.name + ".md"}), http.StatusOK)
			address := "dispatch://" + brokerTestProject + "/artifact/" + document.Slug
			if place.name == "issue" {
				address = "dispatch://" + issue + "/artifact/" + document.Slug
			}
			linker := uploadIssueDocument(t, rig.handler, referenceIssue, "link-"+place.name+".md", "Readable reference: "+address)
			requireTaken(t, "reference the readable document from its issue", rig.asPerson(t, http.MethodPost,
				"/api/v1/issues/"+referenceIssue+"/comments", map[string]string{"body": address}), http.StatusCreated)
			snapshot := func() string {
				t.Helper()
				var stored string
				if err := rig.database.Pool.QueryRow(t.Context(), `
					select jsonb_build_object(
						'versions', (select jsonb_agg(to_jsonb(v) order by number) from artifact_versions v where artifact_id = $1::text::uuid),
						'events', (select jsonb_agg(jsonb_build_object('id', e.id, 'seq', e.seq, 'actor', e.actor, 'payload', e.payload) order by e.id)
							from events e where payload->>'artifact_id' = $1 or payload->'artifact'->>'id' = $1))::text
				`, document.ID).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				return stored
			}
			before := snapshot()
			type artifactEvent struct {
				model.Event
				Payload struct {
					ArtifactID string         `json:"artifact_id"`
					Artifact   model.Artifact `json:"artifact"`
					Version    model.Version  `json:"version"`
				} `json:"payload"`
			}
			var stored []artifactEvent
			rows, err := rig.database.Pool.Query(t.Context(), `
				select jsonb_build_object('id', id, 'seq', seq, 'project', project_key,
					'issue_key', issue_key, 'artifact_id', artifact_id, 'type', type, 'actor', actor, 'payload', payload)
				from events where payload->>'artifact_id' = $1 or payload->'artifact'->>'id' = $1 order by id
			`, document.ID)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var raw []byte
				if err := rows.Scan(&raw); err != nil {
					rows.Close()
					t.Fatal(err)
				}
				var event artifactEvent
				if err := json.Unmarshal(raw, &event); err != nil {
					rows.Close()
					t.Fatal(err)
				}
				stored = append(stored, event)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(stored, func(event artifactEvent) bool {
				return event.Type == "artifact.version" && event.Payload.Version.Number == first.Number &&
					event.Actor.ID == "session-private-document-writer" && event.Actor.Project != nil && *event.Actor.Project == privateTestProject &&
					slices.ContainsFunc(event.Payload.Version.Authors, func(author model.Actor) bool { return reflect.DeepEqual(author, event.Actor) })
			}) {
				t.Fatalf("real version write did not record private attribution: %+v", stored)
			}
			for _, authorized := range []bool{false, true, false} {
				get := func(path string) *httptest.ResponseRecorder {
					if authorized {
						return rig.asPerson(t, http.MethodGet, path, nil)
					}
					return rig.send(t, scopedToken, http.MethodGet, path, nil)
				}
				control := http.StatusNotFound
				if authorized {
					control = http.StatusOK
				}
				requireTaken(t, "read the private writer's issue", get("/api/v1/issues/"+hiddenIssue), control)
				path := "/api/v2/artifacts/" + document.ID + "/versions"
				response := get(path)
				requireTaken(t, "list the readable document's versions", response, http.StatusOK)
				list := decodeBody[page[model.Version]](t, response)
				if list.Total != local.Number || len(list.Items) != local.Number {
					t.Fatalf("version membership changed: %s", response.Body)
				}
				for _, expected := range []model.Version{first, second, local} {
					index := slices.IndexFunc(list.Items, func(version model.Version) bool { return version.Number == expected.Number })
					if index < 0 {
						t.Fatalf("readable version %d missing: %s", expected.Number, response.Body)
					}
					want := slices.Clone(expected.Authors)
					if !authorized {
						want = slices.DeleteFunc(want, func(actor model.Actor) bool { return actor.Project != nil && *actor.Project == privateTestProject })
					}
					if !slices.EqualFunc(list.Items[index].Authors, want, func(a, b model.Actor) bool { return reflect.DeepEqual(a, b) }) {
						t.Errorf("version %d authors=%+v want=%+v", expected.Number, list.Items[index].Authors, want)
					}
				}
				assertArtifact := func(row model.Artifact) {
					t.Helper()
					if row.ID != document.ID || row.Project != brokerTestProject || row.Name != "renamed-"+place.name+".md" {
						t.Fatalf("readable artifact identity changed: %+v", row)
					}
					want := document.CreatedBy
					if !authorized {
						want = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
					}
					if !reflect.DeepEqual(row.CreatedBy, want) {
						t.Errorf("artifact creator=%+v want=%+v", row.CreatedBy, want)
					}
					for _, version := range row.Versions {
						if !authorized && slices.ContainsFunc(version.Authors, func(actor model.Actor) bool {
							return actor.Project != nil && *actor.Project == privateTestProject
						}) {
							t.Errorf("artifact version disclosed private authors: %+v", version)
						}
					}
				}
				listV1 := place.upload
				listV2 := strings.Replace(place.upload, "/api/v1/", "/api/v2/", 1)
				for _, trees := range []bool{false, true} {
					read := func(target string) *httptest.ResponseRecorder {
						t.Helper()
						request := rig.caller.presenting(t, http.MethodGet, target, scopedToken, nil)
						if authorized {
							request = withPerson(brokerRequest(t, http.MethodGet, target, nil, "", ""), brokerTestPerson)
						}
						if trees {
							request.Header.Set(displayTreesHeader, "1")
						}
						response := rig.serve(request)
						requireTaken(t, "read artifact attribution", response, http.StatusOK)
						return response
					}
					for _, prefix := range []string{"/api/v1", "/api/v2"} {
						assertArtifact(decodeBody[model.Artifact](t, read(prefix+"/artifacts/"+document.ID)))
						for _, expected := range []model.Version{first, second, local} {
							row := decodeBody[artifactVersionText](t, read(prefix+"/artifacts/"+document.ID+"/versions/"+strconv.Itoa(expected.Number)))
							want := expected.Authors
							if !authorized {
								want = slices.DeleteFunc(slices.Clone(want), func(actor model.Actor) bool {
									return actor.Project != nil && *actor.Project == privateTestProject
								})
							}
							if row.Number != expected.Number || row.Markdown == "" ||
								!slices.EqualFunc(row.Authors, want, func(a, b model.Actor) bool { return reflect.DeepEqual(a, b) }) {
								t.Errorf("direct version metadata changed: %+v want authors=%+v", row, want)
							}
						}
					}
					v1 := decodeBody[[]model.Artifact](t, read(listV1))
					v2 := decodeBody[page[model.Artifact]](t, read(listV2))
					for _, rows := range [][]model.Artifact{v1, v2.Items} {
						index := slices.IndexFunc(rows, func(row model.Artifact) bool { return row.ID == document.ID })
						if index < 0 {
							t.Fatalf("readable artifact missing from list: %+v", rows)
						}
						assertArtifact(rows[index])
					}
					for _, prefix := range []string{"/api/v1", "/api/v2"} {
						target := prefix + "/artifacts/" + linker.ID + "/references"
						var outgoing []struct {
							Artifact *model.Artifact `json:"artifact"`
						}
						if prefix == "/api/v1" {
							outgoing = decodeBody[struct {
								Outgoing []struct {
									Artifact *model.Artifact `json:"artifact"`
								} `json:"outgoing"`
							}](t, read(target)).Outgoing
						} else {
							outgoing = decodeBody[page[struct {
								Artifact *model.Artifact `json:"artifact"`
							}]](t, read(target+"?direction=out")).Items
						}
						found := false
						for _, edge := range outgoing {
							if edge.Artifact != nil && edge.Artifact.ID == document.ID {
								assertArtifact(*edge.Artifact)
								found = true
							}
						}
						if !found {
							t.Fatalf("%s lost the readable cited document", target)
						}
					}
					for _, prefix := range []string{"/api/v1", "/api/v2"} {
						var members []model.Artifact
						response := read(prefix + "/issues/" + referenceIssue + "/references")
						if prefix == "/api/v1" {
							for _, member := range decodeBody[model.IssueReferences](t, response).Members {
								members = append(members, member.Artifact)
							}
						} else {
							for _, member := range decodeBody[page[struct {
								Artifact *model.Artifact `json:"artifact"`
							}]](t, response).Items {
								if member.Artifact != nil {
									members = append(members, *member.Artifact)
								}
							}
						}
						index := slices.IndexFunc(members, func(row model.Artifact) bool { return row.ID == document.ID })
						if index < 0 {
							t.Fatalf("%s issue references lost the readable document", prefix)
						}
						assertArtifact(members[index])
					}
					if place.name == "issue" {
						for _, prefix := range []string{"/api/v1", "/api/v2"} {
							owner := decodeBody[struct {
								Artifacts []model.Artifact `json:"artifacts"`
							}](t, read(prefix+"/issues/"+issue))
							index := slices.IndexFunc(owner.Artifacts, func(row model.Artifact) bool { return row.ID == document.ID })
							if index < 0 {
								t.Fatal("issue detail lost the readable artifact")
							}
							assertArtifact(owner.Artifacts[index])
						}
					}
				}
				eventPath := place.events
				if eventPath == "" {
					eventPath = "/api/v2/artifacts/" + document.ID + "/events"
				}
				response = get(eventPath)
				requireTaken(t, "read admitted artifact events", response, http.StatusOK)
				published := decodeBody[page[artifactEvent]](t, response)
				for _, original := range stored {
					index := slices.IndexFunc(published.Items, func(event artifactEvent) bool { return event.ID == original.ID })
					if index < 0 {
						t.Fatalf("readable event %d missing: %s", original.ID, response.Body)
					}
					event := published.Items[index]
					if event.Seq != original.Seq || event.Type != original.Type || event.Project != brokerTestProject {
						t.Fatalf("event identity changed: %+v", event.Event)
					}
					want := original.Actor
					if !authorized && want.Project != nil && *want.Project == privateTestProject {
						want = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
					}
					if !reflect.DeepEqual(event.Actor, want) {
						t.Errorf("event %d actor=%+v want=%+v", event.ID, event.Actor, want)
					}
					versions := event.Payload.Artifact.Versions
					if event.Type == "artifact.version" {
						versions = []model.Version{event.Payload.Version}
					} else if !authorized && event.Payload.Artifact.CreatedBy.Project != nil && *event.Payload.Artifact.CreatedBy.Project == privateTestProject {
						t.Errorf("artifact snapshot exposes creator: %+v", event.Payload.Artifact.CreatedBy)
					}
					for _, version := range versions {
						if !authorized && slices.ContainsFunc(version.Authors, func(author model.Actor) bool {
							return author.Project != nil && *author.Project == privateTestProject
						}) {
							t.Errorf("event %d exposes version authors: %+v", event.ID, version.Authors)
						}
					}
				}
				requireTaken(t, "refuse an invalid versions page", get(path+"?limit=0"), http.StatusBadRequest)
			}
			if after := snapshot(); after != before {
				t.Fatalf("response projection changed stored versions or events:\nbefore=%s\nafter=%s", before, after)
			}
		})
	}
}

func TestArtifactAttributionCopiesSharedVersionsAndActorMetadata(t *testing.T) {
	t.Parallel()
	const raw = `[{"kind":"session","id":"hidden-writer","project":"PRIV","owner":"hidden-owner","act":{"session":"legion-daemon:PRIV"}},{"kind":"session","id":"visible-writer","project":"BRK"}]`
	decoder := versionAuthors{}
	first, err := decoder.decode([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	second, err := decoder.decode([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	hidden, visible := first[0], first[1]
	document := model.Artifact{
		ID: "readable-document", Project: brokerTestProject, Name: "Readable document",
		CreatedBy: hidden, DeletedBy: &hidden,
		Approval: &model.ArtifactApproval{State: "awaiting", By: &hidden, RequestedBy: &hidden},
		Versions: []model.Version{{Number: 1, Authors: first}, {Number: 2, Authors: second}},
	}
	before, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	for _, authorized := range []bool{false, true, false} {
		viewer := model.Viewer{Open: true, AnyPrivate: true, Sees: []string{brokerTestProject}}
		if authorized {
			viewer.Sees = append(viewer.Sees, privateTestProject)
		}
		ctx := withHeldViewer(t.Context(), viewer)
		read := artifactRead{Artifact: document}
		read.shape(ctx, nil)
		wantActor, wantAuthors := hidden, []model.Actor{hidden, visible}
		if !authorized {
			wantActor, wantAuthors = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}, []model.Actor{visible}
		}
		if !reflect.DeepEqual(read.CreatedBy, wantActor) || read.DeletedBy == nil || !reflect.DeepEqual(*read.DeletedBy, wantActor) ||
			read.Approval == nil || read.Approval.By == nil || read.Approval.RequestedBy == nil ||
			!reflect.DeepEqual(*read.Approval.By, wantActor) || !reflect.DeepEqual(*read.Approval.RequestedBy, wantActor) {
			t.Fatalf("artifact actor projection authorized=%t: %+v", authorized, read)
		}
		for i, version := range read.Versions {
			if version.Number != i+1 || !reflect.DeepEqual(version.Authors, wantAuthors) {
				t.Errorf("shared version %d authorized=%t: %+v want=%+v", version.Number, authorized, version.Authors, wantAuthors)
			}
		}
	}
	after, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("projection changed original metadata: before=%s after=%s", before, after)
	}
	unrestricted := withHeldViewer(t.Context(), *model.ServerViewer)
	projected := visibleArtifactAttribution(unrestricted, document)
	after, err = json.Marshal(projected)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("unrestricted response changed: before=%s after=%s", before, after)
	}
}

func TestDeletedArtifactRefusalProjectsItsPrivateActor(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, brokerTestProject, "Readable deleted document", nil)
	document := uploadIssueDocument(t, rig.handler, issue, "deleted.md", "Readable old document.")
	rig.makePrivate(t)
	markHistory(t, rig.database, document.ID, "artifact.removed", `mark as (
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		select id, now(), '{"kind":"session","id":"private-deleter","project":"PRIV","owner":"private-owner","act":{"session":"legion-daemon:PRIV"}}', $2
		from doc returning artifact_id)`, 1)
	at, by := deletedMark(t, rig.database, document.ID)
	if at == nil || by == nil || by.Project == nil || *by.Project != privateTestProject {
		t.Fatalf("legacy deletion did not retain private attribution: %v %+v", at, by)
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, authorized := range []bool{false, true, false} {
			path := prefix + "/artifacts/" + document.ID
			response := rig.send(t, scopedToken, http.MethodGet, path, nil)
			if authorized {
				response = rig.asPerson(t, http.MethodGet, path, nil)
			}
			requireTaken(t, "read the legacy deletion refusal", response, http.StatusGone)
			body := decodeBody[artifactDeletedBody](t, response)
			want := *by
			if !authorized {
				want = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
			}
			if !reflect.DeepEqual(body.DeletedBy, want) || !body.DeletedAt.Equal(*at) ||
				!strings.Contains(body.Error, "was deleted by "+want.Kind+" "+want.ID+" at ") ||
				response.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("deletion actor/body disagree: %d %s", response.Code, response.Body)
			}
			if !authorized && (strings.Contains(response.Body.String(), "private-deleter") || strings.Contains(response.Body.String(), "private-owner") ||
				strings.Contains(response.Body.String(), "PRIV")) {
				t.Fatalf("deletion refusal disclosed hidden attribution: %s", response.Body)
			}
		}
	}
	afterAt, afterBy := deletedMark(t, rig.database, document.ID)
	if !afterAt.Equal(*at) || !reflect.DeepEqual(afterBy, by) {
		t.Fatalf("refusal projection changed the deletion row: %v %+v", afterAt, afterBy)
	}
}

func TestReadablePlanReviewAndApprovalGatesConcealPrivateSessions(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, brokerTestProject, "Readable approval actors", map[string]any{"spec": "# Spec\n\nReadable specification."})
	hiddenIssue := rig.issue(t, privateTestProject, "Private approval actors", nil)
	const outsider = "approval-reader@example.com"
	seedMember(t, rig.database, rig.deps, outsider, "full", "")
	rig.makePrivate(t)
	const writer = "private-reviewer-token"
	answer := liveNamedToken(rig.caller.jkt)
	answer.Session, answer.Projects = "private-reviewer-session", []string{privateTestProject}
	rig.broker.Says(writer, answer)
	plan := uploadIssueDocument(t, rig.handler, issue, "plan.md", "# Plan\n\nReadable implementation plan.")
	reviewed := rig.send(t, writer, http.MethodPost, "/api/v1/artifacts/"+plan.ID+"/plan-reviews", map[string]any{"version": 1})
	requireTaken(t, "review the readable plan as a private-project session", reviewed, http.StatusCreated)
	review := decodeBody[model.ArtifactReview](t, reviewed)
	if review.Actor.Kind != "session" || review.Actor.Project == nil || *review.Actor.Project != privateTestProject {
		t.Fatalf("plan review did not record the private session: %s", reviewed.Body)
	}
	owner := decodeBody[model.Issue](t, rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+issue, nil))
	request := rig.send(t, writer, http.MethodPost, "/api/v1/artifacts/"+owner.PrimaryArtifactID+"/approval-requests", map[string]any{})
	requireTaken(t, "request approval as a private-project session", request, http.StatusCreated)
	opened := decodeBody[struct {
		Ask      *model.Ask             `json:"ask"`
		Approval model.ArtifactApproval `json:"approval"`
	}](t, request)
	if opened.Ask == nil || opened.Approval.RequestedBy == nil || opened.Approval.RequestedBy.Kind != "session" ||
		opened.Approval.RequestedBy.Project == nil || *opened.Approval.RequestedBy.Project != privateTestProject {
		t.Fatalf("approval request did not retain its private requester: %s", request.Body)
	}
	const renewer = "private-approval-renewer-token"
	renewing := liveNamedToken(rig.caller.jkt)
	renewing.Session, renewing.Projects = "private-approval-renewer-session", []string{privateTestProject}
	rig.broker.Says(renewer, renewing)
	renewed := rig.send(t, renewer, http.MethodPost, "/api/v1/artifacts/"+owner.PrimaryArtifactID+"/approval-requests", map[string]any{})
	requireTaken(t, "renew unchanged approval on the human turn", renewed, http.StatusOK)
	if got := decodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, renewed).Ask.ID; got != opened.Ask.ID {
		t.Fatalf("renewal replaced the approval ask: %s", renewed.Body)
	}
	requireTaken(t, "give the approval back to its agent", rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"ask_id": opened.Ask.ID, "body": "Please confirm the rollout."}), http.StatusCreated)
	const handbackToken = "private-approval-handback-token"
	handback := liveNamedToken(rig.caller.jkt)
	handback.Session, handback.Projects = "private-approval-handback-session", []string{privateTestProject}
	rig.broker.Says(handbackToken, handback)
	handedBack := rig.send(t, handbackToken, http.MethodPost, "/api/v1/artifacts/"+owner.PrimaryArtifactID+"/approval-requests", map[string]any{})
	requireTaken(t, "renew unchanged approval on the agent turn", handedBack, http.StatusCreated)
	if got := decodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, handedBack).Ask.ID; got != opened.Ask.ID {
		t.Fatalf("handback replaced the approval ask: %s", handedBack.Body)
	}
	cut := cutAfterSettling(t, rig.database, func() {
		awaitSettledDocuments(t, rig.database)
		safeHorizon(t, rig.served)
	})
	stored := func() string {
		t.Helper()
		var raw string
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select jsonb_build_object(
				'review', (select actor from artifact_reviews where id = $1::text::uuid),
				'request', (select author from asks where id = $2::text::uuid),
				'events', (select jsonb_agg(jsonb_build_object('actor',actor,'payload',payload) order by id) from events
					where issue_key = $3 and (type in ('artifact.approved','artifact.changes_requested') or payload->>'id' = $2::text or payload->>'ask_id' = $2::text)),
				'followers', (select jsonb_agg(to_jsonb(f) order by session_id) from ask_followers f where ask_id = $2::text::uuid))::text
		`, review.ID, opened.Ask.ID, issue).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	before := stored()
	for _, authorized := range []bool{false, true, false} {
		login, privateStatus := outsider, http.StatusNotFound
		if authorized {
			login, privateStatus = brokerTestPerson, http.StatusOK
		}
		requireTaken(t, "check approval reader access to the writer", dispatchRequest(t, rig.handler, http.MethodGet,
			"/api/v1/issues/"+hiddenIssue, nil, login), privateStatus)
		want := review.Actor
		wantRequester := *opened.Approval.RequestedBy
		if !authorized {
			want = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
			wantRequester = want
		}
		for _, trees := range []bool{false, true} {
			get := func(path string) *httptest.ResponseRecorder {
				t.Helper()
				request := withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), login)
				if trees {
					request.Header.Set(displayTreesHeader, "1")
				}
				response := rig.serve(request)
				requireTaken(t, "read the approval response", response, http.StatusOK)
				if !authorized {
					for _, hidden := range []string{review.Actor.ID, renewing.Session, handback.Session, privateTestProject} {
						if strings.Contains(response.Body.String(), hidden) {
							t.Fatalf("readable approval response disclosed %q at %s: %s", hidden, path, response.Body)
						}
					}
				}
				return response
			}
			for _, prefix := range []string{"/api/v1", "/api/v2"} {
				response := get(prefix + "/artifacts/" + plan.ID + "/reviews")
				var reviews []model.ArtifactReview
				if prefix == "/api/v1" {
					reviews = decodeBody[[]model.ArtifactReview](t, response)
				} else {
					reviews = decodeBody[page[model.ArtifactReview]](t, response).Items
				}
				index := slices.IndexFunc(reviews, func(row model.ArtifactReview) bool { return row.ID == review.ID })
				if index < 0 || !reflect.DeepEqual(reviews[index].Actor, want) {
					t.Fatalf("review identity/actor changed: %s", response.Body)
				}
				for _, document := range []struct {
					id        string
					requester bool
				}{{plan.ID, false}, {owner.PrimaryArtifactID, true}} {
					artifact := decodeBody[model.Artifact](t, get(prefix+"/artifacts/"+document.id))
					if artifact.Approval == nil {
						t.Fatal("readable approval missing")
					}
					actor, expected := artifact.Approval.By, want
					if document.requester {
						actor, expected = artifact.Approval.RequestedBy, wantRequester
					}
					if actor == nil || !reflect.DeepEqual(*actor, expected) {
						t.Fatalf("artifact approval actor=%+v want=%+v", actor, expected)
					}
				}
			}
			assertGate := func(lines []displaymodel.ApprovalGateLine) {
				t.Helper()
				for _, line := range lines {
					if line.ArtifactID == nil || *line.ArtifactID != owner.PrimaryArtifactID || line.Approval == nil {
						continue
					}
					if line.Approval.RequestedBy == nil || !reflect.DeepEqual(*line.Approval.RequestedBy, wantRequester) {
						t.Fatalf("approval gate requester=%+v want=%+v", line.Approval.RequestedBy, wantRequester)
					}
					return
				}
				t.Fatalf("readable specification's approval gate missing: %+v", lines)
			}
			detail := decodeBody[issueDetail](t, get("/api/v1/issues/"+issue))
			assertGate(detail.ApprovalGate)
			assertAsk := func(ask model.Ask) {
				t.Helper()
				if ask.ID != opened.Ask.ID || ask.Kind != "approval" || !reflect.DeepEqual(ask.Author, wantRequester) {
					t.Fatalf("readable approval ask identity or author changed: %+v want=%+v", ask, wantRequester)
				}
			}
			assertFollowers := func(followers []model.AskFollower) {
				t.Helper()
				for _, session := range []string{opened.Ask.Author.ID, renewing.Session, handback.Session} {
					found := slices.ContainsFunc(followers, func(follower model.AskFollower) bool { return follower.SessionID == session })
					if found != authorized {
						t.Fatalf("approval follower %s visible=%t want=%t: %+v", session, found, authorized, followers)
					}
				}
			}
			for _, prefix := range []string{"/api/v1", "/api/v2"} {
				perSession := decodeBody[sessionAskCountsRead](t, get(prefix+"/me/asks/by-session")).Sessions
				index := slices.IndexFunc(perSession, func(row sessionAskCount) bool { return row.SessionID == opened.Ask.Author.ID })
				if (index >= 0) != authorized {
					t.Fatalf("approval session bucket visible=%t want=%t: %+v", index >= 0, authorized, perSession)
				}
				if authorized && (perSession[index].WaitingOnYou != 1 || perSession[index].WaitingOnAgent != 0 ||
					!slices.Equal(perSession[index].IssueKeys, []string{issue})) {
					t.Fatalf("authorized approval session counts changed: %+v", perSession[index])
				}
			}
			direct := decodeBody[askRead](t, get("/api/v1/asks/"+opened.Ask.ID))
			assertAsk(direct.Ask.Ask)
			assertFollowers(direct.Followers)
			assertFollowers(decodeBody[askFollowersRead](t, get("/api/v1/asks/"+opened.Ask.ID+"/followers")).Followers)
			for _, path := range []string{"/api/v1/asks/" + opened.Ask.ID,
				"/api/v1/inbox?project=" + brokerTestProject, "/api/v2/me/inbox?waiting_on=anyone&issue=" + issue} {
				historical := get(withAsOf(t, path, cut))
				for _, session := range []string{opened.Ask.Author.ID, renewing.Session, handback.Session} {
					if strings.Contains(historical.Body.String(), session) != authorized {
						t.Fatalf("historical approval follower visibility changed at %s: %s", path, historical.Body)
					}
				}
			}
			for _, row := range detail.OpenAsks {
				if row.ID == opened.Ask.ID {
					assertAsk(row.Ask)
				}
			}
			legacyAskFound := false
			for _, row := range decodeBody[[]issueAskRow](t, get("/api/v1/issues/"+issue+"/asks")) {
				if row.ID == opened.Ask.ID {
					assertAsk(row.Ask)
					legacyAskFound = true
					if row.Thread != nil {
						assertFollowers(row.Thread.Followers)
					}
				}
			}
			if !legacyAskFound {
				t.Fatal("issue ask list lost readable approval")
			}
			for _, path := range []string{"/api/v2/issues/" + issue + "/asks?include=thread", "/api/v2/asks?project=" + brokerTestProject + "&include=thread"} {
				rows := decodeBody[page[askV2]](t, get(path)).Items
				found := false
				for _, row := range rows {
					if row.ID == opened.Ask.ID {
						assertAsk(row.Ask)
						if row.Thread == nil {
							t.Fatal("readable approval list lost its thread")
						}
						assertFollowers(row.Thread.Followers)
						found = true
					}
				}
				if !found {
					t.Fatalf("readable approval ask missing from %s", path)
				}
			}
			v2 := decodeBody[askV2](t, get("/api/v2/asks/"+opened.Ask.ID+"?include=thread"))
			assertAsk(v2.Ask)
			if v2.Thread == nil {
				t.Fatal("readable approval ask lost its thread")
			}
			assertFollowers(v2.Thread.Followers)
			for _, path := range []string{"/api/v1/search?q=Approve&limit=50", "/api/v2/search-results?q=Approve&limit=50"} {
				response := get(path)
				var results []displaymodel.SearchResult
				if strings.HasPrefix(path, "/api/v2/") {
					results = decodeBody[page[displaymodel.SearchResult]](t, response).Items
				} else {
					results = decodeBody[displaymodel.SearchResponse](t, response).Results
				}
				index := slices.IndexFunc(results, func(row displaymodel.SearchResult) bool { return row.Kind == "ask" && row.ID == opened.Ask.ID })
				if index < 0 || results[index].Author == nil || !reflect.DeepEqual(*results[index].Author, wantRequester) {
					t.Fatalf("search lost approval ask or disclosed requester at %s: %+v", path, results)
				}
			}
			ref := "dispatch://" + issue + "/ask/" + opened.Ask.ID
			for _, prefix := range []string{"/api/v1", "/api/v2"} {
				for _, direction := range []string{"to", "from"} {
					response := get(prefix + "/references?" + direction + "=" + ref + "&kind=followed_by")
					for _, session := range []string{opened.Ask.Author.ID, renewing.Session, handback.Session} {
						if direction == "from" && strings.Contains(response.Body.String(), session) != authorized {
							t.Fatalf("followed_by reference visibility changed: %s", response.Body)
						}
					}
				}
				response := get(prefix + "/references?to=" + ref)
				node := decodeBody[struct {
					Node model.GraphNode `json:"node"`
				}](t, response).Node
				if node.ID != opened.Ask.ID || len(node.MadeBy) != 1 || !reflect.DeepEqual(node.MadeBy[0], wantRequester) ||
					len(node.ChangedBy) != 1 || !reflect.DeepEqual(node.ChangedBy[0], wantRequester) {
					t.Fatalf("approval reference attribution changed: %s", response.Body)
				}
				targetResponse := get(prefix + "/reference-targets?ref=" + ref)
				var targets []displaymodel.ReferenceTarget
				if prefix == "/api/v2" {
					targets = decodeBody[page[displaymodel.ReferenceTarget]](t, targetResponse).Items
				} else {
					targets = decodeBody[displaymodel.ReferenceTargets](t, targetResponse).Targets
				}
				if len(targets) != 1 || targets[0].Author == nil || !reflect.DeepEqual(*targets[0].Author, wantRequester) {
					t.Fatalf("approval reference target author=%+v want=%+v", targets, wantRequester)
				}
			}
			for _, session := range []string{opened.Ask.Author.ID, renewing.Session, handback.Session} {
				ctx := rig.served.requestContext(withHeldViewer(t.Context(), model.Viewer{Open: true, AnyPrivate: true, Sees: []string{brokerTestProject}}))
				if authorized {
					ctx = withHeldViewer(ctx, model.Viewer{Open: true, AnyPrivate: true, Sees: []string{brokerTestProject, privateTestProject}})
				}
				incoming := []refs.Edge{{GraphEdge: model.GraphEdge{Kind: "followed_by", Direction: "in", Node: model.GraphNode{Kind: "ask", ID: opened.Ask.ID}}}}
				shown, err := rig.served.visibleFollowerEdges(ctx, rig.database.Pool,
					refs.Query{Direction: "in", Kind: "session", ID: session}, incoming)
				if err != nil {
					t.Fatal(err)
				}
				if (len(shown) == 1) != authorized {
					t.Fatalf("incoming approval follower reference visibility=%t want=%t", len(shown) == 1, authorized)
				}
			}
			type inboxApprovalRow struct {
				ID     string      `json:"id"`
				Author model.Actor `json:"author"`
				Thread struct {
					Followers []model.AskFollower `json:"followers"`
				} `json:"thread"`
				ApprovalGate []displaymodel.ApprovalGateLine `json:"approval_gate"`
			}
			var inboxRows []inboxApprovalRow
			for _, row := range decodeBody[[]inboxApprovalRow](t, get("/api/v1/inbox?project="+brokerTestProject)) {
				if row.ID == opened.Ask.ID {
					inboxRows = append(inboxRows, row)
				}
			}
			if len(inboxRows) != 1 {
				t.Fatalf("legacy inbox lost readable approval ask: %+v", inboxRows)
			}
			assertGate(inboxRows[0].ApprovalGate)
			if !reflect.DeepEqual(inboxRows[0].Author, wantRequester) {
				t.Fatalf("legacy Inbox approval author=%+v want=%+v", inboxRows[0].Author, wantRequester)
			}
			assertFollowers(inboxRows[0].Thread.Followers)
			inbox := decodeBody[struct {
				Items []struct {
					Ask *inboxApprovalRow `json:"ask"`
				} `json:"items"`
			}](t, get("/api/v2/me/inbox?waiting_on=anyone&issue="+issue))
			found := false
			for _, row := range inbox.Items {
				if row.Ask != nil && row.Ask.ID == opened.Ask.ID {
					assertGate(row.Ask.ApprovalGate)
					if !reflect.DeepEqual(row.Ask.Author, wantRequester) {
						t.Fatalf("me Inbox approval author=%+v want=%+v", row.Ask.Author, wantRequester)
					}
					assertFollowers(row.Ask.Thread.Followers)
					found = true
				}
			}
			if !found {
				t.Fatal("me Inbox lost readable approval ask")
			}
			type reviewEvent struct {
				model.Event
				Payload json.RawMessage `json:"payload"`
			}
			listed := decodeBody[[]reviewEvent](t, get("/api/v1/issues/"+issue+"/events"))
			found = false
			var reviewSeq int
			var askSeq int
			foundAsk := false
			followerSeq := 0
			handbackSeq := 0
			for _, event := range listed {
				if event.Type == "ask.follower_added" {
					var payload struct {
						AskID     string      `json:"ask_id"`
						SessionID string      `json:"session_id"`
						By        model.Actor `json:"by"`
					}
					if err := json.Unmarshal(event.Payload, &payload); err != nil {
						t.Fatal(err)
					}
					if payload.AskID == opened.Ask.ID {
						wantID, wantKind := renewing.Session, "session"
						if !authorized {
							wantID, wantKind = "", "system"
						}
						if payload.SessionID != wantID || payload.By.Kind != wantKind || event.Actor.Kind != wantKind {
							t.Fatalf("renewal event projection changed: %+v %s", event.Actor, event.Payload)
						}
						followerSeq = event.Seq
					}
				}
				if event.Type == "ask.handed_back" {
					handbackSeq = event.Seq
				}
				if event.Type == "ask.opened" {
					var ask model.Ask
					if err := json.Unmarshal(event.Payload, &ask); err != nil {
						t.Fatal(err)
					}
					if ask.ID == opened.Ask.ID {
						assertAsk(ask)
						if !reflect.DeepEqual(event.Actor, wantRequester) {
							t.Fatalf("approval event actor=%+v want=%+v", event.Actor, wantRequester)
						}
						foundAsk = true
						askSeq = event.Seq
					}
				}
				if event.Type != "artifact.approved" {
					continue
				}
				var payload model.ArtifactReviewEventPayload
				if err := json.Unmarshal(event.Payload, &payload); err != nil {
					t.Fatal(err)
				}
				if payload.ArtifactID == plan.ID {
					if !reflect.DeepEqual(event.Actor, want) || !reflect.DeepEqual(payload.Actor, want) || payload.Version != 1 {
						t.Fatalf("review event lost identity or disclosed attribution: %+v", event)
					}
					found = true
					reviewSeq = event.Seq
				}
			}
			if !foundAsk {
				t.Fatal("readable approval ask event missing")
			}
			pages := decodeBody[eventPagesV2](t, get("/api/v2/events/pages?issue="+issue))
			foundPage := false
			foundAskPage := false
			for _, page := range pages.Pages {
				for _, event := range page.Events {
					if event.Seq == followerSeq || event.Seq == handbackSeq {
						wantKind := "session"
						if !authorized {
							wantKind = "system"
						}
						if event.Actor.Kind != wantKind {
							t.Fatalf("renewal event page actor=%+v want kind=%s", event.Actor, wantKind)
						}
					}
					if event.Seq == askSeq && event.Type == "ask.opened" {
						if !reflect.DeepEqual(event.Actor, wantRequester) {
							t.Fatalf("batched event page disclosed approval requester: %+v", event)
						}
						foundAskPage = true
					}
					if event.Seq == reviewSeq && event.Type == "artifact.approved" {
						if !reflect.DeepEqual(event.Actor, want) {
							t.Fatalf("batched event page disclosed review actor: %+v", event)
						}
						foundPage = true
					}
				}
			}
			if !foundAskPage {
				t.Fatal("batched event page lost readable approval ask")
			}
			if !foundPage {
				t.Fatal("batched event page lost readable plan review")
			}
			if followerSeq == 0 || handbackSeq == 0 {
				t.Fatal("approval renewal event identity missing")
			}
			if !found {
				t.Fatal("readable plan review event missing")
			}
		}
	}
	if after := stored(); after != before {
		t.Fatalf("review/approval projection changed canonical actors: before=%s after=%s", before, after)
	}
}

func TestSupersededPlanApprovalAdviceProjectsItsPrivateReviewer(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	hiddenIssue := rig.issue(t, privateTestProject, "Private reviewer", nil)
	const outsider = "advice-reader@example.com"
	seedMember(t, rig.database, rig.deps, outsider, "full", "")
	rig.makePrivate(t)
	const writer = "private-advice-reviewer"
	answer := liveNamedToken(rig.caller.jkt)
	answer.Session, answer.Projects = "private-advice-session", []string{privateTestProject}
	rig.broker.Says(writer, answer)
	for _, authorized := range []bool{false, true} {
		issue := rig.issue(t, brokerTestProject, "Readable superseded approval", nil)
		plan := uploadIssueDocument(t, rig.handler, issue, "plan.md", "# Plan\n\nReadable plan.")
		reviewed := rig.send(t, writer, http.MethodPost, "/api/v1/artifacts/"+plan.ID+"/plan-reviews", map[string]any{"version": 1})
		requireTaken(t, "record the private session's plan review", reviewed, http.StatusCreated)
		review := decodeBody[model.ArtifactReview](t, reviewed)
		login, status, want := outsider, http.StatusNotFound, contracts.DispatchHiddenWorkflowActorID
		if authorized {
			login, status, want = brokerTestPerson, http.StatusOK, review.Actor.ID
		}
		requireTaken(t, "check writer project access", dispatchRequest(t, rig.handler, http.MethodGet,
			"/api/v1/issues/"+hiddenIssue, nil, login), status)
		edited := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+plan.ID+"/edits",
			map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A readable addition."}}}, login)
		advice := adviceFromResponse(t, edited.Code, edited.Body.String()).SupersededApproval
		if advice == nil || advice.ApprovedVersion != 1 || advice.Version != 2 || advice.ApprovedBy != want {
			t.Fatalf("superseded approval identity or actor changed: %+v body=%s", advice, edited.Body)
		}
		var stored model.Actor
		if err := rig.database.Pool.QueryRow(t.Context(), `select actor from artifact_reviews where id = $1::text::uuid`,
			review.ID).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(stored, review.Actor) {
			t.Fatalf("advice projection changed stored reviewer: %+v want=%+v", stored, review.Actor)
		}
	}
}

func TestRetiredDocumentHistoryProjectsItsPrivateReviewer(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, brokerTestProject, "Readable retirement", nil)
	hiddenIssue := rig.issue(t, privateTestProject, "Private retirement reviewer", nil)
	const outsider = "retirement-reader@example.com"
	seedMember(t, rig.database, rig.deps, outsider, "full", "")
	rig.makePrivate(t)
	const writer = "private-retirement-reviewer"
	answer := liveNamedToken(rig.caller.jkt)
	answer.Session, answer.Projects = "private-retirement-session", []string{privateTestProject}
	rig.broker.Says(writer, answer)
	plan := uploadIssueDocument(t, rig.handler, issue, "plan.md", "# Plan\n\nReadable retirement source.")
	reviewed := rig.send(t, writer, http.MethodPost, "/api/v1/artifacts/"+plan.ID+"/plan-reviews", map[string]any{"version": 1})
	requireTaken(t, "record the retirement's private reviewer", reviewed, http.StatusCreated)
	review := decodeBody[model.ArtifactReview](t, reviewed)
	retirement := retireTestDocument(t, rig.database, plan.ID)
	var before []byte
	if err := rig.database.Pool.QueryRow(t.Context(), `select payload from events where id = $1`, retirement.Event.ID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	for _, authorized := range []bool{false, true, false} {
		login, status, want := outsider, http.StatusNotFound, model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
		if authorized {
			login, status, want = brokerTestPerson, http.StatusOK, review.Actor
		}
		requireTaken(t, "check retirement reviewer project access", dispatchRequest(t, rig.handler, http.MethodGet,
			"/api/v1/issues/"+hiddenIssue, nil, login), status)
		response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/"+issue+"/events", nil, login)
		requireTaken(t, "read the readable retirement history", response, http.StatusOK)
		listed := decodeBody[page[struct {
			model.Event
			Payload model.DocumentRetiredEventPayload `json:"payload"`
		}]](t, response)
		found := false
		for _, event := range listed.Items {
			if event.ID != retirement.Event.ID {
				continue
			}
			found = true
			if event.Seq != retirement.Event.Seq || event.Type != model.DocumentRetiredEventType || event.Payload.ArtifactID != plan.ID ||
				event.Payload.SupersededApproval == nil || event.Payload.SupersededApproval.ReviewID != review.ID ||
				!reflect.DeepEqual(event.Payload.SupersededApproval.ApprovedBy, want) {
				t.Fatalf("retirement identity or reviewer changed: %s", response.Body)
			}
		}
		if !found {
			t.Fatal("readable retirement missing")
		}
	}
	var after []byte
	if err := rig.database.Pool.QueryRow(t.Context(), `select payload from events where id = $1`, retirement.Event.ID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("retirement projection changed stored payload: before=%s after=%s", before, after)
	}
}

func TestApprovalAskProjectionKeepsOrdinaryAndSourceActors(t *testing.T) {
	t.Parallel()
	hidden := model.Actor{Kind: "session", ID: "private-requester", Project: new("PRIV"), Owner: new("private-owner")}
	viewer := model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"BRK"}}
	ctx := withHeldViewer(t.Context(), viewer)
	for _, row := range []struct {
		kind  string
		issue string
		actor model.Actor
		want  model.Actor
	}{
		{"question", "BRK-1", hidden, hidden},
		{"approval", "BRK-1", model.Actor{Kind: "user", ID: "alice", Project: new("PRIV")}, model.Actor{Kind: "user", ID: "alice", Project: new("PRIV")}},
		{"approval", "PRIV-1", hidden, hidden},
		{"approval", "BRK-1", hidden, model.Actor{Kind: "system", ID: "dispatch"}},
	} {
		ask := model.Ask{ID: "readable-ask", Kind: row.kind, IssueKey: &row.issue, Author: row.actor}
		followers := []model.AskFollower{{SessionID: row.actor.ID, FollowedBy: row.actor}, {SessionID: "source-session"}}
		before, err := json.Marshal(ask)
		if err != nil {
			t.Fatal(err)
		}
		read := newShapedAsk(ctx, ask, false)
		if read.ID != ask.ID || !reflect.DeepEqual(read.Author, row.want) {
			t.Fatalf("approval-only actor projection=%+v want=%+v", read.Author, row.want)
		}
		projected := visibleFollowers(viewer, ask, followers, map[string]bool{row.actor.ID: true, "source-session": true})
		if want := len(followers); row.want.Kind == "system" {
			if len(projected) != want-1 || projected[0].SessionID != "source-session" {
				t.Fatalf("hidden requester followers=%+v", projected)
			}
		} else if !reflect.DeepEqual(projected, followers) {
			t.Fatalf("ordinary or source followers changed: %+v", projected)
		}
		after, err := json.Marshal(ask)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != string(before) || followers[0].SessionID != row.actor.ID {
			t.Fatal("approval response projection mutated source attribution")
		}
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

func TestApprovalFollowerProjectionUsesTheActiveIntervalActor(t *testing.T) {
	t.Parallel()
	ask := model.Ask{Kind: "approval", IssueKey: new("PUB-1"), Author: model.Actor{Kind: "user", ID: "requester"}}
	hidden := model.Actor{Kind: "session", ID: "renewing-session", Project: new("PRIV")}
	viewer := model.Viewer{Sees: []string{"PUB"}, AnyPrivate: true, Person: "reader"}
	const hiddenSession = "session-of-the-hidden-project"
	seen := map[string]bool{hidden.ID: true}
	for _, row := range []struct {
		name                string
		session             string
		by                  model.Actor
		visible, asOrdinary bool
	}{
		{"private renewal", hidden.ID, hidden, false, true},
		{"human readdition", hidden.ID, model.Actor{Kind: "user", ID: "person"}, true, true},
		{"source renewal", hidden.ID, model.Actor{Kind: "session", ID: hidden.ID, Project: new("PUB")}, true, true},
		{"unknown provenance", hidden.ID, model.Actor{}, true, true},
		{"another private actor", hidden.ID, model.Actor{Kind: "session", ID: "different-session", Project: new("PRIV")}, true, true},
		{"hidden session added by another person", hiddenSession, model.Actor{Kind: "user", ID: "person"}, false, false},
		{"hidden session of unknown provenance", hiddenSession, model.Actor{}, false, false},
		{"hidden session added by the reader", hiddenSession, model.Actor{Kind: "user", ID: "reader"}, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			followers := []model.AskFollower{{SessionID: row.session, FollowedBy: row.by}}
			got := visibleFollowers(viewer, ask, followers, seen)
			if (len(got) == 1) != row.visible {
				t.Fatalf("follower visibility=%t want=%t: %+v", len(got) == 1, row.visible, got)
			}
			ordinary := ask
			ordinary.Kind = "question"
			if got := visibleFollowers(viewer, ordinary, followers, seen); (len(got) == 1) != row.asOrdinary {
				t.Fatalf("ordinary follower visibility=%t want=%t: %+v", len(got) == 1, row.asOrdinary, got)
			}
			if len(followers) != 1 || followers[0].FollowedBy != row.by {
				t.Fatal("projection changed source provenance")
			}
		})
	}
}

func TestApprovalFollowerMembershipUsesTheLatestAdditionAfterRemoval(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, brokerTestProject, "Approval membership intervals", map[string]any{"spec": "# Spec\n\nReadable specification."})
	rig.makePrivate(t)
	const outsider = "interval-reader@example.com"
	seedMember(t, rig.database, rig.deps, outsider, "full", "")
	owner := decodeBody[model.Issue](t, rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+issue, nil))
	const token = "approval-interval-renewer"
	answer := liveNamedToken(rig.caller.jkt)
	answer.Session, answer.Projects = "approval-interval-session", []string{privateTestProject}
	seedExec(t, rig.database, "a visible session acting under a private credential", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, $3)`, answer.Session, brokerTestProject, brokerTestPerson)
	rig.broker.Says(token, answer)
	requested := rig.send(t, token, http.MethodPost, "/api/v1/artifacts/"+owner.PrimaryArtifactID+"/approval-requests", map[string]any{})
	requireTaken(t, "open approval for interval projection", requested, http.StatusCreated)
	ask := decodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, requested).Ask
	path := "/api/v1/asks/" + ask.ID
	cut := cutAfterSettling(t, rig.database, func() { safeHorizon(t, rig.served) })
	requireTaken(t, "remove the private approval follow", rig.asPerson(t, http.MethodDelete,
		path+"/followers/"+answer.Session, nil), http.StatusNoContent)
	otherFollower := ""
	assertCopiedRequester := func(body string) {
		t.Helper()
		response := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"ask_id": ask.ID, "body": body})
		requireTaken(t, "reply after the requester left its follower interval", response, http.StatusCreated)
		comment := decodeBody[model.Comment](t, response)
		var stored struct {
			Sessions []string `json:"ask_sessions"`
		}
		var raw []byte
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select payload from events where type = 'comment.created' and payload->>'id' = $1
		`, comment.ID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &stored); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(stored.Sessions, answer.Session) {
			t.Fatalf("stored reply lost the original requester: %s", raw)
		}
		for _, login := range []string{outsider, brokerTestPerson} {
			listed := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+issue+"/events", nil, login)
			requireTaken(t, "read copied requester after a follower removal", listed, http.StatusOK)
			found := false
			for _, event := range decodeBody[[]struct {
				Type    string `json:"type"`
				Payload struct {
					ID       string   `json:"id"`
					Sessions []string `json:"ask_sessions"`
				} `json:"payload"`
			}](t, listed) {
				if event.Type != "comment.created" || event.Payload.ID != comment.ID {
					continue
				}
				if slices.Contains(event.Payload.Sessions, answer.Session) != (login == brokerTestPerson) {
					t.Fatalf("copied original requester followed membership liveness: %s", listed.Body)
				}
				if otherFollower != "" && !slices.Contains(event.Payload.Sessions, otherFollower) {
					t.Fatalf("private operation actor hid a different copied recipient: %s", listed.Body)
				}
				found = true
			}
			if !found {
				t.Fatalf("readable reply missing: %s", listed.Body)
			}
		}
	}
	assertCopiedRequester("The original requester still owns this reply.")
	requireTaken(t, "add the same session with a human actor", rig.asPerson(t, http.MethodPut,
		path+"/followers/"+answer.Session, nil), http.StatusNoContent)
	assertCopiedRequester("The human readded the follower without changing who requested approval.")
	otherFollower = "other-follow-target"
	seedStoredSessions(t, rig.database, otherFollower)
	accessWrite(t, rig.database, "add another target with the private actor", func(tx pgx.Tx) error {
		event := ownerOf(ask.IssueKey, ask.ArtifactID).event("ask.follower_added", ask.Author,
			model.AskFollowerEventPayload{AskID: ask.ID, SessionID: otherFollower, By: ask.Author})
		if err := rig.deps.Events.LockOwners(t.Context(), tx, event); err != nil {
			return err
		}
		followed, err := asks.Follow(t.Context(), tx, ask.ID, otherFollower, ask.Author, ask.CreatedAt, graphstore.NoEvent)
		if err != nil {
			return err
		}
		_, err = rig.served.appendCausingEvent(t.Context(), tx, event, followed.Uncaused)
		return err
	})
	response := dispatchRequest(t, rig.handler, http.MethodGet, path+"/followers", nil, outsider)
	requireTaken(t, "read another target added by a private actor", response, http.StatusOK)
	if !slices.Contains(followerSessions(decodeBody[askFollowersRead](t, response).Followers), otherFollower) {
		t.Fatalf("private operation actor hid another follower: %s", response.Body)
	}
	ctx := rig.served.requestContext(withHeldViewer(t.Context(), model.Viewer{Open: true, AnyPrivate: true, Sees: []string{brokerTestProject}}))
	for _, direction := range []string{"in", "out"} {
		query := refs.Query{Direction: direction, Kind: "ask", ID: ask.ID}
		node := model.GraphNode{Kind: "session", ID: otherFollower}
		if direction == "in" {
			query.Kind, query.ID = "session", otherFollower
			node.Kind, node.ID = "ask", ask.ID
		}
		edges := []refs.Edge{{GraphEdge: model.GraphEdge{Kind: "followed_by", Direction: direction, Node: node}}}
		shown, err := rig.served.visibleFollowerEdges(ctx, rig.database.Pool, query, edges)
		if err != nil || len(shown) != 1 {
			t.Fatalf("private operation actor hid another reference target: direction=%s edges=%+v err=%v", direction, shown, err)
		}
	}
	listed := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+issue+"/events", nil, outsider)
	requireTaken(t, "read the other-target follow event", listed, http.StatusOK)
	foundOtherFollow := false
	for _, event := range decodeBody[[]struct {
		model.Event
		Payload model.AskFollowerEventPayload `json:"payload"`
	}](t, listed) {
		if event.Type == "ask.follower_added" && event.Payload.SessionID == otherFollower {
			if event.Actor.Kind != "system" || event.Payload.By.Kind != "system" {
				t.Fatalf("private operation actor remained on the other-target event: %+v", event)
			}
			foundOtherFollow = true
		}
	}
	if !foundOtherFollow {
		t.Fatalf("projection lost the other-target follower event: %s", listed.Body)
	}
	assertCopiedRequester("The private operation actor did not identify its other target.")
	assertFollows := func(what, target, login string, want bool) {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodGet, target, nil, login)
		requireTaken(t, what, response, http.StatusOK)
		if strings.Contains(response.Body.String(), answer.Session) != want {
			t.Fatalf("%s: approval follower listed=%t want=%t: %s", what, !want, want, response.Body)
		}
	}
	assertFollows("the outsider reads the visible session that a person readded", path, outsider, true)
	assertFollows("the owner reads the session that they readded", path, brokerTestPerson, true)
	assertFollows("the outsider reads the original hidden actor's interval", withAsOf(t, path, cut), outsider, false)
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
						{"hidden session", user, user, "session-of-the-hidden-project", false, false, true},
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
								reader := eventReader{everyRow: viewerSeesEveryRow(viewer), viewer: viewer, sessions: map[string]bool{
									private.ID: true, unplaced.ID: true, "other-follower": true, "legion-daemon:PRIV": true,
									"unclassified-recipient": true, "session-of-the-hidden-project": authorized,
								}}
								changed, err := projectEventRelationships(&event, reader)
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
>>>>>>> origin/legion/i19-e812
