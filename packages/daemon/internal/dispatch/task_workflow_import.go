package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

type TaskWorkflowImportClient interface {
	ImportTaskWorkflow(context.Context, string, json.RawMessage) (TaskWorkflowImportReceipt, error)
}

type (
	TaskWorkflowImport        = report.TaskWorkflowImport
	TaskImportPlan            = report.TaskImportPlan
	TaskImportAttempt         = report.TaskImportAttempt
	TaskImportLaunch          = report.TaskImportLaunch
	TaskImportWait            = report.TaskImportWait
	TaskImportPersonWait      = report.TaskImportPersonWait
	TaskWorkflowImportReceipt = report.TaskWorkflowImportReceipt
	TaskImportContinuation    = report.TaskImportContinuation
	TaskContinuationReceipt   = report.TaskContinuationReceipt
)

func (c *HTTPClient) ImportTaskWorkflow(ctx context.Context, issue string, input json.RawMessage) (TaskWorkflowImportReceipt, error) {
	var receipt TaskWorkflowImportReceipt
	if err := c.request(ctx, http.MethodPut, workflowIssuePath(issue)+"/workflow/import", input, &receipt); err != nil {
		return receipt, err
	}
	if receipt.ID == "" {
		return receipt, fmt.Errorf("Dispatch returned an incomplete task import receipt for %s", issue)
	}
	return receipt, nil
}

func (c *HTTPClient) ContinueTaskWorkflow(ctx context.Context, issue string, input json.RawMessage) (TaskContinuationReceipt, error) {
	var receipt TaskContinuationReceipt
	err := c.request(ctx, http.MethodPut, workflowIssuePath(issue)+"/workflow/import/continuation", input, &receipt)
	return receipt, err
}
