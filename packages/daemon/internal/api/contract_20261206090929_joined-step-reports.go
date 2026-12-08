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
// Deployment TypeReview roles keep the shared-copy adoption exemption and each works in its own
// clone. The built-in reviewer keeps its path; custom review roles use validated _<role> siblings.
// A task branch keeps its branch identity but uses the review role's private checkout, never a
// writer's task working copy. Review-head reads carry the role and the claim's token: they read
// the pull request of the task of the step the token's agent runs (Issue.StepOfClaimAgent), and
// only where that step runs as the role.
// LEGION_REVIEW_CLONE=1 is a runtime-owned pod signal by which the image's git wrapper applies the
// review safety rule; role-init recognizes a review clone by its LEGION_WORKSPACE layout and checks
// it against the step's role, LEGION_ROLE. An older daemon sends no signal; a new image still
// recognizes the built-in reviewer. Custom review starts wait for an old pod's normal
// update round until its recorded contract carries DaemonAPIReviewRoles, rather than falling back
// to the shared checkout. This is a targeted capability, not a project-wide API floor increase.
// Workspace reads through any isolated review role use the launcher's shared-workspace read.
// Cleanup waits for all claims of the issue to retire before removing any of its review clones.
const joinedStepReportsContract = 20261206090929

// DaemonAPIReviewRoles is the first pod capability that isolates deployment-defined review roles.
// It gates only those starts; the project's general API floor and built-in reviewer stay unchanged.
func DaemonAPIReviewRoles() int { return entryNumber(joinedStepReportsContract) }

func init() {
	registerEntry(contractEntry{id: joinedStepReportsContract, slug: "joined-step-reports"})
}
