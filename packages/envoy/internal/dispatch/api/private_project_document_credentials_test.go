// private_project_document_credentials_test.go holds an agent credential's reads of a private
// project's documents to what its own credential reads (access.Resolve), a broker token's writes of
// a private project's documents by id, and of its rows on the routes whose handler hides a row its
// caller does not read, to what its person reads, and its every other write to its list alone
// (withinProjectScope), and a request to one read of what its caller reads (withRequestViewer).
// The rig, the callers and the route helpers are private_project_documents_test.go's and
// private_project_writes_test.go's.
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

// countedRequestKey marks the context of a request projectReads counts (projectReads.counted).
type countedRequestKey struct{}

// projectReads counts the reads of what a caller reads of the projects (access.Resolve's
// VisibleProjectsSQL) a server sends on the context of a request it counts, installed on every
// connection of the server (testServerOptions.tracer).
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

// counted is handler with each request it serves counted.
func (*projectReads) counted(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), countedRequestKey{}, true)))
	})
}

// take answers the reads counted since the last take, and forgets them.
func (reads *projectReads) take() int64 {
	return reads.count.Swap(0)
}

// presenting presents the broker token token on a request as the rig's caller holds it: under
// DPoP, with a proof signed for the request's own method and URL, from the address the verifier
// keys its bucket on.
func (rig *privateProjectRig) presenting(t *testing.T, token string) func(*http.Request) {
	return func(r *http.Request) {
		signed := rig.caller.caller.Signed(t, r.Method, testServerURL+r.URL.RequestURI(), token)
		r.RemoteAddr = brokerTestAddress
		r.Header.Set("Authorization", signed.Header.Get("Authorization"))
		r.Header.Set("DPoP", signed.Header.Get("DPoP"))
	}
}

// namingTokenOf is a broker token of the rig's caller that names the private project and acts for
// person: the answer of a live token of the project scope named, whose list is that one project.
func (rig *privateProjectRig) namingTokenOf(person string) string {
	token := person + "'s token naming the private project"
	answer := liveNamedToken(rig.caller.jkt)
	answer.Person, answer.Projects = person, []string{privateTestProject}
	rig.broker.Says(token, answer)
	return token
}

// TestATokenNamingAPrivateProjectWritesOnlyWhatItsPersonReads: a broker token that names the
// private project, whose list so covers it (access.CredentialCovers), and that acts for the
// unlisted person, whom the project's access list does not name, writes none of the project's
// documents: the project check answers its write as a target that resolves to nothing
// (withinProjectScope), 403 PROJECT_SCOPE, byte for byte as the same write to a document that does
// not exist. The check reads the caller's projects for such a target alone and changes nothing
// else, one row each: that token's write to the public project's document, its read of that
// document, its read of the private project's document as a missing one, and the write to the
// private project's document by the same token held by the person the list names and by the
// owner. Each request reads what its caller reads of the projects once (projectReads): the project
// check of a write to a private project and the document check behind it share that read
// (withRequestViewer).
func TestATokenNamingAPrivateProjectWritesOnlyWhatItsPersonReads(t *testing.T) {
	t.Parallel()
	reads := &projectReads{}
	rig := newPrivateDocumentRig(t, testServerOptions{tracer: reads})
	counted := reads.counted(rig.handler)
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
		// missing is the same request for a document that does not exist, which the row's answer
		// must be byte for byte, where the row's target is the private project's document hidden
		// from its caller.
		missing string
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
		reads.take()
		answer := rig.answerOn(counted, row.caller, row.method, row.target, row.body, "")
		if resolved := reads.take(); answer.Code != row.status || resolved != 1 {
			t.Errorf("%s: answered %d %s and read the caller's projects %d times, want %d and once",
				name, answer.Code, strings.TrimSpace(answer.Body.String()), resolved, row.status)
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

// TestARequestByAShortDocumentIDReadsItsCallersProjectsOnce: a read of a document by a short id
// reads what its caller reads of the projects (access.Resolve) once, for the prefix layer's lookup
// and the document check both (withRequestViewer), as the read by the document's whole id does: the
// owner's read of the private project's document and the unlisted person's of the public project's,
// each by its whole id and by a short one. The unlisted person's read of the private project's
// document by a short id reads them once too, for the lookup that finds no document of a project the
// person reads.
func TestARequestByAShortDocumentIDReadsItsCallersProjectsOnce(t *testing.T) {
	t.Parallel()
	reads := &projectReads{}
	rig := newPrivateDocumentRig(t, testServerOptions{tracer: reads})
	counted := reads.counted(rig.handler)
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
			reads.take()
			answer := dispatchRequest(t, counted, http.MethodGet, "/api/v1/artifacts/"+id, nil, c.login)
			if read := reads.take(); answer.Code != c.status || read != 1 {
				t.Errorf("GET /api/v1/artifacts/%s by %s: answered %d %s and read the caller's projects %d times, want %d and once",
					id, c.who, answer.Code, strings.TrimSpace(answer.Body.String()), read, c.status)
			}
		}
	}
}

// TestAnAgentCredentialReadsAPrivateProjectsDocumentWhereItsListCoversIt: a document read by id,
// its text and the v2 read with its text, and the read of the project's documents, answer each
// credential as access.Resolve decides for its project. A broker token of the owner that lists the
// private project reads it, one that lists only another project is answered 404 as for a document
// that does not exist, and a personal token, of the owner or of the listed person, lists no project
// and so reads no private project's document: a token is held to what its own credential reads,
// never to what the person holding it reads at a browser. Every one of them reads the public
// project's document, as the person it acts for does.
func TestAnAgentCredentialReadsAPrivateProjectsDocumentWhereItsListCoversIt(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	ownerToken := mintPersonalToken(t, rig.handler, brokerTestPerson, "owner", nil).Token
	listedToken := mintPersonalToken(t, rig.handler, listedPerson, "listed", nil).Token
	type credential struct {
		name string
		send func(path string) *httptest.ResponseRecorder
		// readsPrivate is whether access.Resolve lets it read the private project.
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

// throughChain serves request through the chain register builds for the route name, "<method>
// <pattern>" (routeHandler), its handler replaced by a stand-in that answers 204, and answers the
// chain's answer, how many times the stand-in ran, and how many times the chain read what the
// caller reads of the projects before it (projectReads, installed on served's connections).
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

// TestATokenNamingAPrivateProjectWritesByItsListWhereNoDocumentIDIsNamed: the unlisted person's
// broker token that names the private project is held to its list alone by the project check on
// every project-scoped write whose path names no document by its id and whose handler hides no row
// its caller does not read: an issue's PATCH, a message posted on the issue, the delivery-rank and
// related-searches POST reads, and gated-steps, a write of the project's key. Each reaches its
// handler through the route's own chain, which reads what the caller reads of the projects not
// once (throughChain), and the whole server answers each as the route's handler answers it: the
// issue's PATCH, the message's post and gated-steps are taken, the delivery rank is read, and the
// related-item check's handler answers a project its caller does not read 404 PROJECT_NOT_FOUND,
// as an unknown project. The edit of a message its own session posted, an ask's resolve, a
// comment's resolve and the retraction of a result its own session recorded name a row whose
// handler hides it from a caller who does not read its project (routeRow.HidesRow): the
// project check reads what the caller reads once and refuses each 403 PROJECT_SCOPE before the
// handler, as it refuses this token an id no row has. That such a token writes the other objects
// of a project its person does not read is R-33's open gap, which the project check leaves to row
// security; a write whose path names a document by its id answers it as a missing id
// (TestATokenNamingAPrivateProjectWritesOnlyWhatItsPersonReads), and every request whose path names
// an ask by its id is held to the hidden-target rule too
// (TestARequestForAPrivateProjectsAskAnswersAsAMissingOne).
func TestATokenNamingAPrivateProjectWritesByItsListWhereNoDocumentIDIsNamed(t *testing.T) {
	t.Parallel()
	reads := &projectReads{}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: reads})
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	// The private project's issue, its ask, its comment, a result the token's session recorded and
	// a message it posted, filed while the project is still public, as a person, the shared token
	// and the token write them.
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
		chained, ran, read := throughChain(t, rig.served, reads, write.route, rig.caller.presenting(t, method, write.path, unlisted, write.body))
		switch {
		case write.held:
			if code, _ := refusalOf(t, chained); chained.Code != http.StatusForbidden || code != apicode.ProjectScope.V1Name() || ran != 0 || read != 1 {
				t.Errorf("%s %s by the unlisted person's token naming the private project: its chain answered %d %s, ran the handler %d times and read the caller's projects %d times, want 403 %s, no handler and one read",
					method, write.path, chained.Code, strings.TrimSpace(chained.Body.String()), ran, read, apicode.ProjectScope.V1Name())
			}
		case ran != 1 || read != 0:
			t.Errorf("%s %s by the unlisted person's token naming the private project: its chain answered %d %s, ran the handler %d times and read the caller's projects %d times, want the handler once and no read",
				method, write.path, chained.Code, strings.TrimSpace(chained.Body.String()), ran, read)
		}
		if taken := rig.send(t, unlisted, method, write.path, write.body); taken.Code != write.status {
			t.Errorf("%s %s by the unlisted person's token naming the private project: %d %s, want %d",
				method, write.path, taken.Code, strings.TrimSpace(taken.Body.String()), write.status)
		}
	}
}

// TestAResultsTokenOfAPrivateProjectWritesItsResultsByItsList: a CI run's results token that names
// a private project whose access list does not name the token's person writes that project's
// results. POST /api/v1/projects/{key}/results names the project by its key and no document by its
// id, so the project check holds the token to its one project (restricted) and reads what the
// caller reads of the projects not once (throughChain), and the route's handler stores the result.
// That the token writes the results of a project its person does not read is R-33's open gap, which
// the project check leaves to row security.
func TestAResultsTokenOfAPrivateProjectWritesItsResultsByItsList(t *testing.T) {
	t.Parallel()
	reads := &projectReads{}
	rig := newSpecResultsRigOn(t, testServerOptions{tracer: reads})
	accessWrite(t, rig.database, "make "+specResultsProject+" private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(context.Background(), tx, rig.deps.Events, specResultsProject, model.ProjectPrivate,
			model.Actor{Kind: "user", ID: brokerTestPerson})
		return err
	})
	token := rig.token(nil)
	path := "/api/v1/projects/" + specResultsProject + "/results"
	chained, ran, read := throughChain(t, rig.served, reads, "POST /api/v1/projects/{key}/results",
		rig.caller.presenting(t, http.MethodPost, path, token, passOf(probeCheck)))
	if ran != 1 || read != 0 {
		t.Errorf("POST %s by the results token: its chain answered %d %s, ran the handler %d times and read the caller's projects %d times, want the handler once and no read",
			path, chained.Code, strings.TrimSpace(chained.Body.String()), ran, read)
	}
	stored201(t, rig.post(t, specResultsProject, token, passOf(probeCheck)))
}

// TestAJobsTokenNamingAPrivateProjectWritesItsDocumentByIDAndItsIssue: a job's token whose entry
// names the private project writes that project's document by its id and its issue. The token
// names no person, and a credential of no person has no person's limit (access.Resolve, R3): the
// project check's read of what its caller reads, on the write that names the document by its id,
// finds the project its list names, and the issue's PATCH, which names no document, is decided by
// its list alone. Both are taken.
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

// TestARequestCarriesTheProjectsOfOneCaller: withRequestViewer answers a context that already
// carries the projects of the caller it is given as it stands, so a second layer reads the first
// one's read - the control, with the same person's browser credential copied to another value -
// and refuses another caller: the context it answers reads no projects for that caller, the
// first caller's least of all, and the read fails (errViewerCallerMismatch), which a route answers
// 500.
func TestARequestCarriesTheProjectsOfOneCaller(t *testing.T) {
	t.Parallel()
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	alice := model.BrowserActor(brokerTestPerson)
	carried := withRequestViewer(context.Background(), alice)
	copied, credential := alice, *alice.Credential
	copied.Credential = &credential
	if again := withRequestViewer(carried, copied); again != carried {
		t.Error("the same caller's second call answered another context, want the one that carries its projects")
	}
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
