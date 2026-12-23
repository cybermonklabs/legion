package api

// 20261223151242 pod-update-busy-past-bound: dispatch://INFRA-8862 -- `issues/pod-update` decides
// holding the pod-update walk's turn, and answers within one bound (30 s) that its wait for that
// turn, its wait for an operation of the issue in flight (a replacement of the issue's pod, or the
// finish of the records one left standing) and the reads its decision makes of other components
// under the turn (a project's pause's holds, the pod's repository from the runtime) share. Past that
// bound it answers 503 `POD_UPDATE_BUSY`, which before answered only a request whose wait for the
// turn ran out, and no round has opened. A release of the project begun while the request waited
// answers 409 `PROJECT_RELEASED`, as the route answers one begun before it. A round already open
// over the issue's pod is answered at once, with no wait for an operation. The answers' codes,
// statuses and shapes do not change, and no request or answer key or enumeration value is added:
// no shaping band changes, and every previous contract's records stay intact.
const podUpdateBusyPastBoundContract = 20261223151242

func init() {
	registerEntry(contractEntry{id: podUpdateBusyPastBoundContract, slug: "pod-update-busy-past-bound"})
}
