//go:build e2e

package daemon

import "github.com/sjawhar/legion/daemon/internal/ghrepo"

// Use a public repository so the provision does not require a real GitHub App token.
var sharedCloneLiveRepository = ghrepo.MustParse("tmux/tmux")

// Both issue pods must fit beside the control plane and Agent Sandbox controller on a hosted runner.
const sharedCloneLiveResources = `    resources:
      issue: {cpu: 2, cpu_request: 500m, memory: 4Gi, memory_request: 2Gi, ephemeral_storage: 20Gi, ephemeral_storage_request: 2Gi}
`
