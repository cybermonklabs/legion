package api

// 20261215031312 gh-session-rest-budget-removed: panePairs (runtime/tmux) and mainEnvironment
// (runtime/sandbox) no longer tell any role, the project controller included,
// LEGION_GH_SESSION_REST_BUDGET, which 20261205030037 added, and neither runtime owns the name
// any more, so pane_env, pod.env, a launch spec and provider_keys refuse it no longer. legion gh
// limits and refuses no agent session's REST calls to api.github.com for their number, since
// Legion sets no limit on an agent's GitHub calls; it still counts each call on its
// legion_gh_calls line, and its ETag cache still revalidates each eligible read. A role's
// environment is part of the daemon API contract (version.go), so this adds an entry although no
// HTTP request, answer or settings shape changes.
// A worker of an earlier release that keeps the budget, launched by this daemon, is told nothing
// and keeps to its built-in default of 1,500 REST calls an hour. A worker of this release reads no
// such variable, so the value an earlier daemon tells it changes nothing. No pod made by an
// earlier daemon breaks under this one, so DaemonAPIFloor does not move.
const ghSessionRestBudgetRemovedContract = 20261215031312

func init() {
	registerEntry(contractEntry{id: ghSessionRestBudgetRemovedContract, slug: "gh-session-rest-budget-removed"})
}
