package api

// 20261225131748 final-workspace-save: an activity report may carry the result of a final
// workspace save that vwsd did not record. The daemon keeps it on the claim as a receipt; no
// daemon decision reads it yet (project release reads the launcher's live save status instead).
const finalWorkspaceSaveContract = 20261225131748

func init() {
	registerEntry(contractEntry{id: finalWorkspaceSaveContract, slug: "final-workspace-save"})
}
