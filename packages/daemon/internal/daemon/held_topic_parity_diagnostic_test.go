package daemon

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func retiredHeldTopicDiagnostic(t *testing.T, keep bool) (bool, string) {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil { t.Fatal(err) }
	t.Cleanup(st.Close)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.store, sup.deps.Store = st, st
	sup.keepRetiredMachines = keep
	token := mustClaimToken(t, "LEGION-209", claim.RoleTester)
	other := mustClaimToken(t, "LEGION-210", claim.RoleTester)
	c := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-209", Issue: "LEGION-209", Role: claim.RoleTester,
		State: supervise.StateRetired, Session: "ses-shared"}
	if err := st.PutClaim(ctx, c); err != nil { t.Fatal(err) }
	holds := supervise.RecordedHolds(c.Session, c.SessionFile)
	holders, err := st.HoldSessions(ctx, "legion", other, holds)
	if err != nil || len(holders) != 1 || holders[0] != other { t.Fatalf("hold for other: %v %v", holders, err) }
	_, release, found, err := sup.MachineOf(ctx, token)
	if err != nil || !found || release == nil { t.Fatalf("load: %t %v", found, err) }
	release()
	want := 0
	if keep { want = 1 }
	if got := sup.count(); got != want { t.Fatalf("keep=%t: got %d machines, want %d", keep, got, want) }
	runner := &outbox{supervisor: sup, project: "legion", log: quietLogger()}
	err = runner.heldBack(ctx, notify.RoleTopicPrefix+string(token), "dedupe")
	if err == nil { return false, "" }
	return errors.Is(err, notify.ErrNoHolder), err.Error()
}

func TestDiagnosticRetiredHeldTopicMatches(t *testing.T) {
	a, amsg := retiredHeldTopicDiagnostic(t, true)
	b, bmsg := retiredHeldTopicDiagnostic(t, false)
	if a != b || amsg != bmsg { t.Fatalf("retained: refused=%t %q; evicted: refused=%t %q", a, amsg, b, bmsg) }
}
