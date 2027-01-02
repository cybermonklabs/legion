package daemon

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"encoding/base64"
	"maps"
	"testing"

	"github.com/go-jose/go-jose/v4"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func keyThumbprint(t *testing.T, key *ecdsa.PrivateKey) string {
	t.Helper()
	sum, err := (&jose.JSONWebKey{Key: &key.PublicKey}).Thumbprint(crypto.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(sum)
}

func issueUpdatedEvent(project, key string, seq int, payload map[string]any, at string) map[string]any {
	return map[string]any{
		"issue_key": key, "artifact_id": nil, "project": project, "seq": seq, "type": "issue.updated",
		"actor": map[string]string{"kind": "user", "id": "human"}, "notify": true, "created_at": at, "payload": payload,
	}
}

func priorityBody(body map[string]any, seq int, at string, changed ...string) map[string]any {
	ancestors := []string{}
	if parent, ok := body["parent"].(string); ok {
		ancestors = []string{parent}
	}
	maps.Copy(body, map[string]any{"changed": changed, "last_seq": seq, "number": 0, "ancestors": ancestors, "claim": nil,
		"blocked_by": []string{}, "closed_at": nil, "created_at": at, "updated_at": at})
	return body
}

func roleMessageRows(t *testing.T, pool *store.Pool, issue string) []record.OutboxRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, kind, issue, payload from outbox
		where kind = $1 and issue = $2 order by id`, string(record.OutboxKindRoleMessage), issue)
	if err != nil {
		t.Fatalf("read the role messages of %s: %v", issue, err)
	}
	defer rows.Close()
	var held []record.OutboxRow
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatalf("scan a role message of %s: %v", issue, err)
		}
		held = append(held, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the role messages of %s: %v", issue, err)
	}
	return held
}
