package api

// 20261222042608 owner-step-completion: handoff/complete takes optional ownerStep, the run
// {task, kind, place, starts, generation} an owner-step notice names, so the issue's owner, its
// own architect claim, completes a step its plan keys to it (tester:owner, implementer:owner,
// reviewer:owner) as that step's role. Another claim naming one is refused
// HANDOFF_NOT_THE_STEPS_WORKER before anything is recorded. A run of another generation is
// refused HANDOFF_STALE_GENERATION; another run of the generation, and the owner's work completed
// naming none, HANDOFF_NO_RUN, which spends no key. The same completion of the named run sent again
// is answered HANDOFF_ALREADY_RECORDED. The tool calls the field owner_step and sends it only
// where the agent gives it, so every other call keeps the shape strict readers of older daemons
// take. No answer changes.
const ownerStepCompletionContract = 20261222042608

func init() {
	registerEntry(contractEntry{id: ownerStepCompletionContract, slug: "owner-step-completion"})
}
