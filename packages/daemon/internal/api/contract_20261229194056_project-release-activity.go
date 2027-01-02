package api

// The project release waits for live claim activity until its bound. The release report has no
// checkout inspection or role ask fields, and gives legacy deletions the outcome deleted. A shim
// of this entry or above answers no `read-unpushed` frame: it passes one from an older daemon to
// Oh My Pi as a frame it does not know, and that daemon reads Oh My Pi's refusal as a workspace it
// did not read. From this entry no part of a pod reads its workspace for the daemon. A launcher
// states no `readsWorkspace` in its hello, so an older daemon counts it as a launcher that reads
// no workspace and sends it no `workspace-work` frame. A shim passes a `workspace-work` frame from
// an older daemon to Oh My Pi as a frame it does not know, and that daemon reads Oh My Pi's
// refusal as a shim that cannot read the workspace. The `merged_heads` pod drift kind is gone; the
// daemon only logged a drift kind and stored none.
const projectReleaseActivityContract = 20261229194056

func init() {
	registerEntry(contractEntry{id: projectReleaseActivityContract, slug: "project-release-activity"})
}
