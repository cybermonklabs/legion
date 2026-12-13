package api

// 20261129150644 pod-held-by-pause-after-resume: dispatch://INFRA-6576 -- `issues/pod-update`
// answers 409 `POD_HELD_BY_PAUSE` for a pod a project's pause holds only where a claim of the issue
// records that pod and the hold is still needed: a pause that began after the route's
// `PROJECT_PAUSED` check read the project as running, or, after the resume, a hold that more than
// launches waiting on that pod's round still needs. Entry 20261125182642 (agent-actions) answered
// it for every hold the resume left on a pod until a role of the pod was live again, and nothing
// wakes a role that a resume owes no launch, so such a pod's round, and the controller's
// `replace_pod` over it, waited for ever; so did a launch refused until that round replaced the
// pod. A held pod that no claim records is refused 404 `NO_POD` while its hold is still needed, as
// under that entry. Once nothing needs it, or only launches that wait on its round, it is answered
// as any other pod: the round opens over it, the route reading the pod from the runtime where no
// claim records one, and that round replaces the pod only after the launcher's read of every
// visible jj commit and every Git ref outside jj's own on its disk finds nothing that origin
// lacks; a read that finds such work, or that cannot be made, keeps the pod and ends the round.
// The answer's code, status and shape do not change, and no request or answer key or enumeration
// value is added: no shaping band changes, and every previous contract's records stay intact.
const podHeldByPauseAfterResumeContract = 20261129150644

func init() {
	registerEntry(contractEntry{id: podHeldByPauseAfterResumeContract, slug: "pod-held-by-pause-after-resume"})
}
