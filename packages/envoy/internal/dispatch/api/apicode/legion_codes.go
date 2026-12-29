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
	InvalidRoleHolder = both("INVALID_ROLE_HOLDER", http.StatusBadRequest, "The role holders are invalid: for example holders is missing, or a holder names no role of an issue, a claim not of the issue, works_step without a claim, or an empty or malformed session, or names a role, claim or session twice.")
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
	RoleHolderNotProven = both("ROLE_HOLDER_NOT_PROVEN", http.StatusForbidden, "The project records proven sessions, and the credential does not prove the session the daemon publishes as.")
)

var (
	// CheckStatesUnsettled is a verdict that a release whose test handoff waits for check states
	// stores; no handler of this build makes it, but a replay of a stored one answers it. It is no
	// outage: use a new key to retry while the old key is retained, since replay cannot write a
	// handoff after a later settle.
	CheckStatesUnsettled = both(contracts.CheckStatesUnsettled, http.StatusServiceUnavailable, "A stored answer of a release whose test handoff waited for its issue's check states and found them unsettled: no handler of this build makes it, but a repeat under the same Idempotency-Key replays it. Retry under a new key.")

	StepInput      = both(contracts.StepInputCode, http.StatusBadRequest, "The input of the step record or attestation is invalid; the error names the member.")
	StepWriter     = both(contracts.StepWriterCode, http.StatusForbidden, "The writer may not write this step record, plan or attestation: only a Legion daemon writes them, except that the issue's assignee writes the fields an acceptance has on a run of role acceptance and kind step, through the step's own route or its commit-set, and changes only a run it made.")
	StepOtherIssue = both(contracts.StepOtherIssueCode, http.StatusConflict, "The step record belongs to another issue.")
	PlanInput      = both(contracts.PlanInputCode, http.StatusBadRequest, "The plan's input is invalid; the error names the member.")
	PlanOtherIssue = both(contracts.PlanOtherIssueCode, http.StatusConflict, "The plan belongs to another issue.")
)

var (
	StepNotFound = both("STEP_NOT_FOUND", http.StatusNotFound, "No step record has the id, and the write does not name the run's identity, so it cannot make one.")
)

var (
	ParentApprovalNeedsPerson = v2Only("PARENT_APPROVAL_NEEDS_PERSON", http.StatusConflict, "A person must approve the child's design: the child is in another project, a person's request for changes still stands, or Dispatch cannot confirm the design stays within the parent architect's authority.")
	ParentApproverRequired    = v2Only("PARENT_APPROVER_REQUIRED", http.StatusForbidden, "Only the session that holds the architect claim on the child's parent issue, on that session's proven credential, approves the child's design.")
)

var (
	RunReportInput                   = v2Only("RUN_REPORT_INPUT", http.StatusBadRequest, "The run report's input is invalid: for example an id is not a nonzero UUID, a launch number or start ordinal is not positive, a session id is missing, or retirement options contradict each other.")
	RunReportForbidden               = v2Only("RUN_REPORT_FORBIDDEN", http.StatusForbidden, "The caller may not make this run report call: a report and its reads take the launch's worker session on its own proven credential, or the issue's own proven daemon, and a launch or a receipt's disposition takes only that daemon.")
	RunReportMissing                 = v2Only("RUN_REPORT_NOT_FOUND", http.StatusNotFound, "The issue and run hold no matching launch or report receipt.")
	RunReportConflict                = v2Only("RUN_REPORT_CONFLICT", http.StatusConflict, "The run report write conflicts with what the run holds: for example the run or launch is not current, a report is held and not yet returned, the launch binding is already registered, the submission holds different facts, a correction does not name the latest returned receipt, or the receipt is not accepted.")
	RunReportPullIdentityUnavailable = v2Only("RUN_REPORT_PULL_IDENTITY_UNAVAILABLE", http.StatusServiceUnavailable, "Dispatch cannot confirm the original identity of the report's repository and pull request yet. Keep the report pending and retry the same submission.")
	WorkflowWaitMissing              = v2Only("WORKFLOW_WAIT_NOT_FOUND", http.StatusNotFound, "The issue has no workflow wait with the id the request names.")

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
	// UnsubscribeRequestNotFound is a report of an unsubscribe request whose event_id is
	// malformed, unknown, of another session, or not an unsubscribe request.
	UnsubscribeRequestNotFound = v2Only("UNSUBSCRIBE_REQUEST_NOT_FOUND", http.StatusNotFound, "The unsubscribe request's event_id is malformed, unknown, of another session, or not an unsubscribe request.")
)
