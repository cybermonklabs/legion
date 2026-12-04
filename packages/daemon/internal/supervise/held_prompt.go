package supervise

// heldPromptLine is the line, at Info, of a send whose prompt frame was written and whose answer
// did not come within its wait (runtime.ErrPromptUnanswered): the prompt is held as the pending
// task's prompt (awaitedPrompt's held), not lost. It names the delivery, the send's error, and
// whether a compaction held the send (compaction). It is pinned: an operator and the production
// check read it whole.
const heldPromptLine = "supervise: the prompt got no answer within its wait; it is held as the task's prompt"

// holdEndedLine is the line, at Info, of a held prompt that no longer holds its task. It names the
// delivery and how the hold ended (end, one of the holdEnd words). It is pinned for the same
// reason as heldPromptLine.
const holdEndedLine = "supervise: the task's held prompt is no longer held"

// lostPromptLine is the line, at Warn, of a send whose prompt the transport lost
// (runtime.OutcomeTransportLost): the delivery is charged nothing and waits for the next send
// (refused). It is pinned beside heldPromptLine, since a reader of that line reads this one whole
// too, to tell a prompt held from a prompt lost.
const lostPromptLine = "supervise: the prompt was lost to the transport; the delivery waits"

// releasedRefusalLine is the line, at Info, of a late refusal (StreamLateRefusal) whose request id
// names a held prompt the machine released with the agent in no prompt (holdEndNoPrompt): Oh My
// Pi refused that prompt, not a send of the task made after the release under the same delivery
// id, so the refusal is dropped. It charges nothing, moves no delivery id and sends nothing. It is
// pinned for the reason heldPromptLine is.
const releasedRefusalLine = "supervise: a refusal of a held prompt the daemon released names no later send of the task; it is dropped"

// releasedNoTurnError is the error the pending task's record of failed sends (Delivery's
// LastSendError) holds for the release of a held prompt with the agent in no prompt
// (holdEndNoPrompt): the release counts as one failed send, and the task goes again at the next
// sweep, hello or turn end, never in the decision that released it.
const releasedNoTurnError = "the held prompt started no turn, and the agent says that it is in no prompt"

// holdEnd is how a held prompt stopped holding its task: the end the hold-end line names
// (holdEndedLine). The set is closed.
type holdEnd string

const (
	// holdEndResult is the held prompt's result.
	holdEndResult holdEnd = "result"
	// holdEndRefusal is Oh My Pi's refusal of the held prompt.
	holdEndRefusal holdEnd = "refusal"
	// holdEndNoPrompt is the agent saying that it is in no prompt (get_state's isStreaming false).
	holdEndNoPrompt holdEnd = "the agent in no prompt"
	// holdEndDeath is the death of the claim's process.
	holdEndDeath holdEnd = "death"
	// holdEndLetGo is a let-go of the claim's process.
	holdEndLetGo holdEnd = "let-go"
	// holdEndClaimEnd is the end of the claim: its failure or its retirement.
	holdEndClaimEnd holdEnd = "the end of the claim"
	// holdEndWorkflow is the task's retirement when the workflow stops its phase.
	holdEndWorkflow holdEnd = "the task's retirement by the workflow"
	// holdEndRebuild is the claim's rebuild after a refused store write.
	holdEndRebuild holdEnd = "the claim's rebuild"
)
