//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func GetMyReplies(t *testing.T, handler http.Handler, login, query string) displaymodel.MyRepliesResponse {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/replies"+query, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("list my replies%s: status=%d body=%s", query, response.Code, response.Body.String())
	}
	return DecodeBody[displaymodel.MyRepliesResponse](t, response)
}

func ReplyRow(t *testing.T, page displaymodel.MyRepliesResponse, threadID string) displaymodel.MyReplyRow {
	t.Helper()
	for _, row := range page.Rows {
		if row.ThreadID == threadID {
			return row
		}
	}
	t.Fatalf("thread %s is not on the page: %#v", threadID, page.Rows)
	return displaymodel.MyReplyRow{}
}

func ListsThread(page displaymodel.MyRepliesResponse, threadID string) bool {
	for _, row := range page.Rows {
		if row.ThreadID == threadID {
			return true
		}
	}
	return false
}

func SessionComment(t *testing.T, handler http.Handler, path string, input map[string]any) model.Comment {
	t.Helper()
	input["actor"] = SessionActor()
	response := SessionRequest(t, handler, http.MethodPost, path, input)
	if response.Code != http.StatusCreated {
		t.Fatalf("session comment on %s: status=%d body=%s", path, response.Code, response.Body.String())
	}
	return DecodeBody[model.Comment](t, response)
}

func MarkThreadRead(t *testing.T, handler http.Handler, login, threadID string, through time.Time) *httptest.ResponseRecorder {
	t.Helper()
	return DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/threads/"+threadID+"/read", map[string]string{
		"read_through": through.UTC().Format(time.RFC3339Nano),
	}, login)
}

func CountEvents(t *testing.T, database *store.Store, eventType string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from events where type = $1`, eventType).Scan(&count); err != nil {
		t.Fatalf("count %s events: %v", eventType, err)
	}
	return count
}

const RaceRounds = 50

func Race(t *testing.T, round int, first, second func() *httptest.ResponseRecorder) (*httptest.ResponseRecorder, *httptest.ResponseRecorder) {
	t.Helper()
	start := make(chan struct{})
	var wg sync.WaitGroup
	var a, b *httptest.ResponseRecorder
	wg.Add(2)
	go func() { defer wg.Done(); <-start; a = first() }()
	go func() { defer wg.Done(); <-start; b = second() }()
	close(start)
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	testwait.Receive(t, fmt.Sprintf("round %d: both writes to finish", round), done)
	return a, b
}

func ReadThrough(t *testing.T, database *store.Store, threadID string) (time.Time, *time.Time) {
	t.Helper()
	var through time.Time
	var replied *time.Time
	if err := database.Pool.QueryRow(context.Background(), `
		select read_through, replied_at from user_threads where login = 'alice' and thread_id = $1
	`, threadID).Scan(&through, &replied); err != nil {
		t.Fatalf("read alice's row: %v", err)
	}
	return through, replied
}

func ThreadLoginsOf(t *testing.T, database *store.Store, eventType, id string) ([]string, bool) {
	t.Helper()
	var raw []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select payload->'thread_logins' from events where type = $1 and payload->>'id' = $2 order by id desc limit 1
	`, eventType, id).Scan(&raw); err != nil {
		t.Fatalf("read the %s event of %s: %v", eventType, id, err)
	}
	if raw == nil {
		return nil, false
	}
	logins := []string{}
	if err := json.Unmarshal(raw, &logins); err != nil {
		t.Fatalf("decode the %s event's thread_logins %s: %v", eventType, raw, err)
	}
	return logins, true
}

func RequireThreadLogins(t *testing.T, database *store.Store, eventType, id string, want ...string) {
	t.Helper()
	if want == nil {
		want = []string{}
	}
	logins, carried := ThreadLoginsOf(t, database, eventType, id)
	if !carried || !slices.Equal(logins, want) {
		t.Fatalf("%s of %s thread_logins = %#v (carried %v), want %#v", eventType, id, logins, carried, want)
	}
}
