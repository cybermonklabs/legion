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
