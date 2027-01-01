//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

type ConditionalQuestionMapServer struct {
	Handler  http.Handler
	Database *store.Store
	Served   *api.ServerForTest
	sent     *storetest.SentStatements
}

func NewConditionalQuestionMapServer(t *testing.T, opts TestServerOptions) ConditionalQuestionMapServer {
	t.Helper()
	database := opts.Store
	if database == nil {
		database = storetest.Open(t)
	}
	sent := &storetest.SentStatements{}
	recorded := storetest.SentStore(t, database, sent)
	traced := &store.Store{Pool: storetest.Traced(t, recorded.Pool, &apitest.QuestionMapTracer{}, nil)}
	opts.Store = traced
	if opts.Identity == nil {
		opts.Identity = apitest.HeaderIdentity(database)
	}
	handler, _, _, served := NewRegisteredTestServer(t, opts)
	return ConditionalQuestionMapServer{
		Handler:  handler,
		Database: database,
		Served:   served,
		sent:     sent,
	}
}

func (s ConditionalQuestionMapServer) Poll(t *testing.T, login, kind, id string, ifNoneMatch ...string) (*httptest.ResponseRecorder, []storetest.SentStatement) {
	t.Helper()
	return s.PollPath(t, login, "/api/v1/references/questions?kind="+url.QueryEscape(kind)+"&id="+url.QueryEscape(id), ifNoneMatch...)
}

func (s ConditionalQuestionMapServer) PollPath(t *testing.T, login, target string, ifNoneMatch ...string) (*httptest.ResponseRecorder, []storetest.SentStatement) {
	t.Helper()
	before := len(s.sent.Statements())
	rec, read := apitest.CountedMapRequest(context.Background(), s.Handler, login, target, ifNoneMatch...)
	var statements []storetest.SentStatement
	for _, statement := range apitest.RanStatements(t, s.sent, before, read) {
		if !apitest.TransactionControl(statement.SQL) {
			statements = append(statements, statement)
		}
	}
	return rec, statements
}

func (s ConditionalQuestionMapServer) PollAsAgent(t *testing.T, kind, id string, ifNoneMatch ...string) *httptest.ResponseRecorder {
	t.Helper()
	target := "/api/v1/references/questions?kind=" + url.QueryEscape(kind) + "&id=" + url.QueryEscape(id)
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Header.Set("Authorization", "Bearer agent-token")
	for _, value := range ifNoneMatch {
		req.Header.Add("If-None-Match", value)
	}
	rec := httptest.NewRecorder()
	s.Handler.ServeHTTP(rec, req)
	return rec
}

func QmCreateIssue(t *testing.T, handler http.Handler, db *store.Store, project, title, spec string) struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
} {
	t.Helper()
	projRes := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": project, "name": project + " project",
	}, "alice")
	if projRes.Code != http.StatusCreated && projRes.Code != http.StatusConflict {
		t.Fatalf("create project %s: status=%d body=%s", project, projRes.Code, projRes.Body.String())
	}
	issRes := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "spec": spec, "force": true,
	}, "alice")
	if issRes.Code != http.StatusCreated {
		t.Fatalf("create issue in %s: status=%d body=%s", project, issRes.Code, issRes.Body.String())
	}
	issue := apitest.DecodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, issRes)
	AwaitSettled(t, db, issue.PrimaryArtifactID)
	return issue
}
