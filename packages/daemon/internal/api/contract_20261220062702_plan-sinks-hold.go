package api

import "github.com/sjawhar/legion/daemon/internal/record"

// 20261220062702 plan-sinks-hold: an issue whose change has not merged and whose plan of its
// generation records no needs among two or more tasks (record.NeedsUnrecorded), with no one task
// that merges (not one at its merge with every other done), is held, at merging included, and the
// workflow core steps none of its work. That is the shape of a plan whose needs were never
// recorded: Legion stored plans before it recorded task needs (legion-v26.9.0), and no intake has
// taken a plan of two or more tasks without needs since. Every task of such a plan is needed by no
// task and this release merges only the one such task, so its work would end done with no merge,
// or each task passed with no merge to wait for. A plan whose needs are recorded is not held, and
// neither is an issue in verifying or at done (record.SinksHold). The wire values name the release
// that first took the hold: `plan-sinks`, `PLAN_SINKS_HELD`.
// `GET /legion/v1/state` and the issue's record serve such an issue at `phase: held` with
// `holdReason: plan-sinks` (record.HoldPlanSinks) and the phase the hold is from in `heldFrom`. A
// caller below this entry's contract reads `holdReason` with a `z.enum` of the three reasons before
// it and refuses the whole body for another, so the daemon serves it the issue with no
// `holdReason`, as a hold of no reason is served: the stand-in every reader of the field admits,
// since every reader takes the key as optional. It is a value strip that reads the word's arrival
// from answers.go's EnumeratedFields, to which this entry adds it (`holdReasons`), and follows the
// contract the caller states, else its pod's lowest: `withoutUnadmittedHoldReason`, 219's frozen
// row of shaping.go's `valueStrips`, so this entry adds no row of its own. `heldFrom` and every
// other field of the hold stay.
// `POST /legion/v1/handoff/complete` answers a completion of such an issue `409 PLAN_SINKS_HELD`,
// unspent, with words that name the plan's version and ask its architect for a new version, then
// tell the worker to keep its work and send the same completion again once that version is
// registered (record.PlanSinksHeldInstruction, which `plan-sinks-held.json` gives the plugins' tool
// text); it records nothing. Its shape is the one every refusal has, so a caller below this entry is
// answered the code as any other refusal code, which no plugin enumerates. The issue's architect is
// told the same words once, in a `held` notice whose `reason` is `plan-sinks`. Every other call that
// moves such an issue's work or records an act of it (phase backward, signoff, retro report, stop
// task, report and withdraw defect, close root, wait, retry or escalate, restart) is answered the
// same code with the same words, then an instruction of its own that tells its caller the call
// changed nothing and that sending it again changes nothing while the hold stands
// (record.PlanSinksWorkerCallInstruction, record.PlanSinksArchitectCallInstruction); only the
// completion is told to send itself again.
// `register_plan` takes a later version of the held issue's plan as it takes one of any issue, and
// every version intake takes records the needs of a plan of two or more tasks, or holds one task,
// so each version it takes ends the hold. No request or answer shape changes.
const planSinksHoldContract = 20261220062702

func init() {
	registerEntry(contractEntry{
		id: planSinksHoldContract, slug: "plan-sinks-hold",
		enumeratedValues: []enumeratedValues{
			{answer: AnswerState, keyPath: issueKeyPath + "holdReason", values: []EnumeratedValue{
				{Value: string(record.HoldPlanSinks), Since: planSinksHoldContract},
			}},
		},
	})
}
