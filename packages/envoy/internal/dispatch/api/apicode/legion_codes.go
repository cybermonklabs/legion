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
	// PodViewUnavailable refuses a configured pod view that cannot read its bindings or series.
	PodViewUnavailable = both("POD_VIEW_UNAVAILABLE", http.StatusServiceUnavailable)
)

var (
	RoleHolderForbidden = both("ROLE_HOLDER_FORBIDDEN", http.StatusForbidden)
	RoleHolderNotProven = both("ROLE_HOLDER_NOT_PROVEN", http.StatusForbidden)
)

var (
	// CheckStatesUnsettled is a test handoff whose issue still owes, past the handoff's wait, a
	// check state its results changed: nothing is recorded. This build never answers it: its test
	// handoff waits for nothing (recordHandoff), as legion-envoy-v37.0.0's does, so no route of it
	// declares the refusal, and the code stays defined for the release that waits again. The keyed
	// layer stores it under the request's Idempotency-Key on every route, as it stores the other 5xx
	// only of a run that keeps its failure (storedAnswer), so a repeat under that key is answered it
	// again and never writes the handoff after a later settle.
	CheckStatesUnsettled = both(contracts.CheckStatesUnsettled, http.StatusServiceUnavailable)
	// The refusals of a write of a step record (steps.go), which the Legion daemon reads to end a
	// row on.
	StepInput      = both(contracts.StepInputCode, http.StatusBadRequest)
	StepWriter     = both(contracts.StepWriterCode, http.StatusForbidden)
	StepOtherIssue = both(contracts.StepOtherIssueCode, http.StatusConflict)
	// The refusals of a write of a plan (plans.go) beside the step write's STEP_WRITER, which the
	// Legion daemon reads to end a row on.
	PlanInput      = both(contracts.PlanInputCode, http.StatusBadRequest)
	PlanOtherIssue = both(contracts.PlanOtherIssueCode, http.StatusConflict)
	// The refusals of the Legion fence that the contracts package names for a client to act on: a
	// daemon write whose epoch is below its project's fence, or that names none once the fence is
	// above 0 (the first check, fenceDaemonWrites, and legion.TransactionStep), and one whose epoch
	// is above it (the first check); a raise of the fence (legion.RaiseFence) whose wait for the
	// fence's gate or its activation lock outlasted its bound, and one beside a server process of a
	// build that does not check the fence. StaleEpoch holds for the refused write's epoch alone, so
	// no request key keeps it (storedAnswer).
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
	// EpochInput refuses a Legion daemon's write whose Legion-Epoch does not parse, is sent twice,
	// or names another project than the daemon's own.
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
	// StepNotFound is a step record's {id} that no record holds, under a write that does not
	// name the run's identity and so cannot make one (StepMissing). The step, rating and
	// experiment routes of the /api/v1 table answer that write 400 STEP_INPUT; the commits row,
	// PUT /issues/{key}/steps/{id}/commit-set, answers it 404 STEP_NOT_FOUND at both its paths.
	StepNotFound = both("STEP_NOT_FOUND", http.StatusNotFound)
)

var (
	ParentApprovalNeedsPerson = v2Only("PARENT_APPROVAL_NEEDS_PERSON", http.StatusConflict)
	ParentApproverRequired    = v2Only("PARENT_APPROVER_REQUIRED", http.StatusForbidden)
)

var (
	RunReportInput     = v2Only("RUN_REPORT_INPUT", http.StatusBadRequest)
	RunReportForbidden = v2Only("RUN_REPORT_FORBIDDEN", http.StatusForbidden)
	RunReportMissing   = v2Only("RUN_REPORT_NOT_FOUND", http.StatusNotFound)
	RunReportConflict  = v2Only("RUN_REPORT_CONFLICT", http.StatusConflict)
)

var (
	// OutageNotReady is an outage write (POST /api/v2/projects/{key}/legion-outages) the
	// project's state does not take yet: a join of an item while another item's outage is open,
	// and an end of an item whose join has not opened its issue. The same write lands once the
	// other has: it is a 503 so the request key is released (storedStatus), and the daemon's
	// repeat under the key of the effect that raised it runs the write again rather than being
	// answered this refusal from the key for as long as the key is kept.
	OutageNotReady = v2Only("OUTAGE_NOT_READY", http.StatusServiceUnavailable)
)
