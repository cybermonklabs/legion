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
)

var (
	// StepNotFound is a step record's {id} that no record holds, under a write that does not
	// name the run's identity and so cannot make one (StepMissing). The step, rating and
	// experiment routes of the /api/v1 table answer that write 400 STEP_INPUT; the commits row,
	// PUT /issues/{key}/steps/{id}/commit-set, answers it 404 STEP_NOT_FOUND at both its paths.
	StepNotFound = both("STEP_NOT_FOUND", http.StatusNotFound)
)

var (
	// ParentApprovalNeedsPerson refuses a parent architect's approval when the child is in another
	// project, a person's request for changes still stands, or Dispatch cannot confirm that the
	// proposed requirements, checks, term definitions and parent mappings stay within the architect's
	// authority. A person must approve the document version.
	ParentApprovalNeedsPerson = v2Only("PARENT_APPROVAL_NEEDS_PERSON", http.StatusConflict)
	// ParentApproverRequired refuses a parent approval unless the caller is a proven session that
	// holds the daemon-proven architect claim on the child's parent issue and its credential covers
	// the parent's project.
	ParentApproverRequired = v2Only("PARENT_APPROVER_REQUIRED", http.StatusForbidden)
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
