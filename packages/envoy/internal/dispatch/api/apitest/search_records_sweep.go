//go:build testhooks

package apitest

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func AgeSearchRecord(t *testing.T, database *store.Store, record, age string) {
	t.Helper()
	SeedExec(t, database, "an aged search record",
		`update search_records set searched_at = now() - $2::interval where id = $1::uuid`, record, age)
}

func CutList(ids []string) []string {
	return ids[:min(len(ids), 5)]
}
