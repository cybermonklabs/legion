package api

// 20261205030037 gh-session-rest-budget: panePairs (runtime/tmux) and mainEnvironment
// (runtime/sandbox) tell every daemon-launched role, including the project controller,
// LEGION_GH_SESSION_REST_BUDGET from legion.yaml's positive github_session_rest_budget.
// The built-in default is shared with legion gh through internal/ghconfig. Both runtimes own
// the variable, so pane_env, pod.env, launch specs and provider keys cannot replace it.
//
// A role's environment is part of the daemon API contract (version.go), so this adds an entry
// even though no HTTP request, answer or settings shape changes. Older workers ignore the new
// variable; a newer worker under an older daemon, and an operator-run controller whose daemon
// supplies no environment, use the built-in default when the variable is unset. The image probe
// continues to pair the daemon and worker image by their contract.
const ghSessionRestBudgetContract = 20261205030037

func init() {
	registerEntry(contractEntry{id: ghSessionRestBudgetContract, slug: "gh-session-rest-budget"})
}
