// list alone (withinProjectScope), and a request to one read of what its caller reads
package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
	reads := &projectReads{}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: reads})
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
		held        bool
	}{
		{"PATCH /api/v1/issues/{key}", "/api/v1/issues/" + hidden.issue, map[string]any{"title": "Retitled by a token whose person does not read it"}, http.StatusOK, false},
		{"POST /api/v1/issues/{key}/messages", "/api/v1/issues/" + hidden.issue + "/messages", map[string]any{"body": "Posted by a token whose person does not read it."},
			http.StatusCreated, false},
		{"PATCH /api/v1/messages/{id}", "/api/v1/messages/" + hidden.message, map[string]any{"body": "Edited by a token whose person does not read it."},
			http.StatusForbidden, true},
		{"POST /api/v1/asks/{id}/resolve", "/api/v1/asks/" + hidden.ask + "/resolve", map[string]any{"kind": "resolved", "reason": "Answered elsewhere."},
			http.StatusForbidden, true},
		{"POST /api/v1/comments/{id}/resolve", "/api/v1/comments/" + hidden.comment + "/resolve", map[string]any{}, http.StatusForbidden, true},
		{"POST /api/v1/results/{id}/retract", "/api/v1/results/" + hidden.result + "/retract", map[string]any{"reason": "The run was against the wrong commit."},
			http.StatusForbidden, true},
		{"POST /api/v2/projects/{key}/delivery-rank", "/api/v2" + project + "/delivery-rank", map[string]any{"returned": []string{}, "starting": []string{hidden.issue}},
			http.StatusOK, false},
		{"POST /api/v2/projects/{key}/related-searches", "/api/v2" + project + "/related-searches", map[string]any{"title": "A passage"},
			http.StatusNotFound, false},
		{"PUT /api/v1/projects/{key}/gated-steps", "/api/v1" + project + "/gated-steps", map[string]any{"steps": []string{"spec"}}, http.StatusOK, false},
	} {
		method, _, _ := strings.Cut(write.route, " ")
		if write.held {
			chained, ran, _ := throughChain(t, rig.served, reads, write.route, rig.caller.presenting(t, method, write.path, unlisted, write.body))
			if code, _ := refusalOf(t, chained); chained.Code != http.StatusForbidden || code != apicode.ProjectScope.V1Name() || ran != 0 {
				t.Errorf("%s %s by the unlisted person's token naming the private project: its chain answered %d %s and ran the handler %d times, want 403 %s and no handler",
					method, write.path, chained.Code, strings.TrimSpace(chained.Body.String()), ran, apicode.ProjectScope.V1Name())
			}
		}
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
			model.Actor{Kind: "user", ID: brokerTestPerson})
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
