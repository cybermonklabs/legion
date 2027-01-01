package runtime

import "github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"

const OMPWorkerSettingsFile = "omp-worker-settings.yml"

// NoSettingsFile is a PI_CONFIG_FILES that names no file. Oh My Pi fills an empty one from an .env
// file, the checkout's first.
const NoSettingsFile = ":"

// OMPWorkerSettingsYAML holds what the daemon sets for every agent it starts on Oh My Pi. It is the
// first overlay of a launch, so a file of the operator's or the role's list that names a key wins, and
// Oh My Pi's own config.yml does not.
//
// Oh My Pi 19.9 asks a model for the intent of a tool call only in a terminal, and Dispatch's live
// view titles the call with it. It asks a person about a tool call that a model writes as text, and
// no person sits at an agent. And it lets one Oh My Pi process of a user read another's output and
// start a turn in it, of which the daemon would not know.
//
// The two background keys are for a pod that an earlier worker image made: Oh My Pi 18 runs there,
// and 19.9 has no such settings.
const OMPWorkerSettingsYAML = `tools:
  intentTracing: true
  textToolCalls: false
task:
  crossInstance: false
bash:
  autoBackground:
    enabled: true
eval:
  autoBackground:
    enabled: true
`

// WriteOMPWorkerSettings stages OMPWorkerSettingsYAML for a launch on Oh My Pi and returns the file's
// path, which is empty for a launch on another program.
func WriteOMPWorkerSettings(stateDir string, spec SpawnSpec, modes paneuser.Modes) (string, error) {
	if Of(spec.Backend) != BackendOmp {
		return "", nil
	}
	return WriteSecretFile(stateDir, ClaimFile(spec.Claim, OMPWorkerSettingsFile), "Oh My Pi worker settings", OMPWorkerSettingsYAML, modes)
}
