package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

// runtime.kubernetes.warm_volumes reaches sandbox.Options as it is set, which is what has the
// runtime make a new issue pod's volume from its repository's warm snapshot, and the key left out
// hands the runtime none.
func TestWarmVolumesReachTheSandboxRuntime(t *testing.T) {
	t.Parallel()
	cfg := config.Config{Project: "TEST", Projects: map[string]config.Project{"TEST": {}}}
	for _, on := range []bool{true, false} {
		k := config.Kubernetes{
			Namespace: "legion", Image: "ghcr.io/cybermonklabs/legion-worker@sha256:" + strings.Repeat("a", 64),
			StorageClass: "gp2", IssueVolume: "50Gi", Resources: config.DefaultResources(), RepositoryCache: config.DefaultRepositoryCache(),
			WarmVolumes: on,
		}
		opts, err := sandboxOptions(cfg, k, "test", sandbox.DispatchCredential{}, lookup(nil), quietLogger())
		if err != nil {
			t.Fatalf("sandboxOptions: %v", err)
		}
		if opts.WarmVolumes != on {
			t.Errorf("runtime.kubernetes.warm_volumes %t reaches Options.WarmVolumes as %t", on, opts.WarmVolumes)
		}
	}
}

// runtime.kubernetes.roles_during_fill reaches sandbox.Options as it is set, which is what has the
// runtime start a new issue pod's roles container beside its workspace-init, and the key left out
// hands the runtime none.
func TestRolesDuringFillReachesTheSandboxRuntime(t *testing.T) {
	t.Parallel()
	cfg := config.Config{Project: "TEST", Projects: map[string]config.Project{"TEST": {}}}
	for _, on := range []bool{true, false} {
		k := config.Kubernetes{
			Namespace: "legion", Image: "ghcr.io/cybermonklabs/legion-worker@sha256:" + strings.Repeat("a", 64),
			StorageClass: "gp2", IssueVolume: "50Gi", Resources: config.DefaultResources(), RepositoryCache: config.DefaultRepositoryCache(),
			RolesDuringFill: on,
		}
		opts, err := sandboxOptions(cfg, k, "test", sandbox.DispatchCredential{}, lookup(nil), quietLogger())
		if err != nil {
			t.Fatalf("sandboxOptions: %v", err)
		}
		if opts.RolesDuringFill != on {
			t.Errorf("runtime.kubernetes.roles_during_fill %t reaches Options.RolesDuringFill as %t", on, opts.RolesDuringFill)
		}
	}
}
