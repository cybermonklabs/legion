//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func IssueLabels(t *testing.T, database *store.Store, key string) []string {
	t.Helper()
	var labels []string
	if err := database.Pool.QueryRow(context.Background(), `select labels from issues where key = $1`, key).Scan(&labels); err != nil {
		t.Fatalf("read the issue's labels: %v", err)
	}
	return labels
}
