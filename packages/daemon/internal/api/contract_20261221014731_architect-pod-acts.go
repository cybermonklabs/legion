package api

// 20261221014731 architect-pod-acts: the architect that owns an issue asks for the replacement of
// that issue's pod, records a person's confirmation that the pod's workspace may go, and resumes a
// suspended agent of that issue, itself, on the routes the controller uses, so no step sends it to
// the controller for any of the three acts. `POST /legion/v1/issues/pod-update`
// (`api.PodUpdateRequest`, the `legion` tool's replace_pod), `POST
// /legion/v1/issues/pod-release-confirmation` (`api.PodReleaseConfirmationRequest`,
// confirm_pod_release) and `POST /legion/v1/agents/resume` (`api.ClaimRequest`, resume_agent) take,
// beside a controller grant, an architect's grant for an issue that architect owns now: the end of
// the owner walk from the issue over the claims the store records, the walk the daemon's pod
// notices take (the issue's own architect while its claim holds its role, else the nearest one
// above it whose claim does, else the tree root's). An architect's grant for an issue another
// architect owns is refused 403 `ISSUE_NOT_OWNED`, whose sentence names the architect that owns it,
// and for an issue the daemon records nothing of 404 `ISSUE_NOT_FOUND`; a phase worker's grant is
// refused 403 `CONTROLLER_OR_ARCHITECT_REQUIRED` on the three routes, where each answered 403
// `CONTROLLER_REQUIRED` before. Each refusal is a Failure and records nothing. The architect's
// resume lifts only a suspension the daemon placed on its issue's agents (the workflow's own
// suspend, a root's exit, an idle pod's release): a suspension the controller placed, or one whose
// placer the record does not hold, refuses it 409 `SUSPENDED_BY_CONTROLLER`, in a sentence that
// names the placer, and the operator's refuses it 409 `SUSPENDED_BY_OPERATOR`, in a sentence that
// names the architect. The other five actions on an agent still take the controller's grant
// alone, and refuse every other grant 403 `CONTROLLER_REQUIRED`. A round the architect asked for
// records the reasons `the issue's architect asked for the replacement of this pod`, which its ask
// to each role states, and keeps its terms at a daemon's boot as a round the controller asked for
// does. A confirmation the architect recorded names the caller `{kind: "architect", session}`, the
// session its claim registered; `caller.kind` is a word and no enumerated field, so a reader of an
// earlier contract reads it. No request or answer adds or drops a key. One key of the records is
// now absent in a case where it was always present: an observation's `controllerNotice` is absent
// where the observation names no controller row, which is every observation the daemon writes now,
// since it tells the architect that owns the issue alone; an observation an earlier release wrote
// keeps its record of the controller's notice. The plugins' schema of every contract takes that key
// as optional and refuses the `outboxId` 0 a record of no row would carry, so the state, the issue
// record and the confirmation's answer are read with the key absent. Why: the pod notices reach the
// architect that owns the issue, and the controller relays no act those notices call for. The skew:
// a daemon before this entry refuses the architect's grant 403 `CONTROLLER_REQUIRED` on each of the
// three routes, which reaches the architect as its tool's failure.
const architectPodActsContract = 20261221014731

func init() {
	registerEntry(contractEntry{id: architectPodActsContract, slug: "architect-pod-acts"})
}
