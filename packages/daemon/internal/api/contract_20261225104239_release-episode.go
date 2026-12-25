package api

// 20261225104239 release-episode: a project release is an episode that holds the project's starts
// only while it is active, not until the daemon's next boot. `POST /legion/v1/operator/project/release`
// no longer answers 409 `PROJECT_PAUSED` while an operator pause stands: it records and runs the
// release, and the pause stays open. A `POST` while a release is active answers that release and starts
// no other; once it has ended, a `POST` starts a new release. Both doors' pause routes still answer 409
// `PROJECT_RELEASING` while a release is active. The `PROJECT_RELEASED` refusals end
// api.ProjectReleaseHeldSentence, now "the project release holds every start while it is active". A
// stopped claim's `bootStarts` keeps its key and type in the release body and in the state's
// `projectRelease`: it says that the claim is eligible to start again when the release ends, on the
// session it kept, unless a project pause holds it. A boot still sets `endedBy` to `boot` on a release
// that was active. No body gains or loses a key, so this entry changes no answer's shape.
const releaseEpisodeContract = 20261225104239

func init() {
	registerEntry(contractEntry{id: releaseEpisodeContract, slug: "release-episode"})
}
