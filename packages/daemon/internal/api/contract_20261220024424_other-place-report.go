package api

// 20261220024424 other-place-report: `POST /legion/v1/handoff/complete` answers the workflow
// core's new refusal, `409 HANDOFF_NOT_CURRENT_STEP`, unspent, of a completion of the phase its
// task stands at that is not of the task's own current run at the place the task stands at. Its
// words name the role, the task, the issue and the step the task stands at, and end with the
// instruction to end the turn without completing (core/workflow's NotCurrentStepInstruction, which
// the `legion` tool's description carries after the code). The refusal moves nothing, counts no
// pass and records no defect. Against the answers before this entry:
//   - A completion of a run at another place of its task, in the phase the task stands at, was
//     taken as the completion of the step the task stands at (a fail returned the task with its
//     pass raised, a pass moved it on), at a step of a role of the deployment whenever any task ran
//     that role; where none did, it was refused `HANDOFF_NOT_CURRENT_PHASE`, spent, or recorded as
//     a late report of a place left (spent, its row kept). Each is now `HANDOFF_NOT_CURRENT_STEP`,
//     unspent, and nothing is recorded.
//   - A completion from a role the task's line gives no place, from a claim with a run of that role
//     or with none, in the phase the task stands at, was taken as the step's; it is now refused
//     alike.
//   - A completion of a task that waits for its agent at its place, which another task running the
//     same role (or, off a step of the deployment's roles, the phase alone) made current, is now
//     refused alike.
//   - 20261219051005's completion of another task made current only by a task whose owed start has
//     no run, which that entry kept at `HANDOFF_NOT_CURRENT_PHASE`, spent, is of another place of
//     its own task, and is now `HANDOFF_NOT_CURRENT_STEP`, unspent.
//   - `POST /legion/v1/claims/owed` tells such a claim it owes nothing, so no reminder asks again
//     for a completion this refusal answers.
//
// No request or answer shape changes, and no value table widens.
const otherPlaceReportContract = 20261220024424

func init() {
	registerEntry(contractEntry{id: otherPlaceReportContract, slug: "other-place-report"})
}
