package api

// The project release waits for live claim activity until its bound. The release report has no
// checkout inspection or role ask fields, and gives legacy deletions the outcome deleted.
const projectReleaseActivityContract = 20261229194056

func init() {
	registerEntry(contractEntry{id: projectReleaseActivityContract, slug: "project-release-activity"})
}
