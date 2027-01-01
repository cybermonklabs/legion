//go:build testhooks

package apitest

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type OwnWrite struct {
	Person string
	RootID string
	At     time.Time
	Agent  bool
}

type OwnDismissRow struct {
	Name       string
	Site       string
	Route      string
	Dismisses  bool
	ClosesNone bool
	Keeps      bool
	Drive      func(t *testing.T) OwnWrite
	Reason     string
}

const (
	AnswerSite         = "usecases/asking/endings.go#Answer asks.NowAnswered"
	SettleSite         = "asks/settle.go#Queue set asks.answer"
	ReviewSite         = "usecases/asking/endings.go#AnswerRequest asks.NowAnswered"
	CommentSite        = "api/core/conversationkit/comment_create.go#WriteComment QueueCommentRow"
	QueueCommentSite   = "api/core/conversationkit/comment_create.go#QueueCommentRow insert comments"
	SystemCommentSite  = "api/core/conversationkit/comment_create.go#QueuePreparedIssueComment QueueCommentRow"
	SessionCommentSite = "api/conversations/comment_delivery.go#answerCommentDelivery insert comments"
	MessageSite        = "api/core/conversationkit/messages.go#PrepareStoredMessage insert messages"
	IssueMessageSite   = "api/conversations/messages.go#postIssueMessage CreateStoredMessage"
	AgentMessageSite   = "api/conversations/messages.go#sendAgentMessage CreateStoredMessage"
	SystemMessageSite  = "api/conversations/system_message.go#PostSystemMessage CreateStoredMessage"
	SessionMessageSite = "api/conversations/message_delivery.go#insertSessionReply insert messages"
	BroadcastSite      = "api/conversations/broadcasts.go#WriteBroadcast insert messages"
)

type ReplySeed int

const (
	SeededByBob ReplySeed = iota
	SeededBySession
)

func RequireOwnWriteStatus(t *testing.T, response *httptest.ResponseRecorder, status int) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("write: status=%d body=%s, want %d", response.Code, response.Body.String(), status)
	}
}

func OwnDismissComment(t *testing.T, handler http.Handler, path string, body map[string]any, login string) model.Comment {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, path, body, login)
	RequireOwnWriteStatus(t, response, http.StatusCreated)
	return DecodeBody[model.Comment](t, response)
}

func OwnDismissMessage(t *testing.T, handler http.Handler, path string, body map[string]any, login string) model.Message {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, path, body, login)
	RequireOwnWriteStatus(t, response, http.StatusCreated)
	return DecodeBody[model.Message](t, response)
}

func OwnDismissAgentReplyAt(t *testing.T, handler http.Handler, path, inReplyTo, body, token string) model.Message {
	t.Helper()
	input := map[string]any{"body": body, "delivery": "btw", "in_reply_to": inReplyTo}
	var response *httptest.ResponseRecorder
	if token == "" {
		response = KeyedRequest(t, handler, http.MethodPost, path, input, "alice", uuid.NewString())
	} else {
		data, err := json.Marshal(input)
		if err != nil {
			t.Fatalf("encode the reply: %v", err)
		}
		request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(data))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		response = httptest.NewRecorder()
		handler.ServeHTTP(response, request)
	}
	RequireOwnWriteStatus(t, response, http.StatusCreated)
	return DecodeBody[model.Message](t, response)
}

func ProjectedDismissal(t *testing.T, database *store.Store, written OwnWrite) *time.Time {
	t.Helper()
	if written.Agent {
		return AgentThreadDismissal(t, database, written.Person, written.RootID)
	}
	var at *time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		select max(dismissed_at) from user_threads where login = $1 and thread_id = $2::uuid
	`, written.Person, written.RootID).Scan(&at); err != nil {
		t.Fatalf("read %s's dismissal of %s: %v", written.Person, written.RootID, err)
	}
	return at
}
