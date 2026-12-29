package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser/paneusertest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

func TestAPaneHoldingAClonesFlockHoldsNoThreadOfTheDaemon(t *testing.T) {
	t.Parallel()
	const preparations = 12
	const base, head = "89abcdef0123456789abcdef0123456789abcdef", "0123456789abcdef0123456789abcdef01234567"
	state := boundRowState(t)
	located, err := workspace.Location(state, acmeWidgets, "DEMO-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(located.Clone, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	holder := workspace.CloneLock(located.Clone)
	holder.Lock()
	defer holder.Unlock()
	if other := workspace.CloneLock(located.Clone); other.TryLock() {
		other.Unlock()
		t.Fatalf("a second CloneLock of %s took the clone's lock while the row holds it, so the row holds no flock a pane would", located.Clone)
	}

	account := boundRowAccount(t)
	helper := paneusertest.StandIn(t, account, asksForTheLockAndWaits)
	pane, err := paneuser.NewDeployment(account, helper.Switch, "")
	if err != nil {
		t.Fatal(err)
	}
	r := &outbox{
		stateDir: state, tokens: outboxTokens{}, log: quietLogger(),
		supervisor:    &supervisor{deps: supervise.Deps{Runtime: fake.NewRuntime(), RefreshGate: supervise.NewRefreshGate(0)}},
		acts:          paneUserActs{pane: pane},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	var failed []error
	prepare := func() {
		ctx, stop := context.WithTimeout(context.Background(), paneusertest.RowBound)
		defer stop()
		if err := r.ensureReviewObjects(ctx, "DEMO-1", acmeWidgets, "/usr/bin/git", base, head); err != nil {
			failed = append(failed, err)
		}
	}
	for range preparations {
		prepare()
	}
	if len(failed) > 0 {
		t.Errorf("%d of %d review preparations failed while a pane held the clone's flock, want each to take its store lock at once and answer; the first: %v", len(failed), preparations, failed[0])
	}
}
