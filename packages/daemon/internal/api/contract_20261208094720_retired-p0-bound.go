package api

// 20261208094720 retired-p0-bound: dispatch://INFRA-8575 -- a run the daemon started keeps its
// permission until it ends, the admission ceiling and the signals stop only new runs, and no
// priority level starts a run outside the ceiling, so the P0 bound and the P0 split of the cap go.
// The controller's `POST /legion/v1/project/p0-bound` and `POST /legion/v1/project/p0-bound/clear`
// and the operator's `POST /legion/v1/operator/project/p0-bound` and its `/clear` are no routes of
// this daemon: a call to any of them is answered as every unknown route is, 404 with the route
// refusal's body, and writes nothing. The controller's two are this entry's removed routes, so no
// record at or above it holds their requests; AnswerP0Bound, the body they answered, keeps its
// row for the contracts below this entry, which still record it. `GET /legion/v1/state` serves a
// caller at or above this entry no `admission.p0Holders` and no `admission.p0Bound`: the ceiling,
// `admission.cap`, counts every holder of `admission.active` alike, and a holder admission reads
// as P0 is counted among `admission.slots.inUse` as any other (`admission.slots.p0` says how many
// of those are P0, and nothing more). A caller below this entry, at or above the P0 start's entry
// (p0BoundContract), is served both keys as stand-ins (withRetiredP0Bound): `p0Holders` 0, since no
// holder stands outside the ceiling, and `p0Bound` with `bound` and `configured` null, since no
// bound is in force or configured, and `live` the value the project's newest stored change of the
// retired bound left standing (`project_p0_bound_changes`, which nothing writes any more), absent
// where none stands, as that reader read it. `settings` loses `admission_p0_bound`, which no
// supported reader types; a `legion.yaml` that still sets it loads with a warning naming the key,
// and the key moves nothing. A state event's admission
// block carries no `p0Holders` either: Dispatch's board reads it as none given. No value of an
// enumerated field moves.
//
// retiredP0BoundContract is this entry's id: the two removed controller routes, and the state's
// stand-ins for a caller below it.
const retiredP0BoundContract = 20261208094720

func init() {
	registerEntry(contractEntry{
		id: retiredP0BoundContract, slug: "retired-p0-bound",
		standIns: []standIn{{contract: retiredP0BoundContract, state: withRetiredP0Bound}},
		removedRoutes: map[string]int{
			"POST /legion/v1/project/p0-bound":       retiredP0BoundContract,
			"POST /legion/v1/project/p0-bound/clear": retiredP0BoundContract,
		},
	})
}
