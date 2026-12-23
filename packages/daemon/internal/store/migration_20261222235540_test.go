package store

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// deliveryEarlierPublishKeyVersion is 20261222235540_delivery_earlier_publish_key.up.sql. This
// release's code names the column it adds, so a test that stops at an earlier version and then
// reads or writes a claim applies it first (claimReadVersions).
const deliveryEarlierPublishKeyVersion = 20261222235540

// The way back of 20261222235540_delivery_earlier_publish_key (migrations.WayBack) goes up, back
// and up again: on a database migrated to just below it, the migration, its way back and the
// migration again leave the schema, the versions recorded, the triggers and every row as they
// stood before the first application and after it. The control is the way back without its drop
// of the column, which the comparison must report as earlier_publish_key left standing.
func TestTheDeliveryEarlierPublishKeyMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	t.Run(strconv.Itoa(deliveryEarlierPublishKeyVersion), func(t *testing.T) {
		t.Parallel()
		block, err := migrations.WayBack(deliveryEarlierPublishKeyVersion)
		if err != nil {
			t.Fatal(err)
		}
		store := emptyStore(t)
		migrateThrough(t, store, deliveryEarlierPublishKeyVersion-1)
		backExtra, backMissing, againExtra, againMissing := roundTrip(t, store, deliveryEarlierPublishKeyVersion, block)
		if len(backExtra)+len(backMissing) != 0 {
			t.Errorf("after the way back of %d the database holds %q it did not before, and lacks %q",
				deliveryEarlierPublishKeyVersion, backExtra, backMissing)
		}
		if len(againExtra)+len(againMissing) != 0 {
			t.Errorf("after %d up again the database holds %q it did not after the first, and lacks %q",
				deliveryEarlierPublishKeyVersion, againExtra, againMissing)
		}
	})
	t.Run("control: a way back that leaves earlier_publish_key standing", func(t *testing.T) {
		t.Parallel()
		extra, _ := brokenWayBack(t, deliveryEarlierPublishKeyVersion, "the release that keeps the earlier copy's publish key",
			"alter table pending_task_deliveries drop column if exists earlier_publish_key;")
		if !slices.ContainsFunc(extra, func(line string) bool {
			return strings.HasPrefix(line, "column pending_task_deliveries.earlier_publish_key ")
		}) {
			t.Fatalf("the broken way back left %q beside the database before it, want the earlier_publish_key column reported", extra)
		}
	})
}
