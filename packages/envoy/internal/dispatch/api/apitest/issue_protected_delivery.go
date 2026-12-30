//go:build testhooks

package apitest

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const ProtectedDeliveryRepo = "acme/widgets"

func WriteMergeWindowRepository(t *testing.T, database *store.Store, defaultBranch string) {
	t.Helper()
	SeedExec(t, database, "the merge window's read of "+ProtectedDeliveryRepo, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, $2, $3, '{}', now())`, ProtectedDeliveryRepo, defaultBranch, strings.Repeat("0", 40))
}

func DeliveryHeadSHA(number int) string {
	return fmt.Sprintf("%040d", number)
}

func EnablePlannedBlockerDelivery(t *testing.T, database *store.Store) {
	t.Helper()
	SeedExec(t, database, "enable planned blocker delivery after cutover", `
		create or replace function issue_planned_blocker_delivery_enabled() returns boolean
		language sql immutable parallel safe as $$ select true $$`)
}

func ListedV2Issue(t *testing.T, handler http.Handler, target, key string) V2IssueListTestItem {
	t.Helper()
	page := DecodeV2IssueListPage(t, WantStatus(t, "read "+target, DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), http.StatusOK))
	for _, item := range page.Items {
		if item.Key == key {
			return item
		}
	}
	t.Fatalf("GET %s answers no %s among its %d issues", target, key, len(page.Items))
	return V2IssueListTestItem{}
}
