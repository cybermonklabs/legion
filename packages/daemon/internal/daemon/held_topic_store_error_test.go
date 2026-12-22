package daemon

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A publish to the role topic of an over claim whose machine the supervisor evicted first reads
// the stored claim to hold the session it records (holdsTopicSession). A read that fails stops the
// publish, with the read's error: nothing reaches the listener.
func TestEvictedHeldTopicDoesNotPublishWhenClaimReadFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st := openClaimsStore(t, pool)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, false)
	putOutboxIssue(t, pool, record.NewStore(), runningRoot("LEGION-209", phase.Implementing))
	token := mustClaimToken(t, "LEGION-209", claim.RoleTester)
	putOverClaim(t, st, pool, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-209", Issue: "LEGION-209",
		Role: claim.RoleTester, Session: "ses-shared"})
	loadOverMachine(t, sup, token)
	requireOverMachines(t, sup, false)
	publisher := &holderPublisher{}
	runner := &outbox{supervisor: sup, project: "legion", log: quietLogger(), notices: publisher}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err := runner.publishTo(cancelled, notify.RoleTopicPrefix+string(token), "message", "payload", "dedupe")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("publication after the claim read failed = %v, want context cancellation", err)
	}
	if attempts, _ := publisher.snapshot(); attempts != 0 {
		t.Fatalf("the listener received %d publishes after the claim read failed, want none", attempts)
	}
}
