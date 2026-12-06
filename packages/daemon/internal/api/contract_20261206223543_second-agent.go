package api

// 20261206223543 second-agent: a task can name one role at two steps of two agents. `POST
// /legion/v1/plans/register` (`register_plan`) takes a task whose steps name one role at two or
// more steps that name no one key, as `implementer reviewer implementer`, whose step 3, with no
// key, is an agent of its own, or `implementer:a reviewer implementer:b`, whose two keys are two
// agents (plan.AgentOf). Such a later step runs as a second agent of the role, named `<role>-2`
// (record.NameAgents), on a claim and in a session of its own. Under entry 20261203065507
// (`role-at-two-steps`) the route refused such a task with the reason `task <id> names the role
// <role> at steps <n> and <m>. This release of Legion does not carry it out yet.`
// (`PLAN_REFUSED`); it writes that reason no more, nor a count of `roles a task names at two steps
// of two agents`. Every other reason stays, the refusal of a key whose steps in one task are of two
// or more roles among them. No answer, route, request field or enumerated field moves, so every
// contract is served the same keys and values, and the entry adds no row to a table.
// A release before this one refuses such a plan at `register_plan` but reruns a stored plan of a
// finished generation without revalidating it, so a rollback first settles each task that names a
// role at two steps, of one agent or of two (`docs/kubernetes.md`, Rolling back the release that
// takes a role at two steps of one key).
const secondAgentContract = 20261206223543

func init() {
	registerEntry(contractEntry{id: secondAgentContract, slug: "second-agent"})
}
