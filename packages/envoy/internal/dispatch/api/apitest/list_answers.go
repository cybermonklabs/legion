//go:build testhooks

package apitest

import (
	"cmp"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type ListReadOptions struct {
	Login   string
	Trees   bool
	Gzip    bool
	Etag    string
	Counted bool
	Timed   bool
}

func ListRead(t *testing.T, handler http.Handler, target string, options ListReadOptions) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.Background()
	if options.Counted {
		ctx = context.WithValue(ctx, CountedRead{}, true)
	}
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", cmp.Or(options.Login, "alice"))
	if options.Trees {
		request.Header.Set(texttrees.Header, "1")
	}
	if options.Gzip {
		request.Header.Set("Accept-Encoding", "gzip")
	}
	if options.Etag != "" {
		request.Header.Set("If-None-Match", options.Etag)
	}
	if options.Timed {
		request.Header.Set(contracts.DispatchTimingHeader, "1")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func ListETagOf(t *testing.T, response *httptest.ResponseRecorder, what string) string {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s, want 200", what, response.Code, response.Body.String())
	}
	if response.Body.Len() == 0 {
		t.Fatalf("%s carries no body", what)
	}
	etag := response.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("%s carries no ETag", what)
	}
	return etag
}

func RequireNotModified(t *testing.T, response *httptest.ResponseRecorder, etag, what string) {
	t.Helper()
	if response.Code != http.StatusNotModified {
		t.Fatalf("%s: status=%d body=%s, want 304", what, response.Code, response.Body.String())
	}
	if got := response.Header().Get("ETag"); got != etag {
		t.Errorf("%s: ETag = %q, want the %s it was asked with", what, got, etag)
	}
	if response.Body.Len() != 0 {
		t.Errorf("%s carries %d bytes of body, want none", what, response.Body.Len())
	}
}

func RequireListVary(t *testing.T, response *httptest.ResponseRecorder, what string) {
	t.Helper()
	named := map[string]bool{}
	for _, line := range response.Header().Values("Vary") {
		for _, field := range strings.Split(line, ",") {
			named[http.CanonicalHeaderKey(strings.TrimSpace(field))] = true
		}
	}
	for _, want := range []string{texttrees.Header, "Accept-Encoding"} {
		if !named[http.CanonicalHeaderKey(want)] {
			t.Errorf("%s: Vary = %q, want %s named in it", what, response.Header().Values("Vary"), want)
		}
	}
}

func ListTargets(t *testing.T, handler http.Handler, project string, comments int) (key, commentList, activityFeed string) {
	t.Helper()
	key = IssueWithComments(t, handler, project, comments)
	return key, "/api/v1/issues/" + key + "/comments", "/api/v1/issues/" + key + "/events"
}

func IssueLastSeq(t *testing.T, database *store.Store, key string) int {
	t.Helper()
	var lastSeq int
	if err := database.Pool.QueryRow(context.Background(),
		`select last_seq from issues where key = $1`, key).Scan(&lastSeq); err != nil {
		t.Fatalf("read %s's event sequence: %v", key, err)
	}
	return lastSeq
}
