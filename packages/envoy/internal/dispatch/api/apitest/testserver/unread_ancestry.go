//go:build testhooks

package testserver

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func NewAncestryRig(t *testing.T) *apitest.AncestryRig {
	t.Helper()
	database, _ := apitest.RosterTemplate.Open(t)
	return &apitest.AncestryRig{Database: database, At: DatabaseNow(t, database.Pool), Ids: map[string]string{}}
}
