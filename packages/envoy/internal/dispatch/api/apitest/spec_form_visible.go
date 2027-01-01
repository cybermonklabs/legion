//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func FormRequirement(id, body string) string {
	return ":::requirement{#" + id + "}\n" + body + "\n:::\n"
}

const unreadableMarkdown = "<div>\nblock HTML\n</div>\n"

func StoreUnreadableVersion(t *testing.T, database *store.Store, artifactID string, version int) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `update artifact_versions set markdown = $3 where artifact_id = $1 and number = $2`,
		artifactID, version, unreadableMarkdown); err != nil {
		t.Fatalf("store an unreadable version: %v", err)
	}
}
