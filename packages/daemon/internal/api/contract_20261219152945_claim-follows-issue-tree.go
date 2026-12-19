package api

// 20261219152945 claim-follows-issue-tree: a request that starts a claim that runs nothing — the
// controller's `resume_agent` (`POST /legion/v1/agents/resume`), `retry`
// (`POST /legion/v1/agents/retry`) and `fresh_session` (`POST /legion/v1/claims/fresh-session`),
// and the operator's `legion claims resume`, `retry` and `retry --fresh-session` — first re-points
// a claim that still names a tree its issue has left to the tree the issue's record stands in,
// where that tree runs, keeping its session. The agent starts there, the claim the answer reports
// names that tree, and every grant the agent mints (`POST /legion/v1/grants`, which names the tree
// the claim names) carries it, so `release_children` and `sign_off`, which scope by the grant's
// tree, take its issues there. A claim that runs a process, one whose issue did not move, and one
// whose issue's tree does not run yet (a root waiting in the line for its promotion) start where
// they stand, as before. The old tree's suspend that a release's adoption queues re-points the
// member's claims the same way once it has stopped them, so `legion claims list` and `read_state`
// show them in the tree that took the member. Why: a release that adopts a member out of a parked
// tree leaves the member admitted, and nothing started its roles in the new tree before its first
// phase, so its architect's resume or retry brought it back in the old tree, and its grants were
// refused 403 ISSUE_OUTSIDE_TREE for the issues of the tree it now works in (INFRA-7180). No
// request or answer shape changes, and no value table widens.
const claimFollowsIssueTreeContract = 20261219152945

func init() {
	registerEntry(contractEntry{id: claimFollowsIssueTreeContract, slug: "claim-follows-issue-tree"})
}
