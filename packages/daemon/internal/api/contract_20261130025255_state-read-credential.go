package api

// 20261130025255 state-read-credential: `GET /legion/v1/state` (its
// observed view among it), `GET /legion/v1/issues/{key}/record` and `GET
// /legion/v1/issues/pod-release-records?issue=`, which answers records the state's issue carries
// under the state's read policy (entry 20261207043452), answer only a caller that
// presents a credential of this daemon, and refuse every other 403 before the state is read
// (stateReader, invalidStateReader): the operator's bearer (operator_token_file), the read-only
// bearer Dispatch's whole read presents (state_token_file, Options.StateToken), which opens no
// other route, or the secret a registration of this daemon issued, as the bearer, with the claim
// it was issued for in the request header `Legion-Claim` (stateClaimHeader): a role's own claim
// token, or the project's controller token for the controller's registration. A secret a later
// registration replaced, or one a claim no longer holds, is refused. Why: the routes answered
// anyone who reached them, so any pod in the namespace every project's daemon shares could read
// every project's issues, claims, repositories and intake records. The plugin of this contract
// sends the credential on both reads (`packages/pi-shared/src/daemon-client.ts`'s `StateReader`):
// a role its claim's, the controller its registration's. A plugin before this entry sends none and
// is refused until it is relaunched onto the daemon's own plugin, which this entry's number makes
// stale (the stale-plugin lane for an Oh My Pi role, the pod's update round for a Claude Code
// role); the refusal is immediate rather than warned first, since what it closes is a read of a
// private project's state. A caller's address and the contract it states choose the shape it is
// served, as before, and never whether it is served. `POST /legion/v1/claims/owed` no longer
// answers a claim the daemon has failed without the claim's secret: a failed claim holds none, so
// the route refuses it claim.InvalidSecret, as every caller that cannot prove its claim (owed.go's
// claimOwed); its answer of nothing owed stood on the unauthenticated state read this entry
// closes, and the reminder reads the refusal as a read that failed, which reminds no one. No key
// or value of any answer moves, so the entry adds no row to any table.
const stateReadCredentialContract = 20261130025255

func init() {
	registerEntry(contractEntry{id: stateReadCredentialContract, slug: "state-read-credential"})
}
