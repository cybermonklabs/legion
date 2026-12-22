//go:build e2e

package daemon

import (
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// The issue-clone live proof (scripts/e2e/shared-clone-kind.sh, whose driver is
// shared_clone_live_test.go, built with -tags e2e) writes its legion.yaml and builds its Sandbox
// runtime with what is here and in burstable_kind_test.go.

// sharedCloneLiveRepository is public, so the pods' workspace-init and repository cache clone it
// without GitHub asking for the placeholder provisioning token. Its default branch is master. It
// is the runtime's cache set (burstableLiveRuntime), so the first pod's launch makes its repository
// cache, and the second pod, launched once that cache is Ready, fills its clone from the cache's
// tar.
var sharedCloneLiveRepository = ghrepo.MustParse("tmux/tmux")

// sharedCloneLiveResources is the proof's runtime.kubernetes reservations, sized so two issue pods
// and the repository cache fit on the one node of a kind cluster on a GitHub-hosted runner (4 CPUs,
// 16 GiB) beside the control plane and Agent Sandbox's controller: the daemon's defaults reserve 2
// CPUs and 8Gi for each issue pod. The agent is a sleep stub, so the pods need little but the
// provision's git and jj.
const sharedCloneLiveResources = `    resources:
      issue: {cpu: 2, cpu_request: 500m, memory: 4Gi, memory_request: 2Gi, ephemeral_storage: 20Gi, ephemeral_storage_request: 2Gi}
    repository_cache:
      resources: {cpu: 1, memory: 2Gi, ephemeral_storage: 4Gi, ephemeral_storage_request: 1Gi}
`
