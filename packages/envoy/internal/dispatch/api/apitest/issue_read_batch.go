//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type FullIssueRead struct {
	Key     string
	OpenAsk string
}

func CreateIssueAsk(t *testing.T, handler http.Handler, key, question string) string {
	t.Helper()
	response := SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
		"question": question,
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
		"actor":    SessionActor(),
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue ask %q: status=%d body=%s", question, response.Code, response.Body.String())
	}
	return DecodeBody[model.Ask](t, response).ID
}

type CountedRead struct{}

func CountedGet(t *testing.T, handler http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.WithValue(context.Background(), CountedRead{}, true)
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func IsViewerResolve(statement string) bool {
	return statement == access.VisibleProjectsSQL
}

// WithoutViewerResolve is WithoutViewerResolves for a request whose sight gate alone resolves the caller's viewer.
func WithoutViewerResolve(t *testing.T, statements []string) []string {
	t.Helper()
	return WithoutViewerResolves(t, statements, 1)
}

// WithoutViewerResolves is statements without the reads that resolve the caller's viewer, which have to be want: the sight
// gate's, and one in each snapshot whose rows the request lists.
func WithoutViewerResolves(t *testing.T, statements []string, want int) []string {
	t.Helper()
	resolves := 0
	for _, statement := range statements {
		if IsViewerResolve(statement) {
			resolves++
		}
	}
	if resolves != want {
		t.Fatalf("the request resolved its caller's viewer %d times, want %d:\n%s",
			resolves, want, strings.Join(RoundTripLines(statements), "\n"))
	}
	return slices.DeleteFunc(slices.Clone(statements), IsViewerResolve)
}
