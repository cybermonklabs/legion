package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

type TaskWaitClient interface {
	WorkflowSnapshot(context.Context, string) (WorkflowSnapshot, error)
	DeclareTaskWait(context.Context, string, string, report.TaskWaitDeclaration) (report.TaskWait, error)
	EndTaskWait(context.Context, string, string, report.TaskWaitEnd) (report.TaskWait, error)
}

func (c *HTTPClient) DeclareTaskWait(ctx context.Context, issue, id string, input report.TaskWaitDeclaration) (report.TaskWait, error) {
	return c.writeTaskWait(ctx, issue, id, http.MethodPut, internalWaitPath(issue, id), struct {
		Wait report.TaskWaitDeclaration `json:"task_wait"`
	}{input})
}

// DeclareTaskWaitBody sends the body of the wait with this ID as SubmitRunReportBody sends a report. The ID is the
// key of the request too.
func (c *HTTPClient) DeclareTaskWaitBody(ctx context.Context, issue, id string, body []byte) (ReportAnswer, error) {
	return c.sendBody(ctx, http.MethodPut, internalWaitPath(issue, id), id, body)
}

func (c *HTTPClient) EndTaskWait(ctx context.Context, issue, id string, input report.TaskWaitEnd) (report.TaskWait, error) {
	return c.writeTaskWait(ctx, issue, id, http.MethodPost, internalWaitPath(issue, id)+"/end", report.WaitEnd{
		TaskWait: &report.TaskWaitClose{LaunchProof: report.LaunchProof(input.TaskWaitProof), EndReason: input.EndReason},
	})
}

func internalWaitPath(issue, id string) string {
	return internalIssuePath(issue) + "/waits/" + url.PathEscape(id)
}

func (c *HTTPClient) writeTaskWait(ctx context.Context, issue, id, method, path string, input any) (report.TaskWait, error) {
	var result struct {
		Wait *report.TaskWait `json:"task_wait"`
	}
	if err := c.request(ctx, method, path, input, &result); err != nil {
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
