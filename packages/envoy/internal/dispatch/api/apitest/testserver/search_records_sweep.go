//go:build testhooks

package testserver

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func SearchRecordsLeft(t *testing.T, database *store.Store) []string {
	t.Helper()
	var ids []string
	for _, record := range SearchRecordsWhere(t, database, "true") {
		ids = append(ids, record.ID)
	}
	return ids
}
