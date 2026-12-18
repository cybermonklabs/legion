//go:build natslive

package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/logging"
)

// edgeConfirmRequest builds a request an edge listener admitted for outside, held to projects
// (withEdgeHold, withBrokerCaller), under ctx. A cancelled ctx fails only the leader read
// the confirmation (edgeScope.showsConfirmed) makes: every cache read the routes make before it (session.SessionRegistry.Lookup)
// ignores the context, so the session still reads as present and only its stored-record confirmation
// does not answer.
func edgeConfirmRequest(ctx context.Context, outside string, projects []string, method, path, body string) *http.Request {
	caller := ciphertoken.Caller{Session: outside, Person: "outside@example.com", ProjectScope: ciphertoken.ProjectScopeNamed, Projects: projects}
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	return httptest.NewRequest(method, path, reader).WithContext(withEdgeHold(withBrokerCaller(ctx, caller), logging.New("test")))
}
