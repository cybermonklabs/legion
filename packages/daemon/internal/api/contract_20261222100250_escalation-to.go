package api

// Direct escalations require to: parent, person or operator. A phase retry requires to only when
// decision is escalate. The daemon refuses a parent escalation without a parent in the requester's
// Legion tree, so an architect cannot receive its own escalation.
// A second escalation of the same hold is refused with HOLD_ALREADY_ESCALATED. A separate
// escalation can still be submitted through POST /legion/v1/escalations.
const escalationToContract = 20261222100250

func init() {
	registerEntry(contractEntry{id: escalationToContract, slug: "escalation-to"})
}
