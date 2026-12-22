package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/paneuser/paneusertest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// Under a pane user the daemon takes no lock on a file of that user's: a pane that holds the flock
// of a shared clone's git directory (workspace.CloneLock) holds none of the daemon's acts on the
// clone and none of its threads. The holder here is a CloneLock of this process, which a flock
// excludes as another process's would, and the row first reads that it holds: a second CloneLock
// of the clone cannot take it. Then the outbox makes one review preparation of the repository
// after the other (ensureReviewObjects) as the pane user, each helper a stand-in that asks for the
// store lock, lets it go and answers. Each takes its store lock at once and answers within its own
// short context with no error, and the count of this process's threads after them is above the
// count before them by less than half their number. A store lock that took the clone's flock
// itself waits in flock(2), which no context ends, on a thread of its own: each act then fails at
// its context's end and leaves that thread waiting, one more thread at each act. With no pane user
// the store lock still takes the clone's flock
// (TestTheStoreLockOfACloneWaitsForTheClonesLockAcrossProcesses).
//
//nolint:paralleltest // a count of this process's threads read while other tests run counts theirs too.
func TestAPaneHoldingAClonesFlockHoldsNoThreadOfTheDaemon(t *testing.T) {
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
	// One preparation before the first count, so the threads any act needs at all — the start of
	// its helper and the wait for that helper's exit — are counted on both sides.
	prepare()
	before := threadsOfThisProcess(t)
	for range preparations {
		prepare()
	}
	after := threadsOfThisProcess(t)
	t.Logf("this process ran %d threads before %d review preparations and %d after them", before, preparations, after)
	if len(failed) > 0 {
		t.Errorf("%d of %d review preparations failed while a pane held the clone's flock, want each to take its store lock at once and answer; the first: %v", len(failed), preparations+1, failed[0])
	}
	if after-before >= preparations/2 {
		t.Errorf("this process ran %d threads before %d review preparations and %d after them, want fewer than %d more: each act that waits on the flock leaves a thread waiting", before, preparations, after, preparations/2)
	}
}

// threadsOfThisProcess is how many threads this process runs, as the `Threads:` line of
// /proc/self/status counts them.
func threadsOfThisProcess(t *testing.T) int {
	t.Helper()
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Fatalf("read this process's status: %v", err)
	}
	for line := range strings.SplitSeq(string(status), "\n") {
		if count, found := strings.CutPrefix(line, "Threads:"); found {
			threads, err := strconv.Atoi(strings.TrimSpace(count))
			if err != nil {
				t.Fatalf("this process's status counts its threads as %q, which is no number", count)
			}
			return threads
		}
	}
	t.Fatal("this process's status has no Threads: line")
	return 0
}
