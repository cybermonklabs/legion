package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestEvictedHeldTopicDoesNotPublishWhenClaimReadFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.store, sup.deps.Store = st, st
	token := mustClaimToken(t, "LEGION-209", claim.RoleTester)
	c := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-209", Issue: "LEGION-209", Role: claim.RoleTester,
		State: supervise.StateRetired, Session: "ses-shared"}
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	_, release, found, err := sup.MachineOf(ctx, token)
	if err != nil || !found || release == nil {
		t.Fatalf("load retired claim: found=%t err=%v", found, err)
	}
	release()
	if got := sup.count(); got != 0 {
		t.Fatalf("loaded claim retained %d machines, want none", got)
	}
	publisher := &holderPublisher{}
	runner := &outbox{supervisor: sup, project: "legion", log: quietLogger(), notices: publisher}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	row := mustOutboxRow(t, "LEGION-209", record.RoleMessage{Role: string(token), Body: "message"}, time.Time{})
	_, err = runner.publishTo(cancelled, row, notify.RoleTopicPrefix+string(token), "message", "payload")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("publication after the claim read failed = %v, want context cancellation", err)
	}
	if attempts, _ := publisher.snapshot(); attempts != 0 {
		t.Fatalf("the listener received %d publishes after the claim read failed, want none", attempts)
	}
}
