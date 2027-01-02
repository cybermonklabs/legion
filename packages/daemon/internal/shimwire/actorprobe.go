package shimwire

import (
	"fmt"
	"strings"
)

const (
	TypeLauncherProbeImage       = "launcher_probe_image"
	TypeLauncherProbeImageResult = "launcher_probe_image_result"
)

// MaxProbeImageOutputBytes bounds the output launcher_probe_image_result carries, so that the
// result fits one frame with its base64: a launcher whose run printed more sends the first of it
// and Cut, and the daemon's judge takes the run as one with no verdict.
const MaxProbeImageOutputBytes = 512 << 10

// LauncherProbeImage asks an actor's launcher, on its actor link, to run the image's own `legion
// probe-image` and to answer its output: the launcher runs its own executable with `probe-image`,
// Args, and `--role-namespaces` of a fresh directory of its own, in a fresh working directory, with
// its own environment and Env (NAME=value, which wins over the launcher's), and stops it once
// BudgetMs has passed. The daemon sends it only to a launcher whose hello says ProbesImage, and
// only on a link acknowledged with ActorFrames: a launcher without it ends the connection at an
// unknown frame.
type LauncherProbeImage struct {
	ID       string   `json:"id"`
	Args     []string `json:"args"`
	Env      []string `json:"env,omitempty"`
	BudgetMs int64    `json:"budgetMs"`
}

// LauncherProbeImageResult answers LauncherProbeImage of the same ID. ExitCode is the run's exit
// code, or -1 for a run that did not exit on its own; Ended says how it ended, as "exit status 1",
// "signal: killed" or the budget that stopped it. Output is what the run wrote to its stdout and
// stderr, in the order it wrote it, up to MaxProbeImageOutputBytes, and Cut says that more was
// left. Error, with no other field, says that the launcher could not run the probe at all.
type LauncherProbeImageResult struct {
	ID       string `json:"id"`
	ExitCode int    `json:"exitCode"`
	Ended    string `json:"ended,omitempty"`
	Output   []byte `json:"output,omitempty"`
	Cut      bool   `json:"cut,omitempty"`
	Error    string `json:"error,omitempty"`
}

func (LauncherProbeImage) FrameType() string       { return TypeLauncherProbeImage }
func (LauncherProbeImageResult) FrameType() string { return TypeLauncherProbeImageResult }

func (f LauncherProbeImage) MarshalJSON() ([]byte, error) {
	type plain LauncherProbeImage
	return marshalFrame(TypeLauncherProbeImage, plain(f))
}

func (f LauncherProbeImageResult) MarshalJSON() ([]byte, error) {
	type plain LauncherProbeImageResult
	return marshalFrame(TypeLauncherProbeImageResult, plain(f))
}

// Validate refuses a request with no id, no arguments or no positive budget, and a variable that
// is not NAME=value.
func (f LauncherProbeImage) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_probe_image carries no id", ErrMalformedFrame)
	case len(f.Args) == 0:
		return fmt.Errorf("%w: launcher_probe_image carries no arguments", ErrMalformedFrame)
	case f.BudgetMs <= 0:
		return fmt.Errorf("%w: launcher_probe_image budget is %d ms", ErrMalformedFrame, f.BudgetMs)
	}
	for i, pair := range f.Env {
		if name, _, ok := strings.Cut(pair, "="); !ok || name == "" {
			return fmt.Errorf("%w: launcher_probe_image variable %d is not NAME=value", ErrMalformedFrame, i)
		}
	}
	return nil
}

// Validate refuses a result with no id, and one whose output passes MaxProbeImageOutputBytes.
func (f LauncherProbeImageResult) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_probe_image_result carries no id", ErrMalformedFrame)
	case len(f.Output) > MaxProbeImageOutputBytes:
		return fmt.Errorf("%w: launcher_probe_image_result carries %d bytes of output, limit %d", ErrMalformedFrame, len(f.Output), MaxProbeImageOutputBytes)
	}
	return nil
}
