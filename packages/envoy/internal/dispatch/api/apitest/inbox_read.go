//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func PostInboxRead(t *testing.T, handler http.Handler, login string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return DispatchRequest(t, handler, http.MethodPost, "/api/v1/me/inbox/read", body, login)
}

func MarkedBy(t *testing.T, response *httptest.ResponseRecorder) int {
	t.Helper()
	return DecodeBody[struct {
		Marked int `json:"marked"`
	}](t, response).Marked
}

func MarkedThrough(t *testing.T, handler http.Handler, login string, at time.Time, narrowing map[string]any) int {
	t.Helper()
	body := map[string]any{"read_through": at.UTC().Format(time.RFC3339Nano)}
	for name, value := range narrowing {
		body[name] = value
	}
	response := PostInboxRead(t, handler, login, body)
	if response.Code != http.StatusOK {
		t.Fatalf("mark all read %#v: status=%d body=%s", body, response.Code, response.Body.String())
	}
	return MarkedBy(t, response)
}

func ThreadMark(t *testing.T, database *store.Store, login, threadID string) (time.Time, bool) {
	t.Helper()
	var through time.Time
	var unread bool
	if err := database.Pool.QueryRow(context.Background(), `
		select read_through, unread from user_threads where login = $1 and thread_id = $2
	`, login, threadID).Scan(&through, &unread); err != nil {
		t.Fatalf("read %s's row on %s: %v", login, threadID, err)
	}
	return through, unread
}

type InboxReadSeed struct {
	Handler                        http.Handler
	Database                       *store.Store
	First, Second, Other, Document string
	FirstIssue, SecondIssue        string
	Agent, AgentReply              string
	Cutoff                         time.Time
}

func SeedUnreadThread(t *testing.T, handler http.Handler, path, body string) string {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, path, map[string]any{"body": body}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("seed %s on %s: status=%d body=%s", body, path, response.Code, response.Body.String())
	}
	root := DecodeBody[model.Comment](t, response)
	SessionComment(t, handler, path, map[string]any{"body": "Yes.", "reply_to": root.ID})
	return root.ID
}

func SeedUnreadIssueThread(t *testing.T, handler http.Handler, issueKey, body string) string {
	t.Helper()
	return SeedUnreadThread(t, handler, "/api/v1/issues/"+issueKey+"/comments", body)
}

func UnreadThreads(t *testing.T, handler http.Handler, login string) []string {
	t.Helper()
	page := GetMyReplies(t, handler, login, "?kind=reply,agent")
	threads := []string{}
	for _, row := range page.Rows {
		threads = append(threads, row.ThreadID)
	}
	slices.Sort(threads)
	return threads
}

type GateHold struct {
	Tx    pgx.Tx
	ended *sync.Once
}

func (hold GateHold) Release() {
	hold.ended.Do(func() { _ = hold.Tx.Rollback(context.Background()) })
}

func (hold GateHold) Commit(t *testing.T) {
	t.Helper()
	hold.ended.Do(func() {
		if err := hold.Tx.Commit(context.Background()); err != nil {
			t.Errorf("commit the transaction this test held: %v", err)
		}
	})
}

func BeginGateHold(t *testing.T, database *store.Store, what string) GateHold {
	t.Helper()
	held, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the transaction holding %s: %v", what, err)
	}
	hold := GateHold{Tx: held, ended: &sync.Once{}}
	testcleanup.Add(t, hold.Release)
	return hold
}

func HoldGateRow(t *testing.T, database *store.Store, what, statement string, args ...any) GateHold {
	t.Helper()
	hold := BeginGateHold(t, database, what)
	if _, err := hold.Tx.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("hold %s: %v", what, err)
	}
	return hold
}

func HoldGateThread(t *testing.T, database *store.Store, gate string) GateHold {
	t.Helper()
	return HoldGateRow(t, database, "the gate thread's row", `
		select 1 from user_threads where login = 'alice' and thread_id = $1 for no key update
	`, gate)
}
