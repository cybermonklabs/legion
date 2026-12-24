package shimwire

const TypeLauncherProbe = "launcher_probe"
const TypeLauncherProbeResult = "launcher_probe_result"

// LauncherProbe selects the built-in image compatibility check. It has no
// executable, arbitrary arguments, environment, or working-directory fields.
type LauncherProbe struct {
	ID               string `json:"id"`
	DaemonAPIVersion int    `json:"daemonApiVersion"`
}

func (LauncherProbe) FrameType() string { return TypeLauncherProbe }
func (f LauncherProbe) MarshalJSON() ([]byte, error) {
	type plain LauncherProbe
	return marshalFrame(f.FrameType(), plain(f))
}

type LauncherProbeResult struct {
	ID     string `json:"id"`
	Output string `json:"output,omitempty"`
	Error  string `json:"error,omitempty"`
}

func (LauncherProbeResult) FrameType() string { return TypeLauncherProbeResult }
func (f LauncherProbeResult) MarshalJSON() ([]byte, error) {
	type plain LauncherProbeResult
	return marshalFrame(f.FrameType(), plain(f))
}
