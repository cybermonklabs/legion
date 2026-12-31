//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

func (f *AnswersFixture) NewestEvent(t *testing.T) (int64, time.Time) {
	t.Helper()
	var id int64
	var createdAt time.Time
	if err := f.Database.Pool.QueryRow(context.Background(), `
		select id, created_at from events order by id desc limit 1
	`).Scan(&id, &createdAt); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	return id, createdAt
}

func (f *AnswersFixture) AnswersRead(t *testing.T, session, query string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v1/agents/"+session+"/answers"+query, nil, "alice")
}

func (f *AnswersFixture) ChangesAfter(t *testing.T, session, cursor string) displaymodel.SessionAnswersChanges {
	t.Helper()
	response := f.AnswersRead(t, session, "?after="+url.QueryEscape(cursor))
	if response.Code != http.StatusOK {
		t.Fatalf("read %s answers after %s: status=%d body=%s", session, cursor, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[displaymodel.SessionAnswersChanges](t, response)
}
