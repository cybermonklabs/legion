package store

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// claimRetiredCopyLeaseVersion is 20261221145506_claim_retired_copy_lease.up.sql, which adds
// claims.retired_copy_lease: the boot's read of retired lease holders names it
// (Store.ClaimsForSupervisionAtBoot).
const claimRetiredCopyLeaseVersion = 20261221145506

// The way back of 20261221145506_claim_retired_copy_lease (migrations.WayBack) goes up, back and up
// again with nothing lost (roundTrip). The control is the same way back without its drop of
// retired_copy_lease, which the comparison must report: the column left standing.
func TestTheWayBackOfClaimRetiredCopyLeaseRestoresTheDatabaseBeforeIt(t *testing.T) {
	t.Parallel()
	t.Run(strconv.Itoa(claimRetiredCopyLeaseVersion), func(t *testing.T) {
		t.Parallel()
		block, err := migrations.WayBack(claimRetiredCopyLeaseVersion)
		if err != nil {
			t.Fatal(err)
		}
		store := emptyStore(t)
		migrateThrough(t, store, claimRetiredCopyLeaseVersion-1)
		backExtra, backMissing, againExtra, againMissing := roundTrip(t, store, claimRetiredCopyLeaseVersion, block)
		if len(backExtra)+len(backMissing) != 0 {
			t.Errorf("after the way back of %d the database holds %q it did not before, and lacks %q",
				claimRetiredCopyLeaseVersion, backExtra, backMissing)
		}
		if len(againExtra)+len(againMissing) != 0 {
			t.Errorf("after %d up again the database holds %q it did not after the first, and lacks %q",
				claimRetiredCopyLeaseVersion, againExtra, againMissing)
		}
	})
	t.Run("control: a way back that leaves retired_copy_lease standing", func(t *testing.T) {
		t.Parallel()
		extra, _ := brokenWayBack(t, claimRetiredCopyLeaseVersion, "the release that marks each retired claim still holding its copy lease",
			"alter table claims drop column if exists retired_copy_lease;")
		if !slices.ContainsFunc(extra, func(line string) bool { return strings.HasPrefix(line, "column claims.retired_copy_lease ") }) {
			t.Fatalf("the broken way back left %q beside the database before it, want the retired_copy_lease column reported", extra)
		}
	})
}
