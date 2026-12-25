package runtime

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// OMPWorkerSettingsEnv tells the worker shim to add the issue role's settings.
const OMPWorkerSettingsEnv = "LEGION_OMP_WORKER_SETTINGS"

// UsesOMPWorkerSettings identifies issue roles whose Oh My Pi may background Python calls.
func (s SpawnSpec) UsesOMPWorkerSettings() bool {
	return s.Role != claim.RoleController && Of(s.Backend) == BackendOmp
}

// OMPWorkerSettings gives the child a private overlay and returns its cleanup function.
func OMPWorkerSettings(env []string) ([]string, func(), error) {
	const variable = "PI_CONFIG_FILES"
	dir := cmp.Or(shimwire.EnvValue(env, "TMPDIR"), os.TempDir())
	if strings.ContainsRune(dir, filepath.ListSeparator) {
		return nil, nil, fmt.Errorf("Oh My Pi's worker settings directory %q contains the PI_CONFIG_FILES separator", dir)
	}
	file, err := os.CreateTemp(dir, "legion-omp-worker-*.yml")
	if err != nil {
		return nil, nil, fmt.Errorf("create Oh My Pi worker settings: %w", err)
	}
	cleanup := func() { _ = os.Remove(file.Name()) }
	_, writeErr := file.WriteString("eval:\n  autoBackground:\n    enabled: true\n")
	if err := errors.Join(writeErr, file.Close()); err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("write Oh My Pi worker settings: %w", err)
	}
	files := file.Name()
	if previous := shimwire.EnvValue(env, variable); previous != "" {
		files = previous + string(filepath.ListSeparator) + files
	}
	return append(shimwire.WithoutEnv(env, variable, OMPWorkerSettingsEnv), variable+"="+files), cleanup, nil
}
