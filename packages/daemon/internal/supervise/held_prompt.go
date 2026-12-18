package supervise

import "slices"

// heldPromptLine is the line, at Info, of a send whose prompt frame was written and whose answer
// did not come within its wait (runtime.ErrPromptUnanswered): the prompt is held as the pending
// task's prompt (awaitedPrompt's held), not lost. It names the delivery, the send's error, and
// whether a compaction held the send (compaction). It is pinned: an operator and the production
// check read it whole.
const heldPromptLine = "supervise: the prompt got no answer within its wait; it is held as the task's prompt"

// beneathAckedLine is the line, at Info, of a send whose prompt frame was written and whose answer
// did not come within its wait while an acknowledged prompt of the task is outstanding: that send
// is the same prompt again, waiting in the shim behind the acknowledged one, so nothing is held
// and that prompt's result settles the task (keepHeldPrompt). It names the delivery and the send's
// error.
const beneathAckedLine = "supervise: the prompt got no answer within its wait; the task's acknowledged prompt is still outstanding, so nothing is held"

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
// (holdEndNoPrompt, releaseHold): the release counts as one failed send, and the task goes again
// at the next sweep, hello or turn end, never in the decision that released it. The release of a
// hold that a compaction alone made counts none and sends the task at once.
const releasedNoTurnError = "the held prompt started no turn, and the agent says that it is in no prompt"

// releasedPromptsKept is how many request ids of released held prompts the machine keeps for the
// pending delivery (releasedPrompts), the oldest going out first. Four is safe because a refusal of
// a released prompt can reach the machine only while its connection, or the shim's backlog, still
// holds that prompt: the stream pushes a late refusal only for the last prompt of its connection
// that Oh My Pi acknowledged or whose wait ran out, which the next prompt on that connection
// replaces (stream's Conn.answer), and the shim replays to a new connection only what Oh My Pi
// answered while no daemon was connected. So the refusals still to come name at most one prompt of
// each connection the task's sends went through since, and the release with no turn counts a
// failed send and waits for the next sweep, hello or turn end before the task goes again. Four ids
// cover more redials between the sends of one task than that wait leaves room for. A refusal of a
// prompt released longer ago is read as any late refusal is (fence, refusedElsewhere, lateRefused).
const releasedPromptsKept = 4

// releasedPrompts is the request ids of the held prompts of one delivery that a release with the
// agent in no prompt ended (releaseHold), oldest first, at most releasedPromptsKept of them. Oh My
// Pi may still refuse such a prompt after the release, and the task's next send goes under the same
// delivery id, so the refusal's request id (StreamLateRefusal's Request) is the one thing that
// tells it from a refusal of that send: a refusal this names is logged and dropped (fence,
// releasedRefusalLine). It holds for the delivery it names alone: names answers false for every
// other delivery, so once the pending delivery is retired the list names nothing, and the next
// release, of the next task's id, clears it and starts it again (remember).
type releasedPrompts struct {
	delivery string
	requests []string
}

// remember adds the request ids of the held prompts of delivery that a release ended, leaving out
// "" (a send whose error named no request) and an id already kept, and drops the oldest past
// releasedPromptsKept. A list of another delivery is cleared first.
func (r *releasedPrompts) remember(delivery string, requests ...string) {
	if r.delivery != delivery {
		*r = releasedPrompts{delivery: delivery}
	}
	for _, request := range requests {
		if request != "" && !slices.Contains(r.requests, request) {
			r.requests = append(r.requests, request)
		}
	}
	if over := len(r.requests) - releasedPromptsKept; over > 0 {
		r.requests = slices.Delete(r.requests, 0, over)
	}
}

// names is whether request is the request id of a held prompt of delivery that a release ended.
// An empty request names none: a refusal that carries no request id goes through the fence's other
// rules, as a refusal of a prompt no release ended does (fence).
func (r releasedPrompts) names(delivery, request string) bool {
	return request != "" && r.delivery == delivery && slices.Contains(r.requests, request)
}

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
