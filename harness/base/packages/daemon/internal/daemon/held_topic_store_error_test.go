package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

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
	row := mustOutboxRow(t, "LEGION-209", record.RoleMessage{Role: string(token), Body: "message"}, time.Time{})
	_, err := runner.publishTo(cancelled, row, notify.RoleTopicPrefix+string(token), "message", "payload")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("publication after the claim read failed = %v, want context cancellation", err)
	}
	if attempts, _ := publisher.snapshot(); attempts != 0 {
		t.Fatalf("the listener received %d publishes after the claim read failed, want none", attempts)
	}
}
