package api

// 20261220133029 report-of-a-left-step: `POST /legion/v1/handoff/complete` judges a completion at the
// step of the claim's run at the entry it serves, where that run is of the same task at another step
// of the completing role. Entry numbers count per issue and role, so a claim whose task of the step
// its task now stands at has not reached it still serves its entry of the role's other step of that
// task. Before, the completion was read against the run of the step the task stands at: one entry
// behind that run, at the head the pull request stands at, it was taken as that step's, so a stale
// or repeated completion of the earlier step passed the later one without its work. Now such a
// completion is of a step its task left: it is refused `409 HANDOFF_NOT_CURRENT_PHASE`, spent, with
// words that name its step and the step the task stands at, or, where its run ended unreported and
// its role works none of the task's phase, taken late as before. A completion of the role's later
// step, sent after a fail returned its task to the role's earlier step, was refused
// `409 HANDOFF_STALE_ENTRY` unspent, with the entry the task stands at sent again; it is now
// refused `409 HANDOFF_NOT_CURRENT_PHASE`, spent, and nothing is sent again. The code, its status
// and its spent key are those of the other refusals of a completion that is not current. No
// request or answer shape changes, and no value table widens.
const reportOfALeftStepContract = 20261220133029

func init() {
	registerEntry(contractEntry{id: reportOfALeftStepContract, slug: "report-of-a-left-step"})
}
