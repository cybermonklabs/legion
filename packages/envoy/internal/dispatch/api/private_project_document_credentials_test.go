// private_project_document_credentials_test.go holds an agent credential's reads of a private
// project's documents to what its own credential reads (access.Resolve), and holds a request to one
// read of what its caller reads (withRequestViewer). The rig, the callers and the route helpers are
// private_project_documents_test.go's.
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
func (rig *privateDocumentRig) presenting(t *testing.T, token string) func(*http.Request) {
	return func(r *http.Request) {
		signed := rig.caller.caller.Signed(t, r.Method, testServerURL+r.URL.RequestURI(), token)
		r.RemoteAddr = brokerTestAddress
		r.Header.Set("Authorization", signed.Header.Get("Authorization"))
		r.Header.Set("DPoP", signed.Header.Get("DPoP"))
	}
}

// namingTokenOf is a broker token of the rig's caller that names the private project and acts for
// person: the answer of a live token of the project scope named, whose list is that one project.
func (rig *privateDocumentRig) namingTokenOf(person string) string {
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
