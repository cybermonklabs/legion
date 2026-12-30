//go:build testhooks

package apitest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func SearchWordsListed(t *testing.T, database *store.Store, project string) bool {
	t.Helper()
	var listed bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from search_word_projects where project_key = $1 and listed)`, project).Scan(&listed); err != nil {
		t.Fatalf("read whether %s is on the word counts' list: %v", project, err)
	}
	return listed
}
