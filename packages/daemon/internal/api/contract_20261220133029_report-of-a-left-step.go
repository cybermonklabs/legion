package api

// 20261220133029 report-of-a-left-step: `POST /legion/v1/handoff/complete` judges a completion at the
// step the route resolved for it, the step of the claim's run whose start raised the entry it serves
// (else of the claim's open or latest run), where that is a step of the same task for the completing
// role; else at the step of the claim's run at that entry, where the workflow core holds that run;
// else at the completing role's place on the task's line, the step the task stands at where that
// role works it. Entry numbers count per issue and role, so a claim whose task of the step its task
// now stands at has not reached it still serves its entry of the role's other step of that task.
// Before, a completion of the earlier step whose run the core no longer held, because that step was
// entered again, was read against the run of the step the task stands at: one entry behind that run,
// at the head the pull request stands at, it was taken as that step's, so a stale or repeated
// completion of the earlier step passed the later one without its work. Now it is refused `409
// HANDOFF_NOT_CURRENT_STEP`, unspent, and its words tell the worker to end its turn. A completion of
// the role's later step, sent after a fail returned its task to the role's earlier step, was refused
// `409 HANDOFF_STALE_ENTRY` unspent, with the entry the task stands at sent again; it is now refused
// `409 HANDOFF_NOT_CURRENT_STEP`, unspent, and nothing is sent again. A completion of another phase
// than its task's that the earlier rules admit, judged at another step than the role's place, is
// refused `409 HANDOFF_NOT_CURRENT_PHASE`, spent, with words that name its step and the step the
// task stands at, or taken late as before; judged at the role's place, its refusal keeps the words
// it had. No request or answer shape changes, and no value table widens.
const reportOfALeftStepContract = 20261220133029

func init() {
	registerEntry(contractEntry{id: reportOfALeftStepContract, slug: "report-of-a-left-step"})
}
