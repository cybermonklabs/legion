package store

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A claim's row keeps its lease on the working copies of its issue (supervise.Claim.CopyLease,
// claims.copy_lease): a daemon start and a rebuild after a refused claim write read it back, with
// the process it is held over, and a write of the claim with no lease clears it.
func TestAClaimKeepsItsCopyLease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-215-implementer")
	lease := supervise.CopyLease{Since: at(3), Process: *c.Locator, Unplaced: true,
		Copies: []string{"legion/LEGION-215", "legion/LEGION-215.a"}}
	c.CopyLease = lease
	if err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put the claim with its lease: %v", err)
	}
	read := onlyClaim(t, store).CopyLease
	if !read.Since.Equal(lease.Since) || !reflect.DeepEqual(read.Process, lease.Process) || read.Unplaced != lease.Unplaced || !slices.Equal(read.Copies, lease.Copies) {
		t.Fatalf("lease read back = %+v, want %+v", read, lease)
	}

	c.CopyLease = supervise.CopyLease{}
	if err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put the claim with its lease ended: %v", err)
	}
	if read := onlyClaim(t, store).CopyLease; read.Held() || len(read.Copies) != 0 {
		t.Fatalf("lease read back = %+v, want none once the claim is written with none", read)
	}
}
