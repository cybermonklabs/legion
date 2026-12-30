//go:build testhooks

package apitest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func CreateReferenceAPIProject(t *testing.T, handler http.Handler, key string) {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": key, "name": key + " project",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create project %q: status=%d body=%s", key, response.Code, response.Body.String())
	}
}

func CreateReferenceAPIIssue(t *testing.T, handler http.Handler, project string) model.Issue {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": project, "title": "Reference issue",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create reference issue: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[model.Issue](t, response)
}

func CreateReferenceAPIComment(t *testing.T, handler http.Handler, issueKey, body string) model.Comment {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", map[string]string{
		"body": body,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create reference comment: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[model.Comment](t, response)
}

func CreateReferenceAPIAsk(t *testing.T, handler http.Handler, issueKey, question string) model.Ask {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/asks", map[string]any{
		"question": question, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create reference ask: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[model.Ask](t, response)
}

func IssueReferencesRequest(t *testing.T, handler http.Handler, issueKey, etag string) *httptest.ResponseRecorder {
	t.Helper()
	return IssueReferencesQueryRequest(t, handler, issueKey, "", etag)
}

func IssueReferencesQueryRequest(t *testing.T, handler http.Handler, issueKey, query, etag string) *httptest.ResponseRecorder {
	t.Helper()
	target := "/api/v1/issues/" + issueKey + "/references"
	if query != "" {
		target += "?" + query
	}
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	if etag != "" {
		request.Header.Set("If-None-Match", etag)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

type ReadOfTheTest struct{}

func StartRead(t *testing.T, handler http.Handler, target string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := NewDispatchRequest(t, http.MethodGet, target, nil, "alice").WithContext(context.WithValue(testwait.Context(t), ReadOfTheTest{}, true))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	return answered
}

func GraphRequest(t *testing.T, handler http.Handler, query url.Values) *httptest.ResponseRecorder {
	t.Helper()
	return DispatchRequest(t, handler, http.MethodGet, "/api/v1/references?"+query.Encode(), nil, "alice")
}

func GraphEdges(t *testing.T, handler http.Handler, query url.Values) model.GraphReferences {
	t.Helper()
	response := GraphRequest(t, handler, query)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/references?%s: status=%d body=%s", query.Encode(), response.Code, response.Body.String())
	}
	return DecodeBody[model.GraphReferences](t, response)
}

func WholeSinceRead(
	t *testing.T,
	what string,
	handler http.Handler,
	read func(http.Handler) model.GraphReferences,
	holds func(model.GraphReferences) bool,
) model.GraphReferences {
	t.Helper()
	answer := read(UnderTheSharedWait(t, what, handler))
	if !holds(answer) {
		t.Fatalf("%s answered %s: the read waited for a horizon past every event before it, so that is every edge it owes",
			what, showEdges(answer))
	}
	return answer
}

func UnderTheSharedWait(t *testing.T, what string, handler http.Handler) http.Handler {
	ctx := testwait.Context(t)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(ctx))
		if ctx.Err() != nil {
			t.Errorf("%s: the read still waited for the horizon at the shared wait's give-up (%v)", what, ctx.Err())
		}
	})
}

func CutHorizonRead(t *testing.T, fake *clocktest.Fake, handler http.Handler, target, what string) *httptest.ResponseRecorder {
	t.Helper()
	due := fake.Now().Add(core.ReferencesSinceWaitForTest)
	answered := StartRead(t, handler, target)
	answeredEarly := func() {
		select {
		case early := <-answered:
			t.Fatalf("%s answered (status=%d body=%s) before the server's clock reached the end of its wait for the horizon, %s: it did not wait for the horizon",
				what, early.Code, early.Body.String(), due)
		default:
		}
	}
	testwait.Until(t, fmt.Sprintf("%s to arm its wait for the horizon on the server's clock, due at %s", what, due), func() ([]time.Time, bool) {
		answeredEarly()
		armed := fake.Armed()
		return armed, slices.ContainsFunc(armed, due.Equal)
	})
	answeredEarly()
	fake.Set(due)
	response := testwait.Receive(t, what+", once the server's clock reached the end of its wait for the horizon", answered)
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
	return response
}

func RequireLateEventOnceInOrder(
	t *testing.T, fake *clocktest.Fake, handler http.Handler, low, high int64, commitLow func(),
	target func(after int64) string, positions func(*httptest.ResponseRecorder) []int64,
) {
	t.Helper()
	after := low - 1
	what := fmt.Sprintf("GET %s while event %d is open", target(after), low)
	if held := positions(CutHorizonRead(t, fake, handler, target(after), what)); len(held) != 0 {
		t.Fatalf("%s answered events %v, want none, not even the committed %d: a reader that moved past it would never be answered %d", what, held, high, low)
	}

	commitLow()
	for _, want := range [][]int64{{low}, {high}, nil} {
		what := fmt.Sprintf("GET %s once event %d has committed", target(after), low)
		response := DispatchRequest(t, UnderTheSharedWait(t, what, handler), http.MethodGet, target(after), nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		got := positions(response)
		if !slices.Equal(got, want) {
			t.Fatalf("%s answered events %v, want %v", what, got, want)
		}
		if len(got) > 0 {
			after = got[len(got)-1]
		}
	}
}

func AwaitHorizonRead[T any](t *testing.T, database *store.Store, what string, read func() T, holds func(T) bool, show func(T) string) T {
	t.Helper()
	var answer T
	testwait.Until(t, "the whole answer of "+what, func() (horizonReadReading, bool) {
		answer = read()
		return horizonReadReading{t: t, database: database, answer: show(answer)}, holds(answer)
	})
	return answer
}

type horizonReadReading struct {
	t        *testing.T
	database *store.Store
	answer   string
}

func (r horizonReadReading) String() string {
	return "the last read answered " + r.answer + "; " + oldestEventWriter(r.t, r.database)
}

func oldestEventWriter(t *testing.T, database *store.Store) string {
	var kind, state, application, name, query string
	var pid int32
	var stood *float64
	err := database.Pool.QueryRow(t.Context(), `select kind, pid, state, application_name, database, query, extract(epoch from clock_timestamp() - started)::float8 from (`+
		events.StallHolderSQL+`) holder`).Scan(&kind, &pid, &state, &application, &name, &query, &stood)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "no event write of the server's database is open now"
	case err != nil:
		return fmt.Sprintf("the read of the server's database's oldest event writer failed: %v", err)
	}
	held := "an unknown time"
	if stood != nil {
		held = (time.Duration(*stood * float64(time.Second))).Round(time.Millisecond).String()
	}
	return fmt.Sprintf("the oldest event writer of database %s, which holds the horizon back, is a %s, pid %d, application_name %q, state %s, whose transaction has stood %s: %q",
		name, kind, pid, application, state, held, query)
}

func showEdges(read model.GraphReferences) string { return fmt.Sprintf("%#v", read.Edges) }

type DirectReadCaller struct {
	Name    string
	Request func(path string) *http.Request
}

func ReadDirectAs(handler http.Handler, caller DirectReadCaller, path string, trees bool) *httptest.ResponseRecorder {
	request := caller.Request(path)
	if trees {
		request.Header.Set("Dispatch-Trees", "1")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func BearerCaller(name, token, session string) DirectReadCaller {
	return DirectReadCaller{name, func(path string) *http.Request {
		if session != "" {
			separator := "?"
			if strings.Contains(path, "?") {
				separator = "&"
			}
			path += separator + "session=" + session
		}
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Authorization", "Bearer "+token)
		return request
	}}
}

func PersonCaller(name, login string) DirectReadCaller {
	return DirectReadCaller{name, func(path string) *http.Request {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("X-Dispatch-User", login)
		return request
	}}
}
