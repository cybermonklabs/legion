package shimwire

import "fmt"

const (
	TypeLauncherFreeze       = "launcher_freeze"
	TypeLauncherThaw         = "launcher_thaw"
	TypeLauncherFreezeResult = "launcher_freeze_result"
)

// LauncherFreeze asks a launcher to stop every process of the role's running generation where it
// stands, with SIGSTOP, until a LauncherThaw, a LauncherStop, the end of the daemon connection that
// sent it, or BoundMs after it, whichever comes first. A launcher that says Freezes in its hello
// takes it; any other reads it as a command it does not know.
type LauncherFreeze struct {
	ID         string `json:"id"`
	Generation uint64 `json:"generation"`
	BoundMs    int    `json:"boundMs"`
}

// LauncherThaw continues, with SIGCONT, every process of a generation a LauncherFreeze stopped. A
// generation that is not frozen, or no longer runs, has nothing to thaw, which is no failure.
type LauncherThaw struct {
	ID         string `json:"id"`
	Generation uint64 `json:"generation"`
}

// LauncherFreezeResult answers a LauncherFreeze or a LauncherThaw by its id.
type LauncherFreezeResult struct {
	ID    string `json:"id"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

func (LauncherFreeze) FrameType() string       { return TypeLauncherFreeze }
func (LauncherThaw) FrameType() string         { return TypeLauncherThaw }
func (LauncherFreezeResult) FrameType() string { return TypeLauncherFreezeResult }

func (f LauncherFreeze) MarshalJSON() ([]byte, error) {
	type plain LauncherFreeze
	return marshalFrame(TypeLauncherFreeze, plain(f))
}

func (f LauncherThaw) MarshalJSON() ([]byte, error) {
	type plain LauncherThaw
	return marshalFrame(TypeLauncherThaw, plain(f))
}

func (f LauncherFreezeResult) MarshalJSON() ([]byte, error) {
	type plain LauncherFreezeResult
	return marshalFrame(TypeLauncherFreezeResult, plain(f))
}

// Validate refuses a freeze with no id, no generation or no bound after which it ends by itself.
func (f LauncherFreeze) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_freeze carries no id", ErrMalformedFrame)
	case f.Generation == 0:
		return fmt.Errorf("%w: launcher_freeze carries no generation", ErrMalformedFrame)
	case f.BoundMs <= 0:
		return fmt.Errorf("%w: launcher_freeze boundMs is %d", ErrMalformedFrame, f.BoundMs)
	}
	return nil
}

// Validate refuses a thaw with no id or no generation.
func (f LauncherThaw) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_thaw carries no id", ErrMalformedFrame)
	case f.Generation == 0:
		return fmt.Errorf("%w: launcher_thaw carries no generation", ErrMalformedFrame)
	}
	return nil
}
