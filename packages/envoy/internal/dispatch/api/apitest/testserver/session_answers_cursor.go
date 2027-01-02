//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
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

// SettleAnswers moves each publish of the last minute a minute back, past the wait of an answers
// cursor for a late row of a person's event (sessionanswers.PositionAt).
func (f *AnswersFixture) SettleAnswers(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, f.Database, "move the last minute's publishes a minute back", `
		update event_delivery_state set published_at = published_at - interval '1 minute' where published_at > now() - interval '1 minute'
	`)
}
