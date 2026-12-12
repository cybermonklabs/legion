package api

// 20261206090929 joined-step-reports: stored tester and reviewer steps joined with + start together
// on one head. POST /legion/v1/handoff/complete takes each running step's report at the join's
// standing phase, keeping the step's own role, handoff word and report. One report moves nothing:
// both reports must name the current pull request head before the task advances or returns once
// with both reports. A stale report restarts only that step, discarding its stale return target.
// A tester's failure alone counts no review round; a request for changes counts one.
//
// Public plan registration and default_steps loading refuse every join through plan.Refusals.
// New default runs keep planner implementer tester reviewer acceptance:owner, in that order.
// The parser and serialized grammar still represent joins. Stored plans keep their recorded
// order, including joined runs, old sequential runs and the no-plan-rows fallback.
//
// No request or response field changes, and the entry adds no served table row. Completion still
// answers HandoffCompleteResponse's empty object. Each Dispatch plan record writes one word per
// step, without +, so a separately deployed older Dispatch can read it. The daemon's stored
// Together mark alone selects concurrent execution; older plugins can send the same per-role
// completions and read the unchanged state and refusal shapes. No API floor changes.
//
// The reviewer and each role of type review that the deployment or the issue's plan defines (the
// plan's type decides for a name both define) review in the issue's shared workspace, and adopt
// no working copy for their phase tasks. Review-head reads carry the role and
// the claim's token: they read the pull request of the task of the step the token's agent runs
// (Issue.StepOfClaimAgent), and only where that step runs as the role, or, where the token's agent
// runs no step, the issue's pull request; the base tip is read for that same pull request.
// A launch tells such a role that head and base as LEGION_REVIEW_HEAD and
// LEGION_REVIEW_BASE, and a pod made at or above this entry runs a role-init that prepares those
// recorded review commits, and tells LEGION_REVIEW_GIT, for every role told LEGION_REVIEW_HEAD,
// not for the built-in reviewer alone (DaemonAPIReviewRoles). A pod made below it prepares them for
// the built-in reviewer only, so a custom review role's start, tasks and held messages wait there
// for the pod's normal update round. This is a targeted capability, not a project-wide API floor
// increase, and the built-in reviewer waits on nothing here.
const joinedStepReportsContract = 20261206090929

// DaemonAPIReviewRoles is the first pod capability whose role-init prepares the recorded review
// commits for every role the daemon tells LEGION_REVIEW_HEAD, each role of type review that the
// deployment or the issue's plan defines among them. It gates only those roles' starts; the
// project's general API floor and the built-in
// reviewer stay unchanged.
func DaemonAPIReviewRoles() int { return entryNumber(joinedStepReportsContract) }

func init() {
	registerEntry(contractEntry{id: joinedStepReportsContract, slug: "joined-step-reports"})
}
