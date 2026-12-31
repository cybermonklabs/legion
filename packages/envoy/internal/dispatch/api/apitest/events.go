//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type IssueEventFields struct {
	Key               string                   `json:"key"`
	Title             string                   `json:"title"`
	Status            string                   `json:"status"`
	Changed           []string                 `json:"changed"`
	Ancestors         []string                 `json:"ancestors"`
	ThreadLogins      []string                 `json:"thread_logins"`
	ReferencesChanged []model.ChangedReference `json:"references_changed"`
}

func NewestEventPayload[T any](t *testing.T, database *store.Store, eventType, issueKey string) T {
	t.Helper()
	var payload []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select payload from events where type = $1 and coalesce(issue_key, '') = $2 order by id desc limit 1
	`, eventType, issueKey).Scan(&payload); err != nil {
		t.Fatalf("read the newest %s event of %q: %v", eventType, issueKey, err)
	}
	var decoded T
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("decode %s payload %s: %v", eventType, payload, err)
	}
	return decoded
}
