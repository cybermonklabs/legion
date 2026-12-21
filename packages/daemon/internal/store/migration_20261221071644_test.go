package store

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// deliveryMarkedInVersion is 20261221071644_delivery_marked_in.up.sql, which adds
// pending_task_deliveries.marked_in: the store's read and write of a delivery name it, so a test
// that stops at an earlier version and then reads or writes a claim through this release's code
// applies it first (applyVersion).
const deliveryMarkedInVersion = 20261221071644

// The way back of 20261221071644_delivery_marked_in (migrations.WayBack) goes up, back and up again
// with nothing lost (roundTrip). The control is the same way back without its drop of marked_in,
// which the comparison must report: the column left standing.
func TestTheWayBackOfDeliveryMarkedInRestoresTheDatabaseBeforeIt(t *testing.T) {
	t.Parallel()
	t.Run(strconv.Itoa(deliveryMarkedInVersion), func(t *testing.T) {
		t.Parallel()
		block, err := migrations.WayBack(deliveryMarkedInVersion)
		if err != nil {
			t.Fatal(err)
		}
		store := emptyStore(t)
		migrateThrough(t, store, deliveryMarkedInVersion-1)
		backExtra, backMissing, againExtra, againMissing := roundTrip(t, store, deliveryMarkedInVersion, block)
		if len(backExtra)+len(backMissing) != 0 {
			t.Errorf("after the way back of %d the database holds %q it did not before, and lacks %q",
				deliveryMarkedInVersion, backExtra, backMissing)
		}
		if len(againExtra)+len(againMissing) != 0 {
			t.Errorf("after %d up again the database holds %q it did not after the first, and lacks %q",
				deliveryMarkedInVersion, againExtra, againMissing)
		}
	})
	t.Run("control: a way back that leaves marked_in standing", func(t *testing.T) {
		t.Parallel()
		extra, _ := brokenWayBack(t, deliveryMarkedInVersion, "the release whose delivery records the process that set its read mark",
			"alter table pending_task_deliveries drop column if exists marked_in;")
		if !slices.ContainsFunc(extra, func(line string) bool { return strings.HasPrefix(line, "column pending_task_deliveries.marked_in ") }) {
			t.Fatalf("the broken way back left %q beside the database before it, want the marked_in column reported", extra)
		}
	})
}
