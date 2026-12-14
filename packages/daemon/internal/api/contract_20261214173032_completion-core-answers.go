package api

// 20261214173032 completion-core-answers: the workflow core decides what a phase completion
// advances, and `POST /legion/v1/handoff/complete` answers the core's refusals. A completion of a
// claim that serves no run is the core's to judge: `HANDOFF_NO_RUN` names what the claim holds, as
// before, and a merger's completion sent again after its claim dropped its merging task is
// `HANDOFF_ALREADY_RECORDED` only where the core's receipt of that completion stands; the merger's
// row no longer stands in for a receipt (the rule of 20261209150614). The core also refuses a
// completion whose report is missing or not taken (`HANDOFF_REPORT_REQUIRED`,
// `HANDOFF_REPORT_UNEXPECTED`), another claim's completion of a step
// (`HANDOFF_NOT_THE_STEPS_WORKER`), an entry other than its run's (`HANDOFF_STALE_ENTRY`,
// `HANDOFF_NOT_CURRENT_PHASE`) and failed inputs named wrongly (`FAILED_TASKS_*`), each in its own
// words; the stale-entry refusal no longer names the task the claim holds. A completion of a claim
// that serves no run or does not work its step reads nothing of GitHub and writes no handoff
// record; any other refusal of the core comes after the daemon wrote the completion's handoff
// record under the completion's key, which the same completion sent again replays. The same
// completion sent again once it finished its task (the task passed its own steps or is done) is
// answered `HANDOFF_ALREADY_RECORDED`, as every retry of a completion taken is, where it was
// `HANDOFF_NOT_CURRENT_PHASE`. `HANDOFF_REPORT_INVALID`, `HANDOFF_STALE_GENERATION` and every other
// refusal of the route stay as they were. No route, key or answer shape moves.
const completionCoreAnswersContract = 20261214173032

func init() {
	registerEntry(contractEntry{id: completionCoreAnswersContract, slug: "completion-core-answers"})
}
