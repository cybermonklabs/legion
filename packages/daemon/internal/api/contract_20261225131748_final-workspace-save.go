package api

// 20261225131748 final-workspace-save: an activity report may carry the result of an
// unrecorded final workspace save so the daemon can tell which session still has work.
const finalWorkspaceSaveContract = 20261225131748

func init() {
	registerEntry(contractEntry{id: finalWorkspaceSaveContract, slug: "final-workspace-save"})
}
