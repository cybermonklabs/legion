package api

// 20261205154217 plan-roles: an owner's plan can define a role of its own, and the daemon's answers
// say so. `POST /legion/v1/plans/register` takes a `plan_role` block, whose id is the role's name,
// whose `type` and `model` are the role's type and model and whose text is its prompt, and a step
// of a task names that role as it names any other; it refuses (`PLAN_REFUSED`) a role whose name or
// type the step record cannot hold, a name the deployment or Legion holds already, a name Legion
// gives a second or later agent of another role, a role whose second or later agent Legion would
// name as a role of the deployment, a model the deployment does not list, a key whose
// steps name roles of two models, a step of the key owner on a model that is not
// the owner's, a later version that changes a role a step of the running task names, under
// Kubernetes an agent whose physical slot name does not end in a letter or digit, under Kubernetes
// an agent whose slot volume duplicates an operator pod volume, and under tmux a name of the issue
// that would take the path of the GitHub directory the tmux runtime keeps for another agent beside
// its files. Each refusal gives its reason. `GET /legion/v1/state`'s `settings` answers
// `models`, the models a role of a plan may name (`models` of `legion.yaml`, then each model a role
// of `roles` names that it lacks), absent while there is none. `POST /legion/v1/claims/compact`
// answers 500 `RECORD_UNAVAILABLE`
// where its read of the harness the claim's role runs on fails, a read that can reach the plan of
// the claim's issue. A claim's `role`, an issue's `workers` and its `stepRole` can name a role the
// issue's plan defines. `POST /legion/v1/handoff/complete` takes a role outside Legion's six, a
// role of the deployment or of the issue's plan, as a role that reports its step: its completion
// gives the verdict `pass` or `fail` with the commit it read, and no handoff record; one with no
// verdict is refused 400 `STEP_VERDICT_REQUIRED`, one with no commit 400 `MISSING_FIELD`, and a
// verdict of a role of Legion's but the tester's is still refused `VERDICT_ROLE_FORBIDDEN`, whose
// text, `only a tester or a role of the deployment reports a verdict` since the entry
// 20261203034101 deployment-role-steps, now reads `only a tester, a role of the deployment or a
// role of the issue's plan reports a verdict`. No other code, status or key changes, and `models`
// is a key a plugin's loose settings object passes over, so every contract is served the same
// answers.
// Kubernetes boot and `legion config check` also refuse a deployment role whose physical slot
// name cannot end a volume name or annotation key (sandbox.CheckPod). The refusal names the role;
// tmux keeps the shared role grammar, which permits a final hyphen.
//
// planRolesContract is the entry's id: `POST /legion/v1/plans/register` takes a `plan_role`
// block, and the state's `settings` answers `models`. No answer changes its shape, so no band
// names it.
const planRolesContract = 20261205154217

func init() {
	registerEntry(contractEntry{id: planRolesContract, slug: "plan-roles"})
}
