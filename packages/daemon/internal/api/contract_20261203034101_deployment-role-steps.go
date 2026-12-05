package api

// 20261203034101 deployment-role-steps: the roles a deployment defines run steps of an issue's
// task, on the entry 20261202111020 deployment-roles, which serves the phase `step` and the role
// of the running step and ranks before this one in main's merge order. Such a role's agent
// completes its step with `POST /legion/v1/handoff/complete` and the verdict `pass` or `fail` and
// a commit, and no handoff record (`400 STEP_VERDICT_REQUIRED`); `VERDICT_ROLE_FORBIDDEN` now
// reads `only a tester or a role of the deployment reports a verdict`.
// `POST /legion/v1/phase/backward` takes such a role's grant, the target `step`, and one optional
// field, `returnTo` (api.PhaseBackwardRequest.ReturnTo), the place of the step the move returns
// to (below 1 `400 INVALID_RETURN_TO`; a place the workflow may not name, or a `to` that is not
// the phase that step runs as, `409 BACKWARD_REFUSED`). `fresh_session` and `compact` name the
// roles `architect, planner, implementer, tester, reviewer, merger, or a role of this deployment`,
// and so do the agent routes `POST /legion/v1/agents/stop`, `retry`, `suspend` and `resume` of the
// entry 20261125182642 agent-actions, which ranks before this one in main's merge order.
//
// Roll this release's worker image out before the deployment's first `roles` entry. The table of
// each role's git identity that every workflow role's launch carries (LEGION_ROLE_IDENTITIES, the
// entry 20261125161436 role-identities) holds each role the deployment defines beside Legion's
// six (the daemon's specs.roleIdentities). runtime.ReadRoleIdentities refuses the whole table when
// it holds a key claim.IsRole refuses, which in a `legion` whose claim.IsRole takes Legion's six
// alone is the key of each role the deployment defines. Such a `legion jj` then prints `legion jj:
// LEGION_ROLE_IDENTITIES is a table with "<role>", which is no role; the push runs with no author
// step`, and its push step re-authors no commit the push sends, for any role. A pod is built whole
// from the worker image pinned when it was launched, and only its update round replaces a live
// issue pod that runs another image. So once the deployment defines a role, a role launched into a
// pod built on an image of such a `legion` pushes with no author step until that round replaces the
// pod. Pin this release's worker image first, and add the first entry once the daemon's log names
// no issue pod still on another image (warnPodDrift: `runs image <image>, the configured image is
// <image>`).
//
// The entry adds no band and no enumerated row. `returnTo` is a field of a request a plugin sends,
// which this entry's fixture records under its `routes` and no table of the daemon holds a row for.
const deploymentRoleStepsContract = 20261203034101

func init() {
	registerEntry(contractEntry{id: deploymentRoleStepsContract, slug: "deployment-role-steps"})
}
