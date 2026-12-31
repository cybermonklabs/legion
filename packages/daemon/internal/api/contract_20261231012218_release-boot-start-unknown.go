package api

import "slices"

// 20261231012218 release-boot-start-unknown: each line of a claim a project release stopped
// (ReleasedClaim, in `projectRelease.result.claims` of `GET /legion/v1/state` and in the body of
// `GET`/`POST /legion/v1/operator/project/release`) gains `bootStartUnknown`, true where the release
// cannot tell whether the next boot starts the claim: admission decides when the issue's task roster
// starts it, Dispatch decides the worker of the task it opens, a task import of the issue that the
// daemon has still to finish decides it, or the release could not read the claims' next start at its
// end. `bootStarts` is then false, and `detail` gives the reason. Before
// this entry such a line carried `bootStarts` false alone, which `legion project release` printed as
// "the next boot does not start it". The `legion` command, built from the daemon's own commit, prints
// such a line "(whether the next boot starts it is not known)".
//
// `GET /legion/v1/state` serves a caller whose contract is below this entry the line without the
// key (withoutBootStartUnknown, this entry's band), the body its own contract's record describes.
// The operator release routes serve the key to every caller. `packages/contracts/src/legion-api.ts`
// reads the key as optional. No route, request field or enumerated field moves.
const releaseBootStartUnknownContract = 20261231012218

func init() {
	registerEntry(contractEntry{
		id: releaseBootStartUnknownContract, slug: "release-boot-start-unknown",
		bands: []stateNarrowing{
			{contract: releaseBootStartUnknownContract, state: withoutBootStartUnknown,
				dropped: "projectRelease.result.claims.*.bootStartUnknown"},
		},
	})
}

func withoutBootStartUnknown(state State) (State, bool) {
	if state.ProjectRelease == nil || !slices.ContainsFunc(state.ProjectRelease.Result.Claims, func(line ReleasedClaim) bool {
		return line.BootStartUnknown
	}) {
		return state, state.ProjectRelease == nil
	}
	release := *state.ProjectRelease
	release.Result.Claims = slices.Clone(release.Result.Claims)
	for i := range release.Result.Claims {
		release.Result.Claims[i].BootStartUnknown = false
	}
	state.ProjectRelease = &release
	return state, true
}
