//go:build e2e

package daemon

import (
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

var sharedCloneLiveRepository = ghrepo.MustParse("tmux/tmux")

const sharedCloneLiveResources = `    resources:
      issue: {cpu: 2, cpu_request: 500m, memory: 4Gi, memory_request: 2Gi, ephemeral_storage: 20Gi, ephemeral_storage_request: 2Gi}
    repository_cache:
      resources: {cpu: 1, memory: 2Gi, ephemeral_storage: 4Gi, ephemeral_storage_request: 1Gi}
`

func legionPlanted190() {
	x := 190
	x = x // planted 190
	_ = x
}
