//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func PostInterrupt(t *testing.T, handler http.Handler, turnID string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1"+apitest.InterruptTestPath, conversations.AgentInterruptInputForTest{TurnID: turnID}, "alice")
}

func SendWithdrawalMessage(t *testing.T, handler http.Handler, issue, session string) model.Message {
	t.Helper()
	path := "/api/v1/agents/" + session + "/messages"
	body := map[string]string{"body": "Do not log these message words", "delivery": "steer"}
	if issue != "" {
		path = "/api/v1/issues/" + issue + "/messages"
		body["target"] = "session:" + session
	}
	response := apitest.DispatchRequest(t, handler, http.MethodPost, path, body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("seed targeted message: %d %s", response.Code, response.Body)
	}
	message := apitest.DecodeBody[model.Message](t, response)
	if len(message.Deliveries) != 1 {
		t.Fatalf("seed targeted message: want one attempt, got %+v", message.Deliveries)
	}
	if message.Deliveries[0].State == model.DeliveryStatePending {
		message.Deliveries[0] = SettledMessageDelivery(t, databaseServing(t, handler), message.ID, 1)
	}
	if message.Deliveries[0].SessionID != session {
		t.Fatalf("seed targeted message: want one attempt to %s, got %+v", session, message.Deliveries)
	}
	return message
}
