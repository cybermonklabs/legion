package runtime

import "github.com/sjawhar/legion/daemon/internal/claim"

const (
	OMPWorkerSettingsFile = "omp-worker-settings.yml"
	OMPWorkerSettingsYAML = "eval:\n  autoBackground:\n    enabled: true\n"
)

// UsesOMPWorkerSettings identifies issue roles whose Oh My Pi may background Python calls.
func (s SpawnSpec) UsesOMPWorkerSettings() bool {
	return s.Role != claim.RoleController && Of(s.Backend) == BackendOmp
}
