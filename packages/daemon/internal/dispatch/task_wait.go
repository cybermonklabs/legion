package dispatch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

const invalidAskCode = "INVALID_ASK"

// EndReasonUnsupported reports the refusal a Dispatch release before the end reason writes for it. That
// release checks the reason before it writes the end and refuses it with 400 INVALID_ASK and this exact
// text, so the wait stands as it was. Any other refusal or failure is no such signal.
func EndReasonUnsupported(err error, reason report.WaitEndReason) bool {
	var refusal *Error
	return reason != "" && errors.As(err, &refusal) && refusal.Status == http.StatusBadRequest && refusal.Code == invalidAskCode &&
		refusal.Message == fmt.Sprintf("end_reason %q is not deadline, matched, interrupted or agent_ended; leave it out when you do not know how the wait ended", reason)
}

type TaskWaitClient interface {
	WorkflowSnapshot(context.Context, string) (WorkflowSnapshot, error)
	DeclareTaskWait(context.Context, string, string, report.TaskWaitDeclaration) (report.TaskWait, error)
	EndTaskWait(context.Context, string, string, report.TaskWaitEnd) (report.TaskWait, error)
}

func (c *HTTPClient) TaskWaitCandidates(ctx context.Context, project string) ([]string, error) {
	var answer report.TaskWaitCandidates
	path := "/api/v2/projects/" + url.PathEscape(project) + "/workflow-wait-candidates"
	if err := c.request(ctx, http.MethodGet, path, nil, &answer); err != nil {
		return nil, err
	}
	if answer.Issues == nil {
		return nil, fmt.Errorf("Dispatch returned no task wait candidates for %s", project)
	}
	return answer.Issues, nil
}

func (c *HTTPClient) DeclareTaskWait(ctx context.Context, issue, id string, input report.TaskWaitDeclaration) (report.TaskWait, error) {
	return c.writeTaskWait(ctx, issue, id, "", struct {
		Wait report.TaskWaitDeclaration `json:"task_wait"`
	}{input})
}

// DeclareTaskWaitBody sends the body of the wait with this ID as SubmitRunReportBody sends a report. The ID is the
// key of the request too.
func (c *HTTPClient) DeclareTaskWaitBody(ctx context.Context, issue, id string, body []byte) (ReportAnswer, error) {
	return c.putBody(ctx, workflowIssuePath(issue)+"/workflow/waits/"+url.PathEscape(id), id, body)
}

func (c *HTTPClient) EndTaskWait(ctx context.Context, issue, id string, input report.TaskWaitEnd) (report.TaskWait, error) {
	return c.writeTaskWait(ctx, issue, id, "/acknowledgement", struct {
		Wait report.TaskWaitEnd `json:"task_wait"`
	}{input})
}

func (c *HTTPClient) writeTaskWait(ctx context.Context, issue, id, suffix string, input any) (report.TaskWait, error) {
	var result struct {
		Wait *report.TaskWait `json:"task_wait"`
	}
	path := workflowIssuePath(issue) + "/workflow/waits/" + url.PathEscape(id) + suffix
	if err := c.request(ctx, http.MethodPut, path, input, &result); err != nil {
		return report.TaskWait{}, err
	}
	if result.Wait == nil || result.Wait.ID != id {
		return report.TaskWait{}, fmt.Errorf("Dispatch returned another task wait for %s", issue)
	}
	return *result.Wait, nil
}

func (s WorkflowSnapshot) TaskWaits() []report.TaskWait {
	if s.People == nil {
		return nil
	}
	var waits []report.TaskWait
	for _, wait := range s.People.Waits {
		if wait.TaskWait != nil {
			waits = append(waits, *wait.TaskWait)
		}
	}
	return waits
}
