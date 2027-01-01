package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/workers"
)

// The daemon reads the actors block's workers into the actor runtime's stop proof on the block's
// worker cluster, with the block's worker namespaces and crash subscription; a block with no workers
// gives the runtime no stop proof, and a block whose kubeconfig is missing is refused.
func TestTheDaemonGivesTheActorRuntimeTheWorkerClustersStopProof(t *testing.T) {
	t.Parallel()
	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(kubeconfig, []byte(operatorsKubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgOf := func(block *config.ActorWorkers) config.Config {
		actorsBlock := testActorsBlock()
		actorsBlock.Workers = block
		return config.Config{Project: "LEGION", Bind: "127.0.0.1", WorkerStreamPort: 13373, WorkerStopTimeout: 45 * time.Second,
			Runtime: config.Runtime{Name: config.RuntimeActors, Actors: actorsBlock}}
	}
	plainCfg := cfgOf(nil)
	plain, err := readActors(plainCfg)
	if err != nil || plain.workers != nil {
		t.Fatalf("control: a block with no workers: workers = %+v, %v, want none", plain.workers, err)
	}
	if opts := prepareActors(plainCfg, overrides{}, plain, quietLogger(), &plan{project: "legion"}).options(substrate.New(nil), nil, nil); opts.StopProof != nil {
		t.Fatalf("control: a block with no workers gives the runtime the stop proof %#v", opts.StopProof)
	}
	const subscription = "projects/theorem-agent-staging/subscriptions/legion-smoke-actor-crashes"
	cfg := cfgOf(&config.ActorWorkers{Kubeconfig: kubeconfig, Context: "ops", Namespaces: []string{"ate-workers"}, CrashSubscription: subscription})
	reads, err := readActors(cfg)
	if err != nil {
		t.Fatal(err)
	}
	read := reads.workers
	if read == nil || read.kube == nil || !slices.Equal(read.namespaces, []string{"ate-workers"}) || read.subscription != subscription {
		t.Fatalf("workers = %+v, want the worker cluster's client, its namespaces and the crash subscription", read)
	}
	proof, ok := prepareActors(cfg, overrides{}, reads, quietLogger(), &plan{project: "legion"}).options(substrate.New(nil), nil, nil).StopProof.(workers.Proof)
	if !ok || proof.Kube != read.kube || proof.Instances == nil || proof.Workers == nil {
		t.Fatalf("the runtime's stop proof is %#v, want the worker cluster's proof with Compute Engine's instances and Agent Substrate's workers", proof)
	}
	missing := cfgOf(&config.ActorWorkers{Kubeconfig: filepath.Join(t.TempDir(), "missing"), Namespaces: []string{"ate-workers"}})
	if _, err := readActors(missing); err == nil {
		t.Fatal("a workers block whose kubeconfig is missing was taken")
	}
}

// Under `runtime: actors` the daemon starts an agent whose launches fail again, with backoff, for
// the 15 minutes after which the owner alerts, before launch_failure_limit can fail its claim.
func TestUnderActorsFailedLaunchesGoOnUntilTheFailedStartsAlert(t *testing.T) {
	t.Parallel()
	if got := launchFailuresFor(config.Config{Runtime: config.Runtime{Name: config.RuntimeActors}}); got != actors.FailedStartsAlertAfter {
		t.Fatalf("under runtime actors failed launches go on for %v, want %v", got, actors.FailedStartsAlertAfter)
	}
	if got := launchFailuresFor(config.Config{Runtime: config.Runtime{Name: "kubernetes"}}); got != 0 {
		t.Fatalf("under runtime kubernetes failed launches go on for %v, want the limit at once", got)
	}
}
