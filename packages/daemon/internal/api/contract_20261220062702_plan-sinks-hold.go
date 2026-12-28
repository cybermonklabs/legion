package api

import "github.com/cybermonklabs/legion/packages/daemon/internal/record"

// 20261220062702 plan-sinks-hold: the release of this entry held an issue whose plan of two or
// more tasks recorded no needs, served it at `phase: held` with `holdReason: plan-sinks`
// (record.HoldPlanSinks) and the phase the hold was from in `heldFrom`, and refused its agents'
// calls `409 PLAN_SINKS_HELD`. This release holds no issue so and answers no call that code: store
// migration 20261223231252_obsolete_holds releases each such hold. The entry stays for the value it
// added to `holdReason`. A caller below this entry's contract reads `holdReason` with a `z.enum` of
// the three reasons before it and refuses the whole body for another, so the daemon serves it an
// issue held for that reason with no `holdReason`, as a hold of no reason is served: the stand-in
// every reader of the field admits, since every reader takes the key as optional. It is a value
// strip that reads the word's arrival from answers.go's EnumeratedFields, to which this entry adds
// it (`holdReasons`), and follows the contract the caller states, else its pod's lowest:
// `withoutUnadmittedHoldReason`, 219's frozen row of shaping.go's `valueStrips`, so this entry adds
// no row of its own. No request or answer shape changes.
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
