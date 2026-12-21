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

func TestBootReadsRetiredClaimsOnlyWhileTheyHoldACopyLease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	live := tmuxClaim("legion-LEGION-209-implementer")
	leased := tmuxClaim("legion-LEGION-210-implementer")
	archived := tmuxClaim("legion-LEGION-211-implementer")
	leased.Issue, archived.Issue = "LEGION-210", "LEGION-211"
	leased.CopyLease = supervise.CopyLease{Since: at(3), Process: *leased.Locator, Copies: []string{"legion/LEGION-210"}}
	for _, c := range []*supervise.Claim{&leased, &archived} {
		c.State, c.Locator, c.Session, c.SessionFile = supervise.StateRetired, nil, "", ""
	}
	for _, c := range []supervise.Claim{live, leased, archived} {
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	boot, err := st.ClaimsForSupervisionAtBoot(ctx, live.Project)
	if err != nil || len(boot) != 2 || boot[0].Token != live.Token || boot[1].Token != leased.Token || !boot[1].CopyLease.Held() {
		t.Fatalf("boot read %v, %v; want the live claim and the retired claim still holding a lease", boot, err)
	}
	rows, err := st.LiveClaims(ctx, live.Project)
	if err != nil || len(rows) != 1 || rows[0].Token != live.Token {
		t.Fatalf("control: live read %v, %v; want only the live claim", rows, err)
	}
	leased.CopyLease = supervise.CopyLease{}
	if err := st.PutClaim(ctx, leased); err != nil {
		t.Fatal(err)
	}
	boot, err = st.ClaimsForSupervisionAtBoot(ctx, live.Project)
	if err != nil || len(boot) != 1 || boot[0].Token != live.Token {
		t.Fatalf("boot read %v, %v after release; want only the live claim", boot, err)
	}
}
