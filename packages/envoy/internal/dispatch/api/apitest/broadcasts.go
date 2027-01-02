//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func PostBroadcast(t *testing.T, handler http.Handler, input map[string]any, login string) *httptest.ResponseRecorder {
	t.Helper()
	return PostBroadcastKeyed(t, handler, input, login, uuid.NewString())
}

func PostBroadcastKeyed(t *testing.T, handler http.Handler, input map[string]any, login, key string) *httptest.ResponseRecorder {
	t.Helper()
	return KeyedRequest(t, handler, http.MethodPost, "/api/v2/broadcasts", input, login, key)
}

type BroadcastResponse struct {
	ID         string `json:"id"`
	Body       string `json:"body"`
	Delivery   string `json:"delivery"`
	Recipients []struct {
		SessionID string          `json:"session_id"`
		Message   model.Message   `json:"message"`
		Replies   []model.Message `json:"replies"`
	} `json:"recipients"`
	Excluded []struct {
		SessionID string `json:"session_id"`
		Title     string `json:"title"`
		Reason    string `json:"reason"`
	} `json:"excluded"`
}

var BroadcastSessions = []envoytest.Session{
	envoytest.Live("planner", "Planner", "btw", "steer"),
	envoytest.Live("tester", "Tester", "btw", "steer"),
	envoytest.Live("reviewer", "Reviewer", "aside"),
}

func EqualStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for index := range got {
		if got[index] != want[index] {
			return false
		}
	}
	return true
}
