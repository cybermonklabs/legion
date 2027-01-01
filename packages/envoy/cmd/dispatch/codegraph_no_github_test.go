package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
)

// Ruling 213 item 9: the scheduler reads nothing from GitHub for heads, lag or repair. The union
// rig's fake GitHub records every request and refuses it, so any request by the index check, a
// run's start or the fetch probe fails this test. The fetch probe sends no commit: it fetches the
// default branch, as a direct-route first attempt does.
func TestCodegraphSchedulerReadsNothingFromGitHub(t *testing.T) {
	t.Parallel()
	rig := newUnionRig(t, westIndexBody(t), centralIndexBody(t))
	ctx := t.Context()
	rig.backend.config.probeWorkers = map[string]codegraphProbeWorker{"worker-1": {Worker: "worker-1", Cluster: "pinned-cluster", ComputeClass: "pinned-class"}}
	rig.backend.config.privateSources = []string{receiptRepo}

	if err := rig.scheduler.Repair(ctx); err != nil {
		t.Logf("index check: %v", err)
	}
	if _, kind := rig.startedPredecessor(); kind != codegraphsched.KindUpdate {
		t.Errorf("the due chain started a %s build, want an update", kind)
	}
	probe := codegraphsched.JobRequest{Kind: codegraphsched.KindFetchProbe, Test: true, Worker: "worker-1", ChainID: rig.chain,
		Source: rig.observedChain().Source, Engine: rig.observedChain().Engine}
	prepared, err := rig.backend.PrepareProbe(ctx, probe)
	if err != nil || prepared.Target != "" || prepared.Source.DefaultBranch != "main" ||
		prepared.ComputeClass != "pinned-class" || prepared.ExpectedCluster != "pinned-cluster" {
		t.Errorf("prepared probe = target %q, branch %q, class %q, cluster %q, error %v; want no commit, the default branch and the pinned worker",
			prepared.Target, prepared.Source.DefaultBranch, prepared.ComputeClass, prepared.ExpectedCluster, err)
	}
	if requests := rig.gitHubRequests(); len(requests) != 0 {
		t.Fatalf("the scheduler sent %d requests to GitHub: %v", len(requests), requests)
	}
}
