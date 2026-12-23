package api

// 20261222232932 idle-release-removed: the daemon releases no issue pod that a claim holds for
// idle time any more, and arms no backstop. `POST /legion/v1/claims/release-records` is removed:
// the records it served were of that release and its wakes, and a plugin at this contract or
// above has no `read_release_records` tool. The route stays only to answer an older plugin's call
// with `410 ROUTE_REMOVED`, reading no body and changing nothing (removedReleaseRecordsRoute), so
// the release records' answer is served to no contract: this entry's record holds none, and the
// records below it keep the shape their readers were served. `GET /legion/v1/settings` serves no
// `runtime.kubernetes.idle_release` (`idle_minutes`, `backstop_minutes`).
//
// A pause no longer refuses with PAUSE_UNAVAILABLE for a configuration, and its refusal carries no
// `setting`: a pause holds on every runtime. The code stays for the one daemon that cannot hold a
// pause, one that runs no workflow and keeps no pause service, whose sentence says so. A claim's
// `suspendedBy` is never `released`: the value stays in its domain, since a value a contract
// admitted stays admitted, and no daemon at this contract writes it. The stranded move
// `releasedNoResume` is no longer served. No pause holds a pod after the project's resume, so the
// project release is refused only while the project is paused (releasePausedFailure), and its
// refusal carries no `heldPods`, the list the project release entry added to a PauseFailure.
const idleReleaseRemovedContract = 20261222232932

func init() {
	registerEntry(contractEntry{id: idleReleaseRemovedContract, slug: "idle-release-removed",
		removedRoutes: map[string]int{"POST /legion/v1/claims/release-records": idleReleaseRemovedContract}})
}
