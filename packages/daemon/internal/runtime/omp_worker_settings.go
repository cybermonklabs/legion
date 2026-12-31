package runtime

import "github.com/cybermonklabs/legion/packages/daemon/internal/claim"

const (
	OMPWorkerSettingsFile = "omp-worker-settings.yml"
	OMPWorkerSettingsYAML = `bash:
  autoBackground:
    enabled: true
eval:
  autoBackground:
    enabled: true
`
)

// UsesOMPWorkerSettings identifies issue roles that receive Oh My Pi's background settings.
func (s SpawnSpec) UsesOMPWorkerSettings() bool {
	return s.Role != claim.RoleController && Of(s.Backend) == BackendOmp
}
