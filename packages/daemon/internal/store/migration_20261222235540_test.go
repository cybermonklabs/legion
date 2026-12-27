package store

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const deliveryEarlierPublishKeyVersion = 20261222235540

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
