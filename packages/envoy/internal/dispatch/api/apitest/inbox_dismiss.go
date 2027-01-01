//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func PostInboxDismiss(t *testing.T, handler http.Handler, login string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return DispatchRequest(t, handler, http.MethodPost, "/api/v1/me/inbox/dismiss", body, login)
}

func DismissedBy(t *testing.T, response *httptest.ResponseRecorder) int {
	t.Helper()
	return DecodeBody[struct {
		Dismissed int `json:"dismissed"`
	}](t, response).Dismissed
}

const SeenReplyVersions = `
	select t.thread_id::text, t.version from user_threads t
	where t.login = $1 and t.thread_id = any($2::uuid[])`

var SeenAgentDrawn = inboxsql.MyAgentMarks + `
	roots as (select $3::uuid as root_id)
	select agent.reply_id::text, agent.unread_reply_ids` + inboxsql.MyAgentRootsWithFacts("")

func RestoreRows(t *testing.T, handler http.Handler, login string, rows ...string) int {
	t.Helper()
	response := PostInboxDismiss(t, handler, login, map[string]any{"threads": rows, "restore": true})
	if response.Code != http.StatusOK {
		t.Fatalf("restore %v: status=%d body=%s", rows, response.Code, response.Body.String())
	}
	return DismissedBy(t, response)
}

func DismissThrough(t *testing.T, handler http.Handler, login string, at time.Time, narrowing map[string]any) int {
	t.Helper()
	body := map[string]any{"dismiss_through": at.UTC().Format(time.RFC3339Nano)}
	for name, value := range narrowing {
		body[name] = value
	}
	response := PostInboxDismiss(t, handler, login, body)
	if response.Code != http.StatusOK {
		t.Fatalf("dismiss through %#v: status=%d body=%s", body, response.Code, response.Body.String())
	}
	return DismissedBy(t, response)
}

func ThreadsInState(t *testing.T, handler http.Handler, login, state string) []string {
	t.Helper()
	page := GetMyReplies(t, handler, login, "?kind=reply,agent&state="+state)
	threads := []string{}
	for _, row := range page.Rows {
		threads = append(threads, row.ThreadID)
	}
	slices.Sort(threads)
	return threads
}

func ThreadDismissal(t *testing.T, database *store.Store, login, threadID string) *time.Time {
	t.Helper()
	var at *time.Time
	if err := database.Pool.QueryRow(context.Background(), `
		select dismissed_at from user_threads where login = $1 and thread_id = $2
	`, login, threadID).Scan(&at); err != nil {
		t.Fatalf("read %s's dismissal of %s: %v", login, threadID, err)
	}
	return at
}

type threadRowState struct {
	Version   int64
	LastReply string
	RepliedAt time.Time
}

func ThreadRowWrites(t *testing.T, database *store.Store, login, threadID string) threadRowState {
	t.Helper()
	row := threadRowState{}
	if err := database.Pool.QueryRow(context.Background(), `
		select version, coalesce(last_reply_id::text, ''), coalesce(replied_at, '-infinity'::timestamptz)
		from user_threads where login = $1 and thread_id = $2
	`, login, threadID).Scan(&row.Version, &row.LastReply, &row.RepliedAt); err != nil {
		t.Fatalf("read %s's row for %s: %v", login, threadID, err)
	}
	return row
}

func InboxDismissalEventsWritten(t *testing.T, response *httptest.ResponseRecorder, count int) []int64 {
	t.Helper()
	receipt := DecodeBody[struct {
		Recipients model.WriteRecipients `json:"write_recipients"`
	}](t, response)
	if len(receipt.Recipients.EventIDs) != count {
		t.Fatalf("dismissal receipt = %v, want %d events", receipt.Recipients.EventIDs, count)
	}
	return receipt.Recipients.EventIDs
}

type InboxDismissalStamp struct {
	EventID int64           `json:"event_id"`
	Act     *model.ActorAct `json:"act"`
}

func InboxDismissalHistory(t *testing.T, handler http.Handler, login string) map[string]*InboxDismissalStamp {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/replies?kind=reply,agent&state=dismissed", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s's dismissed history: status=%d body=%s", login, response.Code, response.Body.String())
	}
	page := DecodeBody[struct {
		Rows []struct {
			ThreadID  string               `json:"thread_id"`
			Dismissal *InboxDismissalStamp `json:"dismissal"`
		} `json:"rows"`
	}](t, response)
	rows := make(map[string]*InboxDismissalStamp, len(page.Rows))
	for _, row := range page.Rows {
		rows[row.ThreadID] = row.Dismissal
	}
	return rows
}
