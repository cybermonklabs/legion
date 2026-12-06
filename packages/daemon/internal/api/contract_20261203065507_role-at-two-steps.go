package api

// 20261203065507 role-at-two-steps: a task can name one role at two steps of one key. `POST
// /legion/v1/plans/register` takes a task whose steps name one role twice where those steps name
// one key, as `implementer:a reviewer implementer:a`, whose agent of key a works steps 1 and 3, so
// the role stands at two steps as one agent in one claim and one session; a release before it
// refused every task that named a role twice. It still refuses a task in which a role stands at two
// steps that name no one key, so a later step would start a second agent of the role, as
// `implementer reviewer implementer`, with the reason `task <id> names the role <role> at steps
// <n> and <m>. This release of Legion does not carry it out yet.` (`PLAN_REFUSED`); a later release
// runs that second agent. The daemon keeps a phases row and a report for each step of a role, so
// the task of each later step names the report of every step before it, and `POST
// /legion/v1/handoff/complete` holds a completion to the run whose entry it serves, refusing the
// report of the role's other step with `HANDOFF_STALE_ENTRY`. `GET /legion/v1/state`'s
// `workers.<role>` serves the role's row of the step that started last. No answer changes its
// shape, so every contract is served the same keys and values, and the entry adds no row to a
// table.
// A release before this one refuses such a plan at `register_plan` but reruns a stored plan of a
// finished generation without revalidating it, so a rollback needs a plan the earlier release
// takes on each affected issue, or no rerun until the roll forward; a hook prompt of one of the
// five self-pairs this release adds then fails on every retry until the roll forward
// (`docs/kubernetes.md`, Rolling back the release that takes a role at two steps of one key).
const roleAtTwoStepsContract = 20261203065507

func init() {
	registerEntry(contractEntry{id: roleAtTwoStepsContract, slug: "role-at-two-steps"})
}
