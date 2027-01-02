//go:build testhooks

package apitest

import (
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

const TaskWorkflowHead = "0123456789abcdef0123456789abcdef01234567"

type TaskWorkflowSnapshot struct {
	Issue    string `json:"issue"`
	Revision int64  `json:"revision"`
	Plan     struct {
		Tasks []struct {
			ID        string  `json:"id"`
			BlockID   string  `json:"block_id"`
			Workspace *string `json:"workspace"`
		} `json:"tasks"`
	} `json:"plan"`
	Tasks []struct {
		ID                string `json:"id"`
		ReadinessRevision int64  `json:"readiness_revision"`
		Attempt           string `json:"attempt"`
		TeamRun           string `json:"team_run"`
		Ready             bool   `json:"ready"`
		LaunchReady       *bool  `json:"launch_ready"`
	} `json:"tasks"`
	Attempts []struct {
		ID         string `json:"id"`
		RoleType   string `json:"role_type"`
		Definition struct {
			Type string `json:"type"`
		} `json:"definition"`
		Launches []struct {
			Number            int64  `json:"number"`
			Session           string `json:"session"`
			ReadinessRevision int64  `json:"readiness_revision"`
			RoleType          string `json:"role_type"`
			ReportWriteRoute  string `json:"report_write_route"`
		} `json:"launches"`
		Report      *report.Receipt `json:"report"`
		Decision    string          `json:"decision"`
		CheckSerial int64           `json:"check_serial"`
	} `json:"attempts"`
	Rounds []struct {
		Members []string `json:"members"`
	} `json:"failure_rounds"`
}

type TaskTakeResult = report.TaskGrant

func TakeTaskBody(team, request string, revision int64) map[string]any {
	return map[string]any{"team_run": team, "request_id": request, "readiness_revision": revision}
}
