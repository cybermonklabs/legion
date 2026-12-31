//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func VersionText(t *testing.T, database *store.Store, artifactID string, number int) string {
	t.Helper()
	var markdown string
	if err := database.Pool.QueryRow(context.Background(),
		`select markdown from artifact_versions where artifact_id = $1 and number = $2`,
		artifactID, number).Scan(&markdown); err != nil {
		t.Fatalf("read version %d's markdown: %v", number, err)
	}
	return markdown
}
