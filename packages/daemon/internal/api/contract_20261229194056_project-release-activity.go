package api

// The project release waits for live claim activity until its bound. The release report has no
// checkout inspection or role ask fields, and gives legacy deletions the outcome deleted. A shim
// of this entry or above answers no `read-unpushed` frame: it passes one from an older daemon to
// Oh My Pi as a frame it does not know, and that daemon reads Oh My Pi's refusal as a workspace it
// did not read.
const projectReleaseActivityContract = 20261229194056

func init() {
	registerEntry(contractEntry{id: projectReleaseActivityContract, slug: "project-release-activity"})
}
