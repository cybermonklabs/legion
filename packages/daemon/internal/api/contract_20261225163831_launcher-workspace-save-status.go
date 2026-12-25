package api

// The launcher advertises readsWorkspaceSave when it can answer workspace-save-status.
// The daemon checks that capability before sending the frame to the launcher of the pod it is releasing.
const launcherWorkspaceSaveStatusContract = 20261225163831

func init() {
	registerEntry(contractEntry{id: launcherWorkspaceSaveStatusContract, slug: "launcher-workspace-save-status"})
}
