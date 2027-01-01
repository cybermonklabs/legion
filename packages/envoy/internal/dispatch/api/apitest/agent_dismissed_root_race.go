//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func StartOwnAgentReply(t *testing.T, handler http.Handler, parent string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	return StartOwnAgentReplyOn(t, handler, parent, "")
}

func StartOwnAgentReplyOn(t *testing.T, handler http.Handler, parent, block string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	input := map[string]any{"body": "Thanks, that settles it.", "delivery": "btw", "in_reply_to": parent}
	if block != "" {
		input["in_reply_to_block"] = block
	}
	request := NewDispatchRequest(t, http.MethodPost, "/api/v1/agents/s1/messages", input, "alice")
	request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request.WithContext(t.Context()))
		answered <- response
	}()
	return answered
}
