package api

// 20261229091934 release-without-workspace-inspection: worker shims and launchers
// no longer serve workspace-work or read-unpushed. The daemon uses reported
// activity and the project's authorized release bound. Project releases ask no
// worker to push or reply. Ready-for-update still acknowledges a claim's current
// pod-update round. New release results leave the optional checkout fields
// unset and use the existing deleted outcome. Older stored release results still
// carry the outcome and evidence that they recorded.
const releaseWithoutWorkspaceInspectionContract = 20261229091934

func init() {
	registerEntry(contractEntry{id: releaseWithoutWorkspaceInspectionContract, slug: "release-without-workspace-inspection"})
}
