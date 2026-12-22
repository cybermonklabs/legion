package shimwire

const (
	TypeWorkspaceMoveWindow = "workspace_move_window"
	TypeWorkspaceMove       = "workspace_move"
	TypeWorkspaceMoved      = "workspace_moved"
)

// WorkspaceMoveWindow asks the daemon for a pod-wide idle boundary.
type WorkspaceMoveWindow struct {
	Issue        string `json:"issue"`
	UpperEntries uint64 `json:"upper_entries"`
}

// WorkspaceMove grants the boundary until the launcher reports WorkspaceMoved.
type WorkspaceMove struct{}

// WorkspaceMoved ends the boundary, including a skipped or refused move. An empty commit means
// no base moved; the launcher's log names the refusal.
type WorkspaceMoved struct {
	Commit  string  `json:"commit"`
	Seconds float64 `json:"seconds"`
	Carried uint64  `json:"carried"`
}

func (WorkspaceMoveWindow) FrameType() string { return TypeWorkspaceMoveWindow }
func (WorkspaceMove) FrameType() string       { return TypeWorkspaceMove }
func (WorkspaceMoved) FrameType() string      { return TypeWorkspaceMoved }
func (f WorkspaceMoveWindow) MarshalJSON() ([]byte, error) {
	type plain WorkspaceMoveWindow
	return marshalFrame(TypeWorkspaceMoveWindow, plain(f))
}
func (f WorkspaceMove) MarshalJSON() ([]byte, error) {
	return marshalFrame(TypeWorkspaceMove, struct{}{})
}
func (f WorkspaceMoved) MarshalJSON() ([]byte, error) {
	type plain WorkspaceMoved
	return marshalFrame(TypeWorkspaceMoved, plain(f))
}
