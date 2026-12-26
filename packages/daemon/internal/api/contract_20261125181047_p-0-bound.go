package api

// 20261125181047 p-0-bound: dispatch://INFRA-5636 -- a P0 issue starts at once, outside the
// admission cap, under a P0 bound that can be set live (R10 of dispatch://INFRA-3199). An issue is
// P0 for admission when Dispatch resolves it to P0, directly or by inheritance
// (`resolved_priority`, dispatch://INFRA-5793), and where Dispatch sends no resolved priority when
// its own priority is P0; it takes a slot at the pass that would start it but for the cap: the cap
// counts only the holders that are not P0, and the P0 bound, which has no value unless
// legion.yaml's `admission_p0_bound` gives one, limits how many P0 issues may hold a slot. Four
// routes: the controller's `POST /legion/v1/project/p0-bound` (`{grantId, bound?, unbounded?,
// reason}`, exactly one of `bound`, a whole number from 1 to 2147483647, and `unbounded: true`,
// no bound whatever legion.yaml says) and `POST /legion/v1/project/p0-bound/clear` (`{grantId,
// reason}`, which returns the project to legion.yaml's bound), which take a controller grant, the
// controller session's or one the operator's bearer minted, and refuse any other with 403
// `CONTROLLER_REQUIRED` (the pause's actor rule: a grant the operator's bearer minted changes the
// bound as the operator), and the operator's `POST /legion/v1/operator/project/p0-bound`
// (`{bound?, unbounded?, reason}`) and `POST /legion/v1/operator/project/p0-bound/clear`
// (`{reason}`), which take the operator's bearer as every operator route does (`legion project
// set-p0-bound` and `clear-p0-bound`). None names a project: the daemon changes its own. A set that
// names neither a bound nor none, both, or a bound below 1 or above 2147483647 is refused
// `400 INVALID_P0_BOUND`; every change refuses a blank reason with `400 P0_BOUND_REASON_REQUIRED`;
// a daemon with no workflow refuses all four with `409 P0_BOUND_UNAVAILABLE`.
// Each refusal is a Failure and changes nothing.
// A change is one fact (`intake.P0BoundChanged`) whose admission appends it to the new table
// `project_p0_bound_changes` (migration `20261125181828`) and makes its pass in the same
// transaction, so the bound is in force from that pass on; every pass reads the project's newest
// change again. The controller's two routes answer `{bound, configured, live?}` (`api.P0BoundView`,
// AnswerP0Bound, whose routes arrive with it, so no contract below this entry records either):
// `bound`, the bound in force or null for none; `configured`, legion.yaml's, null for none; and
// `live`, `{bound, setBy, setAt, reason}` with `bound` null for a set of none and `setBy` a pause's
// actor view, the value set while the daemon runs that stands, absent where none stands. The
// operator's routes answer the same body to the `legion` command, which no plugin parses. `GET
// /legion/v1/state` gains two keys under `admission`: `admission.p0Holders`, how many slot holders
// are P0, and `admission.p0Bound`, the P0BoundView; and two on each issue, `resolvedPriority`, the
// priority Dispatch resolves it to (a number from 0 for P0 to 3 for P3, or null for none, absent
// where Dispatch sent none), and `priorityFrom`, the issue that priority comes from (absent where
// it is the issue's own or none). `priority` keeps its meaning, the issue's own. `GET
// /legion/v1/issues/{key}/record` gains the two issue keys too. `admission.cap` keeps its number and
// now counts no P0 holder, and a member's `waitingLine.priority` and `reason` read the resolved
// priority where Dispatch sent one, its reason naming the issue in `priorityFrom` rather than the
// Legion tree root. `waitingLine.priority` is retired at 20261225061029 and served at no contract
// from that entry on, so no contract records it: the line takes Dispatch's committed order, in
// which an issue's priority has no part (with an older Dispatch release that sends no `resolved_priority`, line order
// uses the issue's own priority else its tree root's, without making an issue P0). `settings` gains
// `admission_p0_bound`, absent where the file gives none, which
// no supported reader types. A caller whose contract (the one it states, else its pod's) is below
// this entry is served the state without the four keys (the entry's two bands, `withoutP0Start` and
// `withoutResolvedPriority`). No value of an enumerated field moves.
//
// p0BoundContract is this entry's id: the four P0 bound routes, the controller's answer
// (AnswerP0Bound), the state's `admission.p0Holders` and `admission.p0Bound`, and each issue's
// `resolvedPriority` and `priorityFrom`, which a caller below it is served without.
const p0BoundContract = 20261125181047

func init() {
	registerEntry(contractEntry{
		id: p0BoundContract, slug: "p-0-bound",
		bands: []stateNarrowing{
			{contract: p0BoundContract, state: withoutP0Start, dropped: "admission.p0Holders and admission.p0Bound"},
			{contract: p0BoundContract, issue: withoutResolvedPriority, dropped: "the issues' resolvedPriority and priorityFrom"},
		},
		answers: []Answer{
			{ID: AnswerP0Bound, Routes: []string{
				"POST /legion/v1/project/p0-bound",
				"POST /legion/v1/project/p0-bound/clear",
			}, Since: p0BoundContract},
		},
		identityAnswers: []AnswerID{AnswerP0Bound},
	})
}

const AnswerP0Bound AnswerID = "p0-bound"
