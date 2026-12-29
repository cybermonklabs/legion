package api

// 20261204223640 several-tasks: `POST /legion/v1/plans/register` (`register_plan`) takes a plan of
// several tasks and a task's `needs` (plan.Supported refuses neither), and its answer names what
// each version gives. Each task of `api.PlanRegisterResponse` gains `needs`, the ids of the tasks
// it needs as register_plan resolved them, `[]` for a task that needs none; the plan gains `added`,
// the ids of the tasks the version adds over the version in force, in the plan's order: every task
// of a generation's first version, `[]` for a version that adds none, and, for a registration of
// the version in force given again, what its first take recorded, which the route reads from the
// store once the fact is taken (record.Store.PlanAdded, store migration
// 20261204223521_plan_added), as it reads `running`. A plan with more than one task that no task
// needs is still `409 PLAN_REFUSED` for that reason, and so is a plan with a cycle of needs, a task
// that needs itself or a need that names no task, each for its own reason; the reasons of a plan
// of more than one task and of a task's need, which said this release does not carry them out yet,
// are no longer written. A caller below this entry is served each task without `needs` and the
// plan without `added` (shaping.go's AnswerPlanRegister case, `withoutNeedsOrAdded`), the answer
// its reader read before; that reader parses the plan and each task as zod objects, which drop a
// key they do not name, so a plugin before this entry reads either body. No route, request field
// or enumerated field moves.
//
// severalTasksContract is the entry's id: a caller whose contract is below the entry's number
// (entryNumber) is served register_plan's answer without `needs` and `added`.
const severalTasksContract = 20261204223640

func init() {
	registerEntry(contractEntry{id: severalTasksContract, slug: "several-tasks"})
}
