package store_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ordinarygrade"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// Two operations for one run that race with the same push time: exactly one is admitted and
// it is the run's current admission. A run never ends with two admissions that hide each other.
// The binding insert already serializes the run's first claim, so this test passes without the
// claim's FOR UPDATE lock and does not guard it. The lock's test is
// TestOrdinaryGradeInstallClaimWaitsForAnUncommittedCompetitor.
func TestOrdinaryGradeInstallRacingOperationsAdmitOne(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := testwait.Context(t)
	peer, err := store.Open(ctx, st.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(peer.Close)
	holder, err := st.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `lock table ordinary_grade_install_bindings in share mode`); err != nil {
		t.Fatal(err)
	}
	first, second := ordinaryInstallClaim(), ordinaryInstallClaim()
	second.Install.OperationID = "another-operation"
	second.Install.Push.Before = strings.Repeat("9", 40)
	second.Install.Push.After = strings.Repeat("a", 40)
	second.Install.Push.EventID++
	type result struct {
		admission ordinarygrade.InstallAdmission
		err       error
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	for i, client := range []*store.Store{st, peer} {
		go func() {
			<-start
			admission, err := client.ClaimOrdinaryGradeInstall(ctx, [2]ordinarygrade.InstallClaim{first, second}[i])
			results <- result{admission, err}
		}()
	}
	close(start)
	storetest.AwaitLockWaiters(t, peer.Pool, holder, 2)
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var admitted []ordinarygrade.InstallAdmission
	for range 2 {
		select {
		case r := <-results:
			if r.err == nil {
				admitted = append(admitted, r.admission)
			} else if !errors.Is(r.err, ordinarygrade.ErrInstallUnverified) {
				t.Fatal(r.err)
			}
		case <-ctx.Done():
			t.Fatalf("wait for claims: %v", ctx.Err())
		}
	}
	if len(admitted) != 1 {
		t.Fatalf("racing operations for one run admitted %d claims, want exactly 1: %+v", len(admitted), admitted)
	}
	listed, err := peer.ListOrdinaryGradeInstalls(ctx, "", 10)
	if err != nil || len(listed) != 1 || listed[0] != admitted[0] {
		t.Fatalf("listed after the race = %+v, %v; want the one admitted claim", listed, err)
	}
	if _, found, err := peer.GetOrdinaryGradeInstall(ctx, admitted[0].AdmissionID); err != nil || !found {
		t.Fatalf("the admitted claim is not current: found %v, %v", found, err)
	}
}

// After a newer push is admitted, another operation with an older push is refused, and an
// exact replay of the stored operation returns the same admission.
func TestOrdinaryGradeInstallRefusesAStaleOperationAndReplaysTheStoredOne(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := t.Context()
	older := ordinaryInstallClaim()
	newer := older
	newer.Install.OperationID = "another-operation"
	newer.Install.Push.Before = older.Install.Push.After
	newer.Install.Push.After = strings.Repeat("9", 40)
	newer.Install.Push.Timestamp = "2025-01-16T03:00:00Z"
	newer.Install.Push.EventID++
	latest, err := st.ClaimOrdinaryGradeInstall(ctx, newer)
	if err != nil {
		t.Fatal(err)
	}
	if stale, err := st.ClaimOrdinaryGradeInstall(ctx, older); !errors.Is(err, ordinarygrade.ErrInstallUnverified) {
		t.Fatalf("an operation with an older push after a newer admission = %+v, %v; want ErrInstallUnverified", stale, err)
	}
	replay, err := st.ClaimOrdinaryGradeInstall(ctx, newer)
	if err != nil || replay != latest {
		t.Fatalf("exact replay = %+v, %v; want the stored admission %s", replay, err, latest.AdmissionID)
	}
	listed, err := st.ListOrdinaryGradeInstalls(ctx, "", 10)
	if err != nil || len(listed) != 1 || listed[0] != latest {
		t.Fatalf("listed = %+v, %v; want the newer admission", listed, err)
	}
}
