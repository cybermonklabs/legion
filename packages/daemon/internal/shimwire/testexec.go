package shimwire

import "fmt"

const (
	TypeLauncherTestExec       = "launcher_test_exec"
	TypeLauncherTestExecResult = "launcher_test_exec_result"
)

// MaxTestExecStreamBytes bounds each of the stdout and the stderr that launcher_test_exec_result
// carries, so that the result fits one frame with its base64: a launcher whose command wrote more
// sends the first of it and says the stream was cut.
const MaxTestExecStreamBytes = 256 << 10

// LauncherTestExec asks an actor's launcher, PID 1 of the actor, to run Argv as its own child, in
// Dir or else the launcher's working directory, with the launcher's environment, and to stop it
// once TimeoutMs has passed. Only a build with the testhooks tag sends or runs it: the daemon sends
// it only to a launcher whose hello says ExecsTests, on a link acknowledged with ActorFrames.
type LauncherTestExec struct {
	ID        string   `json:"id"`
	Argv      []string `json:"argv"`
	Dir       string   `json:"dir,omitempty"`
	TimeoutMs int64    `json:"timeoutMs"`
}

// LauncherTestExecResult answers LauncherTestExec of the same ID. ExitCode is the command's exit
// code, or -1 for one that did not exit on its own; Ended says how it ended. Stdout and Stderr are
// what it wrote to each, up to MaxTestExecStreamBytes each, and StdoutCut and StderrCut say that
// more was left. Error, with no other field, says that the launcher could not run it at all.
type LauncherTestExecResult struct {
	ID        string `json:"id"`
	ExitCode  int    `json:"exitCode"`
	Ended     string `json:"ended,omitempty"`
	Stdout    []byte `json:"stdout,omitempty"`
	Stderr    []byte `json:"stderr,omitempty"`
	StdoutCut bool   `json:"stdoutCut,omitempty"`
	StderrCut bool   `json:"stderrCut,omitempty"`
	Error     string `json:"error,omitempty"`
}

func (LauncherTestExec) FrameType() string       { return TypeLauncherTestExec }
func (LauncherTestExecResult) FrameType() string { return TypeLauncherTestExecResult }

func (f LauncherTestExec) MarshalJSON() ([]byte, error) {
	type plain LauncherTestExec
	return marshalFrame(TypeLauncherTestExec, plain(f))
}

func (f LauncherTestExecResult) MarshalJSON() ([]byte, error) {
	type plain LauncherTestExecResult
	return marshalFrame(TypeLauncherTestExecResult, plain(f))
}

// Validate refuses a request with no id, no command or no positive timeout.
func (f LauncherTestExec) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_test_exec carries no id", ErrMalformedFrame)
	case len(f.Argv) == 0 || f.Argv[0] == "":
		return fmt.Errorf("%w: launcher_test_exec carries no command", ErrMalformedFrame)
	case f.TimeoutMs <= 0:
		return fmt.Errorf("%w: launcher_test_exec timeout is %d ms", ErrMalformedFrame, f.TimeoutMs)
	}
	return nil
}

// Validate refuses a result with no id, and one whose stdout or stderr passes
// MaxTestExecStreamBytes.
func (f LauncherTestExecResult) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_test_exec_result carries no id", ErrMalformedFrame)
	case len(f.Stdout) > MaxTestExecStreamBytes:
		return fmt.Errorf("%w: launcher_test_exec_result carries %d bytes of stdout, limit %d", ErrMalformedFrame, len(f.Stdout), MaxTestExecStreamBytes)
	case len(f.Stderr) > MaxTestExecStreamBytes:
		return fmt.Errorf("%w: launcher_test_exec_result carries %d bytes of stderr, limit %d", ErrMalformedFrame, len(f.Stderr), MaxTestExecStreamBytes)
	}
	return nil
}
