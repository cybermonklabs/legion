package apicode

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

var (
	HandoffForbidden = both("HANDOFF_FORBIDDEN", http.StatusForbidden)
	HandoffIDInput   = both("HANDOFF_ID_INPUT", http.StatusBadRequest)
	HandoffInput     = both("HANDOFF_INPUT", http.StatusBadRequest)
	HandoffNotFound  = both("HANDOFF_NOT_FOUND", http.StatusNotFound)
)

var (
	InvalidRoleHolder = both("INVALID_ROLE_HOLDER", http.StatusBadRequest)
)

var (
	LegionNotConfigured = both("LEGION_NOT_CONFIGURED", http.StatusNotFound)
	LegionSettingInput  = both("LEGION_SETTING_INPUT", http.StatusBadRequest)
)

var (
	PodViewUnavailable = both("POD_VIEW_UNAVAILABLE", http.StatusServiceUnavailable)
)

var (
	RoleHolderForbidden = both("ROLE_HOLDER_FORBIDDEN", http.StatusForbidden)
	RoleHolderNotProven = both("ROLE_HOLDER_NOT_PROVEN", http.StatusForbidden)
)

var (
	// CheckStatesUnsettled is a verdict that a release whose test handoff waits for check states
	// stores; no handler of this build makes it, but a replay of a stored one answers it. It is no
	// outage: use a new key to retry while the old key is retained, since replay cannot write a
	// handoff after a later settle.
	CheckStatesUnsettled = both(contracts.CheckStatesUnsettled, http.StatusServiceUnavailable)

	StepInput      = both(contracts.StepInputCode, http.StatusBadRequest)
	StepWriter     = both(contracts.StepWriterCode, http.StatusForbidden)
	StepOtherIssue = both(contracts.StepOtherIssueCode, http.StatusConflict)
	PlanInput      = both(contracts.PlanInputCode, http.StatusBadRequest)
	PlanOtherIssue = both(contracts.PlanOtherIssueCode, http.StatusConflict)
	// The refusals of the Legion fence that the contracts package names for a client to act on: a
	// daemon write on its own credential or acting for another session whose epoch is below that
	// daemon's project fence, or that names none once the fence is above 0 (the first check,
	// fenceDaemonWrites, and legion.TransactionStep), and one whose epoch is above it (the first
	// check); a raise of the fence (legion.RaiseFence) whose wait for the fence's gate or its
	// activation lock outlasted its bound, and one beside a server process of a build that does not
	// check the fence. StaleEpoch holds for the refused write's epoch alone, so no request key keeps
	// it (storedAnswer).
	StaleEpoch      = both(contracts.StaleEpochCode, http.StatusConflict)
	EpochNotRaised  = both(contracts.EpochNotRaisedCode, http.StatusConflict)
	FenceBusy       = both(contracts.FenceBusyCode, http.StatusServiceUnavailable)
	FenceNotChecked = both(contracts.FenceNotCheckedCode, http.StatusServiceUnavailable)
	// RoleHoldersChanged refuses a write of an issue's role-holder set whose expected_revision is
	// not the stored set's revision, also where its pairs are the stored ones.
	RoleHoldersChanged = both(contracts.RoleHoldersChangedCode, http.StatusConflict)
)

// The Legion fence's refusals that name a fault of the caller's own build or credential, which no
// client can act on, so the contracts package names none of them.
var (
	// EpochInput refuses a write made by a Legion daemon on its own credential or acting for
	// another session whose Legion-Epoch does not parse, is sent twice, or names another project.
	EpochInput = both("EPOCH_INPUT", http.StatusBadRequest)
	// FenceInput refuses a raise of a project's Legion fence whose epoch is no integer literal from
	// 1 to 9223372036854775807.
	FenceInput = both("FENCE_INPUT", http.StatusBadRequest)
	// FenceWriter refuses a raise of a project's Legion fence by a caller that is not that
	// project's daemon: a credential that proves no session legion-daemon:{key}, holds no
	// legion-status, or holds person.
	FenceWriter = both("FENCE_WRITER", http.StatusForbidden)
)

var (
	StepNotFound = both("STEP_NOT_FOUND", http.StatusNotFound)
)

var (
	ParentApprovalNeedsPerson = v2Only("PARENT_APPROVAL_NEEDS_PERSON", http.StatusConflict)
	ParentApproverRequired    = v2Only("PARENT_APPROVER_REQUIRED", http.StatusForbidden)
)

var (
	RunReportInput                   = v2Only("RUN_REPORT_INPUT", http.StatusBadRequest)
	RunReportForbidden               = v2Only("RUN_REPORT_FORBIDDEN", http.StatusForbidden)
	RunReportMissing                 = v2Only("RUN_REPORT_NOT_FOUND", http.StatusNotFound)
	RunReportConflict                = v2Only("RUN_REPORT_CONFLICT", http.StatusConflict)
	RunReportPullIdentityUnavailable = v2Only("RUN_REPORT_PULL_IDENTITY_UNAVAILABLE", http.StatusServiceUnavailable)
	WorkflowWaitMissing              = v2Only("WORKFLOW_WAIT_NOT_FOUND", http.StatusNotFound)

	// TaskTakeFleetBehind refuses a cross-issue take until the deployment confirms that every
	// serving process shares the plan and issue dependency graph. The caller can retry the same take.
	TaskTakeFleetBehind = v2Only("TASK_TAKE_FLEET_BEHIND", http.StatusServiceUnavailable)
)

var (
	// OutageNotReady is an outage write (POST /api/v2/projects/{key}/legion-outages) the
	// project's state does not take yet: a join of an item while another item's outage is open,
	// and an end of an item whose join has not opened its issue. The same write lands once the
	// other has: it is a 503 so the request key is released (storedStatus), and the daemon's
	// repeat under the key of the effect that raised it runs the write again rather than being
	// answered this refusal from the key for as long as the key is kept.
	OutageNotReady = v2Only("OUTAGE_NOT_READY", http.StatusServiceUnavailable)
	// UnsubscribeRequestNotFound is a report of an unsubscribe request whose event_id is
	// malformed, unknown, of another session, or not an unsubscribe request.
	UnsubscribeRequestNotFound = v2Only("UNSUBSCRIBE_REQUEST_NOT_FOUND", http.StatusNotFound)
)
