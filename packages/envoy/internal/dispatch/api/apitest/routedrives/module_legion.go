//go:build testhooks

package routedrives

import (
	"regexp"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v2/projects/{key}/legion/fence": {Target: "/api/v2/projects/$project/legion/fence",
		Statement: apitest.StatementOf(`\bselect\s+epoch,\s*raised_at,\s*raised_by\s+from\s+legion_fences\s+where\s+project_key\s*=\s*\$1\b`)},
	"GET /api/v2/legion/admission-blocks": {Target: "/api/v2/legion/admission-blocks",
		Statement: apitest.StatementOf(`\bfrom\s+legion_settings\s+s\s+left\s+join\s+legion_current\b`)},
	apitest.OutsideTaskGrantsReadRow: {
		Target:       "/api/v2/projects/$outsideExecutor/outside-task-grants",
		Statement:    apitest.StatementOf(`\bfrom\s+workflow_task_attempts\s+a\s+join\s+workflow_task_slots\s+t\b.*\bwhere\s+a\.team_project\s*=\s*\$1\b`),
		ProvenDaemon: true,
	},
	apitest.HeldTasksReadRow: {
		Target:       "/api/internal/projects/$outsideExecutor/held-tasks",
		Statement:    apitest.StatementOf(`\bfrom\s+workflow_task_attempts\s+a\s+join\s+workflow_task_slots\s+t\b.*\bwhere\s+a\.team_project\s*=\s*\$1\b`),
		ProvenDaemon: true,
	},
	"GET /api/internal/projects/{key}/admission-block": {Target: "/api/internal/projects/$project/admission-block",
		Statement: apitest.StatementOf(`\bfrom\s+legion_settings\s+s\s+left\s+join\s+legion_current\b`)},
	"GET /api/v1/projects/{key}/legion/daemon": {Target: "/api/v1/projects/$project/legion/daemon", Statement: apitest.StatementOf(`\bfrom\s+legion_settings\s+where\s+project\b`)},
	"GET /api/v1/projects/{key}/legion/board": {Target: "/api/v1/projects/$project/legion/board", Statement: apitest.StatementOf(`\bfrom\s+legion_reads\b`),
		Volatile: []apitest.VolatileMember{
			{Path: "computed_at", Reason: apitest.ReadTime},
			{Path: "telemetry.window.from", Reason: "seven days before the moment of the read, which each read takes from its own clock"},
			{Path: "telemetry.window.to", Reason: apitest.ReadTime},
		}},
	"GET /api/v2/projects/{key}/legion/observations": {
		Target:    "/api/v2/projects/$project/legion/observations?from=2026-01-01T00:00:00Z&to=2027-01-01T00:00:00Z",
		Statement: apitest.StatementOf(`\bfrom\s+legion_observations\s+where\s+project\b`),
	},
	"GET /api/v2/issues/{key}/workflow": {
		Target:         "/api/v2/issues/$workflowIssue/workflow",
		Statement:      apitest.TaskSlotReadStatement,
		AlsoStatements: []*regexp.Regexp{apitest.StatementOf(`\bfrom\s+workflow_task_pull_requests\s+b\s+left\s+join\s+requested\s+r\b.*\bwhere\s+b\.issue_key\s*=\s*\$1\b.*\bleft\s+join\s+merge_window_repositories\s+r\b`)},
	},
	apitest.TaskLaunchReadRow: {
		Target:         "/api/v2/issues/$liveLaunchIssue/runs/$liveLaunchRun/launches/1?task=" + apitest.ReadProbeTask,
		Statement:      apitest.TaskSlotReadStatement,
		AlsoStatements: []*regexp.Regexp{apitest.StatementOf(`\bfrom\s+workflow_run_launches\s+where\s+issue_key\s*=\s*\$1\b`)},
		ProvenSession:  true,
	},
	apitest.RunReportReadRow: {
		Target:           "/api/v2/issues/$workflowIssue/runs/$workflowRun/report",
		StepReportTarget: "/api/v2/issues/$reportIssue/runs/$reportRun/report",
		Statement:        apitest.StatementOf(apitest.ReportReadIssueScope + `\s+order\s+by\s+\(r\.state\s*=\s*'historical'\),\s*r\.seq\s+desc\s+limit\s+1\b`),
		ProvenSession:    true,
	},
	apitest.ReceiptReadRow: {
		Target:           "/api/v2/issues/$workflowIssue/runs/$workflowRun/reports/$workflowReceipt",
		StepReportTarget: "/api/v2/issues/$reportIssue/runs/$reportRun/reports/$reportReceipt",
		Statement:        apitest.StatementOf(apitest.ReportReadIssueScope + `\s+and\s+r\.id\s*=\s*\$3\b`),
		ProvenSession:    true,
	},
	apitest.InternalReportReadRow: {
		Target:           "/api/internal/issues/$workflowIssue/runs/$workflowRun/reports/$workflowReceipt",
		StepReportTarget: "/api/internal/issues/$reportIssue/runs/$reportRun/reports/$reportReceipt",
		Statement:        apitest.StatementOf(apitest.ReportReadIssueScope + `\s+and\s+r\.id\s*=\s*\$3\b`),
		ProvenSession:    true,
	},
	"GET /api/v2/agents/{session_id}/unsubscribe-requests": {Target: "/api/v2/agents/$session/unsubscribe-requests", Statement: apitest.StatementOf(`\bfrom\s+events\b`)},
	"GET /api/v2/issues/{key}/handoffs":                    {Target: "/api/v2/issues/$issue/handoffs", Statement: apitest.StatementOf(`\bfrom\s+handoffs\s+where\s+issue_key\s*=\s*\$1\s+and\b`)},
	"GET /api/v2/issues/{key}/attestations":                {Target: "/api/v2/issues/$issue/attestations", Statement: apitest.StatementOf(`\bt\.from_kind\s+in\s+\('attestation',\s*'pull_request_attestation',\s*'attestation_run'\)`)},
	"GET /api/v2/design-gate-changes": {
		Target:    "/api/v2/design-gate-changes?day=" + apitest.SightDesignGateDay,
		Statement: apitest.StatementOf(`\bfrom\s+design_gate_changes\s+c\b`),
	},
	"GET /api/v2/workflow-changes": {
		Target:    "/api/v2/workflow-changes?day=2026-12-07",
		Statement: apitest.StatementOf(`\bfrom\s+workflow_tuples\b`),
	},
	"GET /api/v2/issues/{key}/runs": {Target: "/api/v2/issues/$issue/runs", Statement: apitest.StatementOf(`\bfrom\s+public\.workflow_task_attempts\s+a\s+where\s+a\.issue_key\b`)},
})

var _ = readDriveCopies.Add("readDriveCopies", map[string]driveCopy{
	"GET /api/v2/handoffs/{id}":                {From: "GET /api/v1/handoffs/{id}"},
	"GET /api/v2/issues/{key}/steps":           {From: "GET /api/v1/issues/{key}/steps"},
	"GET /api/v2/projects/{key}/legion/board":  {From: "GET /api/v1/projects/{key}/legion/board"},
	"GET /api/v2/projects/{key}/legion/daemon": {From: "GET /api/v1/projects/{key}/legion/daemon"},
	"GET /api/v2/projects/{key}/plans":         {From: "GET /api/v1/projects/{key}/plans"},
	"GET /api/v2/issues/{key}/step-tasks":      {From: "GET /api/v1/issues/{key}/steps", Target: "/api/v2/issues/$issue/step-tasks"},
	"GET /api/v2/issues/{key}/handoffs/bodies": {From: "GET /api/v1/issues/{key}/handoffs/bodies"},
})
