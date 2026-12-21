package store

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// claimCopyLeaseVersion is 20261221071829_claim_copy_lease.up.sql, which adds claims.copy_lease:
// the store's read and write of a claim name it, so a test that stops at an earlier version and
// then reads or writes a claim through this release's code applies it first (applyVersion).
const claimCopyLeaseVersion = 20261221071829

// The way back of 20261221071829_claim_copy_lease (migrations.WayBack) goes up, back and up again
// with nothing lost (roundTrip). The control is the same way back without its drop of copy_lease,
// which the comparison must report: the column left standing.
func TestTheWayBackOfClaimCopyLeaseRestoresTheDatabaseBeforeIt(t *testing.T) {
	t.Parallel()
	t.Run(strconv.Itoa(claimCopyLeaseVersion), func(t *testing.T) {
		t.Parallel()
		block, err := migrations.WayBack(claimCopyLeaseVersion)
		if err != nil {
			t.Fatal(err)
		}
		store := emptyStore(t)
		migrateThrough(t, store, claimCopyLeaseVersion-1)
		backExtra, backMissing, againExtra, againMissing := roundTrip(t, store, claimCopyLeaseVersion, block)
		if len(backExtra)+len(backMissing) != 0 {
			t.Errorf("after the way back of %d the database holds %q it did not before, and lacks %q",
				claimCopyLeaseVersion, backExtra, backMissing)
		}
		if len(againExtra)+len(againMissing) != 0 {
			t.Errorf("after %d up again the database holds %q it did not after the first, and lacks %q",
				claimCopyLeaseVersion, againExtra, againMissing)
		}
	})
	t.Run("control: a way back that leaves copy_lease standing", func(t *testing.T) {
		t.Parallel()
		extra, _ := brokenWayBack(t, claimCopyLeaseVersion, "the release whose claim keeps its lease on the working copies of its issue",
			"alter table claims drop column if exists copy_lease;")
		if !slices.ContainsFunc(extra, func(line string) bool { return strings.HasPrefix(line, "column claims.copy_lease ") }) {
			t.Fatalf("the broken way back left %q beside the database before it, want the copy_lease column reported", extra)
		}
	})
}
