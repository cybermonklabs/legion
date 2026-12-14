package api

import "github.com/sjawhar/legion/daemon/internal/record"

// 20261214065905 approval-transition: the design gate is gone. Where a project requires approval
// (`gates.design` names a document), a person's approval of the tree root's design documents is
// one transition before implementation: the start of each implementation step waits until a read
// of Dispatch shows that approval, and nothing else waits for it. A tree root's design is complete
// once its owner gives the plan (register_plan). Seven surfaces move.
//
// `POST /legion/v1/gates/register` is removed, a row of this entry's `removedRoutes`. The route
// stays registered, reads no body, applies no fact and answers every call 410 ROUTE_REMOVED with a
// reason that says what the architect does instead (removedGateRoute), so a plugin below this
// entry is told why its register_gate did nothing. The `legion` tool loses `register_gate`,
// `@legion/pi-shared`'s `LegionDaemonClient` loses `registerGate`, and
// `packages/contracts/src/legion-api.ts` loses `LegionGateRegisterRequest`.
//
// `GET /legion/v1/state` and `GET /legion/v1/issues/{key}/record` serve no `designGate` and no
// `gatedSteps` (with its `basis`) on any issue. A tree root of a project that requires approval
// carries `approvals` in their place: one entry for each design document the project requires a
// person to approve (record.RequiredSteps), `step`, `artifact` where the daemon has recorded the
// document, and `approved`, the newest version a person approved, absent for none
// (api.ApprovalView, the shape of the catch-up's `approvals` below). The list is the daemon's
// record of Dispatch's approvals, which can be behind Dispatch, so a reader decides nothing by it.
// A caller below this entry is served no `approvals` (withoutApprovals, this entry's band), and
// its `step` arrives with the key (an enumerated row of this entry).
//
// A task's `wait` takes `approval`: the task's implementation step waits for a person's approval
// of the root's design documents, which the daemon reads from Dispatch at that start. `wait` is an
// open word to every reader (`legionTaskView.wait`), so no strip serves it down.
//
// `admission.held[].reason` is never `design_gate`: no word holds an issue for its design. A
// member's first phase waits for no design and no approval of its root, the root's own first phase
// waits for its plan, and an implementation step's wait is its task's `wait`. `waitingOn` is never
// of kind `gate` (`gateVersion`, `artifactId`): the root's wait on an unreviewed spec version is
// gone, and a person's approval or changes request of a root design document still answers the
// root's wait on an ask. Its `answeredBy` is never `version`, the act that answered only that wait.
// Each of the three words stays a recorded value of its field, since an entry adds values and
// removes none, and this build's reader still admits each.
//
// A root's `architectStalls` arm `slow-before-gate` becomes `slow-design` (record.ArchitectSlowDesign):
// the root stands at admitted with no plan given at its generation 90 minutes after its admission,
// where the old arm read no step of its design gate registered. Every reader before this entry
// parses the arms with a `z.enum` of three and refuses the whole body for a fourth, so a caller
// below this entry is served `slow-design` as `slow-before-gate`, the arm that stood for the same
// wait (withoutUnadmittedStallArms, stallArmStandIn, this entry's value strip).
//
// No stand-in writes the removed keys back for a caller below this entry. Every reader from the
// floor up declares `designGate`, `gatedSteps` and the gate kind's `gateVersion` and `artifactId`
// optional or present only under kind `gate`, so each parses a body without them, and no truthful
// stand-in exists: the daemon keeps no current version of a design document, no basis and no gate
// wait to write. The shape gate holds the removal to that reason through its table of removed
// optional keys (contract_shapes_test.go's removedOptionalKeys), and refuses any other removal.
//
// register_plan answers one give it refused before. For a recorded root whose experiment's arm runs
// the project's default steps (`plan: default`), whose generation holds no plan and whose first
// step has not started, the first give is taken and answered 200 with the plan Legion stored: one
// task, `default`, with `steps: []` since it runs the project's default steps, and `added:
// ["default"]`, where it was answered 409 PLAN_NOT_TAKEN. That give completes the root's design.
// Every later version of such a root is still answered 409 PLAN_NOT_TAKEN, but for one that changes
// nothing but the text of its running task `default`. The answer's shape does not move.
//
// `POST /legion/v1/signoff` and `POST /legion/v1/roots/close` answer `409
// SIGNOFF_RESTING_ROOT_IN_WORKFLOW` no more: no root rests on an ancestor's basis, so a sign-off or
// a close is refused only while an issue beneath it is in the workflow
// (`SIGNOFF_CHILD_IN_WORKFLOW`) or a Dispatch child of it is open (`SIGNOFF_CHILD_OPEN`), in that
// order. A refusal's shape does not move.
//
// The architect's `catch-up` notice states `approvals` (`step`, `artifact`, `approved`) in place of
// `gates`, and the notice kinds of the gate's basis, of a carried gate and of a gate's opening are
// gone; news of an approved change reaches only the workers whose task's `serves` cites a changed
// block. No plugin decodes a notice: each reaches its session as text, so none of this is part of
// a shape. `designGateSteps` on `POST /legion/v1/controller/secret` and `settings.gates.design`
// keep their key and list: the documents the project requires a person to approve, `[]` for none.
//
// The change ships store migrations that drop the gate's tables and columns and add the approval
// record; they move the daemon's own record and are no part of this number. A plugin below this
// entry keeps working against this daemon on every surface but register_gate, which it is told is
// gone, so the floor does not move: DaemonAPIFloor stays the reviewer-own-clone entry
// (reviewerOwnCloneContract).
const approvalTransitionContract = 20261214065905

func init() {
	registerEntry(contractEntry{
		id: approvalTransitionContract, slug: "approval-transition",
		bands: []stateNarrowing{
			{contract: approvalTransitionContract, issue: withoutApprovals, dropped: "the issues' approvals"},
		},
		valueStrips: []valueStrip{
			{issue: withoutUnadmittedStallArms, dropped: droppedStallArm},
		},
		enumeratedFields: []EnumeratedField{{
			Answer: AnswerState, KeyPath: issueKeyPath + "approvals.*.step",
			// Both steps arrive with the key, which the band takes off for older callers.
			Values: valuesFrom(approvalTransitionContract, record.DesignStepCriteria, record.DesignStepSpec),
		}},
		enumeratedValues: []enumeratedValues{
			{answer: AnswerState, keyPath: issueKeyPath + "architectStalls.*", values: []EnumeratedValue{
				{Value: string(record.ArchitectSlowDesign), Since: approvalTransitionContract},
			}},
		},
		removedRoutes: map[string]int{"POST /legion/v1/gates/register": approvalTransitionContract},
	})
}
