package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

type IssueCheckWaitClient interface {
	WorkflowSnapshot(context.Context, string) (WorkflowSnapshot, error)
	DeclareIssueCheckWait(context.Context, string, string, report.IssueCheckWaitDeclaration) (report.IssueCheckWait, error)
	AcknowledgeIssueCheckWait(context.Context, string, string, report.IssueCheckWaitWake) (report.IssueCheckWait, error)
}

func (c *HTTPClient) DeclareIssueCheckWait(ctx context.Context, issue, id string, input report.IssueCheckWaitDeclaration) (report.IssueCheckWait, error) {
	return c.writeIssueCheckWait(ctx, issue, id, "", struct {
		Wait report.IssueCheckWaitDeclaration `json:"issue_check_wait"`
	}{input})
}

func (c *HTTPClient) AcknowledgeIssueCheckWait(ctx context.Context, issue, id string, wake report.IssueCheckWaitWake) (report.IssueCheckWait, error) {
	return c.writeIssueCheckWait(ctx, issue, id, "/acknowledgement", struct {
		Wait report.IssueCheckWaitWake `json:"issue_check_wait"`
	}{wake})
}

func (c *HTTPClient) writeIssueCheckWait(ctx context.Context, issue, id, suffix string, input any) (report.IssueCheckWait, error) {
	var result WorkflowWait
	path := workflowIssuePath(issue) + "/workflow/waits/" + url.PathEscape(id) + suffix
	if err := c.request(ctx, http.MethodPut, path, input, &result); err != nil {
		return report.IssueCheckWait{}, err
	}
	if result.IssueCheckWait == nil || result.IssueCheckWait.ID != id || result.IssueCheckWait.Issue != issue {
		return report.IssueCheckWait{}, fmt.Errorf("Dispatch returned another issue check wait for %s", issue)
	}
	return *result.IssueCheckWait, nil
}

func (s WorkflowSnapshot) IssueCheckWaits() []report.IssueCheckWait {
	if s.People == nil {
		return nil
	}
	var waits []report.IssueCheckWait
	for _, wait := range s.People.Waits {
		if wait.IssueCheckWait != nil {
			waits = append(waits, *wait.IssueCheckWait)
		}
	}
	return waits
}
