package api

import (
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// 20261202030104 claim-hold: each claim view of `GET /legion/v1/state`, of
// `GET /legion/v1/state?view=observed` and of `GET /legion/v1/issues/{key}/record` (`api.ClaimView`,
// `api.ObservedClaim`) gains an optional `hold` member: `"operator"` or `"controller"` while the
// claim is `suspended` and its suspension source holds against daemon rules
// (`supervise.SuspendSource.Holds`), and omitted otherwise. Beside it, the daemon's state lane
// (`stateevent.FieldHold`) writes a `hold` change naming the claim's role when a claim write moves
// its hold, so a whole read, the observed view and the state lane carry one value. Why: Dispatch
// keeps a comment or message for a Legion role with no live holder unless an operator or a
// controller holds the role's claim, and needs the hold from the daemon's state and state lane so
// it can fail with that reason without publishing. A caller whose contract (the one it states,
// else its pod's) is below this entry is served every claim view without `hold` on all three
// surfaces (the entry's band, `withoutClaimHold`), since a reader of an older contract parses
// the state with a strict schema and would refuse a body carrying a key it does not name. The
// entry adds two enumerated fields on the state answer, `issues.*.architect.hold` and
// `issues.*.workers.*.claim.hold` (and their record counterparts through `withIssueRecordRows`),
// each carrying `"operator"` and `"controller"` whole at this entry. `packages/contracts/src/legion-api.ts`
// mirrors `hold` on `legionClaimView`, `legionObservedClaim` and `LEGION_STATE_FIELDS`. No route,
// request field or other answer key moves.
//
// claimHoldContract is this entry's id, never a contract number: each build numbers the entry by
// its place in main's merge order (entryNumber), and every row below names the entry by this
// constant, so no line moves when another entry merges before it.
const claimHoldContract = 20261202030104

func init() {
	registerEntry(contractEntry{
		id: claimHoldContract, slug: "claim-hold",
		bands: []stateNarrowing{
			{contract: claimHoldContract, issue: withoutClaimHold, dropped: "the claim views' hold"},
		},
		enumeratedFields: []EnumeratedField{
			// `hold` of a claim view (ClaimView.Hold). It arrived with the key, which is served
			// down whole below this entry (withoutClaimHold), so no value of it is held back.
			{Answer: AnswerState, KeyPath: issueKeyPath + "architect.hold", Values: claimHolds},
			{Answer: AnswerState, KeyPath: issueKeyPath + "workers.*.claim.hold", Values: claimHolds},
		},
	})
}

// claimHolds is every value of a claim view's `hold`, the two sources that hold against daemon
// rules (supervise.SuspendSource.Holds), recorded at claimHoldContract, the entry the field arrived
// at whole.
var claimHolds = valuesFrom(claimHoldContract, supervise.SuspendedByOperator, supervise.SuspendedByController)
