//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func WantCreated(t *testing.T, what string, response *httptest.ResponseRecorder) map[string]json.RawMessage {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("%s: status=%d body=%s, want 201", what, response.Code, response.Body.String())
	}
	return DecodeBody[map[string]json.RawMessage](t, response)
}

func HandoffIDOf(t *testing.T, members map[string]json.RawMessage) string {
	t.Helper()
	var id string
	if err := json.Unmarshal(members["id"], &id); err != nil || id == "" {
		t.Fatalf("read the id of the handoff %v: %v", members, err)
	}
	return id
}

func WantNoStoredSerial(t *testing.T, database *store.Store, id string) {
	t.Helper()
	var stored *int64
	if err := database.Pool.QueryRow(context.Background(), `select check_states_serial from handoffs where id = $1::uuid`, id).Scan(&stored); err != nil {
		t.Fatalf("read the stored serial of the handoff %s: %v", id, err)
	}
	if stored != nil {
		t.Fatalf("the handoff %s stores check_states_serial %d, want it unset (null)", id, *stored)
	}
}
