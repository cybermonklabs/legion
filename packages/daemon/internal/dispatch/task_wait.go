package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

type TaskWaitClient interface {
	WorkflowSnapshot(context.Context, string) (WorkflowSnapshot, error)
	DeclareTaskWait(context.Context, string, string, report.TaskWaitDeclaration) (report.TaskWait, error)
	EndTaskWait(context.Context, string, string, report.TaskWaitProof) (report.TaskWait, error)
}

func (c *HTTPClient) DeclareTaskWait(ctx context.Context, issue, id string, input report.TaskWaitDeclaration) (report.TaskWait, error) {
	return c.writeTaskWait(ctx, issue, id, "", struct {
		Wait report.TaskWaitDeclaration `json:"task_wait"`
	}{input})
}

func (c *HTTPClient) EndTaskWait(ctx context.Context, issue, id string, input report.TaskWaitProof) (report.TaskWait, error) {
	return c.writeTaskWait(ctx, issue, id, "/acknowledgement", struct {
		Wait report.TaskWaitProof `json:"task_wait"`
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
