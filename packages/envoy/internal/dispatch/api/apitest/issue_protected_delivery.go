//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const ProtectedDeliveryRepo = "acme/widgets"

func DeliveryHeadSHA(number int) string {
	return fmt.Sprintf("%040d", number)
}

func EnablePlannedBlockerDelivery(t *testing.T, database *store.Store) {
	t.Helper()
	SeedExec(t, database, "enable planned blocker delivery after cutover", `
		create or replace function issue_planned_blocker_delivery_enabled() returns boolean
		language sql immutable parallel safe as $$ select true $$`)
	t.Cleanup(func() { CompareDeliveries(t, database) })
}

func CompareDeliveries(t *testing.T, database *store.Store) {
	t.Helper()
	var issues, integrations, qualified, owed, unchanged, cancelled, differ, apart int
	if err := database.Pool.QueryRow(context.Background(), store.CompareDeliveries()).
		Scan(&issues, &integrations, &qualified, &owed, &unchanged, &cancelled, &differ, &apart); err != nil {
		t.Errorf("COMPARE-DIFFERS error %v", err)
		return
	}
	t.Logf("COMPARE issues issues=%d integrations=%d qualified=%d owed=%d unchanged=%d cancelled=%d differ=%d apart=%d", issues, integrations, qualified, owed, unchanged, cancelled, differ, apart)
	if differ != 0 || apart != 0 {
		t.Errorf("COMPARE-DIFFERS on %d issues, one call and many on %d", differ, apart)
	}
}

func DisablePlannedBlockerDelivery(t *testing.T, database *store.Store) {
	t.Helper()
	SeedExec(t, database, "restore the done-only blocker rule of before the cutover", `
		create or replace function issue_planned_blocker_delivery_enabled() returns boolean
		language sql immutable parallel safe as $$ select false $$`)
}
