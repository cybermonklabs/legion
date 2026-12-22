package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A start whose issue's claims all name its own tree waits on none of them: the outbox runs one row
// at a time, and a machine holds its lock through the runtime call its decision makes, so reading a
// sibling claim that way would hold every row behind it for as long as a Sandbox relaunch waits on
// the cluster. The check before a start reads each claim's view, which only Retree changes, and
// goes on while the issue's architect launches.
func TestAStartOfAnIssueInItsOwnTreeWaitsOnNoSiblingsLaunch(t *testing.T) {
	t.Parallel()
	sup, fakeRuntime := newOutboxSupervisor(t, "legion", t.TempDir())
	rt := newStallingRuntime(t, fakeRuntime, false)
	sup.deps.Runtime = rt
	architect := architectClaim(t, sup, "LEGION-1", supervise.StateQueued)
	machine, _ := sup.Machine(architect)
	rt.stalling.Store(true)
	go func() { _ = machine.Handle(context.Background(), supervise.RequestSpawn{Claim: architect}) }()
	select {
	case <-rt.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the architect's launch never reached the runtime")
	}
	runner := &outbox{log: quietLogger(), supervisor: sup, project: "legion", owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	checked := make(chan error, 1)
	go func() {
		checked <- runner.stopElsewhere(context.Background(), record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1"})
	}()
	select {
	case err := <-checked:
		if err != nil {
			t.Fatalf("the check before a start of LEGION-1 in its own tree = %v, want nothing to wait for", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the check before a start waited on its architect's launch in the runtime")
	}
}
