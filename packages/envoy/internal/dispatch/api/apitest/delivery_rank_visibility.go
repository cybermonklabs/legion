//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

func DeliveryRankBodyWithoutTime(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	delete(body, "read_at")
	return body
}
