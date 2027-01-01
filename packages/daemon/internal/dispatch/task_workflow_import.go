package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

type TaskWorkflowImportClient interface {
	ImportTaskWorkflow(context.Context, string, json.RawMessage) (TaskWorkflowImportReceipt, error)
}

type TaskWorkflowImport struct {
	TeamRun                string                `json:"team_run,omitempty"`
	ID                     string                `json:"import_id"`
	Plan                   *TaskImportPlan       `json:"plan,omitempty"`
	Attempts               []TaskImportAttempt   `json:"attempts"`
	Stopped                []string              `json:"stopped_tasks,omitempty"`
	CompletedWithoutCommit []string              `json:"completed_without_commit,omitempty"`
	PersonWait             *TaskImportPersonWait `json:"person_wait,omitempty"`
	Waits                  []TaskImportWait      `json:"waits,omitempty"`
	Notices                []WorkflowNotice      `json:"notices,omitempty"`
}

type TaskImportPlan struct {
	WorkflowPlan
	Tasks []TaskImportPlanTask `json:"tasks"`
}

type TaskImportPlanTask struct {
	WorkflowTask
	Text string `json:"text,omitempty"`
}

type TaskImportAttempt struct {
	ID                string             `json:"id"`
	Task              string             `json:"task"`
	TeamRun           string             `json:"team_run"`
	Current           bool               `json:"current"`
	Result            bool               `json:"result,omitempty"`
	StartedAt         *time.Time         `json:"started_at,omitempty"`
	Previous          string             `json:"previous_attempt,omitempty"`
	Inputs            []WorkflowInput    `json:"inputs,omitempty"`
	Launches          []TaskImportLaunch `json:"launches,omitempty"`
	PreparedPlacement *report.Placement  `json:"prepared_placement,omitempty"`
	Report            *report.Receipt    `json:"report,omitempty"`
	Decision          string             `json:"decision,omitempty"`
	CheckSerial       int64              `json:"check_serial,omitempty"`
	PlanVersion       *int               `json:"plan_version,omitempty"`
	Role              string             `json:"role,omitempty"`
	Type              string             `json:"type,omitempty"`
	Model             string             `json:"model,omitempty"`
	LegacyTask        string             `json:"legacy_task,omitempty"`
	LegacyPlace       int                `json:"legacy_place,omitempty"`
	LegacyReviewID    int64              `json:"legacy_review_id,omitempty"`
}

type TaskImportLaunch struct {
	WorkflowLaunch
	BindingID string `json:"binding_id"`
}

type TaskImportWait struct {
	ID        string    `json:"id"`
	Attempt   string    `json:"attempt"`
	Session   string    `json:"session"`
	WaitingOn string    `json:"waiting_on"`
	WakeAt    time.Time `json:"wake_at"`
}

type TaskImportPersonWait struct {
	ID          string `json:"id"`
	AskID       string `json:"ask_id"`
	AskRevision int    `json:"ask_revision"`
}

type TaskWorkflowImportReceipt struct {
	ID   string `json:"import_id"`
	Plan string `json:"plan_id"`
}

func (c *HTTPClient) ImportTaskWorkflow(ctx context.Context, issue string, input json.RawMessage) (TaskWorkflowImportReceipt, error) {
	var body map[string]json.RawMessage
	if err := json.Unmarshal(input, &body); err != nil {
		return TaskWorkflowImportReceipt{}, err
	}
	if raw, exists := body["plan"]; exists {
		var plan map[string]json.RawMessage
		if err := json.Unmarshal(raw, &plan); err != nil {
			return TaskWorkflowImportReceipt{}, err
		}
		if _, carriedByOldDaemon := plan["production_check_role"]; carriedByOldDaemon {
			delete(plan, "production_check_role")
			var err error
			body["plan"], err = json.Marshal(plan)
			if err != nil {
				return TaskWorkflowImportReceipt{}, err
			}
			input, err = json.Marshal(body)
			if err != nil {
				return TaskWorkflowImportReceipt{}, err
			}
		}
	}
	var receipt TaskWorkflowImportReceipt
	if err := c.request(ctx, http.MethodPut, workflowIssuePath(issue)+"/workflow/import", input, &receipt); err != nil {
		return receipt, err
	}
	if receipt.ID == "" {
		return receipt, fmt.Errorf("Dispatch returned an incomplete task import receipt for %s", issue)
	}
	return receipt, nil
}

type TaskImportContinuation struct {
	ID         string            `json:"import_id"`
	Plan       string            `json:"plan_id"`
	Generation int64             `json:"generation"`
	Start      int64             `json:"start"`
	Attempt    TaskImportAttempt `json:"attempt"`
}

type TaskContinuationReceipt struct {
	ID   string `json:"import_id"`
	Plan string `json:"plan_id"`
	Run  string `json:"run"`
}

func (c *HTTPClient) ContinueTaskWorkflow(ctx context.Context, issue string, input json.RawMessage) (TaskContinuationReceipt, error) {
	var receipt TaskContinuationReceipt
	err := c.request(ctx, http.MethodPut, workflowIssuePath(issue)+"/workflow/import/continuation", input, &receipt)
	return receipt, err
}
