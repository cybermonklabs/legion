//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func LastProjectUpdate(t *testing.T, database *store.Store, project string) map[string]json.RawMessage {
	t.Helper()
	var payload []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select payload from events where project_key = $1 and type = 'project.updated'
		order by id desc limit 1
	`, project).Scan(&payload); err != nil {
		t.Fatalf("read %s's newest project event: %v", project, err)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(payload, &members); err != nil {
		t.Fatalf("decode %s's project event %s: %v", project, payload, err)
	}
	return members
}
