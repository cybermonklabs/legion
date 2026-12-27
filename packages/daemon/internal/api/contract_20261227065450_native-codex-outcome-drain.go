package api

// 20261227065450 native-codex-outcome-drain: a claim whose recorded session runs on native Codex
// is served on the secret form of `POST /legion/v1/claims/turn-outcome` while its plugin speaks
// another contract than the daemon's, whether or not its automatic refresh is held. No request,
// answer or state shape changes.
//
// A native Codex plugin built before #14550 stops its process on a refused turn outcome, so the
// stale `409` that entry 20261224000500 (stale-plugin-drain) kept on this route ended the
// background work that entry preserves.
//
// The claim's machine compares the report with the claim before it records the outcome: it
// refuses another secret, another session, a backend that is no longer Codex or a launch that
// records no process with `403` claim.InvalidSecret, and another generation with `409`
// claim.StaleGeneration, and records nothing. An admitted report is recorded as any other: the
// same `200` with `refusedRun` and `failed`, the same outcome window, the same reading of a
// repeated report, and the same rules for a carried task and a provider error. A body the route
// cannot decode is refused `400` naming why, where it was refused the stale `409`.
//
// An outcome reports no background work, so it ends no hold of the refresh. The boot-token form
// of the route, and its secret form from a claim on any other backend, are answered as before.
// Every code is one the route already answers, so this entry does not move DaemonAPIFloor.
const nativeCodexOutcomeDrainContract = 20261227065450

func init() {
	registerEntry(contractEntry{id: nativeCodexOutcomeDrainContract, slug: "native-codex-outcome-drain"})
}
