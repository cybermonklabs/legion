package shimwire

const (
	TypeLauncherEndChildren   = "launcher_end_children"
	TypeLauncherChildrenEnded = "launcher_children_ended"
)

type LauncherEndChildren struct {
	ID            string `json:"id"`
	ActivationUID string `json:"activationUid"`
}

func (LauncherEndChildren) FrameType() string { return TypeLauncherEndChildren }
func (f LauncherEndChildren) MarshalJSON() ([]byte, error) {
	type plain LauncherEndChildren
	return marshalFrame(f.FrameType(), plain(f))
}

type LauncherChildrenEnded struct {
	ID            string `json:"id"`
	ActivationUID string `json:"activationUid"`
	Error         string `json:"error,omitempty"`
}

func (LauncherChildrenEnded) FrameType() string { return TypeLauncherChildrenEnded }
func (f LauncherChildrenEnded) MarshalJSON() ([]byte, error) {
	type plain LauncherChildrenEnded
	return marshalFrame(f.FrameType(), plain(f))
}
