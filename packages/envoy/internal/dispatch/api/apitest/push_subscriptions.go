//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

const (
	PushSubscriptionsPath = "/api/v2/me/push-subscriptions"
	PushTestPublicKey     = "BGsX0fLhLEJH-Lzm5WOkQPJ3A32BLeszoPShOUXYmMKWT-NC4v4af5uO5-tKfA-eFivOM1drMV7Oy7ZAaDe_UfU"
	PushTestEndpoint      = "https://fcm.googleapis.com/push/device"
	PushTestEndpointID    = "o0uE4eG8czKPNNXIEtalb0tbLRy0-kA2voU1i2qon1A"
)

func PushTestBody(endpoint, label string) map[string]any {
	return map[string]any{
		"endpoint":     endpoint,
		"keys":         map[string]string{"p256dh": PushTestPublicKey, "auth": "AAECAwQFBgcICQoLDA0ODw"},
		"device_label": label,
	}
}

func PushTestRequest(t *testing.T, handler http.Handler, method, path, login, origin string, body any) *httptest.ResponseRecorder {
	t.Helper()
	request := NewDispatchRequest(t, method, path, body, login)
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func RequirePushAnswer(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("push response = %d %s, want %d %s", response.Code, response.Body.String(), status, code)
	}
	if code != "" && DecodeBody[RefusalAnswer](t, response).Code != code {
		t.Fatalf("push response = %s, want refusal %s", response.Body.String(), code)
	}
}
