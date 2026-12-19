package api

// 20261217020519 save-gate: under the Kubernetes runtime, a Claude launch whose pod keeps no volume
// and whose session store is in the database gains LEGION_CLAUDE_SAVE_GATE=1 in its start
// command's environment (`claudelaunch.SaveGateVariable`, mainEnvironment), and the image's
// `legion launcher` writes `<transcript>.legion-saved-len` after each committed save of the
// transcript and after its restore (`claudelaunch.SavedLengthSuffix`). The image's
// `legion claude-bridge` reads the variable and then counts a transcript row as durable, and sends
// the settled line at which claude-envoy posts the written receipt, only once that saved length
// covers the row, since the next pod restores the transcript from the save alone. A bridge before
// this entry ignores the variable and keeps settling at its own fsync; an image at this
// entry under a daemon before it is told no gate and behaves the same. No launcher before it
// writes the length, so the image probe refuses an image older than this daemon, whose bridge
// would wait on a file that never comes. tmux panes and pods that keep their volume are unchanged.
// This change adds no store migration.
const saveGateContract = 20261217020519

func init() {
	registerEntry(contractEntry{id: saveGateContract, slug: "save-gate"})
}
