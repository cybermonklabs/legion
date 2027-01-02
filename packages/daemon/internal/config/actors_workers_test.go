package config

import (
	"reflect"
	"strings"
	"testing"
)

const actorsWorkers = `    workers:
      kubeconfig: /etc/legion/workers/kubeconfig
      context: substrate
      namespaces: [ate-workers, stg-workers]
      crash_subscription: projects/theorem-agent-staging/subscriptions/legion-smoke-actor-crashes
`

// The optional workers block names the worker cluster that the daemon reads for its actors'
// recovery, the namespaces of its worker pods and the crash events' subscription; a block without
// it reads none.
func TestTheActorsBlockReadsTheWorkerCluster(t *testing.T) {
	t.Parallel()
	withWorkers := func(old, new string) string {
		t.Helper()
		block := actorsWorkers
		if old != "" {
			if !strings.Contains(block, old) {
				t.Fatalf("the workers block holds no %q to replace", old)
			}
			block = strings.Replace(block, old, new, 1)
		}
		return actorsFile(t, "    env:\n", block+"    env:\n")
	}
	plain, err := LoadForValidation(writeConfigFile(t, actorsFile(t, "", "")), noEnv)
	if err != nil || plain.Runtime.Actors.Workers != nil {
		t.Fatalf("a block with no workers: Workers = %+v, %v, want nil", plain.Runtime.Actors.Workers, err)
	}
	cfg, err := LoadForValidation(writeConfigFile(t, withWorkers("", "")), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	want := &ActorWorkers{
		Kubeconfig: "/etc/legion/workers/kubeconfig", Context: "substrate", Namespaces: []string{"ate-workers", "stg-workers"},
		CrashSubscription: "projects/theorem-agent-staging/subscriptions/legion-smoke-actor-crashes",
	}
	if got := cfg.Runtime.Actors.Workers; !reflect.DeepEqual(got, want) {
		t.Fatalf("Workers = %+v, want %+v", got, want)
	}
	inCluster, err := LoadForValidation(writeConfigFile(t, withWorkers("      kubeconfig: /etc/legion/workers/kubeconfig\n      context: substrate\n", "")), noEnv)
	if err != nil || inCluster.Runtime.Actors.Workers.Kubeconfig != "" {
		t.Fatalf("a block naming no kubeconfig: %+v, %v, want the daemon's in-cluster credentials", inCluster.Runtime.Actors.Workers, err)
	}
	noCrashes, err := LoadForValidation(writeConfigFile(t, withWorkers("      crash_subscription: projects/theorem-agent-staging/subscriptions/legion-smoke-actor-crashes\n", "")), noEnv)
	if err != nil || noCrashes.Runtime.Actors.Workers.CrashSubscription != "" {
		t.Fatalf("a block naming no crash subscription: %+v, %v, want no crash reader", noCrashes.Runtime.Actors.Workers, err)
	}
	for _, tc := range []struct{ name, old, new, want string }{
		{"an unknown key", "      context: substrate\n", "      context: substrate\n      node_pool: stg-mvm-8g\n", "unknown key runtime.actors.workers.node_pool"},
		{"a context with no kubeconfig", "      kubeconfig: /etc/legion/workers/kubeconfig\n", "", "workers.context names a context, and the block names no kubeconfig"},
		{"a relative kubeconfig", "/etc/legion/workers/kubeconfig", "workers/kubeconfig", "runtime.actors.workers.kubeconfig must be a clean absolute path"},
		{"no namespaces", "      namespaces: [ate-workers, stg-workers]\n", "", "runtime.actors.workers.namespaces is required"},
		{"an empty namespace list", "[ate-workers, stg-workers]", "[]", "runtime.actors.workers.namespaces names no namespace"},
		{"a namespace that is no DNS label", "stg-workers", "Stg_Workers", `names "Stg_Workers", which is not a namespace name`},
		{"a namespace named twice", "stg-workers", "ate-workers", `names "ate-workers", which is not a namespace name, or names it twice`},
		{"a subscription that is no full name", "projects/theorem-agent-staging/subscriptions/legion-smoke-actor-crashes", "legion-smoke-actor-crashes", "which is not a Pub/Sub subscription's full name"},
		{"a workers block that is no mapping", actorsWorkers, "    workers: [ate-workers]\n", "runtime.actors.workers must be a mapping"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, withWorkers(tc.old, tc.new)), noEnv)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadForValidation = %v, want an error naming %q", err, tc.want)
			}
		})
	}
}
