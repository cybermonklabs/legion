//go:build natslive && testhooks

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

func edgeConfirmRequest(ctx context.Context, outside string, projects []string, method, path, body string) *http.Request {
	caller := ciphertoken.Caller{Session: outside, Person: "outside@example.com", ProjectScope: ciphertoken.ProjectScopeNamed, Projects: projects}
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	return httptest.NewRequest(method, path, reader).WithContext(withEdgeHold(withBrokerCaller(ctx, caller), logging.New("test")))
}
