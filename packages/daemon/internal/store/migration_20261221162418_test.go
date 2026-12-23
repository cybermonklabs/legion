package store

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// deliveryEnvoyEventVersion is 20261221162418_delivery_envoy_event.up.sql. This release's code
// names the columns it adds, so a test that stops at an earlier version and then reads or writes
// a claim applies it first, after deliveryShimRecordVersion, whose column it drops.
const deliveryEnvoyEventVersion = 20261221162418

// The way back of 20261221162418_delivery_envoy_event (migrations.WayBack) goes up, back and up
// again: on a database migrated to just below it, the migration, its way back and the migration
// again leave the schema, the versions recorded, the triggers and every row as they stood before
// the first application and after it. Each control leaves a column standing; the comparison must
// say which column a rollback missed.
func TestTheDeliveryEnvoyEventMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	t.Run(strconv.Itoa(deliveryEnvoyEventVersion), func(t *testing.T) {
		t.Parallel()
		block, err := migrations.WayBack(deliveryEnvoyEventVersion)
		if err != nil {
			t.Fatal(err)
		}
		store := emptyStore(t)
		migrateThrough(t, store, deliveryEnvoyEventVersion-1)
		backExtra, backMissing, againExtra, againMissing := roundTrip(t, store, deliveryEnvoyEventVersion, block)
		if len(backExtra)+len(backMissing) != 0 {
			t.Errorf("after the way back of %d the database holds %q it did not before, and lacks %q",
				deliveryEnvoyEventVersion, backExtra, backMissing)
		}
		if len(againExtra)+len(againMissing) != 0 {
			t.Errorf("after %d up again the database holds %q it did not after the first, and lacks %q",
				deliveryEnvoyEventVersion, againExtra, againMissing)
		}
	})
	for _, column := range []string{"event_id", "earlier_carried_news"} {
		t.Run("control: a way back that leaves "+column+" standing", func(t *testing.T) {
			t.Parallel()
			extra, _ := brokenWayBack(t, deliveryEnvoyEventVersion, "the release that publishes each task over Envoy",
				"drop column if exists "+column+",")
			if !slices.ContainsFunc(extra, func(line string) bool {
				return strings.HasPrefix(line, "column pending_task_deliveries."+column+" ")
			}) {
				t.Fatalf("the broken way back left %q beside the database before it, want the %s column reported", extra, column)
			}
		})
	}
}
