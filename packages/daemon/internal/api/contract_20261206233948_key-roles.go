package api

// 20261206233948 key-roles: `POST /legion/v1/plans/register` (`register_plan`) takes a plan whose
// key other than `owner` names steps of two or more roles in one task, as `planner:a
// implementer:a tester reviewer`, which this daemon answered before with `409 PLAN_REFUSED` and the
// reason `task <id> runs the key <key> on the roles …` (plan.Supported's refusal of a key on two
// roles, which is no longer written). Why: the steps of one key are one agent, and every step of
// it now runs on the claim of the name the plan stores for that agent in a plan of one task as in
// a plan of several (record.PlanStep.RunsAsAgent), so the agent works each of its steps in that
// step's role, in one claim and one session. The key `owner` still stands on `acceptance` alone,
// and every other refusal of register_plan stands. No route, request field, answer shape, key path
// or enumerated field moves: the entry records only that a daemon at or above it takes such a
// plan, so that a reader of the contract can tell a daemon that runs one key across roles from one
// that refuses it.
const keyRolesContract = 20261206233948

func init() {
	registerEntry(contractEntry{id: keyRolesContract, slug: "key-roles"})
}
