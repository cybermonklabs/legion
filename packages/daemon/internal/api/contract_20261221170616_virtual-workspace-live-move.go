package api

// 20261221170616 virtual-workspace-live-move: a virtual pod's launcher polls vwsd once a minute
// and requests workspace_move_window {issue, upper_entries} at 10,000 upper entries. The daemon
// grants workspace_move {} only at a pod-wide idle boundary, holds the next turn of every role
// until workspace_moved {commit, seconds, carried}, and resumes the role generations afterwards.
// A skipped or refused move still completes the window. A BUSY refusal leaves the mount as it
// was and names the holder in the launcher log. An uncertain move or a failed jj base update
// refuses new starts rather than run roles on an inconsistent workspace.
//
// launcher_hello_ack gains workspaceMoves. An older daemon sends none, and the launcher asks
// it for no window. An older launcher asks for none, so a new daemon sends it no move frame.
// No daemon API response or durable table changes. The image probe pairs this daemon with the
// launcher that understands the new commands and runs jj behind the role's secret covers.
const virtualWorkspaceLiveMoveContract = 20261221170616

func init() {
	registerEntry(contractEntry{id: virtualWorkspaceLiveMoveContract, slug: "virtual-workspace-live-move"})
}
