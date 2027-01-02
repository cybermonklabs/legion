package api

// 20270102043507 release-from-pause: a project pause and a project release no longer refuse each
// other. `POST /legion/v1/operator/project/release` releases a paused project, and both doors' pause
// routes take a pause while a release runs: neither answers 409 for the other. While a release runs,
// both doors' resume routes answer 409 `PROJECT_RELEASING`, the Failure body alone, and the pause
// stands. The release's request takes `pause`, the id of a pause, which starts the release only if it
// is the project's open pause by the operator. The route answers 409 `PROJECT_PAUSE_MISMATCH` where it
// is not, with the `pause` that stands where one does, and 409 `PROJECT_RELEASE_ALREADY_RAN` where this
// process's release finished with no such pause open. Both record, stop and delete nothing. A boot goes
// on with a release that runs, under its id, and neither a boot nor the finish of a release ends the
// pause. An earlier daemon refuses the key with 400 and releases nothing.
const releaseFromPauseContract = 20270102043507

func init() {
	registerEntry(contractEntry{id: releaseFromPauseContract, slug: "release-from-pause"})
}
