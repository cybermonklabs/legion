package api

// 20261210095826 stale-plugin-drain: a claim whose plugin speaks another contract than the
// daemon's is served on `POST /legion/v1/claims/ready` and `POST /legion/v1/claims/activity`, and
// its re-registration is accepted while its automatic refresh waits for the work its process
// reported. No request, answer or state shape changes, and deployed clients read each answer
// without an update.
//
// The automatic refresh of such a claim, but for the project controller's, now waits until the
// claim's process reports that no background work of its own runs (supervise.ReplacementHold),
// so the report that the work has ended must reach the daemon, and the process must not stop on
// a refusal while the work runs: the plugin stops its process on a 4xx answer to the boot's
// `claims/register` or `claims/ready`. Below this entry both routes answered such a claim, in no
// turn, `409` with claim.StalePluginContract's sentence.
//
// `claims/ready` now answers such a claim as any other, 204, and the machine still holds the
// claim's task back from its process. `claims/activity` answers 204 for a report written or
// dropped as older than the one the claim's row holds; the report goes through the claim's
// machine, which refuses another session than the claim's and a launch the claim has left with
// `403` claim.InvalidSecret, and a report that says nothing runs raises the claim's refresh where
// the daemon's stale-plugin lane would raise it. A body either route cannot decode is refused
// `400` naming why, from such a claim as from any other, where it was refused the stale `409`. A
// re-registration while the refresh waits is answered 200 with a secret and relaunches nothing.
//
// Every other route keeps its stale refusal: `claims/exit`, the secret form of
// `claims/turn-outcome`, `claims/release-records`, `claims/owed`, the claim form of
// `POST /legion/v1/grants` and every route a grant bears, and the controller's stale checks. A
// claim in an update round, of a launch that installs no plugin, or of a daemon that can relaunch
// onto no plugin is answered as before. A claim in a turn was served before and still is, its
// activity report going through its machine as above. Every code is one the routes already
// answer, so the floor does not move: DaemonAPIFloor stays the state-read-credential entry
// (stateReadCredentialContract).
const stalePluginDrainContract = 20261210095826

func init() {
	registerEntry(contractEntry{id: stalePluginDrainContract, slug: "stale-plugin-drain"})
}
