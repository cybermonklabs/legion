//go:build testhooks

package apitest

import (
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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
}

func DisablePlannedBlockerDelivery(t *testing.T, database *store.Store) {
	t.Helper()
	SeedExec(t, database, "restore the done-only blocker rule of before the cutover", `
		create or replace function issue_planned_blocker_delivery_enabled() returns boolean
		language sql immutable parallel safe as $$ select false $$`)
}
