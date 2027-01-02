package apicode

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

var (
	HandoffForbidden = both("HANDOFF_FORBIDDEN", http.StatusForbidden, "A handoff comes from a cookie caller, or names a step_session that only the Legion daemon of the issue's own project writes, on its own broker token.")
	HandoffIDInput   = both("HANDOFF_ID_INPUT", http.StatusBadRequest, "A handoff id is not a whole UUID: the path's id, or one of the ids a read of several handoffs' bodies names.")
	HandoffInput     = both("HANDOFF_INPUT", http.StatusBadRequest, "The handoff's input is invalid: its body is missing or not one JSON object, its phase is not a handoff phase, or its step_session is blank.")
	HandoffNotFound  = both("HANDOFF_NOT_FOUND", http.StatusNotFound, "No handoff has the id the request names, or the issue has no handoff of the named phase.")
)

var (
	InvalidRoleHolder = v2Only("INVALID_ROLE_HOLDER", http.StatusBadRequest, "The role holders are invalid: for example holders is missing, or a holder names no role of an issue, a claim not of the issue, works_step without a claim, or an empty or malformed session, or names a role, claim or session twice.")
)

var (
	LegionNotConfigured = both("LEGION_NOT_CONFIGURED", http.StatusNotFound, "No Legion settings are set, so the Legion board or live view has nothing to read.")
	LegionSettingInput  = both("LEGION_SETTING_INPUT", http.StatusBadRequest, "The Legion settings the write names are invalid; the error says which.")
)

var (
	PodViewUnavailable = both("POD_VIEW_UNAVAILABLE", http.StatusServiceUnavailable, "The pod view cannot serve: for example it cannot read the pods' bindings or their series in Cloud Monitoring, or this deployment names no cluster and namespace to read pods in.")
)

var (
	RoleHolderForbidden = both("ROLE_HOLDER_FORBIDDEN", http.StatusForbidden, "The caller may not make this Legion write: for example only a Legion daemon publishes an issue's role holders, only the project's own daemon publishes its controller or writes its Legion outages, and only that daemon or a person clears the controller.")
	RoleHolderNotProven = v2Only("ROLE_HOLDER_NOT_PROVEN", http.StatusForbidden, "The project records proven sessions, and the credential does not prove the session the daemon publishes as.")
)

var (
	// CheckStatesUnsettled is a verdict that a release whose test handoff waits for check states
	// stores; no handler of this build makes it, but a replay of a stored one answers it. It is no
	// outage: use a new key to retry while the old key is retained, since replay cannot write a
	// handoff after a later settle.
	CheckStatesUnsettled = both(contracts.CheckStatesUnsettled, http.StatusServiceUnavailable, "A stored answer of a release whose test handoff waited for its issue's check states and found them unsettled: no handler of this build makes it, but a repeat under the same Idempotency-Key replays it. Retry under a new key.")

	StepInput      = both(contracts.StepInputCode, http.StatusBadRequest, "The input of the step record or attestation is invalid; the error names the member.")
	StepWriter     = both(contracts.StepWriterCode, http.StatusForbidden, "The writer may not write this step record, plan, attestation or design gate. Only a Legion daemon writes a step record, a plan or an attestation, except that the issue's assignee writes the fields an acceptance has on a run of role acceptance and kind step, through the step's own route or its commit-set, and changes only a run it made. Only the daemon of the issue's own project writes its design gates.")
	StepOtherIssue = both(contracts.StepOtherIssueCode, http.StatusConflict, "The step record belongs to another issue.")
	PlanInput      = both(contracts.PlanInputCode, http.StatusBadRequest, "The plan write cannot be applied: for example its input, task text, document, dependencies, transfers, cancellations or archives are invalid, an archive or pull request cannot be verified, a pull request is already bound to other work, a dependency would make a cycle or cannot yet be added by this build or deployment, or this plan version already records a different disposition.")
	PlanOtherIssue = both(contracts.PlanOtherIssueCode, http.StatusConflict, "The plan belongs to another issue.")

	// The refusals of the Legion fence that the contracts package names for a client to act on.
	// StaleEpoch holds for the refused write's epoch alone, so no request key keeps it
	// (storedAnswer).
	StaleEpoch      = both(contracts.StaleEpochCode, http.StatusConflict, "The Legion daemon's write names an epoch below its project's fence, or names none once the fence is above 0. The refusal holds for that epoch alone, so no Idempotency-Key keeps it.")
	EpochNotRaised  = both(contracts.EpochNotRaisedCode, http.StatusConflict, "The Legion daemon's write names an epoch above its project's fence: raise the fence to that epoch before the first write that names it.")
	FenceBusy       = v2Only(contracts.FenceBusyCode, http.StatusServiceUnavailable, "A raise of a project's Legion fence waited past its bound for a lock that another transaction holds, such as a write of the project's daemon, another raise or a server process's registration. The fence is not raised.")
	FenceNotChecked = v2Only(contracts.FenceNotCheckedCode, http.StatusServiceUnavailable, "A server process of a build that does not check the Legion fence may still serve, so the fence is not raised. The error names each such process.")

	RoleHoldersChanged = v2Only(contracts.RoleHoldersChangedCode, http.StatusConflict, "The write's expected_revision is not the revision of the issue's stored role-holder set, also where the write's holders are the stored ones. Nothing is stored.")
)

// The Legion fence's refusals that name a fault of the caller's own build or credential, which no
// client can act on, so the contracts package names none of them.
var (
	EpochInput  = both("EPOCH_INPUT", http.StatusBadRequest, "The Legion-Epoch header of a Legion daemon's write does not parse, is sent twice, or names another project than the daemon's own.")
	FenceInput  = v2Only("FENCE_INPUT", http.StatusBadRequest, "The epoch of a raise of a project's Legion fence is no integer literal from 1 to 9223372036854775807.")
	FenceWriter = v2Only("FENCE_WRITER", http.StatusForbidden, "The caller is not the project's own Legion daemon, which alone raises its fence: the credential proves no session legion-daemon:{key}, holds no legion-status, or holds person.")
)

var (
	StepNotFound = both("STEP_NOT_FOUND", http.StatusNotFound, "No step record has the id, and the write does not name the run's identity, so it cannot make one.")
)

var (
	ParentApprovalNeedsPerson = v2Only("PARENT_APPROVAL_NEEDS_PERSON", http.StatusConflict, "A person must approve the child's design: the child is in another project, a person's request for changes still stands, or Dispatch cannot confirm the design stays within the parent architect's authority.")
	ParentApproverRequired    = v2Only("PARENT_APPROVER_REQUIRED", http.StatusForbidden, "Only the session that holds the architect claim on the child's parent issue, on that session's proven credential, approves the child's design.")
)

var (
	RunReportInput                   = v2Only("RUN_REPORT_INPUT", http.StatusBadRequest, "A workflow request cannot be applied: for example a run report, launch, task take or release, execution observation or prepared-pull check has missing, invalid or contradictory input, its facts do not match the task's role or assigned commit, or Dispatch cannot read the placement repository's default branch or its head from GitHub.")
	RunReportForbidden               = renamed("ROLE_HOLDER_FORBIDDEN", http.StatusForbidden, "RUN_REPORT_FORBIDDEN", "The caller lacks the authority this workflow operation needs: for example it is not the launch's proven worker or an authorized proven daemon, a task take lacks an active team, current plan grant, proven architect or repository-and-role capability, a plan or plan-document writer is not authorized by the plan holder's current architect, or a task launch, release, saved-input check or owner-alone experiment assignment comes from a caller its route does not allow.")
	RunReportMissing                 = v2Only("RUN_REPORT_NOT_FOUND", http.StatusNotFound, "The issue or run holds no matching workflow record, for example the task, attempt, launch or report receipt the request names.")
	RunReportConflict                = renamed("STATE_STALE", http.StatusConflict, "RUN_REPORT_CONFLICT", "The workflow request conflicts with the recorded state or lacks required evidence: for example the task, attempt, run, launch, plan or dependencies are no longer current, the source still holds its plan or needs approval, a requirements reference is unreadable, a report is held or differs from the submission, a correction or receipt disposition is not permitted, release-stop attestation is missing, a pull request's identity is refused or its head or protected merge is unconfirmed, or a merger's return does not meet the current-work, assigned-pull, head or failed-check rules.")
	RunReportReviewChecksPending     = v2Only("RUN_REPORT_REVIEW_CHECKS_PENDING", http.StatusConflict, "The joined pull request's checks are pending or unread. Retry the same review launch after Dispatch records that the checks have ended.")
	RunReportPullIdentityUnavailable = v2Only("RUN_REPORT_PULL_IDENTITY_UNAVAILABLE", http.StatusServiceUnavailable, "Dispatch lacks a required pull request observation or evidence establishing the repository. Retry the same request once Dispatch has that evidence. If a rename leaves the launch's repository ID unknown, a new launch can name the current repository.")
	NoTaskReady                      = internalOnly("NO_TASK_READY", http.StatusNotFound, "No task is ready for the session: it has no open launch left, or the text or an input of its open launch is not ready.")
	TaskLaunchTaken                  = internalOnly("TASK_LAUNCH_TAKEN", http.StatusConflict, "The session's newest launch was taken from it: it was retired, or its task was stopped, changed, released or given to another agent. The answer names the launch in attempt and launch.")
	WorkflowWaitMissing              = v2Only("WORKFLOW_WAIT_NOT_FOUND", http.StatusNotFound, "The issue has no workflow wait with the id the request names.")

	// TaskHandbackMismatch refuses a hand back whose held attempt, launches or binding differ from
	// what the team names. Nothing is written; the team closes the task instead.
	TaskHandbackMismatch = v2Only("TASK_HANDBACK_MISMATCH", http.StatusConflict, "The task cannot be given back: it is closed, another attempt holds it, or its launches or launch binding differ from the ones the hand back names. Nothing is written; close the task instead.")

	// TaskTakeFleetBehind refuses a cross-issue take until the deployment confirms that every
	// serving process shares the plan and issue dependency graph. The caller can retry the same take.
	TaskTakeFleetBehind = v2Only("TASK_TAKE_FLEET_BEHIND", http.StatusServiceUnavailable, "The task needs work of another issue, and the deployment has not confirmed that every serving process shares the plan and issue dependency graph. Retry the same take later.")
)

var (
	// OutageNotReady is an outage write (POST /api/v2/projects/{key}/legion-outages) the
	// project's state does not take yet: a join of an item while another item's outage is open,
	// and an end of an item whose join has not opened its issue. The same write lands once the
	// other has: it is a 503 so the request key is released (storedStatus), and the daemon's
	// repeat under the key of the effect that raised it runs the write again rather than being
	// answered this refusal from the key for as long as the key is kept.
	OutageNotReady = v2Only("OUTAGE_NOT_READY", http.StatusServiceUnavailable, "The project's state does not take the outage write yet: a join while another item's outage is open, or an end of an item whose join has not opened its issue. The same write lands once the other has.")
)
