package api

// 20261219231253 children-holds-gone: a task's next phase, retro and sign-off no longer wait for
// open children or a resting root. The daemon no longer sends the children-first,
// awaiting-children or retro-held notices, nor the WAITING_ON_CHILDREN,
// SIGNOFF_CHILD_IN_WORKFLOW or SIGNOFF_RESTING_ROOT_IN_WORKFLOW refusals. close_root still waits
// for children and now answers CHILD_RUNNING for that wait. Dispatch's own refusal of an
// acceptance status write for an open child of another project remains SIGNOFF_CHILD_OPEN.
// The daemon no longer emits the phase awaiting_children, hold reason children, or held reasons
// awaiting_children, children_first and children_before_retro. Their historical enum values stay
// admitted, so clients of older daemons can still parse their responses and deployed clients can
// parse this daemon's smaller set without new values.
// `GET /legion/v1/state` and the issue record no longer carry a task's `holdReason`
// (`tasks.*.holdReason`): no hold of this release writes a task's reason. A caller below this
// entry is served the key, as before, where the record holds a reason on a held task, which is
// now only a merge an earlier release held for its children that the boot has not converted yet
// (withLegacyTaskHoldReason).
const childrenHoldsGoneContract = 20261219231253

func init() {
	registerEntry(contractEntry{
		id: childrenHoldsGoneContract, slug: "children-holds-gone",
		standIns: []standIn{{contract: childrenHoldsGoneContract, issue: withLegacyTaskHoldReason}},
	})
}
